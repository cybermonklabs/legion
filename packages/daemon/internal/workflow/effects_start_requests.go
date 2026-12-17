package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// queuedRow builds an outbox row. A worker start passes through startRowOnPlan here or through
// startOrOwe, which already has the started task's plan. Both paths give the worker its branch and,
// for the reviewer and a role of the deployment or of the plan (NamesTheRound), name the review
// round in its task when the text does not already name it. The reviewer's task ends with the
// daemon's two sentences of the review round (namingTheReviewRound) in each phase, and a review
// step of a role of the deployment or of the plan with the one sentence of the commit it read
// last, or of the commit another agent's review read, so a kind of task added later cannot be
// queued without them.
//
// The selected run owns the entry and the reviewed-head row. RoundNamed carries the composition
// fact through the queue, so neither a later row update nor task text can compose it twice.
// A start whose task holds the sentences already comes with that fact, and is queued as it is
// before any read. Two kinds do: the stored task of its entry - the start of the transition that
// raised the entry, whose task enter stored through namingTheReviewRound in the same
// transaction, the promoted worker's and the owed entry's - and the reviewer's resume task that a
// ready worker's catch-up and the send of an owed entry whose row stores no task name from the
// reviewer's row their caller read (readyWorkerTask, sendOwedEntry). That is a fact the start
// carries and never a reading of the task's text, which can quote either sentence, a retry's
// reason among it.
func queuedRow(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.OutboxPayload, at time.Time) (record.OutboxRow, error) {
	start, ok := payload.(record.SuperviseRequest)
	if !ok {
		return record.NewOutboxRow(issue, payload, at)
	}
	return StartRow(ctx, tx, store, issue, start, at)
}

// StartRow builds a worker's start, including a start queued for news alone.
func StartRow(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start record.SuperviseRequest, at time.Time) (record.OutboxRow, error) {
	return startRowOnPlan(ctx, tx, store, issue, start, at, nil)
}

// startRowOnPlan uses the caller's plan when it already read the scope of this start.
func startRowOnPlan(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start record.SuperviseRequest, at time.Time, stored *record.StoredPlan) (record.OutboxRow, error) {
	if start.Op != "start" || (start.Task == "" && !start.News) {
		return record.NewOutboxRow(issue, start, at)
	}
	if start.Phase != "" && start.Role != claim.RoleArchitect && start.RetroRun == 0 {
		if err := nameStartBranch(ctx, tx, store, issue, &start, stored); err != nil {
			return record.OutboxRow{}, err
		}
	}
	if start.Task != "" && NamesTheRound(start.Role) && !start.RoundNamed {
		named, err := roundTaskOnPlan(ctx, tx, store, issue, &start, stored)
		if err != nil {
			return record.OutboxRow{}, err
		}
		start.Task, start.RoundNamed = named, true
	}
	return record.NewOutboxRow(issue, start, at)
}

// RoundTask names the round of the stored run this start addresses, never another task's role row.
// A task at a join whose review step runs (TaskScope.reviewOpen, tester+reviewer in testing) is
// named as in reviewing, since the reviewer works its round there.
func RoundTask(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start *record.SuperviseRequest) (string, error) {
	return roundTaskOnPlan(ctx, tx, store, issue, start, nil)
}

func roundTaskOnPlan(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start *record.SuperviseRequest, stored *record.StoredPlan) (string, error) {
	if start.RoundNamed || !NamesTheRound(start.Role) {
		return start.Task, nil
	}
	standing, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	if standing == nil {
		return namingTheReviewRound(start.Task, start.Role, "", nil, record.PhaseRow{}, ""), nil
	}
	project, err := claim.ProjectToken(standing.Project)
	if err != nil {
		return "", err
	}
	token, err := start.ClaimOf(project, issue)
	if err != nil {
		return "", err
	}
	var run record.Run
	var found bool
	if start.PlanTask != "" && start.Entry == 0 {
		run, found, err = store.LastRunOfRole(ctx, tx, issue, standing.Generation, start.PlanTask, start.Role)
	} else if start.Entry != 0 {
		run, found, err = store.RunOfEntry(ctx, tx, issue, standing.Generation, token, start.Role, start.Entry)
	} else {
		run, found, err = store.RunOfClaim(ctx, tx, issue, standing.Generation, token)
	}
	if err != nil {
		return "", err
	}
	if !found || run.Role != start.Role || start.PlanTask != "" && run.Ref.Task().String() != start.PlanTask {
		return namingTheReviewRound(start.Task, start.Role, "", nil, record.PhaseRow{}, ""), nil
	}
	if stored == nil {
		stored, err = store.Plan(ctx, tx, issue, standing.Generation)
		if err != nil {
			return "", err
		}
	}
	rows, err := store.Phases(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	row, _ := record.StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Place().Place)
	at, _ := run.Phase()
	if scope, ok := scopeOn(*standing, stored, run.Ref.Task().String()); ok {
		at = scope.at()
		// A task at a join whose review step runs is named as in reviewing (RoundTask).
		if scope.reviewOpen() {
			at = phase.Reviewing
		}
	}
	var roles []record.PlanRole
	if stored != nil {
		roles = stored.Roles
	}
	if !keepsOneReviewCommit(roles, start.Role) {
		row, err = reviewHistoryRow(ctx, tx, store, *standing, run.Ref.Task().String(), row, []record.Run{run})
		if err != nil {
			return "", err
		}
	}
	row = reviewRunRow(row, run)
	other, err := otherReviewForRound(ctx, tx, store, *standing, at, stored, rows, row)
	if err != nil {
		return "", err
	}
	return namingReviewRun(start.Task, run.Role, at, stored, row, run, other), nil
}

// A stored run keeps its type when a later plan changes the role or type at its place.
func namingReviewRun(task string, role claim.Role, at phase.Phase, stored *record.StoredPlan, row record.PhaseRow, run record.Run, other string) string {
	if claim.IsDeploymentRole(role) {
		if !stepTypeNamesTheRound(role, at) || plan.Type(run.Kept.Type) != plan.TypeReview {
			return task
		}
		return namingReviewHead(task, row.ReviewedHead, other)
	}
	return namingTheReviewRound(task, role, at, stored, row, other)
}

// startMarks are the marks a start's request carries beside its entry, which tell the outbox and
// the claim's machine how to read that entry and that task, and how to start the claim
// (record.SuperviseRequest), and the one mark the record reads instead, whether the start is news
// of its issue. The zero value marks none of them, which is a start of the work of an entry the
// claim is behind, resuming the session the claim records, and news of the issue.
type startMarks struct {
	// resend marks work of the entry the run already names: a held phase's retry or
	// a level-entry resume. The latter uses that entry to fence its start row and queues its
	// delivery at entry zero. An owed-entry send needs no mark: its claim is behind the entry.
	resend bool
	// resumeTask says the task is the phase's resume task (ResumeTask), so a claim that
	// already holds a task of this generation and phase is given it once it is ready and the
	// start delivers none (record.SuperviseRequest.ResumeTask). The promotion's start of a
	// mid-phase worker sets it (StartPromotedWorker), and so do the boot's resume, the cutover's
	// repair and the silence repair of a claim level with the entry its run names
	// (startSuspendedOwner, which booted and cutoverMergerRepair share, and repairSilence).
	resumeTask bool
	// roundNamed says the task ends with the daemon's sentences of the round already
	// (record.SuperviseRequest.RoundNamed), so the queue adds none (queuedRow). The three starts
	// that send the stored task of the entry they carry (record.RunEntry.Task), as enter
	// stored it with the sentences, word for word as the record holds it, set it: a transition's
	// start and the promotion's start of a mid-phase worker, each sending what enter answers
	// (start, StartPromotedWorker), and the send of an owed entry whose run stores a task
	// (sendOwedEntry). An owed run with no stored task composes its own round from its entry and
	// step row. NamesTheRound limits the mark to roles whose tasks can carry these sentences.
	roundNamed bool
	// ruleResume says the start is the boot's start of a claim the daemon itself suspended, so the
	// outbox finishes the row rather than retrying the claim it resumed when that claim spends its
	// launch budget (record.SuperviseRequest.RuleResume). The boot sets it on the two starts it
	// makes of such a claim, and no other start carries it: its resume by rule (booted) and the
	// cutover's one-time repair of a merger the idle release suspended (cutoverMergerRepair), whose
	// starts one builder makes (startSuspendedOwner). The mark names the door the start comes
	// through — the boot's resume of a claim the daemon suspended, where the outbox finishes the
	// row rather than retrying a claim that is spending its launch budget — and not the task's
	// text. So each of the two carries it on the work of the entry its role's run names as
	// well as on the phase's resume task (sendOwedEntry), and changing what the task says does not
	// change whose budget is at risk.
	ruleResume bool
	// freshSession says the start must not resume the session the claim records but begin one of
	// its own (record.SuperviseRequest.FreshSession). Only the operator's `legion claims retry
	// --fresh-session` asks for it, which reaches the retry of a held phase alone (restart).
	freshSession bool
	// readmission names the person's re-admission that produced the start
	// (record.SuperviseRequest.Readmission), which starts the hour of its claim's failed launches
	// over once for each claim: the promotion's start of a mid-phase
	// worker names the tree's (StartPromotedWorker), and a step's start names what start reads for
	// it, the re-admission its wait kept or the first step's of a generation a re-admission opened
	// (start). Every start of a held root that a person's todo on it writes names that todo,
	// whatever door it comes through (started, withReadmission). No other phase worker's start
	// names one.
	readmission *record.Readmission
	// reasserts says the start sends work the record already owes the role rather than carrying
	// a fact new to the record, so it marks no movement of the issue (reassertion, startOrOwe). It
	// rides on no request: started reads it to tell startOrOwe which movement the start is, and
	// the outbox never sees it. sendOwedEntry sets it on every start it writes, which is where
	// the rule for the sends of an owed entry stands, and the three doors that send a claim level
	// with its entry the phase's resume task set it too, the boot's resume by rule, the cutover's
	// repair of a merger the `awaiting_merge` cutover left stopped and the silence repair
	// (startSuspendedOwner, which booted and cutoverMergerRepair share, and repairSilence), since
	// that resume is the same work sent again. The other three starts are news of the issue and
	// leave it unset: a transition's start and the promotion's start of a mid-phase worker, each
	// raising the entry it hands (enter), and the held phase's retry, which an architect's or an
	// operator's own request brings (restart).
	reasserts bool
	// fix is the number of the fix the start is of (record.SuperviseRequest.Fix), 0 for a start of
	// the step's own run, fixFrom the head the fix's working copy is made at, and fixBranch the
	// fix's own branch (record.SuperviseRequest.FixBranch, fixBranchOf), which every start and
	// resume of a fix names whether or not a push of it is recorded. A fix's start is written
	// beside the line of starts that wait for a slot (record.Store.EnqueueFixStart), never through
	// it (startOrOwe): it runs beside the task's other steps, whose own starts keep their place in
	// that line. moveTo is the head the task's working copy moves to before the task
	// (record.SuperviseRequest.MoveTo), "" for none.
	fix                        int
	fixFrom, fixBranch, moveTo string
	// afterSignOff belongs only to the first merge start caused by that sign-off.
	afterSignOff bool
}

// started enqueues the start each of its eight callers makes, each of which has held role to one
// that works a phase and composed the task itself. A level resume carries the run's existing entry
// as its start row's fence; its delivery carries entry zero. Each caller names its own marks. This is
// the one place a start of a phase worker is built, so a reader
// asking what such a row carries reads this request and no other, and a field added here
// reaches every one of those starts. The agent of the step the start is a run of
// (record.SuperviseRequest.Agent, plan.AgentID) comes from role's own step on s's task.
// startRequest uses s.of(role) and stepAgent, including a later joined step.
// The same rule applies to every phase-worker start. Its agent is
// "" only where stepAgent names none: an issue whose key records no steps, a walk with
// no plan rows, the merge, and a step of the key owner. The claim a named start reaches records
// that agent as its session's, resuming its session where it holds that agent already and beginning
// a session of its own where its session is another agent's (supervise.Claim.SessionAgent). It
// goes through startOrOwe, except for a fix's start and resume (enqueueFixStart), so the worker
// comes back on the one row that carries its new task, and that row waits for the issue's admission
// slot where the phase it starts holds one: a transition's start into a phase that keeps a slot
// puts a worker to work on the change, which is exactly what the cap counts. The issue carries the
// phase the transition wrote on it, so the rule reads the phase the start is for. Whether the
// start is news of its issue is marks.reasserts, handed on as the movement startOrOwe or
// enqueueFixStart marks or leaves unmarked. The start names the claim of the worker on role's
// step of s's task, the claim
// of that task's open run the role works (taskWorkerNamed, taskWorker: the run its entry opened on
// the claim the start's rule chose, record.StepRunClaim), which the executor reaches where it is
// not the role's own token. A fix's start and resume use enqueueFixStart instead: they take no
// slot and replace no pending start of the task's other steps.
//
// It is also the one rule of where a start of a phase worker begins its working copy
// (record.SuperviseRequest.StartAt, startAtOf), read here so every start names it alike whichever
// door it came through. A start of an issue on a next change, on the issue's own working copy,
// names the issue's branch, which the merge the change starts from moved (nextChangeStartAt),
// until the issue's mark says the start at that branch has run in the issue's generation
// (record.Issue.BranchStartedGeneration), and names none from then on; a change whose run before
// merged nothing in the issue's own repository names none at all.
// The mark is the one fact read, not the door, the claim or the other phases rows: the supervisor
// writes it once the shim has started the working copy at the branch and before the task reaches
// the agent (record.Store.MarkBranchStarted), so a start written before it — the change's first
// start, a retry or an owed send of an entry whose start never ran, the return out of
// awaiting_children of a parent whose start the pass ended or retired — names the branch, and a
// start written after it — a later entry of any role, on a working copy that holds the change's
// work — names none. A copy of the issue read before the mark names the branch once more, which
// costs nothing: the supervisor reads the mark before it asks the shim and skips a start that
// has run, and the shim changes nothing where the working copy already stands at the branch's
// commit (workspace.StartAtBranch).
// A task with a branch of its own starts from its needs' work instead, through the join of those
// branches.
//
// One of the eight is called from outside the engine's own transitions: sendOwedEntry, which
// admission calls through SendOwedEntry for the claims it sweeps and for the slot it repairs
// (admit's owedEntryRoles and resumeSlottedWorkers), which readyWorkerTask calls for a worker
// whose agent has just reported ready while its claim stands below the entry its run
// names (catch_up.go), which the boot's resume by rule and the cutover's repair call for a
// suspended claim standing below it (startSuspendedOwner, for booted's claims and for the
// released mergers of cutoverMergerRepair), and which the silence repair calls for a silent claim
// standing below it (repairSilence). A ready worker level with that row is given the phase's
// resume task instead, and that one start is enqueued directly rather than through startOrOwe, for
// the reason StartOrOwe's own comment gives, built by the same builder (startRequest), unless its
// work is a running fix, whose resume comes here through resumeFix.
func (e *Engine) started(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, task string, entry int64, marks startMarks) error {
	move := newsOfTheIssue
	if marks.reasserts {
		move = reassertion
	}
	worker, err := e.taskWorkerNamed(ctx, tx, s, role)
	if err != nil {
		return err
	}
	if marks.readmission == nil {
		marks.readmission = readmissionIn(ctx, s.issue.Key)
	}
	start := startRequest(s, role, worker, task, entry, marks)
	start.StartAt = startAtOf(s)
	if start.Fix > 0 {
		return enqueueFixStart(ctx, tx, e.store, s.issue.Key, start, e.now(), move, s.plan)
	}
	return startOrOwe(ctx, tx, e.store, e.cfg.SlotRule, s.issue, start, e.now(), move, s.plan)
}

// readmissionKey is the context key of the re-admission withReadmission names.
type readmissionKey struct{}

// withReadmission answers ctx naming r, a person's re-admission that opens no generation: a todo on
// a held root, which releases the hold in the root's own generation (releaseHeldRoot). Every start
// of r's issue written on the answered ctx names r (started): the held phase's retry (restart), the
// start of a review round the retry settles and the restart of a stopped task at its first step
// (startAtFirstStep), each a start of that one move, so each claim it reaches starts the hour of its
// failed launches over once for it. A start the move leaves to a later
// fact keeps r on the wait that holds it, which the start the wait later writes names: the held
// start of a wait on open children (childrenHold.Readmission, record.ChildrenWait.Readmission), the
// start of a step that waits for its agent (start, record.WaitedStart.Readmission) and the first
// step of a stopped task left waiting at no act (waitAtNoAct, startReady). The re-admission the
// record keeps for a generation one opened (record.Issue.Readmitted) is read where that generation's
// first phase starts instead, since those starts come in later facts.
func withReadmission(ctx context.Context, r record.Readmission) context.Context {
	return context.WithValue(ctx, readmissionKey{}, r)
}

// readmissionIn is the re-admission ctx names (withReadmission) where it is of issue, and nil
// otherwise.
func readmissionIn(ctx context.Context, issue string) *record.Readmission {
	if r, ok := ctx.Value(readmissionKey{}).(record.Readmission); ok && r.Issue == issue {
		return &r
	}
	return nil
}

// startAtOf is where a start of s's step begins its worker's working copy (started's rule): the
// issue's branch, which the merge it starts from moved (nextChangeStartAt), for a start of an issue
// on a next change whose start there has not run in its generation
// (record.Issue.BranchStartedGeneration), and none otherwise, a change whose run before merged
// nothing in the issue's own repository among them. The branch is legion/<KEY>, the issue's own,
// and the merge is the newest merge of the run the change left in that repository
// (record.Issue.NextChangeStart), never the merge snapshot, which can be a linked merge of another
// repository. So only a start on the issue's own working copy names it: a run with no plan rows,
// which every next change is until a plan of its generation is registered, and a task of a plan
// that holds the issue's branch (Walk.Branch). The start of a task on a branch of its own starts
// that branch from its needs' work (record.TaskBranch), in a working copy of its own, and names
// none, so the start at the branch, the mark it raises and the head it fills
// (record.Store.FillNextChangeStartHead) are the issue's working copy's alone.
func startAtOf(s TaskScope) *record.StartAt {
	issue := s.issue
	if issue.BranchStartedGeneration >= issue.Generation || s.walk.Branch != "" && s.walk.Branch != claim.IssueBranch(issue.Key) {
		return nil
	}
	return nextChangeStartAt(issue)
}

// startRequest is the start of role's worker on s's step, at entry, with task and the marks of its
// door: the one builder of a phase worker's start, which started writes for its doors and the
// ready of a claim level with its entry enqueues as it is (readyWorkerTask). It names the plan task
// whose step it starts (record.SuperviseRequest.PlanTask) for every start of a run with plan rows,
// and none for a run with none (the task pullRequestTask answers), which is what
// Store.EnqueueStart matches a pending start by, the phase of the place of that step
// (TaskScope.workPhase), or the join's lead phase for each joined step (TaskScope.join), which
// record.Store.StepStands uses to fence delivery. It names the generation the start serves
// (record.Issue.GenerationOf), worker's claim (record.SuperviseClaimNamed), and the agent of the
// role's own step (s.of(role), stepAgent), including a later joined step.
func startRequest(s TaskScope, role claim.Role, worker claim.Token, task string, entry int64, marks startMarks) record.SuperviseRequest {
	issue := s.issue
	view := s.of(role)
	queuedPhase := s.workPhase()
	if s.join != "" {
		queuedPhase = s.join
	}
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: worker, Task: task, PlanTask: s.pullRequestTask(),
		Generation: issue.GenerationOf("start", role), Phase: queuedPhase, Entry: entry, ResendEntry: marks.resend,
		ResumeTask: marks.resumeTask, RoundNamed: marks.roundNamed && NamesTheRound(role), RuleResume: marks.ruleResume,
		FreshSession: marks.freshSession, AfterSignOff: marks.afterSignOff && role == claim.RoleMerger, Agent: stepAgent(view),
		Readmission: marks.readmission, Fix: marks.fix, FixFrom: marks.fixFrom, FixBranch: marks.fixBranch, MoveTo: marks.moveTo}
}

// enqueueFixStart writes the start of a fix's task as one outbox row in the caller's own
// transaction, beside the line of starts that wait for a slot (record.Store.EnqueueFixStart): it
// carries no slot mark, so neither that line nor admission's repair of it reads it, and no start
// of the task's other steps takes it out, nor it that start. The fix's own start puts a worker to
// work on new work, so it is news of its issue and marks the issue moved, as startOrOwe marks a
// transition's start; a resume of the fix (resumeFix) sends work the record already owes, and
// marks nothing (reassertion).
func enqueueFixStart(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.SuperviseRequest, at time.Time,
	move movement, stored *record.StoredPlan) error {
	if payload.Task == "" || payload.Phase == "" {
		return fmt.Errorf("the start of fix %d of %s requires a task and a phase", payload.Fix, issue)
	}
	row, err := startRowOnPlan(ctx, tx, store, issue, payload, at, stored)
	if err != nil {
		return err
	}
	if move == newsOfTheIssue {
		if err := store.MarkIssueMoved(ctx, tx, issue, at); err != nil {
			return err
		}
	}
	return store.EnqueueFixStart(ctx, tx, row)
}

// movement says whether a start of a phase worker is news of its issue, which startOrOwe marks
// (record.Store.MarkIssueMoved). It is a type of its own rather than a bare bool because it is
// handed beside the start's own moment and request, where a bare bool says nothing at the call
// site of what it decides.
type movement bool

const (
	// newsOfTheIssue is a start that carries a fact new to the record: a transition putting a
	// worker to work on the entry it raised, the promotion's start of a mid-phase member, which
	// raises one too, and a held phase's retry.
	newsOfTheIssue movement = true
	// reassertion is the daemon sending a phase worker again work the record already owes it:
	// every send of an owed entry (sendOwedEntry) and the phase's resume task sent to a claim
	// level with its entry by the boot's resume by rule, by the cutover's one-time repair
	// (cutoverMergerRepair) and by the silence repair. It is no movement of the issue (startOrOwe
	// says why).
	reassertion movement = false
)

// StartOrOwe writes the start of a phase worker as one outbox row in the caller's own
// transaction: the caller's own request, the task on it. The outbox's start case does the whole
// start on that row — it stops the role elsewhere, re-points a carried claim at this tree,
// provisions the workspace and creates the claim when there is none, records the start against
// the claim, spawns, resumes or retries it by state, and delivers the task — so a worker that
// comes back comes back with its work, rather than spending a turn asking what it is for.
//
// It is exported for the tests of other packages that queue a start the way the engine does
// (internal/admit's slot cases, internal/daemon's outbox cases), so that what those cases write
// is the row production writes. The one production caller is Engine.started, which is where the
// entry a start hands and each of its marks are set, so production code adds no caller here: a
// request composed at this call would carry no entry and no mark. Admission's start of a
// mid-phase worker goes through started too, by way of Engine.StartPromotedWorker (admit's
// startMidPhaseMembers).
//
// A start whose issue keeps one of the cap's slots in the phase it starts is marked for it,
// and the outbox holds such a row unclaimable while the issue holds no slot (store.go's
// outboxInOrder). A start in accepting, retro or merging requires a live binding for that mark.
// The cap counts the issues the daemon has started that keep a slot, each holding its row from
// its start while it stands where the rule keeps one, except while it waits on another issue
// (record.KeepsSlot, blockers.waitsOf), so a start claimable at once
// would put a worker to work on an issue holding no slot — where the cap is full that is what
// it would do — and a worker put to work on an issue the cap has not admitted is what a start
// of a phase worker may never be. A transition's start, admission's start of a mid-phase member,
// the boot's resume by rule, the silence repair and the cutover's one-time start of a merger the
// `awaiting_merge` cutover left released (cutoverMergerRepair) all come through here, and all five
// come through Engine.started, so each of them waits where the issue keeps a slot at the phase
// it starts. The mark is this function's and not the caller's: it is the slot rule's reading
// of the issue's record and the phase the start carries (record.SlotRule.KeepsSlotAt) — the
// daemon's own here, and the engine's own for every start Engine.started writes (Config.SlotRule)
// — never a decision of one request. StartOrOwe reads the issue in the caller's transaction;
// Engine.started already has the record, including any binding the transition just wrote.
// Every caller writes the phase on the record before it calls, so the payload's phase is the
// phase the issue stands in. The row carries its task while it waits, so the delivery is made as
// soon as the slot comes and the worker is up.
//
// A start the rule leaves unmarked stands in no waiting line — Store.OwedStarts lists a marked
// row alone, since that line is about slot-waiting — and it is coalesced like every other start
// of a phase worker. Store.EnqueueStart takes out the issue's pending start that names a phase,
// carries that phase's task and waits for what this start waits for, so a retro's or a merger's
// start is written in place of the start the issue already holds rather than beside it: two
// rows serving the phase the issue stands in, at its own generation and at one entry, would
// start its worker twice for one piece of work, and no fence of the outbox's ends the second.
// That pair is what the held phase's retry writes (restart, which sends the entry its row
// already names), while the first start is still queued. The one row is claimable the moment it
// commits, since no slot holds it back, and the outbox's own phase, generation and entry fences
// still end a stale one.
//
// A start that waits for a slot and one that waits for none take each other out nowhere, and
// need not: the phase, generation and entry fences end a stale row. If a binding ends without a
// phase change, ClearSlotBinding removes the mark from every queued start of the issue in
// accepting, retro and merging.
// What keeping the two waits apart keeps is the waiting line, whose place belongs to the row
// that waits and is not an unmarked row's to hand over, and the lane's own order behind a row
// that waits, a close's suspend among it (admit's promotion of a re-admitted tree queues its start
// behind that suspend, so the
// worker comes back after the stop rather than before it).
//
// A start with no task or no phase is refused here, before the mark. The two guards that would
// otherwise catch it both read the mark or the phase: record.validateOutboxPayload asks a task
// and a phase of a marked row alone, and the outbox's phase fence holds a row that names a phase
// alone (daemon's outbox, "serves a phase the issue has left"). While every start was marked,
// validation refused such a row; an unmarked one would now reach a worker with no work and no
// phase to fence it on. Every start the daemon writes here is built by Engine.started, which
// writes the phase the issue stands in and a task its caller composed, so the refusal rejects no
// start the daemon writes today. The task and the phase are also what tells a phase worker's
// start from the issue's other supervise starts, which is how Store.EnqueueStart finds the one
// row an issue holds for a wait (record's pendingPhaseStart), so a start written without them
// would stand beside that row rather than in its place.
//
// The row is written through Store.EnqueueStart, the one statement that takes out the start the
// issue already owes the same task and writes this one in its place: a start of a run with plan
// rows names the plan task whose step it starts (startRequest), and one of a run with none names
// none, so the row is matched by its plan task and not by its claim, and by its role only at a
// join. The starts of two tasks' steps stand side by side, whatever agents work them, and so do a
// tester's and a reviewer's start of one plan task at one phase, the starts of tester+reviewer,
// the one join this release runs: Store.EnqueueStart leaves a pending start of the same plan task
// and the same phase alone only where the two starts' roles differ and both are roles that run
// together (plan.RolesThatRunTogether). Every other start of a task's later step takes the place
// of its earlier step's, of another role and agent as well. The row's creation time is the issue's
// place in the waiting line: an issue that already owes a start of that task and has not had its
// slot keeps that place — what is written is a row of its own carrying that creation time — and
// carries the later transition's task instead, so two transitions of one task before the slot
// start its worker once. The superseded step never starts, which is right — the task has
// left it, so its role never had work to do, while the role the later transition names has it. A
// row that names no plan task, of a run with no plan rows or one the release before wrote, is
// taken out by any start. Where there is no such row — the first start, or one the lane has
// already leased because the slot came — the same statement writes the caller's own row, which
// is what the daemon has always done for back-to-back transitions.
//
// No other start of the daemon's comes through here, and none may: the tree architect's start
// (admit's promotion, awaiting_reconcile.go), which waits for no slot of its own, since the row
// the cap counts is its root's, the production check's look (check.go), the pod wake (wake.go),
// the resume of a cancelled idle release (the daemon's outbox), the roles admission brings back
// beside a member's phase worker (admit's startMidPhaseMembers) and the phase's resume task a
// ready worker level with the entry its run names is given (catch_up.go's
// readyWorkerTask) are enqueued directly and stay claimable at once. None of the first five puts
// a worker to work on a phase, so none of them is the cap's to hold, and a slot they waited for
// might never be offered. The last is sent to a worker already at work on the phase it is in —
// its agent has just reported ready — so in a phase that keeps a slot the issue holds the row the
// cap counts already or gave it back to wait on another issue, a wait that stops none of its
// work, and where the rule keeps no slot the issue needs none (record.KeepsSlot), so this one has
// nothing to wait for in any case. The work of an entry that same ready worker stands below is
// sent through SendOwedEntry, and that start comes through here with the rest.
func StartOrOwe(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.SuperviseRequest, at time.Time) error {
	recorded, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	if recorded == nil {
		return fmt.Errorf("start a phase worker on %s: issue is not recorded", issue)
	}
	return startOrOwe(ctx, tx, store, record.MainRule, *recorded, payload, at, newsOfTheIssue, nil)
}

// startOrOwe is StartOrOwe under rule, told whether the start is news of its issue (movement).
// The starts that are not are written through here all the same, so they take the slot mark, the
// one statement that writes a start and the refusal of a start with no task or no phase from the
// one implementation rather than from a second start path that would have to keep in step with
// this one. rule is the slot rule whose reading of the issue and phase marks the start
// (record.SlotRule.KeepsSlotAt): the engine's own for every start it writes (Engine.started,
// Config.SlotRule), so an engine under a rule that keeps a slot in another phase writes the start
// of that phase waiting for one, and the daemon's own for the exported StartOrOwe its tests call.
func startOrOwe(ctx context.Context, tx pgx.Tx, store record.Store, rule record.SlotRule, issue record.Issue, payload record.SuperviseRequest,
	at time.Time, move movement, stored *record.StoredPlan,
) error {
	if payload.Task == "" || payload.Phase == "" {
		return fmt.Errorf("the start of a phase worker on %s requires a task and a phase", issue.Key)
	}
	if payload.Fix > 0 {
		return fmt.Errorf("the start of fix %d of %s is written beside the line of starts that wait for a slot, never through it (enqueueFixStart)", payload.Fix, issue.Key)
	}
	payload.NeedsSlot = rule.KeepsSlotAt(issue, payload.Phase)
	row, err := startRowOnPlan(ctx, tx, store, issue.Key, payload, at, stored)
	if err != nil {
		return err
	}
	// Putting a worker to work is a movement of the issue (the rule in workflow's dispatchIssue),
	// and it is marked here rather than at each caller because this is where every start of a
	// phase worker but a fix's is written, and enqueueFixStart marks a fix's: every one of them is
	// built by Engine.started, which a transition's start, the held phase's retry, admission's
	// start of a mid-phase member, the sends of an owed entry, the three resumes of a claim level
	// with its entry (the boot's, the cutover repair's and the silence repair's) and a fix's start
	// and resume all go through. The moment is the one the caller was handed, the fact's own, not a
	// clock read again here.
	//
	// It is marked whether or not the row written takes out one the issue already owes: an issue
	// that has waited for its slot since its first start and takes a later transition's task has
	// moved, and the row it keeps is only its place in the waiting line.
	//
	// A reassertion is not marked. It is the daemon sending a phase worker work the record
	// already owes it: every send of an owed entry (sendOwedEntry, whose callers are admission's
	// sweep on every pass and each minute, its slot repair, readyWorkerTask, the boot's resume by
	// rule, the cutover's one-time repair (cutoverMergerRepair) and the silence repair), and the
	// phase's resume task the boot's resume, the cutover's repair and the silence repair send a
	// claim level with its entry. A movement is a fact new to the record, and the
	// daemon's own re-assertions are none (dispatch://INFRA-2560, R3): nothing outside the daemon
	// happened, and the work is not new to the record. The fact that made it so is the one that
	// raised the entry, and that fact marked the issue where it raised it: a transition's phase
	// write (Engine.transition) and its start, which comes through here as news, and a
	// promotion's (admit's promoteHolds and readmit) with its start of a mid-phase member. It is
	// the case of the pod wake (wake.go's wakeRow), whose start brings a woken role back to work
	// it already holds and is enqueued directly, so it marks nothing either. The reason is what
	// the mark is for: the quiet time measures a tree that has stopped, and these sends are the
	// daemon reacting to that stop or closing a difference it already knew of, so marking them
	// would make the measure read its own repair as recovery — a stopped tree's clock set back by
	// the minute sweep sixty times an hour, and the stalled-tree notice put off for as long as
	// the daemon kept sending. When a send works, the worker's own claim steps move the tree
	// through the quiet measure (record.QuietTrees), which is where a recovery is read.
	if move == newsOfTheIssue {
		if err := store.MarkIssueMoved(ctx, tx, issue.Key, at); err != nil {
			return err
		}
	}
	if err := endWaitForStart(ctx, tx, store, issue, payload, at); err != nil {
		return err
	}
	return store.EnqueueStart(ctx, tx, row)
}
