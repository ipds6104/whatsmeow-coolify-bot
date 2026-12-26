package antiban

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/ports"
)

type PresetConfig struct {
	MinDelay       time.Duration
	MaxDelay       time.Duration
	MaxBurst       int // Max total outbound messages per rolling 1-minute window
	DailyWarmupCap int
	ColdHourlyCap  int // Max new DMs (no prior inbound) per rolling 1-hour window
	ColdDailyCap   int // Max new DMs (no prior inbound) per rolling 24-hour window
}

var Presets = map[string]PresetConfig{
	"strict": {
		MinDelay:       4 * time.Second,
		MaxDelay:       8 * time.Second,
		MaxBurst:       5,
		DailyWarmupCap: 80,
		ColdHourlyCap:  5,
		ColdDailyCap:   15,
	},
	"moderate": {
		MinDelay:       2 * time.Second,
		MaxDelay:       5 * time.Second,
		MaxBurst:       15,
		DailyWarmupCap: 300,
		ColdHourlyCap:  8,
		ColdDailyCap:   30,
	},
	"relaxed": {
		MinDelay:       1 * time.Second,
		MaxDelay:       3 * time.Second,
		MaxBurst:       30,
		DailyWarmupCap: 1000,
		ColdHourlyCap:  12,
		ColdDailyCap:   40,
	},
}

// Guard implements ports.AntiBanGuardPort to protect the WhatsApp account from bans.
type Guard struct {
	mu                sync.Mutex
	cfg               PresetConfig
	presetName        string
	lastSentTimes     map[string]time.Time // recipient -> last sent time
	recentSentWindow  []time.Time          // rolling 1-minute outbound timestamps for MaxBurst
	lastGlobal        time.Time
	dailyCount        int
	currentDay        int
	restrictedUntil   time.Time
	restrictionReason string
}

// Ensure Guard implements ports.AntiBanGuardPort
var _ ports.AntiBanGuardPort = (*Guard)(nil)

func NewGuard(preset string) *Guard {
	cfg, ok := Presets[preset]
	if !ok {
		cfg = Presets["moderate"]
		preset = "moderate"
	}

	return &Guard{
		cfg:           cfg,
		presetName:    preset,
		lastSentTimes: make(map[string]time.Time),
		currentDay:    time.Now().YearDay(),
	}
}

// SetColdCaps overrides cold-chat hourly/daily caps when > 0.
func (g *Guard) SetColdCaps(hourlyCap int, dailyCap int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if hourlyCap > 0 {
		g.cfg.ColdHourlyCap = hourlyCap
	}
	if dailyCap > 0 {
		g.cfg.ColdDailyCap = dailyCap
	}
}

// HydrateDailyCount initializes dailyCount from durable storage on startup.
func (g *Guard) HydrateDailyCount(count int) {
	if count <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if count > g.dailyCount {
		g.dailyCount = count
	}
}

// SetRestricted pauses outbound messaging until the restriction window expires.
func (g *Guard) SetRestricted(until time.Time, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.restrictedUntil = until
	g.restrictionReason = reason
}

// CheckColdChatPermit enforces hourly & daily rolling limits on new/cold DMs.
func (g *Guard) CheckColdChatPermit(hourlyUsed int, dailyUsed int) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if time.Now().Before(g.restrictedUntil) {
		return fmt.Errorf("%w: until %s (%s)", domain.ErrAccountRestricted, g.restrictedUntil.Format(time.RFC3339), g.restrictionReason)
	}
	if g.cfg.ColdHourlyCap > 0 && hourlyUsed >= g.cfg.ColdHourlyCap {
		return fmt.Errorf("%w: %d/%d cold chats in the last hour", domain.ErrColdChatHourlyCapReached, hourlyUsed, g.cfg.ColdHourlyCap)
	}
	if g.cfg.ColdDailyCap > 0 && dailyUsed >= g.cfg.ColdDailyCap {
		return fmt.Errorf("%w: %d/%d cold chats in the last 24h", domain.ErrColdChatDailyCapReached, dailyUsed, g.cfg.ColdDailyCap)
	}
	return nil
}

func (g *Guard) pruneBurstWindowLocked(now time.Time) {
	cutoff := now.Add(-1 * time.Minute)
	keep := g.recentSentWindow[:0]
	for _, ts := range g.recentSentWindow {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	g.recentSentWindow = keep
}

// WaitSendPermit throttles message dispatch with human-like jitter delays, rolling 1-minute burst enforcement,
// restriction kill-switch, and daily warmup caps.
func (g *Guard) WaitSendPermit(ctx context.Context, targetJID string) error {
	g.mu.Lock()

	now := time.Now()
	if now.Before(g.restrictedUntil) {
		until := g.restrictedUntil
		reason := g.restrictionReason
		g.mu.Unlock()
		return fmt.Errorf("%w: until %s (%s)", domain.ErrAccountRestricted, until.Format(time.RFC3339), reason)
	}

	// Reset daily counter on new day
	if now.YearDay() != g.currentDay {
		g.currentDay = now.YearDay()
		g.dailyCount = 0
	}

	if g.dailyCount >= g.cfg.DailyWarmupCap {
		g.mu.Unlock()
		return fmt.Errorf("%w: current limit is %d messages/day for preset '%s'",
			domain.ErrWarmupCapReached, g.cfg.DailyWarmupCap, g.presetName)
	}

	// Enforce rolling 1-minute MaxBurst limit (protects against sudden flooding without blocking normal chat).
	g.pruneBurstWindowLocked(now)
	if g.cfg.MaxBurst > 0 && len(g.recentSentWindow) >= g.cfg.MaxBurst {
		count := len(g.recentSentWindow)
		limit := g.cfg.MaxBurst
		g.mu.Unlock()
		return fmt.Errorf("%w: %d/%d messages sent in the last minute for preset '%s'",
			domain.ErrBurstLimitExceeded, count, limit, g.presetName)
	}

	// Calculate humanized jitter delay
	jitter := g.randomJitter(g.cfg.MinDelay, g.cfg.MaxDelay)

	// Ensure min interval since global last sent
	elapsedGlobal := now.Sub(g.lastGlobal)
	var waitDuration time.Duration
	if elapsedGlobal < jitter {
		waitDuration = jitter - elapsedGlobal
	}

	// Ensure per-recipient interval
	if lastTarget, exists := g.lastSentTimes[targetJID]; exists {
		elapsedTarget := now.Sub(lastTarget)
		if elapsedTarget < (g.cfg.MinDelay * 2) {
			targetWait := (g.cfg.MinDelay * 2) - elapsedTarget
			if targetWait > waitDuration {
				waitDuration = targetWait
			}
		}
	}

	g.mu.Unlock()

	if waitDuration > 0 {
		select {
		case <-time.After(waitDuration):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return nil
}

// RecordMessageSent updates timestamps, burst window, and increments the daily counter after successful transmission.
func (g *Guard) RecordMessageSent(targetJID string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	if now.YearDay() != g.currentDay {
		g.currentDay = now.YearDay()
		g.dailyCount = 0
	}
	g.lastGlobal = now
	g.lastSentTimes[targetJID] = now
	g.pruneBurstWindowLocked(now)
	g.recentSentWindow = append(g.recentSentWindow, now)
	g.dailyCount++
}

// GetWarmupStats returns diagnostic statistics about current message rates and anti-ban gates.
func (g *Guard) GetWarmupStats() map[string]interface{} {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	g.pruneBurstWindowLocked(now)

	stats := map[string]interface{}{
		"preset":           g.presetName,
		"daily_count":      g.dailyCount,
		"daily_cap":        g.cfg.DailyWarmupCap,
		"burst_1m":         len(g.recentSentWindow),
		"max_burst_1m":     g.cfg.MaxBurst,
		"cold_hourly_cap":  g.cfg.ColdHourlyCap,
		"cold_daily_cap":   g.cfg.ColdDailyCap,
		"min_delay_ms":     g.cfg.MinDelay.Milliseconds(),
		"max_delay_ms":     g.cfg.MaxDelay.Milliseconds(),
		"last_global_sent": g.lastGlobal,
		"is_restricted":    now.Before(g.restrictedUntil),
	}
	if now.Before(g.restrictedUntil) {
		stats["restricted_until"] = g.restrictedUntil
		stats["restriction_reason"] = g.restrictionReason
	}
	return stats
}

// PruneStale evicts recipient timestamps older than the specified duration to prevent unbounded memory growth.
func (g *Guard) PruneStale(olderThan time.Duration) int {
	g.mu.Lock()
	defer g.mu.Unlock()

	threshold := time.Now().Add(-olderThan)
	pruned := 0
	for jid, t := range g.lastSentTimes {
		if t.Before(threshold) {
			delete(g.lastSentTimes, jid)
			pruned++
		}
	}
	return pruned
}

// ResetDaily forcefully resets the daily message counter and updates currentDay.
func (g *Guard) ResetDaily() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.currentDay = time.Now().YearDay()
	g.dailyCount = 0
}

func (g *Guard) randomJitter(min, max time.Duration) time.Duration {
	delta := max - min
	if delta <= 0 {
		return min
	}
	nBig, err := rand.Int(rand.Reader, big.NewInt(delta.Nanoseconds()))
	if err != nil {
		return min
	}
	return min + time.Duration(nBig.Int64())
}
