package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The walk reads a keyed agent's waiting start of a role the issue's plan defines by its slot, as
// the start itself reads it (roleWaitsForItsPod): the plan is `implementer:a prober:a`, whose role
// block defines prober, and the start of prober in the implementer's slot waits on its row. No pod
// is built with a launcher named prober, so the Sandbox runtime always answers that the pod lacks
// it. Where the pod holds the slot, the reading carries no reason; where it lacks the slot, the one
// reason of runtime.DriftRoles names the slot and not the prober.
//
// The fault it guards: the start waits for its slot, its update round replaces the pod, and a
// sweep that reads the start's row before its next try finds the fresh pod lacking prober and opens
// a second round over it, which asks every role of the issue to push and ends their processes,
// naming prober as what the pod was built without.
func TestTheWalkJudgesAKeyedStartOfARoleOfThePlanByItsSlotAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
		want  runtime.DriftReasons
	}{
		{"the pod holds the slot", map[claim.Role]string{"prober": "pod-1"}, nil},
		{"the pod lacks the slot", map[claim.Role]string{"prober": "pod-1", claim.RoleImplementer: "pod-1"},
			runtime.DriftReasons{{Kind: runtime.DriftRoles, Text: waitingStartReason("prober", "pod-1", string(claim.RoleImplementer))}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			seedKeyedPlanRole(t, &outbox{pool: pool, records: records}, issue)
			st := outboxTreeStore(t, pool, issue.Tree)
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Runtime = podRolesRuntime{Runtime: rt, lacks: tc.lacks}
			sup.deps.Store, sup.store = st, st
			implementer := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			if _, _, err := sup.Create(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil {
				t.Fatalf("create the claim of %s: %v", implementer, err)
			}
			architect := mustClaimToken(t, issue.Key, claim.RoleArchitect)
			if err := st.PutClaim(ctx, supervise.Claim{Token: architect, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
				Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle,
				Locator: podUpdateLocator(architect, issue.Key, "pod-1")}); err != nil {
				t.Fatal(err)
			}
			waits := pods.StartWaitsForPodPrefix + "prober of " + issue.Key + ": the pod pod-1 was built without implementer, the slot of the claim's agent; its update round or its release replaces it"
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: implementer, Task: "Probe it.", Generation: 1}, time.Now())
			if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ($1, $2, $3, 1, now() + interval '1 day', $4)`, string(row.Kind), row.Issue, row.Payload, waits); err != nil {
				t.Fatalf("store the waiting start row of prober: %v", err)
			}
			s := &supervision{cfg: config.Config{Project: issue.Project}, plan: plan{project: "legion"}, log: quietLogger(),
				runtime: sup.deps.Runtime, supervisor: sup}
			waiting, err := s.startsWaitingForPod(ctx, issue.Key)
			if err != nil {
				t.Fatalf("read the starts that wait for their pod: %v", err)
			}
			if got := waiting[issue.Key]; len(got) != 1 || got[0].Role != "prober" || got[0].Token != implementer {
				t.Fatalf("the starts that wait for the pod = %v, want the one start of prober as %s", got, implementer)
			}
			claims, err := sup.Claims(ctx)
			if err != nil {
				t.Fatalf("read the claims: %v", err)
			}
			drift := s.groupDrift(ctx, issue.Key, claims, waiting[issue.Key])
			if drift.reading != podRead || !slices.Equal(drift.reasons, tc.want) {
				t.Errorf("the sweep reads the pod as %+v, want the reasons %+v", drift, tc.want)
			}
			for _, reason := range drift.reasons {
				if strings.Contains(reason.Text, "without prober") {
					t.Errorf("the reason %q names prober as what the pod was built without, want only the slot", reason.Text)
				}
			}
		})
	}
}
