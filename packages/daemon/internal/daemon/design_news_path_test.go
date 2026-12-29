package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	pathRoot       = "LEGION-800"
	pathChild      = "LEGION-801"
	pathGrandchild = "LEGION-802"
	pathDoc        = "artifact-800"
)

type pathMember struct {
	key, parent, title string
	at                 phase.Phase
}

type pathRow struct {
	id      int64
	kind    record.OutboxKind
	issue   string
	payload record.OutboxPayload
}

type newsPathRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	runner    *outbox
	sup       *supervisor
	rt        *fake.Runtime
	conns     *fake.Conns
	client    *changeSetDispatch
	notices   *outboxPublisher
	root      string
	seen      map[int64]pathRow
	marks     int64
	skew      atomic.Int64
}

func newNewsPathRig(t *testing.T, approved int, members ...pathMember) *newsPathRig {
	t.Helper()
	return newNewsPathRigOn(t, nil, approved, members...)
}

func newNewsPathRigOn(t *testing.T, defaults []stepplan.Step, approved int, members ...pathMember) *newsPathRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	steps := config.DesignGateRootIssues.Steps()
	answers := &workflowRuntime{pool: pool, records: records, gatedSteps: steps, dispatchProject: "LEGION", log: quietLogger()}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, DefaultSteps: defaults}, quietLogger(), answers.workflowCore)
	r := &newsPathRig{t: t, ctx: context.Background(), pool: pool, records: records, engine: engine,
		admission: admit.New(records, engine, len(members), "LEGION", quietLogger()), client: &changeSetDispatch{},
		notices: &outboxPublisher{}, root: members[0].key, seen: map[int64]pathRow{}, marks: 10}
	keys := make([]string, len(members))
	for i, member := range members {
		r.member(member, i)
		keys[i] = member.key
	}
	r.inTx(func(tx pgx.Tx) error {
		return records.PutGate(r.ctx, tx, record.DesignGate{Issue: r.root, Step: record.DesignStepSpec, ArtifactID: pathDoc,
			LatestVersion: approved, ApprovedVersion: new(approved), ApprovedMark: record.EventMark{Seq: r.marks}, EverOpened: true})
	})
	holdSlot(t, pool, keys...)
	st := outboxTreeStore(t, pool, r.root)
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	answers.engine, answers.handlers = engine, []intake.Handler{engine, r.admission}
	r.sup.deps.Store = st
	r.sup.deps.StepStands, r.sup.deps.RootHears = answers.stepStands, answers.rootHears
	r.sup.deps.RootTask, r.sup.deps.DesignNews = answers.rootTask, answers.designNews
	r.conns = r.sup.deps.Conns.(*fake.Conns)
	r.runner = &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: r.sup, trees: st,
		dispatch: r.client, notices: r.notices, handlers: []intake.Handler{engine, r.admission}, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), gatedSteps: steps,
		now:           func() time.Time { return time.Now().Add(time.Duration(r.skew.Load())) },
		owedDelivered: answers.owedTaskDelivered,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + r.root}, nil
			},
		},
		corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Duration(r.skew.Load())) },
	}
	return r
}

func (r *newsPathRig) inTx(write func(pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(_ context.Context, tx pgx.Tx) error { return write(tx) }); err != nil {
		r.t.Fatalf("write the record: %v", err)
	}
}

func pathHead(key string) string { return "head-" + strings.ToLower(key) }

func (r *newsPathRig) member(m pathMember, i int) {
	r.t.Helper()
	issue := record.Issue{Key: m.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: r.root, Title: cmp.Or(m.title, m.key), Phase: m.at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: fmt.Sprintf("A%d", i), LastDispatchSeq: 1}
	if m.parent != "" {
		issue.Parent = &m.parent
	}
	putOutboxIssue(r.t, r.pool, r.records, issue)
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.PutPullRequest(r.ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: m.key, Repo: "acme/widgets",
			Number: 800 + i, Branch: "legion/" + m.key, HeadSHA: pathHead(m.key), CheckedHead: pathHead(m.key),
			MergeState: record.MergeStateClean, Failing: []string{}}); err != nil {
			return err
		}
		role := recordtest.LineRole(m.at)
		if role == "" || role == claim.RoleArchitect {
			return nil
		}
		row := record.PhaseRow{Issue: m.key, Role: role, Claim: mustClaimToken(r.t, m.key, role)}
		if role == claim.RoleReviewer {
			row.Decision = &record.ReviewDecision{State: "approved", Head: pathHead(m.key)}
		}
		return r.records.PutPhase(r.ctx, tx, row)
	})
}

func (r *newsPathRig) told(issue string, audience record.DesignAudience, version int) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.RaiseTold(r.ctx, tx, issue, audience, "", raisedTo(map[record.DesignStep]int{record.DesignStepSpec: version}), time.Now())
	})
}

func raisedTo(versions map[record.DesignStep]int) []record.NewsItem {
	items := make([]record.NewsItem, 0, len(versions))
	for step, version := range versions {
		items = append(items, record.NewsItem{Step: step, To: version})
	}
	return items
}

func (r *newsPathRig) holderAgent(issue string) claim.Agent {
	r.t.Helper()
	stands := readIssue(r.t, r.pool, issue)
	if stands == nil || len(stands.Running) == 0 {
		return ""
	}
	return stands.Running[0].RunsAsAgent
}

func (r *newsPathRig) toldOf(issue string, audience record.DesignAudience) record.DesignTold {
	r.t.Helper()
	agent := r.holderAgent(issue)
	var rows []record.DesignTold
	r.inTx(func(tx pgx.Tx) error {
		var err error
		rows, err = r.records.TreeTold(r.ctx, tx, r.root)
		return err
	})
	return record.ToldRow(rows, issue, audience, agent)
}

func (r *newsPathRig) wantTold(when, issue string, audience record.DesignAudience, version int, owed bool) {
	r.t.Helper()
	row := r.toldOf(issue, audience)
	if took, known := row.Took(record.DesignStepSpec); !known || took != version || row.OpeningOwed != owed {
		r.t.Fatalf("%s: %s's %s took version %d (known %t) owing the opening %t, want version %d owing it %t",
			when, issue, audience, took, known, row.OpeningOwed, version, owed)
	}
}

func (r *newsPathRig) wantGateRevision(step record.DesignStep, artifact string, latest, approved int) {
	r.t.Helper()
	var gate record.DesignGate
	r.inTx(func(tx pgx.Tx) error {
		gates, err := r.records.GatesOf(r.ctx, tx, r.root)
		gate = gates[step]
		return err
	})
	gotApproved := 0
	if gate.ApprovedVersion != nil {
		gotApproved = *gate.ApprovedVersion
	}
	if gate.ArtifactID != artifact || gate.LatestVersion != latest || gotApproved != approved {
		r.t.Fatalf("%s gate = %+v, approved version %d, want artifact %s, latest version %d and approved version %d",
			step, gate, gotApproved, artifact, latest, approved)
	}
}

func (r *newsPathRig) wantWorkUnchanged(from, to int, unchanged bool) {
	r.t.Helper()
	pair := record.VersionPair{ArtifactID: pathDoc, From: from, To: to}
	var changes record.DesignChanges
	r.inTx(func(tx pgx.Tx) error {
		recorded, err := r.records.DesignChangesOf(r.ctx, tx, []record.VersionPair{pair})
		changes = recorded[pair]
		return err
	})
	if changes.State != record.DesignChangesRead || changes.DecisionOnly != !unchanged || changes.Unchanged != unchanged ||
		len(changes.Sections) != 0 || len(changes.Blocks) != 0 {
		r.t.Fatalf("changes for %+v = %+v, want a read with decision-only %t, unchanged %t and no changed sections or blocks",
			pair, changes, !unchanged, unchanged)
	}
}

func (r *newsPathRig) dispatchEvent(kind intake.DispatchArtifactKind, version int) {
	r.t.Helper()
	r.marks++
	fact := intake.DispatchArtifact{Key: r.root, ArtifactID: pathDoc, Kind: kind, Version: version, Mark: record.EventMark{Seq: r.marks}}
	if kind == intake.DispatchArtifactApproved {
		fact.Actor = dispatch.Actor{Kind: "user", ID: "alice"}
	}
	applyFact(r.t, r.pool, "dispatch", fmt.Sprintf("artifact-%s-%d-%d", kind, version, r.marks), fact, r.engine, r.admission)
}

func (r *newsPathRig) complete(key string) {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, key)
	role := recordtest.LineRole(issue.Phase)
	fact := intake.HandoffComplete{Generation: issue.Generation, Issue: key, Role: role, Claim: mustClaimToken(r.t, key, role), Summary: "done",
		Commit: pathHead(key)}
	if word, _, _ := phase.Handoff(issue.Phase); word != "" {
		fact.HandoffRecord, fact.HandoffVersion = fmt.Sprintf("%s-%d", word, issue.Generation), 1
	}
	if role == claim.RoleTester {
		fact.Verdict = "pass"
	}
	applyCompletion(r.t, r.pool, fmt.Sprintf("complete-%s-%s-%d", key, issue.Phase, issue.Generation), fact, r.engine, r.admission)
}

func (r *newsPathRig) completeThroughTheRoute(machine *supervise.Machine, verdict string) (int, string) {
	r.t.Helper()
	held := machine.Claim()
	issue := readIssue(r.t, r.pool, held.Issue)
	word, _, _ := phase.Handoff(issue.Phase)
	grants := credential.New(nil)
	handoffs := &fleetHandoffs{handoffs: map[string]dispatch.Handoff{}}
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: r.sup, Project: "legion", DispatchProject: "LEGION",
		Pool: r.pool, Handlers: []intake.Handler{r.engine, r.admission}, Completions: completionRunner(r.pool, r.engine),
		Record: r.records, Grants: grants, Dispatch: handoffs,
		Log: quietLogger(),
	}).Handler
	grant, err := grants.Mint(held)
	if err != nil {
		r.t.Fatalf("mint the grant %s completes with: %v", held.Token, err)
	}
	body, err := json.Marshal(api.HandoffCompleteRequest{GrantID: grant.ID, Summary: "the work is done", Verdict: verdict,
		Report: handoffs.report(word, held.Session)})
	if err != nil {
		r.t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/legion/v1/handoff/complete", bytes.NewReader(body)))
	return recorder.Code, strings.TrimSpace(recorder.Body.String())
}

func (r *newsPathRig) observe() []pathRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, payload from outbox order by id`)
	if err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	var held []pathRow
	for rows.Next() {
		var row pathRow
		var kind string
		var payload []byte
		if err := rows.Scan(&row.id, &kind, &row.issue, &payload); err != nil {
			r.t.Fatalf("read the outbox: %v", err)
		}
		row.kind = record.OutboxKind(kind)
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: row.kind, Issue: row.issue,
			Payload: json.RawMessage(payload), NextAt: time.Now()})
		if err != nil {
			r.t.Fatalf("decode outbox row %d: %v", row.id, err)
		}
		row.payload = decoded
		r.seen[row.id] = row
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	return held
}

func (r *newsPathRig) held(match func(pathRow) bool) []pathRow {
	r.t.Helper()
	var found []pathRow
	for _, row := range r.observe() {
		if match(row) {
			found = append(found, row)
		}
	}
	return found
}

func (r *newsPathRig) run(match func(pathRow) bool) []pathRow {
	r.t.Helper()
	rows := r.held(match)
	for _, row := range rows {
		if err := r.runner.runRow(r.ctx, record.OutboxRow{ID: row.id, Kind: row.kind, Issue: row.issue}); err != nil {
			r.t.Fatalf("run outbox row %d (%s of %s): %v", row.id, row.kind, row.issue, err)
		}
	}
	return rows
}

func (r *newsPathRig) holdTaskLaunches() {
	r.t.Helper()
	holdWorkerLaunches(r.t, r.ctx, r.pool, nil)
}

func (r *newsPathRig) still(row pathRow) (bool, int) {
	r.t.Helper()
	var attempts int
	err := r.pool.QueryRow(r.ctx, `select attempts from outbox where id = $1`, row.id).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0
	}
	if err != nil {
		r.t.Fatalf("read outbox row %d: %v", row.id, err)
	}
	return true, attempts
}

func (r *newsPathRig) later(d time.Duration) { r.skew.Add(int64(d)) }

func ofKind(kind record.OutboxKind) func(pathRow) bool {
	return func(row pathRow) bool { return row.kind == kind }
}

func startOf(issue string, role claim.Role, newsOnly bool) func(pathRow) bool {
	return func(row pathRow) bool {
		request, ok := row.payload.(record.SuperviseRequest)
		return ok && row.issue == issue && request.Op == "start" && request.Role == role && request.News == newsOnly
	}
}

func addressedTo(issue string, role claim.Role, token claim.Token) func(pathRow) bool {
	return func(row pathRow) bool {
		switch payload := row.payload.(type) {
		case record.RoleMessage:
			return payload.Role == string(token)
		case record.SuperviseRequest:
			return row.issue == issue && payload.Role == role
		case record.HookPrompt:
			return row.issue == issue && payload.Role == role
		}
		return false
	}
}

func (r *newsPathRig) lastRowID() int64 {
	r.t.Helper()
	r.observe()
	var last int64
	for id := range r.seen {
		last = max(last, id)
	}
	return last
}

func (r *newsPathRig) seenSince(mark int64, match func(pathRow) bool) []pathRow {
	r.t.Helper()
	r.observe()
	var found []pathRow
	for _, id := range slices.Sorted(maps.Keys(r.seen)) {
		if row := r.seen[id]; id > mark && match(row) {
			found = append(found, row)
		}
	}
	return found
}

func (r *newsPathRig) connect(issue string, role claim.Role) (*supervise.Machine, *fake.Conn) {
	r.t.Helper()
	return connectWorker(r.t, r.ctx, r.sup, issue, role)
}

func connectWorker(t *testing.T, ctx context.Context, sup *supervisor, issue string, role claim.Role) (*supervise.Machine, *fake.Conn) {
	t.Helper()
	token := mustClaimToken(t, issue, role)
	machine, found := sup.Machine(token)
	if !found {
		t.Fatalf("no claim of %s's %s to connect: its start created none", issue, role)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	generation := machine.Claim().Generation
	session := fmt.Sprintf("ses-%s-%s", strings.ToLower(issue), role)
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: "/tmp/" + session + ".jsonl",
			CapabilityHash: []byte("capability-of-" + session)},
		supervise.RequestReady{Claim: token, Generation: generation, Session: session},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T of %s: %v", ev, token, err)
		}
	}
	return machine, conn
}

func (r *newsPathRig) delivered(machine *supervise.Machine) supervise.Delivery {
	r.t.Helper()
	return deliveredTask(r.t, machine)
}

func deliveredTask(t *testing.T, machine *supervise.Machine) supervise.Delivery {
	t.Helper()
	testwait.Eventually(t, "the task of "+string(machine.Claim().Token)+" to reach its agent", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	return *machine.Claim().Pending
}

func (r *newsPathRig) startTurn(machine *supervise.Machine) {
	r.t.Helper()
	held := machine.Claim()
	if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: held.Token, DeliveryID: held.Pending.ID}); err != nil {
		r.t.Fatalf("start the turn of %s on %s: %v", held.Token, held.Pending.ID, err)
	}
	if confirmed := machine.Claim().Pending; confirmed == nil || confirmed.ConfirmedAt.IsZero() {
		r.t.Fatalf("the turn's start left %s holding %+v, want its task confirmed", held.Token, confirmed)
	}
}

func ownTurn(ctx context.Context, t *testing.T, machine *supervise.Machine, token claim.Token) {
	t.Helper()
	if held := machine.Claim(); held.Pending != nil {
		t.Fatalf("%s holds %+v, want nothing before a turn of the agent's own: the case's own premise", token, held.Pending)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start a turn of %s's own: %v", token, err)
	}
	if state := machine.Claim().State; state != supervise.StateWorking {
		t.Fatalf("%s is %s after a turn of its own began, want working", token, state)
	}
}

func promptsAfter(conn *fake.Conn, skip int) []fake.Prompt {
	return conn.Prompts()[skip:]
}

func (r *newsPathRig) publishedTo(token claim.Token) []string {
	var bodies []string
	for _, published := range r.notices.publishes() {
		if published.topic == notify.RoleTopicPrefix+string(token) {
			bodies = append(bodies, published.message)
		}
	}
	return bodies
}

func (r *newsPathRig) publishGateMessage(issue string, token claim.Token, artifact string, versions ...int) {
	r.t.Helper()
	before := len(r.notices.publishes())
	rows := r.run(ofKind(record.OutboxKindRoleMessage))
	var queued []int64
	for _, row := range rows {
		if row.issue == issue && row.payload.(record.RoleMessage).Role == string(token) {
			queued = append(queued, row.id)
		}
	}
	var published []int64
	for _, message := range r.notices.publishes()[before:] {
		if message.topic != notify.RoleTopicPrefix+string(token) {
			continue
		}
		id, _, _, ok := record.ParseOutboxKey(message.key)
		if !ok {
			r.t.Fatalf("role publication to %s = %+v, want an outbox ID", token, message)
		}
		wantGateNotice(r.t, message.message, artifact, versions...)
		published = append(published, id)
	}
	if len(queued) != 1 || !slices.Equal(published, queued) {
		r.t.Fatalf("gate event queued %v and published %v to %s, want exactly one message with the queued ID", queued, published, token)
	}
}

func wantGateNotice(t *testing.T, message, artifact string, versions ...int) []string {
	t.Helper()
	for _, paragraph := range strings.Split(message, "\n\n") {
		if !strings.Contains(paragraph, artifact) {
			continue
		}
		numbers := strings.FieldsFunc(paragraph, func(r rune) bool { return r < '0' || r > '9' })
		if !slices.ContainsFunc(versions, func(version int) bool {
			return !slices.Contains(numbers, strconv.Itoa(version))
		}) {
			return numbers
		}
	}
	t.Fatalf("gate notice = %q, want document %s and versions %v together", message, artifact, versions)
	return nil
}

func TestATesterThatCompletesInTheTurnItsNewsWaitsBehindLeavesThatNewsToTheReviewersStart(t *testing.T) {
	t.Parallel()
	const title, section = "widget backlog review", "load envelope boundary"
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, title: title, at: phase.Implementing})
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Sections: []dispatch.SectionChange{{Heading: section, Change: dispatch.ChangeChanged}}}, nil
	}
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	testerToken := mustClaimToken(t, pathRoot, claim.RoleTester)

	r.complete(pathRoot)
	if got := r.run(startOf(pathRoot, claim.RoleTester, false)); len(got) != 1 {
		t.Fatalf("the tester's start rows = %d, want the one the implementer's completion wrote", len(got))
	}
	tester, testerConn := r.connect(pathRoot, claim.RoleTester)
	phaseTask := r.delivered(tester)
	r.startTurn(tester)

	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.holdTaskLaunches()
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the approval = %d, want the one the opening queued", len(got))
	}
	newsStarts := r.run(startOf(pathRoot, claim.RoleTester, true))
	if len(newsStarts) != 1 {
		t.Fatalf("the tester's news-only starts = %d, want the one the reconcile queued", len(newsStarts))
	}
	if still, attempts := r.still(newsStarts[0]); !still || attempts != 1 {
		t.Fatalf("the tester's news-only start after its run is held %t on %d attempts, want it waiting on its backoff behind the turn", still, attempts)
	}
	held := tester.Claim()
	if held.State != supervise.StateWorking || held.Pending == nil || held.Pending.ID != phaseTask.ID || held.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the tester after its news-only start = %s holding %+v, want it still in its turn on its phase task: a task of news alone takes no task's place", held.State, held.Pending)
	}
	if sent := testerConn.Prompts(); len(sent) != 1 || sent[0].DeliveryID != phaseTask.ID {
		t.Fatalf("the tester's prompts = %+v, want its phase task alone: no task goes into a running turn", sent)
	}

	if status, body := r.completeThroughTheRoute(tester, "pass"); status != http.StatusOK {
		t.Fatalf("the tester's completion = %d %s, want 200", status, body)
	}
	if issue := readIssue(t, r.pool, pathRoot); issue.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after the tester's completion, want reviewing", pathRoot, issue.Phase)
	}

	endTurn(r.ctx, t, tester, testerToken)
	if pending := tester.Claim().Pending; pending != nil {
		t.Fatalf("the tester holds %+v after its turn ended, want its phase task retired", pending)
	}
	r.later(time.Minute)
	r.run(startOf(pathRoot, claim.RoleTester, true))
	if still, _ := r.still(newsStarts[0]); still {
		t.Fatal("the tester's news-only start is still queued after the tester's phase ended, want it finished without acting")
	}
	if pending := tester.Claim().Pending; pending != nil {
		t.Fatalf("the tester holds %+v after its news-only start ran again, want nothing: its phase is over", pending)
	}
	if sent := testerConn.Prompts(); len(sent) != 1 || sent[0].DeliveryID != phaseTask.ID {
		t.Fatalf("the tester's prompts = %+v, want its phase task alone: the news was never sent", sent)
	}
	r.wantTold("after the tester's news-only start finished", pathRoot, record.AudienceHolder, 4, true)

	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move = %d, want the one the move queued", len(got))
	}
	if got := r.held(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 0 {
		t.Fatalf("the reconcile after the move queued %d news-only starts of the reviewer, want none: its phase start carries the news", len(got))
	}
	starts := r.run(startOf(pathRoot, claim.RoleReviewer, false))
	if len(starts) != 1 || starts[0].payload.(record.SuperviseRequest).Entry != 1 {
		t.Fatalf("the reviewer's start rows = %+v, want its one phase start of entry 1", starts)
	}
	reviewer, reviewerConn := r.connect(pathRoot, claim.RoleReviewer)
	sent := r.delivered(reviewer)
	prompted := reviewerConn.Prompts()
	wantNewsPrompt(t, prompted, sent, title, section)
	_, queuedRound, queuedNamed := reviewround.Split(starts[0].payload.(record.SuperviseRequest).Task)
	_, round, named := reviewround.Split(prompted[0].Message)
	queuedRevision := queuedRound[strings.LastIndexByte(queuedRound, ' ')+1:]
	revision := round[strings.LastIndexByte(round, ' ')+1:]
	if !queuedNamed || !named || revision != queuedRevision || !sent.RoundNamed ||
		sent.NewsOnly || sent.Phase != phase.Reviewing || sent.Entry != 1 {
		t.Fatalf("the reviewer got delivery %s for %s entry %d (news-only %t) with review revision %q, want the entry 1 phase task with revision %q at the end",
			sent.ID, sent.Phase, sent.Entry, sent.NewsOnly, revision, queuedRevision)
	}
	news := wantHolderSpecNews(t, sent, pathRoot, 4, 5)
	wantHolderOpening(t, news, pathRoot, r.toldOf(pathRoot, record.AudienceHolder).Opening, false)
	r.wantTold("after the reviewer's task was sent, before its turn took it", pathRoot, record.AudienceHolder, 4, true)
	r.startTurn(reviewer)
	r.wantTold("after the reviewer's turn confirmed its task", pathRoot, record.AudienceHolder, 5, false)
}

func TestANewsTaskComposedWhileTheGateStoodOpenAndSentAfterALaterVersionClosedItSaysClosed(t *testing.T) {
	t.Parallel()
	const (
		section         = "widget load envelope"
		approvedVersion = 5
		closedVersion   = 6
	)
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		heading := "stale workshop minutes"
		if pair == (record.VersionPair{ArtifactID: pathDoc, From: 4, To: approvedVersion}) {
			heading = section
		}
		return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To,
			Sections: []dispatch.SectionChange{{Heading: heading, Change: dispatch.ChangeChanged}}}, nil
	}
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	token := mustClaimToken(t, pathRoot, claim.RoleReviewer)

	r.complete(pathRoot)
	r.run(startOf(pathRoot, claim.RoleReviewer, false))
	reviewer, conn := r.connect(pathRoot, claim.RoleReviewer)
	r.delivered(reviewer)
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	ownTurn(r.ctx, t, reviewer, token)

	r.dispatchEvent(intake.DispatchArtifactVersion, approvedVersion)
	r.dispatchEvent(intake.DispatchArtifactApproved, approvedVersion)
	r.holdTaskLaunches()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	r.wantGateRevision(record.DesignStepSpec, pathDoc, approvedVersion, approvedVersion)
	composed := reviewer.Claim().Pending
	if composed == nil || !composed.DeliveredAt.IsZero() {
		t.Fatalf("the reviewer's news task as composed = %+v, want it held behind the turn", composed)
	}
	opening := r.toldOf(pathRoot, record.AudienceHolder).Opening
	wantHolderOpening(t, wantHolderSpecNews(t, *composed, pathRoot, 4, approvedVersion), pathRoot, opening, false)

	beforeClose := r.lastRowID()
	r.dispatchEvent(intake.DispatchArtifactVersion, closedVersion)
	r.wantGateRevision(record.DesignStepSpec, pathDoc, closedVersion, approvedVersion)
	closed := r.held(func(row pathRow) bool {
		message, ok := row.payload.(record.RoleMessage)
		return row.id > beforeClose && row.issue == pathRoot && ok && message.Role == string(token)
	})
	if len(closed) != 1 {
		t.Fatalf("role messages queued for the reviewer by the gate closing = %+v, want one", closed)
	}
	closedNotice := closed[0].payload.(record.RoleMessage).Body
	endTurn(r.ctx, t, reviewer, token)
	sent := r.delivered(reviewer)
	prompted := promptsAfter(conn, 1)
	wantNewsPrompt(t, prompted, sent, section)
	gateVersions := wantGateNotice(t, prompted[0].Message, pathDoc, closedVersion)
	if slices.Contains(gateVersions, strconv.Itoa(approvedVersion)) {
		t.Fatalf("the reviewer's gate notice names approved revision %d beside closed revision %d, want the approved revision only in the version changes: %q",
			approvedVersion, closedVersion, prompted[0].Message)
	}
	if !slices.Contains(strings.Split(prompted[0].Message, "\n\n"), closedNotice) {
		t.Fatalf("delivery %s did not carry the reviewer's closing notice from outbox row %d:\nwant paragraph %q\nprompt %q",
			sent.ID, closed[0].id, closedNotice, prompted[0].Message)
	}
	if sent.ID != composed.ID {
		t.Fatalf("the reviewer got delivery %s, want the held task %s", sent.ID, composed.ID)
	}
	wantHolderOpening(t, wantHolderSpecNews(t, sent, pathRoot, 4, approvedVersion), pathRoot, opening, true)
	r.wantTold("before the closed-gate task's turn", pathRoot, record.AudienceHolder, 4, false)
	r.startTurn(reviewer)
	r.wantTold("after the closed-gate task's turn", pathRoot, record.AudienceHolder, approvedVersion, false)
}

func TestAnOwedMemberMovedIntoAcceptingIsToldByATaskToItsOwningArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		members   []pathMember
		owner     string
		accepting string
	}{
		{name: "the root architect", owner: pathRoot, accepting: pathChild, members: []pathMember{
			{key: pathRoot, at: phase.Implementing}, {key: pathChild, parent: pathRoot, at: phase.Reviewing}}},
		{name: "a running sub-architect", owner: pathChild, accepting: pathGrandchild, members: []pathMember{
			{key: pathRoot, at: phase.Implementing}, {key: pathChild, parent: pathRoot, at: phase.Implementing},
			{key: pathGrandchild, parent: pathChild, at: phase.Reviewing}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsPathRig(t, 5, tc.members...)
			for _, member := range tc.members {
				if member.key != tc.accepting {
					r.told(member.key, record.AudienceHolder, 5)
				}
			}
			r.told(tc.accepting, record.AudienceHolder, 4)
			r.told(pathRoot, record.AudienceArchitect, 5)
			architects := map[string]*fake.Conn{}
			for _, key := range []string{pathRoot, tc.owner} {
				if _, started := architects[key]; started {
					continue
				}
				enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: pathRoot,
					Role: claim.RoleArchitect, Generation: 1}, time.Now()))
				r.run(startOf(key, claim.RoleArchitect, false))
				_, architects[key] = r.connect(key, claim.RoleArchitect)
			}
			if got := r.held(ofKind(record.OutboxKindDesignChanges)); len(got) != 0 {
				t.Fatalf("design_changes rows before the move = %d, want none: the case's own premise", len(got))
			}

			r.complete(tc.accepting)
			if issue := readIssue(t, r.pool, tc.accepting); issue.Phase != phase.Accepting {
				t.Fatalf("%s stands in %s after its reviewer's completion, want accepting", tc.accepting, issue.Phase)
			}
			reconciles := r.run(ofKind(record.OutboxKindDesignChanges))
			if len(reconciles) != 1 || reconciles[0].issue != pathRoot {
				t.Fatalf("design_changes rows after the move = %+v, want the one the transition queued for the tree", reconciles)
			}
			starts := r.held(func(row pathRow) bool {
				request, ok := row.payload.(record.SuperviseRequest)
				return ok && request.News
			})
			if len(starts) != 1 || starts[0].issue != tc.owner || starts[0].payload.(record.SuperviseRequest).Role != claim.RoleArchitect {
				t.Fatalf("the news-only starts = %+v, want one to the architect of %s", starts, tc.owner)
			}
			r.run(startOf(tc.owner, claim.RoleArchitect, true))

			owner, found := r.sup.Machine(mustClaimToken(t, tc.owner, claim.RoleArchitect))
			if !found {
				t.Fatalf("no claim of %s's architect", tc.owner)
			}
			sent := r.delivered(owner)
			prompted := architects[tc.owner].Prompts()
			if len(prompted) != 1 || prompted[0].DeliveryID != sent.ID {
				t.Fatalf("the owning architect's prompts = %+v, want the news task, once", prompted)
			}
			for _, want := range []string{
				fmt.Sprintf("changed for %s, which you hold in accepting:", tc.accepting),
				fmt.Sprintf("sign %s off with `sign_off`", tc.accepting),
				"version 5, since version 4, which your phase last took",
			} {
				if !strings.Contains(prompted[0].Message, want) {
					t.Fatalf("the owning architect's task = %q, want it to say %q", prompted[0].Message, want)
				}
			}
			if tc.owner != pathRoot {
				if got := architects[pathRoot].Prompts(); len(got) != 0 {
					t.Fatalf("the root architect's prompts = %+v, want none: the running sub-architect owns %s", got, tc.accepting)
				}
			}
			r.wantTold("before the architect's turn took the task", tc.accepting, record.AudienceHolder, 4, false)
			r.startTurn(owner)
			r.wantTold("after the architect's turn confirmed the task", tc.accepting, record.AudienceHolder, 5, false)
		})
	}
}

func TestTheMergersStartIsHeldUntilTheChangeSetOfItsNewsIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		answer   func(record.VersionPair) (dispatch.ArtifactChanges, error)
		attempts int
		state    record.DesignChangesState
		says     []string
	}{
		{name: "recorded read", attempts: 1, state: record.DesignChangesRead, says: []string{`"Design" changed`, `"r2" changed`}},
		{name: "recorded unavailable by a Dispatch without the route", attempts: designChangesAttempts, state: record.DesignChangesUnavailable,
			answer: func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
				return dispatch.ArtifactChanges{}, fmt.Errorf("%w: GET /api/v1/artifacts/%s/changes: 404 NOT_FOUND", dispatch.ErrNoChangesRoute, pair.ArtifactID)
			},
			says: []string{`The change list could not be read: "Dispatch failed`, "dispatch has no changes route"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNewsPathRig(t, 5, pathMember{key: pathRoot, at: phase.Retro})
			r.told(pathRoot, record.AudienceHolder, 4)
			r.told(pathRoot, record.AudienceArchitect, 5)
			r.client.answer = tc.answer
			token := mustClaimToken(t, pathRoot, claim.RoleMerger)

			r.complete(pathRoot)
			if issue := readIssue(t, r.pool, pathRoot); issue.Phase != phase.Merging {
				t.Fatalf("%s stands in %s after the retro's completion, want merging", pathRoot, issue.Phase)
			}
			starts := r.run(startOf(pathRoot, claim.RoleMerger, false))
			if len(starts) != 1 {
				t.Fatalf("the merger's start rows = %d, want the one the move wrote", len(starts))
			}
			if still, attempts := r.still(starts[0]); !still || attempts != 1 {
				t.Fatalf("the merger's start after its run is held %t on %d attempts, want it held and retried once", still, attempts)
			}
			if _, found := r.sup.Machine(token); found || len(r.rt.CallsOf("Spawn")) != 0 {
				t.Fatalf("the merger's held start made a claim (%t) and %d spawns, want neither", found, len(r.rt.CallsOf("Spawn")))
			}

			for attempt := range tc.attempts {
				if attempt > 0 {
					r.later(time.Minute)
				}
				if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
					t.Fatalf("design_changes rows at attempt %d = %d, want the one the move queued", attempt+1, len(got))
				}
			}
			pair := record.VersionPair{ArtifactID: pathDoc, From: 4, To: 5}
			var recorded map[record.VersionPair]record.DesignChanges
			r.inTx(func(tx pgx.Tx) error {
				var err error
				recorded, err = r.records.DesignChangesOf(r.ctx, tx, []record.VersionPair{pair})
				return err
			})
			if changes, held := recorded[pair]; !held || changes.State != tc.state {
				t.Fatalf("the change set of %+v = %+v (recorded %t), want it recorded %s", pair, changes, held, tc.state)
			}

			r.later(time.Minute)
			r.run(startOf(pathRoot, claim.RoleMerger, false))
			if still, _ := r.still(starts[0]); still {
				t.Fatal("the merger's start is still held once the pair is recorded, want it released")
			}
			merger, conn := r.connect(pathRoot, claim.RoleMerger)
			sent := r.delivered(merger)
			prompted := conn.Prompts()
			if len(prompted) != 1 || prompted[0].DeliveryID != sent.ID {
				t.Fatalf("the merger's prompts = %+v, want its task, once", prompted)
			}
			for _, want := range append([]string{starts[0].payload.(record.SuperviseRequest).Task, "version 5, since version 4, which your phase last took"}, tc.says...) {
				if !strings.Contains(prompted[0].Message, want) {
					t.Fatalf("the merger's task = %q, want it to say %q", prompted[0].Message, want)
				}
			}
			r.wantTold("before the merger's turn took its task", pathRoot, record.AudienceHolder, 4, false)
			r.startTurn(merger)
			r.wantTold("after the merger's turn confirmed its task", pathRoot, record.AudienceHolder, 5, false)
		})
	}
}

func oneDeliveryOfTheOpening(t *testing.T, r *newsPathRig, role claim.Role, unchanged bool) {
	t.Helper()
	token := mustClaimToken(t, pathRoot, role)
	if got := r.run(startOf(pathRoot, role, false)); len(got) != 1 {
		t.Fatalf("the %s's start rows = %d, want the one the move wrote", role, len(got))
	}
	holder, conn := r.connect(pathRoot, role)
	r.delivered(holder)
	r.startTurn(holder)
	endTurn(r.ctx, t, holder, token)
	if got := holder.Claim(); got.Pending != nil {
		t.Fatalf("the %s holds %+v after its turn, want nothing: the case's own premise", role, got.Pending)
	}

	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.wantGateRevision(record.DesignStepSpec, pathDoc, 5, 4)
	r.publishGateMessage(pathRoot, token, pathDoc)

	mark, promptsBefore := r.lastRowID(), len(conn.Prompts())
	r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
		return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: !unchanged, Unchanged: unchanged}, nil
	}
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.wantTold("at the opening", pathRoot, record.AudienceHolder, 4, true)
	r.wantGateRevision(record.DesignStepSpec, pathDoc, 5, 5)
	opening := r.toldOf(pathRoot, record.AudienceHolder).Opening
	r.run(ofKind(record.OutboxKindRoleMessage))
	r.holdTaskLaunches()
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the approval = %d, want the one the opening queued", len(got))
	}
	r.run(startOf(pathRoot, role, true))
	sent := r.delivered(holder)
	r.wantTold("after the opening task was sent, before its turn", pathRoot, record.AudienceHolder, 4, true)
	r.startTurn(holder)
	r.run(ofKind(record.OutboxKindRoleMessage))

	addressed := r.seenSince(mark, addressedTo(pathRoot, role, token))
	if len(addressed) != 1 || addressed[0].kind != record.OutboxKindSupervise || !addressed[0].payload.(record.SuperviseRequest).News {
		t.Fatalf("outbox rows addressed to the %s after the approval = %+v, want its one news-only start and no role message", role, addressed)
	}
	if published := r.publishedTo(token); len(published) != 1 {
		t.Fatalf("the %s's role topic carried %q, want the closed message alone", role, published)
	}
	prompted := promptsAfter(conn, promptsBefore)
	wantNewsPrompt(t, prompted, sent, pathDoc)
	if strings.Contains(sent.Task, "\n- ") {
		t.Fatalf("the %s's opening task has a list: %q", role, sent.Task)
	}
	wantHolderOpening(t, wantHolderSpecNews(t, sent, pathRoot, 4, 5), pathRoot, opening, false)
	r.wantWorkUnchanged(4, 5, unchanged)
	r.wantTold("after the news task's confirmation", pathRoot, record.AudienceHolder, 5, false)
}

func TestAReviewerToldTheGateClosedGetsOneDeliveryOfADecisionOnlyOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.complete(pathRoot)
	oneDeliveryOfTheOpening(t, r, claim.RoleReviewer, false)
}

func TestAMergerToldTheGateClosedGetsOneDeliveryOfADecisionOnlyOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Retro})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.complete(pathRoot)
	oneDeliveryOfTheOpening(t, r, claim.RoleMerger, false)
}

func TestAReviewerToldTheGateClosedGetsOneDeliveryOfAnUnchangedOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.complete(pathRoot)
	oneDeliveryOfTheOpening(t, r, claim.RoleReviewer, true)
}

func TestAMergerToldTheGateClosedGetsOneDeliveryOfAnUnchangedOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Retro})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.complete(pathRoot)
	oneDeliveryOfTheOpening(t, r, claim.RoleMerger, true)
}
