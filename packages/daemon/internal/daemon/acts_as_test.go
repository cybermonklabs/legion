package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The daemon's ActsAs is the owner's step: LEGION-1 stands at step 1 of `implementer:owner
// reviewer`, which its owner, LEGION-1's own architect, does. Its architect's slot acts as the
// implementer; LEGION-2's architect, the owner of an issue that is not LEGION-1, and LEGION-1's
// implementer act as nothing, and neither does a token of an issue the daemon does not record.
// The owner's retro is done as the role of the task's last step of the type implementation where
// that step is the owner's, so the slot keeps the App that opened the pull request, the one App
// that can resolve its review threads: LEGION-4 at the retro of `implementer:owner reviewer` acts
// as the implementer. LEGION-5 at the retro of `acceptance:owner`, a task with no such step, whose
// retro the owner does as itself, acts as nothing; so does LEGION-6's architect at the retro of
// `implementer reviewer`, whose implementer does the retro, and so does that implementer.
// runtime.SlotRole, given that ActsAs, answers the role acted as for each architect that acts, and
// the role it is given for the others, each claim's stored role. Every writer of a slot's gh files
// of both runtimes judges the slot's App through that one function (daemon.go, kubernetes.go).
func TestTheDaemonsActsAsIsTheOwnersStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	issue := func(key string, at phase.Phase) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: "LEGION",
			Title: key, Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1}
	}
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, put := range []error{
			putPlannedIssue(t, ctx, tx, records, issue("LEGION-1", phase.Implementing), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, now,
				"implementer:owner", "reviewer"),
			records.PutIssue(ctx, tx, issue("LEGION-2", phase.Planning)),
			putPlannedIssue(t, ctx, tx, records, issue("LEGION-4", phase.Retro), retro, now, "implementer:owner", "reviewer"),
			putPlannedIssue(t, ctx, tx, records, issue("LEGION-5", phase.Retro), retro, now, "acceptance:owner"),
			putPlannedIssue(t, ctx, tx, records, issue("LEGION-6", phase.Retro), retro, now, "implementer", "reviewer"),
		} {
			if put != nil {
				return put
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed LEGION-1 at its owner's implementer step, LEGION-2, and LEGION-4 to LEGION-6 at their retros: %v", err)
	}

	actsAs := ownerActsAs(pool, records)
	for _, tc := range []struct {
		name   string
		token  claim.Token
		stored claim.Role
		want   claim.Role
		acting bool
	}{
		{"LEGION-1's architect, its owner", mustClaimToken(t, "LEGION-1", claim.RoleArchitect), claim.RoleArchitect, claim.RoleImplementer, true},
		{"LEGION-2's architect, the owner of another issue", mustClaimToken(t, "LEGION-2", claim.RoleArchitect), claim.RoleArchitect, "", false},
		{"LEGION-1's implementer", mustClaimToken(t, "LEGION-1", claim.RoleImplementer), claim.RoleImplementer, "", false},
		{"the architect of an issue the daemon does not record", mustClaimToken(t, "LEGION-3", claim.RoleArchitect), claim.RoleArchitect, "", false},
		{"LEGION-4's architect at the retro of its own implementer step", mustClaimToken(t, "LEGION-4", claim.RoleArchitect), claim.RoleArchitect, claim.RoleImplementer, true},
		{"LEGION-5's architect at the retro of acceptance:owner alone", mustClaimToken(t, "LEGION-5", claim.RoleArchitect), claim.RoleArchitect, "", false},
		{"LEGION-6's architect at its implementer's retro", mustClaimToken(t, "LEGION-6", claim.RoleArchitect), claim.RoleArchitect, "", false},
		{"LEGION-6's implementer at its own retro", mustClaimToken(t, "LEGION-6", claim.RoleImplementer), claim.RoleImplementer, "", false},
	} {
		role, acting, err := actsAs(ctx, tc.token)
		if err != nil || role != tc.want || acting != tc.acting {
			t.Errorf("ActsAs(%s) = (%q, %v, %v), want (%q, %v, nil)", tc.name, role, acting, err, tc.want, tc.acting)
		}
		slot, err := runtime.SlotRole(ctx, actsAs, tc.token, tc.stored)
		want := tc.stored
		if tc.acting {
			want = tc.want
		}
		if err != nil || slot != want {
			t.Errorf("SlotRole(%s) = (%q, %v), want (%q, nil)", tc.name, slot, err, want)
		}
	}
}
