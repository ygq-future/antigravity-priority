package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"antigravity-priority/internal/config"
	"antigravity-priority/internal/core"
	"antigravity-priority/internal/evidence"
	"antigravity-priority/internal/host"
	"antigravity-priority/internal/provider/antigravity"
	"antigravity-priority/internal/state"
)

type probeEvidenceMockHost struct {
	mu           sync.Mutex
	httpResponse host.HTTPResponse
	httpCalls    []host.HTTPRequest
	doFn         func(ctx context.Context, req host.HTTPRequest) (host.HTTPResponse, error)
}

func (m *probeEvidenceMockHost) ListAuthFiles(ctx context.Context) ([]host.AuthFile, error) {
	return nil, nil
}

func (m *probeEvidenceMockHost) GetAuth(ctx context.Context, authIndex string) (host.AuthDocument, error) {
	return host.AuthDocument{
		AuthIndex: authIndex,
		JSON:      json.RawMessage(`{"access_token":"secret-token","project_id":"mock-project"}`),
	}, nil
}

func (m *probeEvidenceMockHost) GetRuntime(ctx context.Context, authIndex string) (host.RuntimeAuth, error) {
	return host.RuntimeAuth{AuthIndex: authIndex}, nil
}

func (m *probeEvidenceMockHost) SaveAuth(ctx context.Context, name string, doc json.RawMessage) error {
	return nil
}

func (m *probeEvidenceMockHost) HTTPDo(ctx context.Context, req host.HTTPRequest) (host.HTTPResponse, error) {
	m.mu.Lock()
	m.httpCalls = append(m.httpCalls, req)
	doFn := m.doFn
	resp := m.httpResponse
	m.mu.Unlock()

	if doFn != nil {
		return doFn(ctx, req)
	}
	return resp, nil
}

func (m *probeEvidenceMockHost) ListAuthModels(ctx context.Context) ([]host.AuthModelsEntry, error) {
	return nil, nil
}

func TestProbeAndRecord_SummaryKeepsDualWindowEvidence(t *testing.T) {
	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	mock := &probeEvidenceMockHost{
		httpResponse: host.HTTPResponse{
			StatusCode: http.StatusOK,
			Body: []byte(`{
				"groups": [
					{"displayName": "Gemini Models", "buckets": [
						{"window": "5h", "remainingFraction": 0.85, "resetTime": "2026-08-21T17:00:00Z"},
						{"window": "weekly", "remainingFraction": 0.62, "resetTime": "2026-08-28T00:00:00Z"}
					]},
					{"displayName": "Gemini 4 Argon", "buckets": [
						{"bucketId": "gemini-argon-wtu-weekly", "window": "weekly", "remainingFraction": 0.71, "resetTime": "2026-08-29T00:00:00Z"}
					]},
					{"displayName": "Claude and GPT models", "buckets": [
						{"window": "5h", "remainingFraction": 0.4, "resetTime": "2026-08-21T16:00:00Z"}
					]}
				]
			}`),
		},
	}

	client := host.NewClient(mock)
	store, err := state.Load(context.Background(), filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}

	job := probeJob{
		credential: core.Credential{
			AuthIndex: "auth-gemini-1",
			Provider:  core.ProviderAntigravity,
		},
		authMaterial: authMaterial{
			accessToken: "secret-token",
			projectID:   "test-project",
		},
	}

	results, err := probeAndRecord(context.Background(), client, store, job, now, 10, "round-1")
	if err != nil {
		t.Fatalf("probeAndRecord failed: %v", err)
	}

	mock.mu.Lock()
	calls := len(mock.httpCalls)
	var calledURLs []string
	for _, call := range mock.httpCalls {
		calledURLs = append(calledURLs, call.URL)
	}
	mock.mu.Unlock()

	if calls != 1 {
		t.Fatalf("HTTP calls = %d; want 1 quota summary request", calls)
	}
	if calledURLs[0] != antigravity.RetrieveUserQuotaSummaryDailyURL {
		t.Fatalf("expected call to %q, got %q", antigravity.RetrieveUserQuotaSummaryDailyURL, calledURLs[0])
	}

	if len(results) != 2 {
		t.Fatalf("results len = %d; want 2 model groups from one response", len(results))
	}
	var gemini antigravity.ProbeResult
	for _, result := range results {
		if result.ModelGroup == antigravity.ModelGroupGemini {
			gemini = result
		}
	}
	if gemini.Status != antigravity.StatusReady {
		t.Fatalf("unexpected probe result: %#v", gemini)
	}
	if gemini.ShortWindowResetAt == nil || gemini.LongWindowResetAt == nil {
		t.Fatalf("dual-window evidence lost: short=%v long=%v", gemini.ShortWindowResetAt, gemini.LongWindowResetAt)
	}
	if gemini.PlanType != core.PlanTypePro {
		t.Fatalf("plan type = %q; want %q", gemini.PlanType, core.PlanTypePro)
	}
	if gemini.Remaining == nil || *gemini.Remaining != 85 {
		t.Fatalf("unexpected remaining: %v", gemini.Remaining)
	}

	// Verify Gemini quota is recorded in the state store.
	entry, ok := store.GetEntry("auth-gemini-1", string(antigravity.ModelGroupGemini))
	if !ok || entry.ShortWindowRemaining == nil || *entry.ShortWindowRemaining != 85 {
		t.Fatalf("Gemini quota was not persisted: %#v", entry)
	}
}

func TestCollectFreshEvidence_SummaryUsesOneCallPerAccount(t *testing.T) {
	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	mock := &probeEvidenceMockHost{
		httpResponse: host.HTTPResponse{
			StatusCode: http.StatusOK,
			Body: []byte(`{
				"groups": [
					{"displayName": "Gemini Models", "buckets": [
						{"window": "5h", "remainingFraction": 0.9, "resetTime": "2026-08-21T17:00:00Z"},
						{"window": "weekly", "remainingFraction": 0.7, "resetTime": "2026-08-28T00:00:00Z"}
					]},
					{"displayName": "Gemini 4 Argon", "buckets": [
						{"bucketId": "gemini-argon-wtu-weekly", "window": "weekly", "remainingFraction": 0.71, "resetTime": "2026-08-29T00:00:00Z"}
					]},
					{"displayName": "Claude and GPT models", "buckets": [
						{"window": "5h", "remainingFraction": 0.6, "resetTime": "2026-08-21T17:00:00Z"}
					]}
				]
			}`),
		},
	}

	client := host.NewClient(mock)
	store, err := state.Load(context.Background(), filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}

	credentials := []core.Credential{
		{AuthIndex: "auth-1", Provider: core.ProviderAntigravity},
		{AuthIndex: "auth-2", Provider: core.ProviderAntigravity},
	}
	authMaterials := map[string]authMaterial{
		"auth-1": {accessToken: "tok-1", projectID: "proj-1"},
		"auth-2": {accessToken: "tok-2", projectID: "proj-2"},
	}

	collected, err := collectFreshEvidence(context.Background(), collectInput{
		client:         client,
		store:          store,
		credentials:    credentials,
		authMaterials:  authMaterials,
		now:            now,
		maxConcurrency: 2,
		sampleCapacity: 10,
	})
	if err != nil {
		t.Fatalf("collectFreshEvidence failed: %v", err)
	}

	mock.mu.Lock()
	calls := len(mock.httpCalls)
	mock.mu.Unlock()

	// 2 credentials probed * 1 quota summary request = 2 calls; the summary already
	// carries both model groups, so no second endpoint is needed.
	if calls != 2 {
		t.Fatalf("total HTTP calls = %d; want 2 (1 summary call per account)", calls)
	}

	geminiResult := collected.ByGroup[config.AntigravityModelGroupGemini]
	if len(geminiResult.Eligible) != 2 {
		t.Fatalf("eligible credentials = %d; want 2", len(geminiResult.Eligible))
	}
	claudeResult := collected.ByGroup[config.AntigravityModelGroupClaudeGPT]
	if len(claudeResult.Eligible) != 2 {
		t.Fatalf("claude/gpt eligible credentials = %d; want 2 from the same response", len(claudeResult.Eligible))
	}
	if collected.Probed != 2 {
		t.Fatalf("probed credentials count = %d; want 2", collected.Probed)
	}

	// Each account carries one fresh Gemini observation; the peer group arrives in the
	// same response and is reported separately for the Gemini round.
	fresh := 0
	for _, obs := range geminiResult.Observations {
		if obs.Kind == evidence.ObservationFresh {
			fresh++
		}
	}
	if fresh != 2 {
		t.Fatalf("fresh gemini observations = %d; want 2", fresh)
	}
}

func TestCollectFreshEvidence_SummaryFailureYieldsNoEligibleEvidence(t *testing.T) {
	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	mock := &probeEvidenceMockHost{
		doFn: func(_ context.Context, _ host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{StatusCode: http.StatusInternalServerError}, nil
		},
	}

	client := host.NewClient(mock)
	store, err := state.Load(context.Background(), filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}

	credentials := []core.Credential{
		{AuthIndex: "auth-failed", Provider: core.ProviderAntigravity},
	}
	authMaterials := map[string]authMaterial{
		"auth-failed": {accessToken: "tok", projectID: "proj"},
	}

	collected, err := collectFreshEvidence(context.Background(), collectInput{
		client:         client,
		store:          store,
		credentials:    credentials,
		authMaterials:  authMaterials,
		now:            now,
		maxConcurrency: 1,
		sampleCapacity: 10,
	})
	if err != nil {
		t.Fatalf("collectFreshEvidence failed: %v", err)
	}

	mock.mu.Lock()
	calls := len(mock.httpCalls)
	mock.mu.Unlock()
	if calls != 1 {
		t.Fatalf("total HTTP calls = %d; want a single summary attempt", calls)
	}
	geminiResult := collected.ByGroup[config.AntigravityModelGroupGemini]
	if len(geminiResult.Eligible) != 0 {
		t.Fatalf("eligible evidence = %#v; a failed probe must not become eligible", geminiResult.Eligible)
	}
}

func TestCollectFreshEvidence_PartialSummaryReportsOnlyObservedPools(t *testing.T) {
	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	mock := &probeEvidenceMockHost{
		doFn: func(_ context.Context, _ host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{
				StatusCode: http.StatusOK,
				Body: []byte(`{
					"groups": [
						{"displayName": "Claude and GPT models", "buckets": [{"window": "5h", "remainingFraction": 0.82, "resetTime": "2026-08-21T17:00:00Z"}]}
					]
				}`),
			}, nil
		},
	}

	client := host.NewClient(mock)
	store, err := state.Load(context.Background(), filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}

	credentials := []core.Credential{
		{AuthIndex: "auth-claude-1", Provider: core.ProviderAntigravity},
	}
	authMaterials := map[string]authMaterial{
		"auth-claude-1": {accessToken: "tok", projectID: "proj"},
	}

	collected, err := collectFreshEvidence(context.Background(), collectInput{
		client:         client,
		store:          store,
		credentials:    credentials,
		authMaterials:  authMaterials,
		now:            now,
		maxConcurrency: 1,
		sampleCapacity: 10,
	})
	if err != nil {
		t.Fatalf("collectFreshEvidence failed: %v", err)
	}

	mock.mu.Lock()
	calls := len(mock.httpCalls)
	mock.mu.Unlock()
	if calls != 1 {
		t.Fatalf("total HTTP calls = %d; want a single summary attempt", calls)
	}

	claudeResult := collected.ByGroup[config.AntigravityModelGroupClaudeGPT]
	if len(claudeResult.Eligible) != 1 {
		t.Fatalf("Claude/GPT eligible = %d; want the observed pool", len(claudeResult.Eligible))
	}
	if claudeResult.Eligible[0].Remaining == nil || *claudeResult.Eligible[0].Remaining != 82 {
		t.Fatalf("expected remaining 82, got %v", claudeResult.Eligible[0].Remaining)
	}
	if geminiResult := collected.ByGroup[config.AntigravityModelGroupGemini]; len(geminiResult.Eligible) != 0 {
		t.Fatalf("Gemini eligible = %#v; an unobserved pool must not become eligible", geminiResult.Eligible)
	}
}

func TestCollectFreshEvidence_FullClaudeQuotaWithoutResetTimeReplacesStaleStoreEntry(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	store, err := state.Load(context.Background(), filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatalf("load store: %v", err)
	}

	staleRem := int64(52)
	staleReset := now.Add(-1 * time.Hour)
	if err := store.MarkProbeSuccess(context.Background(), state.ProbeSuccess{
		AuthIndex:            "auth-claude-full",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           string(config.AntigravityModelGroupClaudeGPT),
		ObservedAt:           now.Add(-6 * time.Hour),
		ResetAt:              staleReset,
		Remaining:            52,
		ShortWindowResetAt:   staleReset,
		ShortWindowRemaining: &staleRem,
		LongWindowResetAt:    staleReset,
		LongWindowRemaining:  &staleRem,
	}); err != nil {
		t.Fatalf("seed stale store entry: %v", err)
	}

	body := `{
		"groups": [
			{
				"displayName": "Gemini Models",
				"description": "Models within this group: Gemini 4 Neon, Gemini 4 Carbon, Gemini 4 Hydrogen",
				"buckets": [
					{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","window":"weekly","resetTime":"2026-12-13T08:49:26Z","remainingFraction":0.6072789},
					{"bucketId":"gemini-5h","displayName":"Five Hour Limit Remaining","window":"5h","resetTime":"2026-12-09T14:25:06Z","remainingFraction":1}
				]
			},
			{
				"displayName": "Claude and GPT models",
				"description": "Models within this group: Claude Opus 5.5, Claude Sonnet 5.5",
				"buckets": [
					{"bucketId":"3p-weekly","displayName":"Weekly Limit Remaining","window":"weekly","remainingFraction":1},
					{"bucketId":"3p-5h","displayName":"Five Hour Limit Remaining","window":"5h","remainingFraction":1}
				]
			}
		]
	}`
	mock := &probeEvidenceMockHost{
		doFn: func(_ context.Context, _ host.HTTPRequest) (host.HTTPResponse, error) {
			return host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(body)}, nil
		},
	}
	client := host.NewClient(mock)

	collected, err := collectFreshEvidence(context.Background(), collectInput{
		client:         client,
		store:          store,
		credentials:    []core.Credential{{AuthIndex: "auth-claude-full", Provider: core.ProviderAntigravity}},
		authMaterials:  map[string]authMaterial{"auth-claude-full": {accessToken: "tok", projectID: "proj"}},
		now:            now,
		maxConcurrency: 1,
		sampleCapacity: 10,
	})
	if err != nil {
		t.Fatalf("collectFreshEvidence failed: %v", err)
	}

	claudeResult := collected.ByGroup[config.AntigravityModelGroupClaudeGPT]
	if len(claudeResult.Eligible) != 1 {
		t.Fatalf("Claude/GPT eligible = %d; want 1", len(claudeResult.Eligible))
	}
	ev := claudeResult.Eligible[0]
	if ev.ShortWindowRemaining == nil || *ev.ShortWindowRemaining != 100 {
		t.Fatalf("Claude short remaining = %v; want 100", ev.ShortWindowRemaining)
	}
	if ev.LongWindowRemaining == nil || *ev.LongWindowRemaining != 100 {
		t.Fatalf("Claude long remaining = %v; want 100", ev.LongWindowRemaining)
	}

	hist, ok := store.GetHistoricalEvidence("auth-claude-full", string(config.AntigravityModelGroupClaudeGPT))
	if !ok {
		t.Fatalf("expected historical evidence to be stored for full Claude quota without resetTime")
	}
	if hist.Remaining == nil || *hist.Remaining != 100 {
		t.Fatalf("stored historical remaining = %v; want 100", hist.Remaining)
	}
}
