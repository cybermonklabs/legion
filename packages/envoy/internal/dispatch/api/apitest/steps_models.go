//go:build testhooks

package apitest

const (
	ModelA = "anthropic/claude-opus-5-5"
	ModelB = "anthropic/claude-opus-5"
	ModelX = "anthropic/claude-sonnet-4-5"
)

const ModelsAgent = "legion-acme-acme-1-implementer"

func ModelCalls(model string, calls int) map[string]any {
	return map[string]any{"model": model, "calls": calls}
}
