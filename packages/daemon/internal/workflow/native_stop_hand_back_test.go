package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

// The boot hands back a start the deployment refused for a lost model (handBackRefusedStarts, HandBack) once the
// model is listed again. Spec R36: "No older queued start, wait or retry starts stopped work." A checker a person or
// the controller stopped (its claim's stop mark stands, with no start row after it) is handed back nothing, and its
// refusal stands for the next authorized start.
func TestTheBootHandsBackNoRefusedStartOfANativelyStoppedWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		stopped, latest int64 // the checker claim's stopped_start_row and last_start_row; no claim when both are 0
		handedBack      bool
	}{
		{name: "the checker stopped by a person before any start of it", stopped: -1, handedBack: false},
		{name: "the checker stopped after its last start", stopped: 7, latest: 7, handedBack: false},
		{name: "lift: a start row written after the stop", stopped: 7, latest: 8, handedBack: true},
		{name: "control: the checker never stopped", handedBack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := listingModels("m-a", "m-b")
			root, refused := refusedCheckerAtStep2(t, pool)
			if tc.stopped != 0 || tc.latest != 0 {
				token := fmt.Sprintf("legion-%s-checker", strings.ToLower(root.Key))
				if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, stopped_start_row, last_start_row)
					values ($1, 'legion', $2, $3, 'checker', 1, 'ses-checker', '/sessions/ses-checker.jsonl', 'queued', 0, 0, 0, 0, $4, $5)`,
					token, root.Tree, root.Key, tc.stopped, tc.latest); err != nil {
					t.Fatalf("seed the checker's claim with stop mark %d at last start row %d: %v", tc.stopped, tc.latest, err)
				}
			}

			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			if tc.handedBack {
				assertRefusedStartHandedBack(t, pool, engine, root.Key, refused, root.Generation)
				return
			}
			if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 0 {
				t.Fatalf("the boot handed back %d checker starts of %s (%+v) though a person's stop holds the checker (mark %d, last start row %d); "+
					"want none: no older queued start, wait or retry starts stopped work (R36)", len(starts), root.Key, starts, tc.stopped, tc.latest)
			}
			if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{checkerRefused(2)}) {
				t.Fatalf("the start errors of %s after the boot = %q, want the refusal still standing for the next authorized start", root.Key, errors)
			}
		})
	}
}
