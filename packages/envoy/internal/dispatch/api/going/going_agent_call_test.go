package going

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func TestTheLimitsReadKeepsTheBoundOfACallsAnswer(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("w", agentwire.CallBodyLimit)
	for _, row := range []struct {
		name   string
		status int
		body   string
		want   string
		cut    bool
	}{
		{"short limits of a long schema", http.StatusOK, `{"limits":{"block_units":5},"words":"` + long + `"}`, `{"block_units":5}`, false},
		{"limits past the bound", http.StatusOK, `{"limits":"` + long + `"}`, `"` + long[:agentwire.CallBodyLimit-1], true},
		{"a refusal past the bound", http.StatusForbidden, long + "w", long, true},
	} {
		answer, err := limitsOfSchema(agentwire.CallAnswer{Status: row.status, Body: []byte(row.body)})
		if err != nil || answer.Status != row.status || string(answer.Body) != row.want || answer.Cut != row.cut {
			t.Errorf("%s: answered %d with %d bytes, cut %t, %v; want %d with %d bytes, cut %t",
				row.name, answer.Status, len(answer.Body), answer.Cut, err, row.status, len(row.want), row.cut)
		}
	}
}
