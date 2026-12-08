package runtime

import (
	"context"
	"strings"
	"time"

	"antigravity-priority/internal/config"
	"antigravity-priority/internal/core"
	"antigravity-priority/internal/host"
	"antigravity-priority/internal/state"
)

const (
	idleResumeMinThreshold  = 30 * time.Minute
	idleResumeProbeCooldown = 60 * time.Second
	idleResumeProbeTimeout  = 15 * time.Second
)

func idleResumeThreshold(interval time.Duration) time.Duration {
	if interval <= 0 {
		interval = config.DefaultInterval
	}
	return max(idleResumeMinThreshold, 2*interval)
}

// maybeTriggerIdleResumeProbe asynchronously probes a single account when
// traffic resumes after an extended idle gap. It captures a pre-probe usage
// watermark so concurrent requests completed while the probe is in flight are
// preserved rather than lost or double-deducted.
func (r *Runtime) maybeTriggerIdleResumeProbe(store *state.Store, authIndex, modelGroup string, now time.Time) {
	authKey := strings.TrimSpace(authIndex)
	if store == nil || authKey == "" || r.hostCallbacks == nil {
		return
	}

	r.mu.Lock()
	enabled := !r.shutdown && r.cfg.Enabled && r.cfg.AutoApply
	interval := r.cfg.Interval
	sampleCapacity := r.cfg.QuotaSampleCapacity
	r.mu.Unlock()
	if !enabled || r.state.ScheduleConfig().Paused {
		return
	}

	entry, ok := store.GetEntry(authKey, modelGroup)
	if !ok || entry.ObservedAt.IsZero() {
		return
	}
	if now.Sub(entry.ObservedAt) < idleResumeThreshold(interval) {
		return
	}

	r.idleResumeMu.Lock()
	if r.idleResumeInFlight == nil {
		r.idleResumeInFlight = make(map[string]bool)
	}
	if r.idleResumeLastAt == nil {
		r.idleResumeLastAt = make(map[string]time.Time)
	}
	if r.idleResumeInFlight[authKey] {
		r.idleResumeMu.Unlock()
		return
	}
	if lastAt, exists := r.idleResumeLastAt[authKey]; exists && now.Sub(lastAt) < idleResumeProbeCooldown {
		r.idleResumeMu.Unlock()
		return
	}
	r.idleResumeInFlight[authKey] = true
	r.idleResumeLastAt[authKey] = now
	r.idleResumeMu.Unlock()

	watermarks := store.CaptureUsageWatermarks(authKey)
	go r.runIdleResumeProbe(store, authKey, sampleCapacity, watermarks)
}

func (r *Runtime) runIdleResumeProbe(
	store *state.Store,
	authIndex string,
	sampleCapacity int,
	watermarks map[string]state.UsageWatermark,
) {
	defer func() {
		r.idleResumeMu.Lock()
		delete(r.idleResumeInFlight, authIndex)
		r.idleResumeMu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(r.rootCtx, idleResumeProbeTimeout)
	defer cancel()

	if r.hostCallbacks == nil {
		return
	}
	client := host.NewClient(r.hostCallbacks)
	files, err := client.ListAuthFiles(ctx)
	if err != nil {
		return
	}
	credentials := filterCredentialsByAuthIndex(credentialsFromAuthFiles(files), []string{authIndex})
	if len(credentials) == 0 {
		return
	}
	credentials, materials, err := enrichCredentialsFromAuthDocuments(ctx, client, credentials)
	if err != nil || len(credentials) == 0 {
		return
	}
	cred := credentials[0]
	if cred.Provider != core.ProviderAntigravity || cred.Disabled {
		return
	}
	material, ok := materials[cred.AuthIndex]
	if !ok {
		return
	}

	probeNow := r.clock.Now().UTC()
	roundID := newProbeRoundID(probeNow)
	if _, err := probeAndRecordWithWatermarks(
		ctx,
		client,
		store,
		probeJob{credential: cred, authMaterial: material},
		probeNow,
		sampleCapacity,
		roundID,
		watermarks,
	); err != nil {
		return
	}

	_ = store.SaveStateAtomic(ctx)
	_, _, _ = r.recomputeAndCaptureRouting(r.clock.Now().UTC(), cred.AuthIndex)
}
