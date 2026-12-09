package record_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// The daemon calls OwnerActOfRun on these same persisted tasks and kept runs.
func TestTheOwnersSlotActsAsTheStepItDoes(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	for i, tc := range []struct {
		name, words string
		at          phase.Phase
		position    int
		hold        *Hold
		want        claim.Role
		acting      bool
	}{
		{"owner implementation", "implementer:owner reviewer", phase.Implementing, 1, nil, claim.RoleImplementer, true},
		{"owner review", "implementer reviewer:owner", phase.Reviewing, 2, nil, claim.RoleReviewer, true},
		{"another agent's step", "implementer reviewer:owner", phase.Implementing, 1, nil, "", false},
		{"tester-only retro", "tester", phase.Retro, 0, nil, "", false},
		{"owner implementation retro", "implementer:owner reviewer", phase.Retro, 0, nil, claim.RoleImplementer, true},
		{"acceptance-only retro", "acceptance:owner", phase.Retro, 0, nil, "", false},
		{"fresh implementation retro", "implementer reviewer", phase.Retro, 0, nil, "", false},
		{"held owner retro", "implementer:owner reviewer", phase.Held, 0, &Hold{From: phase.Retro, Reason: HoldEscalated}, "", false},
		{"owner acceptance", "implementer acceptance:owner", phase.Accepting, 2, nil, claim.RoleAcceptance, true},
		{"converted default acceptance", "", phase.Accepting, 5, nil, claim.RoleAcceptance, true},
		{"parked with genuinely no plan rows", "", phase.Done, 0, nil, "", false},
		{"held implementation", "implementer:owner reviewer", phase.Held, 1, &Hold{From: phase.Implementing, Reason: HoldEscalated}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := fmt.Sprintf("LEGION-%d", 301+i)
			inTx(t, st, func(tx pgx.Tx) {
				ctx := t.Context()
				issue := issueFixture(key)
				issue.Hold = tc.hold
				seedAt(t, tx, issue, phase.Admitted)
				if tc.words != "" {
					var steps []PlanStep
					roles := plan.BuiltinRoles()
					for j, word := range strings.Fields(tc.words) {
						role, key, _ := strings.Cut(word, ":")
						steps = append(steps, PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: j + 1, Role: role, AgentKey: key, Type: roles[role].Type})
					}
					putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
						[]PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskWaiting}}, NameAgents(nil, nil, nil, steps))
				}
				issue = seedAt(t, tx, issue, tc.at)
				stored, err := records.Plan(ctx, tx, key, issue.Generation)
				must(t, err)
				if tc.words == "" && tc.at == phase.Done {
					must(t, records.DeletePlan(ctx, tx, key, issue.Generation))
					stored = nil
				}
				owner, err := OwnerClaim(issue)
				must(t, err)
				runs, err := records.OpenRuns(ctx, tx, []string{key})
				must(t, err)
				var role claim.Role
				var acting bool
				for _, run := range runs {
					if role, acting = OwnerActOfRun(issue, owner, run, stored, nil); acting {
						break
					}
				}
				if role != tc.want || acting != tc.acting {
					t.Fatalf("OwnerActOfRun(%s) = %q,%t, want %q,%t; runs %+v", tc.words, role, acting, tc.want, tc.acting, runs)
				}
			})
		})
	}
}
