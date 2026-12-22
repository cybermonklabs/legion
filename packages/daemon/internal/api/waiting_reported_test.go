// This file is the state half of TestAWaitingIssueIsReportedWaitingAndBlocked. It is an external
// test package because it reads the state the daemon itself serves: internal/projection builds
// that state and imports this package, so a file inside package api could not call it.
package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	// waitProject is the Dispatch project every record of this file is filed under, and
	// waitRepo the repository they resolve to.
	waitProject = "LEGION"
	waitRepo    = "acme/widgets"
	// waitOperator is the operator bearer of this file's daemon, which its state read presents.
	waitOperator = "waiting-reported-operator-bearer"
)

// waitNow is the instant this file's pass and projection are taken at.
var waitNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

// waitRepositories resolves the one repository these records name. A repository it does not hold
// answers as the daemon's own does since INFRA-2543: GitHub has not been read for it yet, which
// records no refusal note.
type waitRepositories struct{}

func (waitRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if resolved == waitRepo {
		return workflow.Resolution{Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

// projectedSource is the daemon's own state source (the daemon's `source`): the state route's
// repeatable-read snapshot is what internal/projection reads the records in, so the body served
// here is built exactly as a deployment's is.
type projectedSource struct {
	records record.Store
	steps   []record.DesignStep
}

func (s projectedSource) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	state, err := projectWaitingState(ctx, tx, s.records, s.steps)
	return state, nil, err
}

// Record is the state's record of one issue, answered as State answers the whole state.
func (s projectedSource) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	return s.State(ctx, tx)
}

func (s projectedSource) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	observed, err := projection.Observe(ctx, projection.ObservedInputs{Tx: tx, Store: s.records, Project: waitProject, Steps: s.steps, Now: waitNow})
	return observed, nil, err
}

// Claim answers no claim: the state this source answers holds none.
func (projectedSource) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

// waitingStore is a migrated database of this package's template, with the records store and the
// design-gate steps the deployment gates.
func waitingStore(t *testing.T) (*store.Store, record.Store, []record.DesignStep) {
	t.Helper()
	return testpg.CloneStore(t, "legion_api_test"), record.NewStore(), config.DesignGateRootIssues.Steps()
}

// seedWaitIssue records one issue of this file's fixture standing at its Phase (recordtest.SeedAt), and its
// tree lifecycle when it is a root the daemon has started: a lifecycle open under the workflow is
// what says the tree runs.
func seedWaitIssue(t *testing.T, st *store.Store, records record.Store, issue record.Issue, lifecycle bool) {
	t.Helper()
	ctx := context.Background()
	if err := store.TransactScoped(ctx, st.Pool(), "seed the issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, issue, issue.Phase); err != nil {
			return err
		}
		if !lifecycle {
			return nil
		}
		token, err := claim.ProjectToken(waitProject)
		if err != nil {
			return err
		}
		_, err = records.OpenTreeLifecycle(ctx, tx, token, issue.Tree, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatalf("seed the issue %s: %v", issue.Key, err)
	}
}

// seedWaitSlot gives key one of the cap's rows, as the promotion that started it did.
func seedWaitSlot(t *testing.T, st *store.Store, records record.Store, key string, index int) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: waitNow})
	}); err != nil {
		t.Fatalf("seed the slot of %s: %v", key, err)
	}
}

// seedWaitMirror writes what Dispatch says of key: its status, its parent, and in order the keys
// it waits on, as the blockers.Mirror handler writes a row from an event.
func seedWaitMirror(t *testing.T, st *store.Store, records record.Store, key, status, parent string, waits ...string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: waitProject, Seq: 1,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(waits)})
	}); err != nil {
		t.Fatalf("seed the mirror of %s: %v", key, err)
	}
}

// projectWaitingState is the state of the test project through tx, as the daemon's own source
// builds it (internal/projection), with no claims and no capability reports: this reading is the
// admission object alone.
func projectWaitingState(ctx context.Context, tx pgx.Tx, records record.Store, steps []record.DesignStep) (api.State, error) {
	return projection.Project(ctx, projection.Inputs{Tx: tx, Store: records, Project: waitProject, Steps: steps, Now: waitNow})
}

// waitingIssue is one issue of the fixture, written out so each case names the record it reads.
type waitingIssue struct {
	key     string
	stands  phase.Phase
	status  string
	tree    string
	parent  string
	slotted bool
}

// A waiting issue is reported waiting and blocked. This half reads the state the daemon serves
// (GET /legion/v1/state): the two started issues that wait stand in `admission.waiting` and in
// `admission.blocked`, each with the keys it waits on, and in neither case in `admission.active`,
// because an issue the daemon started and that waits on another issue holds none of the cap's
// rows (INFRA-3036). Nor does either stand in `admission.held`, which names no issue the line
// names (record.HeldList), and each one's `why` reads `waiting`, the state of a member of the
// line, and not a held word's sentence. What a reader of `legion state` is told of them is the
// other half, under this name in packages/daemon/cmd/legion: the plain line an operator reads.
// Neither half reads the other's reader, so neither proves what the other does.
//
// Beside the two, the readings that must not change. An issue the daemon has not started that a
// link holds is reported blocked as it always was, and whether it stands in the line is the
// line's own rule and not this change's: a queued root stands there and is passed over at
// promotion, a child held at admitted is not in the line at all and stands in `admission.held`,
// under whichever word the ladder gives it. An issue a person moved to backlog is in none of the four lists,
// since nothing of it is waiting for Legion. An issue at work on nothing is in
// `admission.active` alone. The `admission` object carries the existing keys and the delivery
// rank state: every current reader (the controller, the plugin, and `legion state`) reads the
// same object.
func TestAWaitingIssueIsReportedWaitingAndBlocked(t *testing.T) {
	const (
		startedLink  = "LEGION-210"
		startedChild = "LEGION-211"
		queuedRoot   = "LEGION-212"
		heldChild    = "LEGION-213"
		parked       = "LEGION-214"
		atWork       = "LEGION-215"
		treeRoot     = "LEGION-220"
		linkBlocker  = "LEGION-300"
		openChild    = "LEGION-301"
		rootBlocker  = "LEGION-302"
		childBlocker = "LEGION-303"
	)
	st, records, steps := waitingStore(t)
	ctx := context.Background()

	for _, seed := range []waitingIssue{
		// An issue the daemon has started, at work, that a Dispatch link holds.
		{key: startedLink, stands: phase.Implementing, status: "in_progress", tree: startedLink, slotted: true},
		// A tree's own root the daemon has started whose design gate has opened, so its own
		// first phase is what waits, and an open Dispatch child under it is what it waits for.
		{key: startedChild, stands: phase.Admitted, status: "in_progress", tree: startedChild, slotted: true},
		// A root the daemon has not started, which a link holds: it stands in the line and the
		// promotion passes over it.
		{key: queuedRoot, stands: phase.Admitted, status: "todo", tree: queuedRoot},
		// The held child is open under a live, slotted root. It does not interrupt the root's
		// implementation; it holds the default task's next start when the implementer finishes.
		// The child itself is held at admitted by a link and does not enter the line.
		{key: treeRoot, stands: phase.Implementing, status: "in_progress", tree: treeRoot, slotted: true},
		{key: heldChild, stands: phase.Admitted, status: "in_progress", tree: treeRoot, parent: treeRoot},
		// An issue a person moved out of the workflow, and one at work waiting on nothing.
		{key: parked, stands: phase.Implementing, status: "backlog", tree: parked, slotted: true},
		{key: atWork, stands: phase.Implementing, status: "in_progress", tree: atWork, slotted: true},
	} {
		issue := record.Issue{Key: seed.key, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo,
			Project: waitProject, Title: seed.key, Tree: seed.tree, Phase: seed.stands, Generation: 1,
			Status: seed.status, DispatchStatus: seed.status, Rank: seed.key, HandedOver: true}
		if seed.parent != "" {
			parent := seed.parent
			issue.Parent = &parent
		}
		seedWaitIssue(t, st, records, issue, seed.key == seed.tree && seed.slotted)
	}
	for index, key := range []string{startedLink, startedChild, treeRoot, parked, atWork} {
		seedWaitSlot(t, st, records, key, index)
	}
	// The design gate of the started root, opened: its architect has handed the work on, so its
	// own first phase is what the open child holds.
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		approved := 1
		return records.PutGate(ctx, tx, record.DesignGate{Issue: startedChild, ArtifactID: "artifact-211",
			LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true})
	}); err != nil {
		t.Fatalf("seed the gate of %s: %v", startedChild, err)
	}
	seedWaitMirror(t, st, records, startedLink, "in_progress", "", linkBlocker)
	seedWaitMirror(t, st, records, startedChild, "in_progress", "")
	seedWaitMirror(t, st, records, openChild, "backlog", startedChild)
	seedWaitMirror(t, st, records, queuedRoot, "todo", "", rootBlocker)
	seedWaitMirror(t, st, records, heldChild, "in_progress", treeRoot, childBlocker)
	seedWaitMirror(t, st, records, treeRoot, "in_progress", "")
	seedWaitMirror(t, st, records, parked, "backlog", "")
	seedWaitMirror(t, st, records, atWork, "in_progress", "")
	for _, blocker := range []string{linkBlocker, rootBlocker, childBlocker} {
		seedWaitMirror(t, st, records, blocker, "in_progress", "")
	}

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(records, workflow.Config{Project: waitProject, Repositories: waitRepositories{},
		Steps: steps, Clock: func() time.Time { return waitNow }}, quiet, workflowtest.Core)
	admission := admit.New(records, engine, 8, waitProject, quiet)
	if _, err := intake.ApplyFact(ctx, st.Pool(), "controller", "tick", intake.ControllerTick{}, engine, admission); err != nil {
		t.Fatalf("run an admission pass: %v", err)
	}

	// The state route answers from the store's pool, as the daemon's server does.
	server := api.NewServer("127.0.0.1", 8437, api.Options{
		Steps: steps, State: projectedSource{records: records, steps: steps}, Pool: st.Pool(), StateTransactions: st.Pool(),
		OperatorToken: waitOperator,
	})
	readState := func() []byte {
		request := httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil)
		request.Header.Set("Authorization", "Bearer "+waitOperator)
		recorder := httptest.NewRecorder()
		server.Handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("state = %d, want 200; body %s", recorder.Code, recorder.Body)
		}
		return recorder.Body.Bytes()
	}

	// The first admission pass sees the open child but does not stop implementation.
	var before api.State
	if err := json.Unmarshal(readState(), &before); err != nil {
		t.Fatalf("decode state before the completion: %v", err)
	}
	if root := before.Issues[treeRoot]; root.Phase != phase.Implementing || root.Slot == nil || !slices.Contains(before.Admission.Active, treeRoot) {
		t.Fatalf("before the completion, %s is in phase %s with slot %+v and admission.active = %v; want implementing with its slot",
			treeRoot, root.Phase, root.Slot, before.Admission.Active)
	}

	// An implementer's completion at the open pull request's head reaches the testing start.
	const head, completionID = "head-220", "implementation-completed"
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: treeRoot, Repo: waitRepo, Number: 42, Branch: "legion/" + treeRoot, Base: "main", Generation: 1,
			State: record.PullRequestOpen, HeadSHA: head, CheckedHead: head,
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, Failing: []string{},
		})
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", treeRoot, err)
	}
	project, err := claim.ProjectToken(waitProject)
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, treeRoot, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runner := workflowcore.Runner(st.Pool(), workflowcore.New(records, engine)).WithClock(engine)
	result, err := intake.ApplyFact(ctx, st.Pool(), "api", completionID, intake.HandoffComplete{
		Issue: treeRoot, Task: "default", Role: claim.RoleImplementer, Claim: implementer, OwnClaim: true,
		Generation: 1, Serving: 1, Summary: "implemented", Commit: head, Received: waitNow,
		HandoffRecord: "implement-220", HandoffVersion: 1, Report: `{"record":"implement-220"}`,
	}, workflowcore.Completion(runner, completionID), engine, admission)
	if err != nil || result.Refusal != nil {
		t.Fatalf("complete implementation of %s = %+v, %v; want it taken", treeRoot, result.Refusal, err)
	}
	if _, err := intake.ApplyFact(ctx, st.Pool(), "controller", "tick-after-completion", intake.ControllerTick{}, engine, admission); err != nil {
		t.Fatalf("run an admission pass after the completion: %v", err)
	}

	body := readState()

	var served struct {
		Admission map[string]json.RawMessage `json:"admission"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	// The projection gives `p0Holders` on every state (the P0 start's entry); `p0Bound` is the daemon's
	// source's, which this test's source is not.
	if got, want := slices.Sorted(maps.Keys(served.Admission)), []string{"active", "blocked", "cap", "held", "p0Holders", "rank", "slots", "trees", "waiting"}; !slices.Equal(got, want) {
		t.Fatalf("the admission object carries %v, want %v, including the delivery rank state and the slots reading", got, want)
	}

	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	admissionView := state.Admission

	// The two issues the daemon started that wait: in the line, in blocked with what each waits
	// on, and in neither case holding one of the cap's rows.
	for _, waiting := range []struct {
		key   string
		waits []string
	}{
		{key: startedLink, waits: []string{linkBlocker}},
		{key: startedChild, waits: []string{openChild}},
	} {
		if !slices.Contains(admissionView.Waiting, waiting.key) {
			t.Errorf("admission.waiting = %v, want %s in it: a started issue that waits stands in the line for the row it gave back",
				admissionView.Waiting, waiting.key)
		}
		if slices.Contains(admissionView.Active, waiting.key) {
			t.Errorf("admission.active = %v, want %s out of it: an issue that waits on another issue holds none of the cap's rows",
				admissionView.Active, waiting.key)
		}
		if got := blockedBy(admissionView.Blocked, waiting.key); !slices.Equal(got, waiting.waits) {
			t.Errorf("admission.blocked names %s waiting on %v, want %v", waiting.key, got, waiting.waits)
		}
		if row, named := heldRow(admissionView.Held, waiting.key); named {
			t.Errorf("admission.held names %s as %+v, want it out of it: an issue the line carries takes no held row",
				waiting.key, row)
		}
		if why := state.Issues[waiting.key].Why; why == nil || why.State != api.WhyWaiting {
			t.Errorf("issues.%s.why = %+v, want the state %q: an issue that gave its slot back to wait stands in the line",
				waiting.key, why, api.WhyWaiting)
		}
	}

	// The readings this change leaves as they were.
	if got := blockedBy(admissionView.Blocked, queuedRoot); !slices.Equal(got, []string{rootBlocker}) {
		t.Errorf("admission.blocked names the queued root %s waiting on %v, want %v", queuedRoot, got, []string{rootBlocker})
	}
	if !slices.Contains(admissionView.Waiting, queuedRoot) {
		t.Errorf("admission.waiting = %v, want the queued root %s in it: it stands in the line and the promotion passes over it",
			admissionView.Waiting, queuedRoot)
	}
	if got := blockedBy(admissionView.Blocked, heldChild); !slices.Equal(got, []string{childBlocker}) {
		t.Errorf("admission.blocked names the held child %s waiting on %v, want %v", heldChild, got, []string{childBlocker})
	}
	if slices.Contains(admissionView.Waiting, heldChild) {
		t.Errorf("admission.waiting = %v, want the held child %s out of it: a child a link holds at admitted is not in the line",
			admissionView.Waiting, heldChild)
	}
	if _, named := heldRow(admissionView.Held, heldChild); !named {
		t.Errorf("admission.held = %+v, want the held child %s in it: it stands in neither active nor the line",
			admissionView.Held, heldChild)
	}
	for _, list := range []struct {
		name string
		keys []string
	}{
		{name: "active", keys: admissionView.Active},
		{name: "waiting", keys: admissionView.Waiting},
		{name: "blocked", keys: blockedKeys(admissionView.Blocked)},
		{name: "held", keys: heldKeys(admissionView.Held)},
	} {
		if slices.Contains(list.keys, parked) {
			t.Errorf("admission.%s = %v, want the parked issue %s out of it: nothing of it waits for Legion", list.name, list.keys, parked)
		}
	}
	if got, want := slices.Sorted(slices.Values(admissionView.Active)), []string{atWork}; !slices.Equal(got, want) {
		t.Errorf("admission.active = %v, want %v: the issues at work on their own phases, and no issue that waits", got, want)
	}
	// The open child holds the testing start, not the implementation that finished.
	root := state.Issues[treeRoot]
	if root.Phase != phase.AwaitingChildren || root.Status != "in_progress" || root.Slot != nil {
		t.Errorf("issues.%s has phase %s, status %s and slot %+v; want awaiting_children, in_progress and no slot",
			treeRoot, root.Phase, root.Status, root.Slot)
	}
	if row, named := heldRow(admissionView.Held, treeRoot); !named || row.Reason != record.HeldAwaitingChildren || !slices.Equal(row.HeldBy, []string{heldChild}) {
		t.Errorf("admission.held names %s as %+v (named %t), want awaiting_children held by %s", treeRoot, row, named, heldChild)
	}
	if got := blockedBy(admissionView.Blocked, treeRoot); !slices.Equal(got, []string{heldChild}) || slices.Contains(admissionView.Waiting, treeRoot) {
		t.Errorf("%s is blocked by %v and admission.waiting = %v; want blocked by %s and not in the line", treeRoot, got, admissionView.Waiting, heldChild)
	}
	var persisted *record.Issue
	if err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		persisted, err = records.Issue(ctx, tx, treeRoot)
		return err
	}); err != nil {
		t.Fatalf("read the held start of %s: %v", treeRoot, err)
	}
	if persisted == nil || persisted.ChildrenWait == nil {
		t.Fatalf("no child wait was stored for %s", treeRoot)
	}
	if wait := persisted.ChildrenWait; wait.Start != phase.Testing || !slices.Equal(wait.Children, []string{heldChild}) {
		t.Errorf("the stored wait of %s holds %s for %v; want testing for %s", treeRoot, wait.Start, wait.Children, heldChild)
	}
	for _, list := range []struct {
		name string
		keys []string
	}{
		{name: "waiting", keys: admissionView.Waiting},
		{name: "blocked", keys: blockedKeys(admissionView.Blocked)},
		{name: "held", keys: heldKeys(admissionView.Held)},
	} {
		if slices.Contains(list.keys, atWork) {
			t.Errorf("admission.%s = %v, want the issue at work %s out of it: it waits on nothing", list.name, list.keys, atWork)
		}
	}
}

// blockedBy is what `admission.blocked` says key waits on, nil for a key it does not name.
func blockedBy(blocked []api.BlockedIssue, key string) []string {
	for _, issue := range blocked {
		if issue.Issue == key {
			return issue.BlockedBy
		}
	}
	return nil
}

// blockedKeys is every issue `admission.blocked` names.
func blockedKeys(blocked []api.BlockedIssue) []string {
	keys := make([]string, len(blocked))
	for i, issue := range blocked {
		keys[i] = issue.Issue
	}
	return keys
}

// heldRow is the row `admission.held` carries for key, and whether it carries one.
func heldRow(held []api.HeldIssue, key string) (api.HeldIssue, bool) {
	for _, row := range held {
		if row.Issue == key {
			return row, true
		}
	}
	return api.HeldIssue{}, false
}

// heldKeys is every issue `admission.held` names.
func heldKeys(held []api.HeldIssue) []string {
	keys := make([]string, len(held))
	for i, row := range held {
		keys[i] = row.Issue
	}
	return keys
}
