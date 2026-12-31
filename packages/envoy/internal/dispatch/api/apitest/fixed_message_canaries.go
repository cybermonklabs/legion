//go:build testhooks

package apitest

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func RequireCarries(t *testing.T, what string, err error, canary string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatalf("%s failed with %v, which does not carry the planted canary, so nothing below can show it is kept out", what, err)
	}
}

func RequireConversionLog(t *testing.T, logs *logtest.Buffer, canary, message, code string, operations []string, fields ...string) {
	t.Helper()
	logged := logs.String()
	if canary != "" && strings.Contains(logged, canary) {
		t.Errorf("the API's log holds the upstream's text:\n%s", logged)
	}
	var lines []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, `msg="`+message+`"`) {
			lines = append(lines, line)
		}
	}
	for _, operation := range operations {
		wants := append([]string{`operation="` + operation + `"`, " code=" + code + " ", "error_types=", "site="}, fields...)
		if !slices.ContainsFunc(lines, func(line string) bool {
			return !slices.ContainsFunc(wants, func(want string) bool { return !strings.Contains(line+" ", want) })
		}) {
			t.Errorf("the API's log holds no line %q of %s with %q:\n%s", message, operation, wants, logged)
		}
	}
}
