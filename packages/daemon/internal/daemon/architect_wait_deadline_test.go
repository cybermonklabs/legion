package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type architectWaitRig struct {
	t      *testing.T
	st     *store.Store
	work   *workflowRuntime
	runner *outbox
	client *dispatch.HTTPClient
	// controller is the session that the project's controller registered, and roles is the Envoy role service where
	// that session holds the controller's role topic live. A message for the controller can reach it by either.
	controller string
	roles      *outboxPublisher

	mu       sync.Mutex
	now      time.Time
	issues   map[string]*architectWaiter
	sent     []notify.Message
	closes   []string
	github   []string
	unknown  []string
	nextRow  int64
	unserved string
}

type architectWaiter struct {
	issue, session, waitingOn string
	attempt, waitID           string
	take                      store.SavedTaskTake
	launch                    store.SavedTaskLaunch
	snapshot                  dispatch.WorkflowSnapshot
	ended                     []report.TaskWaitEnd
	row                       record.OutboxRow
}

func newArchitectWaitRig(t *testing.T) *architectWaitRig {
	t.Helper()
	r := &architectWaitRig{t: t, st: taskCustodyTestStore(t), issues: make(map[string]*architectWaiter), nextRow: 70,
		controller: "ses-project-controller", roles: &outboxPublisher{}}
	registerProjectControllerAs(t, r.st.Pool().Config().ConnString(), "LEGION", r.controller)
	r.roles.holds(string(claim.ControllerToken("legion")), r.controller)
	server := httptest.NewServer(http.HandlerFunc(r.serveDispatch))
	t.Cleanup(server.Close)
	githubAPI := githubtest.Server(t, githubtest.Spec{
		Record: func(req *http.Request) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.github = append(r.github, req.Method+" "+req.URL.Path)
		},
		Handle: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
	})
	r.client = dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	r.work = &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, records: record.NewStore(), dispatch: r.client,
		dispatchProject: "LEGION", projectID: "legion", log: quietLogger(), now: r.clock, githubAPI: githubAPI,
		requestClose: func(_ context.Context, issue string, _ dispatch.CloseRequest) (dispatch.CloseRecord, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.closes = append(r.closes, issue)
			return dispatch.CloseRecord{}, &dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_CHECK_PENDING"}
		}}
	r.runner = &outbox{pool: r.st.Pool(), records: record.NewStore(), now: r.clock, project: "legion", dispatchProject: "LEGION",
		dispatch: r.client, log: quietLogger(), githubAPI: githubAPI, notices: r.roles,
		reportSender: func(_ context.Context, msg notify.Message) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.sent = append(r.sent, msg)
			return nil
		}}
	return r
}

func (r *architectWaitRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *architectWaitRig) at(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = now
}

func (r *architectWaitRig) architect(issue, attempt, waitID, session, waitingOn string, declared, deadline time.Time,
	edit func(*dispatch.WorkflowSnapshot),
) *architectWaiter {
	t := r.t
	t.Helper()
	ctx := t.Context()
	pool := r.st.Pool()
	if issue != custodyTestIssue {
		if _, err := pool.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, 'LEGION', $1, 'Build the fixture', 'implementing', 1, 'in_progress', 'B', 1)`, issue); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at)
		values ($1, (select count(*) from slots), now())`, issue); err != nil {
		t.Fatal(err)
	}
	take, err := r.st.ReserveTaskTake(ctx, issue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	launch, err := r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: "@plan", Attempt: attempt, Launch: 1}, take.TeamRun, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskSession(ctx, launch, session); err != nil {
		t.Fatal(err)
	}
	launch.Session = session
	declaredWait := report.TaskWait{ID: waitID, Task: "@plan", Attempt: attempt, Launch: 1, Session: session,
		WaitingOn: waitingOn, WakeAt: deadline, DeclaredAt: declared, Current: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 3, Open: true, Labeled: true, Status: "in_progress",
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", TeamRun: take.TeamRun, Attempt: attempt},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: "@plan", TaskKey: "@plan", TeamRun: take.TeamRun, TeamProject: "LEGION",
			Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: session}}}},
		People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: waitID, Current: true, TaskWait: &declaredWait}}},
	}
	if edit != nil {
		edit(&snapshot)
	}
	waiter := &architectWaiter{issue: issue, session: session, waitingOn: waitingOn, attempt: attempt, waitID: waitID,
		take: take, launch: launch, snapshot: snapshot}
	r.mu.Lock()
	r.issues[issue] = waiter
	r.nextRow++
	waiter.row = mustOutboxRow(t, issue, record.WaitDue{ID: waitID}, deadline)
	waiter.row.ID, waiter.row.CreatedAt = r.nextRow, declared
	r.mu.Unlock()
	return waiter
}

func (r *architectWaitRig) serveDispatch(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unserved != "" && strings.HasSuffix(req.URL.Path, r.unserved) {
		answerNoRoute(w, req)
		return
	}
	for issue, waiter := range r.issues {
		prefix := "/api/internal/issues/" + issue
		switch {
		case req.Method == http.MethodGet && req.URL.Path == prefix+"/workflow":
			_ = json.NewEncoder(w).Encode(waiter.snapshot)
			return
		case req.Method == http.MethodGet && req.URL.Path == prefix+"/runs/"+waiter.attempt+"/launches/1":
			if req.URL.Query().Get("task") != "@plan" || req.Header.Get("X-Dispatch-Task-Session") != waiter.session ||
				req.Header.Get("X-Dispatch-Task-Team") != waiter.take.TeamRun || req.Header.Get("X-Dispatch-Task-Binding") != waiter.launch.BindingID {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"eligible": true})
			return
		case req.Method == http.MethodPost && req.URL.Path == prefix+"/waits/"+waiter.waitID+"/end":
			var body report.WaitEnd
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.TaskWait == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			waiter.ended = append(waiter.ended, report.TaskWaitEnd{
				TaskWaitProof: report.TaskWaitProof(body.TaskWait.LaunchProof), EndReason: body.TaskWait.EndReason,
			})
			finished := *waiter.snapshot.People.Waits[0].TaskWait
			at := r.now
			finished.EndedAt, finished.EndReason, finished.Current = &at, body.TaskWait.EndReason, false
			waiter.snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: waiter.waitID, TaskWait: &finished}}}
			waiter.snapshot.Revision++
			_ = json.NewEncoder(w).Encode(map[string]any{"task_wait": finished})
			return
		}
	}
	r.unknown = append(r.unknown, req.Method+" "+req.URL.String())
	http.NotFound(w, req)
}

func (r *architectWaitRig) edit(waiter *architectWaiter, change func(*dispatch.WorkflowSnapshot)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(&waiter.snapshot)
	waiter.snapshot.Revision++
}

func (r *architectWaitRig) schedule(waiter *architectWaiter) {
	r.t.Helper()
	if err := r.work.scheduleTaskWaits(r.t.Context(), r.read(waiter), waiter.take.TeamRun); err != nil {
		r.t.Fatalf("schedule the deadline of %s's architect: %v", waiter.issue, err)
	}
}

func (r *architectWaitRig) read(waiter *architectWaiter) dispatch.WorkflowSnapshot {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.t.Context(), waiter.issue)
	if err != nil {
		r.t.Fatal(err)
	}
	return snapshot
}

func (r *architectWaitRig) reconcile(waiter *architectWaiter) {
	r.t.Helper()
	if err := r.work.applyTaskSnapshot(r.t.Context(), r.read(waiter), r.client, nil); err != nil {
		r.t.Fatalf("apply the read of %s: %v", waiter.issue, err)
	}
}

func (r *architectWaitRig) due(waiter *architectWaiter) error {
	r.t.Helper()
	return r.runner.run(r.t.Context(), waiter.row)
}

func (r *architectWaitRig) leaveUnserved(ending string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unserved = ending
}

func (r *architectWaitRig) messages() []notify.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

func (r *architectWaitRig) ends(waiter *architectWaiter) []report.TaskWaitEnd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(waiter.ended)
}

func (r *architectWaitRig) deadlineRows(waiter *architectWaiter) (int, *time.Time) {
	r.t.Helper()
	var rows int
	var due *time.Time
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*), max(next_at) from outbox
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, waiter.issue, waiter.waitID).Scan(&rows, &due); err != nil {
		r.t.Fatal(err)
	}
	return rows, due
}

func (r *architectWaitRig) otherRows(issues ...string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select issue || ' ' || kind from outbox
		where issue = any($1) and kind <> 'wait_due' order by id`, issues)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			r.t.Fatal(err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return found
}

func (r *architectWaitRig) noStrayCalls(when string, still ...string) {
	r.t.Helper()
	r.mu.Lock()
	unknown, github, closes := slices.Clone(r.unknown), slices.Clone(r.github), slices.Clone(r.closes)
	r.mu.Unlock()
	if len(unknown) != 0 {
		r.t.Fatalf("%s the daemon made Dispatch calls %v that no step of this test asks for", when, unknown)
	}
	if len(github) != 0 {
		r.t.Fatalf("%s the GitHub stand-in recorded %v, want no request of Legion's at all: no queue entry is taken out or entered again", when, github)
	}
	for _, issue := range still {
		if slices.Contains(closes, issue) {
			r.t.Fatalf("%s the daemon asked Dispatch to close %s (%v)", when, issue, closes)
		}
	}
}

func (r *architectWaitRig) wokenOnce(waiter *architectWaiter) {
	r.t.Helper()
	want := "The time of your wait " + waiter.waitID + " came.\nYou waited on this: " + waiter.waitingOn +
		"\nContinue the work as it stands. If you must wait more, declare a new wait."
	var got []notify.Message
	for _, msg := range r.messages() {
		if strings.Contains(msg.Text, waiter.waitID) {
			got = append(got, msg)
		}
	}
	if len(got) != 1 {
		r.t.Fatalf("the deadline of %s's architect sent %d messages %+v, want one", waiter.issue, len(got), got)
	}
	if got[0].Target != waiter.session {
		r.t.Fatalf("the deadline of %s's architect went to %q, want the architect's own @plan session %q and not the controller %q",
			waiter.issue, got[0].Target, waiter.session, claim.ControllerToken("legion"))
	}
	if got[0].Text != want || got[0].SourceSession != dispatch.DaemonSession("LEGION") || !got[0].LiveOnly ||
		got[0].IdempotencyKey != "legion-task-wait/"+waiter.waitID {
		r.t.Fatalf("the deadline message of %s's architect is %+v, want the text %q from the daemon, live only, keyed by its wait", waiter.issue, got[0], want)
	}
	wantEnd := report.TaskWaitEnd{TaskWaitProof: report.TaskWaitProof{Task: "@plan", Attempt: waiter.attempt, Launch: 1, Session: waiter.session,
		TeamRun: waiter.take.TeamRun, BindingID: waiter.launch.BindingID}, EndReason: "deadline"}
	if ends := r.ends(waiter); len(ends) != 1 || ends[0] != wantEnd {
		r.t.Fatalf("Dispatch ended the wait of %s's architect with %+v, want once at its deadline with the architect's launch proof, %+v", waiter.issue, ends, wantEnd)
	}
}

func (r *architectWaitRig) onlyArchitectsTold(waiters ...*architectWaiter) {
	r.t.Helper()
	for _, msg := range r.messages() {
		if !slices.ContainsFunc(waiters, func(w *architectWaiter) bool { return w.session == msg.Target }) {
			r.t.Fatalf("the daemon sent %+v, want messages to the waiting architects alone and no copy to the controller %q",
				msg, claim.ControllerToken("legion"))
		}
	}
	r.controllerToldNothing("after the architects' deadlines")
}

// controllerToldNothing fails when anything reached the project's controller: a message to the session that it
// registered, to its claim or to its role topic, a publish on its role topic, or a controller notice that waits in
// the outbox for a later sweep. Each is a way for the daemon to relay a wait to the controller.
func (r *architectWaitRig) controllerToldNothing(when string) {
	r.t.Helper()
	token := claim.ControllerToken("legion")
	topic := notify.RoleTopicPrefix + string(token)
	var told []string
	for _, msg := range r.messages() {
		if msg.Target == r.controller || msg.Target == string(token) || msg.Target == topic {
			told = append(told, "message to "+msg.Target+": "+msg.Text)
		}
	}
	for _, published := range r.roles.publishes() {
		if published.topic == topic {
			told = append(told, "publish on "+published.topic+": "+published.message)
		}
	}
	var queued int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where kind = $1`,
		string(record.OutboxKindControllerNotice)).Scan(&queued); err != nil {
		r.t.Fatal(err)
	}
	if len(told) != 0 || queued != 0 {
		r.t.Fatalf("%s the controller (session %s, claim %s) was told %q and has %d controller notices queued, want nothing: the deadline belongs to the architect alone",
			when, r.controller, token, told, queued)
	}
}

// The issue architect owns the waits and deadlines of its issue (dispatch://INFRA-3570/spec#b-w-controller).
// v-controller-list and v-review-wait: the architect declares its wait with a deadline T that it picks, and the
// deadline reaches the architect of the issue that owns the wait, never the controller. No periodic relay sends it
// to the controller: a minute after T, and at 2T, 3T and 4T after the declaration, the daemon runs the deadline
// row again, reads the issue's waits again and sweeps every due outbox row, and the architect still has its one
// message while the controller, named by its registered session, its claim and its role topic, has none. The
// architect here holds the issue's @plan launch and waits for its queue entry's pull_request.finalized.
func TestAnArchitectsDeclaredDeadlineReachesOnlyThatArchitect(t *testing.T) {
	t.Parallel()
	r := newArchitectWaitRig(t)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	declared := deadline.Add(-2 * time.Hour)
	waiter := r.architect(custodyTestIssue, "5d0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21", "0b6f1f7e-2f0c-4d55-8c1e-9d8d2f6a0c11",
		"ses-issue-architect-queue-wait", "pull_request.finalized of the queue entry of LEGION-209", declared, deadline, nil)
	r.schedule(waiter)
	if rows, due := r.deadlineRows(waiter); rows != 1 || due == nil || !due.Equal(deadline) {
		t.Fatalf("the architect's wait %s is scheduled %d times, due %v; want once, at its own deadline %s", waiter.waitID, rows, due, deadline)
	}

	r.at(deadline.Add(-time.Minute))
	if err := r.due(waiter); !errors.Is(err, wait.ErrWaiting) || len(r.messages()) != 0 {
		t.Fatalf("a minute before the architect's deadline the row returned %v and sent %+v, want it to wait and send nothing", err, r.messages())
	}
	r.at(deadline)
	if err := r.due(waiter); err != nil {
		t.Fatalf("deliver the architect's deadline: %v", err)
	}
	r.wokenOnce(waiter)
	if err := r.due(waiter); err != nil || len(r.messages()) != 1 {
		t.Fatalf("replaying the delivered deadline returned %v and sent %d messages, want no second message", err, len(r.messages()))
	}
	r.controllerToldNothing("at T")

	period := deadline.Sub(declared)
	for _, later := range []time.Duration{period + time.Minute, 2 * period, 3 * period, 4 * period} {
		when := "at " + later.String() + " after the declaration (T is " + period.String() + ")"
		r.at(declared.Add(later))
		r.schedule(waiter)
		if err := r.due(waiter); err != nil {
			t.Fatalf("%s the delivered deadline's row returned %v, want it finished with nothing sent", when, err)
		}
		if err := r.runner.RunOnce(t.Context()); err != nil {
			t.Fatalf("%s the outbox sweep: %v", when, err)
		}
		r.controllerToldNothing(when)
		r.wokenOnce(waiter)
		if sent := r.messages(); len(sent) != 1 {
			t.Fatalf("%s the daemon has sent %+v, want only the architect's one deadline message", when, sent)
		}
		if rows, due := r.deadlineRows(waiter); rows > 1 || due != nil && due.After(deadline) {
			t.Fatalf("%s the wait %s has %d deadline rows, the last due %v; want none due after T %s: no reminder", when, waiter.waitID, rows, due, deadline)
		}
		if rows := r.otherRows(waiter.issue); len(rows) != 0 {
			t.Fatalf("%s the outbox holds %v for %s, want no notice, role message or controller notice", when, rows, waiter.issue)
		}
		r.noStrayCalls(when, waiter.issue)
	}
	t.Logf("wait %s of %s's architect on %s was due %s and reached session %s once; through 4T the controller session %s had nothing",
		waiter.waitID, waiter.issue, waiter.waitingOn, deadline.Format(time.RFC3339Nano), waiter.session, r.controller)
}

func TestAWaitWhoseTimeIsOverEndsOnceDispatchServesTheCalls(t *testing.T) {
	t.Parallel()
	r := newArchitectWaitRig(t)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	waiter := r.architect(custodyTestIssue, "5d0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21", "0b6f1f7e-2f0c-4d55-8c1e-9d8d2f6a0c11",
		"ses-issue-architect-queue-wait", "pull_request.finalized of the queue entry of LEGION-209", deadline.Add(-2*time.Hour), deadline, nil)
	r.schedule(waiter)
	r.at(deadline)

	r.leaveUnserved("/launches/1")
	if err := r.due(waiter); !dispatch.NoRoute(err) || len(r.messages()) != 0 || len(r.ends(waiter)) != 0 {
		t.Fatalf("the deadline at a Dispatch without the read of a launch returned %v, sent %+v and ended the wait with %+v; want its NO_ROUTE and nothing more",
			err, r.messages(), r.ends(waiter))
	}
	r.leaveUnserved("/end")
	for range 2 {
		if err := r.due(waiter); !dispatch.NoRoute(err) || len(r.ends(waiter)) != 0 {
			t.Fatalf("the deadline at a Dispatch without the end of a wait returned %v and ended it with %+v, want its NO_ROUTE and no end", err, r.ends(waiter))
		}
	}
	r.leaveUnserved("")
	for range 2 {
		if err := r.due(waiter); err != nil {
			t.Fatalf("the deadline once Dispatch serves the end of a wait: %v", err)
		}
	}
	if ends := r.ends(waiter); len(ends) != 1 || ends[0].EndReason != report.WaitEndDeadline {
		t.Fatalf("Dispatch ended the wait with %+v, want once, at its deadline", ends)
	}
	for _, sent := range r.messages() {
		if sent.Target != waiter.session || sent.IdempotencyKey != "legion-task-wait/"+waiter.waitID {
			t.Errorf("the deadline sent %+v, want each message under the key of the wait, which its receiver takes once", sent)
		}
	}
}

func mergedAwaitingCheck(number int, merge string) func(*dispatch.WorkflowSnapshot) {
	return func(s *dispatch.WorkflowSnapshot) {
		delivered := deliveredSnapshot(s.Issue, nil)
		s.Status, s.Plan, s.Tasks = "testing", delivered.Plan, delivered.Tasks
		s.Attempts = append(s.Attempts, delivered.Attempts...)
		s.PullRequests = []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: number, Head: strings.Repeat("a", 40),
			Merge: merge, State: "merged", Base: "main", Protected: true}}
		s.Checks = []dispatch.WorkflowCheckSet{{Repository: "acme/widgets", Head: merge, Serial: 3, Current: true,
			Checks: []dispatch.WorkflowCheck{{ID: "after-merge", State: "unknown"}}}}
	}
}

// v-check-wait: M and N merged into the protected base, neither
// has a production check, and the after-merge check of each has no pass. Each architect waits for
// its check with a deadline T that it picked. Before T the daemon wakes no one; at T each deadline
// reaches its own architect alone, once, and no copy goes to the controller. At 2T and 3T the
// daemon reads M again and still sends nothing, asks no close of M, and stops no session of M:
// there is no periodic reminder. N's pass, recorded ten minutes after T, is read and M's issue still
// waits with nothing sent.
func TestAMergedIssuesArchitectWaitsForItsCheckAndOnlyItsDeadlineWakesIt(t *testing.T) {
	t.Parallel()
	r := newArchitectWaitRig(t)
	declared := time.Now().UTC().Truncate(time.Microsecond)
	period := time.Hour
	deadline := declared.Add(period)
	m := r.architect(custodyTestIssue, "1f0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21", "2b6f1f7e-2f0c-4d55-8c1e-9d8d2f6a0c11",
		"ses-architect-m-post-merge", "the after-merge check of LEGION-209 after its protected merge", declared, deadline,
		mergedAwaitingCheck(42, strings.Repeat("b", 40)))
	n := r.architect("LEGION-210", "3f0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21", "4b6f1f7e-2f0c-4d55-8c1e-9d8d2f6a0c11",
		"ses-architect-n-post-merge", "the after-merge check of LEGION-210 after its protected merge", declared, deadline,
		mergedAwaitingCheck(43, strings.Repeat("c", 40)))

	r.at(declared)
	for _, waiter := range []*architectWaiter{m, n} {
		r.reconcile(waiter)
		if rows, due := r.deadlineRows(waiter); rows != 1 || due == nil || !due.Equal(deadline) {
			t.Fatalf("the wait %s of %s's architect is scheduled %d times, due %v; want once, at its own deadline %s",
				waiter.waitID, waiter.issue, rows, due, deadline)
		}
	}
	r.at(deadline.Add(-time.Minute))
	for _, waiter := range []*architectWaiter{m, n} {
		if err := r.due(waiter); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("a minute before T the deadline of %s returned %v, want it to wait", waiter.issue, err)
		}
	}
	if sent := r.messages(); len(sent) != 0 {
		t.Fatalf("before T the daemon sent %+v, want nothing", sent)
	}

	r.at(deadline)
	for _, waiter := range []*architectWaiter{m, n} {
		if err := r.due(waiter); err != nil {
			t.Fatalf("deliver the deadline of %s's architect at T: %v", waiter.issue, err)
		}
		r.wokenOnce(waiter)
	}
	r.onlyArchitectsTold(m, n)

	r.at(deadline.Add(10 * time.Minute))
	r.edit(n, func(s *dispatch.WorkflowSnapshot) {
		s.Checks[0].Checks[0].State, s.Checks[0].Checks[0].Cursor = "yes", 9
	})
	r.reconcile(n)

	for _, later := range []time.Duration{2 * period, 3 * period} {
		r.at(declared.Add(later))
		r.reconcile(m)
		if err := r.due(m); err != nil {
			t.Fatalf("replay M's deadline at %s after the declaration: %v", later, err)
		}
		if rows, _ := r.deadlineRows(m); rows != 1 {
			t.Fatalf("at %s after the declaration M's wait has %d deadline rows, want its one: no reminder is scheduled", later, rows)
		}
		if sent := r.messages(); len(sent) != 2 {
			t.Fatalf("at %s after the declaration the daemon has sent %+v, want only the two deadlines of T: no reminder and no second wake", later, sent)
		}
		r.wokenOnce(m)
		if rows := r.otherRows(m.issue); len(rows) != 0 {
			t.Fatalf("at %s after the declaration the outbox holds %v for M, want no notice, start, stop or status write", later, rows)
		}
		r.noStrayCalls("at " + later.String() + " after the declaration")
		launch, found, err := r.st.LatestTaskLaunch(t.Context(), m.issue, "@plan", m.attempt)
		if err != nil {
			t.Fatal(err)
		}
		if !found || launch.EndedAt != nil || launch.Session != m.session {
			t.Fatalf("at %s after the declaration M's architect launch is %+v (found %t), want its session %s still holding it",
				later, launch, found, m.session)
		}
	}
	r.onlyArchitectsTold(m, n)
}

func queuedEntry(number int, head, readiness string) func(*dispatch.WorkflowSnapshot) {
	return func(s *dispatch.WorkflowSnapshot) {
		planned := deliveredSnapshot(s.Issue, nil)
		s.Plan, s.Tasks = planned.Plan, planned.Tasks
		s.Attempts = append(s.Attempts, planned.Attempts...)
		s.Attempts[len(s.Attempts)-2].Delivered = false
		s.PullRequests = []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: number, Head: head, State: "open", Base: "main",
			GitHubReadiness: &report.GitHubReadiness{Head: head, State: readiness}}}
	}
}

// v-queue-still: the architects of tasks A and B each
// declared a wait on Dispatch's pull_request.finalized for their queue entry, with a deadline T they
// picked. Entry E1 of A cannot merge and nothing of it changes. Entry E3 of B gets only a new comment
// and a new label before T, which reach the daemon at most as a read of B's workflow: the read
// leaves E3's wait standing and tells no one. One minute before T no wait is due; at T each
// architect gets its own deadline directly, once, and the controller gets no copy. Well after T
// nothing more is sent, and Legion sent GitHub no request: it took no entry out of the queue and
// entered none again.
func TestTwoQueueWaitsStandThroughACommentAndALabelAndWakeOnlyTheirArchitectsAtTheirDeadline(t *testing.T) {
	t.Parallel()
	r := newArchitectWaitRig(t)
	declared := time.Now().UTC().Truncate(time.Microsecond)
	deadline := declared.Add(3 * time.Hour)
	e1 := r.architect(custodyTestIssue, "5f0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21", "6b6f1f7e-2f0c-4d55-8c1e-9d8d2f6a0c11",
		"ses-architect-a-queue-e1", "pull_request.finalized of acme/widgets#51, queue entry E1", declared, deadline,
		queuedEntry(51, strings.Repeat("d", 40), "NO"))
	e3 := r.architect("LEGION-210", "7f0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21", "8b6f1f7e-2f0c-4d55-8c1e-9d8d2f6a0c11",
		"ses-architect-b-queue-e3", "pull_request.finalized of acme/widgets#53, queue entry E3", declared, deadline,
		queuedEntry(53, strings.Repeat("e", 40), "YES"))

	r.at(declared)
	for _, waiter := range []*architectWaiter{e1, e3} {
		r.reconcile(waiter)
	}

	r.at(declared.Add(time.Hour))
	r.edit(e3, func(*dispatch.WorkflowSnapshot) {})
	r.reconcile(e3)
	r.at(declared.Add(2 * time.Hour))
	r.edit(e3, func(*dispatch.WorkflowSnapshot) {})
	r.reconcile(e3)
	if standing := r.read(e3).TaskWaits(); len(standing) != 1 || !standing[0].Current || standing[0].EndedAt != nil {
		t.Fatalf("after E3's comment and label its wait reads %+v, want it standing", standing)
	}
	if ends := r.ends(e3); len(ends) != 0 {
		t.Fatalf("after E3's comment and label the daemon ended its wait with %+v, want it standing until T", ends)
	}
	if rows, due := r.deadlineRows(e3); rows != 1 || due == nil || !due.Equal(deadline) {
		t.Fatalf("after E3's comment and label its wait has %d deadline rows due %v, want its one at T %s", rows, due, deadline)
	}

	r.at(deadline.Add(-time.Minute))
	for _, waiter := range []*architectWaiter{e1, e3} {
		if err := r.due(waiter); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("a minute before T the deadline of %s returned %v, want it to wait", waiter.issue, err)
		}
	}
	if sent := r.messages(); len(sent) != 0 {
		t.Fatalf("before T the daemon sent %+v, want nothing: no wait is due", sent)
	}

	r.at(deadline)
	for _, waiter := range []*architectWaiter{e1, e3} {
		if err := r.due(waiter); err != nil {
			t.Fatalf("deliver the deadline of %s's architect at T: %v", waiter.issue, err)
		}
		r.wokenOnce(waiter)
	}
	r.onlyArchitectsTold(e1, e3)

	r.at(deadline.Add(3 * time.Hour))
	for _, waiter := range []*architectWaiter{e1, e3} {
		r.reconcile(waiter)
		if err := r.due(waiter); err != nil {
			t.Fatalf("replay the deadline of %s well after T: %v", waiter.issue, err)
		}
		r.wokenOnce(waiter)
	}
	if rows := r.otherRows(e1.issue, e3.issue); len(rows) != 0 {
		t.Fatalf("the outbox holds %v, want no notice or role message for either entry, the controller's included", rows)
	}
	r.noStrayCalls("well after T", e1.issue, e3.issue)
}
