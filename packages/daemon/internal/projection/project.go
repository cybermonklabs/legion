// Package projection joins durable workflow facts into the daemon state response.
package projection

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Inputs are the facts one projection is built from: the transaction it reads through, the
// store it reads with, and the project's own live and durable values as the caller holds them
// at that moment.
//
// They are one value rather than a run of positional arguments because a reader of a call site
// sees which fact each one is, and a fact added to the projection moves no call that does not
// hold it.
type Inputs struct {
	// Tx is the repeatable-read transaction the caller owns, so the record reads and the claims
	// share one snapshot. The projection does not commit it.
	Tx pgx.Tx
	// Store is what every record read goes through.
	Store record.Store
	// Project is the Dispatch project whose pending status writes, held lifecycle rows and open
	// intake give-ups the state lists.
	Project string
	// Issue is the one issue whose record is requested; empty projects the whole state.
	Issue string
	// Cap is the deployment's admission cap (config.Config.AdmissionCap), which the admission
	// block carries beside the lists judged under it (blockers.JudgeAdmission), and which the slots
	// reading names beside the slots in use (record.SlotsReadingOf, api.Admission.Slots).
	Cap int
	// Steps are the design-gate steps the deployment gates (config.Gates.Steps). Each root's
	// view answers the steps its tree is gated on, which these steps and the root's gate rows
	// make (record.TreeSteps); the empty list gates none.
	Steps []record.DesignStep
	// Experiments are the project's declared experiments (config.Project.ExperimentsDeclared),
	// whose order each issue's `assignments` ride in (assignmentViews); the empty list declares
	// none, and every answer a record still holds then rides in the experiments' names.
	Experiments []config.Experiment
	// Claims are the supervision claims of this moment, which the claim views are built from.
	Claims []supervise.Claim
	// ClaimsOf, where it is set, is read for the claims in place of Claims, once the admission
	// judgement has named the roots of the live trees (blockers.AdmissionJudgement.Live), with the
	// records the state lists: one issue's record (the record route) reads only the claims its
	// entry needs, its own issue's and, where its tree is live, its tree's members', beside the
	// project's live claims (internal/daemon's source.Record), and judges liveness by the rule the
	// quiet measure reads.
	ClaimsOf func(issues []record.Issue, liveRoots map[string]struct{}) ([]supervise.Claim, error)
	// Stranded are the claims the daemon judges nothing will wake (workflow.Stranded), handed
	// in because that judgement reads the gated steps and the released wakes over the store and
	// this package may not read internal/workflow: it is what says an issue's work has stopped
	// on its worker rather than on its place in a queue (whyStates), and the caller reads it in
	// the same transaction, so the state is still one snapshot. Nil is nothing stranded.
	Stranded []supervise.Claim
	// Reports is each claim's latest capability report, by claim (LEGION-663): a claim with one
	// shows it whatever its incarnation — the view carries the reporting process's, for a reader
	// to compare with the locator's — and a claim with none shows no capabilities. Nil is no
	// reports.
	Reports map[claim.Token]capabilities.Report
	// Wakes is every wake a claim waits on as one list (api.WakesWaitingOf): both lanes the
	// daemon's pacing holds, and the launches it holds out of the pacing for their claims' failed
	// launches. The state names the paced ones under `wakesWaiting` (api.PacedWakes), and each
	// claim view names the one its own claim waits on, so the two come from one list and cannot
	// disagree. Nil is a daemon holding none, which is every moment outside a wave and a hold.
	Wakes []api.WakeWaiting
	// Now is the instant the held rows are read at (record.Store.HeldRows) and their waits are
	// measured from.
	Now time.Time
	// SlotRule is the slot rule the state is read under (record.SlotRule), so the line, the held
	// words and the answer of `why` name each issue by the rule that placed it. The zero value is
	// the daemon's own rule (record.SlotRule.OrMain), the one the daemon reads its state under.
	SlotRule record.SlotRule
	// HolderClaims are the roles of the project's slot holders as a slot holder's state reads them
	// (each claim with the oldest start of its role the outbox holds and the wake of a released pod
	// coming back for it, and each role with a start and no claim yet), read by the caller in this
	// transaction through the statement the admission pass's tick reads them through
	// (record.Store.HolderClaims), which is the one that holds when a suspended or a retired claim
	// stopped. They are the only claims the slots reading reads: nil reads no claim, so every
	// holder reads as one no role of which has a claim or a start on its way.
	HolderClaims []record.HolderClaim
	// Rounds is the workflow core's judge of whether a review round waits on GitHub's merge state
	// (RoundJudge), which alone decides each `mergeWait` the state serves. nil serves none: a daemon
	// with no workflow runs no review round, and a test of other views needs none.
	Rounds RoundJudge
}

// RoundJudge is the workflow core's judge of an issue's review rounds as the state reads them
// (workflow.Engine.RoundsWaitOnMergeState): for each task in rounds, task "" for an issue with no
// plan rows, whether its round stands and waits on GitHub's merge state for the pull request rounds
// names for it, the task's own or one it links, all on one load of the issue's state as the record
// holds it in tx. The engine asks the core for a read of that state wherever this holds (the core's
// RoundReadOwed, over the same approval), so the state serves a wait only for rounds the daemon
// reads GitHub for.
type RoundJudge interface {
	RoundsWaitOnMergeState(ctx context.Context, tx pgx.Tx, issue string, rounds map[string]record.PullRequest) (map[string]bool, error)
}

// rounds is the judge of the review rounds a projection serves waits for (Inputs.Rounds) with the
// transaction it reads in (Inputs.Tx); the zero value judges no round waiting.
type rounds struct {
	judge RoundJudge
	tx    pgx.Tx
}

// waiting is which of the open review rounds of issue, the pull request each is on by task, the
// workflow core judges waiting on GitHub's merge state (RoundJudge), asked once for the issue so
// its state is loaded once; none where open is empty or there is no judge.
func (r rounds) waiting(ctx context.Context, issue string, open map[string]record.PullRequest) (map[string]bool, error) {
	if len(open) == 0 || r.judge == nil {
		return nil, nil
	}
	return r.judge.RoundsWaitOnMergeState(ctx, r.tx, issue, open)
}

// ObservedInputs are the facts the observed view's part of the state is built from (Observe): the
// fields of Inputs that it reads, each the same fact as the field of Inputs of the same name. They
// are a value of their own so that the parameter's type says what Observe reads, and the facts of
// the full state alone (Inputs' Experiments, Stranded, Reports, Wakes and HolderClaims) cannot
// reach it. It names no slot rule: the observed view is the daemon's alone, read under the
// daemon's own rule (Inputs.SlotRule's zero value).
type ObservedInputs struct {
	Tx      pgx.Tx
	Store   record.Store
	Project string
	Cap     int
	Steps   []record.DesignStep
	Claims  []supervise.Claim
	Now     time.Time
}

// Project joins durable issue facts to current supervision claims for GET /legion/v1/state. The
// role whose phase entry and given entry each issue's view carries is the role that works its
// current phase (its running step's open run there, record.Issue.RunWorkerAt, or the role of
// that phase on today's line where none runs), the phase entry is the one that role's open run
// raised, or the architect's own phases row's, since the architect runs no step, and the two
// handshake times beside them are that role's claim's,
// but for a tree's own root, whose times are its architect's claim's in every phase
// (supervise.Claim.Handshake).
// When Issue is set it builds only that issue's view; admission still reads the whole project.
func Project(ctx context.Context, in Inputs) (api.State, error) {
	issues, err := in.Store.Issues(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	showIssue := func(key string) bool { return in.Issue == "" || key == in.Issue }
	knownIssues := make(map[string]struct{}, len(issues))
	keys := make([]string, 0, len(issues))
	// lingering is every tree whose root lingers, or closed after it lingered: only a root carries a
	// linger deadline, and a re-admission or a request on the root clears it.
	lingering := make(map[string]bool)
	for _, issue := range issues {
		knownIssues[issue.Key] = struct{}{}
		keys = append(keys, issue.Key)
		if issue.Lingers() {
			lingering[issue.Key] = true
		}
	}
	// Every experiment answer the record holds for this project's issues, by issue key, in one
	// statement (record.Store.Assignments). The database is shared by every project's daemon, so
	// the read is joined to the issue records of project rather than taking the table whole,
	// exactly as the issue read above is filtered to it; it is not listed by the keys in hand,
	// since that list would select the same rows at the cost of a parameter the size of the
	// table. A row says which unit it covers: a `tree` row is its tree root's and every issue of
	// the tree is shown it, an `issue` row is the issue's own. So an issue's answers are its
	// root's tree rows and its own issue rows, which assignmentViews joins.
	assignments, err := in.Store.Assignments(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	// Keep each issue's current plan tasks in the store's task ID order.
	planTasks, err := in.Store.PlanTasksOf(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	tasksOf := make(map[string][]record.PlanTask)
	for start := 0; start < len(planTasks); {
		key := planTasks[start].Issue
		end := start + 1
		for end < len(planTasks) && planTasks[end].Issue == key {
			end++
		}
		tasksOf[key] = planTasks[start:end]
		start = end
	}
	var acts map[string]map[string]record.RunningStep
	if len(planTasks) != 0 {
		acts, err = in.Store.TaskActsOf(ctx, in.Tx, in.Project)
		if err != nil {
			return api.State{}, err
		}
	}
	place := declaredPlaces(in.Experiments)
	slots, err := in.Store.Slots(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	pending, err := in.Store.PendingStatusWrites(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	held, err := in.Store.HeldRows(ctx, in.Tx, in.Project, "", in.Now)
	if err != nil {
		return api.State{}, err
	}
	// The starts that wait because their issue's pod was built without the slot their claim runs in
	// or the role of their step, by issue, each by its role and the claim it acts on
	// (record.WaitingStart, record.SuperviseRequest.ClaimOf): a start waiting on its backoff, one for
	// each role and claim.
	waitingForPod, err := in.Store.StartsWaitingForPodSince(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	giveUps, err := in.Store.OpenIntakeGiveUps(ctx, in.Tx, in.Project, stateNewestGiveUps)
	if err != nil {
		return api.State{}, err
	}
	// The open production checks, by issue: the check is read once for the whole state, since a
	// closed check shows nothing and the open ones are few.
	openChecks, err := in.Store.OpenProductionChecks(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	checks := make(map[string][]api.CheckView, len(openChecks))
	for _, check := range openChecks {
		checks[check.Issue] = append(checks[check.Issue], checkView(check))
	}
	// The five facts each issue's view reads of its own rows — its phase rows, its open runs, its
	// entry runs, its pull requests and its design gates — are each read in one statement before the
	// loop below, which looks each issue up in the answers and makes no statement of its own: the
	// entry runs and the gates of every issue the state lists, and the open runs and the pull requests
	// of every issue it shows (shownKeys). Each bulk read answers an issue what its read by key
	// answers it of what this state reads (record.Store.AllPhases beside Phases, OpenRuns and
	// EntryRuns of many issues at once, ProjectionPullRequests beside PullRequestSetsOf,
	// MergePullRequest and PullRequestOfTask, Gates beside GatesOf), and leaves the rest out: the
	// phase rows are read for the issues of project alone, as the assignments above are, with only the
	// columns this state reads of them (record.Store.AllPhases); the open runs name the role that
	// works each issue's phase and the worker on each role's step (the claim of the run the role
	// works, below), and the entry runs each role's row now; and ProjectionPullRequests loads none of
	// what each pull request remembers of its settled heads, since the state shows none of it and
	// writes no record back. An issue holding no row has no entry, which reads as the empty list, the
	// empty set, the nil merge, no task's pull request and the empty gates. The one read the loop
	// makes is the workflow core's judge of an issue whose review rounds are open with a pull
	// request (Inputs.Rounds, rounds.waiting): one load of that issue's state for all its rounds.
	coreRounds := rounds{judge: in.Rounds, tx: in.Tx}
	phases, err := in.Store.AllPhases(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	// shownKeys are the recorded issues whose views the state builds: every one, or the one a
	// record's projection is for (Inputs.Issue), and none where the record holds no such issue.
	shownKeys := keys
	if in.Issue != "" {
		shownKeys = nil
		if _, recorded := knownIssues[in.Issue]; recorded {
			shownKeys = []string{in.Issue}
		}
	}
	// The set of pull requests, the merge and each task's own pull request of every shown issue, by
	// issue key, from one read of their rows (record.Store.ProjectionPullRequests). The set is each
	// pull request on the branch of its plan's task and each pull request it links, in any repository,
	// which the issue serves under `pullRequests`. The merge is the own pull request of the task that
	// merges, or of the issue where it has no plan rows: what the issue serves as its own pull
	// request, open or merged, and the one pull request of the set whose decision is the reviewer's
	// row's (reviewerOn). Each task's own pull request is what that task's view serves (taskView): the
	// one the latest run of the task's place names, an ended run's too, and, before the place has a
	// run, the one the record ranks for the task.
	pullRequests, err := in.Store.ProjectionPullRequests(ctx, in.Tx, shownKeys)
	if err != nil {
		return api.State{}, err
	}
	// The open runs of every shown issue, which name the role that works its phase and the worker on
	// each role's step (record.Store.OpenRuns).
	runs, err := in.Store.OpenRuns(ctx, in.Tx, shownKeys)
	if err != nil {
		return api.State{}, err
	}
	runsByIssue := byIssue(runs)
	// The entry runs of every issue at once, the runs whose starts raised the entry each role
	// stands on (record.Store.EntryRuns), which pick each role's row now (record.RoleRowNowRun,
	// record.TaskRowNow).
	entryRuns, err := in.Store.EntryRuns(ctx, in.Tx, keys)
	if err != nil {
		return api.State{}, err
	}
	entriesByIssue := byIssue(entryRuns)
	gatesOf, err := in.Store.Gates(ctx, in.Tx, keys)
	if err != nil {
		return api.State{}, err
	}
	// The refusal for good of each issue's branch row at the generation it stands in now, in one
	// statement for the project's issues (record.Store.BranchRefusals), by issue.
	refusals, err := in.Store.BranchRefusals(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	refusedBranches := make(map[string]record.BranchRefusal, len(refusals))
	for _, refusal := range refusals {
		refusedBranches[refusal.Issue] = refusal
	}

	// The admission block is the one judgement of it (blockers.JudgeAdmissionUnder, which builds it
	// with blockers.AdmissionOf), read in this transaction's snapshot like every other fact here,
	// under the rule the state is read under (Inputs.SlotRule), so the line, the held words and the
	// answer of `why` below place each issue by the rule that placed it in the pass. The line it
	// judged, the mirror rows it judged the links from and the facts it read are what each issue's
	// view below is read from, so a member's place and every issue's `why` come from the judgement
	// whose lists the block serves. The block carries the P0 holders as well, the count admission's
	// cap readers make (record.HoldersOf), so the number the state gives is the number the pass
	// admitted under. It is read before the claims, since a reader of one issue's claims
	// (Inputs.ClaimsOf) reads its tree's members only where the judgement names its tree live.
	judged, err := blockers.JudgeAdmissionUnder(ctx, in.Tx, in.Store, in.Project, in.Steps, in.SlotRule, slots, in.Cap, in.Now)
	if err != nil {
		return api.State{}, err
	}
	claims := in.Claims
	if in.ClaimsOf != nil {
		if claims, err = in.ClaimsOf(issues, judged.Live); err != nil {
			return api.State{}, err
		}
	}
	// The wake each claim's own view names, read from the one list the state's `wakesWaiting` is
	// taken from, so a claim view and that list report the same wake (api.ClaimWakes); a launch held
	// out of the pacing is on its claim's view alone.
	claimWakes := api.ClaimWakes(in.Wakes)
	// A claim can work a step of another role; entryOf reads that role's own given entry.
	claimsByToken := make(map[claim.Token]supervise.Claim, len(claims))
	for _, current := range claims {
		claimsByToken[current.Token] = current
	}
	// The project's token, as the claims of its issues spell it (claim.ProjectToken of the
	// Dispatch project key); "" for a key that spells none, whose worker lookup then reaches no
	// claim and reads as given nothing.
	projectToken, _ := claim.ProjectToken(in.Project)

	claimViews := make(map[claim.Token]api.ClaimView, len(claims))
	for _, current := range claims {
		if current.Locator != nil {
			if err := current.Locator.Validate(); err != nil {
				return api.State{}, fmt.Errorf("project claim %s: %w", current.Token, err)
			}
		}
		// Every field of the claim record is served or withheld by a decision, and the view that
		// serves it is built in one place (api.ClaimViewOf, api.ClaimRecordFields).
		view := api.ClaimViewOf(current)
		// Where the claim's update round stands. It is a reading over several of the claim's
		// update columns rather than one column's own value, which is why it is taken here and
		// not in the view's build (api.UpdateStateOf).
		view.UpdateState = api.UpdateStateOf(current)
		if wake, waits := claimWakes[current.Token]; waits {
			view.Wake = &wake
		}
		if report, reported := in.Reports[current.Token]; reported {
			view.Capabilities = api.CapabilityReportViewOf(report)
		}
		claimViews[current.Token] = view
	}

	// Which claim each issue's `architect` and each role of its `workers` show, the slot each issue
	// holds and what Dispatch observes of each issue's own record are decided once, for this view
	// and for the observed view of the state (Observe) alike, by the one definition both read
	// (listIssues), and put on both views' issues by one function (putListed): the two views cannot
	// disagree about what Dispatch observes.
	listed, unrecorded := listIssues(issues, phases, entriesByIssue, slots, claims, projectToken, claimViews, showIssue)

	issueCount := len(issues) + len(unrecorded)
	if in.Issue != "" {
		issueCount = 1
	}
	// The wakes the pacing holds, as the state names them beside the claim views that name
	// their own: one list, set here, so the two readings come from one place.
	projected := api.State{Issues: make(map[string]api.Issue, issueCount), WakesWaiting: api.PacedWakes(in.Wakes)}
	for _, issue := range issues {
		if !showIssue(issue.Key) {
			continue
		}
		entry := listed[issue.Key]
		// The issue's own Dispatch priority, null on the wire for none (api.Issue.Priority).
		priority := api.PriorityView(issue.Priority)
		view := api.Issue{
			Key:           issue.Key,
			Generation:    issue.Generation,
			Status:        issue.Status,
			Repo:          issue.Repo,
			DefaultBranch: issue.DefaultBranch,
			// When this root's linger runs out, nil for every issue that is not a lingering
			// root: it is what a reader of a held issue served no reason reads the suppression
			// of that reason by (api.Issue.LingerUntil).
			LingerUntil: issue.LingerUntil,
			// The parent chain a labelled root is held under, empty for every other record: the
			// hold on it is the ancestry hold, and nothing else on this wire names the chain.
			Ancestry: issue.Ancestry,
			Priority: &priority,
			Workers:  map[claim.Role]api.PhaseView{},
		}
		// Each waiting start by its role and the claim it acts on (record.SuperviseRequest.ClaimOf,
		// api.StartWaitView), once for each role and claim, as the store reads them
		// (record.Store.StartsWaitingForPodSince).
		for _, start := range waitingForPod[issue.Key] {
			view.StartWaitsForPod = append(view.StartWaitsForPod, api.StartWaitView{Role: start.Role, Token: start.Token})
		}
		// The priority Dispatch resolves the issue to, absent where Dispatch sent none
		// (api.Issue.ResolvedPriority), and the issue it resolves it from, empty where it is the
		// issue's own or none (api.Issue.PriorityFrom): an issue Dispatch resolved no priority
		// for has no issue it comes from.
		if issue.Resolved.Known {
			resolved := api.PriorityView(issue.Resolved.Priority)
			view.ResolvedPriority, view.PriorityFrom = &resolved, issue.Resolved.From
		}
		// The correction of the issue's repository and a change still to be made: what tells a
		// reader of a record that names one repository that the issue worked another before, or
		// that Dispatch has named a third the daemon has not applied, and why. Each is one value
		// of the record, served as the wire's two flat keys of it.
		if corrected := issue.RepoCorrection; corrected != nil {
			at := corrected.At
			view.RepoBefore, view.RepoCorrectedAt = corrected.Before, &at
		}
		if change := issue.RepoChange; change != nil {
			view.RepoChangePending, view.RepoChangeReason = change.Pending, change.Reason
		}
		// Why the newest claim release that judged the issue's Dispatch holder left that claim,
		// absent where the record holds none (api.Issue.ClaimLeft).
		view.ClaimLeft = api.ClaimLeftViewOf(issue.ClaimLeft)
		// The phase, the tree, the slot, the claims, and what the root waits on from a person,
		// which is present only while it is in awaiting_person.
		entry.putListed(&view, claimViews)
		tasks := tasksOf[issue.Key]
		// The implementer's view shows the counts of the task its row now stands for (countedTask):
		// the task its row names, or the task of the run that chose its row of no step. A row no
		// task is proven for keeps its own counts, which putListed put on the view.
		if shown, live := entry.workers[claim.RoleImplementer]; live && shown.row != nil {
			if planned := countedTask(issue.Key, issue.Generation, tasks, shown); planned != nil {
				worker := view.Workers[claim.RoleImplementer]
				worker.Pass, worker.BackwardMoves = planned.Counts.Pass, planned.Counts.BackwardMoves
				view.Workers[claim.RoleImplementer] = worker
			}
		}
		// Every experiment answer the issue runs under, a done issue's included: it is what its
		// roles ran with, and nothing redraws it. The three memory fields are the answer of the
		// experiment named `memory` spelled out for the readers that knew it before any
		// experiment was declared (contract 49).
		view.Assignments = assignmentViews(assignments, issue.Key, issue.Tree, place)
		view.MemoryGroup, view.MemoryDrawMode, view.MemoryDrawnAt = memoryOf(view.Assignments)
		// An escalation waits on the controller only while its tree runs. A held issue of a tree
		// that lingers or closed keeps the reason on its record, and shows it again once the tree is
		// re-admitted, which leaves the issue held.
		//
		// The phase the hold took the issue out of is shown whatever the tree is doing, which is
		// the deliberate difference: the reason is a decision to act on and a lingering tree has
		// none, while the phase is a fact of the record, so every issue the body shows at
		// `phase: held` names the phase that stopped wherever the record knows it. A hold whose
		// origin the record does not know (record.Hold.From "") names none, and its empty heldFrom
		// is left out of the body (api.Issue.HeldFrom).
		if issue.Hold != nil {
			view.HeldFrom = string(issue.Hold.From)
			if !lingering[issue.Tree] {
				view.HoldReason = string(issue.Hold.Reason)
			}
		}
		// What the issue's close waits for, from its stored wait (closeWaitView): an issue in
		// verifying, and one before its merge that holds a reported defect.
		closeWait, err := closeWaitView(issue)
		if err != nil {
			return api.State{}, err
		}
		view.CloseWait = closeWait
		// The refusal for good of the issue's branch row, where one stands at its generation.
		if refusal, refused := refusedBranches[issue.Key]; refused {
			view.BranchRefused = &api.BranchRefusedView{Row: refusal.Row, Write: refusal.Write, Kind: refusal.Kind, Reason: refusal.Reason,
				At: refusal.RefusedAt}
		}

		rows := phases[issue.Key]
		// The entry the role of this issue's current phase stands on and the entry that role was
		// given: what a reader tells a role holding the work its run names from one the daemon has
		// still to send that work to (api.Issue.PhaseEntry and GivenEntry). The role is the one of
		// the open run of the issue's running step at its phase (record.Issue.RunWorkerAt), the first
		// in task id order, else of the running step the plan names there, and the architect at
		// admitted, where no step runs: so a root carries them as a child does, the architect at
		// admitted and accepting, and each phase's worker after; a phase no step runs at carries
		// neither, where no run would be read and a difference written for one would never close. No
		// run of a role the issue has moved past is read either, since that role keeps its entry and
		// is sent nothing.
		// The phase entry is the one the start of that step's open run raised (record.Run.Entry,
		// record.Issue.RunAt, the run whose claim's given entry is read beside it), and 0 where the
		// step's run is not open. The architect runs no step and its entry stays on its own phases
		// row: it is read there, at admitted and at its acceptance alike, whose run's start raises no
		// entry.
		// The pair is one task's where the plan serves its tasks: each task carries its own with its
		// role (taskEntry), and this pair, the first task's, stays for a caller that reads one worker
		// per issue, with no role (api.Issue.PhaseEntryRole) to name it by. The role is served where
		// the pair is no task's: the architect at admitted, where no step runs. An issue with no plan
		// rows runs no step: workflow's derivedStanding stands it at admitted.
		issueRuns := runsByIssue[issue.Key]
		for _, run := range issueRuns {
			if run.Wait == nil || run.Wait.EndedAt != nil {
				continue
			}
			cause, err := record.WaitEndCause(ctx, in.Store, in.Tx, issue, run)
			if err != nil {
				return api.State{}, err
			}
			if cause == "" {
				view.Waits = append(view.Waits, api.WaitViewOf(run))
			}
		}
		role := issue.RunWorkerAt(issueRuns, "", issue.Phase)
		stepRun, stepOpen := issue.RunAt(issueRuns, "", issue.Phase)
		workerEntry := func(role claim.Role) claimEntry {
			if stepOpen && stepRun.Role == role {
				if token, ours := stepRun.ClaimOf(projectToken); ours {
					return entryOf(claimsByToken[token], role)
				}
			}
			token, err := claim.NewToken(projectToken, issue.Key, role)
			if err != nil {
				return claimEntry{}
			}
			held, found := claimsByToken[token]
			if !found {
				return claimEntry{}
			}
			return entryOf(held, role)
		}
		if role == claim.RoleArchitect {
			view.PhaseEntry, view.GivenEntry = record.ArchitectRow(rows).Entry, workerEntry(role).given
		} else if role != "" && stepOpen {
			view.PhaseEntry, view.GivenEntry = stepRun.Entry.Entry, workerEntry(role).given
		} else if role != "" {
			view.GivenEntry = workerEntry(role).given
		}
		if len(tasks) == 0 || !slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool { return step.Phase == issue.Phase }) {
			view.PhaseEntryRole = role
		}
		// Beside them the two times of a handshake: when a task of an entry was first queued to a
		// claim and when a turn of its worker first confirmed one (api.Issue.EntryQueuedAt and
		// EntryConfirmedAt), read from the claim's own record of it (supervise.Claim.Handshake),
		// which outlasts the turn that confirmed the task. A tree's own root carries its
		// architect's whatever phase it stands in: in awaiting_person, where no role works, and in
		// each phase a phase role works, where the two numbers are that role's and the times are
		// still the architect's. Any other issue carries the handshake of the role of its current
		// phase, and none in a phase no role works. Either is shown for the issue's current
		// generation alone (handshakeTimes), so a re-admitted root carries neither until its new
		// architect entry is queued.
		handshakeRole := role
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			handshakeRole = claim.RoleArchitect
		}
		if handshakeRole != "" {
			view.EntryQueuedAt, view.EntryConfirmedAt = handshakeTimes(workerEntry(handshakeRole).handshake, issue.Generation)
		}

		// The issue's own pull request is its merge, open or merged, and where it has none the
		// newest open pull request of its set (issuePullRequest), served with the decision of its
		// own review round (reviewerOn): the plugin reads it as the task's own, and its exception
		// for a branch GitHub deleted once that pull request merged holds only where it is merged
		// (packages/pi-shared/src/handoff-record.ts). Each pull request of the set is served under
		// `pullRequests`, each with the decision of its own review round (reviewerOn). Each task of
		// a plan serves its own pull request with the decision of its own latest review round
		// (taskView, reviewerOfTask).
		prs := pullRequests[issue.Key]
		merge, set := prs.Merge, prs.Set
		pr := issuePullRequest(set, merge)
		own := merge
		if own == nil {
			own = pr
		}
		// The reviewer's row is the row of the latest reviewer entry of the task whose pull request
		// the issue serves as its own (reviewerOfTask), and for an issue with no plan rows, whose
		// one task walks the task default, the reviewer's row now on that task (record.TaskRowNow).
		var reviewer record.PhaseRow
		switch {
		case len(tasks) == 0:
			reviewer = record.TaskRowNow(rows, entriesByIssue[issue.Key], issue.Key, plan.DefaultTask, claim.RoleReviewer)
		case own != nil:
			reviewer = reviewerOfTask(rows, entriesByIssue[issue.Key], issue.Key, own.Task)
		}
		view.PullRequest = pullRequestView(own, reviewerOn(reviewer, own, merge))
		view.PullRequests = setPullRequestViews(set, reviewer, merge)
		// The wait the issue's review round serves (api.Issue.MergeWait), where the workflow core
		// judges that the round waits on GitHub's merge state (Inputs.Rounds). An issue with plan
		// rows, whatever their count, serves its merging task's (record.StoredPlan.MergingTask, the
		// one task no task needs), read where that task stands and on that task's own pull request
		// (taskView), and nil where that task's view holds none or the plan names no task that
		// merges. The task is found by its id, never by a pull request's number: the merge the
		// record ranks for the task need not be the pull request the task's run works on. An issue
		// with no plan rows serves the wait of the phase it stands in, on the newest open member
		// of its review round, else its merge (roundPullRequest), so a linked draft cannot hide a
		// member's wait. The issue's open rounds are judged together, on one load of its state.
		if len(tasks) == 0 {
			waitPR := roundPullRequest(set, merge)
			if issue.ReviewRoundOpen() && waitPR != nil {
				waiting, err := coreRounds.waiting(ctx, issue.Key, map[string]record.PullRequest{"": *waitPR})
				if err != nil {
					return api.State{}, err
				}
				if waiting[""] {
					view.MergeWait = mergeWaitView(reviewerOn(reviewer, waitPR, merge), waitPR)
				}
			}
		} else {
			var open map[string]record.PullRequest
			for i := range tasks {
				task := &tasks[i]
				if pr := prs.Tasks[task.Task]; pr != nil && taskRoundOpen(&issue, task, acts[issue.Key][task.Task], entriesByIssue[issue.Key]) {
					if open == nil {
						open = make(map[string]record.PullRequest, len(tasks)-i)
					}
					open[task.Task] = *pr
				}
			}
			waiting, err := coreRounds.waiting(ctx, issue.Key, open)
			if err != nil {
				return api.State{}, err
			}
			var merging, verifying string
			var merges, mergingRead, verifies, verifyingRead bool
			view.Tasks = make([]api.TaskView, len(tasks))
			for i := range tasks {
				task := &tasks[i]
				view.Tasks[i] = taskView(&issue, task, acts[issue.Key][task.Task], prs.Tasks[task.Task], rows, entriesByIssue[issue.Key], issueRuns,
					projectToken, waiting[task.Task])
				if task.State == record.TaskRunning {
					shown := &view.Tasks[i]
					shown.PhaseEntry, shown.GivenEntry, shown.PhaseEntryRole = taskEntry(&issue, task.Task, rows, issueRuns, claimsByToken, projectToken)
				}
				// A task held for a verifying, passed or running, names the task whose verifying holds
				// it: the task the issue's verifying stands over (record.StoredPlan.VerifyingTask), not
				// the plan's sink, which a version that adds a task needing that task moves.
				if view.Tasks[i].Wait == string(record.StepWaitVerifying) {
					if !verifyingRead {
						verifying, verifies = (&record.StoredPlan{Tasks: tasks}).VerifyingTask()
						verifyingRead = true
					}
					if verifies {
						view.Tasks[i].WaitsFor = &api.AgentStepView{Task: verifying}
					}
				}
				if view.Tasks[i].MergeWait != nil {
					if !mergingRead {
						merging, merges = (&record.StoredPlan{Tasks: tasks}).MergingTask()
						mergingRead = true
					}
					if merges && task.Task == merging {
						view.MergeWait = view.Tasks[i].MergeWait
					}
				}
			}
		}

		gates := gatesOf[issue.Key]
		gate := record.SpecGate(gates)
		if gate != nil {
			view.DesignGate = &api.GateView{
				ArtifactID:      gate.ArtifactID,
				CurrentVersion:  gate.LatestVersion,
				ApprovedVersion: gate.ApprovedVersion,
			}
		}
		// The tree's gate as this root stands in it, one entry for each step the tree is gated on
		// (record.TreeSteps): each step the deployment gates, and criteria where the root's
		// architect registered its Verification document beside a deployment that gates spec and
		// not criteria, since that row holds the tree as the spec's does. Only a root holds gate
		// rows — a child's work is held at its root's steps — so a child answers no entry at all
		// rather than one unregistered step for each the deployment gates. The entries are the
		// tree's steps and not the rows: a row of a step the deployment no longer gates is kept in
		// the record, where a deployment that gates it again reads its true state, and is in no
		// entry here, since it holds nothing (classify.DesignGatesOpen).
		if issue.Key == issue.Tree {
			view.GatedSteps = api.GatedStepViewsOf(record.TreeSteps(in.Steps, gates), gates)
		}
		if open := checks[issue.Key]; len(open) > 0 {
			view.ProductionChecks = open
			view.Check = &open[len(open)-1]
		}
		projected.Issues[issue.Key] = view
	}

	// A claim on an issue the workflow does not record — an operator's spawn, which is what Stage 2
	// makes and what the merge-queue holder is — is listed for the claim's sake, and says so
	// (listIssues): an empty phase is no value of the phase enum and an empty status is refused
	// too, so the whole document would be refused over a row that is a legitimate state.
	for _, key := range unrecorded {
		if !showIssue(key) {
			continue
		}
		entry := listed[key]
		view := api.Issue{
			Key:     key,
			Status:  string(api.Unrecorded),
			Workers: map[claim.Role]api.PhaseView{},
		}
		entry.putListed(&view, claimViews)
		projected.Issues[key] = view
	}

	// Each issue's own reading of admission — its place in the waiting line and why it is not
	// working now — is read over this project's own records. The state lists every project's
	// issues, for the sake of a claim on an issue of another, while admission reads the project's
	// own records alone: another project's queued root, and its root a person has answered, would
	// otherwise read as work this daemon neither runs nor admits. They reach one read at all
	// because the issues table is one table shared by every daemon of the database (the issue
	// slots migration, "shared by every daemon of the database").
	own := make([]record.Issue, 0, len(issues))
	for _, issue := range issues {
		if issue.Project == in.Project {
			own = append(own, issue)
		}
	}
	projected.Admission = api.AdmissionOf(judged.Block)
	rows, facts, line, trees := judged.Rows, judged.Facts, judged.Line, judged.Live
	// Each issue the line names carries its own place in it (contract 58), counted from 1 at the
	// front, beside the length of the list it stands in. Nothing is filtered out: a member a
	// Dispatch link blocks stands in the line and takes its place like every other member, and
	// what holds it is `admission.blocked` beside this. The line is built from the project's live
	// records. A record request sets a place only for its projected issue.
	//
	// The parts are counted within the last decision's bands, over the members it ranks, whether
	// or not it is current: admission orders the line and starts from that decision while a fresh
	// read is due (record.LineFacts.RankRanked). A member it does not rank gets no place within a
	// ranked part.
	type bandPart struct {
		band string
		part record.LinePart
	}
	parts := make(map[bandPart]int)
	for _, entry := range line {
		if entry.Band != "" {
			parts[bandPart{entry.Band, entry.Part}]++
		}
	}
	for i, entry := range line {
		key := entry.Issue.Key
		view, shown := projected.Issues[key]
		if !shown {
			continue
		}
		holds := entry.Holds
		standsIn := bandPart{entry.Band, entry.Part}
		view.WaitingLine = &api.WaitingLineView{
			Place: i + 1, Length: len(line),
			Part: entry.Part.String(), Kind: entry.Kind.String(),
			PartPlace: entry.PartPlace,
			HoldsSlot: &holds,
			WaitingOn: entry.WaitingOn,
		}
		if entry.Band != "" {
			view.WaitingLine.PartLength = parts[standsIn]
			if judged.Block.Rank.Setting == record.PriorityFirst {
				placed := api.PriorityView(entry.Priority)
				view.WaitingLine.Priority = &placed
			}
		}
		if entry.Part == record.PartStarting {
			view.WaitingLine.OwnRank, view.WaitingLine.RootKey = entry.Issue.Rank, entry.Issue.Tree
			view.WaitingLine.LegacyRootRank = listed[entry.Issue.Tree].boardRank
		}
		// The moment the work came back is on a member of the returned part alone, and even
		// there the record may not know it — a gate approved by a registration that read no
		// event carries no moment (record.TreeGate.OpenedAt) — so the wire carries `since`
		// where the entry has one and nothing where it has none.
		if !entry.Since.IsZero() {
			since := entry.Since
			view.WaitingLine.Since = &since
		}
		// New starts wait behind returned work in the same band.
		returned := bandPart{entry.Band, record.PartReturned}
		switch {
		case facts.RankFallback:
			view.WaitingLine.Reason = fallbackLineReason(entry)
		case entry.Band == "" && facts.RankRanked > 0:
			view.WaitingLine.Reason = unrankedLineReason(facts.RankRanked)
		default:
			view.WaitingLine.Reason = waitingLineReason(entry, view.WaitingLine.PartLength, parts[returned])
		}
		// A root whose tree the operator holds is passed over until the operator's close, whatever
		// its place says, so its sentence names that hold (operatorHeldReason).
		view.WaitingLine.Reason = operatorHeldReason(view.WaitingLine.Reason, entry, facts.Lifecycles)
		projected.Issues[key] = view
	}
	// What the slots in use are spent on: each holder counted by what it is doing, the two
	// readings of started work that waits without a slot, and the holders that rank below the
	// first issue that waits for one, with the sentence `legion state` prints for them. It is read
	// by the one assembly the admission pass's tick reads it by (blockers.SlotsReading), over the
	// judgement, the line and the block's `blocked`, so the body, its line and the tick notice give
	// one reading of one project. Each holder's `slot` carries the state it was counted under and
	// when it entered it.
	reading, holders := blockers.SlotsReading(blockers.SlotsInputs{
		Cap: in.Cap, Issues: judged.Issues, Slots: slots, Rows: rows, Facts: facts, Line: line,
		Blocked: projected.Admission.Blocked, Claims: in.HolderClaims, Stranded: in.Stranded,
	})
	projected.Admission.Slots = &reading
	for key, holder := range holders {
		view, shown := projected.Issues[key]
		if !shown || view.Slot == nil {
			continue
		}
		slot := *view.Slot
		slot.State, slot.Since = string(holder.State), holder.Since
		view.Slot = &slot
		projected.Issues[key] = view
	}
	// State reports each issue's own and tree root's Dispatch board ranks for this project.
	// An issue listed only for a foreign claim carries neither.
	ownByKey := make(map[string]record.Issue, len(own))
	for _, issue := range own {
		ownByKey[issue.Key] = issue
	}
	for _, issue := range own {
		view, shown := projected.Issues[issue.Key]
		if !shown {
			continue
		}
		view.Rank = issue.Rank
		if root, recorded := ownByKey[issue.Tree]; recorded {
			view.RootRank = root.Rank
		}
		projected.Issues[issue.Key] = view
	}
	// Why each issue that is not working now is not working, one rendered answer on its own view.
	// It is decided here, after the line and `blocked` are both in hand, because three of the four
	// states are read off them, and from the two judgements this pass still holds apart — the
	// links and the children-first waits — which the published list has merged by now.
	//
	// It reads the held list above for the sentence of most issues it answers, and it is not
	// that list: the list says where every issue the daemon holds in the workflow stands and why
	// nothing of it runs, and this answers why an issue is not working now. The held list names
	// an issue working in accepting, retro or merging without a live binding, but `why` gives it
	// no answer (atWorkInSlotlessPhase). An issue in those phases with a slot is in `active`.
	//
	// SlotRule.KeepsSlotAt requires a live binding to keep a slot in accepting, retro or merging.
	// For an issue there without a slot, `why` uses the running roots to distinguish work in
	// progress from a tree that does not run (whyStates, atWorkInSlotlessPhase). The running roots
	// use the facts this pass already holds, so the reading costs no query. Those facts also
	// give the live trees of the block (record.LiveRoots). Live is wider than running, and a
	// parked root's tree is neither.
	running := record.RunningRoots(own, facts)
	whyStates(&projected, own, running, in.Stranded, rows, facts)
	// Every root of this project's own records carries whether its tree runs (`treeRuns`), read
	// from the same running roots, so the state serves the daemon's own rule (record.TreeRuns)
	// rather than leaving a reader to rebuild it from the fields beside it, which decide it in no
	// case alone: a root a re-admission left waiting in the line runs nothing whatever its
	// architect's claim reads, and a root a person answered runs while it waits there for its
	// resume (dispatch://INFRA-3320, R4). Another project's root carries none, since this pass
	// reads the lifecycles of this daemon's project alone.
	for _, issue := range own {
		view, shown := projected.Issues[issue.Key]
		if !shown {
			continue
		}
		if !claim.IsTreeRoot(issue.Key, issue.Tree) {
			continue
		}
		_, runs := running[issue.Key]
		view.TreeRuns = &runs
		projected.Issues[issue.Key] = view
	}
	// Every issue of a live tree carries that tree's quiet time (contract 111): `treeMovedAt`,
	// the newest movement the daemon has seen anywhere in the tree, and `quietHours`, how long
	// it has been still at the instant the rest of this state is measured at. The pair is the
	// tree's, so every issue of one tree carries the same two values — a child in accepting,
	// retro or merging with no slot bound by the effective review approval of its head, and a
	// done child recorded under the tree among them. What has stopped is the tree, not the issue
	// a reader happens to hold.
	// A tree that is no longer live is measured for nobody: its root is in no `admission.trees`
	// entry, there is nothing of the deployment's left to wait on, and each of its issues carries
	// neither key.
	//
	// The measure is read once for the whole state (quietTrees), from the records and the claims
	// this pass already holds, and a live root is always one of its trees whatever its own
	// status says (record.QuietTrees), so the lookup below cannot miss.
	quiet := quietTrees(own, claims, in.Now)
	for _, issue := range own {
		view, shown := projected.Issues[issue.Key]
		if !shown {
			continue
		}
		if _, live := trees[issue.Tree]; !live {
			continue
		}
		measure := quiet[issue.Tree]
		movedAt, hours := measure.MovedAt, measure.Quiet.Hours()
		view.TreeMovedAt, view.QuietHours = &movedAt, &hours
		projected.Issues[issue.Key] = view
	}
	projected.PendingStatusWrites = make([]api.PendingStatusWrite, 0, len(pending))
	for _, row := range pending {
		if _, known := knownIssues[row.Issue]; !known {
			continue
		}
		projected.PendingStatusWrites = append(projected.PendingStatusWrites, api.PendingStatusWrite{
			Issue:     row.Issue,
			Payload:   row.Payload,
			Attempts:  row.Attempts,
			NextAt:    row.NextAt,
			LastError: row.LastError,
		})
	}
	projected.HeldOutboxRows = make([]api.HeldOutboxRow, len(held))
	for i, row := range held {
		projected.HeldOutboxRows[i] = api.HeldOutboxRow{
			ID:            row.ID,
			Kind:          string(row.Kind),
			Issue:         row.Issue,
			WaitedSeconds: max(0, int64(in.Now.Sub(row.NextAt).Seconds())),
			WaitsOn:       row.WaitsOn,
		}
	}
	projected.IntakeGiveUps = intakeGiveUpsView(giveUps)
	return projected, nil
}

// Observe is the part of the state that the observed view of the state route reads
// (api.StateSource.ObservedState), read through in.Tx, the caller's repeatable-read transaction:
// all of that part but its daemon block and its settings, which the caller sets as it sets them on
// the full state (Project). The admission block is the full state's own: the same judgement
// (blockers.JudgeAdmission) over the same reads, unfiltered and in the same order, but for the
// slots reading (api.Admission.Slots), which only the full state serves, since it is for `legion
// state` alone and reads the holders' claims and the stranded judgement, which this read leaves
// out. The issues are every issue the full state lists, each with the members the definition of
// the full state's views decides (listIssues), put on by the function that puts them on the full
// state's issues (putListed), and each claim view as api.ClaimViewOf builds it. Every other member
// of an issue is empty. It reads the issues, the project's phase rows and entry runs in one
// statement each, the slots and what admission reads. It makes no statement for any one issue.
func Observe(ctx context.Context, in ObservedInputs) (api.State, error) {
	issues, err := in.Store.Issues(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	phases, err := in.Store.AllPhases(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	entryRuns, err := in.Store.EntryRuns(ctx, in.Tx, keys)
	if err != nil {
		return api.State{}, err
	}
	entriesByIssue := byIssue(entryRuns)
	slots, err := in.Store.Slots(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	judged, err := blockers.JudgeAdmission(ctx, in.Tx, in.Store, in.Project, in.Steps, slots, in.Cap, in.Now)
	if err != nil {
		return api.State{}, err
	}
	observeProject, _ := claim.ProjectToken(in.Project)
	listed, _ := listIssues(issues, phases, entriesByIssue, slots, in.Claims, observeProject, nil, nil)
	views := make(map[claim.Token]api.ClaimView, len(in.Claims))
	for _, current := range in.Claims {
		views[current.Token] = api.ClaimViewOf(current)
	}
	observed := api.State{Admission: api.AdmissionOf(judged.Block), Issues: make(map[string]api.Issue, len(listed))}
	for key, entry := range listed {
		view := api.Issue{Key: key}
		entry.putListed(&view, views)
		observed.Issues[key] = view
	}
	return observed, nil
}

// listedIssue is one issue the state lists, as both views of the state show what Dispatch observes
// of it (listIssues): its own record's observation, the slot it holds, and the claims its
// `architect` and its `workers` show.
type listedIssue struct {
	// observed is what Dispatch observes of the issue's own record (record.ObservationOf), and for
	// an issue the workflow does not record its phase alone, api.Unrecorded.
	observed  record.IssueObservation
	boardRank string
	// slot is the admission slot the issue holds, nil where it holds none. Only an issue the record
	// holds is given one.
	slot *record.Slot
	// architect is the claim the issue's `architect` shows, nil where it shows none.
	architect *supervise.Claim
	// workers is the claim each role of the issue's `workers` shows, by role; nil where it shows
	// none.
	workers map[claim.Role]shownWorker
	claims  map[claim.Token]api.IssueClaimView
}

// shownWorker is the claim one role of an issue's `workers` shows, and the phases row the claim was
// found through, which the full view reads the role's counts from; row is nil for a claim shown
// without one. task is the task of the run whose entry chose that row (record.RoleRowNowRun), and
// ran says a run chose it: a row the rows' own entries chose, the architect's own row and a claim
// shown with no row have no such run.
type shownWorker struct {
	claim *supervise.Claim
	row   *record.PhaseRow
	task  record.TaskID
	ran   bool
}

// byIssue is runs grouped by their issue, each issue's runs in the order runs holds them, so a
// reader of one issue's runs scans that issue's alone.
func byIssue(runs []record.Run) map[string][]record.Run {
	grouped := make(map[string][]record.Run)
	for _, run := range runs {
		key := run.Ref.Issue()
		grouped[key] = append(grouped[key], run)
	}
	return grouped
}

// listIssues is the one definition of what both views of the state show of each issue Dispatch
// observes (Project, Observe): every issue of issues, by key, and every issue a claim names that
// issues does not hold, whose keys unrecorded lists in the order of their first claim. phases is
// each issue's phases rows (record.Store.AllPhases), entryRuns their entry runs by issue
// (record.Store.EntryRuns), slots every slot the store holds and claims the project's claims, all
// read in the caller's one snapshot.
//
// The rule, in the order it is applied:
//
//   - an issue's own record decides its phase, its tree and its wait (record.ObservationOf);
//   - an issue the record holds shows the slot it holds, and a slot of a key the record does not
//     hold is shown nowhere;
//   - each role's phases row now, whose worker is a claim of claims, shows that claim: the
//     architect's own row (record.ArchitectRow), by its own claim token, as the issue's
//     `architect`, which is no worker of its `workers`, and every other role's row now
//     (record.RoleRowNowRun, the row of the step of its run of the highest entry) as that role's entry
//     of `workers`, whose worker is the claim of that run (record.RoleEntryRun) where it is a claim
//     of the project (record.Run.ClaimOf), else the role's own token (claim.NewToken), so a step
//     the role's own claim works shows that claim. Rows that hold several of one role show the
//     claim of its row now alone. A row whose worker is not among claims shows nothing, so a
//     worker's view, and the counts its row carries, exist only while its claim does;
//   - then each claim, in claims' order, that no row showed: on its issue's `architect` where that
//     is empty, and on its role's entry of `workers` where that is empty. The daemon's own
//     controller (`controller: daemon`) holds a claim on no issue and is skipped: the state shows it
//     as the project's controller, never as an issue's worker, since an issue keyed "" refuses the
//     whole document at every client;
//   - a claim on an issue the record does not hold lists that issue at api.Unrecorded, with no
//     tree, no slot and no wait.
func listIssues(issues []record.Issue, phases map[string][]record.PhaseRow, entryRuns map[string][]record.Run, slots []record.Slot, claims []supervise.Claim, projectToken string, fullClaimViews map[claim.Token]api.ClaimView, showIssue func(string) bool) (map[string]listedIssue, []string) {
	byToken := make(map[claim.Token]*supervise.Claim, len(claims))
	for i := range claims {
		byToken[claims[i].Token] = &claims[i]
	}
	listed := make(map[string]listedIssue, len(issues))
	for _, issue := range issues {
		entry := listedIssue{observed: record.ObservationOf(issue), boardRank: issue.Rank}
		rows := phases[issue.Key]
		runs := entryRuns[issue.Key]
		for _, role := range record.IssueRoles(rows) {
			// The row now and the run that chose it, from the one selection (record.RoleRowNowRun):
			// the run's task is the task a row of no step it chose stands for (countedTask).
			var now record.PhaseRow
			var chose record.Run
			var ran bool
			if role == claim.RoleArchitect {
				now = record.ArchitectRow(rows)
			} else {
				now, chose, ran = record.RoleRowNowRun(rows, runs, issue.Key, role)
			}
			at := slices.IndexFunc(rows, func(row record.PhaseRow) bool {
				return row.Role == role && row.StepTask == now.StepTask && row.StepPlace == now.StepPlace
			})
			if at < 0 {
				continue
			}
			row := &rows[at]
			// The claim the row shows is the one that works the role's step, read off the run row:
			// the claim of the run whose start raised the role's entry now, the run RoleRowNowRun
			// picked the row by, where it is a claim of the project, else the role's own token, so
			// a worker whose step the role's own claim works shows that claim, and the counts its
			// row carries, rather than no row at all. The architect runs no step, so its own row
			// names its claim.
			token := row.Claim
			if role != claim.RoleArchitect {
				run := chose
				if !ran {
					run, _ = record.RoleEntryRun(runs, issue.Key, role)
				}
				worker, ofProject := run.ClaimOf(projectToken)
				if !ofProject {
					own, err := claim.NewToken(projectToken, issue.Key, role)
					if err != nil {
						continue
					}
					worker = own
				}
				token = worker
			}
			shown, live := byToken[token]
			if !live {
				continue
			}
			if role == claim.RoleArchitect {
				entry.architect = shown
				continue
			}
			entry.showWorker(role, shownWorker{claim: shown, row: row, task: chose.Ref.Task(), ran: ran})
		}
		listed[issue.Key] = entry
	}
	for i := range slots {
		entry, known := listed[slots[i].Issue]
		if !known {
			continue
		}
		entry.slot = &slots[i]
		listed[slots[i].Issue] = entry
	}
	var unrecorded []string
	for i := range claims {
		current := &claims[i]
		if claim.IsController(current.Role, current.Issue, current.Tree) {
			continue
		}
		entry, known := listed[current.Issue]
		if !known {
			unrecorded = append(unrecorded, current.Issue)
			entry = listedIssue{observed: record.IssueObservation{Phase: api.Unrecorded}}
		}
		if fullClaimViews != nil && showIssue(current.Issue) {
			if entry.claims == nil {
				entry.claims = make(map[claim.Token]api.IssueClaimView)
			}
			entry.claims[current.Token] = api.IssueClaimView{Role: current.Role, Claim: fullClaimViews[current.Token]}
		}
		if current.Role == claim.RoleArchitect {
			if entry.architect == nil {
				entry.architect = current
			}
		} else if _, shown := entry.workers[current.Role]; !shown {
			entry.showWorker(current.Role, shownWorker{claim: current})
		}
		listed[current.Issue] = entry
	}
	return listed, unrecorded
}

// showWorker makes worker the claim role shows in the issue's `workers`.
func (l *listedIssue) showWorker(role claim.Role, worker shownWorker) {
	if l.workers == nil {
		l.workers = make(map[claim.Role]shownWorker, 1)
	}
	l.workers[role] = worker
}

// putListed puts onto view, an issue of either view of the state (Project, Observe), what
// listIssues decided of it: the phase, the tree, the wait and the running step's role its own
// record decides, the slot it holds, and the claims its `architect` and its `workers` show
// (putClaims). It is the one place those members are built from the records, so each member the
// observed view reads (api's observedOf) is the full view's. The step role is named where the issue
// stands at step or its hold took it out of step, beside the phase that hold left
// (api.Issue.StepRole, record.ObservationOf); at every other phase the phase names the role, so the
// view names none.
func (l listedIssue) putListed(view *api.Issue, views map[claim.Token]api.ClaimView) {
	view.Phase, view.WaitingOn, view.StepRole = l.observed.Phase, l.observed.WaitingOn, l.observed.StepRole
	if l.observed.Tree != nil {
		view.Tree = *l.observed.Tree
	}
	if l.slot != nil {
		view.Slot = &api.SlotView{Index: l.slot.Index, AdmittedAt: l.slot.AdmittedAt}
	}
	l.putClaims(view, views)
}

// putClaims puts the claims l shows onto view, each as its claim view (views, by token): the
// architect as `architect`, and each worker with the counts of the phases row it was found through,
// its handoff, its pass, its rounds and its counts of the moves back. Those counts ride with the
// claim: a role whose claim has gone shows none of them, and the record keeps them for the role's
// next claim. The architect's own row is read all the same by Project, for the entry of an issue
// whose phase the architect works, at admitted and at its acceptance (record.Issue.RunWorkerAt,
// record.ArchitectRow). view's `workers` is made here where it is nil and a worker is shown.
func (l listedIssue) putClaims(view *api.Issue, views map[claim.Token]api.ClaimView) {
	view.Claims = l.claims
	if l.architect != nil {
		architect := views[l.architect.Token]
		view.Architect = &architect
	}
	if len(l.workers) > 0 && view.Workers == nil {
		view.Workers = make(map[claim.Role]api.PhaseView, len(l.workers))
	}
	for role, worker := range l.workers {
		shown := api.PhaseView{Claim: views[worker.claim.Token]}
		if row := worker.row; row != nil {
			shown.HandoffCommit, shown.Pass, shown.BackwardMoves = row.HandoffCommit, row.Pass, row.BackwardMoves
			if row.HandoffRecord != "" {
				shown.HandoffRecord = &api.HandoffRecordView{ID: row.HandoffRecord, Version: row.HandoffVersion}
			}
		}
		view.Workers[role] = shown
	}
}

// stateNewestGiveUps is how many open give-ups the state lists (api.IntakeGiveUpsView.Newest).
// The state is read by every agent's read_state and by `legion state`, and a burst of give-ups
// runs to thousands (2,293 terminated in a day on one daemon, 2026-11-18): fifty records of a few
// hundred bytes each keep the key to tens of kilobytes of a body that measured 4 MB, and the
// per-consumer counts and newest sequences say the rest, which a bulk replay or discard takes by
// consumer and sequence without the list naming each record.
const stateNewestGiveUps = 50

// stateGiveUpErrorRunes is how much of each listed give-up's last error the state carries, cut on
// a rune boundary: enough for the error's first sentence and its cause, which tell one failure
// from another. The record keeps the error up to storetext.FarSideErrorRunes and the give-up's log
// line the whole of it, so the state, which reaches every agent's context, carries no more than a
// reader needs to choose between a replay and a discard.
const stateGiveUpErrorRunes = 300

// intakeGiveUpsView is open as the state shows it: each consumer's count and newest sequence, and
// each listed record with its subject as the store keeps text (storetext.Text), since the record
// keeps the publisher's bytes and the state is JSON text a reader takes in, its error cut to
// stateGiveUpErrorRunes, and a null event id for a message that did not decode.
func intakeGiveUpsView(open record.IntakeGiveUps) api.IntakeGiveUpsView {
	view := api.IntakeGiveUpsView{
		Consumers: make([]api.IntakeGiveUpCountView, len(open.Consumers)),
		Newest:    make([]api.IntakeGiveUpView, len(open.Newest)),
	}
	for i, count := range open.Consumers {
		view.Consumers[i] = api.IntakeGiveUpCountView{Name: count.Consumer, Open: count.Open, NewestSeq: count.NewestSeq}
	}
	for i, failure := range open.Newest {
		listed := api.IntakeGiveUpView{
			ID: failure.ID, Consumer: failure.Consumer, Subject: storetext.Text(failure.Subject), StreamSeq: failure.StreamSeq,
			StoredAt: failure.StoredAt, Deliveries: failure.Deliveries, GaveUpAt: failure.GivenUpAt,
			Reason: failure.GiveUpReason, LastError: firstRunes(failure.LastError, stateGiveUpErrorRunes),
		}
		if failure.EventID != "" {
			listed.EventID = &failure.EventID
		}
		view.Newest[i] = listed
	}
	return view
}

// firstRunes is text's first n runes, cut on a rune boundary, or text whole when it is shorter.
func firstRunes(text string, n int) string {
	for offset := range text {
		if n == 0 {
			return text[:offset]
		}
		n--
	}
	return text
}

// assignmentViews is every experiment answer that applies to the issue key, whose tree's root is
// tree, in the order the project's file declares the experiments: its tree's tree-unit rows,
// which every issue of the tree runs under, and its own issue-unit rows. An issue no answer
// applies to gets nil, which leaves the key off the wire.
//
// place is one experiment's place in that declared order, and the length of it for an
// experiment the file no longer names (declaredPlaces): such a row stays in the record and
// rides after every declared one, among its like in the experiments' names, which is the order
// the record keys its rows by. The order is put on here rather than on the whole body at the
// route, because here the rows are built once and sorted once; the record cannot put it on at
// all, since the file's order is the project's rather than the store's.
func assignmentViews(assignments map[string][]record.Assignment, key, tree string, place func(string) int) []api.AssignmentView {
	rows := assignments[key]
	if key != tree {
		rows = make([]record.Assignment, 0, len(assignments[tree])+len(rows))
		for _, row := range assignments[tree] {
			if row.Unit == string(config.ExperimentTree) {
				rows = append(rows, row)
			}
		}
		for _, row := range assignments[key] {
			if row.Unit == string(config.ExperimentIssue) {
				rows = append(rows, row)
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	views := make([]api.AssignmentView, len(rows))
	for i, row := range rows {
		views[i] = api.AssignmentView{Experiment: row.Experiment, Variant: row.Variant, Mode: row.Mode, DrawnAt: row.DrawnAt, Plan: row.Plan}
	}
	slices.SortStableFunc(views, func(a, b api.AssignmentView) int {
		return cmp.Or(cmp.Compare(place(a.Experiment), place(b.Experiment)), cmp.Compare(a.Experiment, b.Experiment))
	})
	return views
}

// declaredPlaces is the place each experiment of declared holds in the order the project's file
// declares them (config.Project.ExperimentsDeclared: the `memory` block's experiment first, then
// the `experiments` key's own in the file's order), and the length of that list for every other
// name, so an experiment the file no longer names sorts after every declared one whatever the
// counts are.
func declaredPlaces(declared []config.Experiment) func(string) int {
	places := make(map[string]int, len(declared))
	for i, experiment := range declared {
		places[experiment.Name] = i
	}
	return func(name string) int {
		if i, found := places[name]; found {
			return i
		}
		return len(places)
	}
}

// memoryOf is the three memory fields of an issue's view, read off the answer of the experiment
// named `memory` among the issue's own (contract 49). They answer exactly what the four
// issues.memory_* columns answered before this release, so the measurement job that reads them
// needs no change, and the two classes the old columns told apart are told apart here by the
// instant:
//
//   - a row that records a draw (DrawnAt is set) fills all three, whatever arm it drew: the arm
//     `memory` is the group `memory`, and every other arm — the control `none` and the empty arm
//     an experiment at mode off draws, which the memory draw before this release wrote as the
//     word `none` — is the group `none`, with the row's own mode and instant beside it. A
//     deployment at mode off has answered `none` for every tree it opened, and goes on doing so;
//   - a row with no instant fills none of the three. That row is a hand-over settling a unit at
//     no arm for an experiment the tree it left held no row for, which is the one shape the old
//     column left empty (an empty memory_group with memory_drawn_at null, which the projection
//     before this release skipped): a tree that answered nothing must go on answering nothing,
//     or every reader counting exposed trees counts it anew.
//
// An issue no `memory` answer applies to carries none of the three either, which is what a tree
// first opened before the experiment existed carries. The assignment itself is untouched by
// this: `assignments` carries the settled row with its empty arm, which is how a reader tells a
// unit settled at no arm from a unit never drawn.
func memoryOf(views []api.AssignmentView) (string, string, *time.Time) {
	for _, view := range views {
		if view.Experiment != config.MemoryExperimentName || view.DrawnAt == nil {
			continue
		}
		// Every arm but the one named `memory` is the group `none` on the wire, the empty arm
		// a mode-off draw and a hand-over leave included: the wire enum has those two words
		// alone (packages/contracts/src/legion-api.ts, legionIssue).
		group := config.MemoryVariantNone
		if view.Variant == config.MemoryVariantMemory {
			group = view.Variant
		}
		return group, view.Mode, view.DrawnAt
	}
	return "", "", nil
}

// quietTrees is the state's measure of its trees: how long each tree the state's own records
// name has been still and whether any claim of it is at work (record.QuietTrees). It makes no
// query of its own. own is the project's records, the same list the waiting line and the live
// roots are judged from; claims are the claims Project was handed, read in its one snapshot
// with those records, which carry each agent's state and step times already
// (record.TreeClaimsOf), so the state never reads the claims a second time; now is the instant
// the rest of the state is measured at.
//
// Where it is called from: Project, just past the live roots the measure answers for, which
// writes each live tree's measure onto every issue of that tree (`treeMovedAt`, `quietHours`).
// It stays a function of its own rather than a line of Project because its three arguments are
// the three facts the measure may read and no others: a later reader of the same question takes
// it from here and cannot quietly read a fourth. The admission pass measures the same thing
// with the same statement, over the claims its own read gives it (admit's quietTrees), so the
// two read one statement of the measure and neither keeps a rule of its own.
//
// One statement is what they share, and not one answer: the records each is handed differ.
// This one is given `own`, every record of the project the state holds, a done one included,
// while the pass is given record.Store.LiveIssues, which leaves out a done record holding no
// slot. A root is a member of its tree whatever its own status says (record.TreeMember), so a
// tree whose root is done is measured here from that root and is no tree of the pass's at all,
// and the two can read one tree from different members. Nothing rests on their agreeing: the
// state reports what it measures, and the pass tells the controller only of the trees it runs
// (record.RunningRoots), which are trees whose records the live read holds.
func quietTrees(own []record.Issue, claims []supervise.Claim, now time.Time) map[string]record.TreeQuiet {
	return record.QuietTrees(own, record.TreeClaimsOf(claims), now)
}

// claimEntry is a claim's given entry of the step's role, and its own-role handshake.
type claimEntry struct {
	given     int64
	handshake supervise.EntryHandshake
}

// entryOf is what c says of its entry of role (claimEntry). The handshake is the claim's own
// role's (supervise.Claim.Handshake), so a role other than c's own reads none: entries are numbered
// per role, and the times of the claim's own role's entry are no times of another's.
func entryOf(c supervise.Claim, role claim.Role) claimEntry {
	entry := claimEntry{given: c.GivenEntryOf(role)}
	if supervise.OwnRole(c.Role, role) {
		entry.handshake = c.Handshake
	}
	return entry
}

// handshakeTimes is the two times of the handshake h as the view of an issue at generation
// carries them (api.Issue.EntryQueuedAt and EntryConfirmedAt). Both are nil where h names no
// entry, a claim that has been queued no task carrying one since the handshake was recorded,
// which a root of the release before this one is, and where h is of another run than the
// issue's, which a re-admitted root is until its new architect entry is queued: the handshake of
// an earlier run is no part of this one. The confirmed time alone is nil where no turn has
// confirmed a task of the entry, the architect that took nothing, which the view leaves absent
// rather than writing an instant that never happened.
func handshakeTimes(h supervise.EntryHandshake, generation uint64) (*time.Time, *time.Time) {
	if h.Entry == 0 || h.Generation != generation {
		return nil, nil
	}
	var queued, confirmed *time.Time
	if !h.QueuedAt.IsZero() {
		at := h.QueuedAt.UTC()
		queued = &at
	}
	if !h.ConfirmedAt.IsZero() {
		at := h.ConfirmedAt.UTC()
		confirmed = &at
	}
	return queued, confirmed
}

// checkView is an open production check as the state shows it (api.CheckView): the role the check
// records as the one that works it, the last wake once a look has woken, and the next wake —
// whichever names the next look, the time the checking agent named for itself on a pending report
// or the retry of a look nobody reported (record.ProductionCheck.WakeAt), and the check's bound,
// the moment its last look starts, where neither stands.
func checkView(check record.ProductionCheck) api.CheckView {
	next := check.BoundAt
	if check.WakeAt != nil {
		next = *check.WakeAt
	}
	view := api.CheckView{
		Repo: check.Repo, PullRequest: check.Number, MergeCommit: check.MergeSHA, OpenedAt: check.OpenedAt,
		Role: string(check.Role), Looks: check.Looks, LookOpen: check.LookOpen, NextWakeAt: next, Last: check.Last,
	}
	if check.LastWakeAt != nil {
		view.LastWake = &api.CheckWakeView{Kind: check.LastWakeKind, Detail: check.LastWakeDetail, At: *check.LastWakeAt}
	}
	return view
}

// mergeWaitView is what a review round that waits on GitHub's merge state for pr waits on
// (api.MergeWaitView): a round the workflow core judges waiting (rounds.waiting), every one of
// which the engine asks a read for (the core's RoundReadOwed, mergeStateOwed), so the view carries
// the object only for rounds the daemon is reading for. pr is a task's own pull request
// (taskView), and for an issue with no plan rows the newest open member of its review round else its
// merge (roundPullRequest); reviewer is the reviewer's row as it bears on pr (reviewerOfTask,
// reviewerOn). The daemon also reads on a head move or a base push for an active pull request, to
// find a conflict. Those reads put no wait on the view.
//
// It reads the record alone: the head the round waits on, the state the record holds for it, when
// that state was last read and when GitHub last moved the pull request, the fence's runs stamped
// with that head, and the marks the reviewer's decision carries once the architect and the
// reviewer have been told of a stuck round. It counts the head's own runs through the one
// predicate the daemon's readers share (classify.HeadRuns, whose line the workflow core's merge
// outcome reads too), so a run stored before the fence carried its head counts for no head and the
// number here can never drift from the test the core makes. The fence holds only runs a CI
// settlement brought, so a zero is a head whose CI is still running as much as one GitHub
// reported no check run on. The two times are absent when they are zero: a read time the record
// does not hold (record.PullRequest.StateReadAt says when that is) and a lifecycle observation
// that carried no clock are each a fact of their own, which a zero instant on the wire would read
// as a moment in 1 CE.
func mergeWaitView(reviewer record.PhaseRow, pr *record.PullRequest) *api.MergeWaitView {
	view := &api.MergeWaitView{WaitsOn: pr.HeadSHA, MergeState: string(pr.MergeState)}
	if read := pr.StateReadAt; !read.IsZero() {
		view.StateReadAt = &read
	}
	if updated := pr.HeadUpdatedAt; !updated.IsZero() {
		view.HeadUpdatedAt = &updated
	}
	view.CheckRuns = len(classify.HeadRuns(*pr))
	if reviewer.Decision != nil {
		view.ToldHead, view.ToldState = reviewer.Decision.ToldStuckHead, string(reviewer.Decision.ToldStuckState)
	}
	return view
}

// countedTask is the task among tasks, the plan rows of key at generation, whose counts the
// implementer's view shows, worker being the implementer's claim as listIssues found it through its
// row now: the task that row runs a step of (record.PhaseRow.StepTask), where it names one; and for
// its row of no step, a row a new generation folded or a release before wrote, the task of the run
// whose entry chose that row (record.RoleRowNowRun), matched by key, generation and id. nil where
// neither proves a task of tasks: a row the rows' own entries chose has no such run, and a run of
// an earlier generation is of another task whatever its id, and the count of tasks proves nothing,
// so the view keeps the row's own counts.
func countedTask(key string, generation uint64, tasks []record.PlanTask, worker shownWorker) *record.PlanTask {
	id := worker.row.StepTask
	if id == "" {
		if !worker.ran || worker.task.Issue() != key || worker.task.Generation() != generation {
			return nil
		}
		id = worker.task.String()
	}
	for i := range tasks {
		if tasks[i].Task == id {
			return &tasks[i]
		}
	}
	return nil
}

// reviewerOfTask reads the report row of this task's latest reviewer entry from stored runs.
func reviewerOfTask(rows []record.PhaseRow, runs []record.Run, issue, task string) record.PhaseRow {
	var latest record.Run
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Ref.Task().String() == task && run.Role == claim.RoleReviewer &&
			run.Entry.Entry > latest.Entry.Entry {
			latest = run
		}
	}
	if latest.Ref.Kind() == "" {
		return record.PhaseRow{}
	}
	row, _ := record.StepRowOf(rows, latest.Role, latest.Ref.Task().String(), latest.Ref.Place().Place)
	return row
}

// stepClaim is the token of the claim that works act, the current step of a task of the issue key
// (api.TaskView.Claim): the claim of the step's open run among open, the issue's open runs
// (record.RunOfStep), where it is a claim of project (record.Run.ClaimOf); else the claim a start
// of the step takes, its agent's claim name (record.RunningStep.RunsAsAgent) or, where that names
// none, its role's own (record.StepRunClaim). "" where neither spells a token of project.
func stepClaim(project, key string, act record.RunningStep, open []record.Run) claim.Token {
	if run, found := record.RunOfStep(open, key, act); found {
		if token, ours := run.ClaimOf(project); ours {
			return token
		}
	}
	var token claim.Token
	var err error
	if act.RunsAsAgent != "" {
		token, err = claim.AgentToken(project, key, act.RunsAsAgent)
	} else {
		token, err = claim.NewToken(project, key, act.Role)
	}
	if err != nil {
		return ""
	}
	return token
}

// taskEntry is the phase entry of task's running step on issue (api.TaskView.PhaseEntry,
// GivenEntry and PhaseEntryRole): the entry the start of the step's open run among open raised
// (record.RunOfStep, record.Run.Entry), 0 where the step's run is not open, and for the architect,
// which runs no step of its own, the entry of its own phases row among rows (record.ArchitectRow);
// the entry of that role the step's claim among claims was given (stepClaim, entryOf), 0 for a
// claim the daemon holds no row of; and the role, the open run's, else the step's. It is the pair
// admission weighs for the step (admit's phaseWorkersOf, owedOf). All three are zero where task has
// no running step, its step is held (record.RunningStep.Held) or the issue is held, since no work
// is sent there and a difference written for it would never close.
func taskEntry(issue *record.Issue, task string, rows []record.PhaseRow, open []record.Run, claims map[claim.Token]supervise.Claim,
	project string,
) (entry, given int64, role claim.Role) {
	at := slices.IndexFunc(issue.Running, func(step record.RunningStep) bool { return step.Task == task })
	if issue.Hold != nil || at < 0 || issue.Running[at].Held {
		return 0, 0, ""
	}
	step := issue.Running[at]
	role = step.Role
	run, running := record.RunOfStep(open, issue.Key, step)
	if running && run.Role != "" {
		role = run.Role
	}
	if role == "" {
		return 0, 0, ""
	}
	switch {
	case role == claim.RoleArchitect:
		entry = record.ArchitectRow(rows).Entry
	case running:
		entry = run.Entry.Entry
	}
	if held, found := claims[stepClaim(project, issue.Key, step, open)]; found {
		given = entryOf(held, role).given
	}
	return entry, given, role
}

// taskAct is act, task's running step as the task-act read gives it, with the lead step's phase
// recovered for a task at a join that holds the reviewer's step (joinedReview): the task-act read
// omits every reported member of a join, so where all members reported the phase is read from the
// task's latest run at its place among runs.
func taskAct(issue *record.Issue, task *record.PlanTask, act record.RunningStep, runs []record.Run) (_ record.RunningStep, joinedReview bool) {
	joinedReview = slices.Contains(issue.JoinedReviewTasks, task.Task)
	if act.Phase == "" && joinedReview {
		latest := int64(-1)
		for _, run := range runs {
			if run.Ref.Issue() == issue.Key && run.Ref.Generation() == issue.Generation &&
				run.Ref.Place() == task.Place.StepPlace(task.Task) && run.Ref.Starts() > latest {
				if at, ok := run.Phase(); ok {
					act.Phase, latest = at, run.Ref.Starts()
				}
			}
		}
	}
	return act, joinedReview
}

// taskRoundOpen says whether task's review round is open as the record holds it, the round whose
// wait on GitHub the workflow core is asked to judge (rounds.waiting): the task runs, waits for
// nothing, and its step stands at reviewing or at a join that holds the reviewer's step
// (record.Issue.ReviewRoundOpen, read for the task; taskAct over act and runs).
func taskRoundOpen(issue *record.Issue, task *record.PlanTask, act record.RunningStep, runs []record.Run) bool {
	act, joinedReview := taskAct(issue, task, act, runs)
	if task.State != record.TaskRunning || task.StepWait != record.StepWaitNone || act.Phase != phase.Reviewing && !joinedReview {
		return false
	}
	round := record.Issue{Phase: act.Phase}
	if joinedReview {
		round.JoinedReviewTasks = []string{task.Task}
	}
	return round.ReviewRoundOpen()
}

// taskView is task of issue as the state serves it (api.TaskView); waits says that the workflow
// core judges its open review round waiting on GitHub's merge state for pr (rounds.waiting), whose
// wait the view then serves.
func taskView(issue *record.Issue, task *record.PlanTask, act record.RunningStep, pr *record.PullRequest, rows []record.PhaseRow, runs, open []record.Run,
	project string, waits bool) api.TaskView {
	act, _ = taskAct(issue, task, act, runs)
	view := api.TaskView{
		ID: task.Task, State: string(task.State), Needs: task.Needs,
		Kind: task.Place.Kind, Position: task.Place.Position, StoppedReason: task.StoppedReason,
		Counts: api.TaskCountsView{Pass: task.Counts.Pass},
	}
	if attests := task.Attests; attests != nil {
		view.Attests = &attests
	}
	if view.Needs == nil {
		view.Needs = []string{}
	}
	if task.Place.Started() || task.Branch != "" {
		view.Branch = task.BranchOf(issue.Key)
	}
	if task.Place.Started() {
		view.Phase = string(act.Phase)
		if task.State == record.TaskPassed || task.State == record.TaskDone || task.State == record.TaskLeft {
			view.Phase = string(phase.Done)
		}
	}
	switch task.State {
	case record.TaskRunning, record.TaskHeld, record.TaskStopped:
		view.Role, view.Agent, view.Claim = string(act.Role), string(act.Agent), stepClaim(project, issue.Key, act, open)
	}
	if task.State == record.TaskHeld {
		view.HoldReason = string(task.HoldReason)
	}
	if task.State == record.TaskRunning {
		view.Wait = string(task.StepWait)
		if task.StepWait == record.StepWaitAgent && act.Agent != "" {
			view.WaitsFor = &api.AgentStepView{Agent: string(act.Agent)}
			// A wait names the plan's agent, not the claim that runs its step.
			if at := slices.IndexFunc(issue.Running, func(step record.RunningStep) bool { return step.Agent == act.Agent }); at >= 0 {
				running := issue.Running[at]
				view.WaitsFor.Task, view.WaitsFor.Position = running.Task, running.Place.Position
			}
		}
	}
	if task.State == record.TaskPassed && task.StepWait == record.StepWaitVerifying {
		view.Wait = string(task.StepWait)
	}
	if pr != nil {
		reviewer := reviewerOfTask(rows, runs, issue.Key, task.Task)
		view.PullRequest = pullRequestView(pr, reviewer)
		if waits {
			view.MergeWait = mergeWaitView(reviewer, pr)
		}
	}
	return view
}

// pullRequestView is pr as the state serves it (api.PullRequestView), nil for none: the issue's
// own pull request, each of its set and each task's own are built here alike. reviewer is the
// reviewer's row as it bears on pr (reviewerOn, reviewerOfTask), whose decision is the latest
// review round's.
func pullRequestView(pr *record.PullRequest, reviewer record.PhaseRow) *api.PullRequestView {
	if pr == nil {
		return nil
	}
	view := &api.PullRequestView{
		Repo:       pr.Repo,
		Number:     pr.Number,
		Head:       pr.HeadSHA,
		State:      string(pr.State),
		MergeState: string(pr.MergeState),
	}
	if reviewer.Decision != nil {
		view.ReviewDecision = reviewer.Decision.State
	}
	return view
}

// issuePullRequest keeps the API's own-pull-request fallback independent of round membership:
// even a linked draft remains visible when the issue has no merge. The fallback is the newest
// open row of the set (ChangedAfter), else merge, nil for neither.
func issuePullRequest(set []record.PullRequest, merge *record.PullRequest) *record.PullRequest {
	var newest *record.PullRequest
	for at := range set {
		if pr := &set[at]; pr.State == record.PullRequestOpen && (newest == nil || pr.ChangedAfter(newest)) {
			newest = pr
		}
	}
	if newest != nil {
		return newest
	}
	return merge
}

// roundPullRequest is issuePullRequest without the draft linked pull requests the issue's round
// leaves out, as the workflow judges round membership (workflow's mergesInRound): merge stays,
// draft or not, since the round exists to merge it.
func roundPullRequest(set []record.PullRequest, merge *record.PullRequest) *record.PullRequest {
	var newest *record.PullRequest
	for at := range set {
		pr := &set[at]
		if pr.State != record.PullRequestOpen || pr.Draft && pr.Linked &&
			(merge == nil || pr.Number != merge.Number || !strings.EqualFold(pr.Repo, merge.Repo)) {
			continue
		}
		if newest == nil || pr.ChangedAfter(newest) {
			newest = pr
		}
	}
	if newest != nil {
		return newest
	}
	return merge
}

// reviewerOn is the reviewer's row as it bears on pr, a pull request of the issue's set or its
// merge, holding the decision of pr's own review round, as the workflow judges that round
// (workflow's roundsOwn and decisionRow): for the round's own pull request, merge, the issue's
// own, or where the issue has none, a pull request it does not link, the row itself; for a pull
// request the issue links that is not its own, the row holding the decision pr holds itself
// (record.PullRequest.ReviewDecision); and for another pull request on the task's branch that the
// issue does not link, which no round reviews, the zero row. A nil pr bears the row.
func reviewerOn(reviewer record.PhaseRow, pr, merge *record.PullRequest) record.PhaseRow {
	switch {
	case pr == nil, merge == nil && !pr.Linked,
		merge != nil && pr.Number == merge.Number && strings.EqualFold(pr.Repo, merge.Repo):
		return reviewer
	case pr.Linked:
		reviewer.Decision = pr.ReviewDecision
		return reviewer
	}
	return record.PhaseRow{}
}

// setPullRequestViews is set, an issue's set of pull requests in its order, as the state serves it
// under `pullRequests` (api.SetPullRequestView), nil for none: each pull request with its task,
// whether the issue links it, and the decision of its own review round, read from reviewer, the
// issue's reviewer's row, and merge, the issue's own pull request (reviewerOn).
func setPullRequestViews(set []record.PullRequest, reviewer record.PhaseRow, merge *record.PullRequest) []api.SetPullRequestView {
	if len(set) == 0 {
		return nil
	}
	views := make([]api.SetPullRequestView, len(set))
	for at := range set {
		pr := &set[at]
		views[at] = api.SetPullRequestView{PullRequestView: *pullRequestView(pr, reviewerOn(reviewer, pr, merge)), Task: pr.Task, Linked: pr.Linked}
	}
	return views
}
