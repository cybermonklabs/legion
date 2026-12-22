package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const acknowledgeTakeoverPath = "/legion/v1/children/acknowledge-takeover"

type takeoverTerms struct {
	Issue     string `json:"issue"`
	Tree      string `json:"tree"`
	Parent    string `json:"parent,omitempty"`
	Revision  uint64 `json:"revision"`
	Operation string `json:"operation"`
}

func (terms takeoverTerms) acknowledge(r *tasksRig, grant string) (int, []byte) {
	return r.d.request(http.MethodPost, acknowledgeTakeoverPath, struct {
		GrantID string `json:"grantId"`
		takeoverTerms
	}{grant, terms}, false)
}

func (terms takeoverTerms) takeIn(r *tasksRig, grant string) (int, []byte) {
	return r.d.request(http.MethodPost, takeInPath, api.TakeInRequest{
		GrantID: grant, Issue: terms.Issue, Parent: terms.Parent, Operation: terms.Operation,
	}, false)
}

func acceptTakeoverAcknowledgement(t *testing.T, operation string, status int, body []byte) {
	t.Helper()
	var answer struct{ Operation, State string }
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Operation != operation || answer.State != "acknowledged" {
		t.Fatalf("acknowledge_takeover = %d %s, want the live manager's acknowledgement route to accept operation %s", status, body, operation)
	}
}

func takeOver(r *tasksRig, terms takeoverTerms, taker *stepClaimant, wantParent *string) {
	r.t.Helper()
	status, body := terms.takeIn(r, taker.grant())
	var answer struct{ Operation, Kind, State string }
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.Operation != terms.Operation ||
		answer.Kind != "takeover" || (answer.State != "pending" && answer.State != "taken") {
		r.t.Fatalf("take_in = %d %s, want takeover %s to preserve the existing workflow, not refuse it or start a new generation", status, body, terms.Operation)
	}
	awaitTakeInOutcome(r, terms.Operation, "taken")
	var shown scratchIssue
	r.person(http.MethodGet, "/api/v1/issues/"+terms.Issue, nil, http.StatusOK, &shown)
	if !reflect.DeepEqual(shown.Parent, wantParent) {
		r.t.Fatalf("Dispatch parent after takeover of %s = %v, want %v", terms.Issue, shown.Parent, wantParent)
	}
	var events []scratchEvent
	r.person(http.MethodGet, "/api/v1/issues/"+terms.Issue+"/events?limit=200", nil, http.StatusOK, &events)
	var matches int
	for _, event := range events {
		if event.Type != "issue.updated" {
			continue
		}
		var payload struct {
			Receipt dispatch.TakeInReceipt `json:"taken_in"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			r.t.Fatalf("decode Dispatch issue.updated event %d: %v", event.ID, err)
		}
		if payload.Receipt.Operation != terms.Operation {
			continue
		}
		matches++
		if payload.Receipt.Kind != "takeover" || payload.Receipt.Revision != terms.Revision+1 {
			r.t.Fatalf("Dispatch receipt for %s, operation %s = %+v, want takeover at revision %d",
				terms.Issue, terms.Operation, payload.Receipt, terms.Revision+1)
		}
	}
	if matches != 1 {
		r.t.Fatalf("Dispatch issue.updated receipts for %s, operation %s: got %d in %d events, want one",
			terms.Issue, terms.Operation, matches, len(events))
	}
}

func assertTakeoverJoined(r *tasksRig, issue, tree string, generation uint64) {
	r.t.Helper()
	after := r.d.state().Issues[issue]
	if after.Tree != tree || after.Generation != generation {
		r.t.Fatalf("environment of %s = %s at generation %d, want it to join %s without changing generation %d", issue, after.Tree, after.Generation, tree, generation)
	}
	var managedSeparately bool
	if err := r.st.Pool().QueryRow(r.t.Context(), `select exists(select from issue_managers where issue = $1)`, issue).
		Scan(&managedSeparately); err != nil || managedSeparately {
		r.t.Fatalf("%s still has separately recorded management after joining %s (exists=%t err=%v)", issue, tree, managedSeparately, err)
	}
}

type takeoverSnapshot struct {
	issue, claims, reservations, acknowledgements, management, plans string
	shown                                                            map[string]any
	events                                                           []scratchEvent
	holders                                                          []dispatch.RoleHolder
}

func readTakeoverSnapshot(r *tasksRig, issue string) takeoverSnapshot {
	r.t.Helper()
	var s takeoverSnapshot
	path := "/api/v1/issues/" + issue
	r.person(http.MethodGet, path, nil, http.StatusOK, &s.shown)
	r.person(http.MethodGet, path+"/events?limit=200", nil, http.StatusOK, &s.events)
	var holders struct{ Holders []dispatch.RoleHolder }
	r.person(http.MethodGet, path+"/role-holders", nil, http.StatusOK, &holders)
	s.holders = holders.Holders
	if len(s.events) == 0 || s.shown["key"] != issue {
		r.t.Fatalf("snapshot of %s did not read the issue and its Dispatch history", issue)
	}
	if err := r.st.Pool().QueryRow(r.t.Context(), `select
		coalesce((select to_jsonb(i) from issues i where key = $1), 'null')::text,
		coalesce((select jsonb_agg(jsonb_build_array(token, tree, generation, tree_epoch, session, state, locator, last_start_row) order by token)
			from claims where issue = $1), '[]')::text,
		coalesce((select jsonb_agg(to_jsonb(t) order by operation) from take_ins t where issue = $1 or $1 = any(issues)), '[]')::text,
		coalesce((select jsonb_agg(to_jsonb(a) order by operation, session) from takeover_acknowledgements a where issue = $1), '[]')::text,
		coalesce((select to_jsonb(m) from issue_managers m where issue = $1), 'null')::text,
		coalesce((select jsonb_agg(to_jsonb(p) order by generation, version) from issue_plans p where issue = $1), '[]')::text`, issue).
		Scan(&s.issue, &s.claims, &s.reservations, &s.acknowledgements, &s.management, &s.plans); err != nil {
		r.t.Fatalf("snapshot of %s's issue, claims, reservations, acknowledgements, management and plans: %v", issue, err)
	}
	return s
}

func (before takeoverSnapshot) unchanged(r *tasksRig, issue string) {
	r.t.Helper()
	after := readTakeoverSnapshot(r, issue)
	if before.issue != after.issue {
		r.t.Errorf("refusal changed %s's issue record: %s -> %s", issue, before.issue, after.issue)
	}
	if before.claims != after.claims || !reflect.DeepEqual(before.holders, after.holders) {
		r.t.Errorf("refusal changed %s's claims or Dispatch role holders: %s %v -> %s %v", issue, before.claims, before.holders, after.claims, after.holders)
	}
	if before.reservations != after.reservations {
		r.t.Errorf("refusal changed %s's take_ins rows: %s -> %s", issue, before.reservations, after.reservations)
	}
	if before.acknowledgements != after.acknowledgements || before.management != after.management {
		r.t.Errorf("refusal changed %s's acknowledgements or management: %s %s -> %s %s", issue,
			before.acknowledgements, before.management, after.acknowledgements, after.management)
	}
	if before.plans != after.plans {
		r.t.Errorf("refusal changed %s's plan versions: %s -> %s", issue, before.plans, after.plans)
	}
	if !reflect.DeepEqual(before.shown, after.shown) || !reflect.DeepEqual(before.events, after.events) {
		r.t.Errorf("refusal changed %s in Dispatch or its events (sequence %v -> %v, %d -> %d events)", issue,
			before.shown["last_seq"], after.shown["last_seq"], len(before.events), len(after.events))
	}
}

func requireTakeoverRefusal(t *testing.T, act string, status int, body []byte, wantStatus int, codes ...string) {
	t.Helper()
	var answer struct{ Code string }
	if status != wantStatus || json.Unmarshal(body, &answer) != nil || !slices.Contains(codes, answer.Code) {
		t.Fatalf("%s = %d %s, want %d %v", act, status, body, wantStatus, codes)
	}
}

func requireTakeoverTerms(t *testing.T, status int, body []byte, terms takeoverTerms, session string) {
	t.Helper()
	requireTakeoverRefusal(t, "take_in without the manager's acknowledgement", status, body, http.StatusConflict, "TAKE_IN_HELD")
	parent := terms.Parent
	if parent == "" {
		parent = "none"
	}
	for _, want := range []string{session, "acknowledge_takeover", "operation " + terms.Operation, "issue " + terms.Issue,
		"tree " + terms.Tree, "parent " + parent, fmt.Sprintf("revision %d", terms.Revision)} {
		if !strings.Contains(string(body), want) {
			t.Errorf("take_in = %d %s, want the handover terms to name %q", status, body, want)
		}
	}
}

func TestLiveHandoverRequiresExactAcknowledgement(t *testing.T) {
	r := newTakeInRig(t, 4, nil)
	destination, source, other, alternate := r.key, r.issues[1].key, r.issues[2].key, r.issues[3].key
	taker := r.workerOf(destination, claim.RoleArchitect)
	manager := r.workerOf(source, claim.RoleArchitect)
	unrelated := r.workerOf(other, claim.RoleArchitect)

	generation := r.d.state().Issues[source].Generation
	terms := takeoverTerms{Issue: source, Tree: destination, Operation: uuid.NewString()}
	stale := takeoverTerms{Issue: source, Tree: alternate, Operation: uuid.NewString()}
	status, body := stale.acknowledge(r, manager.grant())
	acceptTakeoverAcknowledgement(t, stale.Operation, status, body)
	status, body = terms.acknowledge(r, manager.grant())
	acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	takeOver(r, terms, taker, nil)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the quiescent source to join after the old architect's session ends", func() bool {
		return r.d.state().Issues[source].Tree == destination
	})
	assertTakeoverJoined(r, source, destination, generation)
	awaitNoTakeInHolder(r, manager)
	t.Run("take-in with an acknowledgement from before a transfer", func(t *testing.T) {
		before := readTakeoverSnapshot(r, source)
		if !strings.Contains(before.acknowledgements, stale.Operation) {
			t.Fatal("the old acknowledgement did not survive the intervening transfer")
		}
		status, body := stale.takeIn(r, r.workerOf(alternate, claim.RoleArchitect).grant())
		requireTakeoverRefusal(t, "take_in at the saved, stale revision", status, body, http.StatusConflict, "ISSUE_CHANGED")
		before.unchanged(r, source)
	})

	t.Run("unplanned issue with no parent", func(t *testing.T) {
		issue := newTakeInChild(r)
		unplanned := takeoverTerms{Issue: issue, Tree: destination, Operation: uuid.NewString()}
		before := readTakeoverSnapshot(r, issue)
		status, body := unplanned.takeIn(r, taker.grant())
		requireTakeoverRefusal(t, "take_in of unplanned work without a parent", status, body, http.StatusConflict, "TAKE_IN_PARENT_REQUIRED")
		before.unchanged(r, issue)
	})

	terms = takeoverTerms{Issue: other, Tree: destination, Operation: uuid.NewString()}
	takerGrant, managerGrant := taker.grant(), unrelated.grant()
	t.Run("no acknowledgement", func(t *testing.T) {
		before := readTakeoverSnapshot(r, other)
		status, body := terms.takeIn(r, takerGrant)
		requireTakeoverTerms(t, status, body, terms, unrelated.session)
		before.unchanged(r, other)
	})

	for _, tc := range []struct {
		name     string
		change   func(*takeoverTerms)
		wantCode string
	}{
		{"destination", func(ack *takeoverTerms) { ack.Tree = alternate }, "OPERATION_REUSED"},
		{"parent", func(ack *takeoverTerms) { ack.Parent = destination }, "OPERATION_REUSED"},
		{"operation", func(ack *takeoverTerms) { ack.Operation = uuid.NewString() }, "TAKE_IN_HELD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := terms
			attempt.Operation = uuid.NewString()
			ack := attempt
			tc.change(&ack)
			status, body := ack.acknowledge(r, managerGrant)
			acceptTakeoverAcknowledgement(t, ack.Operation, status, body)
			before := readTakeoverSnapshot(r, other)
			status, body = attempt.takeIn(r, takerGrant)
			if tc.wantCode == "TAKE_IN_HELD" {
				requireTakeoverTerms(t, status, body, attempt, unrelated.session)
			} else {
				requireTakeoverRefusal(t, "take_in with acknowledgement for another "+tc.name, status, body, http.StatusConflict, tc.wantCode)
			}
			before.unchanged(r, other)
		})
	}

	t.Run("stale acknowledgement revision", func(t *testing.T) {
		stale := terms
		stale.Operation = uuid.NewString()
		stale.Revision++
		before := readTakeoverSnapshot(r, other)
		status, body := stale.acknowledge(r, managerGrant)
		requireTakeoverRefusal(t, "acknowledge_takeover at the wrong revision", status, body, http.StatusConflict, "ISSUE_CHANGED")
		before.unchanged(r, other)
	})

	t.Run("acknowledgement operation already names other terms", func(t *testing.T) {
		first := terms
		first.Operation = uuid.NewString()
		status, body := first.acknowledge(r, managerGrant)
		acceptTakeoverAcknowledgement(t, first.Operation, status, body)
		before := readTakeoverSnapshot(r, other)
		different := first
		different.Parent = destination
		status, body = different.acknowledge(r, managerGrant)
		requireTakeoverRefusal(t, "acknowledge_takeover reusing an operation with another parent", status, body, http.StatusConflict, "OPERATION_REUSED")
		before.unchanged(r, other)
	})

	t.Run("another session cannot acknowledge", func(t *testing.T) {
		before := readTakeoverSnapshot(r, other)
		status, body := terms.acknowledge(r, takerGrant)
		requireTakeoverRefusal(t, "acknowledge_takeover by the receiving architect", status, body, http.StatusForbidden, "TAKEOVER_NOT_MANAGER")
		before.unchanged(r, other)
		status, body = terms.takeIn(r, takerGrant)
		requireTakeoverTerms(t, status, body, terms, unrelated.session)
		before.unchanged(r, other)
	})
}

func TestTakeoverKeepingTheParentRequiresTheReceivingRootArchitect(t *testing.T) {
	r := newTakeInRig(t, 2, nil)
	root, source := r.key, r.issues[1].key
	rootOwner := r.workerOf(root, claim.RoleArchitect)
	manager := r.workerOf(source, claim.RoleArchitect)
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	parent := r.childInBacklog()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{
		GrantID: rootOwner.grant(), Issues: []string{parent},
	}, false); status != http.StatusOK {
		t.Fatalf("release the proposed parent's workflow = %d %s, want 200", status, body)
	}
	sub := r.workerOf(parent, claim.RoleArchitect)
	awaitTakeInHolder(r, sub)
	r.person(http.MethodPatch, "/api/v1/issues/"+source, map[string]string{"parent": parent}, http.StatusOK, nil)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the independent source to mirror its current Dispatch parent", func() bool {
		var gotTree, gotParent string
		return r.st.Pool().QueryRow(t.Context(), `select tree, parent from issues where key = $1`, source).
			Scan(&gotTree, &gotParent) == nil && gotTree == source && gotParent == parent
	})
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "Dispatch to show the message the reparent queued", func() bool {
		path := "/api/v1/issues/" + source
		var events []scratchEvent
		if r.personRead(path+"/events?limit=200", &events) != nil {
			return false
		}
		for _, event := range events {
			if event.Type != "message.created" || !strings.Contains(string(event.Payload), "is now a child of "+parent+" in Dispatch") {
				continue
			}
			var shown struct {
				LastSeq int64 `json:"last_seq"`
			}
			return r.personRead(path, &shown) == nil && shown.LastSeq >= event.Seq
		}
		return false
	})
	if sub.tree != root || sub.issue == root {
		t.Fatalf("the taker is not a sub-architect of %s: claim %s, issue %s, tree %s", root, sub.token, sub.issue, sub.tree)
	}

	for _, row := range []struct{ name, parent string }{{"parent omitted", ""}, {"current parent named", parent}} {
		t.Run(row.name, func(t *testing.T) {
			terms := takeoverTerms{Issue: source, Tree: root, Parent: row.parent, Operation: uuid.NewString()}
			status, body := terms.acknowledge(r, manager.grant())
			acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
			before := readTakeoverSnapshot(r, source)
			if before.shown["parent"] != parent || before.reservations != "[]" {
				t.Fatalf("the source has no current parent %s or already has a reservation: %+v", parent, before)
			}
			status, body = terms.takeIn(r, sub.grant())
			requireTakeoverRefusal(t, "take_in keeping the parent by a sub-architect", status, body, http.StatusForbidden, "TAKE_IN_NOT_PERMITTED")
			before.unchanged(r, source)
		})
	}
}

func TestOldRootClosesWhileAReparentedWorkerKeepsRunning(t *testing.T) {
	r := newTakeInRig(t, 2, nil, func(r *tasksRig) {
		r.cfg.Linger = time.Hour
		r.cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 24 * 60}
		r.tune = func(o *overrides) {
			o.runtime = fakeRuntime(&takeoverIdlePod{r.pod}, r.built).runtime
			o.idleTick = idleRigTick
		}
	})
	oldRoot, destination := r.key, r.issues[1].key
	oldOwner := r.workerOf(oldRoot, claim.RoleArchitect)
	taker := r.workerOf(destination, claim.RoleArchitect)
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	source := r.childInBacklog()
	r.key = source
	artifact := r.documentOf(source, "plan.md", r.planText(tasksPlan{
		order: []string{"transfer", "input", "dependent", "finish"},
		needs: map[string][]string{"dependent": {"input"}, "finish": {"transfer", "dependent"}},
		steps: map[string]string{
			"transfer":  "implementer tester",
			"input":     "implementer:input tester:check",
			"dependent": "implementer:dependent tester:verify",
			"finish":    "tester",
		},
	}))
	// The old root's architect gives the plan before the wave admits the child and starts its own architect.
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: oldOwner.grant(), Issue: source, ArtifactID: artifact, Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("the old root's architect registers the child's plan before release = %d %s, want 200", status, body)
	}
	if plan := r.storedPlan(source, 0); plan == nil || plan.Version.ArtifactID != artifact || plan.Version.GivenBy != oldOwner.token {
		t.Fatalf("unreleased child's plan = %+v, want the selected plan %s given by %s", plan, artifact, oldOwner.token)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{
		GrantID: oldOwner.grant(), Issues: []string{source},
	}, false); status != http.StatusOK {
		t.Fatalf("release the child under its old root = %d %s, want 200", status, body)
	}
	implementer, implementation := r.stepWhere("the child's implementation", func(s taskStep) bool {
		return s.task == "transfer" && s.phase == string(phase.Implementing)
	})
	r.workStep(implementer, implementation)
	worker, step := r.stepWhere("the child's running test", func(s taskStep) bool {
		return s.task == "transfer" && s.phase == string(phase.Testing)
	})
	inputImplementer, inputImplementation := r.stepWhere("the input task's implementation", func(s taskStep) bool {
		return s.task == "input" && s.phase == string(phase.Implementing)
	})
	r.workStep(inputImplementer, inputImplementation)
	inputTester, inputTest := r.stepWhere("the input task's running test", func(s taskStep) bool {
		return s.task == "input" && s.phase == string(phase.Testing)
	})
	manager := r.workerOf(source, claim.RoleArchitect)
	awaitTakeInHolder(r, manager)
	terms := takeoverTerms{Issue: source, Tree: destination, Parent: destination, Operation: uuid.NewString()}
	for _, owner := range []*stepClaimant{oldOwner, manager} {
		status, body := terms.acknowledge(r, owner.grant())
		acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	}
	takeOver(r, terms, taker, &destination)
	current := r.d.state().Issues[source]
	if current.Tree != oldRoot || worker.tree != oldRoot {
		t.Fatalf("the child's environment and worker must still be in the old tree before close: %+v, worker tree %s", current, worker.tree)
	}
	before := r.d.claim(worker.token)

	r.person(http.MethodPatch, "/api/v1/issues/"+oldRoot, map[string]string{"status": "done"}, http.StatusOK, nil)
	r.waitPhaseOf(oldRoot, phase.Done)
	await := func(what string, cond func() bool) {
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, what, cond)
	}
	// beginLinger no longer includes this child. Queue the stop that could already be pending
	// from before the takeover, with a different reason to prove the text does not decide it.
	ctx, pool := t.Context(), r.st.Pool()
	row := mustOutboxRow(t, source, record.SuperviseRequest{
		Op: record.SuperviseTreeLingerSuspend, Tree: oldRoot, Role: claim.RoleTester, Claim: worker.token,
		Generation: current.Generation, Reason: "closing the old tree after a grace period",
	}, time.Now())
	records := record.NewStore()
	var stopID int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stopID, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue the old tree's linger suspension: %v", err)
	}
	await("the outbox to finish the old tree's linger suspension", func() bool {
		var lastError *string
		if err := pool.QueryRow(ctx, `select (select last_error from outbox where id = $1)`, stopID).Scan(&lastError); err != nil {
			t.Fatalf("read the queued linger suspension %d: %v", stopID, err)
		}
		if lastError != nil && *lastError != "" {
			t.Fatalf("outbox retried linger suspension %d instead of exempting the transferred worker: %s", stopID, *lastError)
		}
		return lastError == nil
	})
	await("the old root's scheduled linger expiry", func() bool {
		var pending bool
		if err := pool.QueryRow(ctx, `select exists (select from outbox where issue = $1 and kind = 'linger_close' and next_at > now())`,
			oldRoot).Scan(&pending); err != nil {
			t.Fatalf("read the old root's queued linger expiry: %v", err)
		}
		return pending
	})
	if held := r.d.claim(worker.token); held.State != string(supervise.StateWorking) || held.Session != worker.session ||
		held.Tree != oldRoot || held.Generation != before.Generation || held.SuspensionHeld {
		t.Fatalf("closing the old root stopped, replaced, or held a suspension for the original worker: %+v", held)
	}
	assertOpenInOldEnvironment := func() {
		t.Helper()
		if got := r.d.state().Issues[source].Tree; got != oldRoot {
			t.Fatalf("the child joined %s while the original test run was still open in %s", got, oldRoot)
		}
		var open bool
		if err := pool.QueryRow(ctx, `select exists(select from step_starts where issue = $1 and task = $2 and place = $3
			and claim = $4 and run = 'open')`, source, step.task, step.place, worker.token).Scan(&open); err != nil || !open {
			t.Fatalf("the original worker's run did not survive closing its old root: open=%t err=%v", open, err)
		}
	}
	assertOpenInOldEnvironment()

	// Passing the input's test makes the dependent's join runnable, while transfer still
	// has an open test from before takeover that keeps the environment from joining.
	r.workStep(inputTester, inputTest)
	dependent, joinedStep := r.stepWhere("the dependent's first step while the old root lingers", func(s taskStep) bool {
		return s.task == "dependent" && s.phase == string(phase.Implementing)
	})
	assertOpenInOldEnvironment()
	if inputHead, joinedHead := r.lasts["input"], r.repo.Head(t, joinedStep.branch); !r.ancestor(inputHead, joinedHead) {
		t.Fatalf("the dependent started on %s without the input's %s", joinedHead, inputHead)
	}
	dependent.endTurn()
	worker.endTurn()

	publishWake := func(kind string, token claim.Token) time.Time {
		t.Helper()
		at := time.Now().UTC().Truncate(time.Millisecond)
		report, err := json.Marshal(map[string]any{"kind": kind, "role": token, "at": at.UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		r.publish("notifications.legion.wake", "envoy", uuid.NewString(), string(report))
		return at
	}
	awaitListener := func() {
		t.Helper()
		sentAt := publishWake("listener_ready", "")
		await("the daemon to record the listener's fresh readiness report", func() bool {
			live, at, _, err := r.st.ListenerLive(ctx, r.project, time.Now(), listenerReadyWindow)
			if err != nil {
				t.Fatalf("read the idle release's listener gate: %v", err)
			}
			return live && !at.Before(sentAt)
		})
	}
	awaitListener()
	firstRelease := releaseTakeoverWorker(r, worker, 0, "while the old root lingers")
	assertOpenInOldEnvironment()
	publishWake("role_message", worker.token)
	resumeTakeoverWorker(r, worker, "the listener's role message while the old root lingers")
	wakePrompt := worker.receive()
	if !strings.Contains(wakePrompt.Message, "The wake is a message somebody published to your role topic") {
		t.Fatalf("the resumed tester got %q instead of the role-message wake", wakePrompt.Message)
	}
	r.passOver(worker, wakePrompt)
	assertOpenInOldEnvironment()

	endLinger(t, pool, oldRoot, await)
	r.on(oldRoot)
	r.waitLingerEnded(r.d.state().Issues[oldRoot].Generation)
	// The old tree retires its own architect even though it cannot release the environment
	// while the transferred worker still uses it.
	oldOwner.waitState(supervise.StateRetired)
	r.key = source
	assertOpenInOldEnvironment()
	awaitListener()
	secondRelease := releaseTakeoverWorker(r, worker, firstRelease, "after the old root's linger ended")
	assertOpenInOldEnvironment()
	const message = "The transferred test can finish now."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, source, record.CapPrompt{
		Role: worker.role, Claim: worker.token, Body: message,
	}, time.Now()))
	resumeTakeoverWorker(r, worker, "the daemon's delivery after the old root's linger ended")
	r.notices.holds(string(worker.token), worker.session)
	await("the kept message to reach the resumed tester's role", func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(notify.RoleTopicPrefix+string(worker.token)), func(sent listenerPublish) bool {
			return sent.Message == message
		})
	})
	for _, receipt := range []struct {
		release int64
		kind    string
	}{{firstRelease, "role_message"}, {secondRelease, "delivery"}} {
		var resumed bool
		if err := pool.QueryRow(ctx, `select exists (select from pod_resumes where issue = $1 and claim = $2 and release_id = $3 and kind = $4)`,
			source, worker.token, receipt.release, receipt.kind).Scan(&resumed); err != nil || !resumed {
			t.Fatalf("release %d has no %s resume for %s (err %v)", receipt.release, receipt.kind, worker.token, err)
		}
	}
	assertOpenInOldEnvironment()
	r.workStep(worker, step)
	var session string
	if err := r.st.Pool().QueryRow(t.Context(), `select handoff_session from phases where issue = $1 and step_task = $2
		and step_place = $3 and handoff_commit = $4`, source, step.task, step.place, r.lasts[step.task]).Scan(&session); err != nil || session != worker.session {
		t.Fatalf("the accepted report belongs to session %q (err %v), want the original worker %s", session, err, worker.session)
	}
}

// takeoverIdlePod keeps the task rig's disk but removes its pod at the executor's authorized
// teardown, so resuming has to create a new pod and register on the kept session.
type takeoverIdlePod struct{ *tasksPod }

var _ issuePods = (*takeoverIdlePod)(nil)
var _ runtime.IssueReleaser = (*takeoverIdlePod)(nil)

func (p *takeoverIdlePod) IssuePodImage(issue string) runtime.PodImage {
	if uid, _ := p.IssuePod(issue); uid != "" {
		return runtime.PodImageConfigured
	}
	return runtime.PodImageUnread
}

func (p *takeoverIdlePod) IssueSandbox(issue string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name := "sandbox-" + strings.ToLower(issue)
	_, present := p.pods[name]
	return name, present
}

func (p *takeoverIdlePod) ReleaseIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	if act, err := authorize(ctx); err != nil || !act {
		return false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	name := "sandbox-" + strings.ToLower(issue)
	if p.pods[name] == "" {
		return false, nil
	}
	if writing != nil {
		if err := writing(ctx); err != nil {
			return false, err
		}
	}
	p.pods[name] = ""
	p.ScriptIssuePod(issue, "")
	return true, nil
}

func releaseTakeoverWorker(r *tasksRig, worker *stepClaimant, after int64, when string) int64 {
	t := r.t
	t.Helper()
	ctx, pool := t.Context(), r.st.Pool()
	var id int64
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the tester's idle release "+when, func() bool {
		// Age the last activity without changing what the fake agents reported at turn end.
		if _, err := pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes' where issue = $1`, worker.issue); err != nil {
			t.Fatalf("age the idle claims of %s: %v", worker.issue, err)
		}
		held := r.d.claim(worker.token)
		if held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
			return false
		}
		var clearing bool
		if err := pool.QueryRow(ctx, `select coalesce(max(id), 0),
			exists (select from issue_releases where issue = $1) from pod_releases where issue = $1`, worker.issue).Scan(&id, &clearing); err != nil {
			t.Fatalf("read the completed idle release of %s: %v", worker.issue, err)
		}
		return id > after && !clearing
	})
	if pod, _ := r.pod.IssuePod(worker.issue); pod != "" {
		t.Fatalf("idle release %d left the original pod %s", id, pod)
	}
	return id
}

func resumeTakeoverWorker(r *tasksRig, worker *stepClaimant, by string) {
	t := r.t
	t.Helper()
	var launch runtime.SpawnSpec
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the original tester to resume for "+by, func() bool {
		launch = lastLaunch(t, r.rt, worker.token)
		return launch.BootToken != worker.bootToken
	})
	if launch.ResumeSessionID != worker.session || resumedSession(launch) != worker.session || launch.Tree != worker.tree {
		t.Fatalf("%s launched the tester in session %q under %s, want %s under %s", by,
			launch.ResumeSessionID, launch.Tree, worker.session, worker.tree)
	}
	r.paneAgain(worker)
}

func TestTakenOverOwnerRetroStartsInAFreshSession(t *testing.T) {
	r := newTakeInRig(t, 2, nil)
	destination, source := r.key, r.issues[1].key
	taker := r.workerOf(destination, claim.RoleArchitect)
	manager := r.workerOf(source, claim.RoleArchitect)
	manager.walksSteps.Store(true)
	r.notices.holds(string(taker.token), taker.session)
	r.notices.holds(string(manager.token), manager.session)
	r.on(source)
	r.giveTasksPlan(tasksPlan{
		order: []string{"a", "finish"},
		needs: map[string][]string{"finish": {"a"}},
		steps: map[string]string{"a": "implementer tester", "finish": "tester acceptance:owner"},
	})
	r.openGate(phase.Implementing)
	r.walkOn(func() bool { return r.took("finish", phase.Testing) == 1 })
	var acceptanceID string
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the merge task's acceptance to reach the original owner", func() bool {
		var session string
		return r.st.Pool().QueryRow(t.Context(), `select owner_told_session, record->>'id' from step_starts where issue = $1 and task = 'finish'
			and kind = 'step' and place = 2 and run = 'open'`, source).Scan(&session, &acceptanceID) == nil &&
			session == manager.session && acceptanceID != ""
	})
	awaitAppliedNeedsReview(r, source)

	terms := takeoverTerms{Issue: source, Tree: destination, Parent: destination, Operation: uuid.NewString()}
	status, body := terms.acknowledge(r, manager.grant())
	acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	takeOver(r, terms, taker, &destination)
	if current := r.d.state().Issues[source]; current.Tree != source {
		t.Fatalf("the acceptance must still be open in the old environment when the new owner signs off: %+v", current)
	}
	if held, found, err := r.st.ReadClaim(t.Context(), manager.token); err != nil || !found || held.Session != manager.session {
		t.Fatalf("the old session ended before its acceptance closed: %+v (found=%t err=%v)", held, found, err)
	}
	// The attestation read can delay the retro, but closing the acceptance queues its end record
	// after the old session's end. The later tree join cannot satisfy that ordering.
	if _, err := r.st.Pool().Exec(t.Context(), `
		create table test_owner_retro_outbox (id bigint primary key, issue text, kind text, payload jsonb);
		create function record_owner_retro_outbox() returns trigger language plpgsql as $$
		begin
			insert into test_owner_retro_outbox values (new.id, new.issue, new.kind, new.payload);
			return new;
		end $$;
		create trigger record_owner_retro_outbox after insert on outbox for each row
		when ((new.kind = 'supervise' and (new.payload->>'op' in ('suspend_session', 'forget_session')
			or (new.payload->>'op' = 'start' and (new.payload->>'phase' = 'retro' or new.payload ? 'retroRun'))))
			or (new.kind = 'step_record' and new.payload ? 'ended_at'))
		execute function record_owner_retro_outbox()`); err != nil {
		t.Fatalf("record the order of the acceptance end, forget, and retro start: %v", err)
	}

	logMark := len(r.logs.String())
	r.ended[manager.token] = true
	if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{
		GrantID: taker.grant(), Issue: source, Task: "finish",
	}, false); status != http.StatusOK {
		t.Fatalf("the managing owner's sign_off = %d %s, want 200", status, body)
	}
	var suspendRow, forgetRow, acceptanceEnd int64
	if err := r.st.Pool().QueryRow(t.Context(), `select
		coalesce(min(id) filter (where payload->>'op' = 'suspend_session' and payload->>'session' = $2), 0),
		coalesce(min(id) filter (where payload->>'op' = 'forget_session' and payload->>'session' = $2), 0),
		coalesce(min(id) filter (where kind = 'step_record' and payload->>'id' = $3), 0)
		from test_owner_retro_outbox where issue = $1`, source, manager.session, acceptanceID).Scan(&suspendRow, &forgetRow, &acceptanceEnd); err != nil ||
		suspendRow == 0 || forgetRow <= suspendRow || acceptanceEnd <= forgetRow {
		t.Fatalf("closing the acceptance must queue suspend and forget before publishing its end: suspend %d, forget %d, acceptance end %d (err %v)",
			suspendRow, forgetRow, acceptanceEnd, err)
	}
	var retroRow int64
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the accepted task's attestation to settle and queue its retro", func() bool {
		return r.st.Pool().QueryRow(t.Context(), `select coalesce(min(id), 0) from test_owner_retro_outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'planTask' = 'finish'`,
			source).Scan(&retroRow) == nil && retroRow != 0
	})
	if retroRow <= forgetRow {
		t.Fatalf("the retro start %d was queued before the old session's forget %d", retroRow, forgetRow)
	}
	var owner claim.Token
	if err := r.st.Pool().QueryRow(t.Context(), `select claim from step_starts
		where issue = $1 and task = 'finish' and kind = 'retro' and run = 'open'`, source).Scan(&owner); err != nil || owner != manager.token {
		t.Fatalf("owner retro was recorded for %s (err %v), want the taken issue's architect claim %s", owner, err, manager.token)
	}
	agent, retro := r.stepWhere("the transferred task's owner retro", func(s taskStep) bool {
		return s.task == "finish" && s.phase == string(phase.Retro)
	})
	if agent.token != manager.token || agent.session == "" || agent.session == manager.session || agent.bootToken == manager.bootToken {
		t.Fatalf("owner retro reached %s/%s, want a fresh architect session for %s, not %s",
			agent.token, agent.session, source, manager.session)
	}
	held, found, err := r.st.ReadClaim(t.Context(), agent.token)
	if err != nil || !found || held.Session != agent.session || held.Abandoned.Session != manager.session {
		t.Fatalf("the retro claim does not record its new session and the old session it forgot: %+v (found=%t err=%v)", held, found, err)
	}
	forgot, launched := -1, -1
	for at, line := range loggedLines(t, r.logs.String()[logMark:], string(manager.token)) {
		if line["claim"] != string(manager.token) {
			continue
		}
		switch line["msg"] {
		case "supervise: forgetting the recorded session at the asker's request":
			if line["session"] == manager.session && line["by"] == string(supervise.SuspendedByDaemon) {
				forgot = at
			}
		case "supervise: launched":
			if launched == -1 {
				launched = at
			}
		}
	}
	if forgot == -1 || launched == -1 || forgot >= launched {
		t.Fatalf("the old session %s was not forgotten before the architect launched for the retro", manager.session)
	}
	r.workStep(agent, retro)
	for len(manager.prompts) > 0 {
		if step, ok := taskStepOf(<-manager.prompts); ok && step.task == "finish" && step.phase == string(phase.Retro) {
			t.Fatalf("owner retro was also sent to the former manager's session %s", manager.session)
		}
	}
}

func TestTakingOverAnAdmittedUnclaimedWorkflowKeepsItsGeneration(t *testing.T) {
	r := newTakeInRig(t, 1, nil)
	destination, source := r.key, newTakeInChild(r)
	holdTakeInRootStarts(r)
	queueTakeInRoot(r, source)
	awaitTakeInSlot(r, source)
	var oldStart int64
	var oldEpoch uint64
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the independent root's held architect start", func() bool {
		return r.st.Pool().QueryRow(t.Context(), `select o.id, l.epoch from outbox o join tree_lifecycles l on l.tree = o.issue
			where o.issue = $1 and o.kind = 'supervise' and o.payload->>'op' = 'start' and o.payload->>'role' = 'architect'
			and o.payload->>'tree' = $1 and o.next_at > now() and not l.cleanup_started`, source).Scan(&oldStart, &oldEpoch) == nil
	})
	before := r.d.state().Issues[source]
	if before.Phase != phase.Admitted || before.Tree != source || before.Generation == 0 {
		t.Fatalf("%s before takeover = %+v, want its own admitted root at a nonzero generation", source, before)
	}
	artifact := r.documentOf(source, "plan.md", planOf("implementer"))
	ctx := t.Context()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		generation := before.Generation
		v := record.PlanVersion{Issue: source, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: artifact, GivenBy: r.tokenOf(source, claim.RoleArchitect), GivenAt: time.Now(), Added: []string{"a"}}
		task := record.PlanTask{Issue: source, Generation: generation, Task: "a", PlanVersion: 1, BlockID: "a",
			BlockText: "Make the change the issue asks for.", Merges: true, State: record.TaskWaiting}
		steps := []record.PlanStep{{Issue: source, Generation: generation, Task: "a", Position: 1, Role: string(claim.RoleImplementer),
			Type: record.BuiltinDeployment.Roles[string(claim.RoleImplementer)].Type, Agent: claim.RoleAgentName(claim.RoleImplementer)}}
		if err := r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		stored, err := r.records.Plan(ctx, tx, source, generation)
		if err != nil {
			return err
		}
		a, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the admitted plan of %s has no task a", source)
		}
		_, err = r.records.AssignTaskBranch(ctx, tx, a.ID)
		return err
	}); err != nil {
		t.Fatalf("seed the admitted generation's selected plan: %v", err)
	}
	r.key = source
	r.repo.Commit(t, claim.IssueBranch(source), map[string]string{"diagnostics.txt": "Preserve the original diagnostics.\n"}, "Keep the admitted workflow's work")
	planBefore := r.storedPlan(source, before.Generation)
	branches, runs, refs := r.branchesOfTasks(), r.stepStartsOf(source), takeoverBranchRefs(r)
	terms := takeoverTerms{Issue: source, Tree: destination, Parent: destination, Operation: uuid.NewString()}
	takeOver(r, terms, r.workerOf(destination, claim.RoleArchitect), &destination)
	assertTakeoverJoined(r, source, destination, before.Generation)
	var superseded bool
	if err := r.st.Pool().QueryRow(t.Context(), `select cleanup_started and cleanup_confirmed_at is not null
		from tree_lifecycles where tree = $1 and epoch = $2`, source, oldEpoch).Scan(&superseded); err != nil || !superseded {
		t.Fatalf("the old root's lifecycle at epoch %d was not superseded: %t, %v", oldEpoch, superseded, err)
	}
	if after := r.d.state().Issues[source]; after.Phase != before.Phase {
		t.Fatalf("takeover changed %s's execution position: %s -> %s", source, before.Phase, after.Phase)
	}
	assertTakeoverPlanKept(r, source, planBefore)
	if got := r.stepStartsOf(source); !slices.Equal(got, runs) {
		t.Fatalf("takeover changed the admitted workflow's runs: %v -> %v", runs, got)
	}
	if got := r.branchesOfTasks(); !maps.Equal(got, branches) || takeoverBranchRefs(r) != refs {
		t.Fatalf("takeover changed the admitted workflow's branches or heads: %v -> %v", branches, got)
	}
	if tag, err := r.st.Pool().Exec(t.Context(), `update outbox set next_at = now() where id = $1`, oldStart); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("release the original root start %d: %v (%s)", oldStart, err, tag)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the superseded root start to finish", func() bool {
		var exists bool
		return r.st.Pool().QueryRow(t.Context(), `select exists(select from outbox where id = $1)`, oldStart).Scan(&exists) == nil && !exists
	})
	if launches := r.issueLaunches(source); len(launches) != 0 {
		t.Fatalf("releasing superseded root start %d launched work for %s: %v", oldStart, source, launches)
	}
}

func TestTakeoverDoesNotWaitForAFailedManagerThatKeptItsSession(t *testing.T) {
	r := newTakeInRig(t, 2, nil, func(r *tasksRig) { r.cfg.LaunchFailureLimit = 1 })
	destination, source := r.key, r.issues[1].key
	manager := r.workerOf(source, claim.RoleArchitect)
	held, found, err := r.st.ReadClaim(t.Context(), manager.token)
	if err != nil || !found || held.Locator == nil || held.Session != manager.session {
		t.Fatalf("the old managing session did not start: %+v (found=%t err=%v)", held, found, err)
	}
	r.rt.Emit(runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, At: time.Now()})
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the old manager to fail without losing its session", func() bool {
		failed, found, err := r.st.ReadClaim(t.Context(), manager.token)
		return err == nil && found && failed.State == supervise.StateFailed && failed.Session == manager.session &&
			failed.Locator == nil
	})
	awaitNoTakeInHolder(r, manager)

	generation := r.d.state().Issues[source].Generation
	terms := takeoverTerms{Issue: source, Tree: destination, Parent: destination, Operation: uuid.NewString()}
	takeOver(r, terms, r.workerOf(destination, claim.RoleArchitect), &destination)
	awaitTakenIn(r, source, destination)
	assertTakeoverJoined(r, source, destination, generation)
}

func awaitNoTakeInHolder(r *tasksRig, manager *stepClaimant) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "Dispatch to stop listing "+manager.session, func() bool {
		var answer struct{ Holders []dispatch.RoleHolder }
		return r.personRead("/api/v1/issues/"+manager.issue+"/role-holders", &answer) == nil &&
			!slices.Contains(answer.Holders, dispatch.RoleHolder{Role: "architect", Session: manager.session})
	})
}

func TestRegisteredWorkflowHandoverKeepsActiveStepAndUsesNewManager(t *testing.T) {
	r := newTakeInRig(t, 2, nil)
	destination, source := r.key, r.issues[1].key
	manager := r.workerOf(source, claim.RoleArchitect)
	taker := r.workerOf(destination, claim.RoleArchitect)
	roleTopic := notify.RoleTopicPrefix + string(manager.token)
	r.notices.holds(string(manager.token), manager.session)
	r.notices.holds(string(taker.token), taker.session)
	r.on(source)
	steps := map[string]string{"a": "implementer:work tester:check", "finish": "tester"}
	artifact := r.documentOf(source, "plan.md", r.planText(tasksPlan{order: []string{"a", "finish"}, needs: map[string][]string{"finish": {"a"}}, steps: steps}))
	if status, body := r.registerPlanOf(source, artifact, 1); status != http.StatusOK {
		t.Fatalf("register source plan = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	implementer, implementation := r.stepWhere("task a's implementation", func(s taskStep) bool {
		return s.task == "a" && s.phase == string(phase.Implementing) && s.place == 1
	})
	r.workStep(implementer, implementation)
	worker, step := r.stepWhere("task a's tester to start", func(s taskStep) bool {
		return s.task == "a" && s.phase == string(phase.Testing) && s.place == 2
	})
	// A stopped dependent leaves no next run to delay the environment move.
	if status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
		GrantID: manager.grant(), Issue: source, Task: "finish",
	}, false); status != http.StatusOK {
		t.Fatalf("stop the waiting finish task before the handover = %d %s, want 200", status, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the old architect to receive news of the completed implementation", func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(roleTopic), func(n listenerPublish) bool {
			return n.Message == noticeSummary("phase-finished", source) && strings.Contains(n.Payload, "implemented task a")
		})
	})
	manager.waitState(supervise.StateIdle)
	var ask scratchAsk
	askPath := "/api/v1/issues/" + source + "/asks"
	r.person(http.MethodPost, askPath, map[string]string{"question": "Which file format should these diagnostics use?"}, http.StatusCreated, &ask)
	if ask.ID == "" || ask.State != "open" {
		t.Fatalf("the source question was not open before takeover: %+v", ask)
	}
	openInDaemon := func() bool {
		var open bool
		return r.st.Pool().QueryRow(t.Context(), `select open from root_asks where issue = $1 and ask = $2`, source, ask.ID).Scan(&open) == nil && open
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon to record the source's open question", openInDaemon)
	before := r.d.state().Issues[source]
	planBefore := r.storedPlan(source, before.Generation)
	runs, launches, branches, refs := r.stepStartsOf(source), r.issueLaunches(source), r.branchesOfTasks(), takeoverBranchRefs(r)
	podLaunches, pods := r.podLaunches()
	workerBefore, found, err := r.st.ReadClaim(t.Context(), worker.token)
	if err != nil || !found || workerBefore.Session != worker.session || workerBefore.State != supervise.StateWorking ||
		len(runs) == 0 || len(launches) == 0 || len(pods) == 0 || branches[step.task] != step.branch {
		t.Fatalf("source fixture has no active worker with its run, branch and pod: claim found=%t err=%v, runs=%v launches=%v pods=%v branches=%v", found, err, runs, launches, pods, branches)
	}
	r.notices.mu.Lock()
	directNoticeMark := len(r.notices.accepted)
	r.notices.mu.Unlock()
	oldPrompts := func() int {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		return len(manager.alone) + len(manager.prompts)
	}
	oldPromptMark := oldPrompts()
	terms := takeoverTerms{Issue: source, Tree: destination, Parent: destination, Operation: uuid.NewString()}
	oldGrant := manager.grant()
	status, body := terms.acknowledge(r, oldGrant)
	acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	takeOver(r, terms, taker, &destination)
	if after := r.d.state().Issues[source]; after.Tree != before.Tree || after.Generation != before.Generation || after.Phase != before.Phase {
		t.Fatalf("takeover moved the worker's tree, generation or position: %s/%d/%s -> %s/%d/%s", before.Tree, before.Generation, before.Phase, after.Tree, after.Generation, after.Phase)
	}
	var managedBy, operation string
	if err := r.st.Pool().QueryRow(t.Context(), `select tree, operation::text from issue_managers where issue = $1`, source).
		Scan(&managedBy, &operation); err != nil || managedBy != destination || operation != terms.Operation {
		t.Fatalf("while the original worker is running, %s's manager = %s operation %s (err %v), want %s operation %s",
			source, managedBy, operation, err, destination, terms.Operation)
	}
	workerAfter, found, err := r.st.ReadClaim(t.Context(), worker.token)
	if err != nil || !found || workerAfter.State != supervise.StateWorking || workerAfter.Session != workerBefore.Session ||
		workerAfter.Tree != workerBefore.Tree || workerAfter.Generation != workerBefore.Generation || workerAfter.LastStartRow != workerBefore.LastStartRow ||
		!reflect.DeepEqual(workerAfter.Locator, workerBefore.Locator) {
		t.Fatalf("takeover suspended, restarted or moved the original worker %s (found=%t err=%v, state=%s session=%s tree=%s generation=%d start=%d)",
			worker.token, found, err, workerAfter.State, workerAfter.Session, workerAfter.Tree, workerAfter.Generation, workerAfter.LastStartRow)
	}
	assertTakeoverPlanKept(r, source, planBefore)
	if got := r.stepStartsOf(source); !slices.Equal(got, runs) {
		t.Fatalf("takeover changed the active step attempts: %v -> %v", runs, got)
	}
	if got := r.branchesOfTasks(); !maps.Equal(got, branches) || takeoverBranchRefs(r) != refs {
		t.Fatalf("takeover changed task branches or their heads: %v -> %v", branches, got)
	}
	if got := r.issueLaunches(source); !slices.Equal(got, launches) {
		t.Fatalf("takeover launched a source worker: %v -> %v", launches, got)
	}
	if gotLaunches, gotPods := r.podLaunches(); !reflect.DeepEqual(gotLaunches, podLaunches) || !slices.Equal(gotPods, pods) {
		t.Fatalf("takeover changed pod launches or created a pod: launches %d -> %d, creates %v -> %v", len(podLaunches), len(gotLaunches), pods, gotPods)
	}
	var asks []scratchAsk
	r.person(http.MethodGet, askPath+"?state=all", nil, http.StatusOK, &asks)
	if !openInDaemon() || !slices.ContainsFunc(asks, func(got scratchAsk) bool { return got.ID == ask.ID && got.State == "open" }) {
		t.Fatalf("takeover did not retain the original open question %s: %+v", ask.ID, asks)
	}

	steps["b"] = "implementer:work tester:check acceptance:owner"
	if id := r.documentOf(source, "plan.md", r.planText(tasksPlan{order: []string{"a", "b", "finish"}, needs: map[string][]string{"finish": {"a", "b"}}, steps: steps})); id != artifact {
		t.Fatalf("the edit created another plan %s, want a new version of %s", id, artifact)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the old architect's session and capability to be cleared at settle", func() bool {
		held, found, err := r.st.ReadClaim(t.Context(), manager.token)
		return err == nil && found && held.State == supervise.StateSuspended && held.Session == "" && len(held.CapabilityHash) == 0
	})
	assertOldManagerRefused(r, source, artifact, oldGrant)

	r.workStep(worker, step)
	assertTakeoverJoined(r, source, destination, before.Generation)
	var completedBy string
	if err := r.st.Pool().QueryRow(t.Context(), `select handoff_session from phases where issue = $1 and step_task = $2
		and step_place = $3 and handoff_commit = $4`, source, step.task, step.place, r.lasts[step.task]).Scan(&completedBy); err != nil || completedBy != workerBefore.Session {
		t.Fatalf("the original step's completion belongs to %q, want the original worker session %s: %v", completedBy, workerBefore.Session, err)
	}
	if !openInDaemon() {
		t.Fatalf("the question %s was lost when %s joined %s", ask.ID, source, destination)
	}

	r.on(destination)
	if status, body := r.registerPlanOf(source, artifact, 2); status != http.StatusOK {
		t.Fatalf("new manager's register_plan of version 2 = %d %s, want 200", status, body)
	}
	r.on(source)
	r.ended[worker.token] = true
	r.ended[implementer.token] = true
	r.ended[manager.token] = true
	added, addedStep := r.stepWhere("version 2's added task b", func(s taskStep) bool {
		return s.task == "b" && s.phase == string(phase.Implementing) && s.place == 1
	})
	if added.issue != source || added.tree != destination || addedStep.branch == step.branch {
		t.Fatalf("the added step ran for %s in %s on %s, want %s in %s on a branch separate from %s",
			added.issue, added.tree, addedStep.branch, source, destination, step.branch)
	}
	r.workStep(added, addedStep)
	checker, check := r.stepWhere("version 2's tester of task b", func(s taskStep) bool {
		return s.task == "b" && s.phase == string(phase.Testing) && s.place == 2
	})
	if checker.tree != destination || checker.token != worker.token || checker.session != workerBefore.Session {
		t.Fatalf("task b's tester ran in %s as %s/%s, want %s as %s/%s", checker.tree, checker.token, checker.session,
			destination, worker.token, workerBefore.Session)
	}
	if r.claims[manager.token] != manager {
		t.Fatalf("the source architect was relaunched before task b reached acceptance")
	}
	r.notices.mu.Lock()
	toOldRole := onTopic(r.notices.accepted[directNoticeMark:], roleTopic)
	delete(r.notices.holders, string(manager.token))
	r.notices.mu.Unlock()
	if len(toOldRole) != 0 {
		t.Fatalf("notices after takeover were still delivered to the old architect %s: %+v", manager.session, toOldRole)
	}
	ownerStepMessage := noticeSummary(record.OwnerStepNotice, source)
	// The fake listener learns a new holder from the test, not from the agent's registration.
	r.notices.refuseFirstOf(roleTopic, ownerStepMessage, 100)
	r.workStep(checker, check)

	r.waitPhaseOf(source, phase.Accepting)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "task b's acceptance to start the source architect's claim", func() bool {
		r.attach()
		return r.claims[manager.token] != manager
	})
	replacement := r.claims[manager.token]
	if replacement.session == "" || replacement.session == manager.session || replacement.tree != destination {
		t.Fatalf("task b's acceptance ran as session %q in %s, want a fresh session in %s, not the previous manager %s",
			replacement.session, replacement.tree, destination, manager.session)
	}
	r.notices.holds(string(manager.token), replacement.session)
	r.notices.refuseFirstOf(roleTopic, ownerStepMessage, 0)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "task b's acceptance notice to reach the fresh architect", func() bool {
		var session string
		return r.st.Pool().QueryRow(t.Context(), `select owner_told_session from step_starts
			where issue = $1 and generation = $2 and task = 'b' and kind = 'step' and place = 3 and run = 'open'`,
			source, before.Generation).Scan(&session) == nil && session == replacement.session
	})
	if got := oldPrompts(); got != oldPromptMark {
		t.Fatalf("tasks sent to the old architect session %s after takeover: %d -> %d", manager.session, oldPromptMark, got)
	}
	r.notices.mu.Lock()
	delivered := slices.Clone(r.notices.accepted[directNoticeMark:])
	r.notices.mu.Unlock()
	for _, n := range delivered {
		if strings.HasPrefix(n.Topic, "notifications.agent.") && strings.HasSuffix(n.Topic, "."+manager.session) {
			t.Fatalf("notice after takeover was sent directly to the old architect %s: %+v", manager.session, n)
		}
	}
	awaitAppliedNeedsReview(r, source)
	assertOldManagerRefused(r, source, artifact, oldGrant)
}

func awaitAppliedNeedsReview(r *tasksRig, issue string) {
	r.t.Helper()
	var shown scratchIssue
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "Dispatch to show "+issue+" waiting for sign-off", func() bool {
		return r.personRead("/api/v1/issues/"+issue, &shown) == nil && shown.Status == "needs_review"
	})
	var events []scratchEvent
	r.person(http.MethodGet, "/api/v1/issues/"+issue+"/events?limit=200", nil, http.StatusOK, &events)
	var acceptance scratchEvent
	for _, event := range events {
		if event.Type == "issue.updated" && event.status() == "needs_review" && event.Seq > acceptance.Seq {
			acceptance = event
		}
	}
	if acceptance.ID == 0 {
		r.t.Fatalf("Dispatch shows %s in needs_review but its issue log has no corresponding status event", issue)
	}
	// The issue's last_seq includes events that do not advance the issue mirror.
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the daemon to apply the acceptance status event "+acceptance.factID(), func() bool {
		var applied bool
		return r.st.Pool().QueryRow(r.t.Context(), `select exists(select 1 from processed_events
			where source = 'dispatch' and event_id = $1)`, acceptance.factID()).Scan(&applied) == nil && applied
	})
}

func assertOldManagerRefused(r *tasksRig, issue, artifact, grant string) {
	r.t.Helper()
	before := readTakeoverSnapshot(r, issue)
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant, Issue: issue, ArtifactID: artifact, Version: 2,
	}, false)
	requireTakeoverRefusal(r.t, "old manager's register_plan", status, body, http.StatusForbidden, "GRANT_REVOKED")
	before.unchanged(r, issue)
	status, body = r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{GrantID: grant, Issue: issue, Task: "b"}, false)
	requireTakeoverRefusal(r.t, "old manager's sign_off", status, body, http.StatusForbidden, "GRANT_REVOKED")
	before.unchanged(r, issue)
}

func takeoverBranchRefs(r *tasksRig) string {
	r.t.Helper()
	return r.git.Run(r.repo.Dir(), "git", "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/")
}

func assertTakeoverPlanKept(r *tasksRig, issue string, before *record.StoredPlan) {
	r.t.Helper()
	if before == nil || before.Version.Version != 1 || len(before.Tasks) == 0 {
		r.t.Fatalf("%s had no selected plan v1 before takeover: %+v", issue, before)
	}
	after := r.storedPlan(issue, before.Version.Generation)
	if after == nil || after.Version.ArtifactID != before.Version.ArtifactID || after.Version.Version != before.Version.Version ||
		!reflect.DeepEqual(after.Tasks, before.Tasks) || !reflect.DeepEqual(after.Steps, before.Steps) ||
		!slices.Contains(after.Version.Givers(), before.Version.GivenBy) {
		r.t.Fatalf("takeover changed %s's selected plan, tasks, steps or original giver: %+v -> %+v", issue, before, after)
	}
}
