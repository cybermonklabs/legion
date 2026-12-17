//go:build e2e

// The live proof's driver for INFRA-252: a labelled root still queued in admission, which a person
// then makes a child of a live tree, joins that tree and runs there, rather than running as a tree
// of its own. Its first phase waits for a slot of its own, as every issue the daemon starts does
// (INFRA-980), and its own architect starts with that phase, as every child's does (INFRA-3915).
// The live tree's root keeps its phase and its slot while a Dispatch child of it is open, since an
// open child stops no phase under way and holds only the root's next start, so the child
// admission's sweep adopts waits in the line for a slot of its own.
// Admission's sweep adopts it once its recorded parent is in the live tree (admit's
// adoptQueuedRoots). A todo root under an unreleased child of a live tree, one nobody has set
// todo, waits in no line (record.Waiting reads its Ancestry, the Dispatch chain above it), past a
// root of its own parked on that chain too, and a todo child of that root waits with it. Once a
// person sets todo each parent above it that the daemon has not recorded in the tree, which
// records that parent there, the sweep adopts the root into the tree, its child with it. The root
// queues as its own again once a person moves an ancestor out of the tree, recorded or not (such
// an event reads again the chain of every held root it is on), and a root that ran as a tree of
// its own is never held, and keeps queueing as its own.
// scripts/e2e/child-adoption.sh builds this driver with `-tags e2e` and owns the nats-server and
// the PostgreSQL it runs against, through the run lib/live-daemon-proof.sh makes around every
// whole-daemon live proof.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// whole-daemon harness (startDaemonLogging), so the proof exercises the real configuration load,
// the real store and its migrations, the real HTTP API, the real claim supervision, the real
// openWorkflow, the real JetStream consumers and the real outbox lanes. Facts enter only by the
// transports production has: the Dispatch envelopes of the ENVOY_NOTIFICATIONS stream and the
// daemon's own HTTP routes. A step reads GET /legion/v1/state for the admission line and each
// issue's phase, generation, slot, tree, architect and planner, and the daemon's own record of the
// issue in its PostgreSQL (record.Store), as the daemon's own tests read and write it, for the
// tree, the parent and the Dispatch chain it records.
//
// What the proof stands in for lies outside the change. The broker is a native nats-server the
// script starts and names in LEGION_E2E_NATS_URL. Dispatch is liveDispatch, the board the
// package's whole-daemon live proofs share (dispatch_board_test.go): it holds each issue's status,
// parent and labels as Dispatch's board does, answers the issue reads the event preparation makes
// (its walk up the Dispatch chain to the top), 404s an issue it does not hold, and records every
// status and message the daemon writes. Envoy's listener is the package's noticeListener. GitHub
// is childAdoptionGitHub, which knows each repository's default branch and takes each issue branch
// the workflow creates. No agent runs: every claim is launched by the package's fake runtime,
// which provisions each claim's workspace in its own pod (fake.Runtime.InPod), so no host clone is
// made; the tree's architect is brought to ready over the daemon's own worker stream and HTTP
// routes. The live tree, the slots a second and a third tree hold, step 4's parked root, step 6's
// run of a root of its own and step 7's parked member are seeded through the store, as every
// daemon test seeds its fixture; every issue the change acts on is recorded by the daemon from its
// own envelopes.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	// childAdoptionCap is the admission cap. It counts every issue the daemon has started, a
	// child's first phase among them (INFRA-980), so a child that joins the live tree takes a slot
	// of its own as a queued root does, and waits in the line while none is free. The live tree
	// holds one slot throughout, since an open child of it stops no phase under way, and two other
	// trees hold the others, so a queued root waits in the line. Step 1 frees the third tree's slot
	// for its child, which a person moves to backlog at the step's end, and step 2 frees the second
	// tree's slot, so steps 2 to 7 have two slots free for the issues they start.
	childAdoptionCap = 3
	// childAdoptionGate is the live tree's approved design document.
	childAdoptionGate = "5b7c9e1a-3d2f-4a6b-8c0e-1f3a5b7d9e2c"
)

// childAdoptionLive is one run of the proof: the booted daemon, the live tree it runs, and the
// stand-ins the steps read the daemon's writes back from.
type childAdoptionLive struct {
	liveProof
	rt    *fake.Runtime
	built *built
	// tree is the live tree's root, T, whose design gate is approved, so a todo child that joins
	// it starts planning once it has a slot; T stays in planning on its own slot throughout, since
	// an open child of it stops no phase under way. filler, X, is a second tree holding a slot
	// until step 2 parks it; and opener, Z, a third holding the last slot until step 1 parks it.
	tree, filler, opener string
	// seq is the Dispatch sequence the next envelope the driver publishes carries.
	seq int64
}

// TestAQueuedRootUnderALiveTreeJoinsItLive drives the seven steps of the proof against one booted
// daemon.
func TestAQueuedRootUnderALiveTreeJoinsItLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newChildAdoptionLive(t)
	r.step("queued-root-leaves-the-line", r.queuedRootLeavesTheLine)
	r.step("held-under-an-unreleased-child", r.heldUnderAnUnreleasedChild)
	r.step("child-of-an-ancestry-held-root-waits-with-it", r.childOfAnAncestryHeldRootWaitsWithIt)
	r.step("ancestry-held-past-a-parked-root-on-its-chain", r.ancestryHeldPastAParkedRootOnItsChain)
	r.step("ancestry-held-root-queues-once-its-parent-leaves", r.ancestryHeldRootQueuesOnceItsParentLeaves)
	r.step("a-root-that-ran-keeps-queueing", r.aRootThatRanKeepsQueueing)
	r.step("ancestry-held-root-queues-once-a-recorded-ancestor-leaves", r.ancestryHeldRootQueuesOnceARecordedAncestorLeaves)
}

// newChildAdoptionLive boots the daemon over the script's broker with the live tree and the two
// other slotted trees recorded, and registers the live tree's architect.
func newChildAdoptionLive(t *testing.T) *childAdoptionLive {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/child-adoption.sh")
	proof.cfg.AdmissionCap = childAdoptionCap
	rt := fake.NewRuntime()
	rt.InPod = true
	r := &childAdoptionLive{
		liveProof: proof, rt: rt, built: &built{},
		tree: proof.cfg.Project + "-1", filler: proof.cfg.Project + "-2", opener: proof.cfg.Project + "-25", seq: 1,
	}
	r.seedTrees()
	proof.board.approve(childAdoptionGate, 1, 1)
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = childAdoptionGitHub(t)
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	r.registerArchitect()
	return r
}

// childAdoptionGitHub is GitHub as this proof's daemon reads it: every repository has default
// branch main at one commit, each issue branch the workflow creates there is taken, and its GraphQL
// root knows no pull request, so each disarm finishes with nothing armed. Nothing reaches
// github.com.
func childAdoptionGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case r.Method == http.MethodGet && isRepository && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && isRepository && strings.HasSuffix(rest, "/git/ref/heads/main"):
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"base-main"}}`)
		case r.Method == http.MethodPost && isRepository && strings.HasSuffix(rest, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

// seedTrees records the three trees admission's cap holds as the daemon would hold them mid-run: T
// in planning with its slot, which it keeps while a child of it is open, its approved design gate,
// the version of that design its planner and its architect took (the baselines its planning start
// and its gate's opening write, so neither of them is owed news, which would ask for Dispatch's
// review history, which the stand-in does not serve), its lifecycle open under the workflow and
// its architect claim as a launch a previous daemon began and never recorded, which the boot
// relaunches; and X and Z, two more roots in planning holding the other slots.
func (r *childAdoptionLive) seedTrees() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	trees := []string{r.tree, r.filler, r.opener}
	for _, key := range trees {
		r.board.show(key, "in_progress")
	}
	approved := 1
	r.write("the live tree and the two other slotted trees", func(tx pgx.Tx) error {
		for i, key := range trees {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
				Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: fmt.Sprintf("A%d", i),
				LastDispatchSeq: r.seq, HandedOver: true,
			}, phase.Planning); err != nil {
				return err
			}
		}
		if err := r.admit(ctx, tx, trees...); err != nil {
			return err
		}
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.tree, ArtifactID: childAdoptionGate, LatestVersion: 1, ApprovedVersion: &approved}); err != nil {
			return err
		}
		if err := r.records.BaselineAgentTold(ctx, tx, r.tree, record.ToldAgent{}, r.tree, time.Now()); err != nil {
			return err
		}
		if err := r.records.BaselineTold(ctx, tx, r.tree, r.tree, time.Now()); err != nil {
			return err
		}
		return nil
	})
	r.board.approve(childAdoptionGate, approved, 1)
	for _, key := range trees {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", key, err)
		}
	}
	architect := r.token(r.tree, claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: r.tree, Issue: r.tree, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	writePrompt(t, r.cfg, architect)
}

// registerArchitect brings T's relaunched architect claim to ready, as its pane's shim and its
// agent do: it waits for the launch, dials the worker stream with the launch's boot token,
// registers the session and reports it ready.
func (r *childAdoptionLive) registerArchitect() {
	t := r.t
	t.Helper()
	token := r.token(r.tree, claim.RoleArchitect)
	testwait.Eventually(t, "the launch of "+string(token), func() bool { return r.launched(token) })
	launch := lastLaunch(t, r.rt, token)
	dialShim(t, r.built.address, launch.BootToken)
	const session = "ses_architect"
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
}

// token is the claim token of role on issue, as the daemon spells it.
func (r *childAdoptionLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// launched says whether the fake runtime was asked to launch token's claim.
func (r *childAdoptionLive) launched(token claim.Token) bool {
	return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
	})
}

// write runs body in one transaction against the daemon's own database, failing the test with
// what it was seeding on an error.
func (r *childAdoptionLive) write(what string, body func(tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return body(tx)
	}); err != nil {
		r.t.Fatalf("seed %s: %v", what, err)
	}
	r.note("seeded: %s", what)
}

// recorded is the daemon's own record of key in its PostgreSQL, nil when it records none.
func (r *childAdoptionLive) recorded(key string) *record.Issue {
	r.t.Helper()
	var issue *record.Issue
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(context.Background(), tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the record of %s: %v", key, err)
	}
	return issue
}

// inTree requires the daemon's record of key to name tree as its tree, and returns the record.
func (r *childAdoptionLive) inTree(key, tree string) record.Issue {
	r.t.Helper()
	issue := r.recorded(key)
	if issue == nil {
		r.t.Fatalf("the daemon records no %s", key)
	}
	if issue.Tree != tree {
		r.t.Fatalf("the daemon records %s in the tree of %s, want %s", key, issue.Tree, tree)
	}
	return *issue
}

// state is GET /legion/v1/state now.
func (r *childAdoptionLive) state() api.State {
	r.t.Helper()
	return r.d.state()
}

// waiting says whether key is in GET /legion/v1/state's admission.waiting now.
func (r *childAdoptionLive) waiting(key string) bool {
	r.t.Helper()
	return slices.Contains(r.state().Admission.Waiting, key)
}

// waitFor polls the state until want is true of key; when the wait times out, it logs what the
// state and the daemon's record last showed of key.
func (r *childAdoptionLive) waitFor(what, key string, want func(api.Issue) bool) api.Issue {
	r.t.Helper()
	var last api.State
	held := false
	defer func() {
		if !held {
			r.t.Logf("%s as last seen: %s", key, r.describe(last, key))
		}
	}()
	testwait.Eventually(r.t, what, func() bool {
		last = r.state()
		issue, ok := last.Issues[key]
		return ok && want(issue)
	})
	held = true
	return last.Issues[key]
}

// describe is key as state shows it, with the tree the daemon's record names.
func (r *childAdoptionLive) describe(state api.State, key string) string {
	issue, ok := state.Issues[key]
	if !ok {
		return "not in the state"
	}
	slot, architect, tree := "none", "none", "none"
	if issue.Slot != nil {
		slot = fmt.Sprint(issue.Slot.Index)
	}
	if issue.Architect != nil {
		architect = issue.Architect.State
	}
	if recorded := r.recorded(key); recorded != nil {
		tree = recorded.Tree
	}
	return fmt.Sprintf("phase %s, generation %d, status %s, slot %s, architect %s, workers %v, admission.waiting %v, recorded in the tree of %s",
		issue.Phase, issue.Generation, issue.Status, slot, architect, slices.Sorted(maps.Keys(issue.Workers)), state.Admission.Waiting, tree)
}

// waitWaiting waits for key to be in admission.waiting.
func (r *childAdoptionLive) waitWaiting(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, key+" in admission.waiting", func() bool { return r.waiting(key) })
	r.note("read back: %s is in admission.waiting %v", key, r.state().Admission.Waiting)
}

// planning says whether issue is in planning with a planner claim.
func planning(issue api.Issue) bool {
	_, planner := issue.Workers[claim.RolePlanner]
	return issue.Phase == phase.Planning && planner
}

// runsInTree requires key, as GET /legion/v1/state shows it, to be planning with its planner's
// claim and its own architect's claim, which its first phase start starts beside the planner's
// (workflow's Engine.StartFirstPhase), the fake runtime asked to launch that architect, key
// holding a slot of its own, which a child's first phase takes as every started issue does, and
// out of the admission line.
func (r *childAdoptionLive) runsInTree(key string) api.Issue {
	r.t.Helper()
	got := r.waitFor(key+" planning on a slot of its own with its planner's claim and its own architect's", key, func(got api.Issue) bool {
		return planning(got) && got.Architect != nil && got.Slot != nil
	})
	architect := r.token(key, claim.RoleArchitect)
	testwait.Eventually(r.t, "the launch of "+string(architect), func() bool { return r.launched(architect) })
	if r.waiting(key) {
		r.t.Fatalf("%s is still in admission.waiting %v", key, r.state().Admission.Waiting)
	}
	r.note("read back: %s is in %s at generation %d on admission slot %d with its planner's claim %s and its own architect's claim %s, the fake runtime asked to launch %s, not in admission.waiting",
		key, got.Phase, got.Generation, got.Slot.Index, got.Workers[claim.RolePlanner].Claim.State, got.Architect.State, architect)
	return got
}

// waitsForASlot requires key, as GET /legion/v1/state shows it now, to be a child that has joined
// T and waits in admission.waiting for a slot of its own: admitted, holding no slot, with no
// architect's claim and no launch of one, since its architect starts only with its first phase.
func (r *childAdoptionLive) waitsForASlot(key string) {
	r.t.Helper()
	got := r.issue(key)
	if got.Phase != phase.Admitted || got.Slot != nil || got.Architect != nil || r.launched(r.token(key, claim.RoleArchitect)) || !r.waiting(key) {
		r.t.Fatalf("%s is %s, slot %v, architect %v, waiting %v: want it admitted in admission.waiting with no slot and no architect while every slot is held",
			key, got.Phase, got.Slot, got.Architect, r.waiting(key))
	}
	r.note("read back: %s is %s in admission.waiting %v, with no slot and no architect: every slot is held", key, got.Phase, r.state().Admission.Waiting)
}

// backlogAndFree is a person's move of key to backlog from the Dispatch dashboard, key a child a
// step started that GET /legion/v1/state shows in T's tree. The move is a person's because
// Dispatch takes no backlog of an agent session on a child. key leaves the workflow and the slot
// its first phase took is freed: the child waiting next in T takes it, or it stands free for the
// next step.
func (r *childAdoptionLive) backlogAndFree(key string) {
	r.t.Helper()
	if got := r.issue(key); got.Tree != r.tree {
		r.t.Fatalf("GET /legion/v1/state shows %s in the tree of %q, want %s", key, got.Tree, r.tree)
	}
	r.note("read back: GET /legion/v1/state shows %s in the tree of %s", key, r.tree)
	r.board.mu.Lock()
	issue := r.board.issues[key]
	r.board.mu.Unlock()
	r.publishIssue(key, "backlog", issue.parent, issue.handed)
	r.note("drove a person's move of %s to backlog: an issue.updated envelope, actor operator", key)
	r.waitFor(key+" out of the workflow with its slot freed", key, func(got api.Issue) bool { return got.Phase == phase.Done && got.Slot == nil })
	r.note("read back: %s is at %s in backlog and holds no slot, admission.active %v", key, phase.Done, r.state().Admission.Active)
}

// key is this run's issue n.
func (r *childAdoptionLive) key(n int) string { return fmt.Sprintf("%s-%d", r.cfg.Project, n) }

// treeKeepsItsPhase requires T, over liveSettle after what, to stay in planning on its own slot:
// an open child of it stops no phase under way and holds only its next start.
func (r *childAdoptionLive) treeKeepsItsPhase(what string) {
	r.t.Helper()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if got := r.issue(r.tree); got.Phase != phase.Planning || got.Slot == nil {
			r.t.Fatalf("within %s of %s, %s is %s holding slot %v, want it still planning on its own slot", liveSettle, what, r.tree, got.Phase, got.Slot)
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.note("read back over %s after %s: %s stayed in %s on admission slot %d", liveSettle, what, r.tree, phase.Planning, r.issue(r.tree).Slot.Index)
}

// Step 1 (AC1). C, a labelled todo root with no parent, queues in admission while every slot is
// held. A person makes it a child of T, and Dispatch's event says so: C joins T, and T's architect
// is told. T stays in planning on its own slot, since an open child stops no phase under way, so C
// waits in the line for a slot of its own until a person moves Z to backlog; C then takes Z's
// slot, while T and X keep theirs, and plans under T's open gate with its own architect, which its
// first phase start starts in T, and keeps running there. A person then moves C to backlog, so no
// child of T holds a slot when step 2 begins: T, still in planning on the slot it held throughout,
// and X hold the only slots.
func (r *childAdoptionLive) queuedRootLeavesTheLine() {
	t := r.t
	c := r.key(3)
	r.publishIssue(c, "todo", "", true)
	r.note("drove %s labelled todo with no parent: a notifications.dispatch.issue.%s.issue.updated envelope", c, c)
	r.waitWaiting(c)
	r.publishIssue(c, "todo", r.tree, true)
	r.note("drove %s's re-parent under %s: an issue.updated envelope, status todo, parent %s", c, r.tree, r.tree)
	testwait.Eventually(t, "the daemon's record of "+c+" in the tree of "+r.tree, func() bool {
		recorded := r.recorded(c)
		return recorded != nil && recorded.Tree == r.tree
	})
	recorded := r.inTree(c, r.tree)
	r.note("read back: the daemon records %s in the tree of %s at generation %d, parent %s", c, recorded.Tree, recorded.Generation, *recorded.Parent)
	r.treeKeepsItsPhase("the join of " + c)
	r.waitsForASlot(c)
	r.publishIssue(r.opener, "backlog", "", true)
	r.note("drove %s, the third slotted tree, to backlog: an issue.updated envelope", r.opener)
	r.waitFor(r.opener+"'s slot freed", r.opener, func(got api.Issue) bool { return got.Slot == nil })
	got := r.runsInTree(c)
	state := r.state()
	if active, want := slices.Sorted(slices.Values(state.Admission.Active)), slices.Sorted(slices.Values([]string{r.tree, c, r.filler})); !slices.Equal(active, want) {
		t.Fatalf("admission.active is %v, want %v: %s on the slot %s freed, beside the slots of %s and %s", state.Admission.Active, want, c, r.opener, r.tree, r.filler)
	}
	r.note("read back: admission.active %v of cap %d: %s on the slot %s freed, %s and %s still on theirs", state.Admission.Active, state.Admission.Cap, c, r.opener, r.tree, r.filler)
	if got.Generation != recorded.Generation {
		t.Fatalf("the state shows %s at generation %d and the record at %d", c, got.Generation, recorded.Generation)
	}
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if got := r.issue(c); got.Slot == nil || got.Architect == nil || r.waiting(c) {
			t.Fatalf("within %s of starting, %s lost its slot or its own architect's claim, or went back to the line: %+v", liveSettle, c, got)
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.inTree(c, r.tree)
	r.note("read back over %s: %s kept its slot and its own architect's claim, stayed out of the line, and is still recorded in the tree of %s", liveSettle, c, r.tree)
	want := fmt.Sprintf("%s joined the tree of %s from the admission queue", c, r.tree)
	testwait.Eventually(t, "the child-status notice to the architect of "+r.tree, func() bool {
		return slices.ContainsFunc(r.architectNotices(r.tree, "child-status"), func(told listenerPublish) bool { return told.Payload == want })
	})
	r.note("read back: a child-status notice on %s's architect topic — %s", r.tree, want)
	r.backlogAndFree(c)
	r.treeKeepsItsPhase("the leave of its last open child")
}

// Step 2 (D2). P is a child of T on Dispatch alone, in backlog, never set todo and never
// recorded. H, a labelled todo issue under P, is recorded as a root of its own, but waits in no
// line: T, a live root, is on its Dispatch chain. X then leaves, freeing a second slot, and H
// still takes no slot and no architect. A person then sets P todo: P is recorded in T and waits
// for its open child H, and admission's sweep adopts H, its recorded parent now in T, into T under
// P, where it plans on a slot of its own. A person then moves H to backlog; P, with no child open,
// plans in T, and a person moves it to backlog too.
func (r *childAdoptionLive) heldUnderAnUnreleasedChild() {
	t := r.t
	p, h := r.key(7), r.key(8)
	r.board.place(p, "backlog", r.tree, false)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon has no event of it", p, r.tree)
	r.publishIssue(h, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", h, p)
	testwait.Eventually(t, "the daemon's record of "+h, func() bool { return r.recorded(h) != nil })
	if recorded := r.recorded(h); recorded.Tree != h {
		t.Fatalf("the daemon records %s in the tree of %s, want a root of its own while its parent is unrecorded", h, recorded.Tree)
	}
	held := func(when string) {
		t.Helper()
		got := r.issue(h)
		if r.waiting(h) || got.Slot != nil || got.Architect != nil || r.launched(r.token(h, claim.RoleArchitect)) {
			t.Fatalf("%s, %s is waiting %v, slot %v, architect %v: want out of the line with no slot and no architect", when, h, r.waiting(h), got.Slot, got.Architect)
		}
	}
	held("recorded")
	r.note("read back: the daemon records %s as a root of its own, and it is not in admission.waiting %v, with no slot and no architect", h, r.state().Admission.Waiting)

	r.publishIssue(r.filler, "backlog", "", true)
	r.note("drove %s, the second slotted tree, to backlog: an issue.updated envelope", r.filler)
	r.waitFor(r.filler+"'s slot freed", r.filler, func(got api.Issue) bool { return got.Slot == nil })
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		held("with a slot free")
		time.Sleep(100 * time.Millisecond)
	}
	state := r.state()
	if !slices.Equal(state.Admission.Active, []string{r.tree}) {
		t.Fatalf("admission.active is %v, want %s's slot alone", state.Admission.Active, r.tree)
	}
	r.note("read back over %s: admission.active %v of cap %d, admission.waiting %v, and %s holds no slot and no architect",
		liveSettle, state.Admission.Active, state.Admission.Cap, state.Admission.Waiting, h)

	r.startsParent(p, r.tree)
	r.adoptedUnder(h, p)
	r.runsInTree(h)
	r.backlogAndFree(h)
	r.runsInTree(p)
	r.backlogAndFree(p)
}

// Step 3 (a held root's tree is live). P3 is a child of T on Dispatch alone, in backlog, never set
// todo and never recorded. H3, a labelled todo issue under P3, is recorded as a root of its own
// and held out of the line under T. K3, a labelled todo issue under H3, is recorded in H3's tree,
// which is live while H3 is held, and waits with it: with two slots standing free, neither takes
// a slot or an architect. A person then sets P3 todo, which is recorded in T and waits for H3, and
// admission's sweep adopts H3 into T under P3, K3 moving with it. K3 plans on one of the free
// slots, while H3, whose own child is open, waits out of the line with no slot and no architect,
// as every parent waits for its open children (admit's children first). Once a person moves K3 to
// backlog, H3 plans on a slot of its own, then P3 once H3 is moved to backlog, and a person moves
// each to backlog.
func (r *childAdoptionLive) childOfAnAncestryHeldRootWaitsWithIt() {
	t := r.t
	p, h, k := r.key(13), r.key(14), r.key(15)
	r.board.place(p, "backlog", r.tree, false)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon has no event of it", p, r.tree)
	r.publishIssue(h, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", h, p)
	r.recordedAsAncestryHeld(h)
	r.publishIssue(k, "todo", h, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", k, h)
	testwait.Eventually(t, "the daemon's record of "+k, func() bool { return r.recorded(k) != nil })
	recorded := r.inTree(k, h)
	r.note("read back: the daemon records %s in the tree of %s, parent %s", k, recorded.Tree, *recorded.Parent)
	r.ancestryHeldWithASlotFree(h, k)

	r.startsParent(p, r.tree)
	r.adoptedUnder(h, p)
	r.adoptedUnder(k, h)
	r.runsInTree(k)
	if got := r.issue(h); got.Phase != phase.Admitted || got.Slot != nil || got.Architect != nil || r.waiting(h) || r.launched(r.token(h, claim.RoleArchitect)) {
		t.Fatalf("%s is %s, slot %v, architect %v, waiting %v while its child %s runs: want it admitted out of the line with no slot and no architect, waiting for its open child",
			h, got.Phase, got.Slot, got.Architect, r.waiting(h), k)
	}
	r.note("read back: %s is %s, out of admission.waiting, with no slot and no architect, while its own child %s runs", h, phase.Admitted, k)
	r.backlogAndFree(k)
	r.runsInTree(h)
	r.backlogAndFree(h)
	r.runsInTree(p)
	r.backlogAndFree(p)
}

// Step 4 (held past a parked root). Q6 is recorded as a root of its own, parked in backlog, and
// Dispatch shows it in backlog under T. P6, on Dispatch alone, is in backlog under Q6, never set
// todo and never recorded. R6, a labelled todo issue under P6, is held out of the line under T,
// the live root its chain reaches past Q6, whose own tree is not live, while two slots stand
// free. Dispatch then delivers P6's own event. A person sets Q6 todo under T, and admission's
// sweep adopts it into T from its own tree; a person then sets P6 todo, which is recorded in T.
// Each waits for its open child, and admission's sweep adopts R6 into T under P6, where it plans
// on a slot of its own. A person moves R6 to backlog, then P6 and Q6 in turn once each plans with
// no child open.
func (r *childAdoptionLive) ancestryHeldPastAParkedRootOnItsChain() {
	q, p, h := r.key(21), r.key(22), r.key(23)
	ctx := context.Background()
	r.board.place(q, "backlog", r.tree, true)
	r.write(fmt.Sprintf("%s, a root of its own parked in backlog", q), func(tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: q, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: q, Project: r.cfg.Project,
			Title: q, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "E",
			LastDispatchSeq: r.seq, HandedOver: true,
		}, phase.Done)
		return err
	})
	r.inTree(q, q)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon records it with no parent and has no event of the re-parent", q, r.tree)
	r.board.place(p, "backlog", q, false)
	r.note("the Dispatch stand-in shows %s backlog under %s, under %s; the daemon has no event of %s", p, q, r.tree, p)
	r.publishIssue(h, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", h, p)
	testwait.Eventually(r.t, "the daemon's record of "+h, func() bool { return r.recorded(h) != nil })
	r.ancestryHeldWithASlotFree(h)
	r.recordedAsAncestryHeld(h)

	// A parent waits only on a child its copy of Dispatch holds (record.ChildOpen reads the
	// daemon's mirror), and the hold above read P6 from Dispatch's chain alone; Dispatch delivers
	// every event of its project, so P6's own event reaches the daemon before a person sets Q6
	// todo.
	r.waitProcessedEvent(r.publishIssue(p, "backlog", q, false))
	r.note("drove %s's own event, which the daemon took: an issue.updated envelope, status backlog, parent %s", p, q)
	r.startsParent(q, r.tree)
	r.startsParent(p, q)
	r.adoptedUnder(h, p)
	r.runsInTree(h)
	r.backlogAndFree(h)
	r.runsInTree(p)
	r.backlogAndFree(p)
	r.runsInTree(q)
	r.backlogAndFree(q)
}

// Step 5 (D2, the parent moved). P2 is a child of T on Dispatch alone, in backlog, never set todo
// and never recorded. H2, a labelled todo issue under P2, is recorded as a root of its own and held
// out of the line under T while two slots stand free. A person then moves P2 to no parent, and
// Dispatch's event of P2 says so: P2 stays unrecorded, and H2, a labelled todo root under no live
// tree, queues as its own root again and takes a free slot and an architect of its own, as any
// root admitted from the line does.
func (r *childAdoptionLive) ancestryHeldRootQueuesOnceItsParentLeaves() {
	t := r.t
	p, h := r.key(9), r.key(10)
	r.board.place(p, "backlog", r.tree, false)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon has no event of it", p, r.tree)
	r.publishIssue(h, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", h, p)
	r.recordedAsAncestryHeld(h)
	r.ancestryHeldWithASlotFree(h)

	r.publishIssue(p, "backlog", "", false)
	r.note("drove %s's move to no parent: the Dispatch stand-in shows it backlog with no parent, and its own issue.updated envelope, status backlog, no parent", p)
	r.takesTheFreeSlot(h)
	if r.recorded(p) != nil {
		t.Fatalf("the daemon records %s, want it unrecorded: nobody set it todo", p)
	}
	r.note("read back: the daemon records no %s", p)
}

// Step 6 (a root that ran). H2 moves to backlog, freeing its slot. R ran as a tree of its own: the
// store holds a tree lifecycle under its key, as R's admission from the line would have opened.
// P4 is a child of T on Dispatch alone, in backlog, never set todo and never recorded. R, labelled
// todo under P4, is not held under T, whose tree could never adopt it (workflow's RanAsRoot): it
// queues as its own root and takes a free slot and an architect of its own.
func (r *childAdoptionLive) aRootThatRanKeepsQueueing() {
	p, root := r.key(16), r.key(17)
	r.frees(r.key(10), r.key(9), "the root step 5 slotted")
	if _, err := r.st.OpenTreeLifecycle(context.Background(), r.project, root, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	r.note("seeded: a tree lifecycle under %s, opened by the workflow as a root's admission from the line opens one; the daemon records no %s", root, root)
	r.board.place(p, "backlog", r.tree, false)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon has no event of it", p, r.tree)
	r.publishIssue(root, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", root, p)
	r.takesTheFreeSlot(root)
}

// Step 7 (a recorded ancestor moved). R moves to backlog, freeing its slot. Q is a member of T,
// parked in backlog. P5, on Dispatch alone, is in backlog under Q, never set todo and never
// recorded. H5, a labelled todo issue under P5, is held out of the line under T, the root its
// chain reaches through Q, while two slots stand free. A person then moves Q to no parent, and
// Dispatch's event of Q says so: though the daemon records Q, the event reads H5's chain again, and
// H5 queues as its own root and takes a free slot and an architect of its own.
func (r *childAdoptionLive) ancestryHeldRootQueuesOnceARecordedAncestorLeaves() {
	q, p, h := r.key(18), r.key(19), r.key(20)
	r.frees(r.key(17), r.key(16), "the root step 6 slotted")
	ctx := context.Background()
	tree := r.tree
	r.board.place(q, "backlog", tree, false)
	r.write(fmt.Sprintf("%s, a member of the tree of %s parked in backlog", q, tree), func(tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: q, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: tree, Project: r.cfg.Project,
			Title: q, Parent: &tree, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "D",
			LastDispatchSeq: r.seq,
		}, phase.Done)
		return err
	})
	r.inTree(q, tree)
	r.board.place(p, "backlog", q, false)
	r.note("the Dispatch stand-in shows %s backlog under %s, under %s; the daemon has no event of %s", p, q, tree, p)
	r.publishIssue(h, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", h, p)
	r.recordedAsAncestryHeld(h)
	r.ancestryHeldWithASlotFree(h)

	r.publishIssue(q, "backlog", "", false)
	r.note("drove %s's move to no parent: the Dispatch stand-in shows it backlog with no parent, and its own issue.updated envelope, status backlog, no parent", q)
	r.takesTheFreeSlot(h)
	if r.recorded(p) != nil {
		r.t.Fatalf("the daemon records %s, want it unrecorded: nobody set it todo", p)
	}
	r.note("read back: the daemon records no %s", p)
}

// recordedAsAncestryHeld waits for the daemon's record of key and requires it a root of its own held under
// T: its tree its own, T on the Dispatch chain it records (Ancestry).
func (r *childAdoptionLive) recordedAsAncestryHeld(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's record of "+key, func() bool { return r.recorded(key) != nil })
	recorded := r.recorded(key)
	if recorded.Tree != key || !slices.Contains(recorded.Ancestry, r.tree) {
		r.t.Fatalf("the daemon records %s in the tree of %s with Dispatch chain %q, want a root of its own held under %s", key, recorded.Tree, recorded.Ancestry, r.tree)
	}
	r.note("read back: the daemon records %s as a root of its own, its Dispatch chain %v", key, recorded.Ancestry)
}

// ancestryHeldWithASlotFree requires each of keys, over liveSettle, out of admission.waiting with
// no slot, no architect and no launch of an architect of its own, while the cap's other slots
// stand free: admission.active is T's slot alone.
func (r *childAdoptionLive) ancestryHeldWithASlotFree(keys ...string) {
	t := r.t
	t.Helper()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		for _, key := range keys {
			got := r.issue(key)
			if r.waiting(key) || got.Slot != nil || got.Architect != nil || r.launched(r.token(key, claim.RoleArchitect)) {
				t.Fatalf("held under %s, %s is waiting %v, slot %v, architect %v: want out of the line with no slot and no architect", r.tree, key, r.waiting(key), got.Slot, got.Architect)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	state := r.state()
	if !slices.Equal(state.Admission.Active, []string{r.tree}) || state.Admission.Cap != childAdoptionCap {
		t.Fatalf("admission.active is %v of cap %d, want %s's slot alone of %d, so a slot stands free", state.Admission.Active, state.Admission.Cap, r.tree, childAdoptionCap)
	}
	r.note("read back over %s: admission.active %v of cap %d, admission.waiting %v, and %s: no slot, no architect, no launch of one",
		liveSettle, state.Admission.Active, state.Admission.Cap, state.Admission.Waiting, strings.Join(keys, ", "))
}

// takesTheFreeSlot requires key, within the bounded wait, to hold a free slot with its
// architect's claim, the fake runtime asked to launch that architect, key in admission.active and
// out of admission.waiting, and the daemon's record of it a root of its own, T on no chain it records.
func (r *childAdoptionLive) takesTheFreeSlot(key string) {
	t := r.t
	t.Helper()
	architect := r.token(key, claim.RoleArchitect)
	got := r.waitFor(key+" in the free slot with an architect of its own", key, func(got api.Issue) bool {
		return got.Slot != nil && got.Architect != nil
	})
	testwait.Eventually(t, "the launch of "+string(architect), func() bool { return r.launched(architect) })
	state := r.state()
	if slices.Contains(state.Admission.Waiting, key) || !slices.Contains(state.Admission.Active, key) {
		t.Fatalf("%s holds slot %d, but admission.active is %v and admission.waiting %v: want it active and not waiting", key, got.Slot.Index, state.Admission.Active, state.Admission.Waiting)
	}
	r.note("read back: %s holds admission slot %d with its architect's claim %s, the fake runtime was asked to launch %s, admission.active %v, admission.waiting %v",
		key, got.Slot.Index, got.Architect.State, architect, state.Admission.Active, state.Admission.Waiting)
	recorded := r.recorded(key)
	if recorded.Tree != key || slices.Contains(recorded.Ancestry, r.tree) {
		t.Fatalf("the daemon records %s in the tree of %s with Dispatch chain %q, want its own tree with %s on no chain", key, recorded.Tree, recorded.Ancestry, r.tree)
	}
	r.note("read back: the daemon records %s in its own tree, its Dispatch chain %v, which holds no %s", key, recorded.Ancestry, r.tree)
}

// frees moves key, the root which says a previous step slotted, to backlog under parent by
// envelope, as a person's move from the Dispatch dashboard, and waits for its slot to be freed.
func (r *childAdoptionLive) frees(key, parent, which string) {
	r.t.Helper()
	r.publishIssue(key, "backlog", parent, true)
	r.note("drove %s, %s, to backlog: an issue.updated envelope", key, which)
	r.waitFor(key+"'s slot freed", key, func(got api.Issue) bool { return got.Slot == nil })
	r.note("read back: %s holds no slot, admission.active %v", key, r.state().Admission.Active)
}

// startsParent is a person's todo of key, a parent the daemon has not recorded in T, in backlog on
// Dispatch under parent, delivered as the move's Dispatch event. The daemon records key in T under
// parent: the workflow from the event, or, for a root of its own, admission's sweep
// (adoptQueuedRoots). Over liveSettle key stands admitted, out of the line, with no slot and no
// architect, as every parent waits for an open child in the daemon's copy of Dispatch before its
// first phase (admit's children first).
func (r *childAdoptionLive) startsParent(key, parent string) {
	t := r.t
	t.Helper()
	r.board.mu.Lock()
	handed := r.board.issues[key].handed
	r.board.mu.Unlock()
	r.publishIssue(key, "todo", parent, handed)
	r.note("drove a person's move of %s to todo under %s: an issue.updated envelope, actor operator", key, parent)
	testwait.Eventually(t, "the daemon's record of "+key+" in the tree of "+r.tree+" at admitted", func() bool {
		recorded := r.recorded(key)
		return recorded != nil && recorded.Tree == r.tree && recorded.Phase == phase.Admitted
	})
	if recorded := r.inTree(key, r.tree); recorded.Parent == nil || *recorded.Parent != parent {
		t.Fatalf("the daemon records %s under %v, want under %s", key, recorded.Parent, parent)
	}
	architect := r.token(key, claim.RoleArchitect)
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if got := r.issue(key); got.Phase != phase.Admitted || got.Slot != nil || got.Architect != nil || r.waiting(key) || r.launched(architect) {
			t.Fatalf("%s is %s, slot %v, architect %v, waiting %v: want it admitted out of the line with no slot and no architect, waiting for its open child",
				key, got.Phase, got.Slot, got.Architect, r.waiting(key))
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.note("read back over %s: the daemon records %s in the tree of %s under %s, admitted, out of admission.waiting, with no slot and no architect",
		liveSettle, key, r.tree, parent)
}

// adoptedUnder waits for the daemon's record of key, a root held under T or a member of that
// root's tree, to name T as its tree and parent as its parent: admission's sweep adopts the root,
// its tree with it, once the root's parent is recorded in T (admit's adoptQueuedRoots).
func (r *childAdoptionLive) adoptedUnder(key, parent string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's record of "+key+" in the tree of "+r.tree+" under "+parent, func() bool {
		recorded := r.recorded(key)
		return recorded != nil && recorded.Tree == r.tree && recorded.Parent != nil && *recorded.Parent == parent
	})
	recorded := r.inTree(key, r.tree)
	r.note("read back: the daemon records %s in the tree of %s at generation %d, parent %s", key, recorded.Tree, recorded.Generation, *recorded.Parent)
}

// publishIssue publishes Dispatch's issue.updated event of key at status under parent ("" for
// none), labelled for Legion when handed, as a person's move from the Dispatch dashboard makes one,
// on the next sequence, and answers its event id. The event stands for a write already on
// Dispatch's board, so the board shows it first, and stores the event (publishDispatch).
func (r *childAdoptionLive) publishIssue(key, status, parent string, handed bool) string {
	r.t.Helper()
	r.board.place(key, status, parent, handed)
	r.seq++
	var parentKey any
	if parent != "" {
		parentKey = parent
	}
	return r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": r.seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": key, "status": status, "title": key, "parent": parentKey, "rank": "M",
			"labels": liveDispatchLabels(handed), "last_seq": r.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		},
	})
}

// waitProcessedEvent waits for the daemon's processed_events row of the Dispatch envelope
// eventID, which the intake writes in the transaction that applies the event, so a step's next
// call follows that event's fact. No route shows the row.
func (r *childAdoptionLive) waitProcessedEvent(eventID string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's processed_events row for "+eventID, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where event_id = $1)", eventID).Scan(&taken); err != nil {
			r.t.Fatalf("read the processed event %s: %v", eventID, err)
		}
		return taken
	})
}
