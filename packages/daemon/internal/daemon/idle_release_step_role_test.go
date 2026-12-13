package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A historical release's workspace check, and a lifecycle close's, read through the live claim of
// the open step, which the phase alone does not name at step.
func TestAnIdleReleaseAtAStepReadsThroughTheRoleOfTheStep(t *testing.T) {
	t.Parallel()
	const checker = claim.Role("checker")
	writers := []struct {
		name  string
		write func(pods.IdleView, []store.ReleasedClaim, time.Time) (store.IdleReleaseMark, error)
	}{
		{name: "the historical idle release", write: historicalIdleReleaseRows},
		{name: "the close of a left pod", write: func(view pods.IdleView, claims []store.ReleasedClaim, now time.Time) (store.IdleReleaseMark, error) {
			return leftPodCloseRows(view, workflow.IdleDecision{Close: true, Claims: claims}, now)
		}},
	}
	for _, w := range writers {
		for _, c := range []struct {
			name string
			view pods.IdleView
			live []claim.Role
			want claim.Role
		}{
			{name: "a step of the checker", view: pods.IdleView{StepStanding: pods.StepStanding{Phase: phase.Step, Planned: true,
				Running: []pods.RunningRow{{Task: "a", Kind: "step", Position: 2, Role: string(checker), At: 2}}}},
				live: []claim.Role{claim.RoleArchitect, checker}, want: checker},
			{name: "implementing (control)", view: pods.IdleView{StepStanding: pods.StepStanding{Phase: phase.Implementing}},
				live: []claim.Role{claim.RoleArchitect, claim.RoleImplementer}, want: claim.RoleImplementer},
		} {
			t.Run(w.name+"/"+c.name, func(t *testing.T) {
				c.view.Issue, c.view.Tree, c.view.Generation, c.view.Root.Generation = "LEGION-1", "LEGION-1", 2, 1
				c.view.Project = "legion"
				var claims []store.ReleasedClaim
				for _, role := range c.live {
					token, err := claim.NewToken(c.view.Project, c.view.Issue, role)
					if err != nil {
						t.Fatal(err)
					}
					c.view.Claims = append(c.view.Claims, pods.IdleClaim{Token: token, Role: role, State: supervise.StateIdle})
					claims = append(claims, store.ReleasedClaim{Token: token, Role: role})
				}
				mark, err := w.write(c.view, claims, time.Now())
				if err != nil {
					t.Fatalf("%s: %v", w.name, err)
				}
				if len(mark.Rows) == 0 {
					t.Fatalf("%s wrote no rows", w.name)
				}
				var check struct {
					Role claim.Role `json:"role"`
				}
				if err := json.Unmarshal(mark.Rows[0].Payload, &check); err != nil {
					t.Fatalf("decode the workspace check: %v", err)
				}
				if check.Role != c.want {
					t.Errorf("the workspace check of %s reads through %q, want %q, the worker of the open phase", w.name, check.Role, c.want)
				}
				if !mark.Close && mark.Role != c.want {
					t.Errorf("the release's mark names %q, want %q, the worker of the open phase", mark.Role, c.want)
				}
			})
		}
	}
}
