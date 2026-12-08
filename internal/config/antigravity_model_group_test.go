package config_test

import (
	"testing"

	"antigravity-priority/internal/config"
)


func TestClassifyModelQuotaPool(t *testing.T) {
	tests := []struct {
		model    string
		expected config.AntigravityModelGroup
	}{
		// Gemini models
		{"gemini-3.8-flash-high", config.AntigravityModelGroupGemini},
		{"gemini-3-flash", config.AntigravityModelGroupGemini},
		{"gemini-3.5-flash-lite", config.AntigravityModelGroupGemini},
		{"google/gemini-2.5-pro", config.AntigravityModelGroupGemini},

		// Former Argon models belong to Gemini pool
		{"gemini-4-argon-high", config.AntigravityModelGroupGemini},
		{"teamA/gemini-4-argon-high", config.AntigravityModelGroupGemini},
		{"argon-experimental", config.AntigravityModelGroupGemini},

		// Claude & GPT models
		{"claude-sonnet-5-5-high", config.AntigravityModelGroupClaudeGPT},
		{"claude-sonnet-5-5-high(16384)", config.AntigravityModelGroupClaudeGPT},
		{"claude-opus-5-5-high", config.AntigravityModelGroupClaudeGPT},
		{"claude-opus-4-6-thinking(32768)", config.AntigravityModelGroupClaudeGPT},
		{"anthropic/claude-3-5-haiku", config.AntigravityModelGroupClaudeGPT},
		{"gpt-oss-120b-medium", config.AntigravityModelGroupClaudeGPT},
		{"o3-mini", config.AntigravityModelGroupClaudeGPT},
		{"o1", config.AntigravityModelGroupClaudeGPT},
		{"openai/gpt-4o", config.AntigravityModelGroupClaudeGPT},
	}

	for _, tt := range tests {
		got := config.ClassifyModelQuotaPool(tt.model)
		if got != tt.expected {
			t.Errorf("ClassifyModelQuotaPool(%q) = %q, want %q", tt.model, got, tt.expected)
		}
	}
}

func TestStripModelThinkingSuffix(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"gemini-4-hydrogen-high", "gemini-4-hydrogen"},
		{"gemini-4-hydrogen-low", "gemini-4-hydrogen"},
		{"gemini-4-hydrogen-medium", "gemini-4-hydrogen"},
		{"gemini-4-hydrogen-xhigh", "gemini-4-hydrogen"},
		{"gemini-4-neon-XHIGH", "gemini-4-neon"},
		{"gemini-3.5-flash-lite", "gemini-3.5-flash-lite"},
		{"gemini-3.1-flash-image", "gemini-3.1-flash-image"},
		{"claude-opus-4-6-thinking", "claude-opus-4-6"},
		{"claude-opus-4-6-thinking(32768)", "claude-opus-4-6"},
		{"claude-sonnet-5-5-high(16384)", "claude-sonnet-5-5"},
		{"gpt-oss-120b-medium", "gpt-oss-120b"},
		{"claude-opus-5-5-custom", "claude-opus-5-5-custom"},
		{"  ", ""},
	}
	for _, tt := range tests {
		if got := config.StripModelThinkingSuffix(tt.input); got != tt.want {
			t.Errorf("StripModelThinkingSuffix(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
