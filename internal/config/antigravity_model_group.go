package config

import "strings"

// AntigravityModelGroup represents the quota model group in Antigravity.
type AntigravityModelGroup string

const (
	// AntigravityModelGroupGemini represents Gemini models group.
	AntigravityModelGroupGemini AntigravityModelGroup = "gemini"
	// AntigravityModelGroupClaudeGPT represents Claude and GPT models group.
	AntigravityModelGroupClaudeGPT AntigravityModelGroup = "claude_gpt"
)

// AllAntigravityModelGroups enumerates all active quota pool authorities.
var AllAntigravityModelGroups = []AntigravityModelGroup{
	AntigravityModelGroupGemini,
	AntigravityModelGroupClaudeGPT,
}

// ParseAntigravityModelGroup parses a string representation of a model group into an AntigravityModelGroup enum.
func ParseAntigravityModelGroup(value string) (AntigravityModelGroup, error) {
	switch normalizeAntigravityModelGroup(value) {
	case "", string(AntigravityModelGroupGemini):
		return AntigravityModelGroupGemini, nil
	case string(AntigravityModelGroupClaudeGPT), "claudegpt", "claude-gpt", "claude gpt", "claude_and_gpt", "claude-and-gpt", "claude and gpt":
		return AntigravityModelGroupClaudeGPT, nil
	default:
		return "", invalid("antigravity_model_group", value, "must be gemini or claude_gpt")
	}
}

func normalizeAntigravityModelGroup(value string) string {
	trimmed := strings.ToLower(strings.TrimSpace(yamlText(value)))
	trimmed = strings.ReplaceAll(trimmed, "-", "_")
	trimmed = strings.Join(strings.Fields(trimmed), " ")
	return trimmed
}

// ClassifyModelQuotaPool classifies a model identifier into its corresponding Antigravity quota pool.
// It strips optional prefix (e.g. "teamA/gemini-4-neon-high" -> "gemini-4-neon-high") and
// thinking suffix (e.g. "claude-sonnet-5-5-high(16384)" -> "claude-sonnet-5-5-high").
func ClassifyModelQuotaPool(model string) AntigravityModelGroup {
	trimmed := strings.TrimSpace(model)
	if idx := strings.LastIndex(trimmed, "/"); idx != -1 {
		trimmed = trimmed[idx+1:]
	}
	if idx := strings.Index(trimmed, "("); idx != -1 {
		trimmed = trimmed[:idx]
	}
	lower := strings.ToLower(strings.TrimSpace(trimmed))
	for _, kw := range []string{"claude", "opus", "sonnet", "haiku", "fable", "gpt", "o1", "o3", "o4", "openai"} {
		if strings.Contains(lower, kw) {
			return AntigravityModelGroupClaudeGPT
		}
	}
	return AntigravityModelGroupGemini
}

// StripModelThinkingSuffix strips trailing thinking/reasoning effort suffixes
// (such as -low, -medium, -high, -xhigh, -minimal, -max, -none, -thinking, or
// parenthesized budgets like (16384)) to yield the base model identifier.
func StripModelThinkingSuffix(model string) string {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return ""
	}
	for {
		prev := trimmed
		if strings.HasSuffix(trimmed, ")") {
			if idx := strings.LastIndex(trimmed, "("); idx > 0 {
				trimmed = strings.TrimSpace(trimmed[:idx])
			}
		}
		lower := strings.ToLower(trimmed)
		for _, suffix := range []string{
			"-thinking",
			"-minimal",
			"-xhigh",
			"-medium",
			"-high",
			"-low",
			"-max",
			"-none",
		} {
			if strings.HasSuffix(lower, suffix) && len(trimmed) > len(suffix) {
				trimmed = strings.TrimSpace(trimmed[:len(trimmed)-len(suffix)])
				break
			}
		}
		if trimmed == prev {
			break
		}
	}
	return trimmed
}
