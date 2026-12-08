package antigravity

import (
	"encoding/json"
	"testing"
	"time"

	"antigravity-priority/internal/core"
)

func TestParseAvailableModels_DualWindow(t *testing.T) {
	raw := []byte(`{
		"models": {
			"gemini-2.0-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"windows": [
						{
							"name": "5h",
							"remainingFraction": 0.85,
							"resetTime": "2026-08-17T15:00:00Z"
						},
						{
							"name": "weekly",
							"remainingFraction": 0.70,
							"resetTime": "2026-08-24T00:00:00Z"
						}
					]
				}
			},
			"claude-3-5-sonnet": {
				"modelProvider": "anthropic",
				"quotaInfo": {
					"windows": [
						{
							"name": "5hr",
							"remainingFraction": 0.40,
							"resetTime": "2026-08-17T16:00:00Z"
						},
						{
							"name": "7d",
							"remainingFraction": 0.60,
							"resetTime": "2026-08-24T00:00:00Z"
						}
					]
				}
			}
		}
	}`)

	now := time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC)

	// Test Gemini group
	geminiResult := ParseAvailableModels(raw, now, ModelGroupGemini)
	if geminiResult.Status != StatusReady {
		t.Fatalf("expected gemini StatusReady, got %v (err: %v)", geminiResult.Status, geminiResult.Error)
	}
	if geminiResult.PlanType != core.PlanTypePro {
		t.Errorf("expected PlanTypePro, got %v", geminiResult.PlanType)
	}
	if geminiResult.Window != WindowFiveHour {
		t.Errorf("expected effective WindowFiveHour, got %v", geminiResult.Window)
	}
	if geminiResult.Remaining == nil || *geminiResult.Remaining != 85 {
		t.Errorf("expected Remaining=85, got %v", geminiResult.Remaining)
	}
	if geminiResult.ShortWindowRemaining == nil || *geminiResult.ShortWindowRemaining != 85 {
		t.Errorf("expected ShortWindowRemaining=85, got %v", geminiResult.ShortWindowRemaining)
	}
	if geminiResult.ShortWindowResetAt == nil || geminiResult.ShortWindowResetAt.Format(time.RFC3339) != "2026-08-17T15:00:00Z" {
		t.Errorf("expected ShortWindowResetAt 2026-08-17T15:00:00Z, got %v", geminiResult.ShortWindowResetAt)
	}
	if geminiResult.LongWindowRemaining == nil || *geminiResult.LongWindowRemaining != 70 {
		t.Errorf("expected LongWindowRemaining=70, got %v", geminiResult.LongWindowRemaining)
	}
	if geminiResult.LongWindowResetAt == nil || geminiResult.LongWindowResetAt.Format(time.RFC3339) != "2026-08-24T00:00:00Z" {
		t.Errorf("expected LongWindowResetAt 2026-08-24T00:00:00Z, got %v", geminiResult.LongWindowResetAt)
	}

	// Test Claude GPT group
	claudeResult := ParseAvailableModels(raw, now, ModelGroupClaudeGPT)
	if claudeResult.Status != StatusReady {
		t.Fatalf("expected claude StatusReady, got %v (err: %v)", claudeResult.Status, claudeResult.Error)
	}
	if claudeResult.Remaining == nil || *claudeResult.Remaining != 40 {
		t.Errorf("expected Remaining=40, got %v", claudeResult.Remaining)
	}
	if claudeResult.ShortWindowRemaining == nil || *claudeResult.ShortWindowRemaining != 40 {
		t.Errorf("expected ShortWindowRemaining=40, got %v", claudeResult.ShortWindowRemaining)
	}
	if claudeResult.LongWindowRemaining == nil || *claudeResult.LongWindowRemaining != 60 {
		t.Errorf("expected LongWindowRemaining=60, got %v", claudeResult.LongWindowRemaining)
	}
}

func TestParseQuotaSummary_UsesOfficialGroupBuckets(t *testing.T) {
	raw := []byte(`{
		"groups": [
			{
				"displayName": "Gemini Models",
				"description": "Shared quota for Gemini models",
				"buckets": [
					{"bucketId":"gemini-5h","displayName":"5 hour","window":"5h","remainingFraction":0.914,"resetTime":"2026-08-24T15:00:00Z"},
					{"bucketId":"gemini-7d","displayName":"Weekly","window":"7d","remainingFraction":0.556,"resetTime":"2026-08-31T00:00:00Z"}
				]
			},
			{
				"displayName": "Claude and GPT Models",
				"description": "Shared quota for Claude and GPT models",
				"buckets": [
					{"bucketId":"claude-5h","window":"5h","remainingFraction":0.754,"resetTime":"2026-08-24T16:00:00Z"},
					{"bucketId":"claude-7d","window":"7d","remainingFraction":0.245,"resetTime":"2026-08-31T00:00:00Z"}
				]
			}
		]
	}`)

	now := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)
	gemini := ParseAvailableModels(raw, now, ModelGroupGemini)
	claude := ParseAvailableModels(raw, now, ModelGroupClaudeGPT)

	if gemini.ShortWindowRemaining == nil || *gemini.ShortWindowRemaining != 91 || gemini.LongWindowRemaining == nil || *gemini.LongWindowRemaining != 56 {
		t.Fatalf("Gemini group buckets = short %v long %v; want 91/56", gemini.ShortWindowRemaining, gemini.LongWindowRemaining)
	}
	if claude.ShortWindowRemaining == nil || *claude.ShortWindowRemaining != 75 || claude.LongWindowRemaining == nil || *claude.LongWindowRemaining != 25 {
		t.Fatalf("Claude/GPT group buckets = short %v long %v; want 75/25", claude.ShortWindowRemaining, claude.LongWindowRemaining)
	}
}

func TestParseQuotaSummary_PrefersCanonicalGroupBuckets(t *testing.T) {
	raw := []byte(`{
		"models": {
			"gemini-legacy": {"quotaInfo":{"windows":[
				{"name":"5h","remainingFraction":0.10,"resetTime":"2026-08-24T15:00:00Z"},
				{"name":"7d","remainingFraction":0.20,"resetTime":"2026-08-31T00:00:00Z"}
			]}}
		},
		"groups": [{
			"displayName":"Gemini Models",
			"buckets":[
				{"window":"5h","remainingFraction":0.91,"resetTime":"2026-08-24T15:00:00Z"},
				{"window":"7d","remainingFraction":0.56,"resetTime":"2026-08-31T00:00:00Z"}
			]
		}]
	}`)

	result := ParseAvailableModels(raw, time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC), ModelGroupGemini)
	if result.ShortWindowRemaining == nil || *result.ShortWindowRemaining != 91 || result.LongWindowRemaining == nil || *result.LongWindowRemaining != 56 {
		t.Fatalf("canonical group buckets were not authoritative: short %v long %v", result.ShortWindowRemaining, result.LongWindowRemaining)
	}
}

func TestParseAvailableModels_WeeklyOnlyFree(t *testing.T) {
	raw := []byte(`{
		"models": {
			"gemini-2.0-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"windows": [
						{
							"name": "weekly",
							"remainingFraction": 0.50,
							"resetTime": "2026-08-24T00:00:00Z"
						}
					]
				}
			}
		}
	}`)

	now := time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC)
	result := ParseAvailableModels(raw, now, ModelGroupGemini)
	if result.Status != StatusReady {
		t.Fatalf("expected StatusReady, got %v", result.Status)
	}
	if result.PlanType != core.PlanTypeFree {
		t.Errorf("expected PlanTypeFree, got %v", result.PlanType)
	}
	if result.Window != WindowWeekly {
		t.Errorf("expected WindowWeekly, got %v", result.Window)
	}
	if result.Remaining == nil || *result.Remaining != 50 {
		t.Errorf("expected Remaining=50, got %v", result.Remaining)
	}
	if result.ShortWindowRemaining != nil {
		t.Errorf("expected nil ShortWindowRemaining, got %v", result.ShortWindowRemaining)
	}
	if result.LongWindowRemaining == nil || *result.LongWindowRemaining != 50 {
		t.Errorf("expected LongWindowRemaining=50, got %v", result.LongWindowRemaining)
	}
}

func TestParseAvailableModels_BucketsAndGroups(t *testing.T) {
	raw := []byte(`{
		"buckets": [
			{
				"modelId": "gemini-1.5-pro",
				"window": "5 hours",
				"remainingFraction": 90,
				"resetTime": 1723906800
			}
		],
		"groups": [
			{
				"displayName": "Claude and GPT Models",
				"description": "Shared quota for Claude and GPT",
				"buckets": [
					{
						"modelId": "claude-group-bucket",
						"window": "weekly",
						"remainingFraction": "0.45",
						"resetTime": "2026-08-24 00:00:00"
					}
				]
			}
		]
	}`)

	now := time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC)

	// Gemini from top-level buckets
	geminiResult := ParseAvailableModels(raw, now, ModelGroupGemini)
	if geminiResult.Status != StatusReady {
		t.Fatalf("expected gemini StatusReady, got %v", geminiResult.Status)
	}
	if geminiResult.Remaining == nil || *geminiResult.Remaining != 90 {
		t.Errorf("expected Remaining=90, got %v", geminiResult.Remaining)
	}
	if geminiResult.Window != WindowFiveHour {
		t.Errorf("expected WindowFiveHour, got %v", geminiResult.Window)
	}

	// Claude from groups
	claudeResult := ParseAvailableModels(raw, now, ModelGroupClaudeGPT)
	if claudeResult.Status != StatusReady {
		t.Fatalf("expected claude StatusReady, got %v", claudeResult.Status)
	}
	if claudeResult.Remaining == nil || *claudeResult.Remaining != 45 {
		t.Errorf("expected Remaining=45, got %v", claudeResult.Remaining)
	}
	if claudeResult.Window != WindowWeekly {
		t.Errorf("expected WindowWeekly, got %v", claudeResult.Window)
	}
}

func TestParseAvailableModels_SingleWindowDirectQuotaInfo(t *testing.T) {
	raw := []byte(`{
		"models": {
			"gemini-2.0-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"remainingFraction": 0.65,
					"resetTime": "2026-08-17T18:00:00Z"
				}
			}
		}
	}`)

	now := time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC)
	result := ParseAvailableModels(raw, now, ModelGroupGemini)
	if result.Status != StatusReady {
		t.Fatalf("expected StatusReady, got %v", result.Status)
	}
	if result.Window != WindowUnknown {
		t.Errorf("expected WindowUnknown, got %v", result.Window)
	}
	if result.Remaining == nil || *result.Remaining != 65 {
		t.Errorf("expected Remaining=65, got %v", result.Remaining)
	}
}

func TestParseAvailableModels_DepletionPriority(t *testing.T) {
	// When weekly is 0 and 5h is 80, effective window should pick weekly
	raw := []byte(`{
		"models": {
			"gemini-2.0-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"windows": [
						{
							"name": "5h",
							"remainingFraction": 0.80,
							"resetTime": "2026-08-17T15:00:00Z"
						},
						{
							"name": "weekly",
							"remainingFraction": 0.0,
							"resetTime": "2026-08-24T00:00:00Z"
						}
					]
				}
			}
		}
	}`)

	now := time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC)
	result := ParseAvailableModels(raw, now, ModelGroupGemini)
	if result.Status != StatusReady {
		t.Fatalf("expected StatusReady, got %v", result.Status)
	}
	if result.Window != WindowWeekly {
		t.Errorf("expected WindowWeekly to take precedence on depletion, got %v", result.Window)
	}
	if result.Remaining == nil || *result.Remaining != 0 {
		t.Errorf("expected Remaining=0, got %v", result.Remaining)
	}

	// When 5h is 0 and weekly is 50, effective window should pick 5h
	raw5hDepleted := []byte(`{
		"models": {
			"gemini-2.0-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"windows": [
						{
							"name": "5h",
							"remainingFraction": 0.0,
							"resetTime": "2026-08-17T15:00:00Z"
						},
						{
							"name": "weekly",
							"remainingFraction": 0.50,
							"resetTime": "2026-08-24T00:00:00Z"
						}
					]
				}
			}
		}
	}`)

	result5h := ParseAvailableModels(raw5hDepleted, now, ModelGroupGemini)
	if result5h.Status != StatusReady {
		t.Fatalf("expected StatusReady, got %v", result5h.Status)
	}
	if result5h.Window != WindowFiveHour {
		t.Errorf("expected WindowFiveHour on short window depletion, got %v", result5h.Window)
	}
	if result5h.Remaining == nil || *result5h.Remaining != 0 {
		t.Errorf("expected Remaining=0, got %v", result5h.Remaining)
	}
}

func TestParseAvailableModels_ErrorsAndEdgeCases(t *testing.T) {
	now := time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC)

	// Malformed JSON
	badJSON := ParseAvailableModels([]byte(`invalid-json`), now, ModelGroupGemini)
	if badJSON.Status != StatusProbeFailed {
		t.Errorf("expected StatusProbeFailed on bad JSON, got %v", badJSON.Status)
	}

	// Missing target model group
	geminiOnly := []byte(`{
		"models": {
			"gemini-2.0-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"remainingFraction": 0.5,
					"resetTime": "2026-08-17T15:00:00Z"
				}
			}
		}
	}`)
	claudeMissing := ParseAvailableModels(geminiOnly, now, ModelGroupClaudeGPT)
	if claudeMissing.Status != StatusProbeFailed {
		t.Errorf("expected StatusProbeFailed when group missing, got %v", claudeMissing.Status)
	}

	// Invalid time format
	invalidTime := []byte(`{
		"models": {
			"gemini-2.0-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"remainingFraction": 0.5,
					"resetTime": "not-a-valid-time"
				}
			}
		}
	}`)
	timeErr := ParseAvailableModels(invalidTime, now, ModelGroupGemini)
	if timeErr.Status != StatusProbeFailed {
		t.Errorf("expected StatusProbeFailed on invalid time, got %v", timeErr.Status)
	}

	// Invalid remaining format
	invalidRemaining := []byte(`{
		"models": {
			"gemini-2.0-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"remainingFraction": "not-a-number",
					"resetTime": "2026-08-17T15:00:00Z"
				}
			}
		}
	}`)
	remErr := ParseAvailableModels(invalidRemaining, now, ModelGroupGemini)
	if remErr.Status != StatusProbeFailed {
		t.Errorf("expected StatusProbeFailed on invalid remaining, got %v", remErr.Status)
	}
}

func TestClassifyWindow(t *testing.T) {
	tests := []struct {
		input    string
		expected WindowType
	}{
		// 5-hour short window variants
		{"5h", WindowFiveHour},
		{"5H", WindowFiveHour},
		{"5hr", WindowFiveHour},
		{"5HR", WindowFiveHour},
		{"5hrs", WindowFiveHour},
		{"5 hour", WindowFiveHour},
		{"5 hours", WindowFiveHour},
		{"5  hours", WindowFiveHour},
		{"rolling 5h quota", WindowFiveHour},
		{"burst 5hr limit", WindowFiveHour},

		// Rejections: false positive checks
		{"15h", WindowUnknown},
		{"25h", WindowUnknown},
		{"15hr", WindowUnknown},
		{"25hrs", WindowUnknown},
		{"35 hours", WindowUnknown},
		{"50h", WindowUnknown},
		{"50hr", WindowUnknown},
		{"h5", WindowUnknown},

		// Weekly / Long window variants
		{"weekly", WindowWeekly},
		{"WEEKLY", WindowWeekly},
		{"week", WindowWeekly},
		{"7d", WindowWeekly},
		{"7D", WindowWeekly},
		{"7 days", WindowWeekly},
		{"7day", WindowWeekly},
		{"5d 15h", WindowWeekly},
		{"5d", WindowWeekly},
		{"6d", WindowWeekly},

		// Unknown / empty
		{"", WindowUnknown},
		{"   ", WindowUnknown},
		{"daily", WindowUnknown},
		{"monthly", WindowUnknown},
	}

	for _, tt := range tests {
		got := ClassifyWindow(tt.input)
		if got != tt.expected {
			t.Errorf("ClassifyWindow(%q) = %v; want %v", tt.input, got, tt.expected)
		}
	}
}

func TestParseAnyTime(t *testing.T) {
	// RFC3339
	tm, ok := parseAnyTime("2026-08-17T12:34:56Z")
	if !ok || tm == nil || tm.Year() != 2026 {
		t.Errorf("failed to parse RFC3339: %v", tm)
	}

	// Unix timestamp seconds as number
	tm2, ok := parseAnyTime(float64(1723906800))
	if !ok || tm2 == nil {
		t.Errorf("failed to parse unix seconds float: %v", tm2)
	}

	// Unix timestamp millis as json.Number
	tm3, ok := parseAnyTime(json.Number("1723906800000"))
	if !ok || tm3 == nil {
		t.Errorf("failed to parse unix millis json.Number: %v", tm3)
	}

	// String unix
	tm4, ok := parseAnyTime("1723906800")
	if !ok || tm4 == nil {
		t.Errorf("failed to parse unix seconds string: %v", tm4)
	}

	// Nil and invalid
	if _, ok := parseAnyTime(nil); ok {
		t.Errorf("expected false on nil")
	}
	if _, ok := parseAnyTime(true); ok {
		t.Errorf("expected false on bool")
	}
}

func TestRemainingPercent(t *testing.T) {
	tests := []struct {
		raw      any
		expected float64
		ok       bool
	}{
		{0.85, 85, true},
		{99.9, 99.9, true},
		{1.0, 100, true},
		{0.0, 0, true},
		{-0.5, 0, true},
		{50.0, 50, true},
		{json.Number("0.75"), 75, true},
		{"0.92", 92, true},
		{"100", 100, true},
		{nil, 0, false},
		{true, 0, false},
	}

	for _, tt := range tests {
		got, ok := remainingPercent(tt.raw)
		if ok != tt.ok || (ok && got != tt.expected) {
			t.Errorf("remainingPercent(%v) = (%v, %v); want (%v, %v)", tt.raw, got, ok, tt.expected, tt.ok)
		}
	}
}

func TestParseAvailableModels_PerModelWithoutExplicitWindows(t *testing.T) {
	raw := []byte(`{
		"models": {
			"gemini-2.5-flash-lite": {
				"modelProvider": "google",
				"quotaInfo": {
					"remainingFraction": 0.99,
					"resetTime": "2026-08-17T16:00:00Z"
				}
			},
			"gemini-2.5-pro": {
				"modelProvider": "google",
				"quotaInfo": {
					"remainingFraction": 0.88,
					"resetTime": "2026-08-17T14:30:00Z"
				}
			},
			"gemini-2.5-pro-exp": {
				"modelProvider": "google",
				"quotaInfo": {
					"remainingFraction": 0.88,
					"resetTime": "2026-08-17T15:30:00Z"
				}
			},
			"gemini-2.5-flash": {
				"modelProvider": "google",
				"quotaInfo": {
					"remainingFraction": 0.95,
					"resetTime": "2026-08-17T15:00:00Z"
				}
			}
		}
	}`)

	now := time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC)
	for i := range 50 {
		res := ParseAvailableModels(raw, now, ModelGroupGemini)
		if res.Status != StatusReady {
			t.Fatalf("iteration %d: expected StatusReady, got %v (err: %v)", i, res.Status, res.Error)
		}
		if res.Window != WindowUnknown {
			t.Fatalf("iteration %d: expected WindowUnknown, got %v", i, res.Window)
		}
		if res.Remaining == nil || *res.Remaining != 88 {
			t.Fatalf("iteration %d: expected conservative remaining 88, got %v", i, res.Remaining)
		}
		if res.ResetAt == nil || res.ResetAt.Format(time.RFC3339) != "2026-08-17T15:30:00Z" {
			t.Fatalf("iteration %d: expected later tie-break ResetAt 2026-08-17T15:30:00Z, got %v", i, res.ResetAt)
		}
	}
}

func TestParseAllModelGroups_TwoPools(t *testing.T) {
	raw := []byte(`{"groups":[
		{"displayName":"Gemini Models","description":"Models within this group: Gemini 4 Neon, Gemini 4 Carbon, Gemini 4 Argon, Gemini 4 Hydrogen, Gemini 3.8 Flash","buckets":[
			{"bucketId":"gemini-5h","displayName":"Five Hour Limit","window":"5h","remainingFraction":0.99,"resetTime":"2026-10-28T17:00:00Z"},
			{"bucketId":"gemini-weekly","displayName":"Weekly Limit","window":"weekly","remainingFraction":0.79,"resetTime":"2026-10-31T00:00:00Z"}
		]},
		{"displayName":"Claude and GPT Models","description":"Shared quota for Claude and GPT models","buckets":[
			{"bucketId":"claude-5h","displayName":"Five Hour Limit","window":"5h","remainingFraction":0.80,"resetTime":"2026-10-28T17:00:00Z"},
			{"bucketId":"claude-weekly","displayName":"Weekly Limit","window":"weekly","remainingFraction":0.45,"resetTime":"2026-10-31T00:00:00Z"}
		]}
	]}`)
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)

	results := ParseAllModelGroups(raw, now)
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}

	gemini, ok := results[ModelGroupGemini]
	if !ok || gemini.Status != StatusReady {
		t.Fatalf("gemini not ready: %+v", gemini)
	}
	if gemini.ShortWindowRemaining == nil || *gemini.ShortWindowRemaining != 99 {
		t.Errorf("gemini short window = %v, want 99", gemini.ShortWindowRemaining)
	}
	if gemini.LongWindowRemaining == nil || *gemini.LongWindowRemaining != 79 {
		t.Errorf("gemini long window = %v, want 79", gemini.LongWindowRemaining)
	}

	claude, ok := results[ModelGroupClaudeGPT]
	if !ok || claude.Status != StatusReady {
		t.Fatalf("claude not ready: %+v", claude)
	}
	if claude.ShortWindowRemaining == nil || *claude.ShortWindowRemaining != 80 {
		t.Errorf("claude short window = %v, want 80", claude.ShortWindowRemaining)
	}
	if claude.LongWindowRemaining == nil || *claude.LongWindowRemaining != 45 {
		t.Errorf("claude long window = %v, want 45", claude.LongWindowRemaining)
	}
}

func TestParseAllModelGroups_MissingResetTimeWhenFull(t *testing.T) {
	raw := []byte(`{"groups":[
		{"displayName":"Gemini Models","description":"Models within this group: Gemini 4 Neon, Gemini 4 Carbon, Gemini 4 Hydrogen","buckets":[
			{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","window":"weekly","resetTime":"2026-12-13T08:49:26Z","remainingFraction":0.6301661},
			{"bucketId":"gemini-5h","displayName":"Five Hour Limit Remaining","window":"5h","resetTime":"2026-12-08T11:12:27Z","remainingFraction":0.86036634}
		]},
		{"displayName":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5, Claude Sonnet 5.5","buckets":[
			{"bucketId":"3p-weekly","displayName":"Weekly Limit Remaining","window":"weekly","remainingFraction":1},
			{"bucketId":"3p-5h","displayName":"Five Hour Limit Remaining","window":"5h","remainingFraction":1}
		]}
	]}`)
	now := time.Date(2026, 12, 8, 6, 40, 0, 0, time.UTC)

	results := ParseAllModelGroups(raw, now)
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}

	gemini, ok := results[ModelGroupGemini]
	if !ok || gemini.Status != StatusReady {
		t.Fatalf("gemini not ready: %+v", gemini)
	}
	if gemini.ShortWindowRemaining == nil || *gemini.ShortWindowRemaining != 86 {
		t.Errorf("gemini short window = %v, want 86", gemini.ShortWindowRemaining)
	}
	if gemini.LongWindowRemaining == nil || *gemini.LongWindowRemaining != 63 {
		t.Errorf("gemini long window = %v, want 63", gemini.LongWindowRemaining)
	}

	claude, ok := results[ModelGroupClaudeGPT]
	if !ok || claude.Status != StatusReady {
		t.Fatalf("claude not ready: %+v", claude)
	}
	if claude.ShortWindowRemaining == nil || *claude.ShortWindowRemaining != 100 {
		t.Errorf("claude short window = %v, want 100", claude.ShortWindowRemaining)
	}
	if claude.LongWindowRemaining == nil || *claude.LongWindowRemaining != 100 {
		t.Errorf("claude long window = %v, want 100", claude.LongWindowRemaining)
	}
	if claude.ResetAt != nil || claude.ShortWindowResetAt != nil || claude.LongWindowResetAt != nil {
		t.Errorf("expected nil reset times for full unused 3p buckets, got reset=%v short=%v long=%v", claude.ResetAt, claude.ShortWindowResetAt, claude.LongWindowResetAt)
	}
}
