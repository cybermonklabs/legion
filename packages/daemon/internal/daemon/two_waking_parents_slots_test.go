package daemon

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// TestTwoWakingParentsEachKeepTheirOwnSlot declares a wait for each of two parents in the only two slots,
// then wakes each parent, one after the other, in the session, attempt and launch that declared its wait.
// While both waits stand and after each wake, each parent keeps its own slot row, with no second grant or
// reservation, and an eligible competitor gets no slot.
func TestTwoWakingParentsEachKeepTheirOwnSlot(t *testing.T) {
	t.Parallel()
	r := newTwoWakingParents(t)
	r.declareWaits()
	for i := range r.parents {
		r.wake(i)
	}
	select {
	case duplicate := <-r.sent:
		t.Fatalf("received an extra native wake request: %+v", duplicate)
	default:
	}
}

// TestABacklogStopOfOneWaitingParentGivesOnlyItsSlotToTheCompetitor stops the first of two waiting parents.
// The competitor takes that parent's slot, and the second parent keeps its own row.
func TestABacklogStopOfOneWaitingParentGivesOnlyItsSlotToTheCompetitor(t *testing.T) {
	t.Parallel()
	r := newTwoWakingParents(t)
	r.declareWaits()
	a, b := r.parents[0], r.parents[1]
	aSlot, bSlot := r.original[a.issue], r.original[b.issue]
	setDispatchStatus(t, r.board.base, a.issue, "backlog")
	testwait.Eventually(t, "a genuine stop to free the first parent's slot for the competitor", func() bool {
		got := r.readSlots()
		_, stopped := got[a.issue]
		next, granted := got[r.competitor]
		return !stopped && granted && next.index == aSlot.index && len(got) == 2 && got[b.issue] == bSlot &&
			slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool {
				return call.Spec.Issue == r.competitor && call.Spec.Role == claim.RoleTester
			})
	})
	want := append(slices.Clone(r.wantGrants), r.competitor)
	slices.Sort(want)
	if grants, _ := r.readGrantHistory(); !slices.Equal(grants, want) {
		t.Fatalf("after the stop, committed slots were written for %v, want one each for %v", grants, want)
	}
	t.Logf("stopping %s gave its slot %d to %s and kept %s's row", a.issue, aSlot.index, r.competitor, b.issue)
}

const twoParentsTask = "check"

type waitingParent struct {
	issue, child, reason string
	fixture              *acceptedTaskWaits
	shim                 *shim
	promptID             string
	wait                 report.TaskWait
}

type twoParentSlot struct {
	index    int
	admitted time.Time
	writer   string
	tuple    string
}

// twoWakingParents admits two parents into the only two slots. A separate worker, in a session of its own,
// holds each parent's task. An eligible competitor then stands in the line.
type twoWakingParents struct {
	t            *testing.T
	board        *scratchDispatch
	client       *dispatch.HTTPClient
	project      string
	rt           *fake.Runtime
	mounted      *built
	pool         *store.Pool
	held         *outboxHold
	sent         chan listenerwire.SendRequest
	parents      [2]*waitingParent
	competitor   string
	original     map[string]twoParentSlot
	wantGrants   []string
	reservations int
}

func newTwoWakingParents(t *testing.T) *twoWakingParents {
	t.Helper()
	ctx := t.Context()
	r := &twoWakingParents{t: t, held: &outboxHold{}, sent: make(chan listenerwire.SendRequest, 8)}
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	r.board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return r.board.base })
	cfg.AdmissionCap = 2
	cfg.Gates.Design = config.DesignGateOff.Steps()
	r.project = cfg.Project
	listener := newNoticeListener()
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/send" {
			listener.ServeHTTP(w, req)
			return
		}
		var message listenerwire.SendRequest
		if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(message.Message, "The time of your wait ") {
			select {
			case r.sent <- message:
			default:
				t.Errorf("excess native wait delivery to %s: %s", message.TargetSession, message.Message)
			}
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(r.board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratchProject(t, r.board.base, cfg.Project, "acme/widgets")
	r.client = typedPlanDispatchClient(t, cfg)
	createIssue := func(title, parent string) string {
		t.Helper()
		body := map[string]any{"project": cfg.Project, "title": title, "labels": []string{"legion"}}
		if parent != "" {
			body["parent"] = parent
		}
		var issue scratchIssue
		dispatchCall(t, r.board.base, http.MethodPost, "/api/v1/issues", body, &issue)
		return issue.Key
	}
	selectPlan := func(issue, child string) {
		t.Helper()
		tasks := []dispatch.WorkflowTask{{ID: twoParentsTask, Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)}}
		if child != "" {
			tasks = append(tasks, dispatch.WorkflowTask{ID: "child", ChildIssue: child, Role: "implementer", Type: "implementation",
				Needs: []string{twoParentsTask}, Merges: new(false)})
		}
		if _, err := r.client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
		}); err != nil {
			t.Fatalf("select the task-form plan for %s: %v", issue, err)
		}
	}
	r.parents = [2]*waitingParent{
		{issue: createIssue("Release the archive exporter", ""), reason: "the exporter's check result"},
		{issue: createIssue("Rebuild the billing ledger", ""), reason: "the ledger's check result"},
	}
	children := [2]string{"Document compressed formats", "Migrate invoice tables"}
	for i, p := range r.parents {
		p.child = createIssue(children[i], p.issue)
		selectPlan(p.issue, p.child)
		r.held.hold(p.issue, record.OutboxKindWaitDue)
	}
	r.competitor = createIssue("Tune search weights", "")
	selectPlan(r.competitor, "")

	r.rt, r.mounted = fake.NewRuntime(), &built{}
	r.rt.InPod = true
	o := fakeRuntime(r.rt, r.mounted)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.holdOutbox, o.outboxSweep = r.held.holds, 100*time.Millisecond
	d := startDaemon(t, cfg, o)
	r.pool = observerPool(t, r.mounted.store.Pool())
	recordOutboxWrites(t, r.pool)
	if _, err := r.pool.Exec(ctx, `
		create table native_wait_slot_writes (source_table text not null, issue text not null);
		create function record_native_wait_slot_write() returns trigger language plpgsql as $$
		begin
			insert into native_wait_slot_writes values (tg_table_name, new.issue);
			return null;
		end $$;
		create trigger record_native_wait_slot_write after insert or update on slots
			for each row execute function record_native_wait_slot_write();
		create trigger record_native_wait_slot_reservation after insert on admission_slot_reservations
			for each row execute function record_native_wait_slot_write()`); err != nil {
		t.Fatalf("observe committed slot grants and reservations: %v", err)
	}

	for _, p := range r.parents {
		setDispatchStatus(t, r.board.base, p.issue, "todo")
	}
	for _, p := range r.parents {
		worker, sh, prompt := startWaitingParentWorker(t, r.client, d, r.mounted, r.rt, p.issue, twoParentsTask)
		view := readTypedPlan(t, r.client, p.issue)
		if view.Project != cfg.Project || view.Status != "in_progress" || view.Parent != nil || view.Plan == nil || view.PositionalPlan() ||
			!slices.ContainsFunc(view.Children, func(child dispatch.WorkflowChild) bool { return child.Issue == p.child }) {
			t.Fatalf("%s is not an admitted task-form parent of %s: project %s, status %s, parent %+v, plan %+v, children %+v",
				p.issue, p.child, view.Project, view.Status, view.Parent, view.Plan, view.Children)
		}
		p.fixture = &acceptedTaskWaits{t: t, d: d, client: r.client, pool: r.pool, issue: p.issue, workers: map[string]waitWorker{twoParentsTask: worker}}
		p.shim, p.promptID = sh, prompt.ID
	}
	a, b := r.parents[0], r.parents[1]
	if aHolder, bHolder := a.fixture.workers[twoParentsTask].launch, b.fixture.workers[twoParentsTask].launch; aHolder.Session == bHolder.Session ||
		aHolder.Claim == bHolder.Claim || aHolder.TaskLaunch == bHolder.TaskLaunch {
		t.Fatalf("the two parents' tasks are not held by separate workers: %+v and %+v", aHolder, bHolder)
	}
	r.original = r.readSlots()
	aSlot, hasA := r.original[a.issue]
	bSlot, hasB := r.original[b.issue]
	if len(r.original) != 2 || !hasA || !hasB || aSlot.index == bSlot.index {
		t.Fatalf("the two parents did not acquire separate project slots: %+v", r.original)
	}
	r.wantGrants = []string{a.issue, b.issue}
	slices.Sort(r.wantGrants)
	var grants []string
	grants, r.reservations = r.readGrantHistory()
	if !slices.Equal(grants, r.wantGrants) {
		t.Fatalf("the initial committed slot writes were %v, want one grant each for %v", grants, r.wantGrants)
	}

	setDispatchStatus(t, r.board.base, r.competitor, "todo")
	view := readTypedPlan(t, r.client, r.competitor)
	if view.Status != "todo" || !view.Admission.Eligible || view.Plan == nil || view.PositionalPlan() {
		t.Fatalf("competitor %s did not enter Dispatch's eligible line: status %s, admission %+v, plan %+v", r.competitor, view.Status, view.Admission, view.Plan)
	}
	testwait.Eventually(t, "admission to consume the eligible competitor's revision", func() bool {
		var seen bool
		if err := r.pool.QueryRow(ctx, `select exists (select 1 from issues where key = $1 and project = $2
			and dispatch_status = 'todo' and last_dispatch_seq >= $3)`, r.competitor, cfg.Project, view.Revision).Scan(&seen); err != nil {
			t.Fatal(err)
		}
		return seen
	})
	r.assertRetained("before declaring either wait")
	return r
}

func (r *twoWakingParents) readSlots() map[string]twoParentSlot {
	t := r.t
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select s.issue, s.index, s.admitted_at, s.xmin::text, s.ctid::text
		from slots s join issues i on i.key = s.issue where i.project = $1`, r.project)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := make(map[string]twoParentSlot)
	for rows.Next() {
		var issue string
		var slot twoParentSlot
		if err := rows.Scan(&issue, &slot.index, &slot.admitted, &slot.writer, &slot.tuple); err != nil {
			t.Fatal(err)
		}
		slot.admitted = slot.admitted.UTC()
		got[issue] = slot
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func (r *twoWakingParents) readGrantHistory() ([]string, int) {
	r.t.Helper()
	var grants []string
	var reservations int
	if err := r.pool.QueryRow(r.t.Context(), `select array(select issue from native_wait_slot_writes where source_table = 'slots' order by issue),
		count(*) filter (where source_table = 'admission_slot_reservations') from native_wait_slot_writes`).Scan(&grants, &reservations); err != nil {
		r.t.Fatal(err)
	}
	return grants, reservations
}

func (r *twoWakingParents) assertRetained(when string) {
	t := r.t
	t.Helper()
	if got := r.readSlots(); !maps.Equal(got, r.original) {
		t.Fatalf("native wait changed admission slots %s: got %+v, want original %+v", when, got, r.original)
	}
	if grants, reservations := r.readGrantHistory(); !slices.Equal(grants, r.wantGrants) || reservations != r.reservations {
		t.Fatalf("native wait changed admission slots %s: slot writes %v, reservations %d, want %v and %d", when, grants, reservations, r.wantGrants, r.reservations)
	}
	if slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Issue == r.competitor }) {
		t.Fatalf("competitor %s started before capacity was released %s", r.competitor, when)
	}
}

// declareWaits declares, from each parent's own worker, a wait whose time has already come, and ends that
// worker's turn. Each wait's timer stays held, so both waits stand together.
func (r *twoWakingParents) declareWaits() {
	t := r.t
	t.Helper()
	deadline := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	for _, p := range r.parents {
		p.wait = p.fixture.declare(twoParentsTask, p.reason, deadline)
		p.shim.send(shimwire.AgentEnd{})
		p.shim.send(shimwire.PromptResult{ID: p.promptID, AgentInvoked: true})
	}
	for _, p := range r.parents {
		bound := p.fixture.workers[twoParentsTask].launch
		testwait.Eventually(t, "the original session of "+p.issue+" to wait between turns", func() bool {
			worker, found, err := r.mounted.store.ReadClaim(t.Context(), bound.Claim)
			if err != nil {
				t.Fatal(err)
			}
			return found && worker.Session == bound.Session && worker.Generation == bound.ProcessGeneration && worker.State == supervise.StateIdle
		})
		p.fixture.standing(p.wait)
	}
	select {
	case got := <-r.sent:
		t.Fatalf("wait delivery escaped before either timer was released: %+v", got)
	default:
	}
	r.assertRetained("while both declared waits were current")
	t.Logf("both waits are current before delivery: %s in %s, %s in %s", r.parents[0].wait.ID, r.parents[0].wait.Session, r.parents[1].wait.ID, r.parents[1].wait.Session)
}

// wake releases the timer of parent i's wait and checks that the wake reaches the session, attempt and launch
// that declared it, while every slot row stays as it was.
func (r *twoWakingParents) wake(i int) {
	t := r.t
	t.Helper()
	p := r.parents[i]
	r.held.releaseKind(p.issue, record.OutboxKindWaitDue)
	message := testwait.ReceiveWithin(t, taskCutoverObservation, "the exact native wait delivery for "+p.issue, "both waits were recorded before delivery", r.sent)
	if message.TargetSession != p.wait.Session || !strings.Contains(message.Message, "The time of your wait "+p.wait.ID+" came.") ||
		!strings.Contains(message.Message, p.reason) || message.Handoff == nil || *message.Handoff || message.IdempotencyKey == "" {
		t.Fatalf("wake request for %s was %+v, want wait %s delivered directly to %s", p.issue, message, p.wait.ID, p.wait.Session)
	}
	p.fixture.ended(p.wait, "deadline")
	p.fixture.timerFinished(p.wait)
	if i == 0 {
		r.parents[1].fixture.standing(r.parents[1].wait)
	}
	bound := p.fixture.workers[twoParentsTask].launch
	view := readTypedPlan(t, r.client, p.issue)
	var attempts []dispatch.WorkflowAttempt
	for _, attempt := range view.Attempts {
		if attempt.TaskKey == bound.Task {
			attempts = append(attempts, attempt)
		}
	}
	if len(attempts) != 1 || attempts[0].ID != bound.Attempt || !attempts[0].Current || len(attempts[0].Launches) != 1 {
		t.Fatalf("wake replaced the native task attempt or launch for %s: %+v, want attempt %s launch %d", p.issue, attempts, bound.Attempt, bound.Launch)
	}
	launch := attempts[0].Launches[0]
	if launch.Number != bound.Launch || launch.Session != bound.Session || launch.Retired {
		t.Fatalf("wake changed the bound launch for %s: %+v, want launch %d in %s", p.issue, launch, bound.Launch, bound.Session)
	}
	stillHeld, err := store.TaskDeliveryHeld(t.Context(), r.mounted.store.Pool(), bound.TaskLaunch, bound.TaskLaunchProof,
		bound.Claim, bound.ProcessGeneration, bound.Session)
	if err != nil || !stillHeld {
		t.Fatalf("the original native launch lost its live session after waking %s: held %t, error %v", p.issue, stillHeld, err)
	}
	r.assertRetained("after waking " + p.issue)
	t.Logf("delivered wait %s to %s in original slot %d of %s", p.wait.ID, message.TargetSession, r.original[p.issue].index, p.issue)
}

func startWaitingParentWorker(t *testing.T, client *dispatch.HTTPClient, d *daemon, mounted *built, rt *fake.Runtime, issue, id string) (waitWorker, *shim, shimwire.Prompt) {
	t.Helper()
	ctx := t.Context()
	var saved store.SavedTaskLaunch
	testwait.Eventually(t, "a real launch for task "+id+" of "+issue, func() bool {
		slot := typedPlanSlot(t, readTypedPlan(t, client, issue), id)
		if slot.Attempt == "" {
			return false
		}
		launch, found, err := mounted.store.LatestTaskLaunch(ctx, issue, slot.Key, slot.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		if !found || launch.ProcessGeneration == 0 {
			return false
		}
		saved = launch
		return slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == launch.Claim })
	})
	launch := lastLaunch(t, rt, saved.Claim)
	sh := dialShim(t, mounted.address, launch.BootToken)
	session, secret := registerLaunch(t, d, launch)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: saved.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
	}, false)
	if status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s", saved.Claim, status, body)
	}
	prompt := sh.prompt()
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	testwait.Eventually(t, "the original claim and task launch to bind "+session, func() bool {
		worker, found, err := mounted.store.ReadClaim(ctx, saved.Claim)
		if err != nil {
			t.Fatal(err)
		}
		if !found || worker.State != supervise.StateWorking || worker.Session != session {
			return false
		}
		bound, found, err := mounted.store.LatestTaskLaunch(ctx, issue, saved.Task, saved.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		if !found || bound.Session != session || bound.BindingID != saved.BindingID || bound.Launch != saved.Launch || bound.EndedAt != nil {
			return false
		}
		saved = bound
		return true
	})
	return waitWorker{launch: saved, request: api.WaitRequest{ClaimToken: saved.Claim, SessionID: session, Secret: secret}}, sh, prompt
}
