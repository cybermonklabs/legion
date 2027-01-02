package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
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
	key, parent string
	at          phase.Phase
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
	st.QueueNewsLooks(answers.queueNewsAgain)
	st.QueueStoppedSteps(answers.queueStoppedStep)
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	answers.engine, answers.handlers = engine, []intake.Handler{engine, r.admission}
	r.sup.deps.Store = st
	r.sup.deps.StepStands = answers.stepStands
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
		Tree: r.root, Title: m.key, Phase: m.at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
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
		if before, known := r.seen[row.id]; !known || before.kind == row.kind {
			r.seen[row.id] = row
		}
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
	holdWorkerLaunches(r.t, r.ctx, r.pool, nil)
	rows := r.held(match)
	for _, row := range rows {
		if err := r.runner.runRow(r.ctx, record.OutboxRow{ID: row.id, Kind: row.kind, Issue: row.issue}); err != nil {
			r.t.Fatalf("run outbox row %d (%s of %s): %v", row.id, row.kind, row.issue, err)
		}
	}
	return rows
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

type heardWords struct {
	text string
	news record.DeliveryNews
}

func wordsFor(t *testing.T, issue string, role claim.Role) func(pathRow) bool {
	t.Helper()
	token := mustClaimToken(t, issue, role)
	return func(row pathRow) bool {
		message, ok := row.payload.(record.AgentMessage)
		return ok && message.Of != nil && message.Of.Agent == token
	}
}

func (r *newsPathRig) hears(issue string, role claim.Role) []heardWords {
	r.t.Helper()
	holdWorkerLaunches(r.t, r.ctx, r.pool, nil)
	var heard []heardWords
	for _, row := range r.held(wordsFor(r.t, issue, role)) {
		if text, news := wordsOfStart(r.t, r.runner, row.id); text != "" {
			heard = append(heard, heardWords{text, news})
		}
	}
	return heard
}

func (r *newsPathRig) hearsOnce(issue string, role claim.Role) heardWords {
	r.t.Helper()
	heard := r.hears(issue, role)
	if len(heard) != 1 {
		r.t.Fatalf("the %s of %s hears %+v, want one message", role, issue, heard)
	}
	return heard[0]
}

func (r *newsPathRig) startTurn(machine *supervise.Machine) {
	r.t.Helper()
	token := machine.Claim().Token
	if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		r.t.Fatalf("start a turn of %s: %v", token, err)
	}
	if state := machine.Claim().State; state != supervise.StateWorking {
		r.t.Fatalf("%s is %s after its turn began, want working", token, state)
	}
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

func TestATesterThatCompletesBeforeItsStartOfNewsRunsLeavesThatNewsToTheReviewersStart(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	testerToken := mustClaimToken(t, pathRoot, claim.RoleTester)

	r.complete(pathRoot)
	if got := r.run(startOf(pathRoot, claim.RoleTester, false)); len(got) != 1 {
		t.Fatalf("the tester's start rows = %d, want the one the implementer's completion wrote", len(got))
	}
	tester, _ := r.connect(pathRoot, claim.RoleTester)
	if heard := r.hears(pathRoot, claim.RoleTester); len(heard) != 0 {
		t.Fatalf("the tester hears %+v at its start, want nothing: its work stands in its task, and no news is owed yet", heard)
	}
	r.startTurn(tester)

	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the approval = %d, want the one the opening queued", len(got))
	}
	newsStarts := r.held(startOf(pathRoot, claim.RoleTester, true))
	if len(newsStarts) != 1 {
		t.Fatalf("the tester's news-only starts = %d, want the one the reconcile queued", len(newsStarts))
	}

	r.complete(pathRoot)
	if issue := readIssue(t, r.pool, pathRoot); issue.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after the tester's completion, want reviewing", pathRoot, issue.Phase)
	}

	endTurn(r.ctx, t, tester, testerToken)
	r.run(startOf(pathRoot, claim.RoleTester, true))
	if still, _ := r.still(newsStarts[0]); still {
		t.Fatal("the tester's news-only start is still queued after the tester's phase ended, want it finished without acting")
	}
	if heard := r.hears(pathRoot, claim.RoleTester); len(heard) != 0 {
		t.Fatalf("the tester hears %+v after its news-only start ran, want nothing: its phase is over", heard)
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
	r.connect(pathRoot, claim.RoleReviewer)
	r.wantTold("before the reviewer hears the words of its start", pathRoot, record.AudienceHolder, 4, true)
	heard := r.hearsOnce(pathRoot, claim.RoleReviewer)
	if own := starts[0].payload.(record.SuperviseRequest).Task; own == "" || strings.Contains(heard.text, own) {
		t.Fatalf("the reviewer hears %q, want it to leave out the text of its phase %q: that stands in its task", heard.text, own)
	}
	for _, want := range []string{
		"The design gate of LEGION-800 opened: a person approved version 5 of its spec document (artifact-800)",
		"The approved design of LEGION-800 changed for LEGION-800, which you hold in reviewing:",
		"version 5, since version 4, which your phase last took",
		`"Design" changed`,
	} {
		if !strings.Contains(heard.text, want) {
			t.Fatalf("the reviewer hears %q, want it to say %q", heard.text, want)
		}
	}
	r.wantTold("once the reviewer heard the words of its start", pathRoot, record.AudienceHolder, 5, false)
}

func TestNewsQueuedWhileTheGateStoodOpenAndWrittenAfterALaterVersionClosedItSaysClosed(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)

	r.complete(pathRoot)
	r.run(startOf(pathRoot, claim.RoleReviewer, false))
	r.connect(pathRoot, claim.RoleReviewer)
	if heard := r.hears(pathRoot, claim.RoleReviewer); len(heard) != 0 {
		t.Fatalf("the reviewer hears %+v at its start, want nothing: the case's own premise", heard)
	}

	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts = %d, want the one the reconcile queued", len(got))
	}
	r.wantTold("while the news waits, before its text is written", pathRoot, record.AudienceHolder, 4, true)

	r.dispatchEvent(intake.DispatchArtifactVersion, 6)
	heard := r.hearsOnce(pathRoot, claim.RoleReviewer)
	const closed = "The design gate of LEGION-800 closed: version 6 of its spec document (artifact-800) is with its reviewer"
	if !strings.Contains(heard.text, closed) || strings.Contains(heard.text, "opened") {
		t.Fatalf("the reviewer hears %q, want it to say %q and nothing of an opening", heard.text, closed)
	}
	if !strings.Contains(heard.text, "version 5, since version 4, which your phase last took") {
		t.Fatalf("the reviewer hears %q, want the approval of version 5, which still stands, told", heard.text)
	}
	if took, _ := r.toldOf(pathRoot, record.AudienceHolder).Took(record.DesignStepSpec); took != 5 {
		t.Fatalf("the reviewer's holder took %d once it was told, want 5: the approval it heard of stands", took)
	}
}

func TestAnOwedMemberMovedIntoAcceptingIsToldByAMessageToItsOwningArchitect(t *testing.T) {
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
			for _, key := range slices.Compact([]string{pathRoot, tc.owner}) {
				enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: pathRoot,
					Role: claim.RoleArchitect, Generation: 1}, time.Now()))
				r.run(startOf(key, claim.RoleArchitect, false))
				r.connect(key, claim.RoleArchitect)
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

			r.wantTold("before the architect hears the news", tc.accepting, record.AudienceHolder, 4, false)
			heard := r.hearsOnce(tc.owner, claim.RoleArchitect)
			for _, want := range []string{
				fmt.Sprintf("changed for %s, which you hold in accepting:", tc.accepting),
				fmt.Sprintf("sign %s off with `sign_off`", tc.accepting),
				"version 5, since version 4, which your phase last took",
			} {
				if !strings.Contains(heard.text, want) {
					t.Fatalf("the owning architect hears %q, want it to say %q", heard.text, want)
				}
			}
			if tc.owner != pathRoot {
				if got := r.hears(pathRoot, claim.RoleArchitect); len(got) != 0 {
					t.Fatalf("the root architect hears %+v, want nothing: the running sub-architect owns %s", got, tc.accepting)
				}
			}
			r.wantTold("once the architect heard the news", tc.accepting, record.AudienceHolder, 5, false)
		})
	}
}

func TestTheMergersStartIsHeldUntilTheChangeSetOfItsNewsIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		answer   func(record.VersionPair) (documents.ArtifactChanges, error)
		attempts int
		state    record.DesignChangesState
		says     []string
	}{
		{name: "recorded read", attempts: 1, state: record.DesignChangesRead, says: []string{`"Design" changed`, `"r2" changed`}},
		{name: "recorded unavailable by a Dispatch without the route", attempts: designChangesAttempts, state: record.DesignChangesUnavailable,
			answer: func(pair record.VersionPair) (documents.ArtifactChanges, error) {
				return documents.ArtifactChanges{}, fmt.Errorf("%w: GET /api/v2/artifacts/%s/changes: 404 NOT_FOUND", dispatch.ErrNoChangesRoute, pair.ArtifactID)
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
			r.connect(pathRoot, claim.RoleMerger)
			r.wantTold("before the merger hears the words of its start", pathRoot, record.AudienceHolder, 4, false)
			heard := r.hearsOnce(pathRoot, claim.RoleMerger)
			for _, want := range append([]string{"version 5, since version 4, which your phase last took"}, tc.says...) {
				if !strings.Contains(heard.text, want) {
					t.Fatalf("the merger hears %q, want it to say %q", heard.text, want)
				}
			}
			r.wantTold("once the merger heard the words of its start", pathRoot, record.AudienceHolder, 5, false)
		})
	}
}

func oneMessageOfTheOpening(t *testing.T, r *newsPathRig, role claim.Role, unchanged bool) {
	t.Helper()
	token := mustClaimToken(t, pathRoot, role)
	if got := r.run(startOf(pathRoot, role, false)); len(got) != 1 {
		t.Fatalf("the %s's start rows = %d, want the one the move wrote", role, len(got))
	}
	holder, _ := r.connect(pathRoot, role)
	if heard := r.hears(pathRoot, role); len(heard) != 0 {
		t.Fatalf("the %s hears %+v at its start, want nothing: the case's own premise", role, heard)
	}
	r.startTurn(holder)
	endTurn(r.ctx, t, holder, token)

	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.run(ofKind(record.OutboxKindRoleMessage))
	closed := r.publishedTo(token)
	if len(closed) != 1 || !strings.HasPrefix(closed[0], "The design gate of LEGION-800 closed: version 5 of its spec document (artifact-800)") {
		t.Fatalf("the %s's role messages after version 5 = %q, want the one closed message", role, closed)
	}

	mark := r.lastRowID()
	r.client.answer = func(pair record.VersionPair) (documents.ArtifactChanges, error) {
		return documents.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: !unchanged, Unchanged: unchanged}, nil
	}
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.wantTold("at the opening", pathRoot, record.AudienceHolder, 4, true)
	r.run(ofKind(record.OutboxKindRoleMessage))
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the approval = %d, want the one the opening queued", len(got))
	}
	r.run(startOf(pathRoot, role, true))
	heard := r.hearsOnce(pathRoot, role)
	r.run(ofKind(record.OutboxKindRoleMessage))

	addressed := r.seenSince(mark, addressedTo(pathRoot, role, token))
	if len(addressed) != 1 || addressed[0].kind != record.OutboxKindSupervise || !addressed[0].payload.(record.SuperviseRequest).News {
		t.Fatalf("outbox rows addressed to the %s after the approval = %+v, want its one news-only start and no role message", role, addressed)
	}
	if published := r.publishedTo(token); len(published) != 1 {
		t.Fatalf("the %s's role topic carried %q, want the closed message alone", role, published)
	}
	why := "Version 5 of its spec document (artifact-800) differs from it only in ask blocks."
	if unchanged {
		why = "Version 5 of its spec document (artifact-800) holds the same text as version 4."
	}
	for _, want := range []string{
		"The design gate of LEGION-800 opened: a person approved version 5 of its spec document (artifact-800)",
		"Nothing your issue holds changed since version 4, which your phase took. " + why,
	} {
		if !strings.Contains(heard.text, want) {
			t.Fatalf("the %s hears %q, want it to say %q", role, heard.text, want)
		}
	}
	for _, list := range []string{"Sections:", "which you hold in", "Dispatch named no"} {
		if strings.Contains(heard.text, list) {
			t.Fatalf("the %s hears %q, want no change list", role, heard.text)
		}
	}
	r.wantTold("once the news was told", pathRoot, record.AudienceHolder, 5, false)
}

func TestAReviewerToldTheGateClosedGetsOneMessageOfADecisionOnlyOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.complete(pathRoot)
	oneMessageOfTheOpening(t, r, claim.RoleReviewer, false)
}

func TestAMergerToldTheGateClosedGetsOneMessageOfADecisionOnlyOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Retro})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.complete(pathRoot)
	oneMessageOfTheOpening(t, r, claim.RoleMerger, false)
}

func TestAReviewerToldTheGateClosedGetsOneMessageOfAnUnchangedOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.complete(pathRoot)
	oneMessageOfTheOpening(t, r, claim.RoleReviewer, true)
}

func TestAMergerToldTheGateClosedGetsOneMessageOfAnUnchangedOpening(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Retro})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.complete(pathRoot)
	oneMessageOfTheOpening(t, r, claim.RoleMerger, true)
}

func TestATesterToldTheNewsIsNotToldAgain(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 5, pathMember{key: pathRoot, at: phase.Implementing})
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 5)
	token := mustClaimToken(t, pathRoot, claim.RoleTester)

	r.complete(pathRoot)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) != 1 {
		t.Fatalf("design_changes rows after the move into testing = %d, want the one the move queued", len(got))
	}
	if got := r.run(startOf(pathRoot, claim.RoleTester, false)); len(got) != 1 {
		t.Fatalf("the tester's start rows = %d, want the one the implementer's completion wrote", len(got))
	}
	tester, _ := r.connect(pathRoot, claim.RoleTester)
	r.wantTold("before the tester hears the words of its start", pathRoot, record.AudienceHolder, 4, false)
	if heard := r.hearsOnce(pathRoot, claim.RoleTester); !strings.Contains(heard.text, "version 5, since version 4") {
		t.Fatalf("the tester hears %q, want version 5 told since version 4", heard.text)
	}
	r.wantTold("once the tester heard the words of its start", pathRoot, record.AudienceHolder, 5, false)

	r.startTurn(tester)
	endTurn(r.ctx, t, tester, token)
	r.wantTold("after the tester's turn", pathRoot, record.AudienceHolder, 5, false)
	var owed record.TreeNews
	r.inTx(func(tx pgx.Tx) error {
		facts, err := record.TreeNewsFacts(r.ctx, r.records, tx, config.DesignGateRootIssues.Steps(), pathRoot)
		owed = record.OwedNews(facts)
		return err
	})
	if member, owes := owed.Member(pathRoot); owes {
		t.Fatalf("the record owes %s %+v after the tester was told, want nothing", pathRoot, member)
	}
	r.sweepNews()
	if got := r.held(ofKind(record.OutboxKindDesignChanges)); len(got) != 0 {
		t.Fatalf("the sweep queued %d design_changes rows after the tester was told, want none: nothing is news again", len(got))
	}
	if starts, heard := r.held(startOf(pathRoot, claim.RoleTester, true)), r.hears(pathRoot, claim.RoleTester); len(starts) != 0 || len(heard) != 0 {
		t.Fatalf("after its turn the tester has %d starts of news and hears %+v, want neither", len(starts), heard)
	}
}
