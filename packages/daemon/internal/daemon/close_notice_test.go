package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// These cases drive a close through newsPathRig's workflow, outbox and stored supervise machines.
// A claim kept in a phase turn hears that its phase work stops; a retro or look turn hears nothing.

// The words of the notice, as a worker reads them: the sentence every notice says, the sentence a
// notice to a retro's agent adds (with the issue's key), the sentence that ends every notice, and
// the person every case's close names.
const (
	turnStops          = "The phase work of this turn stops: do no more work for its phase, complete no phase, and end this turn."
	retroFollows       = " The retro of %s follows as a task of its own: Legion keeps this role's claim for it."
	sparesRetroAndLook = " This notice does not stop a task of this issue's retro or of a look of its production check: if you hold one, in this turn or a later one, do it and report it."
	closedBy           = "the person alice"
)

// newCloseNoticeRig is newNewsPathRig's tree, its spec approved at version 1, with the engine and
// admission built over cfg (a root's linger, a project's production check) on the rig's project,
// repositories and gated steps, and the outbox applying its rows' facts through those two.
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

// childCloseRig is newCloseNoticeRig with the root in implementing and the child at at.
func childCloseRig(t *testing.T, cfg workflow.Config, at phase.Phase) *newsPathRig {
	t.Helper()
	return newCloseNoticeRig(t, cfg, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: at})
}

// markRunStarted records key's first run as started an hour ago, as the workflow records a run at
// its first phase's start (record.Store.MarkRunStarted). The rig places each member straight into
// a phase, which records no run, and a done of a run Legion never started owes no retro. The row
// it writes walks the line of the retro beside the merge (record.RunRetro.RetroBesideMerge).
func (r *newsPathRig) markRunStarted(key string) {
	r.t.Helper()
	r.inTx(func(tx pgx.Tx) error {
		return r.records.MarkRunStarted(r.ctx, tx, key, 1, r.root, time.Now().Add(-time.Hour).UTC(), true)
	})
}

// runRetroOf is the record of key's first run as the store holds it now, nil for none.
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

// openRetroBesideTheMerge records the retro of key's first run open beside its merge, by agent, as
// the move into merging opens it on a run whose row walks that line (workflow's
// giveRetroBesideMerge): its step started a minute ago, and the retro of no phase open on the run,
// bound RetroAfterCloseBound after that start. The run's start wrote the row (markRunStarted).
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

// workerTurn is a worker of the rig in a turn: its claim's machine, the connection its prompts
// reach, its claim token, and the task that turn works.
type workerTurn struct {
	machine *supervise.Machine
	conn    *fake.Conn
	token   claim.Token
	task    supervise.Delivery
}

// startedTurn runs the one start row of role on key that match finds, brings the worker that
// start launched up on its process, and begins the turn of the task it was sent, which confirms it.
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

// implementingTurn is the planner of key, which stands in planning, completing its phase, and the
// implementer its completion starts beginning the turn of its implementing task.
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

// retroStartOf matches a start of role on issue that carries the run of a retro of no phase
// (record.SuperviseRequest.RetroRun): the retro after a close, or the retro beside the merge.
func retroStartOf(issue string, role claim.Role) func(pathRow) bool {
	return func(row pathRow) bool {
		request, ok := row.payload.(record.SuperviseRequest)
		return ok && row.issue == issue && request.Op == "start" && request.Role == role && request.RetroRun != 0
	}
}

// roleMessagesTo matches every role message to token's role topic.
func roleMessagesTo(token claim.Token) func(pathRow) bool {
	return func(row pathRow) bool {
		message, ok := row.payload.(record.RoleMessage)
		return ok && message.Role == string(token)
	}
}

// publishesTo is every publish the rig's Envoy took on token's role topic, in order, a refused one
// among them.
func (r *newsPathRig) publishesTo(token claim.Token) []outboxPublish {
	var found []outboxPublish
	for _, published := range r.notices.publishes() {
		if published.topic == notify.RoleTopicPrefix+string(token) {
			found = append(found, published)
		}
	}
	return found
}

// recordedClosePublisher records each attempt before the receipt-capable HTTP publisher sends it.
// The case reads the listener's stored keys separately before it reports a take.
type recordedClosePublisher struct {
	outboxNotices
	attempts []outboxPublish
}

func (p *recordedClosePublisher) PublishKeptNotice(ctx context.Context, topic, message string, payload any, key string, keep time.Duration) (notify.Delivery, error) {
	p.attempts = append(p.attempts, outboxPublish{topic: topic, message: message, key: key})
	return p.outboxNotices.PublishKeptNotice(ctx, topic, message, payload, key, keep)
}

// movedAt is the span a fact was applied in: every moment the engine read while applying it lies
// between from and to.
type movedAt struct{ from, to time.Time }

// personMoves is the person alice moving key to status in Dispatch, as the event reaches the daemon
// under id: the issue as it stands, with Legion's label, at the next sequence its record has not
// applied, applied through the engine and then admission. It answers the fact and the span it was
// applied in.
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

// closeMark is what a case reads before a close, to count what the close wrote and published after
// it: the newest outbox row the rig has seen, and how many publishes token's role topic took.
type closeMark struct {
	row       int64
	published int
}

func (r *newsPathRig) markFor(token claim.Token) closeMark {
	r.t.Helper()
	return closeMark{row: r.lastRowID(), published: len(r.publishesTo(token))}
}

// wantTurnStops fails the test unless body is the notice of key's move to status by the person
// alice: that key left the workflow, who moved it where, and the moment, in RFC 3339 in UTC within
// moved, then the sentence that the turn's phase work stops, the retro's sentence exactly where
// retro says the claim is kept for the retro, and last the sentence that the notice stops no task
// of a retro or a look.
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

// toldTurnStops fails the test unless the close after mark wrote one role message to token's role
// topic, which the outbox's run of the role messages publishes once, under its row's key
// (record.OutboxPublishKey), as the notice of key's move to status (wantTurnStops).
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

// toldNothing fails the test unless the close after mark wrote no role message to token's role
// topic, and the outbox's run of every role message it holds publishes nothing to it.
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

// closedBehindItsTurn is the child closed by the person's done while its implementer's turn of
// implementing runs: the run started, so the done owes the run's retro and
// keeps the implementer, the retro's agent, whose retro start it queues. It answers the rig, the
// implementer's turn, what was read before the done and the span the done was applied in.
func closedBehindItsTurn(t *testing.T) (*newsPathRig, workerTurn, closeMark, movedAt) {
	t.Helper()
	r := childCloseRig(t, workflow.Config{}, phase.Planning)
	r.markRunStarted(pathChild)
	turn := r.implementingTurn(pathChild)
	mark := r.markFor(turn.token)
	_, moved := r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
	return r, turn, mark, moved
}

// retroQueuedBehind runs the start of the retro the child's done opened, which the outbox hands
// the implementer behind the turn it is in: the claim holds the retro's task unconfirmed and stays
// in that turn, and no prompt reaches the turn.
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

// retroBesideTheMergeTurn is the child standing in merging beside its retro, whose start the move
// into merging queued for the implementer, which never ran before it: the implementer in the turn
// of the retro's own task, of run 1 and of no phase.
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

// lookTurn is the child that the merge stands in verifying, whose first read of its checks after
// the merge opens the production check, and the tester in the turn of that check's first look.
func lookTurn(t *testing.T) (*newsPathRig, workerTurn) {
	t.Helper()
	r := childCloseRig(t, workflow.Config{ProductionCheckRole: claim.RoleTester}, phase.Merging)
	applyFact(t, r.pool, "github", "merged-"+pathChild, intake.PullRequestMerged{Repo: "acme/widgets", Number: 801,
		MergeSHA: "merge-801", HeadSHA: pathHead(pathChild), Base: "main", MergedAt: time.Now().UTC()}, r.engine, r.admission)
	if issue := readIssue(t, r.pool, pathChild); issue.Phase != phase.Verifying {
		t.Fatalf("%s stands in %s after its merge, want verifying", pathChild, issue.Phase)
	}
	applyFact(t, r.pool, "outbox", "read-"+pathChild, intake.CloseChecksRead{Issue: pathChild, Generation: 1, ReadAt: time.Now().Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: pathChild}}}, r.engine, r.admission)
	check := readProductionCheck(t, r.pool, r.records, pathChild)
	if !check.Open() || check.Looks != 1 || !check.LookOpen || check.Role != claim.RoleTester {
		t.Fatalf("the production check of %s = %+v, want look 1 open for the tester", pathChild, check)
	}
	tester := r.startedTurn(pathChild, claim.RoleTester, startOf(pathChild, claim.RoleTester, false))
	if tester.task.CheckLook.Look != 1 || !record.LookHolds(readIssue(t, r.pool, pathChild), &check, tester.task.CheckLook, tester.task.LookID) {
		t.Fatalf("the tester's task = %+v against check %+v, want a task whose look 1 and look id hold: the case's own premise", tester.task, check)
	}
	return r, tester
}

// taskQueuedBehind gives turn's claim an operator's own task while its turn runs. The task waits
// behind the turn unconfirmed, and the turn's own task is retired onto the claim, which that turn
// still serves (supervise's Machine.queue). It answers the claim as it then stands.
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

// The numbered cases hold the close-notice contract without calling the notice implementation.
func TestACloseTellsTheTurnsOfPhaseWorkItKeepsThatTheWorkStops(t *testing.T) {
	t.Parallel()

	t.Run("1 a person's done of a child while its implementer's phase turn runs tells that turn once", func(t *testing.T) {
		t.Parallel()
		r, turn, mark, moved := closedBehindItsTurn(t)
		r.toldTurnStops(mark, turn.token, pathChild, record.DoneStatus, moved, true)
	})

	t.Run("1 a person's done of a root while its implementer's phase turn runs tells that turn once", func(t *testing.T) {
		t.Parallel()
		// The root's close keeps the implementer for the retro while its tree lingers.
		r := newCloseNoticeRig(t, workflow.Config{Linger: time.Hour}, pathMember{key: pathRoot, at: phase.Planning})
		r.markRunStarted(pathRoot)
		turn := r.implementingTurn(pathRoot)
		mark := r.markFor(turn.token)
		_, moved := r.personMoves(pathRoot, record.DoneStatus, "close-"+pathRoot)
		if root := readIssue(t, r.pool, pathRoot); !root.Lingers() {
			t.Fatalf("%s after the done = %+v, want its tree lingering: the root's close this case is about never happened", pathRoot, root)
		}
		r.toldTurnStops(mark, turn.token, pathRoot, record.DoneStatus, moved, true)
	})

	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run("2 a move to "+status+" after the done, before the implementer's turn ends, tells the open retro's agent once more", func(t *testing.T) {
			t.Parallel()
			r, turn, _, _ := closedBehindItsTurn(t)
			r.run(ofKind(record.OutboxKindRoleMessage))
			r.retroQueuedBehind(turn)
			mark := r.markFor(turn.token)
			_, moved := r.personMoves(pathChild, status, "park-"+pathChild)
			r.toldTurnStops(mark, turn.token, pathChild, status, moved, true)
		})
	}

	t.Run("2 a first move to backlog with no open retro keeps no claim and tells nothing", func(t *testing.T) {
		t.Parallel()
		r := childCloseRig(t, workflow.Config{}, phase.Planning)
		r.markRunStarted(pathChild)
		turn := r.implementingTurn(pathChild)
		mark := r.markFor(turn.token)
		r.personMoves(pathChild, "backlog", "park-"+pathChild)
		var suspended bool
		for _, row := range r.seenSince(mark.row, addressedTo(pathChild, claim.RoleImplementer, turn.token)) {
			if request, ok := row.payload.(record.SuperviseRequest); ok && request.Op == "end_session" {
				suspended = true
			}
		}
		if !suspended {
			t.Fatalf("the rows addressed to the implementer since the park = %+v, want its suspend: a park of a run with no open retro keeps no claim",
				r.seenSince(mark.row, addressedTo(pathChild, claim.RoleImplementer, turn.token)))
		}
		r.toldNothing(mark, turn.token, "the park kept no claim")
	})

	t.Run("2b the agent of a retro open beside the merge, in a phase turn at a later done, is told once", func(t *testing.T) {
		t.Parallel()
		r := childCloseRig(t, workflow.Config{}, phase.Planning)
		r.markRunStarted(pathChild)
		turn := r.implementingTurn(pathChild)
		// Later phases reached merging before the implementing turn ended. The retro beside
		// that merge keeps the same agent, still working its confirmed implementing task.
		child := readIssue(t, r.pool, pathChild)
		child.Phase = phase.Merging
		putOutboxIssue(t, r.pool, r.records, *child)
		r.openRetroBesideTheMerge(pathChild, turn.token)
		mark := r.markFor(turn.token)
		_, moved := r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
		r.toldTurnStops(mark, turn.token, pathChild, record.DoneStatus, moved, true)
	})

	t.Run("2b the agent of a retro open beside the merge, in the retro's own turn at a later done, is told nothing", func(t *testing.T) {
		t.Parallel()
		r, turn := retroBesideTheMergeTurn(t)
		mark := r.markFor(turn.token)
		r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
		r.toldNothing(mark, turn.token, "its turn is the retro's own")
	})

	t.Run("2b the agent of a retro open beside the merge, in the retro's own turn with a task queued behind it, is told nothing", func(t *testing.T) {
		t.Parallel()
		r, turn := retroBesideTheMergeTurn(t)
		if held := r.taskQueuedBehind(turn); held.ServingRetroRun != 1 {
			t.Fatalf("the implementer serves retro run %d behind the operator's task, want 1: the case's own premise", held.ServingRetroRun)
		}
		mark := r.markFor(turn.token)
		r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
		r.toldNothing(mark, turn.token, "its turn is still the retro's own, with a task queued behind it")
	})

	t.Run("3 a person's done of a merged child tells the checking role's worker in its phase turn once", func(t *testing.T) {
		t.Parallel()
		r := childCloseRig(t, workflow.Config{ProductionCheckRole: claim.RoleTester, ProductionCheckBound: time.Hour}, phase.Implementing)
		r.markRunStarted(pathChild)
		r.complete(pathChild)
		if issue := readIssue(t, r.pool, pathChild); issue.Phase != phase.Testing {
			t.Fatalf("%s stands in %s after its implementer's completion, want testing", pathChild, issue.Phase)
		}
		tester := r.startedTurn(pathChild, claim.RoleTester, startOf(pathChild, claim.RoleTester, false))
		if tester.task.Phase != phase.Testing {
			t.Fatalf("the tester's task = %+v, want its testing task", tester.task)
		}
		// The pull request merges while the tester's turn runs.
		applyFact(t, r.pool, "github", "merged-"+pathChild, intake.PullRequestMerged{Repo: "acme/widgets", Number: 801,
			MergeSHA: "merge-801", HeadSHA: pathHead(pathChild), Base: "main", MergedAt: time.Now().UTC()}, r.engine, r.admission)
		var pr *record.PullRequest
		r.inTx(func(tx pgx.Tx) error {
			var err error
			pr, err = r.records.MergePullRequestRow(r.ctx, tx, pathChild)
			return err
		})
		if pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-801" {
			t.Fatalf("the pull request of %s after its merge = %+v, want it merged at merge-801", pathChild, pr)
		}
		mark := r.markFor(tester.token)
		_, moved := r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
		check := readProductionCheck(t, r.pool, r.records, pathChild)
		if !check.Open() || !check.LookOpen || check.Looks != 1 || check.Role != claim.RoleTester ||
			record.CheckGeneration(check) != 1 || check.MergeSHA != "merge-801" {
			t.Fatalf("the production check after close = %+v, want the first open look of run 1 at merge-801 for the tester", check)
		}
		if held := tester.machine.Claim(); held.Token != tester.token || held.State != supervise.StateWorking ||
			held.Pending == nil || held.Pending.ID != tester.task.ID || held.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("the checking claim after close = %+v, want %s still working its confirmed testing task %s", held, tester.token, tester.task.ID)
		}
		// The tester is kept as the checking role's worker, not as the retro's agent, which is
		// the implementer.
		r.toldTurnStops(mark, tester.token, pathChild, record.DoneStatus, moved, false)
	})

	t.Run("4 a done while the issue's retro runs in its agent's turn tells that turn nothing", func(t *testing.T) {
		t.Parallel()
		// The run walks Legion's own retro and merge (record.RunRetro.RetroBesideMerge false), and
		// the issue stands in its retro, whose phase the operator's restart starts again.
		r := childCloseRig(t, workflow.Config{}, phase.Retro)
		r.inTx(func(tx pgx.Tx) error {
			// The run's row first, as the workflow's markRunStartedAtRetro writes a run's first start at
			// its retro, then the retro's own start.
			started := time.Now().Add(-time.Hour).UTC()
			if err := r.records.MarkRunStarted(r.ctx, tx, pathChild, 1, pathRoot, started, false); err != nil {
				return err
			}
			return r.records.MarkRetroStarted(r.ctx, tx, pathChild, 1, started)
		})
		applyFact(t, r.pool, "api", "restart-"+pathChild, intake.RestartPhase{Issue: pathChild, Role: claim.RoleImplementer}, r.engine)
		turn := r.startedTurn(pathChild, claim.RoleImplementer, startOf(pathChild, claim.RoleImplementer, false))
		if turn.task.Phase != phase.Retro {
			t.Fatalf("the implementer's task = %+v, want its retro task: the case's own premise", turn.task)
		}
		mark := r.markFor(turn.token)
		r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
		if run := r.runRetroOf(pathChild); run == nil || !run.Open() || run.Agent != turn.token {
			t.Fatalf("the run of %s after the done = %+v, want its retro kept open by %s: the close this case is about kept nothing", pathChild, run, turn.token)
		}
		r.toldNothing(mark, turn.token, "its turn is the retro's own")
	})

	t.Run("4 a done while the checking role's worker works a production check's look tells it nothing", func(t *testing.T) {
		t.Parallel()
		r, tester := lookTurn(t)
		mark := r.markFor(tester.token)
		r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
		r.toldNothing(mark, tester.token, "its turn is a production check's look")
	})

	t.Run("4 a done while the checking role's worker works a production check's look with a task queued behind it tells it nothing", func(t *testing.T) {
		t.Parallel()
		r, tester := lookTurn(t)
		if held := r.taskQueuedBehind(tester); held.ServingCheckLook != tester.task.CheckLook {
			t.Fatalf("the tester serves look %+v behind the operator's task, want %+v: the case's own premise", held.ServingCheckLook, tester.task.CheckLook)
		}
		mark := r.markFor(tester.token)
		r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
		r.toldNothing(mark, tester.token, "its turn is still a production check's look, with a task queued behind it")
	})

	t.Run("5 a done after the implementer's turn ended tells nothing", func(t *testing.T) {
		t.Parallel()
		r := childCloseRig(t, workflow.Config{}, phase.Planning)
		r.markRunStarted(pathChild)
		turn := r.implementingTurn(pathChild)
		endTurn(r.ctx, t, turn.machine, turn.token)
		if held := turn.machine.Claim(); held.State == supervise.StateWorking {
			t.Fatalf("the implementer after its turn ended = %s holding %+v, want it out of the turn", held.State, held.Pending)
		}
		mark := r.markFor(turn.token)
		r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)
		r.toldNothing(mark, turn.token, "the done kept the retro's agent between turns")
	})

	t.Run("6 a repeated close event and a replay of the notice's row publish no second notice", func(t *testing.T) {
		t.Parallel()
		r := childCloseRig(t, workflow.Config{}, phase.Planning)
		r.markRunStarted(pathChild)
		turn := r.implementingTurn(pathChild)
		mark := r.markFor(turn.token)
		done, moved := r.personMoves(pathChild, record.DoneStatus, "close-"+pathChild)

		// The same event is delivered again, and a later event of the same status follows it.
		again, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", "close-"+pathChild, done, r.engine, r.admission)
		if err != nil || !again.Duplicate {
			t.Fatalf("the close event delivered again = %+v, %v; want it answered as one already applied", again, err)
		}
		r.personMoves(pathChild, record.DoneStatus, "close-again-"+pathChild)
		rows := r.seenSince(mark.row, roleMessagesTo(turn.token))
		if len(rows) != 1 {
			t.Fatalf("the role messages to %s since the done = %+v, want the one notice", turn.token, rows)
		}
		row := record.OutboxRow{ID: rows[0].id, Kind: rows[0].kind, Issue: rows[0].issue}
		key := rowKey(t, r.pool, row.ID)

		// A refusal before storage can be retried. If that retry might have been stored, another
		// send could double the notice when Envoy hands its retained copy to the recipient.
		listener := &storingListener{stored: map[string]bool{}}
		refused := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			listener.mu.Lock()
			first := !refused
			refused = true
			listener.mu.Unlock()
			if first {
				http.Error(w, "Envoy could not send the publish", http.StatusServiceUnavailable)
				return
			}
			listener.ServeHTTP(w, req)
		}))
		t.Cleanup(server.Close)
		publisher := &recordedClosePublisher{outboxNotices: notify.New(server.URL, "").WithSourceSession("legion-daemon:LEGION")}
		r.runner.notices = publisher
		run := func() {
			t.Helper()
			if err := r.runner.runRow(r.ctx, row); err != nil {
				t.Fatalf("run close notice %d: %v", row.ID, err)
			}
		}
		run()
		if still, attempts := r.still(rows[0]); !still || attempts != 1 {
			t.Fatalf("after a refusal before storage, the notice is held %t on %d attempts; want it waiting on its backoff after one", still, attempts)
		}
		r.later(time.Minute)
		run()
		r.later(time.Minute)
		run()
		if still, _ := r.still(rows[0]); !still {
			t.Fatal("the retry's uncertain answer finished the row without a take")
		}
		published := publisher.attempts
		if len(published) != 2 {
			t.Fatalf("publishes = %+v, want the refused attempt and its retry, but no resend after maybe_stored", published)
		}
		topic := notify.RoleTopicPrefix + string(turn.token)
		for _, attempt := range published {
			if attempt.topic != topic || attempt.key != key || attempt.message != published[0].message {
				t.Fatalf("publishes = %+v, want both to %s under key %s with the same text", published, topic, key)
			}
		}
		wantTurnStops(t, published[1].message, pathChild, record.DoneStatus, moved, true)
		listener.mu.Lock()
		keys, answered, stored := append([]string(nil), listener.keys...), append([]int(nil), listener.answered...), len(listener.stored)
		storedKey := listener.stored[key]
		listener.mu.Unlock()
		if len(keys) != 1 || keys[0] != key || stored != 1 || !storedKey ||
			len(answered) != 1 || answered[0] != http.StatusServiceUnavailable {
			t.Fatalf("after the refused attempt, the listener received keys %q, stored %d copies and answered %v; want one copy under %s, answered maybe_stored", keys, stored, answered, key)
		}
		takePublishedNotice(t, r.runner, published[1], r.runner.now())
		run()
		if still, attempts := r.still(rows[0]); still {
			t.Fatalf("the notice's row after its take is held on %d attempts, want it finished", attempts)
		}
		run()
		if got := len(publisher.attempts); got != len(published) {
			t.Fatalf("replaying the finished row made %d publishes, want the original %d attempts only", got, len(published))
		}
		if after := r.seenSince(mark.row, roleMessagesTo(turn.token)); len(after) != 1 {
			t.Fatalf("the role messages to %s after the replay = %+v, want the one notice", turn.token, after)
		}
	})

	t.Run("7 the retro the done opens still waits behind the running turn and goes out at its end", func(t *testing.T) {
		t.Parallel()
		r, turn, _, _ := closedBehindItsTurn(t)
		r.run(ofKind(record.OutboxKindRoleMessage))
		r.retroQueuedBehind(turn)
		endTurn(r.ctx, t, turn.machine, turn.token)
		sent := r.delivered(turn.machine)
		if prompted := promptsAfter(turn.conn, 1); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID || sent.RetroRun != 1 {
			t.Fatalf("the implementer's prompts after its turn = %+v with %+v held, want the retro's task of run 1, once", prompted, sent)
		}
	})
}
