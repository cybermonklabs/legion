package store

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The task import keeps the launch that the release before left running in its recorded session, at
// the generation of that release's process. When the boot has already relaunched the claim, the
// import finds no locator for that generation, so the daemon never observed that process. The boot
// resumes the session at the claim's next generation, and the launch binds that process before its
// prompt is sent. A launch whose process the daemon recorded, another session's process, a claim
// with no process and an ended process leave the launch at its generation.
func TestAnImportedLaunchBindsTheProcessThatResumedItsSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		located   bool
		session   string
		noProcess bool
		ended     bool
		bound     bool
	}{
		{name: "the process that resumed the recorded session", bound: true},
		{name: "a launch whose process the daemon recorded", located: true},
		{name: "a process in another session", session: "ses_implementer_fresh"},
		{name: "a claim with no process", noProcess: true},
		{name: "a resumed process that ended", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := t.Context()
			seedTaskCustodyIssue(t, st)
			team, err := ReserveImportedTaskTeam(ctx, st.Pool(), "LEGION-209")
			if err != nil {
				t.Fatal(err)
			}
			released := tmuxClaim("legion-LEGION-209-implementer")
			released.Generation, released.ServingGeneration = 1, 1
			resumed := released
			resumed.Generation, resumed.ServingGeneration = 2, 2
			resumed.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: released.Token, Incarnation: "31002:900002",
				Tmux: &runtime.TmuxLocator{Window: "@4", Pane: "%42"}}
			if tc.session != "" {
				resumed.Session = tc.session
			}
			if tc.noProcess {
				resumed.Locator, resumed.State = nil, supervise.StateLaunching
			}
			if tc.ended {
				resumed.ProcessEnded = supervise.EndedProcess{At: at(5), Generation: resumed.Generation, Incarnation: resumed.Locator.Incarnation}
			}
			first := released
			if !tc.located {
				first = resumed
			}
			if _, err := st.PutClaim(ctx, first); err != nil {
				t.Fatal(err)
			}
			launch := claim.TaskLaunch{Issue: "LEGION-209", Task: "default/a", Attempt: uuid.NewString(), Launch: released.Generation}
			proof := claim.TaskLaunchProof{TeamRun: team, BindingID: uuid.NewString()}
			if err := CompleteTaskWorkflowImport(ctx, st.Pool(), launch.Issue, uuid.NewString(), []byte(`{}`), []ImportedTaskProcess{{
				TaskLaunch: launch, TaskLaunchProof: proof, Claim: string(released.Token), Session: released.Session, Generation: released.Generation,
			}}); err != nil {
				t.Fatal(err)
			}
			if tc.located {
				if _, err := st.PutClaim(ctx, resumed); err != nil {
					t.Fatal(err)
				}
			}
			imported, err := st.ReadTaskLaunch(ctx, launch, team)
			if err != nil || imported.ProcessGeneration != released.Generation || imported.Session != released.Session ||
				(imported.ProcessLocator != nil) != tc.located {
				t.Fatalf("the imported launch = %+v, %v, want generation %d in session %s with a locator %t",
					imported, err, released.Generation, released.Session, tc.located)
			}
			err = st.BindTaskProcess(ctx, imported, resumed.Generation)
			after, readErr := st.ReadTaskLaunch(ctx, launch, team)
			if readErr != nil {
				t.Fatal(readErr)
			}
			held, heldErr := TaskDeliveryHeld(ctx, st.Pool(), launch, proof, resumed.Token, resumed.Generation, resumed.Session)
			if heldErr != nil {
				t.Fatal(heldErr)
			}
			if !tc.bound {
				if !errors.Is(err, ErrTaskCustodyChanged) || after.ProcessGeneration != released.Generation || held {
					t.Fatalf("the launch bound %+v at generation %d: %v, launch %+v, delivery held %t; want it kept at generation %d",
						resumed.Locator, resumed.Generation, err, after, held, released.Generation)
				}
				return
			}
			if err != nil || after.ProcessGeneration != resumed.Generation || after.Session != released.Session ||
				after.ProcessLocator == nil || after.ProcessLocator.Incarnation != resumed.Locator.Incarnation || !held {
				t.Fatalf("the launch did not bind the resumed process %+v at generation %d: %v, launch %+v, delivery held %t",
					resumed.Locator, resumed.Generation, err, after, held)
			}
		})
	}
}
