package core

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

func TestAPlainRefusalReplayedAsAProblemCarriesItsInvocationStepsOnce(t *testing.T) {
	t.Parallel()
	const steps = `[{"key":"z-note","state":"answered","status":201}]`
	code, _ := apicode.ByName("NOT_AUTHOR")
	problemOf := func(t *testing.T, members string) string {
		t.Helper()
		problem, err := apirefusal.ProblemOf("NOT_AUTHOR", apirefusal.Title(code, 403), 403, []byte(members))
		if err != nil {
			t.Fatal(err)
		}
		return string(problem)
	}
	for _, row := range []struct {
		name, stored, want string
	}{
		{"steps", `{"code":"NOT_AUTHOR","error":"refused","steps":` + steps + "}\n",
			`{"code":"NOT_AUTHOR","error":"refused","invocation_steps":` + steps + "}"},
		{"steps beside invocation_steps", `{"code":"NOT_AUTHOR","error":"refused","invocation_steps":` + steps + `,"steps":[]}`,
			`{"code":"NOT_AUTHOR","error":"refused","invocation_steps":` + steps + "}"},
		{"no steps", `{"code":"NOT_AUTHOR","error":"refused"}` + "\n", `{"code":"NOT_AUTHOR","error":"refused"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body, problem, err := replayedAnswer(refusalform.V2Problem, 403, []byte(row.stored), nil)
			if err != nil || !problem {
				t.Fatalf("replayed %s as problem=%t (%v), want a problem", row.stored, problem, err)
			}
			if want := problemOf(t, row.want); string(body) != want {
				t.Errorf("replayed %s as %s, want %s", row.stored, body, want)
			}
		})
	}
	t.Run("the plain form keeps steps", func(t *testing.T) {
		t.Parallel()
		stored := `{"code":"NOT_AUTHOR","error":"refused","steps":` + steps + "}\n"
		body, problem, err := replayedAnswer(refusalform.V2, 403, []byte(stored), nil)
		if err != nil || problem || string(body) != stored {
			t.Errorf("replayed %s in the plain form as %s (problem=%t, %v), want it unchanged", stored, body, problem, err)
		}
	})
}
