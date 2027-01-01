//go:build e2e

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
	childAdoptionCap     = 3
	childAdoptionSeedSeq = 1
	childAdoptionGate    = "5b7c9e1a-3d2f-4a6b-8c0e-1f3a5b7d9e2c"
	childAdoptionWait    = 15 * time.Second
)

type childAdoptionLive struct {
	liveProof
	rt                  *fake.Runtime
	built               *built
	tree, filler, spare string
	parentSlot          api.SlotView
	architect           *childAdoptionArchitect
	github              string
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestAQueuedRootUnderALiveTreeJoinsItLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newChildAdoptionLive(t)
	r.step("queued-root-leaves-the-line", r.queuedRootLeavesTheLine)
	r.step("reparented-root-waits-for-a-slot", r.reparentedRootWaitsForASlot)
	r.step("held-under-an-unreleased-child", r.heldUnderAnUnreleasedChild)
	r.step("child-of-an-ancestry-held-root-waits-with-it", r.childOfAnAncestryHeldRootWaitsWithIt)
	r.step("ancestry-held-past-a-parked-root-on-its-chain", r.ancestryHeldPastAParkedRootOnItsChain)
	r.step("ancestry-held-root-queues-once-its-parent-leaves", r.ancestryHeldRootQueuesOnceItsParentLeaves)
	r.step("a-root-that-ran-keeps-queueing", r.aRootThatRanKeepsQueueing)
	r.step("ancestry-held-root-queues-once-a-recorded-ancestor-leaves", r.ancestryHeldRootQueuesOnceARecordedAncestorLeaves)
	r.step("ancestry-held-root-queues-when-its-parent-closes-and-leaves", r.ancestryHeldRootQueuesWhenItsParentClosesAndLeaves)
	r.step("committed-descendant-stop-survives-close-and-detach", r.committedDescendantStopSurvivesCloseAndDetach)
	r.step("descendant-label-removal-survives-close-and-detach", r.descendantLabelRemovalSurvivesCloseAndDetach)
	first, second := r.key(31), r.key(32)
	r.step("two-roots-fill-the-slots", func() { r.takesASlot(first); r.takesASlot(second) })
	r.step("a-todo-after-a-park-that-dispatch-cannot-show-at-a-restart", func() { r.todoAfterAParkThatDispatchCannotShowAtARestart(second, r.key(34)) })
	r.step("a-root-parked-after-its-new-issue-during-a-restart", r.rootParkedAfterItsNewIssueDuringARestart)
}

func newChildAdoptionLive(t *testing.T) *childAdoptionLive {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/child-adoption.sh")
	proof.cfg.AdmissionCap = childAdoptionCap
	rt := fake.NewRuntime()
	rt.InPod = true
	r := &childAdoptionLive{
		liveProof: proof, rt: rt, built: &built{},
		tree: proof.cfg.Project + "-1", filler: proof.cfg.Project + "-2", spare: proof.cfg.Project + "-24",
	}
	r.seedTrees()
	proof.board.approve(childAdoptionGate, 1, 1)
	r.github = childAdoptionGitHub(t)
	r.boot()
	r.architect = r.registerArchitect()
	r.parentSlot = r.slot(r.tree)
	return r
}

func (r *childAdoptionLive) boot() {
	r.t.Helper()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github
	o.controllerTicks = make(chan time.Time)
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
}

func (r *childAdoptionLive) restart(between func()) {
	r.t.Helper()
	r.d.stop()
	r.note("stopped the daemon")
	between()
	r.board.listing()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	dialShimUntilAcked(r.t, address, lastLaunch(r.t, r.rt, r.token(r.tree, claim.RoleArchitect)).BootToken)
	r.note("booted the daemon again on the same store, broker and Dispatch stand-in")
}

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

func (r *childAdoptionLive) seedTrees() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	trees := []string{r.tree, r.filler, r.spare}
	for _, key := range trees {
		r.board.show(key, "in_progress")
	}
	var childTasks []any
	for _, child := range []string{r.key(3), r.key(4)} {
		childTasks = append(childTasks, map[string]any{
			"id": child, "role": string(claim.RoleImplementer), "type": "implementation", "child_issue": child, "merges": false,
		})
	}
	r.board.mu.Lock()
	setOnce(r.board.plans, r.tree, "child-adoption-plan", map[string]any{
		"generation": 1, "source": "owner", "tasks": childTasks,
	})
	r.board.mu.Unlock()
	approved := 1
	r.write("the live tree and the two other slotted trees", func(tx pgx.Tx) error {
		for i, key := range trees {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
				Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: fmt.Sprintf("A%d", i),
				LastDispatchSeq: childAdoptionSeedSeq, HandedOver: true,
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

type childAdoptionArchitect struct {
	session string
}

func (r *childAdoptionLive) registerArchitect() *childAdoptionArchitect {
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
	return &childAdoptionArchitect{session: session}
}

func (r *childAdoptionLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *childAdoptionLive) launched(token claim.Token) bool {
	return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
	})
}

func (r *childAdoptionLive) write(what string, body func(tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return body(tx)
	}); err != nil {
		r.t.Fatalf("seed %s: %v", what, err)
	}
	r.note("seeded: %s", what)
}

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

func (r *childAdoptionLive) inLiveTree(key string) record.Issue {
	r.t.Helper()
	issue := r.inTree(key, r.tree)
	var parent string
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	if parent != r.tree {
		r.t.Fatalf("the daemon records %s with Dispatch parent %q, want %s", key, parent, r.tree)
	}
	return issue
}

func (r *childAdoptionLive) state() api.State {
	r.t.Helper()
	var state api.State
	testwait.WithinPolling(r.t, childAdoptionWait, 100*time.Millisecond, "a state snapshot without concurrent changes", func() bool {
		var read bool
		state, read = r.d.readState()
		return read
	})
	return state
}

func (r *childAdoptionLive) issue(key string) api.Issue {
	r.t.Helper()
	issue, ok := r.state().Issues[key]
	if !ok {
		r.t.Fatalf("the state records no issue %s", key)
	}
	return issue
}

func (r *childAdoptionLive) waiting(key string) bool {
	r.t.Helper()
	return slices.Contains(r.state().Admission.Waiting, key)
}

func admissionLineMatchesSlot(state api.State, key string, holdsSlot bool) bool {
	line := state.Issues[key].WaitingLine
	listed := slices.Contains(state.Admission.Waiting, key)
	if line == nil {
		return holdsSlot && !listed
	}
	return listed && line.HoldsSlot != nil && *line.HoldsSlot == holdsSlot
}

func (r *childAdoptionLive) slot(key string) api.SlotView {
	r.t.Helper()
	issue := r.issue(key)
	if issue.Slot == nil {
		r.t.Fatalf("%s holds no admission slot", key)
	}
	return *issue.Slot
}

func (r *childAdoptionLive) parentKeepsSlot() {
	r.t.Helper()
	want := r.parentSlot
	got := r.slot(r.tree)
	if got.Index != want.Index || !got.AdmittedAt.Equal(want.AdmittedAt) {
		r.t.Fatalf("%s now holds admission slot %d granted at %s, want its original slot %d granted at %s",
			r.tree, got.Index, got.AdmittedAt, want.Index, want.AdmittedAt)
	}
	r.note("read back: %s still holds its original admission slot %d", r.tree, got.Index)
}

func (r *childAdoptionLive) checkActiveSlots(keys ...string) {
	r.t.Helper()
	admission := r.state().Admission
	active, want := slices.Sorted(slices.Values(admission.Active)), slices.Sorted(slices.Values(keys))
	if !slices.Equal(active, want) || admission.Cap != childAdoptionCap {
		r.t.Fatalf("admission.active is %v of cap %d, want %v of cap %d", active, admission.Cap, want, childAdoptionCap)
	}
	r.note("read back: admission.active %v of cap %d", active, admission.Cap)
}

func (r *childAdoptionLive) waitFor(what, key string, want func(api.Issue) bool) api.Issue {
	r.t.Helper()
	var last api.State
	held := false
	defer func() {
		if !held {
			r.t.Logf("%s as last seen: %s", key, r.describe(last, key))
		}
	}()
	testwait.WithinPolling(r.t, childAdoptionWait, 100*time.Millisecond, what, func() bool {
		state, read := r.d.readState()
		if !read {
			return false
		}
		last = state
		issue, ok := last.Issues[key]
		return ok && want(issue)
	})
	held = true
	return last.Issues[key]
}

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

func (r *childAdoptionLive) waitWaiting(key string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, childAdoptionWait, 100*time.Millisecond, key+" in admission.waiting", func() bool { return r.waiting(key) })
	r.note("read back: %s is in admission.waiting %v", key, r.state().Admission.Waiting)
}

func planning(issue api.Issue) bool {
	_, planner := issue.Workers[claim.RolePlanner]
	return issue.Phase == phase.Planning && planner
}

func (r *childAdoptionLive) admittedInTree(key string) api.Issue {
	r.t.Helper()
	got := r.waitFor(key+" in progress on a slot of its own with its own architect's claim", key, func(got api.Issue) bool {
		return got.Phase == phase.Admitted && got.Status == "in_progress" && got.Architect != nil && got.Slot != nil
	})
	architect := r.token(key, claim.RoleArchitect)
	testwait.WithinPolling(r.t, childAdoptionWait, 100*time.Millisecond, "the launch of "+string(architect), func() bool { return r.launched(architect) })
	state := r.state()
	if !admissionLineMatchesSlot(state, key, true) {
		r.t.Fatalf("%s holds slot %d, but admission.waiting %v and its line entry %+v do not agree with that grant",
			key, got.Slot.Index, state.Admission.Waiting, state.Issues[key].WaitingLine)
	}
	r.inLiveTree(key)
	r.note("read back: %s is %s in %s at generation %d on admission slot %d with its own architect's claim %s, the fake runtime asked to launch %s",
		key, got.Status, got.Phase, got.Generation, got.Slot.Index, got.Architect.State, architect)
	return got
}

func (r *childAdoptionLive) waitsForASlot(key string) {
	r.t.Helper()
	state := r.state()
	got := state.Issues[key]
	if got.Phase != phase.Admitted || got.Slot != nil || got.Architect != nil || r.launched(r.token(key, claim.RoleArchitect)) ||
		!admissionLineMatchesSlot(state, key, false) {
		r.t.Fatalf("%s is %s, slot %v, architect %v, admission.waiting %v, line entry %+v: want it in the line without a slot or architect",
			key, got.Phase, got.Slot, got.Architect, state.Admission.Waiting, got.WaitingLine)
	}
	r.note("read back: %s is %s in admission.waiting %v, with no slot and no architect: every slot is held", key, got.Phase, state.Admission.Waiting)
}

func (r *childAdoptionLive) backlogAndFree(key string) int {
	r.t.Helper()
	slot := r.admittedInTree(key).Slot.Index
	r.board.mu.Lock()
	issue := r.board.issues[key]
	r.board.mu.Unlock()
	r.publishIssueBy(map[string]string{"kind": "session", "id": r.architect.session}, key, "backlog", issue.parent, issue.handed)
	r.note("drove %s's architect's own write of %s to backlog: an issue.updated envelope, actor %s", r.tree, key, r.architect.session)
	r.waitFor(key+" out of the workflow with its slot freed", key, func(got api.Issue) bool {
		return got.Phase == phase.Done && got.Status == "backlog" && got.Slot == nil
	})
	r.note("read back: %s is at %s in backlog and holds no slot, admission.active %v", key, phase.Done, r.state().Admission.Active)
	return slot
}

func (r *childAdoptionLive) key(n int) string { return fmt.Sprintf("%s-%d", r.cfg.Project, n) }

func (r *childAdoptionLive) queuedRootLeavesTheLine() {
	t := r.t
	c := r.key(3)
	spareSlot := r.slot(r.spare)
	r.publishIssue(c, "todo", "", true)
	r.note("drove %s labelled todo with no parent: a notifications.dispatch.issue.%s.issue.updated envelope", c, c)
	r.waitWaiting(c)
	r.publishIssue(c, "todo", r.tree, true)
	r.note("drove %s's re-parent under %s: an issue.updated envelope, status todo, parent %s", c, r.tree, r.tree)
	testwait.WithinPolling(t, childAdoptionWait, 100*time.Millisecond, "the daemon to record "+c+" under "+r.tree+" after the re-parent", func() bool {
		recorded := r.recorded(c)
		return recorded != nil && recorded.Tree == r.tree && recorded.Parent != nil && *recorded.Parent == r.tree
	})
	recorded := r.inLiveTree(c)
	r.note("read back: the daemon records %s in the tree of %s at generation %d, parent %s", c, recorded.Tree, recorded.Generation, *recorded.Parent)
	r.waitsForASlot(c)
	r.parentKeepsSlot()
	r.checkActiveSlots(r.tree, r.filler, r.spare)
	sparePark := r.frees(r.spare, "", "the spare slotted tree")
	got := r.admittedInTree(c)
	if got.Slot.Index != spareSlot.Index {
		t.Fatalf("%s holds slot %d, want slot %d freed by %s", c, got.Slot.Index, spareSlot.Index, r.spare)
	}
	r.checkActiveSlots(r.tree, r.filler, c)
	if got.Generation != recorded.Generation {
		t.Fatalf("the state shows %s at generation %d and the record at %d", c, got.Generation, recorded.Generation)
	}
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		r.inLiveTree(c)
		state := r.state()
		got = state.Issues[c]
		return got.Slot == nil || got.Slot.Index != spareSlot.Index || got.Architect == nil || !admissionLineMatchesSlot(state, c, true)
	}) {
		t.Fatalf("within %s of starting, %s lost its slot or its own architect's claim, or waited for capacity again: %+v", liveSettle, c, got)
	}
	r.inLiveTree(c)
	r.parentKeepsSlot()
	r.note("read back over %s: %s kept its slot and its own architect's claim, and is still recorded in the tree of %s", liveSettle, c, r.tree)
	if told := r.architectNotices(r.tree, "child-status"); len(told) != 0 {
		t.Fatalf("the architect of %s was told %+v, want no child-status of the join and the start of %s, which ask nothing of it", r.tree, told, c)
	}
	r.parentKeepsSlot()
	if reads := r.board.idReadsOf(sparePark); !slices.Equal(reads, []liveDispatchIDRead{{Issue: r.spare, ID: sparePark}}) {
		t.Fatalf("the worker read status-only event %d of %s as %v, want one read of the stored event", sparePark, r.spare, reads)
	}
	r.note("read back: the worker fetched the spare tree's status-only event %d once", sparePark)
	r.note("read back: no child-status notice on %s's architect topic", r.tree)
}

func (r *childAdoptionLive) reparentedRootWaitsForASlot() {
	d := r.key(4)
	c := r.key(3)
	r.parentKeepsSlot()
	r.publishIssue(d, "todo", "", true)
	r.waitWaiting(d)
	r.publishIssue(d, "todo", r.tree, true)
	testwait.WithinPolling(r.t, childAdoptionWait, 100*time.Millisecond, "the reparented issue to join the live tree under "+r.tree, func() bool {
		issue := r.recorded(d)
		return issue != nil && issue.Tree == r.tree && issue.Parent != nil && *issue.Parent == r.tree
	})
	r.waitsForASlot(d)
	r.parentKeepsSlot()
	r.checkActiveSlots(r.tree, r.filler, c)
	freed := r.backlogAndFree(c)
	if got := r.admittedInTree(d); got.Slot.Index != freed {
		r.t.Fatalf("%s holds slot %d, want slot %d freed by %s", d, got.Slot.Index, freed, c)
	}
	r.checkActiveSlots(r.tree, r.filler, d)
	r.backlogAndFree(d)
	r.parentKeepsSlot()
	r.checkActiveSlots(r.tree, r.filler)
}

func (r *childAdoptionLive) heldUnderAnUnreleasedChild() {
	t := r.t
	p, h := r.key(7), r.key(8)
	r.board.place(p, "backlog", r.tree, false)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon has no event of it", p, r.tree)
	r.publishIssue(h, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", h, p)
	testwait.Eventually(t, "the daemon's record of "+h, func() bool { return r.recorded(h) != nil })
	if recorded := r.recorded(h); recorded.Tree != h {
		t.Fatalf("the daemon records %s in the tree of %s, want an ancestry-held root of its own", h, recorded.Tree)
	}
	held := func(when string) string {
		got := r.issue(h)
		if r.waiting(h) || got.Slot != nil || got.Architect != nil || r.launched(r.token(h, claim.RoleArchitect)) {
			return fmt.Sprintf("%s, %s is waiting %v, slot %v, architect %v: want out of the line with no slot and no architect", when, h, r.waiting(h), got.Slot, got.Architect)
		}
		return ""
	}
	if broken := held("recorded"); broken != "" {
		t.Fatal(broken)
	}
	r.note("read back: the daemon records %s as a root of its own, and it is not in admission.waiting %v, with no slot and no architect", h, r.state().Admission.Waiting)

	r.publishIssue(r.filler, "backlog", "", true)
	r.note("drove %s, the second slotted tree, to backlog: an issue.updated envelope", r.filler)
	r.waitFor(r.filler+"'s slot freed", r.filler, func(got api.Issue) bool { return got.Slot == nil })
	var broken string
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		broken = held("with a slot free")
		active := r.state().Admission.Active
		if broken == "" && slices.ContainsFunc(active, func(key string) bool { return key != r.tree }) {
			broken = fmt.Sprintf("admission.active is %v, want %s's slot alone", active, r.tree)
		}
		return broken != ""
	}) {
		t.Fatal(broken)
	}
	state := r.state()
	if !slices.Equal(state.Admission.Active, []string{r.tree}) {
		t.Fatalf("admission.active is %v, want %s's slot alone", state.Admission.Active, r.tree)
	}
	r.inTree(h, h)
	if r.recorded(p) != nil {
		t.Fatalf("the daemon records %s, want it unrecorded: it stayed in backlog", p)
	}
	r.note("read back over %s: admission.active %v of cap %d, admission.waiting %v, and %s holds no slot and no architect",
		liveSettle, state.Admission.Active, state.Admission.Cap, state.Admission.Waiting, h)
}

func (r *childAdoptionLive) childOfAnAncestryHeldRootWaitsWithIt() {
	p, h, k := r.key(13), r.key(14), r.key(15)
	r.board.place(p, "backlog", r.tree, false)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon has no event of it", p, r.tree)
	r.publishIssue(h, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", h, p)
	r.recordedAsAncestryHeld(h)
	r.publishIssue(k, "todo", h, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", k, h)
	testwait.Eventually(r.t, "the daemon's record of "+k, func() bool { return r.recorded(k) != nil })
	recorded := r.inTree(k, h)
	r.note("read back: the daemon records %s in the tree of %s, parent %s", k, recorded.Tree, *recorded.Parent)
	r.ancestryHeldWithASlotFree(h, k)
}

func (r *childAdoptionLive) ancestryHeldPastAParkedRootOnItsChain() {
	q, p, h := r.key(21), r.key(22), r.key(23)
	ctx := context.Background()
	r.board.place(q, "backlog", r.tree, true)
	r.write(fmt.Sprintf("%s, a root of its own parked in backlog", q), func(tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: q, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: q, Project: r.cfg.Project,
			Title: q, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "E",
			LastDispatchSeq: childAdoptionSeedSeq, HandedOver: true,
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
	recorded := r.recordedAsAncestryHeld(h)
	if want := []string{p, q, r.tree}; !slices.Equal(recorded.Ancestry, want) {
		r.t.Fatalf("the daemon records %s with Dispatch chain %v, want %v", h, recorded.Ancestry, want)
	}
}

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
		t.Fatalf("the daemon records %s, want it unrecorded: it stayed in backlog", p)
	}
	r.note("read back: the daemon records no %s", p)
}

func (r *childAdoptionLive) aRootThatRanKeepsQueueing() {
	p, root := r.key(16), r.key(17)
	r.frees(r.key(10), r.key(9), "the root step 8 slotted")
	if _, err := r.st.OpenTreeLifecycle(context.Background(), r.project, root, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	r.note("seeded: a tree lifecycle under %s, opened by the workflow as a promotion opens one; the daemon records no %s", root, root)
	r.board.place(p, "backlog", r.tree, false)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon has no event of it", p, r.tree)
	eventID := r.publishIssue(root, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", root, p)
	r.takesTheFreeSlot(root)
	if reads := r.board.idReadsOf(eventID); !slices.Equal(reads, []liveDispatchIDRead{{Issue: root, ID: eventID}}) {
		r.t.Fatalf("the worker read status-and-parent event %d of %s as %v, want one read of the stored event", eventID, root, reads)
	}
	r.note("read back: the worker fetched the status-and-parent event %d once", eventID)
}

func (r *childAdoptionLive) ancestryHeldRootQueuesOnceARecordedAncestorLeaves() {
	q, p, h := r.key(18), r.key(19), r.key(20)
	r.frees(r.key(17), r.key(16), "the root step 9 slotted")
	ctx := context.Background()
	tree := r.tree
	r.board.place(q, "backlog", tree, false)
	r.write(fmt.Sprintf("%s, a member of the tree of %s parked in backlog", q, tree), func(tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: q, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: tree, Project: r.cfg.Project,
			Title: q, Parent: &tree, Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog", Rank: "D",
			LastDispatchSeq: childAdoptionSeedSeq,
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
		r.t.Fatalf("the daemon records %s, want it unrecorded: it was never released", p)
	}
	r.note("read back: the daemon records no %s", p)
}

func (r *childAdoptionLive) ancestryHeldRootQueuesWhenItsParentClosesAndLeaves() {
	p, h := r.key(25), r.key(26)
	r.frees(r.key(20), r.key(19), "the root admitted after its recorded ancestor moved")
	r.board.place(p, "backlog", r.tree, false)
	r.note("the Dispatch stand-in shows %s backlog under %s; the daemon has no event of it", p, r.tree)
	r.publishIssue(h, "todo", p, true)
	r.note("drove %s labelled todo under %s: an issue.updated envelope", h, p)
	before := r.recordedAsAncestryHeld(h)
	r.ancestryHeldWithASlotFree(h)
	if r.recorded(p) != nil {
		r.t.Fatalf("the daemon records %s before the close, want it unrecorded", p)
	}

	actor := map[string]string{"kind": "user", "id": "operator"}
	closeEvent, eventID, kind := r.storeIssueUpdate(actor, p, record.DoneStatus, "", false)
	if kind != "issue.closed" {
		r.t.Fatalf("close of %s stored %s, want issue.closed", p, kind)
	}
	r.board.mu.Lock()
	shown := r.board.lastSeq(h)
	r.board.mu.Unlock()
	recorded := r.recorded(h).LastDispatchSeq
	if recorded != before.LastDispatchSeq || shown != recorded || shown != 1 {
		r.t.Fatalf("want %s at revision 1 when %s closes, got initial local %d, current local %d, Dispatch %d",
			h, p, before.LastDispatchSeq, recorded, shown)
	}
	r.note("after storing the ancestor close, before delivery: %s remains at local and Dispatch revision %d", h, shown)
	r.publishEnvelope("notifications.dispatch.issue."+p+"."+kind, "dispatch", fmt.Sprintf("dispatch-%d", eventID), string(closeEvent))
	r.note("drove %s's ordinary close and move to no parent as one issue.closed envelope", p)
	r.takesTheFreeSlot(h)
	if reads := r.board.idReadsOf(eventID); !slices.Equal(reads, []liveDispatchIDRead{{Issue: p, ID: eventID}}) {
		r.t.Fatalf("the worker read close-and-parent event %d of %s as %v, want one read of the stored event", eventID, p, reads)
	}
	r.note("read back: the worker fetched the close-and-parent event %d once", eventID)
}

func (r *childAdoptionLive) committedDescendantStopSurvivesCloseAndDetach() {
	t := r.t
	t.Helper()
	ancestor, descendant := r.key(27), r.key(28)
	r.frees(r.key(26), r.key(25), "the root admitted after the ordinary close")
	r.board.place(ancestor, "backlog", r.tree, true)
	r.publishIssue(descendant, "todo", ancestor, true)
	before := r.recordedAsAncestryHeld(descendant)
	if r.recorded(ancestor) != nil || before.ReadmittedSeq != 0 || before.HandoutSeq != 0 || before.StoppedBy != "" {
		t.Fatalf("want an unrecorded ancestor and a fresh descendant, got ancestor %v, readmission %d, handout %d, stop %q",
			r.recorded(ancestor), before.ReadmittedSeq, before.HandoutSeq, before.StoppedBy)
	}
	architect := r.token(descendant, claim.RoleArchitect)
	state := r.state()
	if len(state.Admission.Active) >= state.Admission.Cap || state.Issues[descendant].Slot != nil || r.launched(architect) {
		t.Fatalf("want a free slot without admitting %s, got active %v of cap %d", descendant, state.Admission.Active, state.Admission.Cap)
	}

	closeEvent, closeID, stopID, stopSeq := r.storeCloseAndDescendantStop(ancestor, descendant)
	r.note("one commit in the Dispatch stand-in stores close %d on %s and stop %d at revision %d on %s",
		closeID, ancestor, stopID, stopSeq, descendant)
	r.publishEnvelope("notifications.dispatch.issue."+ancestor+".issue.closed", "dispatch",
		fmt.Sprintf("dispatch-%d", closeID), string(closeEvent))
	testwait.WithinPolling(t, childAdoptionWait, 100*time.Millisecond, "the descendant's launch or recovery of its committed stop", func() bool {
		return r.launched(architect) || r.recorded(descendant).StoppedBy != ""
	})
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		return r.descendantStarted(descendant, architect)
	}) {
		got, view := r.recorded(descendant), r.issue(descendant)
		t.Fatalf("%s was admitted after close %d while its committed stop %d at revision %d was withheld from delivery: recorded revision %d, slot %v, architect launch %t, status writes %v",
			descendant, closeID, stopID, stopSeq, got.LastDispatchSeq, view.Slot, r.launched(architect), r.board.statusWritesOf(descendant))
	}

	got := r.recorded(descendant)
	status := r.board.statusOf(descendant)
	r.note("read back over %s with the stop notice withheld: %s at revision %d, Dispatch %s, stop %q at %d, no slot, architect launch or in_progress write",
		liveSettle, descendant, got.LastDispatchSeq, status, got.StoppedBy, got.StopSeq)
	if got.StoppedBy != ancestor || got.StopSeq != stopSeq || status != "todo" {
		t.Fatalf("want %s still todo with its stop by %s at revision %d, got %s with stop by %q at %d",
			descendant, ancestor, stopSeq, status, got.StoppedBy, got.StopSeq)
	}
}

func (r *childAdoptionLive) descendantLabelRemovalSurvivesCloseAndDetach() {
	t := r.t
	t.Helper()
	ancestor, descendant := r.key(29), r.key(30)
	r.board.place(ancestor, "backlog", r.tree, false)
	r.publishIssue(descendant, "todo", ancestor, true)
	before := r.recordedAsAncestryHeld(descendant)
	r.ancestryHeldWithASlotFree(descendant)
	if r.recorded(ancestor) != nil || before.LastDispatchSeq != 1 || before.ReadmittedSeq != 0 || before.HandoutSeq != 0 || before.StoppedBy != "" {
		t.Fatalf("want %s unrecorded and %s fresh at revision 1, got ancestor %v, revision %d, readmission %d, handout %d, stop %q",
			ancestor, descendant, r.recorded(ancestor), before.LastDispatchSeq, before.ReadmittedSeq, before.HandoutSeq, before.StoppedBy)
	}

	actor := map[string]string{"kind": "user", "id": "operator"}
	removed, removeID, removeKind := r.storeIssueUpdate(actor, descendant, "todo", ancestor, false)
	added, addID, addKind := r.storeIssueUpdate(actor, descendant, "todo", ancestor, true)
	removeSeq, addSeq := liveEventSeq(t, descendant, removed), liveEventSeq(t, descendant, added)
	if removeKind != "issue.updated" || addKind != "issue.updated" || removeSeq != 2 || addSeq != 3 {
		t.Fatalf("want only label edits at revisions 2 and 3 of %s, got %s at %d and %s at %d", descendant, removeKind, removeSeq, addKind, addSeq)
	}
	r.note("stored %s's label removal at revision %d (event %d) and label-only restoration at revision %d (event %d), both todo and neither delivered",
		descendant, removeSeq, removeID, addSeq, addID)
	closeID := r.publishIssue(ancestor, record.DoneStatus, "", false)
	r.note("delivered only %s's ordinary close and detach (event %d)", ancestor, closeID)

	architect := r.token(descendant, claim.RoleArchitect)
	testwait.WithinPolling(t, childAdoptionWait, 100*time.Millisecond, "the descendant's admission or recovery of its own label removal", func() bool {
		return r.recorded(descendant).StoppedBy != "" || slices.Contains(r.board.statusWritesOf(descendant), "in_progress")
	})
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		return r.descendantStarted(descendant, architect)
	}) {
		got, view := r.recorded(descendant), r.issue(descendant)
		t.Fatalf("%s was admitted after close %d with its label-removal and restoration events withheld: recorded revision %d, slot %v, architect launch %t, status writes %v",
			descendant, closeID, got.LastDispatchSeq, view.Slot, r.launched(architect), r.board.statusWritesOf(descendant))
	}
	got := r.recorded(descendant)
	if got.StoppedBy != descendant || got.StopSeq != removeSeq || r.board.statusOf(descendant) != "todo" {
		t.Fatalf("want %s still todo with its own label-removal stop at revision %d, got %s with stop by %q at %d",
			descendant, removeSeq, r.board.statusOf(descendant), got.StoppedBy, got.StopSeq)
	}
	r.note("read back: %s is todo with its own label-removal stop at revision %d after restoration at %d, no slot, architect launch or in_progress write",
		descendant, got.StopSeq, addSeq)
}

func (r *childAdoptionLive) storeIssue(key, status, parent string) {
	r.t.Helper()
	r.storeIssueUpdate(map[string]string{"kind": "user", "id": "operator"}, key, status, parent, true)
}

func (r *childAdoptionLive) takesASlot(root string) {
	r.t.Helper()
	r.publishIssue(root, "todo", "", true)
	r.note("drove %s labelled todo with no parent: an issue.updated envelope", root)
	r.takesTheFreeSlot(root)
}

func (r *childAdoptionLive) todoReadBeforeTheParkAboveIt(root, issue string) {
	r.t.Helper()
	slot := r.lastSlotOver(root, issue)
	park, stop, todo := r.parkThenTodoBelow(root, issue)
	r.publishStored(todo)
	r.note("a person parked %s, then labelled %s under it and set it to todo; only the todo's event reached the daemon", root, issue)
	r.takesTheSlotOf(root, issue, slot)
	r.publishStored(park, stop)
	r.note("drove the park of %s and its stop of %s", root, issue)
	r.keepsItsOwnTree(root, issue)
}

func (r *childAdoptionLive) todoAfterAParkThatDispatchCannotShowAtARestart(root, issue string) {
	t := r.t
	t.Helper()
	slot := r.lastSlotOver(root, issue)
	r.restart(func() {
		r.parkThenTodoBelow(root, issue)
		r.board.refuseWorkflowReads(root, true)
		r.note("with the daemon down, a person parked %s, then labelled %s under it and set it to todo; Dispatch answers 503 for the workflow of %s", root, issue, root)
	})
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool { return r.architectLaunches(issue) != 0 }) {
		t.Fatalf("%s started before Dispatch answered for %s", issue, root)
	}
	r.note("as it stands while Dispatch does not answer for %s: %s", root, r.standsAt(issue))
	r.board.refuseWorkflowReads(root, false)
	r.note("Dispatch answers for %s again", root)
	testwait.WithinPolling(t, 75*time.Second, 100*time.Millisecond, "the daemon's timed retry to start "+issue, func() bool { return r.architectLaunches(issue) != 0 })
	r.takesTheSlotOf(root, issue, slot)
	r.keepsItsOwnTree(root, issue)
}

func (r *childAdoptionLive) standsAt(issue string) string {
	if got := r.recorded(issue); got != nil {
		return fmt.Sprintf("%s recorded in the tree of %s at %s/%s, stopped by %q", issue, got.Tree, got.Phase, got.Status, got.StoppedBy)
	}
	return "no record of " + issue
}

func (r *childAdoptionLive) lastSlotOver(root, issue string) api.SlotView {
	r.t.Helper()
	if active := r.state().Admission.Active; len(active) != childAdoptionCap || r.recorded(issue) != nil {
		r.t.Fatalf("want every slot held and no record of %s, got active %v and %v", issue, active, r.recorded(issue))
	}
	return r.slot(root)
}

func (r *childAdoptionLive) parkThenTodoBelow(root, issue string) (park, stop, todo storedIssueEvent) {
	r.t.Helper()
	operator := map[string]string{"kind": "user", "id": "operator"}
	r.storeIssueUpdate(operator, issue, "backlog", root, false)
	park, stop, _ = r.storeParkAndStop(root, issue)
	raw, id, kind := r.storeIssueUpdate(operator, issue, "todo", root, true)
	return park, stop, storedIssueEvent{issue, kind, id, raw}
}

func (r *childAdoptionLive) takesTheSlotOf(root, issue string, slot api.SlotView) {
	r.t.Helper()
	r.takesTheFreeSlot(issue)
	if got := r.slot(issue); got.Index != slot.Index {
		r.t.Fatalf("%s holds slot %d, want slot %d that %s left", issue, got.Index, slot.Index, root)
	}
}

func (r *childAdoptionLive) keepsItsOwnTree(root, issue string) {
	t := r.t
	t.Helper()
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		recorded := r.recorded(issue)
		return recorded.Tree != issue || recorded.StoppedBy != "" || r.issue(issue).Slot == nil || r.architectLaunches(issue) != 1
	}) {
		t.Fatalf("within %s of starting, %s did not keep its own tree, its slot and one architect launch: %+v with %d launches",
			liveSettle, issue, r.recorded(issue), r.architectLaunches(issue))
	}
	if parked := r.recorded(root); parked.StoppedBy != root || parked.Status != "backlog" {
		t.Fatalf("the daemon records %s at %s, stopped by %q, want it parked", root, parked.Status, parked.StoppedBy)
	}
	r.note("read back over %s: %s kept its own tree and slot with one architect launch, and %s is parked", liveSettle, issue, root)
}

func (r *childAdoptionLive) architectLaunches(issue string) int {
	r.t.Helper()
	architect, launches := r.token(issue, claim.RoleArchitect), 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
			launches++
		}
	}
	return launches
}

func (r *childAdoptionLive) rootParkedAfterItsNewIssueDuringARestart() {
	t := r.t
	t.Helper()
	root, issue := r.key(35), r.key(36)
	r.frees(r.key(33), r.key(31), "the issue admitted after the first restart")
	r.takesASlot(root)
	r.restart(func() {
		r.storeIssue(issue, "todo", root)
		_, stop, stopSeq := r.storeParkAndStop(root, issue)
		r.note("with the daemon down, a person created %s labelled todo under %s and then parked %s: stop %d at revision %d on %s", issue, root, root, stop.id, stopSeq, issue)
	})
	testwait.WithinPolling(t, childAdoptionWait, 100*time.Millisecond, "the park of "+root, func() bool { return r.recorded(root).StoppedBy == root })
	architect := r.token(issue, claim.RoleArchitect)
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		slotted := slices.Contains(r.state().Admission.Active, issue)
		return slotted || r.launched(architect) || r.board.wrote(issue, "in_progress")
	}) {
		t.Fatalf("%s started over the later park of %s: %+v, launched %t", issue, root, r.recorded(issue), r.launched(architect))
	}
	state := r.state()
	if len(state.Admission.Active) >= state.Admission.Cap {
		t.Fatalf("admission.active is %v of cap %d, want a free slot that %s does not take", state.Admission.Active, state.Admission.Cap, issue)
	}
	r.note("read back over %s: %s has no slot, no architect launch and no in_progress write while a slot stands free", liveSettle, issue)
}

type storedIssueEvent struct {
	key, kind string
	id        int64
	raw       json.RawMessage
}

func (r *childAdoptionLive) publishStored(events ...storedIssueEvent) {
	r.t.Helper()
	for _, event := range events {
		r.publishEnvelope("notifications.dispatch.issue."+event.key+"."+event.kind, "dispatch", fmt.Sprintf("dispatch-%d", event.id), string(event.raw))
	}
}

func (r *childAdoptionLive) storeParkAndStop(root, issue string) (park, stop storedIssueEvent, stopSeq int64) {
	r.t.Helper()
	actor := map[string]string{"kind": "user", "id": "operator"}
	b := r.board
	b.mu.Lock()
	defer b.mu.Unlock()
	raw, id, kind := r.storeIssueUpdateLocked(actor, root, "backlog", "", true)
	stop, stopSeq = r.storeStopLocked(actor, root, issue, "backlog")
	return storedIssueEvent{root, kind, id, raw}, stop, stopSeq
}

func (r *childAdoptionLive) storeStopLocked(actor map[string]string, by, issue, cause string) (stop storedIssueEvent, stopSeq int64) {
	r.t.Helper()
	b := r.board
	stopSeq = b.lastSeq(issue) + 1
	row := b.issues[issue]
	row.listedSeq = stopSeq
	b.issues[issue] = row
	b.fed[issue] = stopSeq
	raw, id := b.storeNextLocked(map[string]any{
		"issue_key": issue, "project": r.cfg.Project, "seq": stopSeq, "type": "issue.stopped",
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{"by": by, "by_seq": b.lastSeq(by), "cause": cause},
	})
	return storedIssueEvent{issue, "issue.stopped", id, raw}, stopSeq
}

func (r *childAdoptionLive) descendantStarted(key string, architect claim.Token) bool {
	r.t.Helper()
	view := r.issue(key)
	return view.Slot != nil || view.Architect != nil || r.launched(architect) || r.board.wrote(key, "in_progress")
}

func (r *childAdoptionLive) storeCloseAndDescendantStop(ancestor, descendant string) (json.RawMessage, int64, int64, int64) {
	r.t.Helper()
	actor := map[string]string{"kind": "user", "id": "operator"}
	b := r.board
	b.mu.Lock()
	defer b.mu.Unlock()

	closeEvent, closeID, kind := r.storeIssueUpdateLocked(actor, ancestor, record.DoneStatus, "", false)
	if kind != "issue.closed" {
		r.t.Fatalf("close of %s stored %s, want issue.closed", ancestor, kind)
	}
	stop, stopSeq := r.storeStopLocked(actor, ancestor, descendant, "label_removed")
	return closeEvent, closeID, stop.id, stopSeq
}

func (r *childAdoptionLive) recordedAsAncestryHeld(key string) record.Issue {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's record of "+key, func() bool { return r.recorded(key) != nil })
	recorded := r.recorded(key)
	if recorded.Tree != key || !slices.Contains(recorded.Ancestry, r.tree) {
		r.t.Fatalf("the daemon records %s in the tree of %s with Dispatch chain %q, want a root of its own held under %s", key, recorded.Tree, recorded.Ancestry, r.tree)
	}
	r.note("read back: the daemon records %s as a root of its own, its Dispatch chain %v", key, recorded.Ancestry)
	return *recorded
}

func (r *childAdoptionLive) ancestryHeldWithASlotFree(keys ...string) {
	t := r.t
	t.Helper()
	var broken string
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		for _, key := range keys {
			got := r.issue(key)
			if r.waiting(key) || got.Slot != nil || got.Architect != nil || r.launched(r.token(key, claim.RoleArchitect)) {
				broken = fmt.Sprintf("held under %s, %s is waiting %v, slot %v, architect %v: want out of the line with no slot and no architect", r.tree, key, r.waiting(key), got.Slot, got.Architect)
				return true
			}
		}
		admission := r.state().Admission
		if slices.ContainsFunc(admission.Active, func(key string) bool { return key != r.tree }) {
			broken = fmt.Sprintf("admission.active is %v of cap %d, want %s's slot alone of %d, so a slot stands free", admission.Active, admission.Cap, r.tree, childAdoptionCap)
		}
		return broken != ""
	}) {
		t.Fatal(broken)
	}
	state := r.state()
	if !slices.Equal(state.Admission.Active, []string{r.tree}) || state.Admission.Cap != childAdoptionCap {
		t.Fatalf("admission.active is %v of cap %d, want %s's slot alone of %d, so a slot stands free", state.Admission.Active, state.Admission.Cap, r.tree, childAdoptionCap)
	}
	r.note("read back over %s: admission.active %v of cap %d, admission.waiting %v, and %s: no slot, no architect, no launch of one",
		liveSettle, state.Admission.Active, state.Admission.Cap, state.Admission.Waiting, strings.Join(keys, ", "))
}

func (r *childAdoptionLive) takesTheFreeSlot(key string) {
	t := r.t
	t.Helper()
	architect := r.token(key, claim.RoleArchitect)
	got := r.waitFor(key+" in the free slot with an architect of its own", key, func(got api.Issue) bool {
		return got.Slot != nil && got.Architect != nil
	})
	testwait.Eventually(t, "the launch of "+string(architect), func() bool { return r.launched(architect) })
	state := r.state()
	if !admissionLineMatchesSlot(state, key, true) || !slices.Contains(state.Admission.Active, key) {
		t.Fatalf("%s holds slot %d, but admission.active %v, admission.waiting %v and its line entry %+v do not agree with that grant",
			key, got.Slot.Index, state.Admission.Active, state.Admission.Waiting, state.Issues[key].WaitingLine)
	}
	r.note("read back: %s holds admission slot %d with its architect's claim %s, the fake runtime was asked to launch %s, admission.active %v, admission.waiting %v",
		key, got.Slot.Index, got.Architect.State, architect, state.Admission.Active, state.Admission.Waiting)
	recorded := r.recorded(key)
	if recorded.Tree != key || slices.Contains(recorded.Ancestry, r.tree) {
		t.Fatalf("the daemon records %s in the tree of %s with Dispatch chain %q, want its own tree with %s on no chain", key, recorded.Tree, recorded.Ancestry, r.tree)
	}
	r.note("read back: the daemon records %s in its own tree, its Dispatch chain %v, which holds no %s", key, recorded.Ancestry, r.tree)
}

func (r *childAdoptionLive) frees(key, parent, which string) int64 {
	r.t.Helper()
	id := r.publishIssue(key, "backlog", parent, true)
	r.note("drove %s, %s, to backlog: an issue.updated envelope", key, which)
	r.waitFor(key+"'s slot freed", key, func(got api.Issue) bool { return got.Slot == nil })
	r.note("read back: %s holds no slot, admission.active %v", key, r.state().Admission.Active)
	return id
}

func (r *childAdoptionLive) publishIssue(key, status, parent string, handed bool) int64 {
	r.t.Helper()
	return r.publishIssueBy(map[string]string{"kind": "user", "id": "operator"}, key, status, parent, handed)
}

func (r *childAdoptionLive) publishIssueBy(actor map[string]string, key, status, parent string, handed bool) int64 {
	r.t.Helper()
	raw, id, kind := r.storeIssueUpdate(actor, key, status, parent, handed)
	r.publishEnvelope("notifications.dispatch.issue."+key+"."+kind, "dispatch", fmt.Sprintf("dispatch-%d", id), string(raw))
	return id
}

func (r *childAdoptionLive) storeIssueUpdate(actor map[string]string, key, status, parent string, handed bool) (json.RawMessage, int64, string) {
	r.t.Helper()
	b := r.board
	b.mu.Lock()
	defer b.mu.Unlock()
	return r.storeIssueUpdateLocked(actor, key, status, parent, handed)
}

func (r *childAdoptionLive) storeIssueUpdateLocked(actor map[string]string, key, status, parent string, handed bool) (json.RawMessage, int64, string) {
	r.t.Helper()
	b := r.board

	issue, exists := b.issues[key]
	seq := int64(1)
	if exists {
		seq = b.lastSeq(key) + 1
	}
	kind := "issue.updated"
	changed := []string{}
	if issue.status != status {
		changed = append(changed, "status")
		if status == record.DoneStatus {
			kind = "issue.closed"
			changed = append(changed, "closed_at")
		}
	}
	if issue.parent != parent {
		changed = append(changed, "parent")
	}
	labelChange := ""
	if issue.handed != handed {
		changed = append(changed, "labels")
		labelChange = "removed"
		if handed {
			labelChange = "added"
		}
	}
	issue.status, issue.parent, issue.handed, issue.listedSeq = status, parent, handed, seq
	b.issues[key] = issue
	if b.fed == nil {
		b.fed = make(map[string]int64)
	}
	b.fed[key] = seq

	payload := b.issueBody(key)
	payload["changed"] = changed
	if labelChange != "" {
		payload["legion_label_change"] = labelChange
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	if kind == "issue.closed" {
		payload["closed_at"] = at
		payload["close"] = map[string]any{"disposition": "ordinary", "actor": actor}
	}
	raw, eventID := b.storeNextLocked(map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": kind,
		"actor": actor, "notify": true, "created_at": at, "payload": payload,
	})
	return raw, eventID, kind
}
