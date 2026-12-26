package tmux

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A launch reads its admission once, after it wrote what its pane reads and before it opens the
// pane: a refused admission opens no pane and answers the refusal; an admitted one opens it.
func TestALaunchAsksItsAdmissionRightBeforeItsPaneOpens(t *testing.T) {
	t.Parallel()
	refusal := errors.New("the issue left the workflow")
	for _, tc := range []struct {
		name   string
		answer error
	}{
		{"refused", refusal},
		{"admitted", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeServerRuntimeWith(t, staticCredential, nil, nil)
			spec := f.spec(t, claim.RoleTester)
			calls, openedBefore, promptWritten := 0, false, false
			spec.Admit = func(context.Context) error {
				calls++
				openedBefore = opened(f.argvs)
				_, err := os.Stat(runtime.SecretsDir(f.stateDir))
				promptWritten = err == nil
				return tc.answer
			}
			_, err := f.Spawn(context.Background(), spec)
			switch {
			case tc.answer != nil && !errors.Is(err, tc.answer):
				t.Fatalf("the spawn whose admission refused answered %v, want the refusal", err)
			case tc.answer == nil && err != nil:
				t.Fatalf("the spawn whose admission answered nil: %v", err)
			}
			if calls != 1 || openedBefore || !promptWritten {
				t.Errorf("the admission ran %d times, with a pane opened before it %t and the launch's files written %t; want once, before any pane, after the files",
					calls, openedBefore, promptWritten)
			}
			if got := opened(f.argvs); got != (tc.answer == nil) {
				t.Errorf("the spawn opened a pane %t, want %t", got, tc.answer == nil)
			}
		})
	}
}
