package testdb

import (
	"fmt"
	"os"
	"runtime"
	"testing"
)

// endRecorder is t with Fatalf and Skipf recorded and the goroutine ended, as each of them ends
// it: ended says which of the two ended it, and message what it said.
type endRecorder struct {
	testing.TB
	ended, message string
}

func (r *endRecorder) Fatalf(format string, args ...any) {
	r.ended, r.message = "failed", fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (r *endRecorder) Skipf(format string, args ...any) {
	r.ended, r.message = "skipped", fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// SkipOutsideCI fails its test, with the words it was given, where GITHUB_ACTIONS is "true", and
// skips it with the same words where GITHUB_ACTIONS is unset or holds any other value. Each row
// calls it on a recorder of its own subtest, in a goroutine of its own, so a failure ends that
// goroutine and is read back rather than failing the row.
func TestSkipOutsideCIFailsOnGitHubActionsAndSkipsElsewhere(t *testing.T) {
	// Not parallel: it calls t.Setenv on GITHUB_ACTIONS.
	for _, row := range []struct {
		name  string
		value string
		unset bool
		want  string
	}{
		{name: "GITHUB_ACTIONS=true", value: "true", want: "failed"},
		{name: "GITHUB_ACTIONS unset", unset: true, want: "skipped"},
		{name: "GITHUB_ACTIONS=false", value: "false", want: "skipped"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("GITHUB_ACTIONS", row.value)
			if row.unset {
				// t.Setenv puts the process's value back when the row ends, unset included.
				if err := os.Unsetenv("GITHUB_ACTIONS"); err != nil {
					t.Fatal(err)
				}
			}
			recorder := &endRecorder{TB: t}
			done := make(chan struct{})
			go func() {
				defer close(done)
				SkipOutsideCI(recorder, "%s is unset, so there is no %s to test against", "LEGION_TEST_PG_DSN", "Postgres")
			}()
			<-done
			const said = "LEGION_TEST_PG_DSN is unset, so there is no Postgres to test against"
			if recorder.ended != row.want || recorder.message != said {
				t.Fatalf("SkipOutsideCI %s the test saying %q; want it %s saying %q", recorder.ended, recorder.message, row.want, said)
			}
		})
	}
}
