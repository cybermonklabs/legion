package workflow

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const strandedRoleRunBatchSize = 200

// StrandedReleaseWake is how long a wake of a released pod may go without the woken role taking a
// turn before the claim it was for is stranded: a wake that has run out of it is one the
// replacement pod never came back from, and the operator is the only thing left that will act on
// it. It is the one bound of that rule — the daemon's own stuck-resume warning is the same wake
// running out, and reads it here rather than keeping a second ten minutes of its own.
const StrandedReleaseWake = 10 * time.Minute

// ArchitectGateWake is how long a root may stand at phase.Admitted with no step of its design
// gate registered before the controller is told its architect has not moved it (admit's
// architectSlowBeforeGate, record.ArchitectSlowBeforeGate): 90 minutes, above the longest
// healthy time measured, 77 minutes (dispatch://INFRA-2614). It is the bound of that arm alone,
// since a root writing its own design has turns of its own to take before it registers
// anything, and the two arms that read a handshake take StrandedReleaseWake. It is the one copy
// of that bound, and admission reads it here. `legion state`'s plain line prints the arms the
// state serves (api.Issue.ArchitectStalls) and reads no bound of its own.
const ArchitectGateWake = 90 * time.Minute

// ReleasedWake is one recorded wake of a released pod as the stranded rule reads it: the pod and
// the role the wake was for, when its stuck clock started, and whether a stuck pass has already
// said so. The daemon reads them from its own records (store.Store.UnfinishedPodResumesTx,
// which selects the resumes whose woken role has taken no first turn and passes over a paused
// project's) and hands them in, so this rule stays what every other rule here is: a judgement
// over values.
//
// ClockAt is the resume's stuck clock (pod_resumes.clock_at): the latest of the wake's own moment,
// the moment the wake pacing let the launch out, and the moment a project's resume ended the pause
// that held it (decision 14 of dispatch://INFRA-3759). A wake that waited its turn in the pacing,
// or waited out a pause, is no wake the replacement pod failed to come back from.
type ReleasedWake struct {
	Issue   string
	Role    string
	ClockAt time.Time
	Stuck   bool
}

// releasedRole keys a released claim's recorded wakes by the pod and the role they were for,
// which is all a wake record names of the claim (it carries no claim token).
type releasedRole struct{ issue, role string }

// strandedReleaseWakes is each released claim whose wake ran out of StrandedReleaseWake: the
// wakes whose stuck clock started more than that ago, and the ones already marked stuck, which is
// the same fact recorded. A claim with no wake is not here, and neither is one whose clock is
// younger than the bound: the pod it is coming back as is still being built.
func strandedReleaseWakes(wakes []ReleasedWake, now time.Time) map[releasedRole]bool {
	woken := make(map[releasedRole]bool, len(wakes))
	for _, wake := range wakes {
		if !wake.Stuck && now.Sub(wake.ClockAt) <= StrandedReleaseWake {
			continue
		}
		woken[releasedRole{issue: wake.Issue, role: wake.Role}] = true
	}
	return woken
}

// Stranded is every claim of s's issues that nothing will wake, by issue and then role. A claim
// is stranded when its issue's tree runs — its lifecycle stands open under the workflow, the root
// does not linger and the root is not itself waiting in the line, the rule record.TreeRuns applies
// — nothing will wake it, and it is suspended, failed or retired and one of:
//
//   - A worker of one of its issue's steps: the role of a running step of the issue
//     (record.Issue.Running), held or not, each at the phase its place derives, which for a held
//     issue is the phase its hold is from, or of the step a stop of a task of its run ended
//     (StoppedStepRoles), whatever the issue's own hold; each step of its role the claim works, every
//     running step whose own phases row names it (strandedStep), says which phase a start that
//     wakes it names. Only a start of such a phase brings back a failed or a retired worker, so
//     either is stranded once no such start is queued at any of them (StartFor, the rule promotion
//     reads, at each). A suspended one is stranded when the
//     operator or the controller suspended it, or when its suspension was recorded
//     before migration 0038 (unknown) and no start is queued for it: the boot resumes neither,
//     and a start queued for an unknown one resumes it. The daemon resumes one it or its own exit
//     suspended by rule (supervise's ByRule), at boot (DaemonBooted) and at the phase's next
//     start, so the report leaves those sources out.
//   - Its tree's architect: only its tree's admission starts it, whoever suspended it. A notice to a
//     suspended one is held until it holds its role again, which nothing in the daemon brings
//     about, and a notice to a failed or a retired one finishes undelivered (the notice executor).
//     Its tree moves through its phases without it, and stops at the first decision that needs it.
//     One the daemon or its own exit suspended, one that failed, and one a close retired while its
//     tree runs again, are each stranded once no admission start is queued (StartFor).
//
// A retired claim is here for the reason a failed one is, and a queued start is what takes either
// of them out. The state is not the end of the claim: the outbox's start executor provisions the
// workspace for a retired claim and sends supervise.RequestRetry (the StateRetired branch in
// internal/daemon/outbox.go), and RequestRetry's own row accepts StateRetired beside StateFailed
// (internal/supervise/table.go), so the kept session relaunches with fresh budgets, or a new one
// once supervise's Machine.forgetSession has dropped it. What nothing does by itself is queue that
// start: no rule the daemon runs starts a retired claim this report names, the boot's repair reads
// only a suspension, and a caller's retry — the operator's or the controller's — which reaches an
// agent a stop retired as well as one that failed, is a person's or an agent's move, not a
// rule's (supervise.RequestAskedRetry). So the rule this report states is unchanged in meaning — a
// claim no queued start will reach — and what was wrong was the states it read.
//
// Two shapes of retired worker reach the report through record.Issue.WorkingPhase. One is a
// retired claim of the issue's own phase: the worker that left the phase it still owns. The
// other is a retired claim of the phase a hold took the issue from, which is why a held issue's
// retired worker is reported until its architect's retry_or_escalate queues that phase's start;
// that start is what relaunches it, and the claim leaves the report with the hold. A retired
// tree architect is reported by the same widening, since the architect branch stands above the
// role switch: a running tree whose architect a close retired has nothing but its own tree's
// admission to start it, so it is stranded while no admission start is queued.
//
// A claim under a suspension that holds — the operator's or the controller's
// (supervise.SuspendSource.Holds) — is stranded whatever starts are queued for it: each one waits,
// on its row's backoff, until a resume lifts that suspension (the outbox's start answers its
// holder's wait, supervise.Claim.RuleHoldError), so a queued start wakes nothing. The claim is
// held by the hold itself, whatever task it kept: the stop timeout takes a confirmed task back for
// the resume, and an unconfirmed phase task stays through the suspension (supervise's settle).
//
// The move that brings each one back is api.StrandedClaim.Move's.
//
// It names no other claim: a worker whose phase is not its own is started again when its phase
// comes, and a tree that is not running runs nothing yet. Nor does it name a child's own
// architect: while that claim does not hold its role (the daemon's holdsRole), the architect
// above it takes the child's notices, and a later start of the role brings it back, as
// supervise's table decides for the state it stands in. The workflow queues such a start itself
// at its child's first phase start and, for a failed one, at each later phase start
// (StartFirstPhase, reviveArchitect); others come from elsewhere, an operator's retry or the
// controller's fresh_session among them. One that its own exit retired gets no worker-died, and
// nothing reports it, this report included. Nor does it name a claim of a phase worker's role that
// is not the worker of that role's step, the claim the record gives the step (worksItsRolesStep):
// a start of the phase brings the worker back, and no other claim of its role.
// A tree that is not running is a lingering tree — a root that leaves the workflow, closed or
// moved out by a person, always lingers first (leave) — whose members its re-admission starts
// again, and a root that never ran, whose architect receives its first task only when the line
// reaches it. A claim of a running tree whose issue waits for a slot is not stranded: its start is
// already queued, held unclaimable until the issue's slot comes
// (record.SuperviseRequest.NeedsSlot), and StartFor counts that queued row, so the rule below names
// it as covered without knowing why it waits. claims are the caller's transaction snapshot, as are
// the tree lifecycles read here; the daemon's boot logs what this returns, and the state route
// serves it as strandedClaims. project is the Dispatch project key whose lifecycles are read.
//
// A released claim — one whose idle pod the daemon released (supervise.Claim.Released) — is
// left out of both cases while its pod is coming back: the next wake for its role resumes it, and
// the boot resumes no such claim. It is stranded on one fact alone, whatever its role: a wake for
// it ran out of StrandedReleaseWake with no turn of the woken role (wakes, which the daemon reads
// of its own records). That is the wake the pod never came back from, and nothing in the daemon
// takes it again. A released claim nothing has woken is not stranded: it waits for a delivery, as
// a released pod is meant to.
//
// Candidates' queued starts and their claims are read through RoleRuns in bounded batches: a
// fleet of hundreds of suspended claims makes a few snapshot queries, never one pair per claim.
// steps are the design-gate steps the deployment gates, which say whether a root's tree runs.
func Stranded(ctx context.Context, tx pgx.Tx, s record.Store, project string, steps []record.DesignStep, claims []supervise.Claim, wakes []ReleasedWake, now time.Time) ([]supervise.Claim, error) {
	woken := strandedReleaseWakes(wakes, now)
	issues, err := s.Issues(ctx, tx)
	if err != nil {
		return nil, err
	}
	recorded := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		recorded[issue.Key] = issue
	}
	running, err := record.ReadRunningRoots(ctx, tx, s, project, issues, steps)
	if err != nil {
		return nil, err
	}
	// The worker of a role's step is the claim that step's own phases row names (record.StepClaim
	// over the phases rows of the issues whose phase workers this pass can report, read once here
	// in one statement, record.Store.PhasesOfIssues): only a step's worker is a claim a start of the
	// phase brings back. The rows read here are the rows each step of a claim is read from below
	// (strandedStep), so no issue's rows are read twice.
	var keys []string
	seen := make(map[string]bool, len(claims))
	for _, c := range claims {
		if mayStrand(c) && c.Role != claim.RoleArchitect && !seen[c.Issue] {
			seen[c.Issue] = true
			keys = append(keys, c.Issue)
		}
	}
	reads := strandedReads{stopped: map[string][]claim.Role{}, rows: map[string][]record.PhaseRow{}}
	if len(keys) > 0 {
		phases, err := s.PhasesOfIssues(ctx, tx, keys)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			reads.rows[key] = phases[key]
		}
	}
	type candidate struct {
		claim    supervise.Claim
		issue    record.Issue
		root     record.Issue
		currents []phase.Phase
	}
	candidates := make([]candidate, 0, len(claims))
	for _, c := range claims {
		if !mayStrand(c) {
			continue
		}
		issue, ok := recorded[c.Issue]
		if !ok {
			continue
		}
		root, ok := recorded[issue.Tree]
		if !ok || root.AwaitingPerson() {
			continue
		}
		// The tree must be running — this generation of it, by the one rule every reader of that
		// question asks (record.TreeRuns): the workflow has opened its lifecycle and not closed
		// it, the root does not linger, and the root is not itself waiting in the line for the
		// tree to be opened. A root that waits there — one that never ran, a re-admitted one, one
		// reopened inside its own linger, whose readmit cleared the linger while the ended run's
		// lifecycle still stands open — is live for the ancestry hold's purposes (record.TreeLive)
		// but runs nothing yet, and its architect's task comes with its promotion, so nothing of it
		// is stranded. Nor is anything of a root waiting on a person, whose architect its answer
		// resumes.
		if _, runs := running[root.Key]; !runs {
			continue
		}
		// A released claim is held to R6's one fact and nothing else: it is stranded only once a
		// wake for it has run out of StrandedReleaseWake with no turn, and then whatever its role,
		// since the pod the wake was taken for never came back.
		if c.Released() && !woken[releasedRole{issue: c.Issue, role: string(c.Role)}] {
			continue
		}
		// currents are the phases the starts that would wake the claim name, one for each step it
		// works (strandedStep); the architect's start names none. A child's own architect is no
		// phase worker, in accepting or elsewhere, so none is reported here (the default case). A
		// failed one has its report already: a worker-died
		// to the architect above it (Engine.claimFailed), and the daemon starts it again at its
		// child's next phase start (Engine.reviveArchitect). A stranded claim goes to the
		// controller, whose remedy is an operator's retry, which a claim the daemon starts again
		// does not need. A claim whose agent the operator or the controller stopped or suspended
		// is that caller's own move: a retry undoes the stop, and the suspension waits for its
		// holder's resume or one that outranks it (supervise.Claim.HeldAgainst). One the
		// child's leave suspended or retired comes back at the child's next first phase start. One
		// that its own exit retired is reported nowhere, as Stranded's comment says.
		currents := []phase.Phase{""}
		switch {
		case claim.IsTreeArchitect(c.Role, issue.Key, issue.Tree):
		case c.Role != claim.RoleArchitect:
			if c.State == supervise.StateSuspended && c.SuspendedBy.ByRule() || !worksItsRolesStep(c, issue, reads.rows[c.Issue]) {
				continue
			}
			at, works, err := strandedStep(ctx, tx, s, issue, c, &reads)
			if err != nil {
				return nil, err
			}
			if !works {
				continue
			}
			currents = at
		default:
			continue
		}
		candidates = append(candidates, candidate{claim: c, issue: issue, root: root, currents: currents})
	}

	var stranded []supervise.Claim
	for start := 0; start < len(candidates); start += strandedRoleRunBatchSize {
		end := min(start+strandedRoleRunBatchSize, len(candidates))
		batch := candidates[start:end]
		keys := make([]record.RoleRunKey, len(batch))
		for i, candidate := range batch {
			keys[i] = record.RunKey(candidate.claim.Token, candidate.issue, candidate.claim.Role)
		}
		runs, err := s.RoleRuns(ctx, tx, keys)
		if err != nil {
			return nil, err
		}
		for _, candidate := range batch {
			run := runs[candidate.claim.Token]
			if candidate.claim.RuleHolds() || wokenAtNone(run, candidate.root, candidate.issue.GenerationOf("start", candidate.claim.Role), candidate.currents) {
				stranded = append(stranded, candidate.claim)
			}
		}
	}
	slices.SortFunc(stranded, func(a, b supervise.Claim) int {
		return cmp.Or(cmp.Compare(a.Issue, b.Issue), cmp.Compare(a.Role, b.Role))
	})
	return stranded, nil
}

// wokenAtNone is whether no queued start or live claim wakes run's claim at any of currents, the
// phases the starts that would wake it name: StartFor is true at each of them.
func wokenAtNone(run record.RoleRun, root record.Issue, generation uint64, currents []phase.Phase) bool {
	for _, current := range currents {
		if !StartFor(run, root, generation, current) {
			return false
		}
	}
	return true
}

// mayStrand is whether c stands in a state Stranded reports a claim in: suspended, failed or
// retired.
func mayStrand(c supervise.Claim) bool {
	return c.State == supervise.StateSuspended || c.State == supervise.StateFailed || c.State == supervise.StateRetired
}

// worksItsRolesStep is whether c is the worker of a step of its role on issue, among rows, the
// issue's phases rows: the claim one of the role's rows names for the step it runs
// (stepWorkers.ofEveryStep, record.StepClaim), which is the role's own claim where that row runs no
// step of the plan, and the role's own claim where the role holds no row. Another claim of the role
// works nothing a start of the phase brings back. It reads every row of the role and no one of
// them, as strandedStep reads every step of the claim.
func worksItsRolesStep(c supervise.Claim, issue record.Issue, rows []record.PhaseRow) bool {
	workers, err := stepWorkers{issue: issue, project: c.Project, rows: rows}.ofEveryStep(c.Role)
	return err == nil && slices.Contains(workers, c.Token)
}

// strandedStep is the phase each start that would wake c, the worker of its role's steps on
// issue, names, and whether c works a step of issue at all (Stranded). c works each running step
// of its role (record.Issue.Running, held or not) whose claim is c: the claim that step's own
// phases row names (record.StepRowOf, read through record.StepClaim, which gives the role's own
// token for a row that runs no step or names no claim of the project), which is the role's own
// claim for every step this release names. One claim serves each role of an issue
// (claim.NewToken), and record.NameAgents gives the role's own name to the first agent of a role
// and no name to the next, so two tasks' steps of one role run on the role's one claim at once,
// and a queued start of either step wakes that claim: the entry repair can queue a start of an
// older entry's step than the one the claim was last given. So whether the claim is stranded is a
// question of the claim, whether any queued start wakes it, which no one task answers: this reader
// takes every step the claim works, never the one task record.ClaimTaskOf names from its work,
// and Stranded calls the claim stranded only where no start acts at any of these phases
// (wokenAtNone). A step's start names the phase the step runs as where no hold holds the step
// (record.Issue.HoldsStep), and the phase the issue stands in where one does, as a held task's
// start does; so a claim whose start of one task's retro is queued beside another task's held step
// is no stranded claim. A run with no plan rows runs one step (record.RunningOf), c's where it is
// c's role's. Where c works no running step, the step of its role a stop of a task ended, which is
// no running step, is c's (StoppedStepRoles: each stopped task of the run's plan, whatever the
// issue's own hold, read in tx on s), and its start names the phase the issue stands in. reads
// holds what Stranded reads of each issue, so each is read once whatever number of its claims asks.
func strandedStep(ctx context.Context, tx pgx.Tx, s record.Store, issue record.Issue, c supervise.Claim, reads *strandedReads) ([]phase.Phase, bool, error) {
	rows, err := reads.rowsOf(ctx, tx, s, issue)
	if err != nil {
		return nil, false, err
	}
	var phases []phase.Phase
	for _, step := range issue.Running {
		if step.Role != c.Role {
			continue
		}
		row, _ := record.StepRowOf(rows, c.Role, step.TaskID(), step.Place.Position)
		if worker, err := record.StepClaim(c.Project, c.Issue, row); err != nil || worker != c.Token {
			continue
		}
		at := step.Phase
		if issue.HoldsStep(step) {
			at = issue.Phase
		}
		if !slices.Contains(phases, at) {
			phases = append(phases, at)
		}
	}
	if len(phases) > 0 {
		return phases, true, nil
	}
	roles, seen := reads.stopped[issue.Key]
	if !seen {
		if roles, err = StoppedStepRoles(ctx, s, tx, issue); err != nil {
			return nil, false, err
		}
		reads.stopped[issue.Key] = roles
	}
	return []phase.Phase{issue.Phase}, slices.Contains(roles, c.Role), nil
}

// strandedReads is what Stranded reads of an issue for the steps of its claims, each once whatever
// number of its claims asks, by issue key: the roles of the steps its stopped tasks stand at
// (StoppedStepRoles) and its phases rows (rowsOf).
type strandedReads struct {
	stopped map[string][]claim.Role
	rows    map[string][]record.PhaseRow
}

// rowsOf is issue's phases rows, read in tx on s once for each issue (strandedStep).
func (r *strandedReads) rowsOf(ctx context.Context, tx pgx.Tx, s record.Store, issue record.Issue) ([]record.PhaseRow, error) {
	if rows, seen := r.rows[issue.Key]; seen {
		return rows, nil
	}
	rows, err := s.Phases(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	r.rows[issue.Key] = rows
	return rows, nil
}
