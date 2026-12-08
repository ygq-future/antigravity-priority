package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"antigravity-priority/internal/config"
	"antigravity-priority/internal/core"
	"antigravity-priority/internal/host"
	"antigravity-priority/internal/state"
)

type idleResumeTestClock struct {
	now time.Time
}

func (c *idleResumeTestClock) Now() time.Time { return c.now }

type idleResumeTestHost struct {
	files    []host.AuthFile
	authDocs map[string]host.AuthDocument
	onHTTP   func(context.Context, host.HTTPRequest) (host.HTTPResponse, error)
}

func (h *idleResumeTestHost) ListAuthFiles(context.Context) ([]host.AuthFile, error) {
	return h.files, nil
}
func (h *idleResumeTestHost) GetAuth(_ context.Context, authIndex string) (host.AuthDocument, error) {
	return h.authDocs[authIndex], nil
}
func (h *idleResumeTestHost) GetRuntime(context.Context, string) (host.RuntimeAuth, error) {
	return host.RuntimeAuth{}, nil
}
func (h *idleResumeTestHost) SaveAuth(context.Context, string, json.RawMessage) error { return nil }
func (h *idleResumeTestHost) HTTPDo(ctx context.Context, req host.HTTPRequest) (host.HTTPResponse, error) {
	return h.onHTTP(ctx, req)
}
func (h *idleResumeTestHost) ListAuthModels(context.Context) ([]host.AuthModelsEntry, error) {
	return nil, nil
}

func TestRuntime_IdleResumeProbe_SingleflightAndCooldown(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	clock := &idleResumeTestClock{now: now}

	var probeCalls atomic.Int32
	probeStarted := make(chan struct{}, 1)
	releaseProbe := make(chan struct{})

	quotaResp, _ := json.Marshal(map[string]any{
		"models": map[string]any{
			"claude-sonnet-4-5": map[string]any{
				"quotaInfo": map[string]any{
					"windows": []map[string]any{
						{
							"name":              "5h",
							"remainingFraction": 0.50,
							"resetTime":         now.Add(4 * time.Hour).Format(time.RFC3339),
						},
						{
							"name":              "7d",
							"remainingFraction": 0.65,
							"resetTime":         now.Add(5 * 24 * time.Hour).Format(time.RFC3339),
						},
					},
				},
			},
			"gemini-2.5-pro": map[string]any{
				"quotaInfo": map[string]any{
					"windows": []map[string]any{
						{
							"name":              "5h",
							"remainingFraction": 0.90,
							"resetTime":         now.Add(4 * time.Hour).Format(time.RFC3339),
						},
					},
				},
			},
		},
	})

	hostStub := &idleResumeTestHost{
		files: []host.AuthFile{{
			Name:      "antigravity-u1.json",
			AuthIndex: "auth-1",
			Provider:  "antigravity",
			Type:      "antigravity",
		}},
		authDocs: map[string]host.AuthDocument{
			"auth-1": {
				AuthIndex: "auth-1",
				Name:      "antigravity-u1.json",
				JSON:      json.RawMessage(`{"access_token":"tok-1","project_id":"proj-1","email":"u1@example.com"}`),
			},
		},
		onHTTP: func(_ context.Context, _ host.HTTPRequest) (host.HTTPResponse, error) {
			probeCalls.Add(1)
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			<-releaseProbe
			return host.HTTPResponse{
				StatusCode: http.StatusOK,
				Body:       quotaResp,
			}, nil
		},
	}

	rt := New(Options{
		Host:                     hostStub,
		Clock:                    clock,
		StateCachePath:           filepath.Join(t.TempDir(), "state.json"),
		DisableBackgroundWorkers: true,
	})
	defer func() { _ = rt.Shutdown(context.Background()) }()

	cfg := config.Default()
	cfg.Enabled = true
	cfg.AutoApply = true
	cfg.Interval = 15 * time.Minute
	rt.mu.Lock()
	rt.cfg = cfg
	rt.mu.Unlock()

	store, err := rt.state.Store(context.Background())
	if err != nil {
		t.Fatalf("get store: %v", err)
	}
	// Seed an observation from 2 hours ago (past idleResumeThreshold = 30m).
	seedShort := int64(80)
	seedLong := int64(70)
	if err := store.MarkProbeSuccess(context.Background(), state.ProbeSuccess{
		AuthIndex:            "auth-1",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           string(config.AntigravityModelGroupClaudeGPT),
		ObservedAt:           now.Add(-2 * time.Hour),
		ResetAt:              now.Add(3 * time.Hour),
		Remaining:            seedShort,
		ShortWindowResetAt:   now.Add(3 * time.Hour),
		ShortWindowRemaining: &seedShort,
		LongWindowResetAt:    now.Add(5 * 24 * time.Hour),
		LongWindowRemaining:  &seedLong,
	}); err != nil {
		t.Fatalf("seed probe: %v", err)
	}

	// Simulate 8 concurrent requests resuming right after idle.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			rt.maybeTriggerIdleResumeProbe(store, "auth-1", string(config.AntigravityModelGroupClaudeGPT), now)
		})
	}
	wg.Wait()

	select {
	case <-probeStarted:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected async idle-resume probe to start")
	}

	// Release probe and wait for in-flight flag to clear.
	close(releaseProbe)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rt.idleResumeMu.Lock()
		inFlight := rt.idleResumeInFlight["auth-1"]
		rt.idleResumeMu.Unlock()
		if !inFlight {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("expected singleflight to allow exactly 1 probe, got %d", got)
	}

	entry, ok := store.GetEntry("auth-1", string(config.AntigravityModelGroupClaudeGPT))
	if !ok || entry.ShortWindowRemaining == nil || *entry.ShortWindowRemaining != 50 {
		t.Fatalf("expected claude_gpt rebased to 50%%, got %+v", entry)
	}

	// Immediate second trigger within cooldown must be ignored even if ObservedAt were stale.
	rt.maybeTriggerIdleResumeProbe(store, "auth-1", string(config.AntigravityModelGroupClaudeGPT), now.Add(10*time.Second))
	if got := probeCalls.Load(); got != 1 {
		t.Fatalf("expected cooldown to suppress immediate re-probe, got %d", got)
	}
}
