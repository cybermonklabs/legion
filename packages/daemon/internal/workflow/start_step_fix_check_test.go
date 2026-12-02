package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Until W6 startStep takes the fix's check and the role beside it as a variadic
// (startStepFixCheck): none, as #6589's callers pass, a check and a claim.Role, as effects.go's
// enterAt passes, or two untyped constants, which reach the variadic as strings, as the retro
// after a close passes them at W7 ("", ""). Any other shape panics naming both shapes.
func TestStartStepTakesEachFixShapeItsCallersPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []any
		want string
	}{
		{name: "no fix", want: ""},
		{name: "a fix's check and the role beside it", args: []any{"ci / test", claim.RoleImplementer}, want: "ci / test"},
		{name: "two untyped constants", args: []any{"", ""}, want: ""},
	} {
		if got := startStepFixCheck(tc.args...); got != tc.want {
			t.Errorf("%s: startStepFixCheck(%v) = %q, want %q", tc.name, tc.args, got, tc.want)
		}
	}
	for _, args := range [][]any{{"ci / test", 3}, {1, claim.RoleImplementer}, {"ci / test"}} {
		func() {
			defer func() {
				r := recover()
				if msg, _ := r.(string); !strings.Contains(msg, "startStep: want") {
					t.Errorf("startStepFixCheck(%v) recovered %v, want a panic naming the shapes it takes", args, r)
				}
			}()
			startStepFixCheck(args...)
		}()
	}
}
