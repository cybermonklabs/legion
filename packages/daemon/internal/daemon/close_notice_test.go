package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	turnStops          = "The phase work of this turn stops: do no more work for its phase, complete no phase, and end this turn."
	retroFollows       = " The retro of %s follows as a task of its own: Legion keeps this role's claim for it."
	sparesRetroAndLook = " This notice does not stop a task of this issue's retro or of a look of its production check: if you hold one, in this turn or a later one, do it and report it."
	closedBy           = "the person alice"
)

func newCloseNoticeRig(t *testing.T, cfg workflow.Config, members ...pathMember) *newsPathRig {
	t.Helper()
	r := newNewsPathRig(t, 1, members...)
	cfg.Project, cfg.Repositories, cfg.Steps = "LEGION", testRepositories, config.DesignGateRootIssues.Steps()
	r.engine = workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, r.engine, len(members), "LEGION", quietLogger())
	r.runner.handlers = []intake.Handler{r.engine, r.admission}
	answers := &workflowRuntime{pool: r.pool, records: r.records}
	r.sup.deps.LookHolds, r.sup.deps.RetroAfterCloseHolds = answers.lookHolds, answers.retroAfterCloseHolds
	return r
}

func childCloseRig(t *testing.T, cfg workflow.Config, at phase.Phase) *newsPathRig {
	t.Helper()
	return newCloseNoticeRig(t, cfg, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: at})
}

func (r *newsPathRig) markRunStarted(key string) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.MarkRunStarted(r.ctx, tx, key, 1, r.root, time.Now().Add(-time.Hour).UTC(), true)
	})
}

func (r *newsPathRig) runRetroOf(key string) *record.RunRetro {
	r.t.Helper()
	var run *record.RunRetro
	r.inTx(func(tx pgx.Tx) error {
		var err error
		run, err = r.records.RunRetro(r.ctx, tx, key, 1)
		return err
	})
	return run
}

func (r *newsPathRig) openRetroBesideTheMerge(key string, agent claim.Token) {
	r.t.Helper()
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.MarkRetroStarted(r.ctx, tx, key, 1, started); err != nil {
			return err
		}
		return r.records.OpenRetroAfterClose(r.ctx, tx, key, 1, r.root, started, started.Add(workflow.RetroAfterCloseBound), agent, 0)
	})
	if run := r.runRetroOf(key); run == nil || !run.RetroBesideMerge || !run.Open() || run.Agent != agent {
		r.t.Fatalf("the run of %s = %+v, want its retro open beside the merge by %s: the case's own premise", key, run, agent)
	}
}

type workerTurn struct {
	machine *supervise.Machine
	conn    *fake.Conn
	token   claim.Token
	task    supervise.Delivery
}

func (r *newsPathRig) startedTurn(key string, role claim.Role, match func(pathRow) bool) workerTurn {
	r.t.Helper()
	if got := r.run(match); len(got) != 1 {
		r.t.Fatalf("the %s's start rows of %s = %+v, want one", role, key, got)
	}
	machine, conn := r.connect(key, role)
	task := r.delivered(machine)
	r.startTurn(machine)
	return workerTurn{machine: machine, conn: conn, token: mustClaimToken(r.t, key, role), task: task}
}

func (r *newsPathRig) implementingTurn(key string) workerTurn {
	r.t.Helper()
	r.complete(key)
	if issue := readIssue(r.t, r.pool, key); issue.Phase != phase.Implementing {
		r.t.Fatalf("%s stands in %s after its planner's completion, want implementing", key, issue.Phase)
	}
	turn := r.startedTurn(key, claim.RoleImplementer, startOf(key, claim.RoleImplementer, false))
	if turn.task.Phase != phase.Implementing {
		r.t.Fatalf("the implementer's task of %s = %+v, want its implementing task", key, turn.task)
	}
	return turn
}

func retroStartOf(issue string, role claim.Role) func(pathRow) bool {
	return func(row pathRow) bool {
		request, ok := row.payload.(record.SuperviseRequest)
		return ok && row.issue == issue && request.Op == "start" && request.Role == role && request.RetroRun != 0
	}
}

func roleMessagesTo(token claim.Token) func(pathRow) bool {
	return func(row pathRow) bool {
		message, ok := row.payload.(record.RoleMessage)
		return ok && message.Role == string(token)
	}
}

func (r *newsPathRig) publishesTo(token claim.Token) []outboxPublish {
	var found []outboxPublish
	for _, published := range r.notices.publishes() {
		if published.topic == notify.RoleTopicPrefix+string(token) {
			found = append(found, published)
		}
	}
	return found
}

type recordedClosePublisher struct {
	outboxNotices
	attempts *outboxPublisher
}

func (p *recordedClosePublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	if _, err := p.attempts.Publish(ctx, topic, message, payload, key); err != nil {
		return "", err
	}
	return p.outboxNotices.Publish(ctx, topic, message, payload, key)
}

type movedAt struct{ from, to time.Time }

func (r *newsPathRig) personMoves(key, status, id string) (intake.DispatchIssue, movedAt) {
	r.t.Helper()
	issue := readIssue(r.t, r.pool, key)
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: issue.Repo, Seq: issue.LastDispatchSeq + 1, Type: "issue.updated",
		Status: status, Title: issue.Title, Rank: issue.Rank, HandedOver: true, PersonActor: "alice"}
	if status == record.DoneStatus {
		fact.Type = "issue.closed"
	}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	from := time.Now()
	applyFact(r.t, r.pool, "dispatch", id, fact, r.engine, r.admission)
	return fact, movedAt{from: from, to: time.Now()}
}

type closeMark struct {
	row       int64
	published int
}

func (r *newsPathRig) markFor(token claim.Token) closeMark {
	r.t.Helper()
	return closeMark{row: r.lastRowID(), published: len(r.publishesTo(token))}
}

func wantTurnStops(t *testing.T, body, key, status string, moved movedAt, retro bool) {
	t.Helper()
	opening := fmt.Sprintf("%s left the workflow: %s moved it to %s at ", key, closedBy, status)
	stamp, _, _ := strings.Cut(strings.TrimPrefix(body, opening), ". ")
	want := opening + stamp + ". " + turnStops
	if retro {
		want += fmt.Sprintf(retroFollows, key)
	}
	want += sparesRetroAndLook
	if body != want {
		t.Fatalf("the notice = %q, want %q", body, want)
	}
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil || !strings.HasSuffix(stamp, "Z") || at.Before(moved.from.UTC().Truncate(time.Second)) || at.After(moved.to) {
		t.Fatalf("the notice names the moment %q (%v), want the moment of the move in RFC 3339 in UTC, between %s and %s",
			stamp, err, moved.from.UTC().Format(time.RFC3339Nano), moved.to.UTC().Format(time.RFC3339Nano))
	}
}

func (r *newsPathRig) toldTurnStops(mark closeMark, token claim.Token, key, status string, moved movedAt, retro bool) {
	r.t.Helper()
	rows := r.seenSince(mark.row, roleMessagesTo(token))
	if len(rows) != 1 {
		r.t.Fatalf("the role messages to %s since %s moved to %s = %+v, want one: the notice that the phase work of its turn stops",
			token, key, status, rows)
	}
	want := rowKey(r.t, r.pool, rows[0].id)
	r.run(ofKind(record.OutboxKindRoleMessage))
	if still, attempts := r.still(rows[0]); still {
		r.t.Fatalf("the notice's row %d is held on %d attempts after its run, want it finished", rows[0].id, attempts)
	}
	published := r.publishesTo(token)[mark.published:]
	if len(published) != 1 || published[0].key != want {
		r.t.Fatalf("the publishes to %s's role topic since %s moved to %s = %+v, want one, under the key of row %d (%s)",
			token, key, status, published, rows[0].id, want)
	}
	wantTurnStops(r.t, published[0].message, key, status, moved, retro)
}

func (r *newsPathRig) toldNothing(mark closeMark, token claim.Token, why string) {
	r.t.Helper()
	if rows := r.seenSince(mark.row, roleMessagesTo(token)); len(rows) != 0 {
		r.t.Fatalf("the role messages to %s since the close = %+v, want none: %s", token, rows, why)
	}
	r.run(ofKind(record.OutboxKindRoleMessage))
	if published := r.publishesTo(token)[mark.published:]; len(published) != 0 {
		r.t.Fatalf("the publishes to %s's role topic since the close = %+v, want none: %s", token, published, why)
	}
}

func closedBehindItsTurn(t *testing.T) (*newsPathRig, workerTurn, closeMark, movedAt) {
	t.Helper()
	r := childCloseRig(t, workflow.Config{}, phase.Planning)
	r.markRunStarted(pathChild)
	turn := r.implementingTurn(pathChild)
	mark := r.markFor(turn.token)
	_, moved := r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
	return r, turn, mark, moved
}

func (r *newsPathRig) retroQueuedBehind(turn workerTurn) {
	r.t.Helper()
	if got := r.run(retroStartOf(pathChild, claim.RoleImplementer)); len(got) != 1 {
		r.t.Fatalf("the retro's start rows of %s after the done = %+v, want the one the done queued", pathChild, got)
	}
	held := turn.machine.Claim()
	if held.State != supervise.StateWorking || held.Pending == nil || held.Pending.RetroRun != 1 || held.Pending.Phase != "" ||
		held.Pending.ID == turn.task.ID || !held.Pending.ConfirmedAt.IsZero() {
		r.t.Fatalf("the implementer after the retro's start = %s holding %+v, want it still in its turn with the retro's task of run 1 queued unconfirmed behind it",
			held.State, held.Pending)
	}
	if sent := turn.conn.Prompts(); len(sent) != 1 || sent[0].DeliveryID != turn.task.ID {
		r.t.Fatalf("the implementer's prompts = %+v, want its implementing task alone: no task goes into a running turn", sent)
	}
}

func retroBesideTheMergeTurn(t *testing.T) (*newsPathRig, workerTurn) {
	t.Helper()
	r := childCloseRig(t, workflow.Config{}, phase.Merging)
	r.markRunStarted(pathChild)
	token := mustClaimToken(t, pathChild, claim.RoleImplementer)
	r.openRetroBesideTheMerge(pathChild, token)
	child := readIssue(t, r.pool, pathChild)
	r.inTx(func(tx pgx.Tx) error {
		return r.records.Enqueue(r.ctx, tx, mustOutboxRow(t, pathChild, record.SuperviseRequest{Op: "start", Tree: pathRoot,
			Role: claim.RoleImplementer, Generation: 1, RetroRun: 1, Task: retroTaskLine(*child)}, time.Now()))
	})
	turn := r.startedTurn(pathChild, claim.RoleImplementer, retroStartOf(pathChild, claim.RoleImplementer))
	if turn.task.RetroRun != 1 || turn.task.Phase != "" {
		t.Fatalf("the implementer's task = %+v, want the retro of run 1, of no phase: the case's own premise", turn.task)
	}
	return r, turn
}

func (r *newsPathRig) taskQueuedBehind(turn workerTurn) supervise.Claim {
	r.t.Helper()
	if err := turn.machine.Handle(r.ctx, supervise.RequestDeliver{Claim: turn.token, Task: "an operator's task"}); err != nil {
		r.t.Fatalf("give %s an operator's task behind its turn: %v", turn.token, err)
	}
	held := turn.machine.Claim()
	if held.State != supervise.StateWorking || held.Pending == nil || held.Pending.ID == turn.task.ID || !held.Pending.ConfirmedAt.IsZero() ||
		held.Pending.Phase != "" || held.Pending.RetroRun != 0 || held.Pending.CheckLook != (supervise.CheckLook{}) {
		r.t.Fatalf("%s after the operator's task = %s holding %+v, want it still in its turn with a task of no phase, retro or look queued unconfirmed behind it",
			turn.token, held.State, held.Pending)
	}
	return held
}
