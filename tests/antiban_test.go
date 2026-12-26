package tests

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ipds6104/whatsmeow-coolify-bot/internal/adapters/antiban"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/domain"
	"github.com/ipds6104/whatsmeow-coolify-bot/internal/service"
)

func TestAntiBanGuard_Presets(t *testing.T) {
	guardStrict := antiban.NewGuard("strict")
	stats := guardStrict.GetWarmupStats()
	if stats["preset"] != "strict" {
		t.Errorf("expected preset strict, got %v", stats["preset"])
	}

	guardRelaxed := antiban.NewGuard("relaxed")
	statsRelaxed := guardRelaxed.GetWarmupStats()
	if statsRelaxed["preset"] != "relaxed" {
		t.Errorf("expected preset relaxed, got %v", statsRelaxed["preset"])
	}
}

func TestAntiBanGuard_PermitAndRecord(t *testing.T) {
	guard := antiban.NewGuard("relaxed")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	target := "6281234567890@s.whatsapp.net"

	// First send should pass immediately (no prior sends)
	err := guard.WaitSendPermit(ctx, target)
	if err != nil {
		t.Fatalf("first permit should succeed: %v", err)
	}

	guard.RecordMessageSent(target)
	stats := guard.GetWarmupStats()
	if stats["daily_count"] != 1 {
		t.Errorf("expected daily_count 1, got %v", stats["daily_count"])
	}
}

func TestAntiBanGuard_DailyCap(t *testing.T) {
	guard := antiban.NewGuard("strict")
	target := "6281234567890@s.whatsapp.net"

	// Artificially simulate reaching daily cap
	for i := 0; i < 80; i++ {
		guard.RecordMessageSent(target)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	err := guard.WaitSendPermit(ctx, target)
	if err == nil {
		t.Fatalf("expected error due to daily cap, got nil")
	}

	if !isError(err, domain.ErrWarmupCapReached) {
		t.Errorf("expected ErrWarmupCapReached, got: %v", err)
	}
}

func TestAntiBanGuard_PruneStaleAndReset(t *testing.T) {
	guard := antiban.NewGuard("relaxed")
	target := "6281234567890@s.whatsapp.net"
	guard.RecordMessageSent(target)

	pruned := guard.PruneStale(-1 * time.Second)
	if pruned != 1 {
		t.Errorf("expected 1 pruned entry, got %d", pruned)
	}

	guard.ResetDaily()
	stats := guard.GetWarmupStats()
	if stats["daily_count"] != 0 {
		t.Errorf("expected daily count 0 after reset, got %v", stats["daily_count"])
	}
}

func TestAntiBanGuard_BurstWindowEnforced(t *testing.T) {
	guard := antiban.NewGuard("strict") // MaxBurst = 5/min
	for i := 0; i < 5; i++ {
		guard.RecordMessageSent(fmt.Sprintf("628111111%02d@s.whatsapp.net", i))
	}
	err := guard.WaitSendPermit(context.Background(), "62822222200@s.whatsapp.net")
	if !errors.Is(err, domain.ErrBurstLimitExceeded) {
		t.Fatalf("expected ErrBurstLimitExceeded, got: %v", err)
	}
}

func TestAntiBanGuard_ColdChatCapsAndRestriction(t *testing.T) {
	guard := antiban.NewGuard("relaxed") // ColdHourlyCap=12, ColdDailyCap=40
	if err := guard.CheckColdChatPermit(11, 39); err != nil {
		t.Fatalf("expected permit below cold caps, got: %v", err)
	}
	if err := guard.CheckColdChatPermit(12, 20); !errors.Is(err, domain.ErrColdChatHourlyCapReached) {
		t.Fatalf("expected ErrColdChatHourlyCapReached, got: %v", err)
	}
	if err := guard.CheckColdChatPermit(2, 40); !errors.Is(err, domain.ErrColdChatDailyCapReached) {
		t.Fatalf("expected ErrColdChatDailyCapReached, got: %v", err)
	}
	guard.SetRestricted(time.Now().Add(1*time.Hour), "463 reachout timelock")
	if err := guard.WaitSendPermit(context.Background(), "628123@s.whatsapp.net"); !errors.Is(err, domain.ErrAccountRestricted) {
		t.Fatalf("expected ErrAccountRestricted, got: %v", err)
	}
}

func TestWhatsAppService_AutoTypingAndRestrictionTrip(t *testing.T) {
	mockCli := &MockClient{connected: true, loggedIn: true}
	mockStore := &MockStore{}
	guard := antiban.NewGuard("relaxed")
	svc := service.NewWhatsAppService(mockCli, guard, mockStore, nil)

	if _, err := svc.SendText(context.Background(), domain.TextMessage{
		Recipient: "6281234567890@s.whatsapp.net",
		Content:   "Halo, cek typing presence",
	}); err != nil {
		t.Fatalf("SendText failed: %v", err)
	}
	if len(mockCli.presenceEvents) != 2 || mockCli.presenceEvents[0] != "composing" || mockCli.presenceEvents[1] != "paused" {
		t.Fatalf("expected [composing paused], got %v", mockCli.presenceEvents)
	}

	// SkipTyping bypasses presence cleanly
	mockCli.presenceEvents = nil
	if _, err := svc.SendText(context.Background(), domain.TextMessage{
		Recipient:  "6281234567890@s.whatsapp.net",
		Content:    "Halo tanpa typing ganda",
		SkipTyping: true,
	}); err != nil {
		t.Fatalf("SendText(SkipTyping) failed: %v", err)
	}
	if len(mockCli.presenceEvents) != 0 {
		t.Fatalf("expected no presence events when SkipTyping=true, got %v", mockCli.presenceEvents)
	}

	// 463 error trips restriction kill-switch automatically
	mockCli.sendTextErr = errors.New("error 463: reachout timelock")
	if _, err := svc.SendText(context.Background(), domain.TextMessage{
		Recipient:  "6289999999999@s.whatsapp.net",
		Content:    "trigger restrict",
		SkipTyping: true,
	}); !errors.Is(err, domain.ErrAccountRestricted) {
		t.Fatalf("expected ErrAccountRestricted on 463, got: %v", err)
	}
}

func isError(err, target error) bool {
	if err == nil {
		return target == nil
	}
	for {
		if err == target {
			return true
		}
		type unwrapper interface {
			Unwrap() error
		}
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
}
