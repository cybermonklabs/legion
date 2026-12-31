//go:build testhooks

package apitest

import (
	"fmt"
	"strings"
	"testing"
)

func HoldConversionLine(t *testing.T, logs, message, code, operation string) {
	t.Helper()
	var lines []string
	for line := range strings.Lines(logs) {
		if strings.Contains(line, fmt.Sprintf("msg=%q", message)) {
			lines = append(lines, strings.TrimRight(line, "\n")+" ")
		}
	}
	if len(lines) == 0 {
		t.Errorf("the API's log holds no line %q: %s", message, logs)
	}
	for _, line := range lines {
		for _, field := range []string{" code=" + code + " ", fmt.Sprintf(" operation=%q ", operation)} {
			if !strings.Contains(line, field) {
				t.Errorf("the API's line %q lacks%s: %s", message, strings.TrimRight(field, " "), line)
			}
		}
	}
}
