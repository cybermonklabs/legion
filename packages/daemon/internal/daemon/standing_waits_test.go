package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	standingRetainedID = "retained-a"
	dispatchReader     = "Dispatch's task workflow read"
)

type standingWaitsRig struct {
	*acceptedTaskWaits
	cfg      config.Config
	o        overrides
	rt       *fake.Runtime
	mounted  *built
	clock    *hourClock
	board    *scratchDispatch
	boardDB  *store.Pool
	apply    func(context.Context, string, string, intake.Fact) (intake.Result, error)
	legion   string
	earlier  strings.Builder
	receipt  string
	expected map[string]heldWait
	missing  bool
}

type heldWait struct {
	id, place, claim, session, reason string
	declared, deadline                time.Time
	native                            bool
}

type shownWait struct {
	id, place, holder, reason string
	declared, deadline        time.Time
	seconds                   bool
}

func newStandingWaitsRig(t *testing.T, ids ...string) *standingWaitsRig {
	t.Helper()
	ctx := t.Context()
	clock := new(hourClock)
	natsURL := testnats.URL(t)
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: github})
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return board.base })
	cfg.Gates.Design = config.DesignGateOff.Steps()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	w := &acceptedTaskWaits{t: t, project: project, listener: newNoticeListener(), now: clock.Now, sent: make(chan acceptedWaitDelivery, 8),
		workers: make(map[string]waitWorker)}
	envoy := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			w.listener.ServeHTTP(rw, r)
			return
		}
		var message listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(message.Message, "The time of your wait ") {
			w.sent <- acceptedWaitDelivery{request: message, at: clock.Now()}
		}
		_, _ = io.WriteString(rw, `{}`)
	}))
	t.Cleanup(envoy.Close)
	cfg.EnvoyURL = envoy.URL
	scratchProject(t, board.base, cfg.Project, "acme/widgets")
	var issue scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": cfg.Project, "title": "Checks that wait side by side", "labels": []string{"legion"}}, &issue)
	w.issue, w.dispatchDB = issue.Key, board.database
	w.held.hold(w.issue, record.OutboxKindWaitDue)
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	w.client = daemonDispatchClient(cfg, transport, "")
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var tasks []dispatch.WorkflowTask
	for _, id := range ids {
		tasks = append(tasks, dispatch.WorkflowTask{ID: id, Role: "tester", Type: "testing", Agent: "tester-" + id, Needs: []string{}, Merges: new(false)})
	}
	if _, err := w.client.PutTaskPlan(ctx, w.issue, workflow.PlanID(w.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		t.Fatalf("select the typed plan for %s: %v", w.issue, err)
	}
	r := &standingWaitsRig{acceptedTaskWaits: w, cfg: cfg, rt: fake.NewRuntime(), mounted: &built{}, clock: clock, board: board,
		expected: make(map[string]heldWait)}
	r.rt.InPod = true
	r.o = fakeRuntime(r.rt, r.mounted)
	r.o.githubAPI, r.o.workflowTokens = github, &workflowTokenRecorder{}
	r.o.holdOutbox, r.o.outboxSweep, r.o.outboxNow = w.held.holds, 100*time.Millisecond, clock.Now
	r.o.supervising = func(_ *supervisor, facts func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.apply = facts
	}
	w.d = startDaemon(t, cfg, r.o)
	w.pool = openGuardedPool(t, cfg.PostgresDSN)
	r.boardDB = openGuardedPool(t, board.database)
	recordOutboxWrites(t, w.pool)
	setDispatchStatus(t, board.base, w.issue, "todo")
	for _, id := range ids {
		var saved store.SavedTaskLaunch
		testwait.Eventually(t, "a live process for task "+id, func() bool {
			snapshot, err := w.client.WorkflowSnapshot(ctx, w.issue)
			if err != nil {
				t.Fatal(err)
			}
			for _, slot := range snapshot.Tasks {
				if slot.ID != id || slot.Attempt == "" {
					continue
				}
				launch, found, err := r.mounted.store.LatestTaskLaunch(ctx, w.issue, slot.Key, slot.Attempt)
				if err != nil {
					t.Fatal(err)
				}
				if found && launch.ProcessGeneration != 0 && slices.ContainsFunc(r.rt.CallsOf("Spawn"), func(call fake.Call) bool { return call.Spec.Claim == launch.Claim }) {
					saved = launch
					return true
				}
			}
			return false
		})
		launch := lastLaunch(t, r.rt, saved.Claim)
		sh := dialShim(t, r.mounted.address, launch.BootToken)
		session, secret := registerLaunch(t, w.d, launch)
		if status, body := w.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: saved.Claim, SessionID: session, Secret: secret, Generation: launch.Generation,
		}, false); status != http.StatusNoContent {
			t.Fatalf("ready %s = %d %s", saved.Claim, status, body)
		}
		prompt := sh.prompt()
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
		testwait.Eventually(t, "the working claim of task "+id, func() bool {
			worker, found, err := r.mounted.store.ReadClaim(ctx, saved.Claim)
			if err != nil {
				t.Fatal(err)
			}
			return found && worker.State == supervise.StateWorking
		})
		saved.Session = session
		w.workers[id] = waitWorker{launch: saved, request: api.WaitRequest{ClaimToken: saved.Claim, SessionID: session, Secret: secret}}
	}
	r.legion = buildLegion(t)
	return r
}

func (r *standingWaitsRig) restart() {
	r.t.Helper()
	r.d.stop()
	r.earlier.WriteString(r.d.logs.String())
	rebindHeldPorts(r.t, &r.cfg)
	r.d = startDaemon(r.t, r.cfg, r.o)
}

func (r *standingWaitsRig) operatorGet(path string, contract int) []byte {
	r.t.Helper()
	request, err := http.NewRequestWithContext(r.t.Context(), http.MethodGet, r.d.base+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	if contract != 0 {
		request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	}
	response, err := r.d.client.Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		r.t.Fatalf("GET %s as contract %d = %d %s (%v)", path, contract, response.StatusCode, body, err)
	}
	return body
}

func (r *standingWaitsRig) state(args ...string) string {
	r.t.Helper()
	ran := legionRun(r.legion, slices.Concat([]string{"state", "--operator-token-file", r.cfg.OperatorTokenFile,
		"--port", strconv.Itoa(r.cfg.Port)}, args)...)
	if ran.err != nil || ran.code != 0 {
		r.t.Fatalf("legion state %v exited %d (%v): %s", args, ran.code, ran.err, ran.stderr)
	}
	return ran.stdout
}

func (r *standingWaitsRig) declareNative(worker, reason string, deadline time.Time) heldWait {
	t := r.t
	t.Helper()
	holder := r.workers[worker]
	req := holder.request
	req.WaitingOn, req.WakeAt = reason, deadline.Format(time.RFC3339Nano)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", req, false)
	var response api.WaitResponse
	if err := json.Unmarshal(body, &response); err != nil || status != http.StatusOK || response.Wait == nil {
		t.Fatalf("the declaration of %s's wait = %d %s (%v)", worker, status, body, err)
	}
	view := response.Wait
	if view.Kind != "task" || view.Issue != r.issue || view.Claim != holder.launch.Claim || view.Task != holder.launch.Task ||
		view.TaskAttempt != holder.launch.Attempt || view.TaskLaunch != holder.launch.Launch || view.WaitingOn != reason || !view.WakeAt.Equal(deadline) {
		t.Fatalf("the declaration answer of %s's wait is %+v, want its own launch %+v, reason and deadline %s", worker, view, holder.launch.TaskLaunch, deadline)
	}
	wait := heldWait{id: view.ID, place: fmt.Sprintf("%s attempt %s launch %d", view.Task, view.TaskAttempt, view.TaskLaunch),
		claim: string(view.Claim), session: req.SessionID, reason: reason, declared: view.DeclaredAt, deadline: deadline, native: true}
	r.expected[wait.id] = wait
	return wait
}

func (r *standingWaitsRig) declareRetained(worker, reason string) heldWait {
	t := r.t
	t.Helper()
	ctx := t.Context()
	var generation uint64
	if err := r.pool.QueryRow(ctx, `select generation from issues where key = $1`, r.issue).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	holder := r.workers[worker].request
	holder.WaitingOn = reason
	declareRetainedWait(t, r.mounted.store.Pool(), r.apply, r.issue, generation, holder)
	if err := store.TransactScoped(ctx, r.mounted.store.Pool(), "stage the retained wait's import", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
			select s.issue, $2, gen_random_uuid(), s.generation, '[]'::jsonb,
			       jsonb_build_object('runs', jsonb_build_array(to_jsonb(s))), '{}'::jsonb, now()
			from step_starts s
			where s.issue = $1 and s.claim = $3 and s.declared_wait->>'id' = $4 and not (s.declared_wait ? 'endedAt')`,
			r.issue, r.cfg.Project, holder.ClaimToken, standingRetainedID)
		if err == nil && tag.RowsAffected() != 1 {
			return errors.New("the retained wait was not standing when its import was staged")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.receipt = r.importReceipt()
	stored := r.storedRetained()
	if stored == nil || stored.EndedAt != nil || stored.Session != holder.SessionID || stored.WaitingOn != reason {
		t.Fatalf("the stored retained wait is %+v, want the standing declaration of %s", stored, holder.SessionID)
	}
	wait := heldWait{id: standingRetainedID, place: "a step 1 attempt 1", claim: string(holder.ClaimToken), session: holder.SessionID,
		reason: reason, declared: stored.DeclaredAt, deadline: stored.WakeAt}
	r.expected[wait.id] = wait
	return wait
}

func (r *standingWaitsRig) importReceipt() string {
	r.t.Helper()
	var receipt string
	if err := r.pool.QueryRow(r.t.Context(), `select to_jsonb(i)::text from task_workflow_imports i where issue = $1`, r.issue).Scan(&receipt); err != nil {
		r.t.Fatalf("read the import receipt of %s: %v", r.issue, err)
	}
	return receipt
}

func (r *standingWaitsRig) storedRetained() *record.RunWait {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select declared_wait from step_starts where issue = $1 and declared_wait is not null`, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[record.RunWait])
	if err != nil {
		r.t.Fatal(err)
	}
	if len(stored) > 1 {
		r.t.Fatalf("the daemon stores %d run declarations for %s, want the one retained wait: %+v", len(stored), r.issue, stored)
	}
	if len(stored) == 0 {
		return nil
	}
	return &stored[0]
}

type storedTaskWait struct {
	id, attempt, session, reason, endReason string
	launch                                  uint64
	wakeAt, declaredAt                      time.Time
	endedAt                                 *time.Time
}

func (r *standingWaitsRig) storedNative() map[string]storedTaskWait {
	r.t.Helper()
	rows, err := r.boardDB.Query(r.t.Context(), `select id::text, attempt::text, launch, session, waiting_on, wake_at, declared_at, ended_at,
		coalesce(end_reason, '') from workflow_task_waits where issue_key = $1`, r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	stored := make(map[string]storedTaskWait)
	for rows.Next() {
		var w storedTaskWait
		if err := rows.Scan(&w.id, &w.attempt, &w.launch, &w.session, &w.reason, &w.wakeAt, &w.declaredAt, &w.endedAt, &w.endReason); err != nil {
			r.t.Fatal(err)
		}
		stored[w.id] = w
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return stored
}

func (r *standingWaitsRig) dispatchWaits() []report.TaskWait {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.t.Context(), r.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	return snapshot.TaskWaits()
}

func shownOfView(view *api.WaitView) shownWait {
	place := fmt.Sprintf("%s %s %d attempt %d", view.Task, view.Kind, view.Position, view.Attempt)
	if view.Kind == "task" {
		place = fmt.Sprintf("%s attempt %s launch %d", view.Task, view.TaskAttempt, view.TaskLaunch)
	}
	return shownWait{id: view.ID, place: place, holder: string(view.Claim), reason: view.WaitingOn, declared: view.DeclaredAt, deadline: view.WakeAt}
}

var stateWaitLine = regexp.MustCompile(`^wait (\S+): (\S+) task (\S+) (.+), claim (\S+); declared (\S+); wake (\S+); (.*)$`)

func (r *standingWaitsRig) readers() ([]string, map[string][]shownWait) {
	t := r.t
	t.Helper()
	shown := make(map[string][]shownWait)
	for _, wait := range r.dispatchWaits() {
		if wait.Current {
			shown[dispatchReader] = append(shown[dispatchReader], shownWait{id: wait.ID,
				place: fmt.Sprintf("%s attempt %s launch %d", wait.Task, wait.Attempt, wait.Launch), holder: wait.Session,
				reason: wait.WaitingOn, declared: wait.DeclaredAt, deadline: wait.WakeAt})
		}
	}
	var recorded struct {
		Key   string          `json:"key"`
		Waits []*api.WaitView `json:"waits"`
	}
	if err := json.Unmarshal(r.operatorGet("/legion/v1/issues/"+r.issue+"/record", 0), &recorded); err != nil || recorded.Key != r.issue {
		t.Fatalf("read_record of %s answered %+v (%v)", r.issue, recorded, err)
	}
	for _, view := range recorded.Waits {
		shown["read_record"] = append(shown["read_record"], shownOfView(view))
	}
	var state api.State
	if err := json.Unmarshal([]byte(r.state("--json")), &state); err != nil {
		t.Fatalf("decode legion state --json: %v", err)
	}
	for _, view := range state.Issues[r.issue].Waits {
		shown["legion state --json"] = append(shown["legion state --json"], shownOfView(view))
	}
	plain := r.state()
	for line := range strings.Lines(plain) {
		match := stateWaitLine.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if match == nil || match[2] != r.issue {
			continue
		}
		declared, errDeclared := time.Parse(time.RFC3339Nano, match[6])
		deadline, errDeadline := time.Parse(time.RFC3339Nano, match[7])
		if errDeclared != nil || errDeadline != nil {
			t.Fatalf("legion state prints the times of wait %s unreadably: %q", match[1], line)
		}
		shown["legion state"] = append(shown["legion state"], shownWait{id: match[1], place: match[3] + " " + match[4], holder: match[5],
			reason: match[8], declared: declared, deadline: deadline})
	}
	r.missing = strings.Contains(plain, "task waits unavailable: "+r.issue+"\n") || state.Issues[r.issue].TaskWaitsUnavailable
	return []string{dispatchReader, "read_record", "legion state --json", "legion state"}, shown
}

func (r *standingWaitsRig) covers(reader string, wait heldWait) bool {
	return wait.native || reader != dispatchReader
}

func (r *standingWaitsRig) requireReads(stage string, standing ...heldWait) map[string][]shownWait {
	t := r.t
	t.Helper()
	order, shown := r.readers()
	for _, reader := range order {
		var got []shownWait
		for _, wait := range shown[reader] {
			if expected, known := r.expected[wait.id]; !known || r.covers(reader, expected) {
				got = append(got, wait)
			}
		}
		var want []heldWait
		for _, wait := range standing {
			if r.covers(reader, wait) {
				want = append(want, wait)
			}
		}
		requireShownWaits(t, stage, reader, got, want)
	}
	if r.missing {
		t.Fatalf("%s: legion state says the task waits of %s are unavailable", stage, r.issue)
	}
	return shown
}

func requireShownWaits(t *testing.T, stage, reader string, got []shownWait, want []heldWait) {
	t.Helper()
	seen := make(map[string]bool)
	for _, wait := range got {
		if seen[wait.id] {
			t.Fatalf("%s: %s shows wait %s more than once: %+v", stage, reader, wait.id, got)
		}
		seen[wait.id] = true
		if !slices.ContainsFunc(want, func(w heldWait) bool { return w.id == wait.id }) {
			t.Fatalf("%s: %s shows wait %s as current, but it does not stand now; standing: %v", stage, reader, wait.id, heldWaitIDs(want))
		}
	}
	for _, want := range want {
		i := slices.IndexFunc(got, func(w shownWait) bool { return w.id == want.id })
		if i < 0 {
			t.Fatalf("%s: %s leaves out the standing wait %s; it shows %+v", stage, reader, want.id, got)
		}
		wait := got[i]
		holder := want.claim
		if reader == dispatchReader {
			holder = want.session
		}
		if wait.holder != holder {
			t.Fatalf("%s: %s gives wait %s to holder %s, want its own holder %s", stage, reader, want.id, wait.holder, holder)
		}
		if wait.place != want.place {
			t.Fatalf("%s: %s puts wait %s on %q, want the declaring %q", stage, reader, want.id, wait.place, want.place)
		}
		if !sameShownTime(wait.declared, want.declared, wait.seconds) {
			t.Fatalf("%s: %s dates the declaration of wait %s at %s, want the recorded %s", stage, reader, want.id,
				wait.declared.Format(time.RFC3339Nano), want.declared.Format(time.RFC3339Nano))
		}
		if wait.reason != want.reason {
			t.Fatalf("%s: %s gives wait %s the reason %q, want %q", stage, reader, want.id, wait.reason, want.reason)
		}
		if !sameShownTime(wait.deadline, want.deadline, wait.seconds) {
			t.Fatalf("%s: %s gives wait %s the deadline %s, want %s", stage, reader, want.id,
				wait.deadline.Format(time.RFC3339Nano), want.deadline.Format(time.RFC3339Nano))
		}
	}
}

func sameShownTime(got, want time.Time, seconds bool) bool {
	if seconds {
		return got.Equal(want.Truncate(time.Second))
	}
	return got.Equal(want)
}

func heldWaitIDs(waits []heldWait) []string {
	var ids []string
	for _, wait := range waits {
		ids = append(ids, wait.id)
	}
	return ids
}

func (r *standingWaitsRig) requireStored(stage string, ended map[string]report.WaitEndReason) {
	t := r.t
	t.Helper()
	stored := r.storedNative()
	natives := 0
	for _, want := range r.expected {
		if !want.native {
			continue
		}
		natives++
		got, found := stored[want.id]
		if !found || got.session != want.session || fmt.Sprintf("%s attempt %s launch %d", strings.SplitN(want.place, " ", 2)[0], got.attempt, got.launch) != want.place ||
			got.reason != want.reason || !got.wakeAt.Equal(want.deadline) || !got.declaredAt.Equal(want.declared) {
			t.Fatalf("%s: Dispatch stores wait %s as %+v, want the declaration %+v", stage, want.id, got, want)
		}
		if reason, over := ended[want.id]; over != (got.endedAt != nil) || string(reason) != got.endReason {
			t.Fatalf("%s: Dispatch stores the end of wait %s as %v %q, want ended %t %q", stage, want.id, got.endedAt, got.endReason, over, reason)
		}
	}
	if len(stored) != natives {
		t.Fatalf("%s: Dispatch stores %d task waits for %s, want the %d declared ones: %+v", stage, len(stored), r.issue, natives, stored)
	}
	retained := r.storedRetained()
	want := r.expected[standingRetainedID]
	if retained == nil || retained.ID != want.id || retained.Session != want.session || retained.WaitingOn != want.reason ||
		!retained.DeclaredAt.Equal(want.declared) || !retained.WakeAt.Equal(want.deadline) {
		t.Fatalf("%s: the daemon stores the retained declaration as %+v, want %+v", stage, retained, want)
	}
	if _, over := ended[want.id]; over != (retained.EndedAt != nil) {
		t.Fatalf("%s: the daemon stores the end of the retained wait as %v, want ended %t", stage, retained.EndedAt, over)
	}
	if receipt := r.importReceipt(); receipt != r.receipt {
		t.Fatalf("%s: the import receipt of %s changed from %s to %s", stage, r.issue, r.receipt, receipt)
	}
}

func (r *standingWaitsRig) requireOlderCaller(stage string, standing ...heldWait) {
	t := r.t
	t.Helper()
	older, ok := api.ContractNumber(20261209015059)
	if !ok {
		t.Fatal("the contract that added run waits has no number")
	}
	older--
	for _, path := range []string{"/legion/v1/issues/" + r.issue + "/record", "/legion/v1/state"} {
		current, past := r.operatorGet(path, 0), r.operatorGet(path, older)
		currentIssue, pastIssue := issueKeysOf(t, path, current, r.issue), issueKeysOf(t, path, past, r.issue)
		for key := range pastIssue {
			if key == "waits" || !currentIssue[key] {
				t.Fatalf("%s: %s answers a caller on contract %d with the key %q, which that contract does not know", stage, path, older, key)
			}
		}
		for _, wait := range standing {
			if strings.Contains(string(past), `"`+wait.id+`"`) {
				t.Fatalf("%s: %s tells a caller on contract %d about wait %s, which that contract cannot read", stage, path, older, wait.id)
			}
		}
	}
	beforeNative, ok := api.ContractNumber(20270102025230)
	if !ok {
		t.Fatal("the contract that added task waits to the daemon's reads has no number")
	}
	beforeNative--
	for _, path := range []string{"/legion/v1/issues/" + r.issue + "/record", "/legion/v1/state"} {
		body := r.operatorGet(path, beforeNative)
		if issueKeysOf(t, path, body, r.issue)["taskWaitsUnavailable"] {
			t.Fatalf("%s: %s answers a caller on contract %d with the key %q, which that contract does not know", stage, path, beforeNative, "taskWaitsUnavailable")
		}
		for _, wait := range standing {
			if shown := strings.Contains(string(body), `"`+wait.id+`"`); shown == wait.native {
				t.Fatalf("%s: %s shows wait %s to a caller on contract %d: %t, want only the retained wait shown", stage, path, wait.id, beforeNative, shown)
			}
		}
	}
}

func issueKeysOf(t *testing.T, path string, body []byte, issue string) map[string]bool {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	raw := body
	if issues, ok := answer["issues"]; ok {
		var byKey map[string]json.RawMessage
		if err := json.Unmarshal(issues, &byKey); err != nil {
			t.Fatalf("decode the issues of %s: %v", path, err)
		}
		raw = byKey[issue]
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode %s's issue %s: %v", path, issue, err)
	}
	keys := make(map[string]bool, len(fields))
	for key := range fields {
		keys[key] = true
	}
	return keys
}

func (r *standingWaitsRig) nativeRecord(id string) report.TaskWait {
	r.t.Helper()
	for _, wait := range r.dispatchWaits() {
		if wait.ID == id {
			return wait
		}
	}
	r.t.Fatalf("%s of %s has no wait %s", dispatchReader, r.issue, id)
	return report.TaskWait{}
}

func sameTaskWait(a, b report.TaskWait) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && string(left) == string(right)
}

func (r *standingWaitsRig) retry(worker string) store.SavedTaskLaunch {
	t := r.t
	t.Helper()
	ctx := t.Context()
	took := r.workers[worker].launch
	token := string(took.Claim)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+token+"/stop", nil, true); status/100 != 2 {
		t.Fatalf("the operator's stop of %s = %d %s", token, status, body)
	}
	testwait.Eventually(t, "the stop of "+token, func() bool {
		held, found, err := r.mounted.store.ReadClaim(ctx, took.Claim)
		if err != nil {
			t.Fatal(err)
		}
		return found && held.State == supervise.StateQueued && held.StopHolds()
	})
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+token+"/retry", nil, true); status != http.StatusAccepted {
		t.Fatalf("the operator's retry of %s = %d %s", token, status, body)
	}
	var next store.SavedTaskLaunch
	testwait.Eventually(t, "the next launch of "+worker+"'s task", func() bool {
		latest, found, err := r.mounted.store.LatestTaskLaunch(ctx, r.issue, took.Task, took.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		next = latest
		return found && latest.Launch > took.Launch && latest.EndedAt == nil
	})
	testwait.Eventually(t, "Dispatch's record of the next launch of "+worker+"'s task", func() bool {
		snapshot, err := r.client.WorkflowSnapshot(ctx, r.issue)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
			return attempt.ID == took.Attempt && slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
				return launch.Number == next.Launch
			})
		})
	})
	return next
}

func (r *standingWaitsRig) logLines() []map[string]any {
	r.t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(r.earlier.String() + r.d.logs.String()) {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil {
			lines = append(lines, entry)
		}
	}
	return lines
}

func TestWaitsOfOneIssueAreReadLoggedAndEndedEachOnItsOwnAttempt(t *testing.T) {
	t.Parallel()
	r := newStandingWaitsRig(t, "first", "second", "third")
	r.restart()
	const reason = "the integration run of the shared head"
	now := r.clock.Now().UTC().Truncate(time.Microsecond)
	first := r.declareNative("first", reason, now.Add(2*time.Hour))
	second := r.declareNative("second", reason, now.Add(30*time.Minute))
	retained := r.declareRetained("third", reason)
	if first.id == second.id || first.deadline.Equal(second.deadline) || first.claim == second.claim || first.place == second.place {
		t.Fatalf("the two task waits share an identity: %+v and %+v", first, second)
	}
	none := map[string]report.WaitEndReason{}
	r.requireStored("after the declarations", none)
	r.requireReads("after the declarations", first, second, retained)
	r.requireOlderCaller("after the declarations", first, second, retained)

	refused := r.workers["second"].request
	refused.WaitingOn, refused.WakeAt = reason, now.Add(25*time.Hour).Format(time.RFC3339Nano)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", refused, false)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusBadRequest || refusal.Code != "WAIT_TOO_FAR" {
		t.Fatalf("a declaration 25 hours ahead = %d %s (%v), want the refusal WAIT_TOO_FAR", status, body, err)
	}
	r.requireStored("after the refused declaration", none)
	r.requireReads("after the refused declaration", first, second, retained)

	r.news("first", second.id, false)
	r.news("first", first.id, true)
	if ended := r.nativeRecord(first.id); ended.Current || ended.EndedAt == nil || ended.EndReason != report.WaitEndInterrupted {
		t.Fatalf("wait %s was ended by its own news, yet %s keeps it as %+v", first.id, dispatchReader, ended)
	}
	oneEnded := map[string]report.WaitEndReason{first.id: report.WaitEndInterrupted}
	r.requireStored("after the news of the first wait", oneEnded)
	r.requireReads("after the news of the first wait", second, retained)
	again := r.declareNative("first", reason, now.Add(time.Hour))
	r.requireStored("after the first worker declared again", oneEnded)
	r.requireReads("after the first worker declared again", second, again, retained)
	endedFirst := r.nativeRecord(first.id)

	next := r.retry("first")
	if after := r.nativeRecord(first.id); !sameTaskWait(after, endedFirst) {
		t.Fatalf("the retry moved the ended wait %s from %+v to %+v", first.id, endedFirst, after)
	}
	for _, wait := range r.dispatchWaits() {
		if wait.Attempt == next.Attempt && wait.Launch == next.Launch {
			t.Fatalf("the retried task's next launch %d of attempt %s holds wait %+v, which it never declared", next.Launch, next.Attempt, wait)
		}
	}
	retried := map[string]report.WaitEndReason{first.id: report.WaitEndInterrupted, again.id: report.WaitEndOperatorRetry}
	r.requireStored("after the retry", retried)
	beforeRestart := r.requireReads("after the retry", second, retained)

	r.restart()
	r.requireStored("after the restart", retried)
	afterRestart := r.requireReads("after the restart", second, retained)
	for reader, waits := range beforeRestart {
		if fmt.Sprintf("%+v", waits) != fmt.Sprintf("%+v", afterRestart[reader]) {
			t.Fatalf("the restart changed what %s shows from %+v to %+v", reader, waits, afterRestart[reader])
		}
	}
	r.requireOlderCaller("after the restart", second, retained)

	r.clock.pass(max(0, second.deadline.Sub(r.clock.Now())))
	r.applyTimer(r.nativeRecord(second.id))
	twoEnded := map[string]report.WaitEndReason{first.id: report.WaitEndInterrupted, again.id: report.WaitEndOperatorRetry, second.id: report.WaitEndDeadline}
	r.requireStored("after the deadline of the second wait", twoEnded)
	r.requireReads("after the deadline of the second wait", retained)

	r.news("third", retained.id, true)
	allEnded := map[string]report.WaitEndReason{first.id: report.WaitEndInterrupted, again.id: report.WaitEndOperatorRetry, second.id: report.WaitEndDeadline, retained.id: ""}
	r.requireStored("after the news of the retained wait", allEnded)
	r.requireReads("after the news of the retained wait")

	var declaredLine, refusedLine, retriedLine map[string]any
	for _, line := range r.logLines() {
		switch {
		case line["msg"] == "wait: declared" && line["wait"] == retained.id && line["claim"] == retained.claim:
			declaredLine = line
		case line["msg"] == "api: refused a wait request" && line["code"] == "WAIT_TOO_FAR" && line["claim"] == second.claim:
			refusedLine = line
		case line["msg"] == "a declared wait is over" && line["wait"] == again.id && line["reason"] == string(report.WaitEndOperatorRetry):
			retriedLine = line
		}
	}
	if declaredLine == nil || refusedLine == nil || declaredLine["time"] == refusedLine["time"] {
		t.Fatalf("the daemon log holds the declaration %v and the refusal %v, want each as a record of its own", declaredLine, refusedLine)
	}
	if retriedLine == nil {
		t.Fatalf("the daemon log holds no end of wait %s by the retry of its launch", again.id)
	}

	recorded, ended := make(map[string]int), make(map[string][]string)
	for line := range strings.Lines(r.board.output.String()) {
		var entry struct {
			Message, Wait, Owner string
			EndReason            string `json:"end_reason"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		switch entry.Message {
		case "a native task wait was recorded":
			recorded[entry.Wait+" "+entry.Owner]++
		case "a native task wait ended":
			ended[entry.Wait+" "+entry.Owner] = append(ended[entry.Wait+" "+entry.Owner], entry.EndReason)
		}
	}
	for _, wait := range []heldWait{first, second, again} {
		if recorded[wait.id+" "+wait.session] != 1 {
			t.Fatalf("Dispatch logs the declaration of wait %s by %s %d times, want once: %v", wait.id, wait.session, recorded[wait.id+" "+wait.session], recorded)
		}
		if got := ended[wait.id+" "+wait.session]; !slices.Equal(got, []string{string(allEnded[wait.id])}) {
			t.Fatalf("Dispatch logs the end of wait %s by %s with the reasons %v, want only %q", wait.id, wait.session, got, allEnded[wait.id])
		}
	}
	if len(recorded) != 3 || len(ended) != 3 {
		t.Fatalf("Dispatch logs the declarations %v and the ends %v, want only those of the three accepted task waits", recorded, ended)
	}

	requests := make(map[string][]int)
	for line := range strings.Lines(r.board.output.String()) {
		var request struct {
			Message, Method, Path string
			Status                int
		}
		if json.Unmarshal([]byte(line), &request) == nil && request.Message == "dispatch: request" && request.Method == http.MethodPut {
			requests[request.Path] = append(requests[request.Path], request.Status)
		}
	}
	waits := "/api/v2/issues/" + r.issue + "/workflow/waits/"
	declarations := 0
	for path := range requests {
		if id, found := strings.CutPrefix(path, waits); found && !strings.Contains(id, "/") {
			declarations++
		}
	}
	if declarations != 3 {
		t.Fatalf("Dispatch logs %d task wait declarations, want the three accepted ones and none for the refused one: %v", declarations, requests)
	}
	for _, wait := range []heldWait{first, second, again} {
		if got := requests[waits+wait.id]; !slices.Equal(got, []int{http.StatusOK}) {
			t.Fatalf("Dispatch logs the declaration of wait %s with the answers %v, want one accepted request", wait.id, got)
		}
		if got := requests[waits+wait.id+"/acknowledgement"]; !slices.Equal(got, []int{http.StatusOK}) {
			t.Fatalf("Dispatch logs the end of wait %s with the answers %v, want one accepted request of its own", wait.id, got)
		}
	}
}
