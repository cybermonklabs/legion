package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The judge's tests of the reader of Envoy's report delivery_ready (INFRA-8609). Each whole-way test runs a NATS
// server with the daemon's own login, the daemon's own consumers, the workflow engine, the notices that
// decideAgentRuns wires and starts on the real clock, and a Dispatch and an Envoy that are stand-ins. The report goes
// in Envoy's envelope onto the project's own wake subject.

const (
	judgeProject    = "LEGION"
	judgeWakeReader = "legion-go-LEGION-wake-project"
	judgeAtOnce     = 5 * time.Second
	judgeQuiet      = 3 * time.Second
)

type judgeSent struct {
	at  time.Time
	msg notify.Message
}

type judgeReadyDispatch struct {
	taskConfirmationTestClient
	mu        sync.Mutex
	rows      []store.SavedTaskLaunch
	read      bool
	waits     bool
	asked     int
	snapshots int
}

func (d *judgeReadyDispatch) TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked++
	authority := startTaskAuthority{eligible: true, textRead: d.read, current: d.rows}
	return authority.TaskLaunchText(ctx, launch, session, proof)
}

func (d *judgeReadyDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.snapshots++
	if !d.waits || len(d.rows) == 0 {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
	}
	row := d.rows[0]
	held := report.TaskWait{ID: "judge-wait", Task: row.Task, Attempt: row.Attempt, Launch: row.Launch, Session: row.Session,
		WaitingOn: "the merge queue", Current: true}
	return dispatch.WorkflowSnapshot{Issue: issue, Project: judgeProject, Open: true,
		People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: "judge-wait", Current: true, TaskWait: &held}}}}, nil
}

func (*judgeReadyDispatch) DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("the judge's Dispatch takes no declared wait")
}

func (*judgeReadyDispatch) EndTaskWait(context.Context, string, string, report.TaskWaitEnd) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("the judge's Dispatch ends no wait")
}

func (d *judgeReadyDispatch) counts() (asked, snapshots int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.asked, d.snapshots
}

func (d *judgeReadyDispatch) setWaits(waits bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.waits = waits
}

type judgeReadyRig struct {
	t          *testing.T
	ctx        context.Context
	st         *store.Store
	worker     claim.Token
	generation uint64
	session    string
	registry   *taskway.Registry
	d          *judgeReadyDispatch
	admin      jetstream.JetStream
	stream     jetstream.Stream
	subject    string
	logs       *syncBuffer
	decided    time.Time

	mu    sync.Mutex
	tries int
	sent  []judgeSent
	hook  func(try int) error
}

type judgeReadyAgent struct {
	read, wants, waits bool
	hook               func(try int) error
}

// newJudgeReadyRig is one agent that a launcher runs, with one open launch bound to its session, as
// TestTheBootGivesTheNoticesWhatEachLauncherSays makes it, and the daemon's intake reading the project's wakes.
func newJudgeReadyRig(t *testing.T, agent judgeReadyAgent) *judgeReadyRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	issues := newIssueRig(t)
	issues.sup.store, issues.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(ctx, issues.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, _ := readyExecutionWorker(t, issues, life.Epoch, "judge")
	c := machine.View().Claim
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
		take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(st.BindTaskProcess(ctx, launch, c.Generation), st.RecordTaskSession(ctx, launch, c.Session)); err != nil {
		t.Fatal(err)
	}
	rows, err := st.TaskProcessLaunches(ctx, worker, c.Generation)
	if err != nil || len(rows) != 1 || rows[0].Session != c.Session {
		t.Fatalf("UNKNOWN: the store holds the launches %+v, error %v, want one bound to %s", rows, err, c.Session)
	}
	registry := taskway.NewRegistry()
	registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, issues.sup.post, st, time.Now, quietLogger())
	if agent.wants {
		runs.AgentStateTold(worker, "pod-1", 1, shimwire.LauncherChild{Generation: c.Generation, PID: 42,
			Agent: &shimwire.LauncherAgent{Session: c.Session, Conversation: c.Session, WantsTask: true}})
	}
	r := &judgeReadyRig{t: t, ctx: ctx, st: st, worker: worker, generation: c.Generation, session: c.Session, registry: registry,
		d: &judgeReadyDispatch{rows: rows, read: agent.read, waits: agent.waits}, logs: &syncBuffer{}, hook: agent.hook}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", r.logs.String())
		}
	})
	log := slog.New(slog.NewTextHandler(r.logs, nil))
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: judgeProject, projectID: issues.project, releaseMark: &projectRelease{},
		log: log, dispatch: r.d, outbox: &outbox{supervisor: issues.sup, reportSender: r.send}}
	r.openIntake(w, log)
	if err := decideAgentRuns(ctx, plan{agentRuns: runs}, issues.sup, w, st); err != nil {
		t.Fatal(err)
	}
	r.decided = time.Now()
	return r
}

func (r *judgeReadyRig) openIntake(w *workflowRuntime, log *slog.Logger) {
	t := r.t
	t.Helper()
	hub := testnatscallout.Start(t, tokenServices, readServiceToken, testnatscallout.DaemonProjects(tokenAccount, judgeProject))
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	r.admin, r.stream = admin, createDaemonNotificationStream(t, admin)
	if r.subject, err = listenerwire.ProjectWakeSubject(judgeProject, false); err != nil {
		t.Fatal(err)
	}
	conn, err := natsauth.ConnectService([]string{hub.URL()}, tokenFile(t, testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))),
		natsauth.ServiceTokenFileKey, natsauth.ConnectionName("legion-daemon "+judgeProject, "0123456789abcdef0123456789abcdef01234567"))
	if err != nil {
		t.Fatalf("connect as the daemon: %v\n%s", err, hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	pods, err := r.st.PodRecordsOf(judgeProject)
	if err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(record.NewStore(), workflow.Config{Project: judgeProject, Pods: pods, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	consumers, err := intake.OpenConsumers(r.ctx, js, r.st.Pool(), intake.ConsumerSpec{
		Project: judgeProject, AckWait: 30 * time.Second, NakDelay: time.Second, Logger: log, KnowsSession: engine.KnowsSession,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the judge's daemon"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the judge's daemon"),
	})
	if err != nil {
		t.Fatalf("open the daemon's consumers: %v\n%s", err, hub.ServiceLog())
	}
	running, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	handlers := append([]intake.Handler{engine}, judgeReadyHandlers(w)...)
	go func() { done <- consumers.Run(running, handlers...) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the consumers' Run to end", done); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("Run: %v", err)
		}
		consumers.Close()
	})
	// A report of a session nobody holds, acknowledged, says that the reader of the project's wakes runs.
	r.wantAcked(r.report(r.subject, "judge-warm", "ses-nobody-warm", time.Now().UnixMilli()))
}

func (r *judgeReadyRig) send(_ context.Context, msg notify.Message) error {
	r.mu.Lock()
	r.tries++
	try, hook := r.tries, r.hook
	r.mu.Unlock()
	if hook != nil {
		if err := hook(try); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.sent = append(r.sent, judgeSent{at: time.Now(), msg: msg})
	r.mu.Unlock()
	return nil
}

func (r *judgeReadyRig) sentCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sent)
}

func (r *judgeReadyRig) triesCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tries
}

func (r *judgeReadyRig) allSent() []judgeSent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]judgeSent(nil), r.sent...)
}

// waitSent waits until n messages reached the agent, or until within is over.
func (r *judgeReadyRig) waitSent(n int, within time.Duration) (judgeSent, bool) {
	deadline := time.Now().Add(within)
	for {
		r.mu.Lock()
		if len(r.sent) >= n {
			told := r.sent[n-1]
			r.mu.Unlock()
			return told, true
		}
		r.mu.Unlock()
		if time.Now().After(deadline) {
			return judgeSent{}, false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func judgeEnvelope(id, payload string) []byte {
	data, err := json.Marshal(map[string]any{"event_id": id, "source": "envoy", "source_event_id": id, "topic": "notifications.legion.wake",
		"dedupe_key": id, "issued_at": time.Now().UnixMilli(), "payload_summary": "legion wake", "payload": payload, "trace_id": id})
	if err != nil {
		panic(err)
	}
	return data
}

func judgeReadyPayload(session string, at int64) string {
	return fmt.Sprintf(`{"kind":"delivery_ready","path":"new","session":%q,"at":%d}`, session, at)
}

func (r *judgeReadyRig) publish(subject string, data []byte) uint64 {
	r.t.Helper()
	ack, err := r.admin.Publish(r.ctx, subject, data)
	if err != nil {
		r.t.Fatalf("publish on %s: %v", subject, err)
	}
	return ack.Sequence
}

func (r *judgeReadyRig) report(subject, id, session string, at int64) uint64 {
	r.t.Helper()
	return r.publish(subject, judgeEnvelope(id, judgeReadyPayload(session, at)))
}

func (r *judgeReadyRig) wantAcked(seq uint64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s acknowledged the stream sequence %d", judgeWakeReader, seq), func() bool {
		reader, err := r.stream.Consumer(r.ctx, judgeWakeReader)
		return err == nil && reader.CachedInfo().AckFloor.Stream >= seq
	})
}

func (r *judgeReadyRig) marks(id string) int {
	r.t.Helper()
	var marks int
	if err := r.st.Pool().QueryRow(r.ctx, `select count(*) from processed_events where source = 'envoy' and event_id = $1`, id).Scan(&marks); err != nil {
		r.t.Fatal(err)
	}
	return marks
}

// judgeDue is the latest time at which a report acknowledged at acked brings its message: the head brings the next
// message forward to the later of now and one taskNoticePace after the last message (last), and a pass that finds it
// not yet due leaves it to the ticker, one more pace at most. A second is the slack.
func judgeDue(acked, last time.Time) time.Time {
	from := acked
	if floor := last.Add(taskNoticePace); floor.After(from) {
		from = floor
	}
	return from.Add(taskNoticePace + time.Second)
}

// wantToldAtOnce sends a report for the agent's session and wants a message by judgeDue. last is the time of the last
// message, or of the last send that was tried. regular is when the growing gap brings the next message anyway, so a
// check past it could not fail.
func (r *judgeReadyRig) wantToldAtOnce(id string, at int64, last, regular time.Time) judgeSent {
	r.t.Helper()
	before := r.sentCount()
	r.wantAcked(r.report(r.subject, id, r.session, at))
	acked := time.Now()
	due := judgeDue(acked, last)
	if !due.Before(regular) {
		r.t.Fatalf("UNKNOWN: the report %s is due by %s, not before %s, when the gap brings a message anyway",
			id, due.Format(time.RFC3339Nano), regular.Format(time.RFC3339Nano))
	}
	told, ok := r.waitSent(before+1, time.Until(due))
	if !ok {
		r.t.Fatalf("no message reached the agent by %s, %s after the report %s was acknowledged; the gap brings the next one only at %s (%d messages so far)",
			due.Format(time.RFC3339Nano), due.Sub(acked), id, regular.Format(time.RFC3339Nano), r.sentCount())
	}
	r.t.Logf("JUDGE-LATENCY: the report %s brought its message %s after its acknowledgement, %s after the last message", id,
		told.at.Sub(acked), told.at.Sub(last))
	return told
}

// wantQuiet waits as long as a wrongly taken report would need to bring a message (judgeDue from now and last), and at
// least judgeQuiet, and wants no message beyond the count it had.
func (r *judgeReadyRig) wantQuiet(want int, last time.Time, after string) {
	r.t.Helper()
	until := judgeDue(time.Now(), last)
	if least := time.Now().Add(judgeQuiet); until.Before(least) {
		until = least
	}
	time.Sleep(time.Until(until))
	if got := r.sentCount(); got != want {
		r.t.Errorf("%s the agent has %d messages, want %d", after, got, want)
	}
}

func (r *judgeReadyRig) first() judgeSent {
	r.t.Helper()
	told, ok := r.waitSent(1, 30*time.Second)
	if !ok {
		r.t.Fatalf("UNKNOWN: in 30 s the daemon told the agent of no task, so no report can be judged (%d tries)", r.triesCount())
	}
	return told
}

func judgeWantNotice(t *testing.T, told judgeSent, session string) {
	t.Helper()
	var payload taskWaitingNotice
	if err := json.Unmarshal([]byte(told.msg.Payload), &payload); err != nil {
		t.Fatalf("the message's payload %q does not read: %v", told.msg.Payload, err)
	}
	if told.msg.Target != session || payload.Kind != "task-waiting" || payload.Attempt != custodyTestAttempt || payload.Launch != 1 ||
		!strings.HasPrefix(told.msg.IdempotencyKey, "legion-task-waiting/") || !told.msg.LiveOnly {
		t.Errorf("the message = %+v with payload %+v, want the waiting task of attempt %s, launch 1, for %s, live only",
			told.msg, payload, custodyTestAttempt, session)
	}
}

// seedClaimOf writes an issue and a claim of it with a session and no process, as a session that ended leaves it.
func (r *judgeReadyRig) seedClaimOf(project, root string, role claim.Role, session string, stoppedStartRow int64) claim.Token {
	r.t.Helper()
	own, err := claim.ProjectToken(project)
	if err != nil {
		r.t.Fatal(err)
	}
	token, err := claim.NewToken(own, root, role)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := store.Transact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{Key: root, Tree: root, Project: project, Title: "the root " + root,
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "M", HandedOver: true,
			LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}, phase.Implementing); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, stopped_start_row)
			values ($1, $2, $3, $3, $4, 1, $5, '', 'queued', 1, 0, 0, 0, 0, $6)`, string(token), own, root, string(role), session, stoppedStartRow); err != nil {
			return err
		}
		if stoppedStartRow == 0 {
			return nil
		}
		_, err := tx.Exec(ctx, `update issues set stopped_by = 'sami' where key = $1`, root)
		return err
	}); err != nil {
		r.t.Fatalf("seed the claim of %s: %v", root, err)
	}
	return token
}

func (r *judgeReadyRig) architectStarts(root string) int {
	r.t.Helper()
	var starts int
	if err := r.st.Pool().QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, root).Scan(&starts); err != nil {
		r.t.Fatal(err)
	}
	return starts
}

func (r *judgeReadyRig) claimRow(token claim.Token) (state string, stopped int64) {
	r.t.Helper()
	if err := r.st.Pool().QueryRow(r.ctx, `select state, stopped_start_row from claims where token = $1`, string(token)).Scan(&state, &stopped); err != nil {
		r.t.Fatal(err)
	}
	return state, stopped
}

// Item 1, 2 (another agent of this daemon, another project, a session the daemon does not know), 3 (the same report
// twice, a hundred reports) and the time of the report, on one agent that has not read its task.
func TestJudgeDeliveryReadyAnAgentThatHasNotReadItsTaskIsToldAtOnce(t *testing.T) {
	t.Parallel()
	r := newJudgeReadyRig(t, judgeReadyAgent{})
	r.seedClaimOf("OTHER", "OTHER-5", claim.RoleImplementer, "ses-elsewhere", 0)
	r.seedClaimOf(judgeProject, "LEGION-14", claim.RoleArchitect, "ses-neighbour", 0)
	first := r.first()
	judgeWantNotice(t, first, r.session)
	regular := first.at.Add(taskNoticeFirstRepeat)

	// Reports that name no session of this daemon's agents, one on another project's subject, and one of another agent
	// of this daemon, which the daemon reads.
	foreign, err := listenerwire.ProjectWakeSubject("OTHER", false)
	if err != nil {
		t.Fatal(err)
	}
	r.report(r.subject, "judge-nobody", "ses-nobody", time.Now().UnixMilli())
	r.report(foreign, "judge-foreign-subject", r.session, time.Now().UnixMilli())
	r.wantAcked(r.report(r.subject, "judge-elsewhere", "ses-elsewhere", time.Now().UnixMilli()))
	r.wantAcked(r.report(r.subject, "judge-neighbour", "ses-neighbour", time.Now().UnixMilli()))
	r.wantQuiet(1, first.at, "after reports of a session nobody holds, of another project's agent, on another project's subject, and of another agent,")
	if marks := r.marks("judge-neighbour"); marks != 1 {
		t.Errorf("control: the report of another agent of this daemon left %d marks, want one, so the daemon applied it", marks)
	}
	for _, id := range []string{"judge-nobody", "judge-elsewhere", "judge-foreign-subject"} {
		if marks := r.marks(id); marks != 0 {
			t.Errorf("the report %s, of no session of this daemon, left %d marks, want none: it ends without a write", id, marks)
		}
	}

	told := r.wantToldAtOnce("judge-ready-1", time.Now().UnixMilli(), first.at, regular)
	judgeWantNotice(t, told, r.session)
	if told.msg.IdempotencyKey == first.msg.IdempotencyKey {
		t.Errorf("the message after the report carries the key %s of the one before it", told.msg.IdempotencyKey)
	}
	if marks := r.marks("judge-ready-1"); marks != 1 {
		t.Errorf("control: the report of the agent's own session left %d marks, want one", marks)
	}
	regular = told.at.Add(2 * taskNoticeFirstRepeat)

	// The same report twice: Envoy's copy with the same event id.
	r.wantAcked(r.publish(r.subject, judgeEnvelope("judge-ready-1", judgeReadyPayload(r.session, time.Now().UnixMilli()))))
	r.wantQuiet(2, told.at, "after a second copy of the same report,")

	// Another report of the same session, with a time long gone: the time changes nothing.
	prev := told
	told = r.wantToldAtOnce("judge-ready-2", 1, prev.at, regular)
	judgeWantNotice(t, told, r.session)
	r.wantQuiet(3, told.at, "after the report with a time long gone,")
	regular = told.at.Add(2 * taskNoticeFirstRepeat)

	// A hundred reports in a second.
	before, asked := r.sentCount(), 0
	askedBefore, _ := r.d.counts()
	began := time.Now()
	var last uint64
	for i := range 100 {
		last = r.report(r.subject, fmt.Sprintf("judge-flood-%03d", i), r.session, time.Now().UnixMilli())
	}
	took := time.Since(began)
	r.wantAcked(last)
	// Wait as long as the last message and its pace allow another one, twice: the second wait must bring none.
	settled := func() int {
		sent := r.allSent()
		time.Sleep(time.Until(judgeDue(time.Now(), sent[len(sent)-1].at)))
		return r.sentCount()
	}
	got := settled() - before
	if again := settled() - before; again != got {
		t.Errorf("messages still came after the flood had settled: %d, then %d", got, again)
		got = again
	}
	if time.Now().After(regular) {
		t.Fatalf("UNKNOWN: the flood settled after %s, when the gap brings a message anyway", regular.Format(time.RFC3339Nano))
	}
	asked, _ = r.d.counts()
	t.Logf("JUDGE-COUNT: a hundred reports published in %s brought %d messages and %d questions to Dispatch", took, got, asked-askedBefore)
	if got < 1 || got > 2 {
		t.Errorf("a hundred reports brought %d messages, want one or two", got)
	}
	for _, each := range r.allSent() {
		judgeWantNotice(t, each, r.session)
	}
}

func TestJudgeDeliveryReadyAnAgentThatReadItsTaskHearsNothing(t *testing.T) {
	t.Parallel()
	r := newJudgeReadyRig(t, judgeReadyAgent{read: true})
	testwait.Eventually(t, "a pass asks Dispatch about the launch", func() bool { asked, _ := r.d.counts(); return asked >= 1 })
	time.Sleep(time.Second)
	if n := r.sentCount(); n != 0 {
		t.Fatalf("UNKNOWN: the daemon told an agent that read its task %d times before any report", n)
	}
	asked, _ := r.d.counts()
	r.wantAcked(r.report(r.subject, "judge-read", r.session, time.Now().UnixMilli()))
	r.wantQuiet(0, time.Time{}, "after a report for an agent that read its task,")
	if now, _ := r.d.counts(); now != asked {
		t.Errorf("after the report the daemon asked Dispatch %d more times about a task that it knows is read", now-asked)
	}
	if marks := r.marks("judge-read"); marks != 1 {
		t.Errorf("control: the report left %d marks, want one, so the daemon read it", marks)
	}
}

// The head tells on purpose an agent that read its task and asked to start it with no leave yet (Agents.WantsTask).
func TestJudgeDeliveryReadyAnAgentThatAsksToStartIsToldAtOnce(t *testing.T) {
	t.Parallel()
	r := newJudgeReadyRig(t, judgeReadyAgent{read: true, wants: true})
	first := r.first()
	told := r.wantToldAtOnce("judge-asks", time.Now().UnixMilli(), first.at, first.at.Add(taskNoticeFirstRepeat))
	judgeWantNotice(t, told, r.session)
	r.wantQuiet(2, told.at, "after the report,")
}

func TestJudgeDeliveryReadyAWaitingAgentHearsNothingUntilItsWaitEnds(t *testing.T) {
	t.Parallel()
	r := newJudgeReadyRig(t, judgeReadyAgent{waits: true})
	testwait.Eventually(t, "a pass reads the waits of the agent", func() bool { _, snapshots := r.d.counts(); return snapshots >= 1 })
	time.Sleep(time.Second)
	if n := r.sentCount(); n != 0 {
		t.Fatalf("UNKNOWN: the daemon told an agent that waits %d times before any report", n)
	}
	_, snapshots := r.d.counts()
	r.wantAcked(r.report(r.subject, "judge-waits", r.session, time.Now().UnixMilli()))
	held := time.Now()
	r.wantQuiet(0, time.Time{}, "after a report for an agent whose declared wait stands,")
	if _, now := r.d.counts(); now <= snapshots {
		t.Fatalf("UNKNOWN: the daemon read no wait after the report (%d reads before, %d after), so the report brought no pass", snapshots, now)
	}
	// Control: once the wait ends, a report brings the message at once, before the held try's half minute.
	r.d.setWaits(false)
	told := r.wantToldAtOnce("judge-wait-over", time.Now().UnixMilli(), time.Time{}, held.Add(taskNoticeFirstRepeat))
	judgeWantNotice(t, told, r.session)
}

func TestJudgeDeliveryReadyAnAgentWhoseRunIsOverHearsNothing(t *testing.T) {
	t.Parallel()
	r := newJudgeReadyRig(t, judgeReadyAgent{})
	first := r.first()
	r.registry.Forget(r.worker)
	r.wantAcked(r.report(r.subject, "judge-over", r.session, time.Now().UnixMilli()))
	r.wantQuiet(1, first.at, "after a report for an agent whose run is over,")
	// Control: the same agent with its run ordered again is told at once.
	r.registry.Ordered(r.worker, taskway.Run{Generation: r.generation, PodUID: "pod-1"})
	told := r.wantToldAtOnce("judge-ordered-again", time.Now().UnixMilli(), first.at, first.at.Add(taskNoticeFirstRepeat))
	judgeWantNotice(t, told, r.session)
}

// Item 3: a report while a message is being sent. The message that is out went before the report, so it can be lost.
func TestJudgeDeliveryReadyAReportWhileAMessageIsSentSaysItAgain(t *testing.T) {
	t.Parallel()
	entered, release := make(chan time.Time, 1), make(chan struct{})
	done := t.Context().Done()
	r := newJudgeReadyRig(t, judgeReadyAgent{hook: func(try int) error {
		if try == 2 {
			entered <- time.Now()
			select {
			case <-release:
			case <-done:
			}
		}
		return nil
	}})
	first := r.first()
	r.wantAcked(r.report(r.subject, "judge-before-send", r.session, time.Now().UnixMilli()))
	sending := testwait.Receive(t, "the second message goes out", entered)
	r.wantAcked(r.report(r.subject, "judge-during-send", r.session, time.Now().UnixMilli()))
	time.Sleep(300 * time.Millisecond)
	close(release)
	released := time.Now()
	second, ok := r.waitSent(2, judgeAtOnce)
	if !ok || second.at.Sub(first.at) >= taskNoticeFirstRepeat {
		t.Fatalf("UNKNOWN: the message that was out when the report came is not recorded (%t at %s)", ok, second.at)
	}
	due := judgeDue(released, sending)
	third, ok := r.waitSent(3, time.Until(due))
	if !ok {
		t.Fatalf("a report that came while a message was out brought no message by %s, %s after the send's end (%d messages)",
			due.Format(time.RFC3339Nano), due.Sub(released), r.sentCount())
	}
	judgeWantNotice(t, third, r.session)
	t.Logf("JUDGE-COUNT: the report during the send brought %d messages after the send's end, the last %s after it, %s after the send began",
		r.sentCount()-2, third.at.Sub(released), third.at.Sub(sending))
	r.wantQuiet(3, third.at, "after the message that the report during the send brought,")
}

// A send that fails (Envoy does not take it, as for a session it does not reach) is said again at once on a report.
func TestJudgeDeliveryReadyAReportAfterAFailedSendSaysItAgain(t *testing.T) {
	t.Parallel()
	r := newJudgeReadyRig(t, judgeReadyAgent{hook: func(try int) error {
		if try == 1 {
			return fmt.Errorf("send the message: listener returned 404: %w", notify.ErrRefused)
		}
		return nil
	}})
	testwait.Eventually(t, "the first send is tried", func() bool { return r.triesCount() >= 1 })
	failed := time.Now()
	if n := r.sentCount(); n != 0 {
		t.Fatalf("UNKNOWN: %d messages reached the agent although the first send failed", n)
	}
	told := r.wantToldAtOnce("judge-after-failure", time.Now().UnixMilli(), failed, failed.Add(taskNoticeFirstRepeat))
	judgeWantNotice(t, told, r.session)
	r.wantQuiet(1, told.at, "after the message that the report brought after the failed send,")
}

// Item 4: a report for an architect that a person stopped: it stays stopped and nothing starts. The report for an
// architect whose session ended starts nothing either. The controls are the agent_message wakes of the same two.
func TestJudgeDeliveryReadyStartsNoArchitect(t *testing.T) {
	t.Parallel()
	r := newJudgeReadyRig(t, judgeReadyAgent{read: true})
	stopped := r.seedClaimOf(judgeProject, "LEGION-12", claim.RoleArchitect, "ses-architect-stopped", 7)
	r.seedClaimOf(judgeProject, "LEGION-13", claim.RoleArchitect, "ses-architect-ended", 0)
	r.report(r.subject, "judge-architect-stopped", "ses-architect-stopped", time.Now().UnixMilli())
	r.wantAcked(r.report(r.subject, "judge-architect-ended", "ses-architect-ended", time.Now().UnixMilli()))
	time.Sleep(time.Second)
	if starts := r.architectStarts("LEGION-12") + r.architectStarts("LEGION-13"); starts != 0 {
		t.Errorf("reports that messages reach two architects again queued %d starts, want none", starts)
	}
	if state, row := r.claimRow(stopped); state != "queued" || row != 7 {
		t.Errorf("the stopped architect is %s with the stop row %d after the report, want queued with 7", state, row)
	}
	if marks := r.marks("judge-architect-stopped") + r.marks("judge-architect-ended"); marks != 2 {
		t.Errorf("control: the two reports left %d marks, want two, so the daemon applied them", marks)
	}
	wake := func(id, session string) uint64 {
		return r.publish(r.subject, judgeEnvelope(id, fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, session, time.Now().UnixMilli())))
	}
	wake("judge-message-stopped", "ses-architect-stopped")
	r.wantAcked(wake("judge-message-ended", "ses-architect-ended"))
	if starts := r.architectStarts("LEGION-13"); starts != 1 {
		t.Errorf("control: a message to the architect whose session ended queued %d starts, want one", starts)
	}
	if starts := r.architectStarts("LEGION-12"); starts != 0 {
		t.Errorf("control: a message to the stopped architect queued %d starts, want none", starts)
	}
}

// A turn that ends while a notice is out brings the next one forward, and the send's end keeps that (shorten).
func TestJudgeDeliveryReadyATurnEndWhileANoticeIsSentStands(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.passes(20 * time.Minute)
	if len(rig.sent) < 3 {
		t.Fatalf("UNKNOWN: %d notices in 20 minutes, want the growing gap to have run", len(rig.sent))
	}
	send, shortened := rig.notices.send, false
	rig.notices.send = func(ctx context.Context, msg notify.Message) error {
		if !shortened {
			shortened = true
			rig.notices.shorten(rig.token)
		}
		return send(ctx, msg)
	}
	for i := 0; i < 3600 && !shortened; i++ {
		rig.at = rig.at.Add(time.Second)
		rig.pass()
	}
	if !shortened {
		t.Fatal("UNKNOWN: no notice went out in an hour, so no turn ended while one was out")
	}
	sentAt, before := rig.at, len(rig.sent)
	rig.at = sentAt.Add(taskNoticeFirstRepeat - time.Second)
	rig.pass()
	if len(rig.sent) != before {
		t.Fatalf("a notice went out %s after the one during which the turn ended, before the first repeat", taskNoticeFirstRepeat-time.Second)
	}
	rig.at = sentAt.Add(taskNoticeFirstRepeat + time.Second)
	rig.pass()
	if len(rig.sent) != before+1 {
		t.Fatalf("the end of a turn while a notice was out was lost: %d notices %s after it, want one", len(rig.sent)-before, taskNoticeFirstRepeat+time.Second)
	}
}
