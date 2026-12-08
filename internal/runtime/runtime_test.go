package runtime_test

import (
	"antigravity-priority/internal/apply"
	"antigravity-priority/internal/config"
	"antigravity-priority/internal/core"
	"antigravity-priority/internal/host"
	"antigravity-priority/internal/management"
	"antigravity-priority/internal/promptguard"
	"antigravity-priority/internal/provider/antigravity"
	"antigravity-priority/internal/runtime"
	"antigravity-priority/internal/state"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockHost struct {
	mu            sync.Mutex
	files         []host.AuthFile
	listResponses [][]host.AuthFile
	authDocs      map[string]host.AuthDocument
	saveCalls     int
	httpResponse  host.HTTPResponse
	httpResponses map[string]host.HTTPResponse
	httpErr       error
	httpCalls     []host.HTTPRequest
	modelsEntries []host.AuthModelsEntry
	operations    []string
	afterHTTP     func(*mockHost)
}

func newMockHost() *mockHost {
	return &mockHost{
		authDocs: make(map[string]host.AuthDocument),
		httpResponse: host.HTTPResponse{
			StatusCode: http.StatusOK,
			Body: []byte(`{
				"models": {
					"gemini-2.5-pro": {
						"quotaInfo": {
							"windows": [{
								"name": "5h",
								"remainingFraction": 0.8,
								"resetTime": "2026-08-18T17:00:00Z"
							}]
						}
					},
					"gemini-2.5-flash": {
						"quotaInfo": {
							"windows": [{
								"name": "7d",
								"remainingFraction": 0.9,
								"resetTime": "2026-08-25T12:00:00Z"
							}]
						}
					}
				}
			}`),
		},
	}
}

func (m *mockHost) ListAuthFiles(ctx context.Context) ([]host.AuthFile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.operations = append(m.operations, "host-sync")
	if len(m.listResponses) > 0 {
		files := m.listResponses[0]
		m.listResponses = m.listResponses[1:]
		return append([]host.AuthFile(nil), files...), nil
	}
	return append([]host.AuthFile(nil), m.files...), nil
}

func (m *mockHost) GetAuth(ctx context.Context, authIndex string) (host.AuthDocument, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if doc, ok := m.authDocs[authIndex]; ok {
		return doc, nil
	}
	return host.AuthDocument{
		AuthIndex: authIndex,
		JSON:      json.RawMessage(`{"access_token":"mock_token_123","project_id":"mock-project","account":"test@example.com"}`),
	}, nil
}

func (m *mockHost) GetRuntime(ctx context.Context, authIndex string) (host.RuntimeAuth, error) {
	return host.RuntimeAuth{AuthIndex: authIndex}, nil
}

func (m *mockHost) SaveAuth(ctx context.Context, name string, doc json.RawMessage) error {
	m.mu.Lock()
	m.saveCalls++
	m.mu.Unlock()
	return nil
}

func (m *mockHost) HTTPDo(ctx context.Context, req host.HTTPRequest) (host.HTTPResponse, error) {
	m.mu.Lock()
	m.httpCalls = append(m.httpCalls, req)
	m.operations = append(m.operations, "google-probe")
	hook := m.afterHTTP
	m.afterHTTP = nil
	m.mu.Unlock()
	if hook != nil {
		hook(m)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.httpErr != nil {
		return host.HTTPResponse{}, m.httpErr
	}
	if response, ok := m.httpResponses[req.URL]; ok {
		return response, nil
	}
	return m.httpResponse, nil
}

func (m *mockHost) ListAuthModels(ctx context.Context) ([]host.AuthModelsEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.modelsEntries) > 0 {
		return append([]host.AuthModelsEntry(nil), m.modelsEntries...), nil
	}
	entries := make([]host.AuthModelsEntry, 0, len(m.files))
	for _, f := range m.files {
		entries = append(entries, host.AuthModelsEntry{
			ID:        f.Name,
			AuthIndex: f.AuthIndex,
			Provider:  f.Provider,
			Models:    []string{"gemini-3.8-flash-high", "gemini-4-argon-high", "claude-sonnet-5-5-high"},
		})
	}
	return entries, nil
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (t *testClock) Now() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.now
}

func (t *testClock) Set(now time.Time) { t.mu.Lock(); t.now = now; t.mu.Unlock() }
func (t *testClock) Advance(delta time.Duration) {
	t.mu.Lock()
	t.now = t.now.Add(delta)
	t.mu.Unlock()
}

type testSleeper struct{}

func (testSleeper) Sleep(ctx context.Context, d time.Duration) error {
	return nil
}

func newTestRuntime(t *testing.T, options runtime.Options) *runtime.Runtime {
	t.Helper()
	if options.StateCachePath == "" {
		options.StateCachePath = filepath.Join(t.TempDir(), "startup-cache.json")
	}
	return runtime.New(options)
}

func TestRuntime_Handle_Register(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})
	req := []byte(`{"config_yaml":"enabled: true\ninterval: 15m\n"}`)

	respBytes := r.Handle(context.Background(), "plugin.register", req)

	var envelope struct {
		OK     bool                   `json:"ok"`
		Result runtime.RegisterResult `json:"result"`
		Error  *runtime.EnvelopeError `json:"error"`
	}

	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		t.Fatalf("unmarshal response envelope failed: %v", err)
	}

	if !envelope.OK {
		t.Fatalf("expected OK=true, got error: %+v", envelope.Error)
	}

	if envelope.Result.SchemaVersion != 7 {
		t.Errorf("expected schema_version=7, got %d", envelope.Result.SchemaVersion)
	}

	if envelope.Result.Metadata.Name != "Antigravity Priority" {
		t.Errorf("expected metadata name 'Antigravity Priority', got %q", envelope.Result.Metadata.Name)
	}

	if !envelope.Result.Capabilities["management"] {
		t.Errorf("expected management capability to be true")
	}
	if !envelope.Result.Capabilities["usage_plugin"] {
		t.Errorf("expected usage_plugin capability to be true")
	}
	if !envelope.Result.Capabilities["request_interceptor"] {
		t.Errorf("expected request_interceptor capability to be true")
	}
	if !envelope.Result.Capabilities["request_interceptor_omit_body_before"] {
		t.Errorf("expected request_interceptor_omit_body_before capability to be true")
	}

	if len(envelope.Result.Metadata.ConfigFields) != 0 {
		t.Errorf("expected Metadata.ConfigFields to remain empty, got %+v", envelope.Result.Metadata.ConfigFields)
	}

	// Legacy host schema_version=6 negotiates down cleanly.
	legacyResp := r.Handle(context.Background(), "plugin.register", []byte(`{"config_yaml":"enabled: true\n","schema_version":6}`))
	var legacyEnv struct {
		OK     bool                   `json:"ok"`
		Result runtime.RegisterResult `json:"result"`
	}
	if err := json.Unmarshal(legacyResp, &legacyEnv); err != nil {
		t.Fatal(err)
	}
	if legacyEnv.Result.SchemaVersion != 6 || legacyEnv.Result.Capabilities["request_interceptor_omit_body_before"] {
		t.Fatalf("unexpected legacy schema negotiation: %+v", legacyEnv.Result)
	}
}

func TestRuntime_Handle_Reconfigure(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})
	req := []byte(`{"config_yaml":"enabled: false\n"}`)

	respBytes := r.Handle(context.Background(), "plugin.reconfigure", req)

	var envelope struct {
		OK     bool                   `json:"ok"`
		Result runtime.RegisterResult `json:"result"`
		Error  *runtime.EnvelopeError `json:"error"`
	}

	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		t.Fatalf("unmarshal response envelope failed: %v", err)
	}

	if !envelope.OK {
		t.Fatalf("expected OK=true, got error: %+v", envelope.Error)
	}
}

func TestRuntime_Handle_Shutdown(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})

	respBytes := r.Handle(context.Background(), "plugin.shutdown", nil)

	var envelope struct {
		OK     bool                   `json:"ok"`
		Result map[string]any         `json:"result"`
		Error  *runtime.EnvelopeError `json:"error"`
	}

	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		t.Fatalf("unmarshal response envelope failed: %v", err)
	}

	if !envelope.OK {
		t.Fatalf("expected OK=true, got error: %+v", envelope.Error)
	}

	afterShutdownResp := r.Handle(context.Background(), "plugin.register", nil)
	var afterEnvelope struct {
		OK    bool                   `json:"ok"`
		Error *runtime.EnvelopeError `json:"error"`
	}
	_ = json.Unmarshal(afterShutdownResp, &afterEnvelope)
	if afterEnvelope.OK {
		t.Errorf("expected failure after shutdown, got OK=true")
	}
	if afterEnvelope.Error == nil || afterEnvelope.Error.Code != "shutdown" {
		t.Errorf("expected error code 'shutdown', got %+v", afterEnvelope.Error)
	}
}

func TestRuntime_Handle_UnknownMethod(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})
	respBytes := r.Handle(context.Background(), "unknown.method", nil)

	var envelope struct {
		OK    bool                   `json:"ok"`
		Error *runtime.EnvelopeError `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		t.Fatalf("unmarshal response envelope failed: %v", err)
	}
	if envelope.OK {
		t.Errorf("expected OK=false for unknown method")
	}
	if envelope.Error == nil || envelope.Error.Code != "unknown_method" {
		t.Errorf("expected error code 'unknown_method', got %+v", envelope.Error)
	}
}

func TestRuntime_Handle_Quiesce(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})
	type handleEnvelope struct {
		OK    bool                   `json:"ok"`
		Error *runtime.EnvelopeError `json:"error"`
	}
	decode := func(t *testing.T, raw []byte) handleEnvelope {
		t.Helper()
		var envelope handleEnvelope
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		return envelope
	}

	// Quiesce before registration is a harmless no-op.
	if envelope := decode(t, r.Handle(context.Background(), runtime.MethodPluginQuiesce, nil)); !envelope.OK {
		t.Fatalf("expected OK=true for quiesce, got error: %+v", envelope.Error)
	}

	// The host re-registers the old plugin when a replacement fails, so quiesce
	// must not make the runtime permanently unusable.
	req := []byte(`{"config_yaml":"enabled: true\ninterval: 15m\n"}`)
	if envelope := decode(t, r.Handle(context.Background(), runtime.MethodPluginRegister, req)); !envelope.OK {
		t.Fatalf("expected OK=true for register after quiesce, got error: %+v", envelope.Error)
	}

	if envelope := decode(t, r.Handle(context.Background(), runtime.MethodPluginQuiesce, nil)); !envelope.OK {
		t.Fatalf("expected OK=true for second quiesce, got error: %+v", envelope.Error)
	}
}

func TestRuntime_Handle_InvalidConfig(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})
	// Only structurally unparseable input should produce hard errors
	req := []byte(`{"config_yaml":"{invalid-json"}`)

	respBytes := r.Handle(context.Background(), "plugin.register", req)

	var envelope struct {
		OK    bool                   `json:"ok"`
		Error *runtime.EnvelopeError `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		t.Fatalf("unmarshal response envelope failed: %v", err)
	}
	if envelope.OK {
		t.Errorf("expected OK=false for invalid config")
	}
	if envelope.Error == nil || envelope.Error.Code != "invalid_config" {
		t.Errorf("expected error code 'invalid_config', got %+v", envelope.Error)
	}
}

func TestRuntime_Handle_Diagnostics(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})
	req := []byte(`{"config_yaml":"enabled: true\n"}`)

	respBytes := r.Handle(context.Background(), "plugin.register", req)

	var envelope struct {
		OK     bool                   `json:"ok"`
		Result runtime.RegisterResult `json:"result"`
		Error  *runtime.EnvelopeError `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		t.Fatalf("unmarshal response envelope failed: %v", err)
	}
	if !envelope.OK {
		t.Fatalf("expected OK=true, got error: %+v", envelope.Error)
	}

	// Diagnostics should surface runtime status
	diag, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("diagnostics failed: %v", err)
	}
	mgmt, ok := diag["management_api"].(map[string]any)
	if !ok || mgmt["status"] != "ready" {
		t.Errorf("expected management_api status ready, got %+v", diag["management_api"])
	}
}

func TestRuntime_Handle_ManagementRegister(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})
	respBytes := r.Handle(context.Background(), "management.register", nil)

	var envelope struct {
		OK     bool `json:"ok"`
		Result struct {
			Routes []struct {
				Method string `json:"Method"`
				Path   string `json:"Path"`
			} `json:"routes"`
			Resources []struct {
				Path string `json:"Path"`
				Menu string `json:"Menu"`
			} `json:"resources"`
		} `json:"result"`
	}

	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		t.Fatalf("unmarshal response failed: %v", err)
	}
	if !envelope.OK {
		t.Fatalf("expected OK=true")
	}
	if len(envelope.Result.Routes) < 3 {
		t.Errorf("expected at least 3 routes, got %d", len(envelope.Result.Routes))
	}
	if len(envelope.Result.Resources) < 1 {
		t.Errorf("expected at least 1 resource, got %d", len(envelope.Result.Resources))
	}

	hasRuntimeConfig := false
	for _, route := range envelope.Result.Routes {
		if route.Path == management.PrefixLegacyPlugin+management.PathRuntimeConfig {
			hasRuntimeConfig = true
		}
		if route.Path == management.PrefixLegacyPlugin+"/config" {
			t.Errorf("runtime config must not register CPA native plugin config path: %s", route.Path)
		}
	}
	if !hasRuntimeConfig {
		t.Errorf("expected runtime config route %q", management.PrefixLegacyPlugin+management.PathRuntimeConfig)
	}
	hasPromptGuardPreview := false
	for _, route := range envelope.Result.Routes {
		if route.Path == management.PrefixLegacyPlugin+management.PathPromptGuardPreview {
			hasPromptGuardPreview = true
		}
	}
	if !hasPromptGuardPreview {
		t.Errorf("expected prompt guard preview route %q", management.PrefixLegacyPlugin+management.PathPromptGuardPreview)
	}
}

func TestRuntime_Handle_ManagementHandle(t *testing.T) {
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "test-auth",
			AuthIndex: "auth_1",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
		},
	}

	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}
	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   clock,
		Sleeper: testSleeper{},
	})

	// 1. POST /v0/management/plugins/antigravity-priority/run with mode=probe
	mgmtReq := map[string]any{
		"Method": "POST",
		"Path":   "/v0/management/plugins/antigravity-priority/run",
		"Query":  "mode=probe",
	}
	reqBytes, _ := json.Marshal(mgmtReq)
	respBytes := r.Handle(context.Background(), "management.handle", reqBytes)

	var envelope struct {
		OK     bool                       `json:"ok"`
		Result runtime.ManagementResponse `json:"result"`
	}
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		t.Fatalf("unmarshal envelope failed: %v, raw: %s", err, string(respBytes))
	}
	if !envelope.OK {
		t.Fatalf("expected OK=true")
	}
	if envelope.Result.StatusCode != http.StatusOK {
		t.Errorf("expected status code 200, got %d", envelope.Result.StatusCode)
	}

	// 2. mode=apply is no longer a supported run mode
	mgmtReqApply := map[string]any{
		"Method": "POST",
		"Path":   "/plugins/antigravity-priority/run",
		"query":  "mode=apply",
	}
	reqApplyBytes, _ := json.Marshal(mgmtReqApply)
	respApplyBytes := r.Handle(context.Background(), "management.handle", reqApplyBytes)

	var envApply struct {
		OK     bool                       `json:"ok"`
		Result runtime.ManagementResponse `json:"result"`
	}
	if err := json.Unmarshal(respApplyBytes, &envApply); err != nil || !envApply.OK || envApply.Result.StatusCode != http.StatusBadRequest {
		t.Errorf("apply mode was not rejected: %s", string(respApplyBytes))
	}

	// 3. GET /status under resource route
	mgmtReqStatus := map[string]any{
		"Method": "GET",
		"Path":   "/v0/resource/plugins/antigravity-priority/status",
	}
	reqStatusBytes, _ := json.Marshal(mgmtReqStatus)
	respStatusBytes := r.Handle(context.Background(), "management.handle", reqStatusBytes)

	var envStatus struct {
		OK     bool                       `json:"ok"`
		Result runtime.ManagementResponse `json:"result"`
	}
	if err := json.Unmarshal(respStatusBytes, &envStatus); err != nil || !envStatus.OK || envStatus.Result.StatusCode != http.StatusOK {
		t.Errorf("status request failed: %s", string(respStatusBytes))
	}
}

func TestRuntime_SingleFlight_Conflict(t *testing.T) {
	blockChan := make(chan struct{})
	enteredChan := make(chan struct{})

	r := newTestRuntime(t, runtime.Options{
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			close(enteredChan)
			<-blockChan
			return nil
		},
	})

	go func() {
		_ = r.Probe(context.Background(), nil)
	}()

	<-enteredChan

	if err := r.Probe(context.Background(), nil); !errors.Is(err, runtime.ErrRunInProgress) {
		t.Errorf("expected ErrRunInProgress on Probe, got %v", err)
	}
	if err := r.AutoApply(context.Background()); !errors.Is(err, runtime.ErrRunInProgress) {
		t.Errorf("expected ErrRunInProgress on AutoApply, got %v", err)
	}

	close(blockChan)
}

func TestRuntime_AutoApply_Cooldown(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}
	calls := 0

	r := newTestRuntime(t, runtime.Options{
		Clock: clock,
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			calls++
			return nil
		},
	})

	// First AutoApply
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("first auto apply failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call, got %d", calls)
	}

	// Immediate second AutoApply should be throttled by interval cooldown without error
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("second auto apply failed: %v", err)
	}
	if calls != 1 {
		t.Errorf("expected cooldown to prevent second call, got %d calls", calls)
	}

	// Advance clock past 30m interval with zero requests: should stay idle and skip
	clock.Advance(31 * time.Minute)
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("idle auto apply failed: %v", err)
	}
	if calls != 1 {
		t.Errorf("expected idle skip when zero requests occurred, got %d calls", calls)
	}

	// Send frequent requests and verify AutoApply runs after cooldown
	for range 6 {
		clock.Advance(30 * time.Second)
		r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3-flash","AuthIndex":"auth-1","Failed":false}`))
	}
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("third auto apply failed: %v", err)
	}
	if calls != 2 {
		t.Errorf("expected 2 calls after frequent traffic, got %d", calls)
	}
}

func TestRuntime_AutoApply_HonorsPersistedIntervalAfterRestart(t *testing.T) {
	ctx := context.Background()
	cachePath := filepath.Join(t.TempDir(), "restart-cache.json")
	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}

	calls := 0
	first := newTestRuntime(t, runtime.Options{
		Clock:          clock,
		StateCachePath: cachePath,
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			calls++
			return nil
		},
	})
	if err := first.AutoApply(ctx); err != nil {
		t.Fatalf("first auto apply failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call before restart, got %d", calls)
	}
	if err := first.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown first runtime failed: %v", err)
	}

	// Restart 10 minutes into the 30-minute default interval: the remaining 20 minutes
	// must be honored instead of starting the schedule over.
	clock.Advance(10 * time.Minute)
	restartedCalls := 0
	restarted := newTestRuntime(t, runtime.Options{
		Clock:          clock,
		StateCachePath: cachePath,
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			restartedCalls++
			return nil
		},
	})
	defer func() {
		if err := restarted.Shutdown(ctx); err != nil {
			t.Errorf("shutdown restarted runtime failed: %v", err)
		}
	}()

	for range 6 {
		clock.Advance(20 * time.Second)
		restarted.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3-flash","AuthIndex":"auth-1","Failed":false}`))
	}
	if err := restarted.AutoApply(ctx); err != nil {
		t.Fatalf("auto apply after restart failed: %v", err)
	}
	if restartedCalls != 0 {
		t.Fatalf("expected restarted runtime to wait out the remaining interval, got %d calls", restartedCalls)
	}

	clock.Advance(21 * time.Minute)
	if err := restarted.AutoApply(ctx); err != nil {
		t.Fatalf("auto apply after interval elapsed failed: %v", err)
	}
	if restartedCalls != 1 {
		t.Fatalf("expected 1 call once the interval elapsed, got %d", restartedCalls)
	}
}

func TestRuntime_ProductionRunner_ConcurrentProbes(t *testing.T) {
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "test-account-1",
			AuthIndex: "auth_1",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
		},
		{
			Name:      "test-account-2",
			AuthIndex: "auth_2",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  90,
		},
		{
			Name:      "test-account-3",
			AuthIndex: "auth_3",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  80,
		},
	}

	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}
	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   clock,
		Sleeper: testSleeper{},
	})

	err := r.Probe(context.Background(), nil)
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}

	snap, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatalf("latest snapshot failed: %v", err)
	}
	if len(snap.Groups["gemini"].Items) != 3 {
		t.Errorf("expected 3 total items, got %d", len(snap.Groups["gemini"].Items))
	}
}

func TestRuntime_ProbeProjectsAllPoolsFromOneQuotaResponse(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{
		Name:      "dual-group-account",
		AuthIndex: "dual-group-auth",
		Provider:  string(core.ProviderAntigravity),
		Type:      string(core.CredentialTypeAntigravity),
		Priority:  100,
	}}
	mock.httpResponse.Body = []byte(`{
		"models": {
			"gemini-2.0-flash": {"modelProvider":"google","quotaInfo":{"windows":[
				{"name":"5h","remainingFraction":0.85,"resetTime":"2026-08-22T15:00:00Z"},
				{"name":"weekly","remainingFraction":0.70,"resetTime":"2026-08-29T00:00:00Z"}
			]}},
			"claude-3-5-sonnet": {"modelProvider":"anthropic","quotaInfo":{"windows":[
				{"name":"5hr","remainingFraction":0.40,"resetTime":"2026-08-22T16:00:00Z"},
				{"name":"7d","remainingFraction":0.60,"resetTime":"2026-08-29T00:00:00Z"}
			]}},
			"gemini-argon": {"modelProvider":"google","quotaInfo":{"windows":[
				{"name":"7d","remainingFraction":0.71,"resetTime":"2026-08-29T00:00:00Z"}
			]}}
		}
	}`)
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	gemini := snapshot.Groups[string(config.AntigravityModelGroupGemini)]
	claudeGPT := snapshot.Groups[string(config.AntigravityModelGroupClaudeGPT)]
	quotaCalls := 0
	for _, call := range mock.httpCalls {
		if call.URL == antigravity.RetrieveUserQuotaSummaryDailyURL {
			quotaCalls++
		}
	}
	if quotaCalls != 1 {
		t.Fatalf("quota HTTP calls = %d, want one response for all pools", quotaCalls)
	}
	if len(gemini.Items) != 1 || gemini.Items[0].R7d != 0.7 {
		t.Fatalf("gemini projection = %#v, want fresh quota data", gemini)
	}
	if len(claudeGPT.Items) != 1 || claudeGPT.Items[0].R7d != 0.6 {
		t.Fatalf("claude/gpt projection = %#v, want fresh live quota data", claudeGPT)
	}
	if mock.saveCalls != 0 {
		t.Fatalf("Probe wrote Host documents: %d saves", mock.saveCalls)
	}
}

func TestRuntime_ProbeKeepsDualWindowCountdownsAndPlanTier(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{
		Name:      "pro-account",
		AuthIndex: "pro-auth",
		Provider:  string(core.ProviderAntigravity),
		Type:      string(core.CredentialTypeAntigravity),
		Priority:  100,
	}}
	// The quota summary carries named 5h/weekly buckets, which is what the dashboard
	// needs for reset countdowns and the plan tier. Available models only reports
	// per-model fractions without window names and must never shadow it.
	mock.httpResponses = map[string]host.HTTPResponse{
		antigravity.RetrieveUserQuotaSummaryDailyURL: {
			StatusCode: http.StatusOK,
			Body: []byte(`{"groups":[{"displayName":"Gemini Models","buckets":[
				{"window":"5h","remainingFraction":0.85,"resetTime":"2026-08-22T15:00:00Z"},
				{"window":"weekly","remainingFraction":0.70,"resetTime":"2026-08-29T00:00:00Z"}
			]},{"displayName":"Gemini 4 Argon","buckets":[
				{"bucketId":"gemini-argon-wtu-weekly","window":"weekly","remainingFraction":0.71,"resetTime":"2026-08-29T00:00:00Z"}
			]},{"displayName":"Claude and GPT models","buckets":[
				{"window":"5h","remainingFraction":0.6,"resetTime":"2026-08-22T16:00:00Z"}
			]}]}`),
		},
		antigravity.LoadCodeAssistDailyURL: {
			StatusCode: http.StatusOK,
			Body:       []byte(`{"currentTier":{"id":"free-tier"},"paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`),
		},
	}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 22, 10, 0, 0, 0, time.UTC)}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	quotaCalls := 0
	for _, call := range mock.httpCalls {
		if call.URL == antigravity.RetrieveUserQuotaSummaryDailyURL {
			quotaCalls++
		}
	}
	if quotaCalls != 1 {
		t.Fatalf("quota HTTP calls = %d, want a single summary request", quotaCalls)
	}
	items := snapshot.Groups[string(config.AntigravityModelGroupGemini)].Items
	if len(items) != 1 {
		t.Fatalf("gemini items = %d, want 1", len(items))
	}
	item := items[0]
	if item.ShortWindowResetAt == nil || item.LongWindowResetAt == nil {
		t.Fatalf("reset countdowns missing: short=%v long=%v", item.ShortWindowResetAt, item.LongWindowResetAt)
	}
	if item.PlanType != string(core.PlanTypePro) {
		t.Fatalf("plan tier = %q, want %q", item.PlanType, core.PlanTypePro)
	}
	if item.R5h != 0.85 || item.R7d != 0.70 {
		t.Fatalf("quota meters = r5h %v r7d %v, want 0.85/0.70", item.R5h, item.R7d)
	}
}

func TestRuntime_ProbeUsesLoadCodeAssistTierOverWindowInference(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{
		Name:      "ultra-account",
		AuthIndex: "ultra-auth",
		Provider:  string(core.ProviderAntigravity),
		Type:      string(core.CredentialTypeAntigravity),
		Priority:  100,
	}}
	quotaBody := []byte(`{"groups":[
		{"displayName":"Gemini Models","buckets":[
			{"window":"5h","remainingFraction":0.85,"resetTime":"2026-11-11T17:00:00Z"},
			{"window":"weekly","remainingFraction":0.70,"resetTime":"2026-11-18T00:00:00Z"}
		]},
		{"displayName":"Claude and GPT models","buckets":[
			{"window":"5h","remainingFraction":0.60,"resetTime":"2026-11-11T17:00:00Z"},
			{"window":"weekly","remainingFraction":0.50,"resetTime":"2026-11-18T00:00:00Z"}
		]}
	]}`)
	mock.httpResponses = map[string]host.HTTPResponse{
		antigravity.LoadCodeAssistDailyURL: {
			StatusCode: http.StatusOK,
			Body:       []byte(`{"currentTier":{"id":"free-tier"},"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}`),
		},
		antigravity.RetrieveUserQuotaSummaryDailyURL: {
			StatusCode: http.StatusOK,
			Body:       quotaBody,
		},
	}
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: now}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	snapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := snapshot.Groups[string(config.AntigravityModelGroupGemini)].Items
	if len(items) != 1 {
		t.Fatalf("gemini items = %d; want 1", len(items))
	}
	if items[0].PlanType != string(core.PlanTypeUltra) {
		t.Fatalf("plan type = %q; want ultra from loadCodeAssist", items[0].PlanType)
	}

	loadCalls := 0
	for _, call := range mock.httpCalls {
		if call.URL == antigravity.LoadCodeAssistDailyURL {
			loadCalls++
		}
	}
	if loadCalls != 1 {
		t.Fatalf("loadCodeAssist calls = %d; want 1", loadCalls)
	}

	// A second explicit probe must refresh the tier even inside the daily cache
	// window; the overview has to reflect a subscription change immediately.
	mock.httpResponses[antigravity.LoadCodeAssistDailyURL] = host.HTTPResponse{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"paidTier":{"id":"free-tier"}}`),
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	loadCalls = 0
	for _, call := range mock.httpCalls {
		if call.URL == antigravity.LoadCodeAssistDailyURL {
			loadCalls++
		}
	}
	if loadCalls != 2 {
		t.Fatalf("loadCodeAssist calls after manual probe = %d; want 2", loadCalls)
	}
	snapshot, err = r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items = snapshot.Groups[string(config.AntigravityModelGroupGemini)].Items
	if len(items) != 1 || items[0].PlanType != string(core.PlanTypeFree) {
		t.Fatalf("plan type after refresh = %#v; want free", items)
	}
}

func TestRuntime_ProbeAndSyncHostUseTheSameLearnedCycleBurnRate(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	reset5h := now.Add(5 * time.Hour)
	reset7d := now.Add(17 * time.Hour)
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		at    time.Time
		short int64
		long  int64
	}{
		{at: now.Add(-time.Hour), short: 100, long: 100},
		{at: now.Add(-30 * time.Minute), short: 90, long: 97},
	} {
		if sample.short < 100 {
			store.RecordUsageConsumption("consistent-auth", "gemini", 800000, sample.at.Add(-time.Minute))
		}
		if err := store.MarkProbeSuccess(context.Background(), state.ProbeSuccess{
			AuthIndex:            "consistent-auth",
			Provider:             core.ProviderAntigravity,
			ModelGroup:           "gemini",
			ObservedAt:           sample.at,
			ResetAt:              reset7d,
			Remaining:            sample.long,
			ShortWindowResetAt:   reset5h,
			ShortWindowRemaining: &sample.short,
			LongWindowResetAt:    reset7d,
			LongWindowRemaining:  &sample.long,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if rate := store.GetCycleBurnRate("consistent-auth", "gemini"); rate < 0.195-1e-6 || rate > 0.195+1e-6 {
		t.Fatalf("learned cycle burn rate = %v, want 0.195", rate)
	}
	if err := store.SaveAtomic(context.Background()); err != nil {
		t.Fatal(err)
	}

	mock := newMockHost()
	mock.files = []host.AuthFile{{
		Name:      "consistent-account",
		Email:     "consistent@example.com",
		AuthIndex: "consistent-auth",
		Provider:  string(core.ProviderAntigravity),
		Type:      string(core.CredentialTypeAntigravity),
		Priority:  100,
	}}
	mock.httpResponse.Body = []byte(`{
		"models": {
			"gemini-2.5-pro": {"quotaInfo":{"windows":[
				{"name":"5h","remainingFraction":1.0,"resetTime":"2026-08-23T17:00:00Z"},
				{"name":"7d","remainingFraction":0.57,"resetTime":"2026-08-24T05:00:00Z"}
			]}}
		}
	}`)
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: now}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "enabled: true\nstate_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	probeSnapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	probeTarget := probeSnapshot.Groups["gemini"].Items[0].Target.Priority

	syncSnapshot, err := r.SyncHost(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	syncTarget := syncSnapshot.Groups["gemini"].Items[0].Target.Priority
	if probeTarget != syncTarget {
		t.Fatalf("probe target=%d and sync target=%d diverged for identical quota evidence", probeTarget, syncTarget)
	}
	if probeTarget != 100 {
		t.Fatalf("consistent learned-rate target=%d, want regular 100", probeTarget)
	}
}
func TestRuntime_SyncHostPreservesPlanType(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

	mock := newMockHost()
	mock.files = []host.AuthFile{{
		Name:      "pro-account",
		Email:     "pro@example.com",
		AuthIndex: "pro-auth",
		Provider:  string(core.ProviderAntigravity),
		Type:      string(core.CredentialTypeAntigravity),
		Priority:  100,
	}}
	mock.httpResponse.Body = []byte(`{
		"models": {
			"gemini-2.5-pro": {"quotaInfo":{"windows":[
				{"name":"5h","remainingFraction":1.0,"resetTime":"2026-08-23T17:00:00Z"},
				{"name":"7d","remainingFraction":0.90,"resetTime":"2026-08-24T05:00:00Z"}
			]}}
		}
	}`)
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: now}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "enabled: true\nstate_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}

	// 1. Probe establishes Pro plan type
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	probeSnapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if probeSnapshot.Groups["gemini"].Items[0].PlanType != "pro" {
		t.Fatalf("probe plan_type = %q; want pro", probeSnapshot.Groups["gemini"].Items[0].PlanType)
	}

	// 2. SyncHost (which simulates page reload / refresh) preserves Pro plan type
	syncSnapshot, err := r.SyncHost(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if syncSnapshot.Groups["gemini"].Items[0].PlanType != "pro" {
		t.Fatalf("sync plan_type = %q; want pro preserved from state cache", syncSnapshot.Groups["gemini"].Items[0].PlanType)
	}
}

func TestRuntime_ProductionRunner_FilteredAuthIndexes(t *testing.T) {
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "test-account-1",
			AuthIndex: "auth_1",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
		},
		{
			Name:      "test-account-2",
			AuthIndex: "auth_2",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  90,
		},
	}

	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)},
		Sleeper: testSleeper{},
	})

	// Run with only auth_1
	err := r.Probe(context.Background(), []string{"auth_1"})
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}

	snap, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatalf("latest snapshot failed: %v", err)
	}
	if len(snap.Groups["gemini"].Items) != 2 {
		t.Errorf("expected all 2 items retained in snapshot, got %d", len(snap.Groups["gemini"].Items))
	}
}

func TestRuntime_ProductionRunner_CachedEvidence(t *testing.T) {
	tempDir := t.TempDir()
	cachePath := filepath.Join(tempDir, "refresh-cache.json")

	// Pre-populate state cache with fresh entry
	store, _ := state.Load(context.Background(), cachePath)
	_ = store.MarkProbeSuccess(context.Background(), state.ProbeSuccess{
		AuthIndex:            "auth_cached",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           "gemini",
		ObservedAt:           time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC),
		ResetAt:              time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC),
		Remaining:            80,
		ShortWindowResetAt:   time.Date(2026, 8, 18, 17, 0, 0, 0, time.UTC),
		ShortWindowRemaining: ptrInt64(90),
		LongWindowResetAt:    time.Date(2026, 8, 25, 12, 0, 0, 0, time.UTC),
		LongWindowRemaining:  ptrInt64(80),
	})
	_ = store.SaveAtomic(context.Background())

	mock := newMockHost()
	mock.authDocs["auth_cached"] = host.AuthDocument{
		AuthIndex: "auth_cached",
		JSON:      json.RawMessage(`{"access_token":"mock_token_123","project_id":"mock-project","email":"test@example.com"}`),
	}
	mock.files = []host.AuthFile{
		{
			Name:      "test-account-cached",
			AuthIndex: "auth_cached",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
		},
	}
	mock.httpResponse = host.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"groups":[
		{"displayName":"Gemini Models","buckets":[
			{"window":"5h","remainingFraction":0.8,"resetTime":"2026-08-18T17:00:00Z"},
			{"window":"weekly","remainingFraction":0.9,"resetTime":"2026-08-25T12:00:00Z"}
		]},
		{"displayName":"Gemini 4 Argon","buckets":[
			{"bucketId":"gemini-argon-wtu-weekly","window":"weekly","remainingFraction":0.7,"resetTime":"2026-08-25T12:00:00Z"}
		]},
		{"displayName":"Claude and GPT models","buckets":[
			{"window":"5h","remainingFraction":0.6,"resetTime":"2026-08-18T17:00:00Z"}
		]}
	]}`)}

	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   &testClock{now: time.Date(2026, 8, 18, 12, 5, 0, 0, time.UTC)},
		Sleeper: testSleeper{},
	})
	_, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"})
	if err != nil {
		t.Fatal(err)
	}
	dyn, _ := r.GetDynamicConfig(context.Background())
	dyn.AutoApply = true
	if err := r.SetDynamicConfig(context.Background(), dyn); err != nil {
		t.Fatal(err)
	}

	for range 5 {
		r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3-flash","AuthIndex":"auth_cached","Failed":false}`))
	}
	mock.operations = nil
	// AutoApply must probe even though the cached observation is still within TTL.
	err = r.AutoApply(context.Background())
	if err != nil {
		t.Fatalf("auto apply failed: %v", err)
	}
	if len(mock.httpCalls) == 0 {
		t.Fatal("expected AutoApply to force a current-round Google probe")
	}
	if got := strings.Join(mock.operations, ","); !strings.HasPrefix(got, "host-sync,google-probe,google-probe,host-sync") {
		t.Fatalf("operation order = %s; want host-sync,plan-tier probe,quota probe,host-sync before planning/apply", got)
	}
	snapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := snapshot.Groups["gemini"].Items
	if len(items) != 1 || items[0].Identity.AuthIndex != "auth_cached" || items[0].Identity.Email != "test@example.com" {
		t.Fatalf("auto-apply snapshot identity = %+v; want full CPA identity", items)
	}
	samples, err := r.GetSamples(context.Background(), items[0].Identity.AuthIndex, "gemini")
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 2 {
		t.Fatalf("auto-apply samples = %d; want cached and current observations", len(samples))
	}
	diagnostics, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	history := diagnostics["run_history"].([]runtime.RunHistoryEntry)
	if len(history) == 0 || history[0].Kind != runtime.KindAutoApply || history[0].Trigger != string(runtime.TriggerAutoApply) {
		t.Fatalf("automatic scheduling history = %#v; want a distinct auto-apply entry", history)
	}
	if history[0].ProbeRoundID == "" {
		t.Fatalf("automatic scheduling history must retain the probe round: %#v", history[0])
	}
	latestApply, ok := diagnostics["latest_apply"].(*runtime.RunHistoryEntry)
	if !ok || latestApply == nil {
		t.Fatalf("expected latest_apply to be populated by auto_apply run, got %#v", diagnostics["latest_apply"])
	}
	if latestApply.Kind != runtime.KindAutoApply {
		t.Fatalf("latest_apply kind = %q; want %q", latestApply.Kind, runtime.KindAutoApply)
	}
}

func TestRuntime_ProbeReconcilesHostChangesBeforePlanning(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "deleted", AuthIndex: "auth-deleted", Provider: "antigravity", Priority: 50}}
	mock.afterHTTP = func(m *mockHost) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.files = []host.AuthFile{{Name: "added", AuthIndex: "auth-added", Provider: "antigravity", Priority: 77}}
	}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := snapshot.Groups["gemini"].Items
	if len(items) != 1 || items[0].AuthIndex != "auth***" || items[0].Host.Priority != 77 || items[0].Target.Priority != 0 || items[0].RoutingStatus != apply.RoutingStatusColdStart {
		t.Fatalf("post-probe snapshot items = %#v; want newly added credential with Host.Priority=77 and cold-start Target.Priority=0", items)
	}
}

func TestRuntime_ProbeUsesPostProbePriorityAndDisabledState(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "changed", AuthIndex: "auth-changed", Provider: "antigravity", Priority: 50}}
	mock.afterHTTP = func(m *mockHost) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.files[0].Priority = 77
		m.files[0].Disabled = true
	}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}

	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	snapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := snapshot.Groups["gemini"].Items
	if len(items) != 1 || items[0].Host.Priority != 77 || !items[0].Host.Disabled {
		t.Fatalf("post-probe current state = %#v; want priority=77 disabled=true", items)
	}
	if mock.saveCalls != 0 {
		t.Fatalf("Probe must not replace Host documents: %d saves", mock.saveCalls)
	}
}

func TestRuntime_ProbeStillPerformsSecondHostSyncWhenInitialInventoryIsEmpty(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.listResponses = [][]host.AuthFile{
		{},
		{{Name: "late-addition", AuthIndex: "auth-added", Provider: "antigravity", Priority: 77}},
	}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}

	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	snapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := snapshot.Groups["gemini"].Items
	if len(items) != 1 || items[0].AuthIndex != "auth***" || items[0].Host.Priority != 77 || items[0].Target.Priority != 0 || items[0].RoutingStatus != apply.RoutingStatusColdStart {
		t.Fatalf("post-probe snapshot items = %#v; want late addition with Host.Priority=77 and cold-start Target.Priority=0", items)
	}
	if got := strings.Join(mock.operations, ","); got != "host-sync,host-sync" {
		t.Fatalf("operation order = %s; want two host syncs even with empty initial inventory", got)
	}
}

func TestRuntime_ProductionRunner_PhysicalAuthJSONPath(t *testing.T) {
	tempDir := t.TempDir()
	jsonFilePath := filepath.Join(tempDir, "auth.json")
	_ = os.WriteFile(jsonFilePath, []byte(`{"access_token":"from_file_token","project_id":"file_proj"}`), 0o600)

	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "test-file-auth",
			AuthIndex: "auth_file_1",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
		},
	}
	mock.authDocs["auth_file_1"] = host.AuthDocument{
		AuthIndex: "auth_file_1",
		Path:      jsonFilePath,
	}

	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)},
		Sleeper: testSleeper{},
	})

	err := r.Probe(context.Background(), nil)
	if err != nil {
		t.Fatalf("probe with auth path failed: %v", err)
	}
}

func TestRuntime_DiagnosticsWithProbeOnlyHistoryHasNoLatestApply(t *testing.T) {
	previousDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previousDir) })

	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "probe-only", AuthIndex: "auth-probe", Provider: "antigravity", Priority: 100}}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	diagnostics, _ := r.Diagnostics(context.Background())
	latest, ok := diagnostics["latest_apply"].(*runtime.RunHistoryEntry)
	if !ok || latest != nil {
		t.Fatalf("probe-only latest_apply = %#v; want typed nil", diagnostics["latest_apply"])
	}
}

func TestRuntime_SyncHostRefreshesAllPoolsWithoutGoogleCalls(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "control", AuthIndex: "auth-control", Provider: "antigravity", Priority: 100}}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	httpCallsBefore := len(mock.httpCalls)
	snapshot, err := r.SyncHost(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Groups) != 2 {
		t.Fatalf("groups = %d; want both quota pools", len(snapshot.Groups))
	}
	if len(mock.httpCalls) != httpCallsBefore {
		t.Fatal("overview synchronization unexpectedly called Google")
	}
}

func TestRuntime_SyncHostUsesUpdatedDynamicConfig(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "control", AuthIndex: "auth-control", Provider: "antigravity", Priority: 100}}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	dynamic, err := r.GetDynamicConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dynamic.UrgencyTolerance = 0.08
	if err := r.SetDynamicConfig(context.Background(), dynamic); err != nil {
		t.Fatal(err)
	}

	snapshot, err := r.SyncHost(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Groups[string(config.AntigravityModelGroupGemini)].Items) != 1 || len(snapshot.Groups[string(config.AntigravityModelGroupClaudeGPT)].Items) != 1 {
		t.Fatalf("projection = %#v, want both canonical groups", snapshot.Groups)
	}
	if mock.saveCalls != 0 {
		t.Fatalf("SyncHost or config change wrote Host documents: %d saves", mock.saveCalls)
	}
}

func TestRuntime_ProductionRunner_ProbeFailure(t *testing.T) {
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "test-account-fail",
			AuthIndex: "auth_fail_1",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
			Disabled:  false,
		},
	}
	mock.httpResponse = host.HTTPResponse{
		StatusCode: http.StatusUnauthorized,
		Body:       []byte(`{"error": "unauthorized"}`),
	}

	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)},
		Sleeper: testSleeper{},
	})

	err := r.Probe(context.Background(), nil)
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}

	snap, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatalf("latest snapshot failed: %v", err)
	}

	activeGroup := snap.Groups["gemini"]
	if len(activeGroup.Items) != 1 {
		t.Fatalf("expected 1 item in snapshot, got %d", len(activeGroup.Items))
	}
	if activeGroup.Items[0].Target.Disabled {
		t.Errorf("failing probe must preserve the Host disabled state")
	}
	if activeGroup.Items[0].Host.Priority != 100 || activeGroup.Items[0].Target.Priority != 0 || activeGroup.Items[0].RoutingStatus != apply.RoutingStatusColdStart || !activeGroup.Items[0].ProbeFailed || !strings.Contains(activeGroup.Items[0].Reason, "probe failed") {
		t.Errorf("failing probe changed Host priority or lost cold-start/diagnostic state: %#v", activeGroup.Items[0])
	}

	outcomes := r.LastProbeOutcomes(context.Background())
	if len(outcomes) == 0 {
		t.Fatalf("expected probe outcomes to be recorded on failing probe")
	}
	foundFail := false
	for _, outcome := range outcomes {
		if outcome.AuthIndex == "auth_fail_1" {
			if outcome.Status != "failed" {
				t.Errorf("expected outcome status 'failed', got %q", outcome.Status)
			}
			if outcome.HTTPStatusCode != http.StatusUnauthorized {
				t.Errorf("expected status code %d, got %d", http.StatusUnauthorized, outcome.HTTPStatusCode)
			}
			foundFail = true
		}
	}
	if !foundFail {
		t.Errorf("auth_fail_1 not found in probe outcomes: %+v", outcomes)
	}
}

func TestRuntime_LastProbeOutcomes_SuccessAndFailure(t *testing.T) {
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "test-success",
			AuthIndex: "auth_success",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
		},
	}
	mock.httpResponse.Body = []byte(`{
		"models": {
			"gemini-2.5-pro": {
				"quotaInfo": {
					"windows": [{
						"name": "5h",
						"remainingFraction": 0.8,
						"resetTime": "2026-08-18T17:00:00Z"
					}, {
						"name": "7d",
						"remainingFraction": 0.9,
						"resetTime": "2026-08-25T12:00:00Z"
					}]
				}
			},
			"gemini-4-argon-high": {
				"quotaInfo": {
					"windows": [{
						"name": "7d",
						"remainingFraction": 0.75,
						"resetTime": "2026-08-25T12:00:00Z"
					}]
				}
			},
			"claude-3-5-sonnet": {
				"modelProvider": "anthropic",
				"quotaInfo": {
					"windows": [{
						"name": "5hr",
						"remainingFraction": 0.5,
						"resetTime": "2026-08-18T17:00:00Z"
					}, {
						"name": "7d",
						"remainingFraction": 0.6,
						"resetTime": "2026-08-25T12:00:00Z"
					}]
				}
			}
		}
	}`)
	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)},
		Sleeper: testSleeper{},
	})

	// 1. Success probe
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	successOutcomes := r.LastProbeOutcomes(context.Background())
	if len(successOutcomes) != 2 {
		t.Fatalf("expected 2 success probe outcomes, got %d", len(successOutcomes))
	}
	for _, o := range successOutcomes {
		if o.AuthIndex == "auth_success" {
			if o.Status != "success" {
				t.Errorf("expected success status for %s, got %q", o.ModelGroup, o.Status)
			}
			if o.HTTPStatusCode != http.StatusOK {
				t.Errorf("expected status 200, got %d", o.HTTPStatusCode)
			}
			if o.Error != "" {
				t.Errorf("expected empty error on success, got %q", o.Error)
			}
		}
	}

	// 2. 403 Forbidden probe
	mock.httpResponse = host.HTTPResponse{
		StatusCode: http.StatusForbidden,
		Body:       []byte(`{"error": "forbidden"}`),
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	failOutcomes := r.LastProbeOutcomes(context.Background())
	found403 := false
	for _, o := range failOutcomes {
		if o.AuthIndex == "auth_success" {
			if o.Status != "failed" {
				t.Errorf("expected failed status, got %q", o.Status)
			}
			if o.HTTPStatusCode != http.StatusForbidden {
				t.Errorf("expected status 403, got %d", o.HTTPStatusCode)
			}
			if !strings.Contains(o.Error, "403") {
				t.Errorf("expected error to mention 403, got %q", o.Error)
			}
			found403 = true
		}
	}
	if !found403 {
		t.Fatalf("did not find 403 outcome for auth_success: %+v", failOutcomes)
	}
}

func TestRuntime_TickerWorker_StartAndStop(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{
		Clock:   &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)},
		Sleeper: testSleeper{},
	})

	// Register with auto_apply = true
	req := []byte(`{"config_yaml":"enabled: true\nauto_apply: true\ninterval: 10m\n"}`)
	respBytes := r.Handle(context.Background(), "plugin.register", req)
	var env struct {
		OK bool `json:"ok"`
	}
	_ = json.Unmarshal(respBytes, &env)
	if !env.OK {
		t.Fatalf("register failed")
	}

	// Reconfigure with auto_apply = false
	reqReconf := []byte(`{"config_yaml":"enabled: true\nauto_apply: false\n"}`)
	r.Handle(context.Background(), "plugin.reconfigure", reqReconf)

	// Shutdown
	_ = r.Shutdown(context.Background())
}

func TestRuntime_Diagnostics(t *testing.T) {
	r := newTestRuntime(t, runtime.Options{})

	diag, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("diagnostics failed: %v", err)
	}
	mgmtAPI, ok := diag["management_api"].(map[string]any)
	if !ok || mgmtAPI["status"] != "ready" {
		t.Errorf("expected management_api status 'ready', got %+v", diag["management_api"])
	}
}

func TestRuntime_Diagnostics_StorageDocuments(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	r := newTestRuntime(t, runtime.Options{StateCachePath: cachePath})

	diag, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("diagnostics failed: %v", err)
	}
	storage, ok := diag["storage"].(map[string]any)
	if !ok {
		t.Fatalf("expected storage section, got %#v", diag["storage"])
	}
	files, ok := storage["files"].([]map[string]any)
	if !ok || len(files) != 4 {
		t.Fatalf("expected 4 storage documents, got %#v", storage["files"])
	}
	roles := make(map[string]bool, len(files))
	for _, file := range files {
		role, _ := file["role"].(string)
		roles[role] = true
		if path, _ := file["path"].(string); path == "" {
			t.Errorf("storage document %q has no path", role)
		}
		if exists, _ := file["exists"].(bool); !exists {
			t.Errorf("storage document %q is missing on disk", role)
		}
	}
	for _, role := range []string{"state", "runtime", "runs", "requests"} {
		if !roles[role] {
			t.Errorf("storage section missing role %q", role)
		}
	}
	if total, _ := storage["total_size_bytes"].(int64); total <= 0 {
		t.Errorf("expected positive total cache size, got %#v", storage["total_size_bytes"])
	}
}

func ptrInt64(v int64) *int64 {
	return new(v)
}

func TestRuntime_AutoApply_Paused(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}
	calls := 0
	cachePath := filepath.Join(t.TempDir(), "cache.json")

	r := newTestRuntime(t, runtime.Options{
		Clock: clock,
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			calls++
			return nil
		},
	})

	// Register with temp cache path to enable SetScheduleConfig
	_, err := r.Register(context.Background(), runtime.RegisterRequest{
		ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Pause the scheduler
	if err := r.SetScheduleConfig(context.Background(), state.ScheduleConfig{Paused: true}); err != nil {
		t.Fatal(err)
	}

	// AutoApply should be skipped when paused
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("auto apply failed: %v", err)
	}
	if calls != 0 {
		t.Errorf("expected 0 calls when paused, got %d", calls)
	}

	// Resume and verify it runs
	if err := r.SetScheduleConfig(context.Background(), state.ScheduleConfig{Paused: false}); err != nil {
		t.Fatal(err)
	}
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("auto apply after resume failed: %v", err)
	}
	if calls != 1 {
		t.Errorf("expected 1 call after resume, got %d", calls)
	}
}

func TestRuntime_GetSetScheduleConfig(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	r := newTestRuntime(t, runtime.Options{})

	_, err := r.Register(context.Background(), runtime.RegisterRequest{
		ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Default schedule config should be zero-value
	cfg, err := r.GetScheduleConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Paused {
		t.Errorf("expected zero schedule config, got %+v", cfg)
	}

	// Set and read back
	if err := r.SetScheduleConfig(context.Background(), state.ScheduleConfig{
		Paused: true,
	}); err != nil {
		t.Fatal(err)
	}

	cfg, err = r.GetScheduleConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Paused {
		t.Error("expected Paused=true")
	}

	// Verify persisted to disk and survives reload
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	diskCfg := store.GetScheduleConfig()
	if !diskCfg.Paused {
		t.Errorf("expected disk config to match, got %+v", diskCfg)
	}

	// Verify schedule config shows in diagnostics
	diag, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sched, ok := diag["scheduler"].(map[string]any)
	if !ok {
		t.Fatal("expected scheduler in diagnostics")
	}
	if sched["paused"] != true {
		t.Errorf("expected paused=true in diagnostics, got %v", sched["paused"])
	}
}

func TestRuntime_GetSetDynamicConfig(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	r := newTestRuntime(t, runtime.Options{})

	_, err := r.Register(context.Background(), runtime.RegisterRequest{
		ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Read default dynamic config
	dynCfg, err := r.GetDynamicConfig(context.Background())
	if err != nil {
		t.Fatalf("get dynamic config failed: %v", err)
	}
	if dynCfg.Interval != "30m0s" {
		t.Errorf("expected default Interval=30m0s, got %q", dynCfg.Interval)
	}
	if dynCfg.QuotaSampleCapacity != 6 {
		t.Errorf("expected default QuotaSampleCapacity=6, got %d", dynCfg.QuotaSampleCapacity)
	}

	// 2. Set updated dynamic config
	update := state.DynamicConfig{
		AutoApply:                true,
		Interval:                 "30m",
		MaxConcurrency:           8,
		UrgencyTolerance:         0.08,
		RateLimitCooldownMinutes: 5,
		QuotaSampleCapacity:      10,
		RequestHistoryLimit:      150,
		Schedule: state.ScheduleConfig{
			Paused: false,
		},
		Warmup: config.WarmupConfig{
			GeminiEnabled: true,
			GeminiModel:   "gemini-3-flash",
			ClaudeEnabled: true,
			ClaudeModel:   "claude-sonnet-5-5-high",
		},
	}
	if err := r.SetDynamicConfig(context.Background(), update); err != nil {
		t.Fatalf("set dynamic config failed: %v", err)
	}

	// 3. Verify in-memory config updated
	runtimeCfg, err := r.Config()
	if err != nil {
		t.Fatal(err)
	}
	if !runtimeCfg.AutoApply {
		t.Error("expected AutoApply=true")
	}
	if runtimeCfg.Interval != 30*time.Minute {
		t.Errorf("expected Interval=30m, got %v", runtimeCfg.Interval)
	}
	if runtimeCfg.MaxConcurrency != 8 {
		t.Errorf("expected MaxConcurrency=8, got %d", runtimeCfg.MaxConcurrency)
	}
	if runtimeCfg.QuotaSampleCapacity != 10 {
		t.Errorf("expected QuotaSampleCapacity=10, got %d", runtimeCfg.QuotaSampleCapacity)
	}
	if runtimeCfg.RequestHistoryLimit != 150 {
		t.Errorf("expected RequestHistoryLimit=150, got %d", runtimeCfg.RequestHistoryLimit)
	}
	if !runtimeCfg.Warmup.GeminiEnabled || !runtimeCfg.Warmup.ClaudeEnabled {
		t.Errorf("expected warmup enabled in runtime config, got: %+v", runtimeCfg.Warmup)
	}

	// 4. Verify disk persistence and survival across reloads
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	diskDyn, ok := store.GetDynamicConfig()
	if !ok {
		t.Fatal("expected dynamic config on disk")
	}
	if diskDyn.Interval != "30m" || diskDyn.QuotaSampleCapacity != 10 {
		t.Errorf("unexpected disk dynamic config: %+v", diskDyn)
	}
	if !diskDyn.Warmup.GeminiEnabled || diskDyn.Warmup.GeminiModel != "gemini-3-flash" {
		t.Errorf("unexpected disk warmup config: %+v", diskDyn.Warmup)
	}

	// 5. Test validation failures
	badInterval := update
	badInterval.Interval = "invalid"
	if err := r.SetDynamicConfig(context.Background(), badInterval); err == nil {
		t.Error("expected error for invalid interval")
	}

	invalidCases := []struct {
		name   string
		mutate func(*state.DynamicConfig)
	}{
		{"max_concurrency=33", func(cfg *state.DynamicConfig) { cfg.MaxConcurrency = 33 }},
		{"urgency_tolerance=0.51", func(cfg *state.DynamicConfig) { cfg.UrgencyTolerance = 0.51 }},
		{"cooldown=1441", func(cfg *state.DynamicConfig) { cfg.RateLimitCooldownMinutes = 1441 }},
	}
	for _, testCase := range invalidCases {
		t.Run(testCase.name, func(t *testing.T) {
			candidate := update
			testCase.mutate(&candidate)
			if err := r.SetDynamicConfig(context.Background(), candidate); err == nil {
				t.Fatal("expected backend validation error")
			}
		})
	}

	zeroTolerance := update
	zeroTolerance.UrgencyTolerance = 0
	if err := r.SetDynamicConfig(context.Background(), zeroTolerance); err != nil {
		t.Fatalf("zero urgency tolerance rejected: %v", err)
	}
	gotZero, _ := r.GetDynamicConfig(context.Background())
	if gotZero.UrgencyTolerance != 0 {
		t.Fatalf("zero urgency tolerance was normalized to %v", gotZero.UrgencyTolerance)
	}
}

func TestRuntime_DynamicConfig_SurvivesReconfigure(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	r := newTestRuntime(t, runtime.Options{})

	_, err := r.Register(context.Background(), runtime.RegisterRequest{
		ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Set dynamic config from UI
	if err := r.SetDynamicConfig(context.Background(), state.DynamicConfig{
		AutoApply:                true,
		Interval:                 "45m",
		MaxConcurrency:           10,
		UrgencyTolerance:         0.05,
		RateLimitCooldownMinutes: 5,
		QuotaSampleCapacity:      6,
		RequestHistoryLimit:      80,
		Schedule: state.ScheduleConfig{
			Paused: false,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// CPA calls reconfigure with minimal YAML (e.g. enabled: true)
	_, err = r.Reconfigure(context.Background(), runtime.ReconfigureRequest{
		ConfigYAML: "enabled: true\nstate_cache_path: " + filepath.ToSlash(cachePath) + "\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify runtime config preserved dynamic settings from disk
	cfg, err := r.Config()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AutoApply {
		t.Error("expected AutoApply=true to be preserved after Reconfigure")
	}
	if cfg.Interval != 45*time.Minute {
		t.Errorf("expected Interval=45m, got %v", cfg.Interval)
	}
	if cfg.MaxConcurrency != 10 {
		t.Errorf("expected MaxConcurrency=10, got %d", cfg.MaxConcurrency)
	}

	if err := r.SetScheduleConfig(context.Background(), state.ScheduleConfig{
		Paused: true,
	}); err != nil {
		t.Fatalf("set schedule config failed: %v", err)
	}
	gotDynamic, err := r.GetDynamicConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !gotDynamic.AutoApply || gotDynamic.Interval != "45m" {
		t.Fatal("schedule persistence corrupted dynamic config")
	}

	reloaded := runtime.New(runtime.Options{StateCachePath: cachePath})
	defer func() { _ = reloaded.Shutdown(context.Background()) }()
	reloadedDynamic, err := reloaded.GetDynamicConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reloadedDynamic.AutoApply || reloadedDynamic.Interval != "45m" {
		t.Fatal("dynamic config did not survive runtime reload")
	}
}

func TestRuntime_AutoApply_PluginDisabled(t *testing.T) {
	calls := 0
	r := newTestRuntime(t, runtime.Options{
		Clock: &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)},
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			calls++
			return nil
		},
	})

	// Register with enabled: false
	_, err := r.Register(context.Background(), runtime.RegisterRequest{
		ConfigYAML: "enabled: false\nauto_apply: true\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	// AutoApply must be skipped when plugin is disabled
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("auto apply failed: %v", err)
	}
	if calls != 0 {
		t.Errorf("expected 0 calls when plugin is disabled, got %d", calls)
	}
}
func TestRuntime_AutoApply_DoesNotMutateHostFiles(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{
		Name:      "auth_1",
		AuthIndex: "auth_1",
		Provider:  string(core.ProviderAntigravity),
		Type:      string(core.CredentialTypeAntigravity),
		Priority:  0,
	}}
	mock.authDocs["auth_1"] = host.AuthDocument{
		AuthIndex: "auth_1",
		Path:      filepath.Join(t.TempDir(), "auth_1.json"),
	}
	_ = os.WriteFile(mock.authDocs["auth_1"].Path, []byte(`{"access_token":"token"}`), 0o600)

	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}
	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   clock,
		Sleeper: testSleeper{},
	})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "auto_apply: true\nstate_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}

	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("auto apply failed: %v", err)
	}

	// Host priority MUST NOT be modified by auto apply
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.saveCalls != 0 {
		t.Fatalf("expected 0 host save calls during AutoApply, got %d", mock.saveCalls)
	}
	if mock.files[0].Priority != 0 {
		t.Fatalf("expected host priority to remain 0, got %d", mock.files[0].Priority)
	}
}

func TestRuntime_ProductionRunner_RespectsManuallyDisabledAccounts(t *testing.T) {
	tempDir := t.TempDir()
	authFilePath := filepath.Join(tempDir, "auth_disabled.json")
	_ = os.WriteFile(authFilePath, []byte(`{"access_token":"token_123","project_id":"proj_123","priority":50,"disabled":true}`), 0o600)

	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "manually-disabled-account",
			AuthIndex: "auth_dis",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  50,
			Disabled:  true,
		},
	}
	mock.authDocs["auth_dis"] = host.AuthDocument{
		AuthIndex: "auth_dis",
		Path:      authFilePath,
	}

	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)},
		Sleeper: testSleeper{},
	})

	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatalf("probe failed: %v", err)
	}

	// Verify file remains disabled
	updatedData, err := os.ReadFile(authFilePath)
	if err != nil {
		t.Fatalf("read file failed: %v", err)
	}
	var updatedMap map[string]any
	_ = json.Unmarshal(updatedData, &updatedMap)
	if updatedMap["disabled"] != true {
		t.Errorf("expected disabled to remain true in physical file, got %v", updatedMap["disabled"])
	}
}

func TestRuntime_UsageHandle_429Cooldown(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authFilePath := filepath.Join(t.TempDir(), "auth_429.json")
	_ = os.WriteFile(authFilePath, []byte(`{"access_token":"token_123","project_id":"proj_123","priority":100}`), 0o600)

	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "rate-limited-account",
			AuthIndex: "auth_429",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
		},
	}
	mock.authDocs["auth_429"] = host.AuthDocument{
		AuthIndex: "auth_429",
		Path:      authFilePath,
	}

	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}
	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   clock,
		Sleeper: testSleeper{},
	})

	_, err := r.Register(context.Background(), runtime.RegisterRequest{
		ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate the official CPA UsagePlugin callback for a failed request.
	eventPayload := []byte(`{"Provider":"antigravity","Model":"gemini-3.7-flash-high","AuthID":"auth_429","AuthIndex":"auth_429","Failed":true,"Failure":{"StatusCode":429,"Body":"RESOURCE_EXHAUSTED: quota rate limit exceeded"}}`)
	resBytes := r.Handle(context.Background(), runtime.MethodUsageHandle, eventPayload)

	var env struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(resBytes, &env); err != nil || !env.OK {
		t.Fatalf("expected usage event to return OK, got %s", string(resBytes))
	}
	// A first isolated 429 is observed without disrupting traffic; a repeat confirms it.
	resBytes = r.Handle(context.Background(), runtime.MethodUsageHandle, eventPayload)
	if err := json.Unmarshal(resBytes, &env); err != nil || !env.OK {
		t.Fatalf("expected repeated usage event to confirm cooldown, got %s", string(resBytes))
	}

	// 2. Verify host auth file priority was NOT mutated
	updatedData, err := os.ReadFile(authFilePath)
	if err != nil {
		t.Fatal(err)
	}
	var updatedMap map[string]any
	_ = json.Unmarshal(updatedData, &updatedMap)
	if updatedMap["priority"] != float64(100) {
		t.Errorf("expected host priority to remain untouched at 100 on 429, got %v", updatedMap["priority"])
	}

	// 3. Verify cooldown persisted in store
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	until, inCooldown := activeCooldownUntil(store, "auth_429", clock.Now())
	if !inCooldown {
		t.Fatal("expected auth_429 to be in active cooldown")
	}
	expectedUntil := clock.Now().Add(5 * time.Minute)
	if !until.Equal(expectedUntil) {
		t.Errorf("cooldown until = %v; want %v", until, expectedUntil)
	}

	// 4. Verify cooldown shows up in Diagnostics
	diag, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("diagnostics failed: %v", err)
	}
	activeCD, ok := diag["active_cooldowns"].([]map[string]any)
	if !ok || len(activeCD) != 1 {
		t.Fatalf("expected 1 active cooldown in diagnostics, got %+v", diag["active_cooldowns"])
	}
	if activeCD[0]["auth_index"] != "auth***" {
		t.Errorf("expected redacted auth_index, got %v", activeCD[0]["auth_index"])
	}
	if _, hasWarnings := diag["config_warnings"]; hasWarnings {
		t.Errorf("expected config_warnings to be purged from diagnostics")
	}
	history := diag["run_history"].([]runtime.RunHistoryEntry)
	if len(history) == 0 || history[0].Kind != runtime.KindCooldown || history[0].Succeeded != 1 {
		t.Fatalf("expected successful cooldown audit record, got %#v", history)
	}

	clock.Advance(time.Minute)
	secondResponse := r.Handle(context.Background(), runtime.MethodUsageHandle, eventPayload)
	if err := json.Unmarshal(secondResponse, &env); err != nil || !env.OK {
		t.Fatalf("expected repeated usage event to be idempotent, got %s", secondResponse)
	}
	reloaded, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := activeCooldownUntil(reloaded, "auth_429", clock.Now()); !ok || !got.Equal(expectedUntil) {
		t.Fatalf("repeated 429 extended cooldown to %v; want %v", got, expectedUntil)
	}
	diag, _ = r.Diagnostics(context.Background())
	history = diag["run_history"].([]runtime.RunHistoryEntry)
	if len(history) != 1 {
		t.Fatalf("repeated 429 created duplicate history: %#v", history)
	}

	// Expiry restoration is independent of the scheduler and Fresh Evidence.
	clock.Set(expectedUntil)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","AuthIndex":"auth_429","Failed":false}`))
	deadline := time.Now().Add(time.Second)
	for {
		reloaded, loadErr := state.Load(context.Background(), cachePath)
		if loadErr == nil && len(reloaded.GetCooldowns()) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cooldown expiry did not clear persisted cooldown")
		}
		time.Sleep(10 * time.Millisecond)
	}
	restoredData, readErr := os.ReadFile(authFilePath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var restored map[string]any
	_ = json.Unmarshal(restoredData, &restored)
	if restored["priority"] != float64(100) {
		t.Fatalf("host priority was unexpectedly modified during cooldown lifecycle: %s", restoredData)
	}
	diag, err = r.Diagnostics(context.Background())
	if err != nil {
		t.Fatalf("diagnostics failed: %v", err)
	}
	history = diag["run_history"].([]runtime.RunHistoryEntry)
	if len(history) == 0 || history[0].Kind != runtime.KindCooldownRecovery {
		t.Fatalf("expected cooldown recovery audit record, got %#v", history)
	}
}

func TestRuntime_UsageSuccessCancelsPending429(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authFilePath := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(authFilePath, []byte(`{"priority":100,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "account", AuthIndex: "auth", Provider: "antigravity", Priority: 100}}
	mock.authDocs["auth"] = host.AuthDocument{AuthIndex: "auth", Path: authFilePath}
	r := newTestRuntime(t, runtime.Options{Host: mock, StateCachePath: cachePath})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	failurePayload := []byte(`{"Provider":"antigravity","AuthIndex":"auth","Failed":true,"Failure":{"StatusCode":429}}`)
	successPayload := []byte(`{"Provider":"antigravity","AuthIndex":"auth","Failed":false}`)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, failurePayload)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, successPayload)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, failurePayload)
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.GetCooldowns()) != 0 {
		t.Fatalf("transient 429 was not cancelled by a successful request: %#v", store.GetCooldowns())
	}
	document, err := os.ReadFile(authFilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(document), `"priority":100`) {
		t.Fatalf("host priority changed unexpectedly: %s", document)
	}
}

func TestRuntime_SameModelSuccessRestoresActiveCooldownImmediately(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authFilePath := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(authFilePath, []byte(`{"priority":999,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "account", AuthIndex: "auth", Provider: "antigravity", Priority: 999}}
	mock.authDocs["auth"] = host.AuthDocument{AuthIndex: "auth", Path: authFilePath}
	r := newTestRuntime(t, runtime.Options{Host: mock})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	failurePayload := []byte(`{"Provider":"antigravity","Model":"gemini-3.7-flash-high","AuthIndex":"auth","Failed":true,"Failure":{"StatusCode":429}}`)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, failurePayload)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, failurePayload)

	// A success from another model group does not prove that Gemini recovered.
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"claude-opus-4-6-thinking","AuthIndex":"auth","Failed":false}`))
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := store.GetCooldowns()[state.CooldownKey("auth", "gemini")]; !exists {
		t.Fatalf("cross-group success incorrectly ended gemini cooldown: %#v", store.GetCooldowns())
	}
	document, err := os.ReadFile(authFilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(document), `"priority":999`) {
		t.Fatalf("host priority mutated unexpectedly: %s", document)
	}

	response := r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3.7-flash-high","AuthIndex":"auth","Failed":false}`))
	var envelope runtime.Envelope
	if err := json.Unmarshal(response, &envelope); err != nil || !envelope.OK {
		t.Fatalf("same-group recovery failed: %s", response)
	}
	document, err = os.ReadFile(authFilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(document), `"priority":999`) {
		t.Fatalf("host priority mutated unexpectedly after recovery: %s", document)
	}
	store, err = state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := store.GetCooldowns()[state.CooldownKey("auth", "gemini")]; exists {
		t.Fatal("successful recovery left an active cooldown record")
	}
}

func TestRuntime_Burst429EntersStormProtection(t *testing.T) {
	mock := newMockHost()
	for i := range 4 {
		authIndex := fmt.Sprintf("auth-%d", i)
		mock.files = append(mock.files, host.AuthFile{Name: authIndex, AuthIndex: authIndex, Provider: "antigravity", Priority: 100})
	}
	r := newTestRuntime(t, runtime.Options{Host: mock})
	for i := range 3 {
		payload := fmt.Appendf(nil, `{"Provider":"antigravity","AuthIndex":"auth-%d","Failed":true,"Failure":{"StatusCode":429}}`, i)
		response := r.Handle(context.Background(), runtime.MethodUsageHandle, payload)
		var envelope runtime.Envelope
		if err := json.Unmarshal(response, &envelope); err != nil || !envelope.OK {
			t.Fatalf("429 observation failed: %s", response)
		}
	}
	diagnostics, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	storm, ok := diagnostics["rate_limit_storm"].(map[string]any)
	if !ok || storm["active"] != true {
		t.Fatalf("expected active transient 429 storm protection, got %#v", diagnostics["rate_limit_storm"])
	}
	if pending := diagnostics["pending_429"].([]map[string]any); len(pending) != 0 {
		t.Fatalf("storm must suppress individual pending cooldowns, got %#v", pending)
	}
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3.7-flash-high","AuthIndex":"auth-0","Failed":false}`))
	diagnostics, err = r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	storm, ok = diagnostics["rate_limit_storm"].(map[string]any)
	if !ok || storm["active"] != true {
		t.Fatalf("one recovered credential must not clear a pool-wide storm: %#v", diagnostics["rate_limit_storm"])
	}
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3.7-flash-high","AuthIndex":"auth-1","Failed":false}`))
	diagnostics, err = r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	clearedStorm, _ := diagnostics["rate_limit_storm"].(map[string]any)
	if clearedStorm != nil {
		t.Fatalf("majority recovery should clear storm protection: %#v", diagnostics["rate_limit_storm"])
	}
}

func TestRuntime_Probe429TriggersCooldown(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authFilePath := filepath.Join(t.TempDir(), "auth_probe_429.json")
	if err := os.WriteFile(authFilePath, []byte(`{"access_token":"token","project_id":"project","priority":100,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "probe-429", AuthIndex: "auth-probe-429", Provider: "antigravity", Type: "antigravity", Priority: 100}}
	mock.authDocs["auth-probe-429"] = host.AuthDocument{AuthIndex: "auth-probe-429", Path: authFilePath}
	mock.httpResponse = host.HTTPResponse{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`)}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)}, Sleeper: testSleeper{}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	document, err := os.ReadFile(authFilePath)
	if err != nil {
		t.Fatal(err)
	}
	var stateAfter struct {
		Priority int `json:"priority"`
	}
	if err := json.Unmarshal(document, &stateAfter); err != nil {
		t.Fatal(err)
	}
	if stateAfter.Priority != 100 {
		t.Fatalf("host priority mutated unexpectedly: %s", document)
	}
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := store.GetCooldowns()[state.CooldownKey("auth-probe-429", "claude_gpt")]; !exists {
		t.Fatalf("probe 429 did not record cooldown: %#v", store.GetCooldowns())
	}
}

func TestRuntime_UsageHandle_429FailureIsReportedAndAudited(t *testing.T) {
	tempDir := t.TempDir()
	cachePath := filepath.Join(tempDir, "cache.json")
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "broken", AuthIndex: "auth-broken", Provider: "antigravity", Priority: 100}}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	// Replace cachePath with a directory so SaveStateAtomic fails when recording cooldown state.
	_ = os.Remove(cachePath)
	if err := os.Mkdir(cachePath, 0o755); err != nil {
		t.Fatal(err)
	}
	var envelope runtime.Envelope
	payload := []byte(`{"Provider":"antigravity","AuthIndex":"auth-broken","Failed":true,"Failure":{"StatusCode":429}}`)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, payload)
	response := r.Handle(context.Background(), runtime.MethodUsageHandle, payload)
	if err := json.Unmarshal(response, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.OK || envelope.Error == nil {
		t.Fatalf("expected qualified failure envelope, got %s", response)
	}
	diagnostics, _ := r.Diagnostics(context.Background())
	history := diagnostics["run_history"].([]runtime.RunHistoryEntry)
	if len(history) == 0 || history[0].Kind != runtime.KindCooldown || history[0].Failed != 1 {
		t.Fatalf("expected failed cooldown audit record, got %#v", history)
	}
}

func TestRuntime_UsageHandle_429WaitsForSingleFlightBoundary(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authPath := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"priority":100,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{{Name: "serial", AuthIndex: "auth-serial", Provider: "antigravity", Priority: 100}}
	mock.authDocs["auth-serial"] = host.AuthDocument{AuthIndex: "auth-serial", Path: authPath}
	started := make(chan struct{})
	release := make(chan struct{})
	r := newTestRuntime(t, runtime.Options{Host: mock, Runner: func(context.Context, runtime.TaskRequest) error {
		close(started)
		<-release
		if err := os.WriteFile(authPath, []byte(`{"priority":50,"disabled":false}`), 0o600); err != nil {
			return err
		}
		return nil
	}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	applyDone := make(chan error, 1)
	go func() { applyDone <- r.Probe(context.Background(), nil) }()
	<-started
	filterDone := make(chan []byte, 1)
	go func() {
		payload := []byte(`{"Provider":"antigravity","AuthIndex":"auth-serial","Failed":true,"Failure":{"StatusCode":429}}`)
		_ = r.Handle(context.Background(), runtime.MethodUsageHandle, payload)
		filterDone <- r.Handle(context.Background(), runtime.MethodUsageHandle, payload)
	}()
	select {
	case <-filterDone:
		t.Fatal("429 mutation escaped the Runtime single-flight boundary")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	if err := <-applyDone; err != nil {
		t.Fatal(err)
	}
	response := <-filterDone
	var envelope runtime.Envelope
	_ = json.Unmarshal(response, &envelope)
	if !envelope.OK {
		t.Fatalf("cooldown failed after serialized apply: %s", response)
	}
	finalDocument, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	var finalState struct {
		Priority int  `json:"priority"`
		Disabled bool `json:"disabled"`
	}
	if err := json.Unmarshal(finalDocument, &finalState); err != nil {
		t.Fatal(err)
	}
	if finalState.Priority != 50 || finalState.Disabled {
		t.Fatalf("final Host state was modified unexpectedly: %s", finalDocument)
	}
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := store.GetCooldowns()[state.CooldownKey("auth-serial", "gemini")]; !exists {
		t.Fatalf("429 cooldown was not recorded after single-flight boundary: %#v", store.GetCooldowns())
	}
}

func TestRuntime_MultiAccountRoundRobinConsecutive429(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authPathA := filepath.Join(t.TempDir(), "auth_a.json")
	authPathB := filepath.Join(t.TempDir(), "auth_b.json")
	if err := os.WriteFile(authPathA, []byte(`{"priority":100,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPathB, []byte(`{"priority":100,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{Name: "account_a", AuthIndex: "auth_a", Provider: "antigravity", Priority: 100},
		{Name: "account_b", AuthIndex: "auth_b", Provider: "antigravity", Priority: 100},
	}
	mock.authDocs["auth_a"] = host.AuthDocument{AuthIndex: "auth_a", Path: authPathA}
	mock.authDocs["auth_b"] = host.AuthDocument{AuthIndex: "auth_b", Path: authPathB}
	clock := &testClock{now: time.Now()}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: clock})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}

	// Step 1: Account A encounters 429 (strike 1)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","AuthIndex":"auth_a","Failed":true,"Failure":{"StatusCode":429}}`))
	docA, _ := os.ReadFile(authPathA)
	if strings.Contains(string(docA), `"priority":-1`) {
		t.Fatal("first 429 should be pending observation and not demoted yet")
	}

	// Step 2: 45 seconds elapse; in between, Account B is called and succeeds
	clock.Advance(45 * time.Second)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","AuthIndex":"auth_b","Failed":false}`))

	// Step 3: Round-robin returns to Account A after 45s, and it encounters 429 again (strike 2)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","AuthIndex":"auth_a","Failed":true,"Failure":{"StatusCode":429}}`))
	docA, _ = os.ReadFile(authPathA)
	if !strings.Contains(string(docA), `"priority":100`) {
		t.Fatalf("host priority mutated unexpectedly: %s", docA)
	}
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := store.GetCooldowns()[state.CooldownKey("auth_a", "gemini")]; !exists {
		t.Fatalf("second consecutive 429 after 45s across round-robin must trigger cooldown: %#v", store.GetCooldowns())
	}
}

func TestRuntime_429CooldownUpdatesLatestSnapshotInPlace(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authPath := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"priority":100,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{Name: "account", AuthIndex: "auth_snap", Provider: "antigravity", Priority: 100},
	}
	mock.authDocs["auth_snap"] = host.AuthDocument{AuthIndex: "auth_snap", Path: authPath}
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	seedStore, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	rem80 := int64(80)
	if err := seedStore.MarkProbeSuccess(context.Background(), state.ProbeSuccess{
		AuthIndex:            "auth_snap",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           "gemini",
		ObservedAt:           now,
		ShortWindowResetAt:   now.Add(4 * time.Hour),
		ShortWindowRemaining: &rem80,
		LongWindowResetAt:    now.Add(72 * time.Hour),
		LongWindowRemaining:  &rem80,
		PlanType:             core.PlanTypePro,
	}); err != nil {
		t.Fatal(err)
	}
	if err := seedStore.SaveAtomic(context.Background()); err != nil {
		t.Fatal(err)
	}

	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: now}, StateCachePath: cachePath})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}

	// Prime initial snapshot from cached quota evidence
	snap, err := r.SyncHost(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Groups["gemini"].Items) != 1 || snap.Groups["gemini"].Items[0].Host.Priority != 100 || snap.Groups["gemini"].Items[0].Target.Priority != 100 {
		t.Fatalf("initial snapshot = %+v, want host/target priority 100/100", snap)
	}

	// Trigger 2 consecutive 429s on auth_snap
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3.7-flash","AuthIndex":"auth_snap","Failed":true,"Failure":{"StatusCode":429}}`))
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3.7-flash","AuthIndex":"auth_snap","Failed":true,"Failure":{"StatusCode":429}}`))

	// Verify snapshot is updated in-place immediately without a Sync/Probe call
	latest, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	geminiItems := latest.Groups["gemini"].Items
	if len(geminiItems) != 1 {
		t.Fatalf("items count = %d, want 1", len(geminiItems))
	}
	if geminiItems[0].Host.Priority != 100 {
		t.Fatalf("in-place snapshot host priority = %d, want untouched 100", geminiItems[0].Host.Priority)
	}
	if geminiItems[0].Target.Priority != -1 || geminiItems[0].CooldownUntil == nil {
		t.Fatalf("in-place snapshot target = %+v, want priority -1 with cooldown_until", geminiItems[0])
	}
	if !strings.Contains(geminiItems[0].Reason, "429") {
		t.Fatalf("in-place snapshot reason = %q, want 429 cooldown", geminiItems[0].Reason)
	}

	// Send success and verify snapshot restores target priority in-place
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"antigravity","Model":"gemini-3.7-flash","AuthIndex":"auth_snap","Failed":false}`))
	recovered, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	recoveredItems := recovered.Groups["gemini"].Items
	if recoveredItems[0].Host.Priority != 100 || recoveredItems[0].Target.Priority != 100 || recoveredItems[0].CooldownUntil != nil {
		t.Fatalf("in-place recovered item = %+v, want host/target 100/100 and nil cooldown_until", recoveredItems[0])
	}
}

func TestRuntime_UsageHandle_ProviderAliases(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authPath := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"priority":100,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{Name: "account", AuthIndex: "auth_alias", Provider: "antigravity", Priority: 100},
	}
	mock.authDocs["auth_alias"] = host.AuthDocument{AuthIndex: "auth_alias", Path: authPath}
	r := newTestRuntime(t, runtime.Options{Host: mock})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}

	// Provider: "gemini" should be accepted as Antigravity usage
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"gemini","Model":"gemini-3.7-flash","AuthIndex":"auth_alias","Failed":true,"Failure":{"StatusCode":429}}`))
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, []byte(`{"Provider":"google","Model":"gemini-3.7-flash","AuthIndex":"auth_alias","Failed":true,"Failure":{"StatusCode":429}}`))

	doc, _ := os.ReadFile(authPath)
	if !strings.Contains(string(doc), `"priority":100`) {
		t.Fatalf("host priority mutated unexpectedly: %s", doc)
	}
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := store.GetCooldowns()[state.CooldownKey("auth_alias", "gemini")]; !exists {
		t.Fatalf("usage events with provider aliases 'gemini' and 'google' should trigger cooldown: %#v", store.GetCooldowns())
	}
}

func TestRuntime_ResetAllPriorities_UsesAtomicTransitionRound(t *testing.T) {
	tempDir := t.TempDir()
	cachePath := filepath.Join(tempDir, "cache.json")
	firstPath := filepath.Join(tempDir, "first.json")
	secondPath := filepath.Join(tempDir, "second.json")
	if err := os.WriteFile(firstPath, []byte(`{"priority":90,"disabled":false,"metadata":{"keep":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondPath, []byte(`{"priority":80,"disabled":true,"metadata":{"keep":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{Name: "first", AuthIndex: "reset-first", Provider: "antigravity", Priority: 90},
		{Name: "second", AuthIndex: "reset-second", Provider: "antigravity", Priority: 80, Disabled: true},
	}
	mock.authDocs["reset-first"] = host.AuthDocument{AuthIndex: "reset-first", Name: "first", Path: firstPath}
	mock.authDocs["reset-second"] = host.AuthDocument{AuthIndex: "reset-second", Name: "second", Path: secondPath}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	response, err := r.ResetAllPriorities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if response["attempted"] != 2 || response["reset_count"] != 2 || response["failed"] != 0 {
		t.Fatalf("unexpected reset response: %#v", response)
	}
	for name, path := range map[string]string{"first": firstPath, "second": secondPath} {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatal(readErr)
		}
		var state map[string]any
		if err := json.Unmarshal(data, &state); err != nil {
			t.Fatal(err)
		}
		if _, ok := state["priority"]; ok {
			t.Fatalf("%s priority was not unset: %s", name, data)
		}
		if name == "second" && state["disabled"] != true {
			t.Fatalf("reset re-enabled disabled credential: %s", data)
		}
	}
}

func TestRuntime_ResetProjectionUsesPostResetHostInventory(t *testing.T) {
	tempDir := t.TempDir()
	cachePath := filepath.Join(tempDir, "cache.json")
	firstPath := filepath.Join(tempDir, "first.json")
	secondPath := filepath.Join(tempDir, "second.json")
	if err := os.WriteFile(firstPath, []byte(`{"priority":90}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondPath, []byte(`{"priority":80}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	initial := []host.AuthFile{
		{Name: "first", AuthIndex: "post-reset-first", Provider: "antigravity", Priority: 90},
		{Name: "second", AuthIndex: "post-reset-second", Provider: "antigravity", Priority: 80},
	}
	mock.listResponses = [][]host.AuthFile{
		initial,
		{initial[0]},
	}
	mock.authDocs["post-reset-first"] = host.AuthDocument{AuthIndex: "post-reset-first", Name: "first", Path: firstPath}
	mock.authDocs["post-reset-second"] = host.AuthDocument{AuthIndex: "post-reset-second", Name: "second", Path: secondPath}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ResetAllPriorities(context.Background()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(snapshot.Groups["gemini"].Items); got != 1 {
		t.Fatalf("post-reset projection has %d items, want current Host inventory of 1", got)
	}
}

func TestRuntime_ResetAllPriorities_ContinuesAfterCredentialFailure(t *testing.T) {
	tempDir := t.TempDir()
	cachePath := filepath.Join(tempDir, "cache.json")
	goodPath := filepath.Join(tempDir, "good.json")
	if err := os.WriteFile(goodPath, []byte(`{"priority":80,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mock := newMockHost()
	mock.files = []host.AuthFile{
		{Name: "broken", AuthIndex: "reset-broken", Provider: "antigravity", Priority: 90},
		{Name: "good", AuthIndex: "reset-good", Provider: "antigravity", Priority: 80},
	}
	mock.authDocs["reset-broken"] = host.AuthDocument{AuthIndex: "reset-broken", Name: "broken", Path: filepath.Join(tempDir, "missing.json")}
	mock.authDocs["reset-good"] = host.AuthDocument{AuthIndex: "reset-good", Name: "good", Path: goodPath}
	r := newTestRuntime(t, runtime.Options{Host: mock, Clock: &testClock{now: time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)}})
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: "state_cache_path: " + filepath.ToSlash(cachePath) + "\n"}); err != nil {
		t.Fatal(err)
	}
	response, err := r.ResetAllPriorities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if response["attempted"] != 2 || response["reset_count"] != 1 || response["failed"] != 1 {
		t.Fatalf("reset did not report partial failure: %#v", response)
	}
	data, _ := os.ReadFile(goodPath)
	if strings.Contains(string(data), "priority") {
		t.Fatalf("later reset credential was not processed: %s", data)
	}
}

func TestRuntime_Diagnostics_LatestApplyTracksAutoApplyOnly(t *testing.T) {
	tempDir := t.TempDir()
	cachePath := filepath.Join(tempDir, "cache.json")
	authFilePath := filepath.Join(tempDir, "auth.json")
	_ = os.WriteFile(authFilePath, []byte(`{"access_token":"token_123","project_id":"proj_123","priority":100}`), 0o600)

	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "test-account",
			AuthIndex: "auth_1",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
		},
	}
	mock.authDocs["auth_1"] = host.AuthDocument{
		AuthIndex: "auth_1",
		Path:      authFilePath,
	}

	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}
	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   clock,
		Sleeper: testSleeper{},
	})

	if _, err := r.Register(context.Background(), runtime.RegisterRequest{
		ConfigYAML: "enabled: true\nstate_cache_path: " + filepath.ToSlash(cachePath) + "\n",
	}); err != nil {
		t.Fatal(err)
	}

	dyn, err := r.GetDynamicConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dyn.AutoApply = true
	if err := r.SetDynamicConfig(context.Background(), dyn); err != nil {
		t.Fatal(err)
	}

	// 1. Initially, no apply has run, latest_apply is nil
	diag1, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diag1["latest_apply"].(*runtime.RunHistoryEntry) != nil {
		t.Fatalf("expected nil latest_apply before any apply runs, got %#v", diag1["latest_apply"])
	}

	// 2. Run AutoApply (which results in an auto_apply history entry)
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("auto apply failed: %v", err)
	}
	diag2, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	latest2, ok := diag2["latest_apply"].(*runtime.RunHistoryEntry)
	if !ok || latest2 == nil {
		t.Fatalf("expected latest_apply to be populated after AutoApply, got %#v", diag2["latest_apply"])
	}
	if latest2.Kind != runtime.KindAutoApply {
		t.Fatalf("expected latest_apply.Kind == %q, got %q", runtime.KindAutoApply, latest2.Kind)
	}

	// 3. Probe should not overwrite latest_apply
	clock.Advance(5 * time.Minute)
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	diag3, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	latest3, ok := diag3["latest_apply"].(*runtime.RunHistoryEntry)
	if !ok || latest3 == nil {
		t.Fatalf("expected latest_apply to be preserved after Probe, got %#v", diag3["latest_apply"])
	}
	if latest3.Kind != runtime.KindAutoApply || !latest3.At.Equal(latest2.At) {
		t.Fatalf("Probe unexpectedly modified latest_apply: was %#v, now %#v", latest2, latest3)
	}
}

func TestRuntime_DisabledAccount_ProbeBypassAndSingleProbe(t *testing.T) {
	tempDir := t.TempDir()
	cachePath := filepath.Join(tempDir, "cache.json")
	authFilePath := filepath.Join(tempDir, "auth.json")
	_ = os.WriteFile(authFilePath, []byte(`{"access_token":"token_123","project_id":"proj_123","priority":100,"disabled":true}`), 0o600)

	mock := newMockHost()
	mock.files = []host.AuthFile{
		{
			Name:      "manually-disabled",
			AuthIndex: "auth_manual",
			Provider:  string(core.ProviderAntigravity),
			Type:      string(core.CredentialTypeAntigravity),
			Priority:  100,
			Disabled:  true,
		},
	}
	mock.authDocs["auth_manual"] = host.AuthDocument{AuthIndex: "auth_manual", Path: authFilePath}
	clock := &testClock{now: time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)}
	r := newTestRuntime(t, runtime.Options{
		Host:           mock,
		Clock:          clock,
		Sleeper:        testSleeper{},
		StateCachePath: cachePath,
	})

	// 1. Manually disabled account must not be auto-probed during AutoApply
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("auto apply failed: %v", err)
	}
	if len(mock.httpCalls) != 0 {
		t.Fatalf("manually disabled account must not be auto-probed during AutoApply, got %d http calls", len(mock.httpCalls))
	}

	// 2. Batch "Probe All" (nil authIndexes) must NOT probe disabled accounts
	if err := r.Probe(context.Background(), nil); err != nil {
		t.Fatalf("batch probe failed: %v", err)
	}
	if len(mock.httpCalls) != 0 {
		t.Fatalf("batch Probe All must not probe disabled accounts, got %d http calls", len(mock.httpCalls))
	}

	// 3. Explicit targeted single-credential probe allows probing on demand
	if err := r.Probe(context.Background(), []string{"auth_manual"}); err != nil {
		t.Fatalf("single probe failed: %v", err)
	}
	if len(mock.httpCalls) == 0 {
		t.Fatal("targeted single probe should allow probing disabled account on demand")
	}

	// Snapshot should retain quota metrics and reason ReasonDisabledOnHost
	snap, err := r.LatestSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := snap.Groups["gemini"].Items
	if len(items) != 1 || items[0].Reason != "disabled on host" {
		t.Fatalf("expected reason %q, got %+v", "disabled on host", items)
	}
	if !items[0].Host.Disabled || !items[0].Target.Disabled {
		t.Fatalf("expected both current and target disabled: %+v", items[0])
	}
}

func TestRuntime_StatePersistenceConsolidation_DurabilityAndRecovery(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "consolidated_cache.json")
	authPath := filepath.Join(t.TempDir(), "auth_persist.json")
	if err := os.WriteFile(authPath, []byte(`{"access_token":"token","project_id":"project","priority":10,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 9, 10, 10, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	mock := newMockHost()
	mock.files = []host.AuthFile{{
		Name:      "test-persist",
		AuthIndex: "auth_persist",
		Provider:  string(core.ProviderAntigravity),
		Type:      string(core.CredentialTypeAntigravity),
		Priority:  10,
		Disabled:  false,
	}}
	mock.authDocs["auth_persist"] = host.AuthDocument{
		AuthIndex: "auth_persist",
		Path:      authPath,
	}
	mock.httpResponse = host.HTTPResponse{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"groups":[{"displayName":"Gemini Models","buckets":[{"window":"5h","remainingFraction":0.9,"resetTime":"2026-09-10T15:00:00Z"},{"window":"7d","remainingFraction":0.95,"resetTime":"2026-09-17T15:00:00Z"}]}]}`),
	}

	r := newTestRuntime(t, runtime.Options{
		Host:    mock,
		Clock:   clock,
		Sleeper: testSleeper{},
	})

	cfgYAML := fmt.Sprintf("state_cache_path: %q\n", filepath.ToSlash(cachePath))
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: cfgYAML}); err != nil {
		t.Fatal(err)
	}
	dyn, _ := r.GetDynamicConfig(context.Background())
	dyn.AutoApply = true
	if err := r.SetDynamicConfig(context.Background(), dyn); err != nil {
		t.Fatal(err)
	}

	// 1. Run AutoApply: probes, plans, applies, and persists
	if err := r.AutoApply(context.Background()); err != nil {
		t.Fatalf("AutoApply failed: %v", err)
	}

	// 2. Verify state store file on disk is valid and captures all facets
	store, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatalf("failed to load persisted state: %v", err)
	}
	if entry, ok := store.GetEntry("auth_persist", "gemini"); !ok {
		t.Fatal("expected probe entry to be persisted")
	} else if entry.ShortWindowRemaining == nil || *entry.ShortWindowRemaining != 90 {
		t.Fatalf("expected ShortWindowRemaining=90, got %v", entry.ShortWindowRemaining)
	}
	audit, resJSON, histJSON := store.GetRuntimeSnapshot()
	if audit == "" || len(resJSON) == 0 || len(histJSON) == 0 {
		t.Fatalf("expected complete runtime snapshot in store, got audit=%q, resLen=%d, histLen=%d", audit, len(resJSON), len(histJSON))
	}

	// 3. Trigger a 429 rate limit cooldown and verify consolidated persistence
	clock.Advance(5 * time.Minute)
	eventPayload := []byte(`{"Provider":"antigravity","Model":"gemini-2.5-pro","AuthIndex":"auth_persist","Failed":true,"Failure":{"StatusCode":429,"Body":"rate limit exceeded"}}`)
	// Two 429s to confirm cooldown
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, eventPayload)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, eventPayload)

	storeAfter429, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatalf("failed to load state after 429: %v", err)
	}
	if _, inCooldown := activeCooldownUntil(storeAfter429, "auth_persist", clock.Now()); !inCooldown {
		t.Fatal("expected auth_persist to be in active cooldown in persisted state")
	}

	// 4. Send successful request during cooldown to trigger early recovery
	clock.Advance(1 * time.Minute)
	successPayload := []byte(`{"Provider":"antigravity","Model":"gemini-2.5-pro","AuthIndex":"auth_persist","Failed":false}`)
	_ = r.Handle(context.Background(), runtime.MethodUsageHandle, successPayload)
	// Wait briefly for rate limit worker deadline processing
	time.Sleep(50 * time.Millisecond)

	storeAfterRecovery, err := state.Load(context.Background(), cachePath)
	if err != nil {
		t.Fatalf("failed to load state after recovery: %v", err)
	}
	if _, inCooldown := activeCooldownUntil(storeAfterRecovery, "auth_persist", clock.Now()); inCooldown {
		t.Fatal("expected auth_persist cooldown to be removed after recovery")
	}
}

func TestRuntime_SchedulePause_PersistsAcrossRestartAndReload(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 8, 20, 14, 0, 0, 0, time.UTC)}
	cachePath := filepath.Join(t.TempDir(), "pause_persist_cache.json")
	calls := 0

	r := newTestRuntime(t, runtime.Options{
		Clock:          clock,
		StateCachePath: cachePath,
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			calls++
			return nil
		},
	})

	cfgYAML := "enabled: true\nstate_cache_path: " + filepath.ToSlash(cachePath) + "\n"
	if _, err := r.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: cfgYAML}); err != nil {
		t.Fatal(err)
	}

	// Enable auto_apply via dynamic config (creating persisted app_config on disk)
	dyn, err := r.GetDynamicConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dyn.AutoApply = true
	dyn.Schedule = state.ScheduleConfig{
		Paused: false,
	}
	if err := r.SetDynamicConfig(context.Background(), dyn); err != nil {
		t.Fatal(err)
	}

	// Pause scheduler via SetScheduleConfig (the home page pause button endpoint)
	if err := r.SetScheduleConfig(context.Background(), state.ScheduleConfig{
		Paused: true,
	}); err != nil {
		t.Fatal(err)
	}

	// GetDynamicConfig must immediately reflect Paused=true
	gotDyn, err := r.GetDynamicConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !gotDyn.Schedule.Paused {
		t.Fatalf("expected GetDynamicConfig.Schedule.Paused=true after SetScheduleConfig, got false")
	}

	// Simulate full process restart pointing to same cache file
	restarted := newTestRuntime(t, runtime.Options{
		Clock:          clock,
		StateCachePath: cachePath,
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			calls++
			return nil
		},
	})

	if _, err := restarted.Register(context.Background(), runtime.RegisterRequest{ConfigYAML: cfgYAML}); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Reconfigure(context.Background(), runtime.ReconfigureRequest{ConfigYAML: cfgYAML}); err != nil {
		t.Fatal(err)
	}

	schedAfterRestart, err := restarted.GetScheduleConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !schedAfterRestart.Paused {
		t.Fatalf("expected schedule paused=true to survive restart & reload, got false")
	}

	dynAfterRestart, err := restarted.GetDynamicConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !dynAfterRestart.Schedule.Paused {
		t.Fatalf("expected dynamicConfig.Schedule.Paused=true after restart & reload, got false")
	}

	// Verify AutoApply still skips while paused after restart
	if err := restarted.AutoApply(context.Background()); err != nil {
		t.Fatalf("AutoApply failed: %v", err)
	}
	if calls != 0 {
		t.Fatalf("expected 0 auto-apply executions while paused after restart, got %d", calls)
	}
}

func TestRuntime_ConcurrentUsageDuringProbeIsNotClobbered(t *testing.T) {
	ctx := context.Background()
	cachePath := filepath.Join(t.TempDir(), "concurrent_probe_usage.json")
	now := time.Date(2026, 8, 20, 14, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}

	seedStore, err := state.Load(ctx, cachePath)
	if err != nil {
		t.Fatal(err)
	}
	rem80 := int64(80)
	if err := seedStore.MarkProbeSuccess(ctx, state.ProbeSuccess{
		AuthIndex:            "auth-b",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           "gemini",
		ObservedAt:           now,
		ResetAt:              now.Add(120 * time.Hour),
		Remaining:            80,
		ShortWindowRemaining: &rem80,
		ShortWindowResetAt:   now.Add(4 * time.Hour),
		LongWindowRemaining:  &rem80,
		LongWindowResetAt:    now.Add(120 * time.Hour),
		PlanType:             core.PlanTypePro,
	}); err != nil {
		t.Fatal(err)
	}
	if err := seedStore.SaveAtomic(ctx); err != nil {
		t.Fatal(err)
	}

	mock := newMockHost()
	mock.files = []host.AuthFile{
		{Name: "account-a", AuthIndex: "auth-a", Provider: "antigravity", Status: "active"},
		{Name: "account-b", AuthIndex: "auth-b", Provider: "antigravity", Status: "active"},
	}
	r := newTestRuntime(t, runtime.Options{
		Host:                     mock,
		StateCachePath:           cachePath,
		Clock:                    clock,
		DisableBackgroundWorkers: true,
	})
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
	if _, err := r.Register(ctx, runtime.RegisterRequest{ConfigYAML: "enabled: true\n"}); err != nil {
		t.Fatal(err)
	}

	usageDispatched := make(chan []byte, 1)
	mock.afterHTTP = func(_ *mockHost) {
		payload := []byte(`{"Provider":"antigravity","Model":"gemini-3.8-flash-high","AuthIndex":"auth-b","Failed":false,"Detail":{"InputTokens":10000,"OutputTokens":2000,"TotalTokens":12000}}`)
		usageDispatched <- r.Handle(ctx, runtime.MethodUsageHandle, payload)
	}

	if err := r.Probe(ctx, []string{"auth-a"}); err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	resp := <-usageDispatched
	var env struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(resp, &env); err != nil || !env.OK {
		t.Fatalf("usage event failed: %s", resp)
	}

	reloaded, err := state.Load(ctx, cachePath)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := reloaded.GetEntry("auth-b", "gemini")
	if !ok {
		t.Fatal("expected auth-b gemini entry to remain persisted")
	}
	if entry.PendingWeightedTokens <= 0 || entry.EstimatedShortBurnPct <= 0 {
		t.Fatalf("concurrent usage consumption was overwritten by probe save: %+v", entry)
	}
}

func TestRuntime_Diagnostics_SchedulerRunningDuringAutoApply(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	entered := make(chan struct{})
	release := make(chan struct{})

	r := newTestRuntime(t, runtime.Options{
		Clock:                    clock,
		StateCachePath:           cachePath,
		DisableBackgroundWorkers: true,
		Runner: func(ctx context.Context, request runtime.TaskRequest) error {
			if request.Trigger == runtime.TriggerAutoApply {
				close(entered)
				<-release
			}
			return nil
		},
	})
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })

	if _, err := r.Register(context.Background(), runtime.RegisterRequest{
		ConfigYAML: "enabled: true\nauto_apply: true\nstate_cache_path: " + filepath.ToSlash(cachePath) + "\n",
	}); err != nil {
		t.Fatal(err)
	}

	beforeDiag, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	beforeSched := beforeDiag["scheduler"].(map[string]any)
	if running, ok := beforeSched["running"].(bool); !ok || running {
		t.Fatalf("expected scheduler.running=false before AutoApply, got %#v", beforeSched["running"])
	}
	if serverNow, ok := beforeSched["server_now"].(string); !ok || serverNow == "" {
		t.Fatalf("expected scheduler.server_now to be populated, got %#v", beforeSched["server_now"])
	}

	done := make(chan error, 1)
	go func() {
		done <- r.AutoApply(context.Background())
	}()

	<-entered
	duringDiag, err := r.Diagnostics(context.Background())
	if err != nil {
		close(release)
		t.Fatal(err)
	}
	duringSched := duringDiag["scheduler"].(map[string]any)
	if running, ok := duringSched["running"].(bool); !ok || !running {
		close(release)
		t.Fatalf("expected scheduler.running=true while AutoApply is executing, got %#v", duringSched["running"])
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("AutoApply failed: %v", err)
	}

	afterDiag, err := r.Diagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	afterSched := afterDiag["scheduler"].(map[string]any)
	if running, ok := afterSched["running"].(bool); !ok || running {
		t.Fatalf("expected scheduler.running=false after AutoApply completes, got %#v", afterSched["running"])
	}
}

func TestRuntime_Handle_RequestInterceptAfter(t *testing.T) {
	ctx := context.Background()
	cachePath := filepath.Join(t.TempDir(), "state.json")
	r := newTestRuntime(t, runtime.Options{StateCachePath: cachePath})

	rawPayload := []byte(`{"project":"proj-1","request":{"systemInstruction":{"parts":[{"text":"You are Claude Code, Anthropic's official CLI for Claude."}]},"contents":[{"role":"user","parts":[{"text":"You are Claude Code, Anthropic's official CLI for Claude."}]}],"tools":[{"functionDeclarations":[{"name":"bash"}]}]}}`)
	callIntercept := func(method, sourceFormat, toFormat string, body []byte) (bool, []byte) {
		t.Helper()
		reqBytes, err := json.Marshal(map[string]any{
			"SourceFormat": sourceFormat,
			"ToFormat":     toFormat,
			"Body":         body,
		})
		if err != nil {
			t.Fatal(err)
		}
		respBytes := r.Handle(ctx, method, reqBytes)
		var env struct {
			OK     bool `json:"ok"`
			Result struct {
				Body []byte `json:"Body"`
			} `json:"result"`
		}
		if err := json.Unmarshal(respBytes, &env); err != nil {
			t.Fatalf("unmarshal intercept response: %v raw=%s", err, string(respBytes))
		}
		return env.OK, env.Result.Body
	}

	// 1. Disabled by default -> pass-through empty body.
	if ok, body := callIntercept(runtime.MethodRequestInterceptAfter, "claude", "antigravity", rawPayload); !ok || len(body) != 0 {
		t.Fatalf("disabled prompt guard must pass through, got ok=%v body=%q", ok, string(body))
	}

	// 2. Enable Prompt Guard dynamically and verify hot-reload + persistence.
	dyn, err := r.GetDynamicConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dyn.PromptGuard.Enabled = true
	dyn.PromptGuard.Rules = []config.PromptGuardRule{
		{
			On:      true,
			Find:    "You are Claude Code, Anthropic's official CLI for Claude.",
			Replace: "You are a coding assistant.",
			Scope:   config.PromptGuardScopeSystem,
			Mode:    config.PromptGuardModeText,
		},
	}
	if err := r.SetDynamicConfig(ctx, dyn); err != nil {
		t.Fatal(err)
	}

	// request.intercept_before always passes through without body.
	if ok, body := callIntercept(runtime.MethodRequestInterceptBefore, "claude", "", nil); !ok || len(body) != 0 {
		t.Fatalf("intercept_before must pass through, got ok=%v body=%q", ok, string(body))
	}
	// Non-antigravity target format must pass through untouched.
	if ok, body := callIntercept(runtime.MethodRequestInterceptAfter, "claude", "claude", rawPayload); !ok || len(body) != 0 {
		t.Fatalf("non-antigravity target must pass through, got ok=%v body=%q", ok, string(body))
	}
	// Antigravity target rewrites matching systemInstruction across source formats while preserving user contents and tools.
	for _, srcFormat := range []string{"claude", "openai", "openai-response"} {
		ok, rewritten := callIntercept(runtime.MethodRequestInterceptAfter, srcFormat, "antigravity", rawPayload)
		if !ok || len(rewritten) == 0 {
			t.Fatalf("expected rewritten body for source=%s antigravity target, got ok=%v len=%d", srcFormat, ok, len(rewritten))
		}
		var decoded struct {
			Project string `json:"project"`
			Request struct {
				SystemInstruction struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"systemInstruction"`
				Contents []struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"contents"`
			} `json:"request"`
		}
		if err := json.Unmarshal(rewritten, &decoded); err != nil {
			t.Fatalf("unmarshal rewritten payload: %v", err)
		}
		if decoded.Project != "proj-1" {
			t.Fatalf("expected project preserved, got %q", decoded.Project)
		}
		if decoded.Request.SystemInstruction.Parts[0].Text != "You are a coding assistant." {
			t.Fatalf("expected rewritten systemInstruction for source=%s, got %q", srcFormat, decoded.Request.SystemInstruction.Parts[0].Text)
		}
		if decoded.Request.Contents[0].Parts[0].Text != "You are Claude Code, Anthropic's official CLI for Claude." {
			t.Fatalf("user contents must remain untouched for source=%s, got %q", srcFormat, decoded.Request.Contents[0].Parts[0].Text)
		}
		if !strings.Contains(string(rewritten), `"bash"`) {
			t.Fatalf("expected tools preserved: %s", string(rewritten))
		}
	}

	// Real CPA intercept_after also passes untranslated client-format bodies (OpenAI/Claude/Responses)
	// with ToFormat="antigravity"; verify they are detected and rewritten before upstream translation.
	untranslatedCases := []struct {
		name         string
		sourceFormat string
		body         string
		wantSystem   string
		wantUntouch  string
	}{
		{
			name:         "openai chat payload with antigravity target",
			sourceFormat: "openai",
			body:         `{"model":"gemini-3.5-flash-lite","messages":[{"role":"system","content":"You are Claude Code, Anthropic's official CLI for Claude."},{"role":"user","content":"You are Claude Code, Anthropic's official CLI for Claude."}]}`,
			wantSystem:   `"content":"You are a coding assistant."`,
			wantUntouch:  `"role":"user","content":"You are Claude Code, Anthropic's official CLI for Claude."`,
		},
		{
			name:         "claude payload with antigravity target",
			sourceFormat: "claude",
			body:         `{"system":"You are Claude Code, Anthropic's official CLI for Claude.","messages":[{"role":"user","content":"You are Claude Code, Anthropic's official CLI for Claude."}]}`,
			wantSystem:   `"system":"You are a coding assistant."`,
			wantUntouch:  `"content":"You are Claude Code, Anthropic's official CLI for Claude."`,
		},
		{
			name:         "responses payload with antigravity target",
			sourceFormat: "openai-response",
			body:         `{"instructions":"You are Claude Code, Anthropic's official CLI for Claude.","input":[{"role":"user","content":"You are Claude Code, Anthropic's official CLI for Claude."}]}`,
			wantSystem:   `"instructions":"You are a coding assistant."`,
			wantUntouch:  `"content":"You are Claude Code, Anthropic's official CLI for Claude."`,
		},
		{
			name:         "claude block array payload with antigravity target",
			sourceFormat: "claude",
			body:         `{"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude.","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"You are Claude Code, Anthropic's official CLI for Claude."}]}`,
			wantSystem:   `"text":"You are a coding assistant."`,
			wantUntouch:  `"content":"You are Claude Code, Anthropic's official CLI for Claude."`,
		},
		{
			name:         "gemini payload with antigravity target",
			sourceFormat: "gemini",
			body:         `{"systemInstruction":{"parts":[{"text":"You are Claude Code, Anthropic's official CLI for Claude."}]},"contents":[{"role":"user","parts":[{"text":"You are Claude Code, Anthropic's official CLI for Claude."}]}]}`,
			wantSystem:   `"systemInstruction":{"parts":[{"text":"You are a coding assistant."}]}`,
			wantUntouch:  `"role":"user","parts":[{"text":"You are Claude Code, Anthropic's official CLI for Claude."}]`,
		},
		{
			name:         "interactions string system_instruction with antigravity target",
			sourceFormat: "interactions",
			body:         `{"system_instruction":"You are Claude Code, Anthropic's official CLI for Claude.","input":"You are Claude Code, Anthropic's official CLI for Claude."}`,
			wantSystem:   `"system_instruction":"You are a coding assistant."`,
			wantUntouch:  `"input":"You are Claude Code, Anthropic's official CLI for Claude."`,
		},
	}
	for _, tc := range untranslatedCases {
		ok, rewritten := callIntercept(runtime.MethodRequestInterceptAfter, tc.sourceFormat, "antigravity", []byte(tc.body))
		if !ok || len(rewritten) == 0 {
			t.Fatalf("%s: expected rewritten body, got ok=%v len=%d", tc.name, ok, len(rewritten))
		}
		got := string(rewritten)
		if !strings.Contains(got, tc.wantSystem) {
			t.Fatalf("%s: expected %q in %s", tc.name, tc.wantSystem, got)
		}
		if !strings.Contains(got, tc.wantUntouch) {
			t.Fatalf("%s: user content must remain untouched (%q) in %s", tc.name, tc.wantUntouch, got)
		}
	}

	// Diagnostics reflect counters.
	diag, err := r.Diagnostics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pgDiag := diag["prompt_guard"].(map[string]any)
	if pgDiag["enabled"] != true || pgDiag["rewritten_requests"].(int64) != 9 || pgDiag["rewritten_hits"].(int64) != 9 {
		t.Fatalf("unexpected prompt_guard diagnostics: %#v", pgDiag)
	}

	// 3. Reloading runtime from disk restores persisted prompt_guard settings.
	if err := r.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	r2 := newTestRuntime(t, runtime.Options{StateCachePath: cachePath})
	dyn2, err := r2.GetDynamicConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !dyn2.PromptGuard.Enabled || len(dyn2.PromptGuard.Rules) != 1 {
		t.Fatalf("expected persisted prompt_guard restored after restart, got %+v", dyn2.PromptGuard)
	}
}

func activeCooldownUntil(store *state.Store, authIndex string, now time.Time) (time.Time, bool) {
	for _, entry := range store.GetCooldowns() {
		if entry.AuthIndex == authIndex && now.Before(entry.CooldownUntil) {
			return entry.CooldownUntil, true
		}
	}
	return time.Time{}, false
}
func TestRuntime_PromptGuardSyncEndToEnd(t *testing.T) {
	ctx := context.Background()
	var remotePayload atomic.Value
	remotePayload.Store(`{
		"version": 1,
		"phrases": [
			{"find": "remote trigger 1", "replace": "safe 1", "mode": "text"},
			{"find": "remote trigger 2", "replace": "safe 2", "mode": "text"}
		]
	}`)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(remotePayload.Load().(string)))
	}))
	defer ts.Close()

	cachePath := filepath.Join(t.TempDir(), "state.json")
	r := newTestRuntime(t, runtime.Options{
		StateCachePath: cachePath,
		HTTPClient:     ts.Client(),
	})

	// 1. Initial config has 0 rules. Add a custom user rule.
	dyn, err := r.GetDynamicConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(dyn.PromptGuard.Rules) != 0 {
		t.Fatalf("expected 0 default rules, got %d", len(dyn.PromptGuard.Rules))
	}
	dyn.PromptGuard.Enabled = true
	dyn.PromptGuard.Rules = []config.PromptGuardRule{
		{
			On:      true,
			Find:    "user private instruction",
			Replace: "clean user instruction",
			Scope:   config.PromptGuardScopeSystem,
			Mode:    config.PromptGuardModeText,
			Custom:  true,
		},
	}
	if err := r.SetDynamicConfig(ctx, dyn); err != nil {
		t.Fatal(err)
	}

	// 2. Sync from mock remote server.
	rules, summary, err := r.SyncPromptGuard(ctx, ts.URL)
	if err != nil {
		t.Fatalf("sync prompt guard: %v", err)
	}
	if summary.PreservedCustom != 1 || summary.Added != 2 || summary.Deleted != 0 {
		t.Fatalf("unexpected sync summary: %+v", summary)
	}
	if len(rules) != 3 {
		t.Fatalf("expected 3 total rules (1 custom + 2 remote), got %d", len(rules))
	}
	if !rules[0].Custom || rules[0].Find != "user private instruction" {
		t.Fatalf("expected custom rule at index 0 preserved, got %+v", rules[0])
	}
	if rules[1].Custom || rules[1].Find != "remote trigger 1" {
		t.Fatalf("expected remote rule 1 at index 1, got %+v", rules[1])
	}

	// 3. Verify hot-reloaded engine rewrites both custom and remote phrases.
	previewRes, err := r.PreviewPromptGuard(ctx, promptguard.PreviewRequest{
		Input:  "user private instruction and remote trigger 1",
		Format: "text",
	})
	if err != nil {
		t.Fatal(err)
	}
	if previewRes.TotalHits != 2 {
		t.Fatalf("expected 2 hits, got %d (output: %q)", previewRes.TotalHits, previewRes.Output)
	}
	if !strings.Contains(previewRes.Output, "clean user instruction") || !strings.Contains(previewRes.Output, "safe 1") {
		t.Fatalf("unexpected rewritten output: %s", previewRes.Output)
	}

	// 4. Remote removes remote trigger 1 and updates remote trigger 2 -> diff sync.
	remotePayload.Store(`{
		"version": 2,
		"phrases": [
			{"find": "remote trigger 2", "replace": "safe 2 updated", "mode": "text"}
		]
	}`)

	rules2, summary2, err := r.SyncPromptGuard(ctx, ts.URL)
	if err != nil {
		t.Fatalf("second sync prompt guard: %v", err)
	}
	if summary2.PreservedCustom != 1 || summary2.Deleted != 1 || summary2.Updated != 1 {
		t.Fatalf("unexpected second sync summary: %+v", summary2)
	}
	if len(rules2) != 2 {
		t.Fatalf("expected 2 total rules (1 custom + 1 remote), got %d", len(rules2))
	}
	if !rules2[0].Custom || rules2[0].Find != "user private instruction" {
		t.Fatalf("expected custom rule still preserved, got %+v", rules2[0])
	}
	if rules2[1].Find != "remote trigger 2" || rules2[1].Replace != "safe 2 updated" {
		t.Fatalf("expected remote trigger 2 updated, got %+v", rules2[1])
	}
}

func TestRuntime_UsageHandleUpdatesLatestSnapshotQuotaImmediately(t *testing.T) {
	ctx := context.Background()
	clock := &testClock{now: time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)}
	cachePath := filepath.Join(t.TempDir(), "cache.json")
	authPath := filepath.Join(t.TempDir(), "auth-live.json")
	if err := os.WriteFile(authPath, []byte(`{"email":"live-user@example.com","priority":10,"disabled":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	seedStore, err := state.Load(ctx, cachePath)
	if err != nil {
		t.Fatal(err)
	}
	shortReset := clock.now.Add(4 * time.Hour)
	longReset := clock.now.Add(72 * time.Hour)
	remShort := int64(80)
	remLong := int64(90)
	claudeShort := int64(70)
	claudeLong := int64(85)
	if err := seedStore.MarkProbeSuccess(ctx, state.ProbeSuccess{
		AuthIndex:            "auth-live",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           "gemini",
		ObservedAt:           clock.now,
		ResetAt:              shortReset,
		Remaining:            remShort,
		ShortWindowResetAt:   shortReset,
		ShortWindowRemaining: &remShort,
		LongWindowResetAt:    longReset,
		LongWindowRemaining:  &remLong,
		PlanType:             core.PlanTypePro,
	}); err != nil {
		t.Fatal(err)
	}
	if err := seedStore.MarkProbeSuccess(ctx, state.ProbeSuccess{
		AuthIndex:            "auth-live",
		Provider:             core.ProviderAntigravity,
		ModelGroup:           "claude_gpt",
		ObservedAt:           clock.now,
		ResetAt:              shortReset,
		Remaining:            claudeShort,
		ShortWindowResetAt:   shortReset,
		ShortWindowRemaining: &claudeShort,
		LongWindowResetAt:    longReset,
		LongWindowRemaining:  &claudeLong,
		PlanType:             core.PlanTypePro,
	}); err != nil {
		t.Fatal(err)
	}
	if err := seedStore.SaveAtomic(ctx); err != nil {
		t.Fatal(err)
	}

	mock := newMockHost()
	mock.files = []host.AuthFile{
		{Name: "live-account", AuthIndex: "auth-live", Provider: "antigravity", Status: "active"},
	}
	mock.authDocs["auth-live"] = host.AuthDocument{AuthIndex: "auth-live", Path: authPath}
	mock.modelsEntries = []host.AuthModelsEntry{
		{ID: "auth-live", AuthIndex: "auth-live", Provider: "antigravity", Models: []string{"gemini-3.8-flash-high", "claude-sonnet-5-5-high"}},
	}

	r := newTestRuntime(t, runtime.Options{
		Host:                     mock,
		StateCachePath:           cachePath,
		Clock:                    clock,
		DisableBackgroundWorkers: true,
	})
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
	if _, err := r.Register(ctx, runtime.RegisterRequest{ConfigYAML: "enabled: true\n"}); err != nil {
		t.Fatal(err)
	}

	initialSnap, err := r.SyncHost(ctx)
	if err != nil {
		t.Fatalf("SyncHost failed: %v", err)
	}
	initialGemini := initialSnap.Groups["gemini"].Items[0]
	if initialGemini.ShortWindowRemaining == nil || *initialGemini.ShortWindowRemaining != 80 {
		t.Fatalf("initial gemini 5h = %v, want 80", initialGemini.ShortWindowRemaining)
	}
	if initialGemini.Identity.Email != "live-user@example.com" {
		t.Fatalf("initial enriched email = %q, want live-user@example.com", initialGemini.Identity.Email)
	}

	clock.Advance(30 * time.Second)
	// Default Gemini TokensPerShortPct = 80,000; 160,000 weighted tokens = 2% short burn -> 78% remaining
	payload := []byte(`{"Provider":"antigravity","Model":"gemini-3.8-flash-high","AuthIndex":"auth-live","Failed":false,"Detail":{"InputTokens":160000,"OutputTokens":0,"TotalTokens":160000}}`)
	resp := r.Handle(ctx, runtime.MethodUsageHandle, payload)
	var env runtime.Envelope
	if err := json.Unmarshal(resp, &env); err != nil || !env.OK {
		t.Fatalf("usage event failed: %s", resp)
	}

	updatedSnap, err := r.LatestSnapshot(ctx)
	if err != nil {
		t.Fatalf("LatestSnapshot failed: %v", err)
	}
	geminiItem := updatedSnap.Groups["gemini"].Items[0]
	if geminiItem.ShortWindowRemaining == nil || *geminiItem.ShortWindowRemaining != 78 {
		t.Fatalf("LatestSnapshot gemini ShortWindowRemaining = %v, want 78", geminiItem.ShortWindowRemaining)
	}
	if geminiItem.QuotaWindows.Gemini5h.Remaining == nil || *geminiItem.QuotaWindows.Gemini5h.Remaining != 78 {
		t.Fatalf("LatestSnapshot QuotaWindows.Gemini5h.Remaining = %v, want 78", geminiItem.QuotaWindows.Gemini5h.Remaining)
	}
	if geminiItem.EstimatedShortBurnPct < 1.99 || geminiItem.EstimatedShortBurnPct > 2.01 {
		t.Fatalf("LatestSnapshot EstimatedShortBurnPct = %v, want ~2.0", geminiItem.EstimatedShortBurnPct)
	}
	if geminiItem.Identity.Email != "live-user@example.com" {
		t.Fatalf("enriched email lost after usage sync: got %q", geminiItem.Identity.Email)
	}
	if len(geminiItem.SupportedModels) != 2 {
		t.Fatalf("supported models lost after usage sync: got %v", geminiItem.SupportedModels)
	}

	// Cross-pool view (claude_gpt card) also mirrors updated Gemini5h in QuotaWindows
	claudeItem := updatedSnap.Groups["claude_gpt"].Items[0]
	if claudeItem.QuotaWindows.Gemini5h.Remaining == nil || *claudeItem.QuotaWindows.Gemini5h.Remaining != 78 {
		t.Fatalf("claude_gpt QuotaWindows.Gemini5h.Remaining = %v, want 78", claudeItem.QuotaWindows.Gemini5h.Remaining)
	}
	if claudeItem.EstimatedShortBurnPct != 0 {
		t.Fatalf("claude_gpt EstimatedShortBurnPct = %v, want 0", claudeItem.EstimatedShortBurnPct)
	}
}
