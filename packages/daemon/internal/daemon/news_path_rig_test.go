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

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
	pathRoot  = "LEGION-800"
	pathChild = "LEGION-801"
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
	notices   *outboxPublisher
	root      string
	seen      map[int64]pathRow
	skew      atomic.Int64
}

func newNewsPathRig(t *testing.T, members ...pathMember) *newsPathRig {
	t.Helper()
	return newNewsPathRigOn(t, nil, members...)
}

func newNewsPathRigOn(t *testing.T, defaults []stepplan.Step, members ...pathMember) *newsPathRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	answers := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", log: quietLogger()}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, DefaultSteps: defaults}, quietLogger(), answers.workflowCore)
	r := &newsPathRig{t: t, ctx: context.Background(), pool: pool, records: records, engine: engine,
		admission: admit.New(records, engine, len(members), "LEGION", quietLogger()),
		notices:   &outboxPublisher{}, root: members[0].key, seen: map[int64]pathRow{}}
	keys := make([]string, len(members))
	for i, member := range members {
		r.member(member, i)
		keys[i] = member.key
	}
	holdSlot(t, pool, keys...)
	st := outboxTreeStore(t, pool, r.root)
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	answers.engine, answers.handlers = engine, []intake.Handler{engine, r.admission}
	r.sup.deps.Store = st
	r.sup.deps.StepStands, r.sup.deps.RootHears = answers.stepStands, answers.rootHears
	r.sup.deps.RootTask = answers.rootTask
	r.conns = r.sup.deps.Conns.(*fake.Conns)
	r.runner = &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: r.sup, trees: st,
		dispatch: &noStoredEventsDispatch{t: t}, notices: r.notices, handlers: []intake.Handler{engine, r.admission}, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(),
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

func startOf(issue string, role claim.Role) func(pathRow) bool {
	return func(row pathRow) bool {
		request, ok := row.payload.(record.SuperviseRequest)
		return ok && row.issue == issue && request.Op == "start" && request.Role == role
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

func promptsAfter(conn *fake.Conn, skip int) []fake.Prompt {
	return conn.Prompts()[skip:]
}
