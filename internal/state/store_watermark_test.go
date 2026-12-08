package state

import (
	"context"
	"math"
	"testing"
	"time"

	"antigravity-priority/internal/config"
	"antigravity-priority/internal/core"
)

func TestStore_MarkProbeSuccess_WatermarkPreservesInFlightUsageAndDetectsExternalDrain(t *testing.T) {
	ctx := context.Background()
	store, err := Load(ctx, t.TempDir()+"/state.json")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	shortReset := t0.Add(4 * time.Hour)
	longReset := t0.Add(5 * 24 * time.Hour)

	initShort := int64(80)
	initLong := int64(70)
	if err := store.MarkProbeSuccess(ctx, ProbeSuccess{
		AuthIndex:            "auth-1",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           string(config.AntigravityModelGroupClaudeGPT),
		ObservedAt:           t0,
		ResetAt:              shortReset,
		Remaining:            initShort,
		ShortWindowResetAt:   shortReset,
		ShortWindowRemaining: &initShort,
		LongWindowResetAt:    longReset,
		LongWindowRemaining:  &initLong,
	}); err != nil {
		t.Fatalf("seed probe failed: %v", err)
	}

	// Resume after 2h idle: first request completes (~1% estimated burn).
	t1 := t0.Add(2 * time.Hour)
	store.RecordUsageConsumption("auth-1", string(config.AntigravityModelGroupClaudeGPT), 40000, t1)

	// Capture watermark at probe launch (t1).
	watermarks := store.CaptureUsageWatermarks("auth-1")
	wm, ok := watermarks[string(config.AntigravityModelGroupClaudeGPT)]
	if !ok {
		t.Fatalf("expected watermark for claude_gpt")
	}

	// While probe is in flight, a concurrent request completes (~2% estimated burn).
	t2 := t1.Add(2 * time.Second)
	store.RecordUsageConsumption("auth-1", string(config.AntigravityModelGroupClaudeGPT), 80000, t2)

	// Probe returns 50% (30% drop vs 1% local estimate => external drain).
	probedShort := int64(50)
	probedLong := int64(65)
	if err := store.MarkProbeSuccess(ctx, ProbeSuccess{
		AuthIndex:            "auth-1",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           string(config.AntigravityModelGroupClaudeGPT),
		ObservedAt:           t2,
		ResetAt:              shortReset,
		Remaining:            probedShort,
		ShortWindowResetAt:   shortReset,
		ShortWindowRemaining: &probedShort,
		LongWindowResetAt:    longReset,
		LongWindowRemaining:  &probedLong,
		UsageWatermark:       &wm,
	}); err != nil {
		t.Fatalf("mark probe with watermark failed: %v", err)
	}

	entry, ok := store.GetEntry("auth-1", string(config.AntigravityModelGroupClaudeGPT))
	if !ok {
		t.Fatalf("expected entry after probe")
	}
	if entry.ShortWindowRemaining == nil || *entry.ShortWindowRemaining != 50 {
		t.Fatalf("expected rebased 5h remaining=50, got %v", entry.ShortWindowRemaining)
	}
	// Only the concurrent in-flight 80000 tokens (~2%) must remain, neither lost nor double-deducted.
	if math.Abs(entry.PendingWeightedTokens-80000) > 1e-6 {
		t.Fatalf("expected in-flight PendingWeightedTokens=80000, got %v", entry.PendingWeightedTokens)
	}
	if math.Abs(entry.EstimatedShortBurnPct-2.0) > 1e-6 {
		t.Fatalf("expected in-flight EstimatedShortBurnPct=2.0, got %v", entry.EstimatedShortBurnPct)
	}
	if entry.LastUsageAt.IsZero() {
		t.Fatalf("expected LastUsageAt preserved when in-flight usage remains")
	}
	// External drain must not pollute TokensPerShortPct EMA.
	if entry.TokensPerShortPct != 0 {
		t.Fatalf("expected external drain to skip EMA update, got TokensPerShortPct=%v", entry.TokensPerShortPct)
	}
}
