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

func TestTwoNativeWaitingParentsKeepTheirAdmissionSlots(t *testing.T) {
	ctx := t.Context()
	const taskID = "check"
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.AdmissionCap = 2
	cfg.Gates.Design = config.DesignGateOff.Steps()
	listener := newNoticeListener()
	sent := make(chan listenerwire.SendRequest, 8)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			listener.ServeHTTP(w, r)
			return
		}
		var message listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(message.Message, "The time of your wait ") {
			select {
			case sent <- message:
			default:
				t.Errorf("excess native wait delivery to %s: %s", message.TargetSession, message.Message)
			}
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratchProject(t, board.base, cfg.Project, "acme/widgets")
	client := typedPlanDispatchClient(t, cfg)
	createIssue := func(title, parent string) string {
		t.Helper()
		body := map[string]any{"project": cfg.Project, "title": title}
		if parent != "" {
			body["parent"] = parent
		}
		var issue scratchIssue
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", body, &issue)
		return issue.Key
	}
	activate := func(issue string) {
		t.Helper()
		dispatchCall(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"status": "todo", "labels": []string{"legion"}}, nil)
	}
	selectPlan := func(issue, child string) {
		t.Helper()
		tasks := []dispatch.WorkflowTask{{ID: taskID, Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)}}
		if child != "" {
			tasks = append(tasks, dispatch.WorkflowTask{ID: "child", ChildIssue: child, Role: "implementer", Type: "implementation",
				Needs: []string{taskID}, Merges: new(false)})
		}
		if _, err := client.PutTaskPlan(ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
		}); err != nil {
			t.Fatalf("select the task-form plan for %s: %v", issue, err)
		}
	}
	type parent struct {
		issue, child, childTitle, reason string
		fixture                          *acceptedTaskWaits
		shim                             *shim
		promptID                         string
		wait                             report.TaskWait
	}
	parents := [2]parent{
		{issue: createIssue("First parent holding its own slot", ""), childTitle: "Check the worker transition", reason: "the first parent's check result"},
		{issue: createIssue("Second parent holding its own slot", ""), childTitle: "Audit repository readiness", reason: "the second parent's check result"},
	}
	var held outboxHold
	for i := range parents {
		p := &parents[i]
		p.child = createIssue(p.childTitle, p.issue)
		selectPlan(p.issue, p.child)
		held.hold(p.issue, record.OutboxKindWaitDue)
	}
	competitor := createIssue("An eligible competitor for either slot", "")
	selectPlan(competitor, "")

	rt, mounted := fake.NewRuntime(), &built{}
	rt.InPod = true
	o := fakeRuntime(rt, mounted)
	o.githubAPI, o.workflowTokens = github, &workflowTokenRecorder{}
	o.holdOutbox, o.outboxSweep = held.holds, 100*time.Millisecond
	d := startDaemon(t, cfg, o)
	pool := observerPool(t, mounted.store.Pool())
	recordOutboxWrites(t, pool)
	if _, err := pool.Exec(ctx, `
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
	type slotRow struct {
		index    int
		admitted time.Time
		writer   string
		tuple    string
	}
	readSlots := func() map[string]slotRow {
		t.Helper()
		rows, err := pool.Query(ctx, `select s.issue, s.index, s.admitted_at, s.xmin::text, s.ctid::text
			from slots s join issues i on i.key = s.issue where i.project = $1`, cfg.Project)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := make(map[string]slotRow)
		for rows.Next() {
			var issue string
			var slot slotRow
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
	readGrantHistory := func() ([]string, int) {
		t.Helper()
		var grants []string
		var reservations int
		if err := pool.QueryRow(ctx, `select array(select issue from native_wait_slot_writes where source_table = 'slots' order by issue),
			count(*) filter (where source_table = 'admission_slot_reservations') from native_wait_slot_writes`).Scan(&grants, &reservations); err != nil {
			t.Fatal(err)
		}
		return grants, reservations
	}

	for i := range parents {
		p := &parents[i]
		activate(p.issue)
		worker, sh, prompt := startNativeTaskWaitWorker(t, client, d, mounted, rt, p.issue, taskID)
		view := readTypedPlan(t, client, p.issue)
		if view.Project != cfg.Project || view.Status != "in_progress" || view.Parent != nil || view.Plan == nil || view.PositionalPlan() ||
			!slices.ContainsFunc(view.Children, func(child dispatch.WorkflowChild) bool { return child.Issue == p.child }) {
			t.Fatalf("%s is not an admitted task-form parent of %s: project %s, status %s, parent %+v, plan %+v, children %+v",
				p.issue, p.child, view.Project, view.Status, view.Parent, view.Plan, view.Children)
		}
		p.fixture = &acceptedTaskWaits{t: t, d: d, client: client, pool: pool, issue: p.issue, workers: map[string]waitWorker{taskID: worker}}
		p.shim, p.promptID = sh, prompt.ID
	}
	a, b := parents[0], parents[1]
	if a.fixture.workers[taskID].launch.Session == b.fixture.workers[taskID].launch.Session {
		t.Fatal("both native task launches have the same bound session")
	}
	original := readSlots()
	aSlot, hasA := original[a.issue]
	bSlot, hasB := original[b.issue]
	if len(original) != 2 || !hasA || !hasB || aSlot.index == bSlot.index {
		t.Fatalf("the two parents did not acquire separate project slots: %+v", original)
	}
	wantGrants := []string{a.issue, b.issue}
	slices.Sort(wantGrants)
	grants, originalReservations := readGrantHistory()
	if !slices.Equal(grants, wantGrants) {
		t.Fatalf("the initial committed slot writes were %v, want one grant each for %v", grants, wantGrants)
	}
	t.Logf("initial admission slots: %+v", original)

	activate(competitor)
	view := readTypedPlan(t, client, competitor)
	if view.Status != "todo" || !view.Admission.Eligible || view.Plan == nil || view.PositionalPlan() {
		t.Fatalf("competitor %s did not enter Dispatch's eligible line: status %s, admission %+v, plan %+v", competitor, view.Status, view.Admission, view.Plan)
	}
	testwait.Eventually(t, "admission to consume the eligible competitor's revision", func() bool {
		var seen bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from issues where key = $1 and project = $2
			and dispatch_status = 'todo' and last_dispatch_seq >= $3)`, competitor, cfg.Project, view.Revision).Scan(&seen); err != nil {
			t.Fatal(err)
		}
		return seen
	})
	assertRetained := func(when string) {
		t.Helper()
		if got := readSlots(); !maps.Equal(got, original) {
			t.Fatalf("native wait changed admission slots %s: got %+v, want original %+v", when, got, original)
		}
		if grants, reservations := readGrantHistory(); !slices.Equal(grants, wantGrants) || reservations != originalReservations {
			t.Fatalf("native wait changed admission slots %s: slot writes %v, reservations %d, want %v and %d", when, grants, reservations, wantGrants, originalReservations)
		}
		if slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Issue == competitor }) {
			t.Fatalf("competitor %s started before capacity was released %s", competitor, when)
		}
	}
	assertRetained("before declaring either wait")

	deadline := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	for i := range parents {
		p := &parents[i]
		p.wait = p.fixture.declare(taskID, p.reason, deadline)
		p.shim.send(shimwire.AgentEnd{})
		p.shim.send(shimwire.PromptResult{ID: p.promptID, AgentInvoked: true})
	}
	for _, p := range parents {
		bound := p.fixture.workers[taskID].launch
		testwait.Eventually(t, "the original session of "+p.issue+" to wait between turns", func() bool {
			worker, found, err := mounted.store.ReadClaim(ctx, bound.Claim)
			if err != nil {
				t.Fatal(err)
			}
			return found && worker.Session == bound.Session && worker.Generation == bound.ProcessGeneration && worker.State == supervise.StateIdle
		})
		p.fixture.standing(p.wait)
	}
	select {
	case got := <-sent:
		t.Fatalf("wait delivery escaped before either timer was released: %+v", got)
	default:
	}
	assertRetained("while both declared waits were current")
	t.Logf("both waits are current before delivery: %s in %s, %s in %s", parents[0].wait.ID, parents[0].wait.Session, parents[1].wait.ID, parents[1].wait.Session)

	for i, p := range parents {
		held.releaseKind(p.issue, record.OutboxKindWaitDue)
		message := testwait.ReceiveWithin(t, taskCutoverObservation, "the exact native wait delivery for "+p.issue, "both waits were recorded before delivery", sent)
		if message.TargetSession != p.wait.Session || !strings.Contains(message.Message, "The time of your wait "+p.wait.ID+" came.") ||
			!strings.Contains(message.Message, p.reason) || message.Handoff == nil || *message.Handoff || message.IdempotencyKey == "" {
			t.Fatalf("wake request for %s was %+v, want wait %s delivered directly to %s", p.issue, message, p.wait.ID, p.wait.Session)
		}
		p.fixture.ended(p.wait, "deadline")
		p.fixture.timerFinished(p.wait)
		if i == 0 {
			parents[1].fixture.standing(parents[1].wait)
		}
		bound := p.fixture.workers[taskID].launch
		view := readTypedPlan(t, client, p.issue)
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
		stillHeld, err := store.TaskDeliveryHeld(ctx, mounted.store.Pool(), bound.TaskLaunch, bound.TaskLaunchProof,
			bound.Claim, bound.ProcessGeneration, bound.Session)
		if err != nil || !stillHeld {
			t.Fatalf("the original native launch lost its live session after waking %s: held %t, error %v", p.issue, stillHeld, err)
		}
		p.shim.send(shimwire.AgentStart{})
		testwait.Eventually(t, "the same tester session to start its next turn for "+p.issue, func() bool {
			worker, found, err := mounted.store.ReadClaim(ctx, bound.Claim)
			if err != nil {
				t.Fatal(err)
			}
			return found && worker.Session == bound.Session && worker.Generation == bound.ProcessGeneration && worker.State == supervise.StateWorking
		})
		p.shim.send(shimwire.AgentEnd{})
		assertRetained("after waking " + p.issue)
		t.Logf("delivered wait %s to %s in original slot %d of %s", p.wait.ID, message.TargetSession, original[p.issue].index, p.issue)
	}
	select {
	case duplicate := <-sent:
		t.Fatalf("received an extra native wake request: %+v", duplicate)
	default:
	}

	assertRetained("immediately before the explicit stop")
	setDispatchStatus(t, board.base, a.issue, "backlog")
	testwait.Eventually(t, "a genuine stop to free the first parent's slot for the competitor", func() bool {
		got := readSlots()
		_, stopped := got[a.issue]
		next, granted := got[competitor]
		return !stopped && granted && next.index == aSlot.index && len(got) == 2 && got[b.issue] == bSlot &&
			slices.ContainsFunc(rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Issue == competitor && call.Spec.Role == claim.RoleTester })
	})
	wantGrants = append(wantGrants, competitor)
	slices.Sort(wantGrants)
	if grants, _ := readGrantHistory(); !slices.Equal(grants, wantGrants) {
		t.Fatalf("after the stop, committed slots were written for %v, want one each for %v", grants, wantGrants)
	}
	t.Logf("stopping %s gave its slot %d to %s and kept %s's row", a.issue, aSlot.index, competitor, b.issue)
}

func startNativeTaskWaitWorker(t *testing.T, client *dispatch.HTTPClient, d *daemon, mounted *built, rt *fake.Runtime, issue, id string) (waitWorker, *shim, shimwire.Prompt) {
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
