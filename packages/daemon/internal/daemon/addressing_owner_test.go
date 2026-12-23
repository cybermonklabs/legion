package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const addressingRoot, addressingChild, addressingGrandchild = "LEGION-1", "LEGION-2", "LEGION-3"

// addressingRig is a tree of three issues in planning, addressingGrandchild under addressingChild
// under addressingRoot, and the specs that addresses a launch on any of them, whose owner reader is
// the workflow's owningArchitect over the architect claims the store records.
type addressingRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	st      *store.Store
	records record.Store
	s       specs
}

func newAddressingRig(t *testing.T) *addressingRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	for _, member := range []struct{ key, parent string }{{addressingRoot, ""}, {addressingChild, addressingRoot}, {addressingGrandchild, addressingChild}} {
		issue := record.Issue{Key: member.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: addressingRoot,
			Title: member.key, Phase: phase.Planning, Generation: 1, Status: "in_progress"}
		if member.parent != "" {
			issue.Parent = new(member.parent)
		}
		putOutboxIssue(t, pool, records, issue)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	answers := &workflowRuntime{pool: pool, records: records}
	return &addressingRig{t: t, ctx: ctx, pool: pool, st: st, records: records,
		s: specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners, owner: answers.owningArchitect}}
}

// architect records issue's architect claim in state over session, "" for a claim that records none.
func (r *addressingRig) architect(issue string, state supervise.ClaimState, session string) {
	r.t.Helper()
	c := supervise.Claim{Token: mustClaimToken(r.t, issue, claim.RoleArchitect), Project: "legion", Tree: addressingRoot, Issue: issue,
		Role: claim.RoleArchitect, Generation: 1, State: state, Session: session}
	if session != "" {
		c.SessionFile = "/sessions/" + session + ".jsonl"
	}
	if _, err := r.st.PutClaim(r.ctx, c); err != nil {
		r.t.Fatalf("record the architect claim of %s %s: %v", issue, state, err)
	}
}

// addressing is the addressing a launch of issue's role is told.
func (r *addressingRig) addressing(issue string, role claim.Role) string {
	r.t.Helper()
	spec, err := r.s.SpawnSpec(r.ctx, supervise.Claim{Token: mustClaimToken(r.t, issue, role), Project: "legion", Tree: addressingRoot, Issue: issue, Role: role})
	if err != nil {
		r.t.Fatalf("SpawnSpec of %s's %s: %v", issue, role, err)
	}
	return spec.Prompt.Addressing
}

// told holds the addressing a launch of issue's role is told to say want, and to name the architect
// above only for an architect.
func (r *addressingRig) told(issue string, role claim.Role, want string) {
	r.t.Helper()
	got := r.addressing(issue, role)
	if !strings.Contains(got, want) {
		r.t.Errorf("%s's %s is told %q; want it to say %q", issue, role, got, want)
	}
	if role != claim.RoleArchitect && strings.Contains(got, "the architect above you") {
		r.t.Errorf("%s's %s is told %q; only an architect on a child is told the architect above it", issue, role, got)
	}
}

// ownsAddressing is the clause of the addressing that names issue's architect as the one that owns
// the launch's issue.
func ownsAddressing(t *testing.T, issue string) string {
	t.Helper()
	return "; the architect that owns your issue is `" + architectTopic(t, issue) + "`; "
}

// aboveAddressing is the clause of an architect's addressing that names issue's architect as the
// one above it.
func aboveAddressing(t *testing.T, issue string) string {
	t.Helper()
	return "; the architect above you is `" + architectTopic(t, issue) + "`; "
}

// The addressing each launch is told names the architect that owns the claim, as the store records
// the architect claims of its tree at that launch (specs.ownerOf over the workflow's
// owningArchitect). A child's planner launched while the child's own architect holds its role is
// told that architect, and so is a worker on an issue under the child that has no architect of its
// own; launched again once the child's architect has failed, the planner is told the architect
// above it, the root's. An architect on a child owns that child itself, so it is told the architect
// above it, in those words, by the same walk from its parent. Every claim on the tree's root, its
// architect's own included, is told the root's architect, as before. Every other part of the
// sentence is the one a claim was always told.
func TestTheAddressingNamesTheIssuesOwnArchitect(t *testing.T) {
	t.Parallel()
	r := newAddressingRig(t)
	const root, child, grandchild = addressingRoot, addressingChild, addressingGrandchild
	owns := func(issue string) string { return ownsAddressing(t, issue) }
	above := func(issue string) string { return aboveAddressing(t, issue) }

	r.architect(root, supervise.StateWorking, "")
	r.architect(child, supervise.StateWorking, "")
	r.architect(grandchild, supervise.StateWorking, "")
	// The whole sentence a child's planner is told, so nothing but the architect it names moved.
	want := "Legion addressing: your role topic is `" + notify.RoleTopicPrefix + string(mustClaimToken(t, child, claim.RolePlanner)) + "`" + owns(child) +
		"the project's controller is `" + notify.RoleTopicPrefix + string(claim.ControllerToken("legion")) + "`; " +
		"a sibling role on your issue is your topic with the trailing `-<role>` replaced."
	if got := r.addressing(child, claim.RolePlanner); got != want {
		t.Errorf("the child's planner, while the child's architect works, is told %q; want %q", got, want)
	}
	r.told(child, claim.RoleImplementer, owns(child))
	r.told(child, claim.RoleArchitect, above(root))
	r.told(grandchild, claim.RoleArchitect, above(child))
	r.told(root, claim.RolePlanner, owns(root))
	r.told(root, claim.RoleArchitect, owns(root))

	// The grandchild's architect has failed: a worker on the grandchild is the child's architect's.
	r.architect(grandchild, supervise.StateFailed, "")
	r.told(grandchild, claim.RoleTester, owns(child))

	// The child's architect has failed: its planner's next launch is told the architect above it.
	r.architect(child, supervise.StateFailed, "")
	r.told(child, claim.RolePlanner, owns(root))
	r.told(grandchild, claim.RoleTester, owns(root))
	r.told(child, claim.RoleArchitect, above(root))
	r.told(root, claim.RolePlanner, owns(root))
}

// A child's own architect whose session ended, which leaves its claim queued over the session it
// kept with no process, owns nothing for the addressing while no start that brings it work is
// queued: nothing starts it before its child's next phase start, so a worker launched on the child
// is told the architect above, here the root's, as a notice of the child goes there (the owner
// walk's record.WalkHolds). The controls keep the child's own architect where it is still the one
// to tell: a start of it that brings it work is queued, or its queued claim never launched and so
// records no session. In each case the child's own architect is told the root's as the architect
// above it.
func TestTheAddressingPassesOverAChildArchitectWhoseSessionEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		session     string
		startQueued bool
		// owner is the issue whose architect the child's planner is told owns its issue.
		owner string
	}{
		{name: "its session ended and no start of it is queued", session: "ses-child", owner: addressingRoot},
		{name: "its session ended and a start of it is queued", session: "ses-child", startQueued: true, owner: addressingChild},
		{name: "it never launched", owner: addressingChild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newAddressingRig(t)
			r.architect(addressingRoot, supervise.StateReady, "ses-root")
			r.architect(addressingChild, supervise.StateQueued, tc.session)
			if tc.startQueued {
				issue := readIssue(t, r.pool, addressingChild)
				enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleArchitect,
					Generation: issue.GenerationOf("start", claim.RoleArchitect), Task: "plan the child"}, time.Now().Add(time.Hour)))
			}
			r.told(addressingChild, claim.RolePlanner, ownsAddressing(t, tc.owner))
			r.told(addressingGrandchild, claim.RoleTester, ownsAddressing(t, tc.owner))
			r.told(addressingChild, claim.RoleArchitect, aboveAddressing(t, addressingRoot))
		})
	}
}
