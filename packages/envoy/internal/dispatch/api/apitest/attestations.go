//go:build testhooks

package apitest

import (
	"strings"

	"github.com/google/uuid"
)

func HexOf(digit string) string { return strings.Repeat(digit, 40) }

func AttestationBody(actor map[string]any, step, verdict string) map[string]any {
	return map[string]any{
		"actor": actor, "step": step, "entry": 1, "attempt": 1, "source_head": HexOf("a"),
		"read_head": HexOf("c"), "verdict": verdict, "report": uuid.NewString(),
	}
}
