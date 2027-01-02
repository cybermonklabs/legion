package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type tmiRig struct {
	t        *testing.T
	ctx      context.Context
	board    *scratchDispatch
	client   *dispatch.HTTPClient
	pool     *store.Pool
	records  record.Store
	st       *store.Store
	sup      *supervisor
	rt       *fake.Runtime
	runner   *outbox
	w        *workflowRuntime
	queue    *taskIssueQueue
	admitted []intake.Handler
	tokens   map[string]claim.Token
	halt     context.CancelFunc
	reads    *tmiHeldReads

	parent, sibling, other, child, queued, warm string
}

type tmiHeldReads struct {
	next  http.RoundTripper
	mu    sync.Mutex
	hold  map[string]func()
	taken map[string]bool
}

func (h *tmiHeldReads) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := h.next.RoundTrip(req)
	if err != nil || req.Method != http.MethodGet {
		return resp, err
	}
	h.mu.Lock()
	var then func()
	for key, held := range h.hold {
		if req.URL.Path == "/api/v2/issues/"+key+"/workflow" {
			then, h.taken[key] = held, true
			delete(h.hold, key)
		}
	}
	h.mu.Unlock()
	if then == nil {
		return resp, nil
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	then()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

func (h *tmiHeldReads) holdWorkflow(key string, then func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hold[key] = then
}

func (h *tmiHeldReads) tookWorkflow(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.taken[key]
}

func newTmiRig(t *testing.T, childOfParent bool) *tmiRig {
	t.Helper()
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)})
	scratchProject(t, board.base, "LEGION", gcRepo)
	cfg := config.Config{Project: "LEGION", DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("settle the daemon's Dispatch credential: %v", err)
	}
	reads := &tmiHeldReads{next: transport, hold: map[string]func(){}, taken: map[string]bool{}}
	r := &tmiRig{t: t, ctx: ctx, board: board, client: daemonDispatchClient(cfg, reads, ""), pool: isolatedOutboxPool(t),
		records: record.NewStore(), tokens: map[string]claim.Token{}, reads: reads}
	r.parent = r.open("A parent a person parks", "", true)
	r.sibling = r.open("A child that stays beneath it", r.parent, false)
	r.other = r.open("Another root", "", true)
	under := r.other
	if childOfParent {
		under = r.parent
	}
	r.child = r.open("A child a writer moves", under, false)
	return r
}

func (r *tmiRig) open(title, parent string, legion bool) string {
	r.t.Helper()
	body := map[string]any{"project": "LEGION", "title": title}
	if legion {
		body["labels"] = []string{dispatch.LegionLabel}
	}
	if parent != "" {
		body["parent"] = parent
	}
	var created scratchIssue
	dispatchCallAs(r.t, r.board.base, http.MethodPost, "/api/v1/issues", body, &created, asPerson)
	dispatchCallAs(r.t, r.board.base, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]string{"status": "in_progress"}, nil, asPerson)
	return created.Key
}

func (r *tmiRig) row(key string) dispatch.Issue {
	r.t.Helper()
	row, err := r.client.IssueRow(r.ctx, key)
	if err != nil {
		r.t.Fatalf("read %s from Dispatch: %v", key, err)
	}
	return row
}

func (r *tmiRig) write(key string, fields map[string]any) intake.IssueHint {
	r.t.Helper()
	before := r.row(key).LastSeq
	dispatchCallAs(r.t, r.board.base, http.MethodPatch, "/api/v1/issues/"+key, fields, nil, asPerson)
	for _, event := range scratchEventsOf(r.t, r.board.base, key) {
		if event.Seq <= before || event.Type != "issue.updated" {
			continue
		}
		var payload struct {
			Status            string   `json:"status"`
			Changed           []string `json:"changed"`
			LegionLabelChange string   `json:"legion_label_change"`
			StatusRights      *bool    `json:"status_rights"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			r.t.Fatalf("decode Dispatch event %d of %s: %v", event.ID, key, err)
		}
		moved := slices.Contains(payload.Changed, "status")
		return intake.IssueHint{Issue: key, Event: event.ID, Revision: event.Seq, Kind: event.Type,
			ParentChanged: slices.Contains(payload.Changed, "parent"),
			Lifecycle: payload.LegionLabelChange == "removed" ||
				moved && (intake.TaskIssueParked(payload.Status) || payload.Status == "todo") ||
				!moved && payload.Status == "backlog" && payload.StatusRights != nil && *payload.StatusRights}
	}
	r.t.Fatalf("Dispatch holds no update of %s after revision %d", key, before)
	return intake.IssueHint{}
}

func (r *tmiRig) seed() {
	t := r.t
	t.Helper()
	trees := map[string]string{r.parent: r.parent, r.sibling: r.parent, r.other: r.other, r.child: r.other}
	if parent := r.row(r.child).Parent; parent != nil && *parent == r.parent {
		trees[r.child] = r.parent
	}
	keys := []string{r.parent, r.sibling, r.other, r.child}
	for _, key := range keys {
		row := r.row(key)
		putOutboxIssue(t, r.pool, r.records, record.Issue{Key: key, Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo, Project: "LEGION",
			Tree: trees[key], Title: row.Title, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: row.Rank, LastDispatchSeq: row.LastSeq, HandedOver: key == trees[key], Parent: row.Parent})
	}
	if r.queued != "" {
		row := r.row(r.queued)
		putOutboxIssue(t, r.pool, r.records, record.Issue{Key: r.queued, Tree: r.parent, Project: "LEGION", Title: row.Title, Parent: row.Parent,
			Ancestry: []string{r.child, r.parent}, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: row.Rank,
			LastDispatchSeq: row.LastSeq, Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo})
	}
	slotted, roots := []string{r.parent, r.other}, []string{r.parent, r.other}
	if r.warm != "" {
		row := r.row(r.warm)
		putOutboxIssue(t, r.pool, r.records, record.Issue{Key: r.warm, Tree: r.warm, Project: "LEGION", Title: row.Title, Parent: row.Parent,
			Ancestry: []string{r.parent}, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: row.Rank,
			HandedOver: true, LastDispatchSeq: row.LastSeq, Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo})
		slotted, roots = append(slotted, r.warm), append(roots, r.warm)
	}
	for index, key := range slotted {
		if _, err := r.pool.Exec(r.ctx, `insert into slots (issue, index, admitted_at) values ($1, $2, now())`, key, index); err != nil {
			t.Fatalf("admit %s: %v", key, err)
		}
	}
	members := []string{r.sibling, r.child}
	if r.queued != "" {
		members = append(members, r.queued)
	}
	for _, key := range members {
		if _, err := r.pool.Exec(r.ctx, `insert into flow_runs (project, issue, began_at, began_by) values ('LEGION', $1, now(), 'admission')`, key); err != nil {
			t.Fatalf("open the flow run of %s: %v", key, err)
		}
	}
	r.st = outboxTreeStore(t, r.pool, roots...)
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	r.sup.deps.Store = r.st
	r.runner = &outbox{dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: r.sup, trees: r.st, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), notices: &outboxPublisher{}, now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}}}
	r.runner.releaseOutsideForTeam = func(ctx context.Context, row record.OutboxRow, mayClose bool) error {
		return r.w.releaseExecutingTeamTasks(ctx, row, mayClose)
	}
	for _, key := range keys {
		r.tokens[key] = mustClaimToken(t, key, claim.RoleImplementer)
		launchedClaimAs(t, r.sup, trees[key], key, claim.RoleImplementer, "ses-"+key, r.tokens[key])
	}
	if r.warm != "" {
		r.launchArchitect(r.warm)
	}
	r.start()
}

func (r *tmiRig) start() {
	t := r.t
	t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: r.pool, bootStore: r.st, dispatch: r.client, dispatchProject: "LEGION", projectID: "legion", records: r.records,
		engine: engine, outbox: r.runner, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, r.client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.admitted = admit.Handlers(r.records, "LEGION", engine, admit.New(r.records, engine, 1, "LEGION", quietLogger()))
	queue.life, queue.lifecycleHandlers = life, r.admitted
	w.taskIssues = queue
	r.w, r.queue, r.halt = w, queue, cancel
}

func (r *tmiRig) read(hint intake.IssueHint) {
	r.t.Helper()
	for attempt := 1; ; attempt++ {
		done := make(chan error, 1)
		if r.queue.offer(r.ctx, hint, func(err error) { done <- err }) {
			select {
			case err := <-done:
				if err != nil {
					r.t.Fatalf("the issue worker's read of %s (kind %q, event %d, revision %d): %v", hint.Issue, hint.Kind, hint.Event, hint.Revision, err)
				}
			case <-time.After(time.Minute):
				r.t.Fatalf("the issue worker did not finish its read of %s (kind %q, event %d) within a minute", hint.Issue, hint.Kind, hint.Event)
			}
			r.settle()
			return
		}
		if attempt == 3 {
			r.t.Fatalf("the issue worker refused the read of %s three times", hint.Issue)
		}
		r.settle()
	}
}

func (r *tmiRig) settle() {
	r.t.Helper()
	testwait.WithinPolling(r.t, time.Minute, testwait.Poll, "the issue worker to finish every read it was given or woke", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func (r *tmiRig) fromTheStream(hint intake.IssueHint) {
	t := r.t
	t.Helper()
	raw, found, err := r.client.IssueEvent(r.ctx, hint.Issue, hint.Event)
	if err != nil || !found {
		t.Fatalf("read the stored event %d of %s: found %t, %v", hint.Event, hint.Issue, found, err)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", hint.Issue, raw)
	if err != nil {
		t.Fatalf("decode the stored event %d of %s: %v", hint.Event, hint.Issue, err)
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		t.Fatalf("the stored event %d of %s decodes as %T, want an issue event", hint.Event, hint.Issue, fact)
	}
	prepared, err := r.w.prepareRepository(r.ctx, issue)
	if err != nil {
		t.Fatalf("prepare the event %d of %s: %v", hint.Event, hint.Issue, err)
	}
	result, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", intake.DispatchEventID(hint.Event), prepared, r.admitted...)
	if err != nil || result.Refusal != nil || result.Defect != nil {
		t.Fatalf("apply the event %d of %s: %+v, %v", hint.Event, hint.Issue, result, err)
	}
	r.settle()
}

func (r *tmiRig) run(key string) {
	t := r.t
	t.Helper()
	r.runner.drain(context.Background(), key, []record.OutboxKind{record.OutboxKindSupervise, record.OutboxKindIssueSuspend})
	rows, err := r.pool.Query(r.ctx, `select issue || ' ' || kind || ' ' || coalesce(payload->>'op', '') || ': ' || last_error
		from outbox where kind in ('supervise', 'issue_suspend') and issue = $1 and next_at <= now() order by id`, key)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("rows of %s left after the launcher ran them: %q", key, left)
	}
}

func (r *tmiRig) ends(key string) int {
	token, n := r.tokens[key], 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			n++
		}
	}
	for _, call := range r.rt.CallsOf("Release") {
		if call.Released.Claim == token {
			n++
		}
	}
	return n
}

func (r *tmiRig) alive(key string) bool {
	r.t.Helper()
	machine, found := r.sup.Machine(r.tokens[key])
	if !found {
		r.t.Fatalf("the launcher holds no machine for %s", key)
	}
	loc := machine.Claim().Locator
	if loc == nil {
		return false
	}
	observed, err := r.rt.Probe(r.ctx, *loc)
	return err == nil && observed.Kind == runtime.Alive
}

func (r *tmiRig) walk(key string) []string {
	r.t.Helper()
	var below []string
	for next := []string{key}; len(next) != 0; next = next[1:] {
		children, err := r.client.ListChildren(r.ctx, next[0])
		if err != nil {
			r.t.Fatalf("list the children of %s: %v", next[0], err)
		}
		for _, child := range children {
			below = append(below, child.Key)
			next = append(next, child.Key)
		}
	}
	return below
}

func (r *tmiRig) keys() []string {
	return []string{r.child, r.sibling, r.parent, r.other}
}

func (r *tmiRig) requireRunning(stage string) {
	r.t.Helper()
	for _, key := range r.keys() {
		if !r.alive(key) || r.ends(key) != 0 {
			r.t.Fatalf("premise: %s: %s's original agent is alive=%t with %d ends", stage, key, r.alive(key), r.ends(key))
		}
	}
}

func (r *tmiRig) runAll() {
	r.t.Helper()
	for _, key := range r.keys() {
		r.run(key)
	}
}

func (r *tmiRig) requireEnded(stage string, keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		if got := r.ends(key); got == 0 || r.alive(key) {
			r.t.Errorf("%s: the launcher ended %s's original agent %d times and it is alive=%t, want it ended", stage, key, got, r.alive(key))
		}
	}
}

func (r *tmiRig) queueRoot() {
	r.t.Helper()
	var created scratchIssue
	dispatchCallAs(r.t, r.board.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LEGION", "title": "A root directly beneath the child a writer moves",
		"parent": r.child, "labels": []string{dispatch.LegionLabel}}, &created, asPerson)
	dispatchCallAs(r.t, r.board.base, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]string{"status": "in_progress"}, nil, asPerson)
	r.queued = created.Key
}

func (r *tmiRig) stopRows(key string) []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id || ' ' || kind || ' ' || coalesce(payload->>'op', '') from outbox
		where issue = $1 and (kind = 'issue_suspend' or kind = 'supervise' and payload->>'op' <> 'start') order by id`, key)
	if err != nil {
		r.t.Fatalf("read the stop rows of %s: %v", key, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the stop rows of %s: %v", key, err)
	}
	return held
}

func (r *tmiRig) requireUnder(stage, key, parent string) {
	r.t.Helper()
	if row := r.row(key); row.Parent == nil || *row.Parent != parent {
		r.t.Fatalf("%s: Dispatch shows %s beneath %v, want it beneath %s", stage, key, row.Parent, parent)
	}
}

func (r *tmiRig) warmRoot() {
	r.t.Helper()
	r.warm = r.open("A root that runs beneath P", r.parent, true)
}

func (r *tmiRig) launchArchitect(key string) {
	t := r.t
	t.Helper()
	token := mustClaimToken(t, key, claim.RoleArchitect)
	machine, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
		Role: claim.RoleArchitect, State: supervise.StateQueued, ServingGeneration: 1})
	if err != nil {
		t.Fatalf("create the architect of %s: %v", key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("start the architect of %s: %v", key, err)
	}
	readyClaimAs(t, r.sup, token, claim.RoleArchitect, "ses-"+key)
	r.tokens[key] = token
}

func (r *tmiRig) launches(token claim.Token) []string {
	var trees []string
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			trees = append(trees, call.Spec.Tree)
		}
	}
	return trees
}

// TestAParentsStopFollowsWhatDispatchPlacesBeneathItNotTheDaemonsRecords runs on a scratch Dispatch
// with the launcher on a fake runtime. A parent P holds a staying child S, a root Q stands apart, and
// a child C, beneath one of them, is moved by an authorized Dispatch writer to the other. Each of P, S,
// Q and C runs an agent the launcher started. A person then parks P, and the launcher runs the rows of
// each issue. The stop ends the original agents of P and of what Dispatch places beneath P, and stops
// nothing else, whatever the daemon's records place beneath P. In the third case a root R directly
// beneath C, which the daemon records in P's tree, has a start written for that tree: it takes work
// while C stays beneath P, and none once a writer moves C beneath Q or a person parks R. In the last
// case a root R runs its own tree beneath P
// and a writer moves it beneath Q, whose notice the daemon never takes: after a restart, the end of R's
// original architect starts one process of the same claim in R's tree, and none while Dispatch's
// workflow and R's row disagree or Dispatch holds a stop on R.
func TestAParentsStopFollowsWhatDispatchPlacesBeneathItNotTheDaemonsRecords(t *testing.T) {
	t.Parallel()
	t.Run("a child of Q moved beneath S, so only Dispatch places it beneath P", func(t *testing.T) {
		t.Parallel()
		r := newTmiRig(t, false)
		r.seed()
		r.requireRunning("before the move")

		move := r.write(r.child, map[string]any{"parent": r.sibling})
		r.read(move)
		r.fromTheStream(move)
		const moved = "after the writer moved the child beneath S"
		if !slices.Contains(r.walk(r.parent), r.child) {
			t.Fatalf("%s: Dispatch does not place %s beneath P", moved, r.child)
		}
		r.requireRunning(moved)

		r.read(r.write(r.parent, map[string]any{"status": "backlog"}))
		r.runAll()
		const stopped = "after the person parked P and the launcher ran the rows of the stop"
		if got := r.ends(r.child); got == 0 || r.alive(r.child) {
			t.Errorf("%s: the launcher ended %s's original agent %d times and it is alive=%t, want it ended: Dispatch places it beneath %s, beneath P",
				stopped, r.child, got, r.alive(r.child), r.sibling)
		}
		r.requireEnded(stopped, r.sibling, r.parent)
		if got := r.ends(r.other); got != 0 || !r.alive(r.other) {
			t.Errorf("%s: the agent of %s, the parent the child left, took %d ends and is alive=%t, want it running untouched", stopped, r.other, got, r.alive(r.other))
		}
	})
	t.Run("a child of P moved beneath Q, with P's stop taken from Dispatch's current row after a restart", func(t *testing.T) {
		t.Parallel()
		r := newTmiRig(t, true)
		r.seed()
		r.requireRunning("before the move")

		r.write(r.child, map[string]any{"parent": r.other})
		r.halt()
		park := r.write(r.parent, map[string]any{"status": "backlog"})
		r.write(r.parent, map[string]any{"title": "A parent a person parks, then renames"})
		if _, err := r.pool.Exec(r.ctx, `update issues set last_dispatch_seq = $2 where key = $1`, r.parent, park.Revision); err != nil {
			t.Fatalf("move the daemon's cursor of %s to its park at revision %d: %v", r.parent, park.Revision, err)
		}
		r.start()
		shown := r.row(r.parent).LastSeq
		r.read(intake.IssueHint{Issue: r.parent, Reload: true, Revision: shown})
		read := fmt.Sprintf("stop:%s:%d", r.parent, shown)
		if taken, err := intake.Applied(r.ctx, r.pool, taskStopReadSource, []string{read}); err != nil || !taken[read] {
			t.Fatalf("premise: after the restart read P at revision %d, with its cursor at the park: the stop taken from that read is applied=%t (%v), want it applied with no Dispatch event",
				shown, taken[read], err)
		}
		const recovered = "after the restart took P's backlog from Dispatch's current row, with no event past the daemon's cursor and the child's events held"
		if walked := r.walk(r.parent); slices.Contains(walked, r.child) || !slices.Contains(walked, r.sibling) {
			t.Fatalf("%s: Dispatch places %v beneath P, want %s and not %s", recovered, walked, r.sibling, r.child)
		}
		r.runAll()
		const stopped = "after the launcher ran the rows of the recovered stop"
		if got := r.ends(r.child); got != 0 || !r.alive(r.child) {
			t.Errorf("%s: the launcher ended %s's original agent %d times and it is alive=%t, want it running: Dispatch places it beneath %s, outside P",
				stopped, r.child, got, r.alive(r.child), r.other)
		}
		r.requireEnded(stopped, r.parent, r.sibling)
		if got := r.ends(r.other); got != 0 || !r.alive(r.other) {
			t.Errorf("%s: the agent of %s took %d ends and is alive=%t, want it running untouched", stopped, r.other, got, r.alive(r.other))
		}
	})
	t.Run("a root directly beneath a child of P, recorded in P's tree, whose start the older wire carries", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			moved, parked bool
		}{
			{name: "a writer moves the child beneath Q", moved: true},
			{name: "the child stays beneath P"},
			{name: "a person parks the root", parked: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newTmiRig(t, true)
				r.queueRoot()
				r.seed()
				r.requireRunning("before the start")
				switch {
				case tc.moved:
					r.write(r.child, map[string]any{"parent": r.other})
					const moved = "after the writer moved the child, with the root directly beneath it, beneath Q"
					r.requireUnder(moved, r.child, r.other)
					r.requireUnder(moved, r.queued, r.child)
				case tc.parked:
					r.read(r.write(r.queued, map[string]any{"status": "backlog"}))
				}
				if got := readIssue(t, r.pool, r.queued); got == nil || got.Tree != r.parent {
					t.Fatalf("premise: before the start the daemon records %s as %+v, want it in the tree of P", r.queued, got)
				}

				r.tokens[r.queued] = mustClaimToken(t, r.queued, claim.RoleImplementer)
				enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.queued,
					record.SuperviseRequest{Op: "start", Tree: r.parent, Role: claim.RoleImplementer, Generation: 1}, time.Now()))
				r.runner.drain(context.Background(), r.queued, []record.OutboxKind{record.OutboxKindSupervise})
				started := r.launches(r.tokens[r.queued])
				const ran = "after the launcher took the start of the root that the older wire wrote for the tree of P"
				switch {
				case tc.moved && len(started) != 0:
					t.Errorf("%s: the start of %s launched processes in the trees %q, want none: Dispatch places %s beneath %s, beneath Q",
						ran, r.queued, started, r.queued, r.child)
				case tc.parked && len(started) != 0:
					t.Errorf("%s: the start of %s launched processes in the trees %q, want none: a person parked %s", ran, r.queued, started, r.queued)
				case !tc.moved && !tc.parked && (len(started) != 1 || started[0] != r.parent):
					t.Errorf("%s: the start of %s launched processes in the trees %q, want one, in the tree of P: Dispatch still places %s beneath %s, beneath P",
						ran, r.queued, started, r.queued, r.child)
				}
				if tc.moved {
					r.requireUnder(ran, r.queued, r.child)
					r.requireUnder(ran, r.child, r.other)
				}
			})
		}
	})
	t.Run("a root running beneath P, moved beneath Q by a writer whose notice the daemon never took", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			mixed, stop bool
		}{
			{name: "Dispatch's workflow and the root's row agree"},
			{name: "a write to the root comes between Dispatch's workflow read and its row", mixed: true},
			{name: "Dispatch holds a stop on the root", stop: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newTmiRig(t, true)
				r.warmRoot()
				r.seed()
				r.requireRunning("before the move")
				token := r.tokens[r.warm]
				machine, found := r.sup.Machine(token)
				if !found || machine.Claim().ServingGeneration != 1 || !r.alive(r.warm) {
					t.Fatalf("premise: before the move the architect of %s is found=%t and alive=%t, want it running and serving generation 1", r.warm, found, r.alive(r.warm))
				}

				r.write(r.warm, map[string]any{"parent": r.other})
				r.halt()
				r.start()
				r.read(intake.IssueHint{Issue: r.warm, Reload: true, Revision: r.row(r.warm).LastSeq})
				const recovered = "after the restart read R, whose move beneath Q reached the daemon by no notice"
				r.requireUnder(recovered, r.warm, r.other)
				if got := readIssue(t, r.pool, r.warm); got == nil || got.Tree != r.warm {
					t.Fatalf("%s: the daemon records %s as %+v, want it the root of its own tree", recovered, r.warm, got)
				}
				stored, found, err := r.st.ReadClaim(r.ctx, token)
				if err != nil || !found || stored.Tree != r.warm || stored.Issue != r.warm {
					t.Fatalf("%s: the store holds the architect claim %s as tree %q, issue %q (found %t, %v), want it in the tree of %s and not of P",
						recovered, token, stored.Tree, stored.Issue, found, err, r.warm)
				}

				r.sup.deps.CheckProcessStart = r.w.checkProcessStart
				switch {
				case tc.stop:
					r.write(r.warm, map[string]any{"status": "backlog"})
				case tc.mixed:
					r.reads.holdWorkflow(r.warm, func() { r.write(r.warm, map[string]any{"status": "backlog"}) })
				}
				before := len(r.launches(token))
				ended := *machine.Claim().Locator
				err = machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: time.Now()}})
				machine.Wait()
				for deadline := time.Now().Add(15 * time.Second); len(r.launches(token)) == before && time.Now().Before(deadline); {
					time.Sleep(testwait.Poll)
				}
				machine.Wait()
				started := r.launches(token)[before:]
				const ran = "after the original architect of R ended and the launcher retried its claim"
				switch {
				case tc.mixed && len(started) != 0:
					t.Errorf("%s: the launcher started %d processes of %s's original claim, want none: Dispatch's workflow read (taken=%t) and the newer row of %s disagree on its revision",
						ran, len(started), r.warm, r.reads.tookWorkflow(r.warm), r.warm)
				case tc.stop && len(started) != 0:
					t.Errorf("%s: the launcher started %d processes of %s's original claim, want none: Dispatch holds %s in backlog",
						ran, len(started), r.warm, r.warm)
				case !tc.mixed && !tc.stop && (len(started) != 1 || started[0] != r.warm):
					t.Errorf("%s: the launcher started processes of %s's original claim in the trees %q (the end answered %v), want one, in the tree of %s",
						ran, r.warm, started, err, r.warm)
				}
				if held := machine.Claim(); held.Token != token || held.Tree != r.warm {
					t.Errorf("%s: the launcher holds %s's architect as claim %s in tree %s, want the original claim %s in the tree of %s",
						ran, r.warm, held.Token, held.Tree, token, r.warm)
				}
			})
		}
	})
}
