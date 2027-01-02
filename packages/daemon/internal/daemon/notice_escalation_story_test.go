package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	storyRoot, storyChild, storyClosed = "LEGION-1", "LEGION-2", "LEGION-3"
	storyParentTask                    = "child-task"
	storyWork                          = "work"
	storyCheck                         = "child-lands"
	storyController                    = "ses-controller"
)

type storyPublish struct {
	topic   string
	key     string
	holder  string
	payload any
}

type storyPublisher struct {
	fakeRoleListener
	sup   *supervisor
	mu    sync.Mutex
	tried []storyPublish
}

func (p *storyPublisher) Publish(ctx context.Context, topic, _ string, payload any, key string) (notify.Published, error) {
	return p.answer(ctx, topic, payload, key)
}

func (p *storyPublisher) PublishKept(ctx context.Context, topic, _ string, payload any, key string) (notify.Published, error) {
	return p.answer(ctx, topic, payload, key)
}

func (p *storyPublisher) RoleHolder(ctx context.Context, role string) (notify.Holder, error) {
	if m, ok := p.sup.supervisedMachine(claim.Token(role)); ok {
		if view := m.View(); supervise.SaidReady(view.State) {
			return notify.Holder{Session: view.Session, State: notify.StateLive, Side: notify.Listener}, nil
		}
		return notify.Holder{}, nil
	}
	return p.fakeRoleListener.RoleHolder(ctx, role)
}

func (p *storyPublisher) answer(ctx context.Context, topic string, payload any, key string) (notify.Published, error) {
	role, _ := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	holder, err := p.RoleHolder(ctx, role)
	if err != nil {
		return notify.Published{}, err
	}
	p.mu.Lock()
	p.tried = append(p.tried, storyPublish{topic: topic, key: key, holder: holder.Session, payload: unmarked(payload)})
	p.mu.Unlock()
	if holder.Session == "" {
		return notify.Published{}, fmt.Errorf("publish to %s: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", topic, notify.ErrNoHolder)
	}
	return notify.Published{Holder: holder.Session}, nil
}

func (p *storyPublisher) record() []storyPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.tried)
}

type storyRequest struct {
	method string
	path   string
	query  string
}

type storyRequests struct {
	next     http.RoundTripper
	mu       sync.Mutex
	requests []storyRequest
}

func (l *storyRequests) RoundTrip(req *http.Request) (*http.Response, error) {
	l.mu.Lock()
	l.requests = append(l.requests, storyRequest{method: req.Method, path: req.URL.Path, query: req.URL.RawQuery})
	l.mu.Unlock()
	return l.next.RoundTrip(req)
}

func (l *storyRequests) log() []storyRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests)
}

func (l *storyRequests) forget() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = nil
}

type storyRig struct {
	t         *testing.T
	ctx       context.Context
	board     *scratchDispatch
	pool      *store.Pool
	records   record.Store
	st        *store.Store
	sup       *supervisor
	rt        *fake.Runtime
	clock     *hourClock
	sent      *storyRequests
	client    *dispatch.HTTPClient
	engine    *workflow.Engine
	queue     *taskIssueQueue
	work      *workflowRuntime
	publisher *storyPublisher
	runner    *outbox
	stop      intake.IssueHint
	stopMark  string
	fail      intake.IssueHint
	result    string
	closed    int64
}

func storyIssues(root, child, closed int64) []record.Issue {
	parent := storyRoot
	return []record.Issue{
		{Key: storyRoot, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: lateFailProject, Tree: storyRoot,
			Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: root},
		{Key: storyChild, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: lateFailProject, Tree: storyRoot, Parent: &parent,
			Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: child},
		{Key: storyClosed, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: lateFailProject, Tree: storyRoot, Parent: &parent,
			Title: "Closed child", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", LastDispatchSeq: closed},
	}
}

func newStoryRig(t *testing.T, limit int) *storyRig {
	t.Helper()
	ctx := context.Background()
	r := &storyRig{t: t, ctx: ctx, board: startScratchDispatchOn(t, scratchDispatchOptions{github: parentWaitGitHub(t)})}
	base := r.board.base
	dispatchCallAs(t, base, http.MethodPost, "/api/v2/projects", map[string]string{"key": lateFailProject, "name": "Notice escalation"}, nil, asPerson)
	dispatchCallAs(t, base, http.MethodPatch, "/api/v2/projects/"+lateFailProject, map[string]string{"default_repository": liveRepo}, nil, asPerson)
	for _, issue := range []struct{ key, title, parent string }{{storyRoot, "Root", ""}, {storyChild, "Child", storyRoot}, {storyClosed, "Closed child", storyRoot}} {
		body := map[string]any{"project": lateFailProject, "title": issue.title, "labels": []string{dispatch.LegionLabel}}
		if issue.parent != "" {
			body["parent"] = issue.parent
		}
		var created scratchIssue
		dispatchCallAs(t, base, http.MethodPost, "/api/v1/issues", body, &created, asPerson)
		if created.Key != issue.key {
			t.Fatalf("Dispatch created %q as %s, want %s", issue.title, created.Key, issue.key)
		}
		setDispatchStatus(t, base, created.Key, "in_progress")
	}
	cfg := config.Config{Project: lateFailProject, DispatchURL: base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("sign the daemon in to Dispatch: %v", err)
	}
	r.sent = &storyRequests{next: transport}
	r.client = daemonDispatchClient(cfg, r.sent, "")
	r.plan(storyRoot, dispatch.WorkflowTask{ID: storyParentTask, ChildIssue: storyClosed, Role: "implementer", Type: "implementation",
		Needs: []string{}, Merges: new(false)})
	r.plan(storyChild, dispatch.WorkflowTask{ID: storyWork, Role: "implementer", Type: "implementation", Agent: "implementer",
		Needs: []string{}, Merges: new(false)})
	closeSeq := r.closeWithAFailAfter()

	r.pool = isolatedOutboxPool(t)
	r.records = record.NewStore()
	for _, issue := range storyIssues(r.read(storyRoot).Revision, r.read(storyChild).Revision, closeSeq) {
		putOutboxIssue(t, r.pool, r.records, issue)
	}
	holdSlot(t, r.pool, storyChild)
	r.st = outboxTreeStore(t, r.pool, storyRoot)
	r.startChildWorker()

	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(r.sup, r.st, false)
	r.sup.deps.Limits.LaunchFailures = limit
	r.sup.deps.ExitAwaits = func(context.Context, supervise.Claim) (bool, error) { return false, nil }
	r.clock = r.sup.deps.Clock.(*hourClock)
	r.engine = workflow.New(r.records, workflow.Config{Project: lateFailProject, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	r.work = &workflowRuntime{pool: r.pool, records: r.records, dispatch: r.client, dispatchProject: lateFailProject, engine: r.engine,
		log: quietLogger(), now: r.clock.Now, limits: supervise.Limits{LaunchFailures: limit}}
	r.st.PublishArchitectFailures(limit, r.work.queueArchitectFailure)
	r.queue, err = newTaskIssueQueue(r.work, r.client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	r.queue.offerClosedChildCheckNotice = r.work.offerClosedChildCheckNotice
	r.publisher = &storyPublisher{sup: r.sup}
	registerProjectControllerAs(t, r.pool.Config().ConnString(), lateFailProject, storyController)
	r.publisher.holds(string(claim.ControllerToken("legion")), storyController)
	r.runner = &outbox{log: quietLogger(), pool: r.pool, dispatchProject: lateFailProject, dispatch: r.client, records: r.records, notices: r.publisher,
		supervisor: r.sup, project: "legion", now: r.clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
	recordOutboxWrites(t, r.pool)
	r.sent.forget()
	return r
}

func (r *storyRig) plan(issue string, tasks ...dispatch.WorkflowTask) {
	r.t.Helper()
	if _, err := r.client.PutTaskPlan(r.ctx, issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil {
		r.t.Fatalf("select the plan of %s: %v", issue, err)
	}
}

func (r *storyRig) read(issue string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.ctx, issue)
	if err != nil {
		r.t.Fatalf("read the workflow of %s: %v", issue, err)
	}
	return snapshot
}

func (r *storyRig) slot(issue, id string) (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot) {
	r.t.Helper()
	snapshot := r.read(issue)
	for _, slot := range snapshot.Tasks {
		if slot.ID == id {
			return snapshot, slot
		}
	}
	r.t.Fatalf("%s has no slot for task %s: %+v", issue, id, snapshot.Tasks)
	return snapshot, dispatch.WorkflowTaskSlot{}
}

func (r *storyRig) eventAfter(issue string, after int64, kind string) intake.IssueHint {
	r.t.Helper()
	events, err := r.client.EventsAfter(r.ctx, issue, after)
	if err != nil {
		r.t.Fatalf("read the events of %s after %d: %v", issue, after, err)
	}
	var found intake.IssueHint
	var kinds []string
	for _, raw := range events {
		var event scratchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			r.t.Fatal(err)
		}
		kinds = append(kinds, event.Type)
		if event.Type == kind {
			found = intake.IssueHint{Issue: issue, Event: event.ID, Revision: event.Seq, Kind: event.Type}
		}
	}
	if found.Event == 0 {
		r.t.Fatalf("Dispatch recorded %v on %s after revision %d, want a %s", kinds, issue, after, kind)
	}
	return found
}

func (r *storyRig) closeWithAFailAfter() int64 {
	t, base := r.t, r.board.base
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCallAs(t, base, http.MethodPost, "/api/v1/issues/"+storyClosed+"/artifacts", map[string]any{
		"name": "verification.md", "content": ":::check{#" + storyCheck + " when=\"default_branch\"}\nThe child's work is on the default branch.\n:::\n",
	}, &uploaded, asSession)
	if status, answer := dispatchAnswerWith(t, base, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/reviews",
		map[string]any{"state": "approved"}, signedInAsThePerson); status != http.StatusCreated {
		t.Fatalf("the approval of the verification of %s = %d %s", storyClosed, status, answer)
	}
	result := func(verdict string) string {
		t.Helper()
		status, answer := dispatchAnswerAs(t, base, http.MethodPost, "/api/v1/issues/"+storyClosed+"/results", map[string]any{
			"check": storyCheck, "verdict": verdict, "commit": parentWaitHead,
			"observed":         "The child's work read on the default branch head.",
			"negative_control": "The same read before the child's work found none of it.",
		}, asPerson)
		var recorded struct {
			Result struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" {
			t.Fatalf("record the %s of %s on %s = %d %s", verdict, storyCheck, storyClosed, status, answer)
		}
		return recorded.Result.ID
	}
	result("pass")
	open := r.read(storyClosed)
	closed, err := r.client.RequestClose(r.ctx, storyClosed, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: open.Revision})
	if state, readErr := r.client.ReadCloseState(r.ctx, storyClosed); err != nil || readErr != nil || closed.Outcome != "closed" ||
		state.State != "closed" || state.Disposition != "verified" {
		t.Fatalf("the daemon's close of %s = %+v, %v; Dispatch shows %+v, %v; want a verified close", storyClosed, closed, err, state, readErr)
	}
	closeHint := r.eventAfter(storyClosed, open.Revision, "issue.closed")
	r.closed = closeHint.Event
	r.result = result("fail")
	r.fail = r.eventAfter(storyClosed, closeHint.Revision, "result.recorded")
	t.Logf("Dispatch closed %s as verified at event %d (revision %d), and a person recorded the fail %s at event %d (revision %d)",
		storyClosed, closeHint.Event, closeHint.Revision, r.result, r.fail.Event, r.fail.Revision)
	return closeHint.Revision
}

func (r *storyRig) startChildWorker() {
	t := r.t
	t.Helper()
	process := newIssueRig(t)
	process.sup.store, process.sup.deps.Store, process.sup.deps.Specs = r.st, r.st, custodyPlacementSpecs{}
	process.sup.deps.TaskClaim = r.st.HasTaskClaim
	launcher := &workflowRuntime{pool: r.pool, bootStore: r.st, dispatch: r.client, dispatchProject: lateFailProject, projectID: "legion",
		log: quietLogger(), now: time.Now, records: r.records, outbox: &outbox{supervisor: process.sup}}
	for _, why := range []string{"take the task", "launch its worker"} {
		if err := launcher.applyTaskSnapshot(r.ctx, r.read(storyChild), r.client, nil); err != nil {
			t.Fatalf("the daemon's read of %s to %s: %v", storyChild, why, err)
		}
	}
	snapshot, slot := r.slot(storyChild, storyWork)
	attempt, found := taskAttemptOf(snapshot, slot.Attempt)
	launch, held, err := r.st.LatestTaskLaunch(r.ctx, storyChild, slot.Key, slot.Attempt)
	if !found || len(attempt.Launches) != 1 || err != nil || !held || launch.ProcessLocator == nil {
		t.Fatalf("the worker of %s holds attempt %+v (found %t) and local launch %+v (held %t, %v); want one launch with its process",
			storyChild, attempt, found, launch, held, err)
	}
	status, answer := dispatchAnswerAs(t, r.board.base, http.MethodPost, "/api/v2/issues/"+storyChild+"/tasks/"+url.PathEscape(slot.Key)+"/release/close",
		map[string]string{"team_run": slot.TeamRun, "attempt": slot.Attempt}, asPerson)
	if status != http.StatusOK {
		t.Fatalf("the person's stop of task %s of %s = %d %s", storyWork, storyChild, status, answer)
	}
	_, stopped := r.slot(storyChild, storyWork)
	if stopped.ClosedAt == nil || stopped.ReleaseID == "" || stopped.Attempt != slot.Attempt {
		t.Fatalf("after the person's stop task %s of %s is %+v; want it closed under a release of Dispatch, with attempt %s", storyWork, storyChild, stopped, slot.Attempt)
	}
	r.stopMark = storyChild + "/stopped/" + stopped.Key + "/" + stopped.ReleaseID
	events, err := r.client.EventsAfter(r.ctx, storyChild, snapshot.Revision)
	if err != nil || len(events) == 0 {
		t.Fatalf("read the events of the stop of %s: %d events, %v", storyChild, len(events), err)
	}
	var last scratchEvent
	if err := json.Unmarshal(events[len(events)-1], &last); err != nil {
		t.Fatal(err)
	}
	r.stop = intake.IssueHint{Issue: storyChild, Event: last.ID, Revision: last.Seq, Kind: last.Type}
	t.Logf("a person stopped task %s of %s while its worker held launch %d of attempt %s: Dispatch event %d (%s) at revision %d, release %s",
		storyWork, storyChild, launch.Launch, slot.Attempt, last.ID, last.Type, last.Seq, stopped.ReleaseID)
}

func (r *storyRig) architect(issue, session string) *supervise.Machine {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, claim.RoleArchitect)
	c, err := r.st.AdmitClaim(r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: storyRoot, Issue: issue, Role: claim.RoleArchitect,
		State: supervise.StateReady, Generation: 1, Session: session, SessionFile: doorSessionFile(session), Locator: pluginTestLocator(token),
		LastReady: r.clock.Now().Add(-time.Minute)})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.sup.restore(r.ctx, []supervise.Claim{c}); err != nil {
		r.t.Fatal(err)
	}
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("the supervisor holds no architect claim of %s", issue)
	}
	return m
}

func (r *storyRig) end(m *supervise.Machine) error {
	r.t.Helper()
	c := m.Claim()
	err := m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now()}})
	testwait.Returns(r.t, "the decisions in flight of "+string(c.Token)+" to end", m.Wait)
	return err
}

func (r *storyRig) boot(m *supervise.Machine, session string) {
	r.t.Helper()
	c := m.Claim()
	r.sup.deps.Conns.(*fake.Conns).Register(c.Token, fake.NewConn())
	handleAll(r.t, m,
		supervise.StreamHello{Claim: c.Token, Generation: c.Generation},
		supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: session, SessionFile: doorSessionFile(session)},
		supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: session})
}

func (r *storyRig) tick(ticks int) {
	r.t.Helper()
	for range ticks {
		if err := r.runner.RunOnce(runCtx(r.t)); err != nil {
			r.t.Fatalf("run the outbox: %v", err)
		}
		for _, m := range r.sup.supervised() {
			testwait.Returns(r.t, "the decisions in flight of "+string(m.Published().Token)+" to end", m.Wait)
		}
		r.clock.pass(2 * time.Minute)
	}
}

func (r *storyRig) rows() []record.OutboxRow {
	r.t.Helper()
	return r.rowsIn("outbox")
}

func (r *storyRig) queuedRows() []record.OutboxRow {
	r.t.Helper()
	return r.rowsIn("outbox_written")
}

func (r *storyRig) rowsIn(table string) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, payload from `+table+` where `+notStateRows+` order by id`)
	if err != nil {
		r.t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		err := row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
		return out, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return written
}

func (r *storyRig) stopFromDispatch() error {
	return r.queue.reconcile(r.ctx, r.stop)
}

func (r *storyRig) failFromDispatch() error {
	hint := r.fail
	if err := r.queue.reconcile(r.ctx, hint); err != nil {
		return err
	}
	fact, err := intake.ReadTaskIssueFact(r.ctx, r.client.IssueEvent, hint)
	if err != nil {
		return err
	}
	return store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.engine.Apply(ctx, tx, fact)
		return err
	})
}

func (r *storyRig) rowIDs() []int64 {
	r.t.Helper()
	var ids []int64
	for _, row := range r.rows() {
		ids = append(ids, row.ID)
	}
	return ids
}

func (r *storyRig) podTroubleRows(issue string) int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from processed_events where source in ($1, $2) and (event_id = $3 or starts_with(event_id, $3 || '/'))`,
		record.PodStartFailedSource, record.PodTriesStoppedSource, issue).Scan(&rows); err != nil {
		r.t.Fatal(err)
	}
	return rows
}

func (r *storyRig) askOrWrite() []storyRequest {
	var found []storyRequest
	for _, req := range r.sent.log() {
		if req.method != http.MethodGet || strings.Contains(req.path, "/asks") {
			found = append(found, req)
		}
	}
	return found
}

func (r *storyRig) asks() map[string][]scratchAsk {
	r.t.Helper()
	held := map[string][]scratchAsk{}
	for _, issue := range []string{storyRoot, storyChild, storyClosed} {
		var asks []scratchAsk
		dispatchCall(r.t, r.board.base, http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", nil, &asks)
		if len(asks) != 0 {
			held[issue] = asks
		}
	}
	return held
}

func storyNotice(p storyPublish) record.Notice {
	notice, _ := p.payload.(record.Notice)
	return notice
}

func storyRowOf(p storyPublish) int64 {
	row, _, _, _ := record.ParseOutboxKey(p.key)
	return row
}

func storyFailureCount(notice record.Notice) int {
	if !record.LaunchesFailing(notice) || notice.Failure == nil {
		return 0
	}
	return notice.Failure.LaunchFailures.Count
}

func storyControllerNotice(p storyPublish, root claim.Token) bool {
	notice := storyNotice(p)
	return notice.Kind == "worker-died" && notice.Failure == nil && notice.TaskFinished == nil && strings.Contains(notice.Reason, string(root))
}

func storyTrace(t *testing.T, tried []storyPublish) string {
	t.Helper()
	var lines []string
	for _, p := range tried {
		notice := storyNotice(p)
		lines = append(lines, fmt.Sprintf("row %d %s to %s taken by %q", storyRowOf(p), notice.Kind, strings.TrimPrefix(p.topic, notify.RoleTopicPrefix), p.holder))
	}
	return "[" + strings.Join(lines, "; ") + "]"
}

// Two obligations come in through an isolated Dispatch: a person's stop of a task whose worker holds a
// launch on a child, owed to the child's architect, and a fail a person recorded after the verified
// close of another child of the root, owed to the root's architect.
// The first session of each architect ends while both are still queued. The child's architect starts
// a fresh session; the root's architect fails its starts past the launch failure limit, is held and
// tried again after each hour, and at last starts a fresh session. Each obligation waits and reaches
// the fresh session of its own architect with the identity Dispatch gave it. The controller hears
// once that the root's architect cannot start, no Dispatch ask is made, and nothing else reaches it.
func TestTwoDispatchObligationsReachTheFreshSessionOfTheirOwnArchitectAndTheControllerHearsOnce(t *testing.T) {
	t.Parallel()
	const limit = 2
	r := newStoryRig(t, limit)
	root := r.architect(storyRoot, "ses-root-1")
	child := r.architect(storyChild, "ses-child-1")
	rootToken, childToken := root.Claim().Token, child.Claim().Token
	rootTopic, childTopic := architectTopic(t, storyRoot), architectTopic(t, storyChild)
	controllerTopic := notify.RoleTopicPrefix + string(claim.ControllerToken("legion"))
	stopMark := r.stopMark

	if err := r.stopFromDispatch(); err != nil {
		t.Fatalf("the task worker could not read the stopped task of %s from Dispatch: %v", storyChild, err)
	}
	if err := r.failFromDispatch(); err != nil {
		t.Fatalf("the task worker could not read the fail recorded on the closed child %s from Dispatch: %v", storyClosed, err)
	}
	var stopRow, failRow int64
	queued := r.rows()
	for _, row := range queued {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		switch value := payload.(type) {
		case record.Notice:
			if row.Issue == storyChild && value.TaskFinished != nil && value.TaskFinished.Mark == stopMark && value.TaskFinished.Ended == "stopped" {
				stopRow = row.ID
			}
		case record.ClosedChildCheckNotice:
			proof := value.Proof
			if row.Issue == storyClosed && proof.Parent == storyRoot && proof.ResultID == r.result && proof.ResultEvent == r.fail.Event &&
				proof.CloseEvent == r.closed {
				failRow = row.ID
			}
		}
	}
	if len(queued) != 2 || stopRow == 0 || failRow == 0 {
		t.Fatalf("the two Dispatch reads queued %+v; want exactly two obligations: the stop of %s marked %s for its own architect, "+
			"and the fail of the closed child %s with Dispatch result %s (event %d) for the root's architect", queued, storyChild, stopMark, storyClosed,
			r.result, r.fail.Event)
	}
	if tried := r.publisher.record(); len(tried) != 0 {
		t.Fatalf("before any session ended the outbox published %s; want the two obligations still unsettled", storyTrace(t, tried))
	}

	r.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session", childToken, runtime.ErrSessionFileMissing)})
	if err := r.end(child); err != nil {
		t.Fatalf("end the first session of %s's architect: %v", storyChild, err)
	}
	if c := child.Claim(); c.State != supervise.StateLaunching || c.Session != "" || !slices.Contains(r.rowIDs(), stopRow) {
		t.Fatalf("after its first session ended %s's architect is %s on session %q with rows %v; want a fresh start launching and the stop (row %d) unsettled",
			storyChild, c.State, c.Session, r.rowIDs(), stopRow)
	}
	failed := fake.SpawnResult{Err: errors.New("529 overloaded")}
	r.rt.ScriptResume(failed, failed, failed, failed, failed,
		fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session", rootToken, runtime.ErrSessionFileMissing)})
	called := len(r.rt.Calls())
	_ = r.end(root)
	var attempts []string
	sessionFiles := map[string]bool{}
	attempted := func(stage string, want int) {
		t.Helper()
		launches := launchesSince(r.rt, rootToken, called)
		called = len(r.rt.Calls())
		for _, launch := range launches {
			attempts = append(attempts, launch.Method)
			if launch.Method == "Resume" {
				sessionFiles[launch.Spec.ResumeSessionFile] = true
			}
		}
		if len(launches) != want {
			t.Fatalf("%s the root's architect was started %d times (%v so far); want %d starts", stage, len(launches), attempts, want)
		}
	}
	held := func(stage string, failures int) supervise.WakeWaiting {
		t.Helper()
		c, waiting := root.Claim(), root.View().WakeWaiting
		if c.State != supervise.StateLaunching || c.Failure != "" || c.Budgets.LaunchFailures != failures || waiting == nil || waiting.Kind != supervise.WakeLaunchHeld {
			t.Fatalf("%s the root's architect is %s (failure %q) with %d failed launches, waiting on %+v; want it launching again later, "+
				"with %d failed launches and no end, as an architect is never given up", stage, c.State, c.Failure, c.Budgets.LaunchFailures, waiting, failures)
		}
		return *waiting
	}
	attempted("after its first session ended", 1)
	hold := held("after its first session ended", limit)
	if c := root.Claim(); c.Session != "ses-root-1" || !slices.Contains(r.rowIDs(), failRow) {
		t.Fatalf("after its first session ended the root's architect keeps session %q with rows %v; want its session kept for a resume and the fail (row %d) unsettled",
			c.Session, r.rowIDs(), failRow)
	}
	if told := controllerNoticesOf(t, r.pool, storyRoot); told != 1 {
		t.Fatalf("after the root's architect failed %d launches %d controller notices are queued for %s; want one", limit, told, storyRoot)
	}

	r.tick(3)
	kept := r.rowIDs()
	for _, p := range r.publisher.record() {
		if p.holder != "" && p.topic != controllerTopic || p.topic == controllerTopic && !storyControllerNotice(p, rootToken) {
			t.Fatalf("while neither architect had a session the outbox delivered %s; want each obligation to wait for its own architect",
				storyTrace(t, r.publisher.record()))
		}
	}
	if !slices.Contains(kept, stopRow) || !slices.Contains(kept, failRow) {
		t.Fatalf("while neither architect had a session the outbox settled obligations: rows %v are left of the stop %d and the fail %d, after %s; "+
			"want both kept until their architects have a session", kept, stopRow, failRow, storyTrace(t, r.publisher.record()))
	}
	for _, row := range r.queuedRows() {
		if row.Kind != record.OutboxKindNotice && row.Kind != record.OutboxKindControllerNotice {
			t.Fatalf("while neither architect had a session the outbox gave up on an obligation and queued %s row %d for %s: %s; "+
				"want the obligation kept for its architect's next session with nothing given up", row.Kind, row.ID, row.Issue, row.Payload)
		}
	}

	r.boot(child, "ses-child-2")
	r.tick(2)
	var stopTaken []storyPublish
	for _, p := range r.publisher.record() {
		if notice := storyNotice(p); notice.TaskFinished != nil && notice.TaskFinished.Mark == stopMark && p.holder != "" {
			stopTaken = append(stopTaken, p)
		}
	}
	if len(stopTaken) != 1 || stopTaken[0].topic != childTopic || stopTaken[0].holder != "ses-child-2" || storyRowOf(stopTaken[0]) != stopRow ||
		slices.Contains(r.rowIDs(), stopRow) {
		t.Fatalf("after %s's architect started session ses-child-2 the stop marked %s was delivered as %s with rows %v left; "+
			"want it delivered once, from row %d, to ses-child-2 on %s", storyChild, stopMark, storyTrace(t, stopTaken), r.rowIDs(), stopRow, childTopic)
	}

	for release, failures := range []int{2 * limit, 3 * limit} {
		stage := fmt.Sprintf("after the hold of its failed launches ended a %s time", []string{"first", "second"}[release])
		r.clock.passTheHold(hold.At)
		testwait.Returns(t, "the start of the root's architect after its hold", root.Wait)
		attempted(stage, limit)
		hold = held(stage, failures)
		r.tick(1)
	}
	if len(sessionFiles) != 1 || !sessionFiles[doorSessionFile("ses-root-1")] || slices.ContainsFunc(attempts, func(m string) bool { return m != "Resume" }) {
		t.Fatalf("the root's failed starts were %v over session files %v; want each a resume of ses-root-1's session file", attempts, sessionFiles)
	}
	if asked := r.askOrWrite(); len(asked) != 0 {
		t.Fatalf("while the root's architect kept failing the daemon sent Dispatch %+v; want no ask to a person and no write", asked)
	}
	if held := r.asks(); len(held) != 0 {
		t.Fatalf("while the root's architect kept failing Dispatch came to hold the asks %+v; want no ask to a person", held)
	}
	if pods := r.podTroubleRows(storyRoot); pods != 0 {
		t.Fatalf("the failed starts of the root's architect recorded %d failures or stops of its pod; want its pod counted as healthy", pods)
	}
	if rows := r.rowIDs(); !slices.Contains(rows, failRow) {
		t.Fatalf("after %d failed starts of the root's architect the rows %v are left; want the closed child's fail (row %d) still kept", len(attempts), rows, failRow)
	}

	r.clock.passTheHold(hold.At)
	testwait.Returns(t, "the start of the root's architect after its last hold", root.Wait)
	attempted("after the hold ended a third time", 2)
	if want := append(slices.Repeat([]string{"Resume"}, 1+2*limit+1), "Spawn"); !slices.Equal(attempts, want) {
		t.Fatalf("the root's architect was started as %v; want %v: resumes that fail past the limit of %d, then a fresh session", attempts, want, limit)
	}
	r.boot(root, "ses-root-2")
	r.tick(4)
	var failTaken []storyPublish
	var counts []int
	for _, p := range r.publisher.record() {
		if p.holder == "" {
			continue
		}
		notice := storyNotice(p)
		switch {
		case notice.Kind == record.ClosedCheckFailedNotice:
			failTaken = append(failTaken, p)
		case p.topic == rootTopic && storyFailureCount(notice) > 0:
			if p.holder != "ses-root-2" {
				t.Fatalf("the failing launches of the root's architect were delivered as %s; want them read by its fresh session ses-root-2", storyTrace(t, []storyPublish{p}))
			}
			counts = append(counts, storyFailureCount(notice))
		}
	}
	if len(failTaken) != 1 || failTaken[0].topic != rootTopic || failTaken[0].holder != "ses-root-2" || storyRowOf(failTaken[0]) != failRow ||
		!strings.Contains(storyNotice(failTaken[0]).Reason, r.result) {
		t.Fatalf("after the root's architect started session ses-root-2 the closed child's fail was delivered as %s; "+
			"want it delivered once, from row %d and naming Dispatch result %s, to ses-root-2 on %s", storyTrace(t, failTaken), failRow, r.result, rootTopic)
	}
	slices.Sort(counts)
	if !slices.Equal(counts, []int{limit, 2 * limit, 3 * limit}) {
		t.Fatalf("the fresh session of the root's architect read failing launches of %v; want %v, one for each crossing of the limit", counts, []int{limit, 2 * limit, 3 * limit})
	}
	if rows := r.rows(); len(rows) != 0 {
		t.Fatalf("after both architects have fresh sessions the outbox still holds %+v; want every obligation delivered", rows)
	}

	var toController []storyPublish
	for _, p := range r.publisher.record() {
		switch p.topic {
		case rootTopic, childTopic:
		case controllerTopic:
			toController = append(toController, p)
		default:
			t.Fatalf("the outbox published to %s (%s); want only the two architects and the controller", p.topic, storyTrace(t, []storyPublish{p}))
		}
	}
	if len(toController) != 1 || toController[0].holder != storyController || !storyControllerNotice(toController[0], rootToken) {
		t.Fatalf("the controller was sent %s; want exactly one notice, taken by %s, that the root's architect %s cannot start, and no obligation of an issue",
			storyTrace(t, toController), storyController, rootToken)
	}
	if asked := r.askOrWrite(); len(asked) != 0 {
		t.Fatalf("over the whole run the daemon sent Dispatch %+v; want no ask to a person and no write", asked)
	}
	if held := r.asks(); len(held) != 0 {
		t.Fatalf("over the whole run Dispatch came to hold the asks %+v; want no ask to a person", held)
	}
}
