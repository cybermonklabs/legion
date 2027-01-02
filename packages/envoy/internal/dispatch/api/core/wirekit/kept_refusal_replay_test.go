package wirekit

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
			if body, want := string(ReplayedBody(refusalform.V2Problem, 403, []byte(row.stored))), problemOf(t, row.want); body != want {
				t.Errorf("replayed %s as %s, want %s", row.stored, body, want)
			}
		})
	}
	t.Run("the plain form keeps steps", func(t *testing.T) {
		t.Parallel()
		stored := `{"code":"NOT_AUTHOR","error":"refused","steps":` + steps + "}\n"
		if body := string(ReplayedBody(refusalform.V2, 403, []byte(stored))); body != stored {
			t.Errorf("replayed %s in the plain form as %s, want it unchanged", stored, body)
		}
	})
}

func TestACutAnswerEndsAsTheKeptOneDid(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, stored, cut, want string }{
		{"an object", `{"id":"1","aside":"a"}` + "\n", `{"id":"1"}`, `{"id":"1"}` + "\n"},
		{"an object with nothing behind it", `{"id":"1","aside":"a"}`, `{"id":"1"}`, `{"id":"1"}`},
		{"a list", `["a","b"]` + "\n", `["a"]`, `["a"]` + "\n"},
		{"a list of objects", `[{"id":"1"},{"id":"2"}]` + "\n", `[{"id":"1"}]`, `[{"id":"1"}]` + "\n"},
		{"a word", `"first"` + "\n", `""`, `""` + "\n"},
		{"an uncut answer", `"first"` + "\n", `"first"` + "\n", `"first"` + "\n"},
	} {
		if got := string(KeptCut([]byte(row.stored), []byte(row.cut))); got != row.want {
			t.Errorf("%s: %q cut to %q goes back as %q, want %q", row.name, row.stored, row.cut, got, row.want)
		}
	}
}
