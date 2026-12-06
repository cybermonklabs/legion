package workflow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// MinWaitAhead and MaxWaitAhead are the bounds a declared wait's time must fall within, measured
// from its declaration: less than a minute ahead is too soon, and more than a day ahead too far
// (dispatch://INFRA-2040 R2, D10). They are the daemon's own, the same on every deployment, so a
// worker with a wrong wait, or a message whose wake is lost, goes unseen for a day at most.
const (
	MinWaitAhead = time.Minute
	MaxWaitAhead = 24 * time.Hour
)

// The causes WaitEndCause names, one for each term of WaitStands a wait with no end can fail, and
// the one each such end is written with (record.ClaimWait.EndCause). A phase that moved names
// where it moved to (WaitEndPhaseMoved, WaitEndEntryMoved).
const (
	// WaitEndCompleted: the role's phases row records its completion of the phase.
	WaitEndCompleted = "completed"
	// WaitEndAnotherRolesPhase: the phase the issue stands in is not the wait's role's to work.
	WaitEndAnotherRolesPhase = "another role's phase"
	// WaitEndLeftWorkflow: the issue is out of the workflow (record.InWorkflow).
	WaitEndLeftWorkflow = "left the workflow"
	// WaitEndTreeLingers: the issue's tree root lingers after its close.
	WaitEndTreeLingers = "tree lingers"
	// WaitEndNewGeneration: the issue runs a generation the wait was not declared in.
	WaitEndNewGeneration = "new generation"
	// WaitEndFreshSession: the claim runs a session the wait was not declared in.
	WaitEndFreshSession = "fresh session"
	// WaitEndDesignGateClosed: the wait is a merger's, and the design gate holds it
	// (HeldByDesignGate).
	WaitEndDesignGateClosed = "design gate closed"
)

// WaitEndPhaseMoved is the cause of a wait whose issue moved from the wait's phase to another,
// naming the phase it moved to: a completion that moved it, a backward move, a move to held.
func WaitEndPhaseMoved(to phase.Phase) string { return "phase moved to " + string(to) }

// WaitEndEntryMoved is the cause of a wait whose issue stands in the wait's phase on a new entry
// of the role's phases row (record.PhaseRow.Entry), naming that entry: the phase was started
// again for the role, which hands it work it had not taken when it declared.
func WaitEndEntryMoved(entry int64) string { return fmt.Sprintf("phase entry moved to %d", entry) }

// WaitEndNews is the cause of a wait whose session's plugin reported news after its declaration
// (the news route's fact, waitNews): R3's second end. It is no term of WaitStands: the news is an
// event the record does not hold, so only its own report ends a wait for it.
const WaitEndNews = "news reached the session"

// WaitEndTimeCame is the cause of a wait that still stood when its time came (waitDue): R3's first
// end, which writes the wait's own task.
const WaitEndTimeCame = "its time came"

// WaitEndWoken is the cause of a wait its claim's wake of kind ended (endWokenWait), naming the
// wake and its detail as the woken role's task names them (WakeTask): a CI settlement's head and
// what it came to, the role topic a message was published to, or the session one was sent to.
func WaitEndWoken(kind, detail string) string { return "woken: " + kind + " " + detail }

// WaitEndNewWork is the cause of a wait the daemon's send of new work to its claim ended
// (Engine.EndWaitAtSend), naming the delivery sent: R3's third end, a task the claim had not taken
// when it declared.
func WaitEndNewWork(delivery string) string { return "new work: delivery " + delivery }

// WaitStands is whether the claim's wait stands now, and that wait when it does (the zero wait
// when it does not). It is the one rule every reader of a wait asks, so that what a wait does
// never depends on its end being written: a wait whose phase moved, whose session was replaced or
// whose merger the design gate holds stops counting the moment the fact that did it commits, as
// a task stops being worked the moment its phase moves (supervise.Delivery.StillWorked). The end
// such a wait is given is written with the cause WaitEndCause names (record.Store.EndWait), and
// this rule does not wait for it.
//
// issue is the claim's issue as recorded now, root its tree root, row the wait's role's phases
// row (record.PhaseRowOf), run the claim's run, of which only the claim is read (its session and
// its wait with no end, record.RoleClaim's Session and Wait), and gate the tree's design gate
// with the steps the deployment gates. It is true only while every one of these holds, in the
// order WaitEndCause asks them:
//   - the claim has a wait row with no end;
//   - the role's phases row records no completion (record.PhaseRow.CompletedAt);
//   - the issue stands in the wait's phase;
//   - the issue has a running step of the wait's role that takes work (readyStep);
//   - the issue is in the workflow (record.InWorkflow), and its tree root does not linger;
//   - the issue runs the generation the wait was declared in, and the role's phases row is on
//     the entry it was on at the declaration;
//   - the claim runs the session the wait was declared in, since a fresh session knows nothing
//     of the wait;
//   - the wait is not a merger's the design gate holds (HeldByDesignGate).
func WaitStands(issue, root record.Issue, row record.PhaseRow, run record.RoleRun, gate record.TreeGate) (record.ClaimWait, bool) {
	wait := unendedWait(run)
	if wait == nil || WaitEndCause(issue, root, row, run, gate) != "" {
		return record.ClaimWait{}, false
	}
	return *wait, true
}

// WaitEndCause is the cause that ends the claim's wait now: the first term of WaitStands that
// fails, asked in one fixed order — completed, the phase moved (and to what), another role's
// phase, left the workflow, the tree lingers, a new generation, a new entry of the same phase, a
// fresh session, and last the design gate holding a merger — and "" while the wait stands. A claim
// with no wait row that has no end has no wait to end, and answers "" too: WaitStands is the
// question of whether a wait stands, and this one is asked of a wait known to have no end.
//
// The order names what the worker did before what was done around it, and the phase before the
// tree: a completion that also moved the issue is a completion, a move into done is a move of the
// phase, and a re-admission that also moved the phase is the phase's move. The cause is what such
// a wait's end is written with (record.Store.EndWait), so one fact ends one wait with one cause
// whichever of its terms it broke.
func WaitEndCause(issue, root record.Issue, row record.PhaseRow, run record.RoleRun, gate record.TreeGate) string {
	wait := unendedWait(run)
	if wait == nil {
		return ""
	}
	_, working := readyStep(issue, wait.Role)
	switch {
	case !row.CompletedAt.IsZero():
		return WaitEndCompleted
	case issue.Phase != wait.Phase:
		return WaitEndPhaseMoved(issue.Phase)
	case !working:
		return WaitEndAnotherRolesPhase
	case !record.InWorkflow(issue):
		return WaitEndLeftWorkflow
	case root.Lingers():
		return WaitEndTreeLingers
	case issue.Generation != wait.Generation:
		return WaitEndNewGeneration
	case row.Entry != wait.PhaseEntry:
		return WaitEndEntryMoved(row.Entry)
	case run.Claim.Session != wait.Session:
		return WaitEndFreshSession
	}
	if _, held := HeldByDesignGate(issue, wait.Role, gate); held {
		return WaitEndDesignGateClosed
	}
	return ""
}

// unendedWait is the wait row of run's claim that has no end, nil for a run with no claim and a
// claim with none.
func unendedWait(run record.RoleRun) *record.ClaimWait {
	if run.Claim == nil || run.Claim.Wait == nil || !run.Claim.Wait.EndedAt.IsZero() {
		return nil
	}
	return run.Claim.Wait
}

// HandsNoNewWork is whether a task hands the claim whose wait is wait work it had already taken
// when it declared, which brings the claim back and is delivered nothing while the wait stands (D4
// of dispatch://INFRA-2040's plan). entry is the phase entry the task is of, 0 for none;
// resumeTask marks the phase's resume task (record.SuperviseRequest.ResumeTask), and interrupted a
// task a death in its turn took back (supervise.Delivery.Interrupted). It is true of three tasks:
//   - the phase's resume task at entry 0, which the boot, the catch-up and the silence repair send
//     a claim level with its entry: it says to carry on the work the claim is already on;
//   - a task a death in its turn took back, which the claim's own send gives again;
//   - a task of a nonzero entry no higher than the entry the claim had taken
//     (record.ClaimWait.TakenEntry).
//
// Every other task is new work: a task of an entry above the taken one — the entry a claim behind
// its phases row was never given, a task queued during the declaring turn and not yet taken, the
// promotion's start, whose entry it raises — and a task of no entry, an operator's or a pod wake's.
// A start that carries no task, as the resume of a cancelled idle release does, hands nothing and
// is no question here.
func HandsNoNewWork(wait record.ClaimWait, entry int64, resumeTask, interrupted bool) bool {
	return (resumeTask && entry == 0) || interrupted || (entry != 0 && entry <= wait.TakenEntry)
}

// WaitStandsNow is WaitStands asked of the record in tx for the claim token: its wait row that has
// no end, and whether that wait stands, read as every reader of a wait reads it (readWaitTerms).
// The claim is read first, with its wait row that has no end (waitingClaim), so a claim that has
// none costs that one read, which is the answer for every claim but a waiting one. A wait whose
// issue or root the record does not hold does not stand.
func WaitStandsNow(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, token claim.Token) (record.ClaimWait, bool, error) {
	held, err := waitingClaim(ctx, tx, store, token)
	if err != nil || held == nil {
		return record.ClaimWait{}, false, err
	}
	terms, err := readWaitTerms(ctx, tx, store, steps, held)
	if err != nil || terms == nil {
		return record.ClaimWait{}, false, err
	}
	wait, stands := terms.stands()
	return wait, stands, nil
}

// waitingClaim is the claim token as the record holds it, with its wait row that has no end
// (record.RoleClaim.Wait, read through the partial unique index claim_waits_standing), and nil for
// a claim the record does not hold or one with no such row.
func waitingClaim(ctx context.Context, tx pgx.Tx, store record.Store, token claim.Token) (*record.RoleClaim, error) {
	claims, err := store.RoleClaims(ctx, tx, []claim.Token{token})
	if err != nil {
		return nil, err
	}
	if held := claims[token]; held != nil && held.Wait != nil {
		return held, nil
	}
	return nil, nil
}

// StandingWaitsNow is WaitStandsNow for every claim of project at once: each wait that stands
// now, by the token of the claim that declared it. It is what the state shows on each claim
// (internal/projection's Project, which may not read this package and is handed it), so a wait
// row with no end that no longer stands — a claim that runs a fresh session, a phase that moved
// in a pass no fact's reconciler has followed yet, a merger the design gate holds — is in no
// entry, and no reader of the state takes that claim for waiting.
//
// It reads in batches, never per claim: the project's wait rows with no end
// (record.Store.StandingWaits), and then, for those claims alone, what the rule reads of each
// (readWaitTermsOf). A project where no worker waits costs the one read of the rows. project is
// the Dispatch project, whose claim token the rows are kept under (claim.ProjectToken), and
// steps the steps the deployment gates.
func StandingWaitsNow(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep) (map[claim.Token]record.ClaimWait, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, err
	}
	unended, err := store.StandingWaits(ctx, tx, token)
	if err != nil || len(unended) == 0 {
		return nil, err
	}
	keys := make([]waitKey, len(unended))
	waiting := make(map[claim.Token]struct{}, len(unended))
	for i, wait := range unended {
		keys[i] = waitKey{token: wait.Token, issue: wait.Issue, role: wait.Role}
		waiting[wait.Token] = struct{}{}
	}
	terms, err := readWaitTermsOf(ctx, tx, store, project, steps, keys, waiting)
	if err != nil {
		return nil, err
	}
	standing := make(map[claim.Token]record.ClaimWait, len(terms))
	for token, read := range terms {
		if wait, stands := read.stands(); stands {
			standing[token] = wait
		}
	}
	return standing, nil
}

// waitTerms is what the rule over a wait reads of the record (WaitStands, WaitEndCause): the
// wait's issue, the issue's tree root, the wait's role's phases row, the run of the claim that
// declared it, and the tree's design gate under the steps the deployment gates.
type waitTerms struct {
	issue, root record.Issue
	row         record.PhaseRow
	run         record.RoleRun
	gate        record.TreeGate
}

func (w waitTerms) stands() (record.ClaimWait, bool) {
	return WaitStands(w.issue, w.root, w.row, w.run, w.gate)
}

func (w waitTerms) cause() string { return WaitEndCause(w.issue, w.root, w.row, w.run, w.gate) }

// waitKey names one claim whose wait terms readWaitTermsOf reads: the claim's token, its issue and
// its role.
type waitKey struct {
	token claim.Token
	issue string
	role  claim.Role
}

// readWaitTerms reads, in tx, the terms of the wait of held, a claim with a wait row that has no
// end (waitingClaim): its issue and the issue's tree root (issueAndRoot), then the rest
// (readClaimTerms). It answers nil for a wait whose issue or root the record does not hold. steps
// are the steps the deployment gates.
func readWaitTerms(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, held *record.RoleClaim) (*waitTerms, error) {
	issue, root, err := issueAndRoot(ctx, tx, store, held.Wait.Issue)
	if err != nil || issue == nil || root == nil {
		return nil, err
	}
	terms, err := readClaimTerms(ctx, tx, store, steps, *issue, *root, held, held.Wait.Role)
	if err != nil {
		return nil, err
	}
	return &terms, nil
}

// issueAndRoot is the issue key as the record holds it and the issue's tree root: the issue's own
// row when it is its tree's root, read once. The issue is nil when the record does not hold key,
// and the root is nil when the record holds the issue but not its root.
func issueAndRoot(ctx context.Context, tx pgx.Tx, store record.Store, key string) (issue, root *record.Issue, err error) {
	if issue, err = store.Issue(ctx, tx, key); err != nil || issue == nil || issue.Tree == issue.Key {
		return issue, issue, err
	}
	root, err = store.Issue(ctx, tx, issue.Tree)
	return issue, root, err
}

// readClaimTerms reads, in tx, what the rule over the wait of held, role's claim on issue, reads
// once the issue, its tree root and the claim are known (waitTerms): the role's phases row and the
// tree's design gate under steps, the steps the deployment gates. It is the one read of those
// terms for one claim: the wait's own (readWaitTerms), the end a wake writes (endWokenWait) and
// the declaration's (waitDeclared).
func readClaimTerms(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, issue, root record.Issue,
	held *record.RoleClaim, role claim.Role,
) (waitTerms, error) {
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return waitTerms{}, err
	}
	gates, err := store.GatesOf(ctx, tx, issue.Tree)
	if err != nil {
		return waitTerms{}, err
	}
	return waitTerms{issue: issue, root: root, row: record.PhaseRowOf(rows, role), run: record.RoleRun{Claim: held},
		gate: record.TreeGate{Steps: steps, Rows: gates}}, nil
}

// readWaitTermsOf is readWaitTerms for a batch: what the rule over a wait (WaitStands) and the
// design gate's hold (HeldByDesignGate) read of each of keys, by token, in tx, in the same few
// reads whatever the number of keys — the keys' issues and those issues' roots (IssuesOf), the
// roots' gates (Gates), and, for the keys whose claims waiting names (a claim with a wait row
// that has no end), their phases rows (PhasesOf) and their claims (RoleClaims). A key of any
// other claim is read with the zero phases row and no claim, since no wait of it can stand, which
// is all the hold reads of a merger. A key whose issue the record does not hold is in no entry. A
// key whose root the record does not hold is read with no root, no phases row and no claim: no
// wait of it stands, and the hold, which reads no root, is judged over the same rows as every
// other reader of the hold judges it (heldMergers). project is the Dispatch project the keys'
// issues are of, and steps the steps the deployment gates.
func readWaitTermsOf(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	keys []waitKey, waiting map[claim.Token]struct{},
) (map[claim.Token]waitTerms, error) {
	var issueKeys, waitingIssues []string
	var waitingTokens []claim.Token
	for _, key := range keys {
		issueKeys = append(issueKeys, key.issue)
		if _, waits := waiting[key.token]; waits {
			waitingIssues = append(waitingIssues, key.issue)
			waitingTokens = append(waitingTokens, key.token)
		}
	}
	issues, err := store.IssuesOf(ctx, tx, project, issueKeys)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	var roots, unread []string
	for _, issue := range issues {
		roots = append(roots, issue.Tree)
		if _, read := byKey[issue.Tree]; !read {
			unread = append(unread, issue.Tree)
		}
	}
	rooted, err := store.IssuesOf(ctx, tx, project, unread)
	if err != nil {
		return nil, err
	}
	for _, root := range rooted {
		byKey[root.Key] = root
	}
	gates, err := store.Gates(ctx, tx, roots)
	if err != nil {
		return nil, err
	}
	phases, err := store.PhasesOf(ctx, tx, waitingIssues)
	if err != nil {
		return nil, err
	}
	claims, err := store.RoleClaims(ctx, tx, waitingTokens)
	if err != nil {
		return nil, err
	}
	terms := make(map[claim.Token]waitTerms, len(keys))
	for _, key := range keys {
		issue, found := byKey[key.issue]
		if !found {
			continue
		}
		gate := record.TreeGate{Steps: steps, Rows: gates[issue.Tree]}
		root, recorded := byKey[issue.Tree]
		if !recorded {
			terms[key.token] = waitTerms{issue: issue, gate: gate}
			continue
		}
		terms[key.token] = waitTerms{issue: issue, root: root, row: record.PhaseRowOf(phases[key.issue], key.role),
			run: record.RoleRun{Claim: claims[key.token]}, gate: gate}
	}
	return terms, nil
}

// waitDeclared applies one intake.WaitDeclared, a phase worker's declaration of a wait, deciding
// on the record read in the fact's own transaction. That transaction holds the lock every fact
// applies under (intake.ApplyFact), the design gate's closing among them, so a declaration and a
// closing made at once are applied one after the other, each on what the other wrote: a
// declaration applied after the closing is refused, and a wait recorded before it stops standing
// the moment the closing commits (WaitStands).
//
// It refuses, recording nothing (D10 of dispatch://INFRA-2040's plan):
//   - WAIT_TEXT_REQUIRED (400): what the wait waits on is empty once trimmed;
//   - WAIT_TOO_SOON and WAIT_TOO_FAR (400): its time is less than MinWaitAhead, or more than
//     MaxWaitAhead, after the declaration (fact.At);
//   - WAIT_NOT_OPEN_PHASE (409): the claim does not work its issue's open phase — the record
//     holds no such issue, root or claim, the role's phases row records its completion, the phase
//     is another role's or no phase worker's (a look of a done issue's production check is none),
//     the issue is out of the workflow, its tree lingers, the claim's worker is on another run
//     than the issue's, or the claim runs another session now;
//   - WAIT_HELD_BY_DESIGN_GATE (409): the claim is a merger the design gate holds
//     (HeldByDesignGate), named with the gated step, its document and its version.
//
// The record's refusals are the terms of WaitStands asked of the wait as it would stand once
// recorded (WaitEndCause), so the one rule that says whether a wait stands also says whether one
// may be declared, and no wait is recorded that would not stand at once. Otherwise the wait is
// recorded (record.Store.DeclareWait), ending the claim's standing wait as replaced, and its time
// is queued in the same transaction: a wait_due row due at its WakeAt (record.WaitDue, waitDue), so
// a wait that commits has its time and one that does not has neither. The row of a wait this one
// replaces stays queued and ends nothing when it comes due. Every line is logged once the fact
// commits, so a fact rolled back logs no declaration.
func (e *Engine) waitDeclared(ctx context.Context, tx pgx.Tx, fact intake.WaitDeclared) (intake.Result, error) {
	if refusal := declarationRefusal(fact); refusal != nil {
		return e.refuseWait(ctx, fact, refusal), nil
	}
	issue, root, err := issueAndRoot(ctx, tx, e.store, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		return e.refuseWait(ctx, fact, notOpenPhase(fmt.Sprintf("the workflow records no issue %s", fact.Issue))), nil
	}
	if root == nil {
		return e.refuseWait(ctx, fact, notOpenPhase(fmt.Sprintf("the workflow records no root %s of the tree of %s", issue.Tree, issue.Key))), nil
	}
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{fact.Token})
	if err != nil {
		return intake.Result{}, err
	}
	held := claims[fact.Token]
	if held == nil {
		return e.refuseWait(ctx, fact, notOpenPhase(fmt.Sprintf("the daemon records no claim %s", fact.Token))), nil
	}
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	// The terms are read of the claim as it would hold the wait once recorded.
	declaring := *held
	terms, err := readClaimTerms(ctx, tx, e.store, e.cfg.Steps, *issue, *root, &declaring, fact.Role)
	if err != nil {
		return intake.Result{}, err
	}
	// The wait as it would be recorded. Its generation is the run the claim's worker is on, which
	// WaitEndCause holds to the issue's own, so a wait that is recorded carries the issue's.
	wait := record.ClaimWait{ID: fact.WaitID, Project: project, Token: fact.Token, Issue: issue.Key, Role: fact.Role,
		Generation: fact.Generation, Phase: issue.Phase, PhaseEntry: terms.row.Entry, TakenEntry: fact.TakenEntry,
		Session: fact.Session, WaitingOn: fact.WaitingOn, WakeAt: fact.WakeAt, DeclaredAt: fact.At}
	declaring.Wait = &wait
	if cause := terms.cause(); cause != "" {
		return e.refuseWait(ctx, fact, recordRefusal(cause, *issue, terms.gate, fact, held.Session)), nil
	}
	replaced, err := e.store.DeclareWait(ctx, tx, wait)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.enqueueAt(ctx, tx, issue.Key, record.WaitDue{Token: fact.Token, WaitID: wait.ID}, wait.WakeAt); err != nil {
		return intake.Result{}, err
	}
	if replaced != nil {
		e.logOnCommit(ctx, "wait: ended", "claim", fact.Token, "issue", issue.Key, "role", fact.Role, "wait", replaced.ID,
			"cause", record.WaitReplaced, "ended_by", wait.ID)
	}
	e.logOnCommit(ctx, "wait: declared", "claim", fact.Token, "issue", issue.Key, "role", fact.Role, "wait", wait.ID,
		"wake_at", wait.WakeAt.UTC().Format(time.RFC3339), "taken_entry", wait.TakenEntry)
	return intake.Result{}, nil
}

// refuseWait is fact's refusal, logged with its code once the fact commits. Every refusal comes
// before the declaration's writes, so nothing else is written.
func (e *Engine) refuseWait(ctx context.Context, fact intake.WaitDeclared, refusal *intake.Refusal) intake.Result {
	e.logOnCommit(ctx, "wait: refused", "claim", fact.Token, "issue", fact.Issue, "role", fact.Role, "wait", fact.WaitID,
		"code", refusal.Code, "reason", refusal.Message)
	return intake.Result{Refusal: refusal}
}

// declarationRefusal is the refusal a declaration earns on its own, before the record is read:
// nothing it waits on, or a time outside the bounds measured from the declaration; nil for none.
// The bounds are inclusive: a wait MinWaitAhead or MaxWaitAhead ahead is recorded.
func declarationRefusal(fact intake.WaitDeclared) *intake.Refusal {
	switch ahead := fact.WakeAt.Sub(fact.At); {
	case strings.TrimSpace(fact.WaitingOn) == "":
		return &intake.Refusal{Status: 400, Code: "WAIT_TEXT_REQUIRED", Message: "waitingOn is empty: say what the wait " +
			"waits on, such as the answer, the run or the person it is for; this declaration recorded nothing"}
	case ahead < MinWaitAhead:
		return &intake.Refusal{Status: 400, Code: "WAIT_TOO_SOON", Message: fmt.Sprintf(
			"wakeAt %s is less than %s after this declaration at %s: name a time at least %s ahead; this declaration recorded nothing",
			fact.WakeAt.UTC().Format(time.RFC3339), aheadWords(MinWaitAhead), fact.At.UTC().Format(time.RFC3339), aheadWords(MinWaitAhead))}
	case ahead > MaxWaitAhead:
		return &intake.Refusal{Status: 400, Code: "WAIT_TOO_FAR", Message: fmt.Sprintf(
			"wakeAt %s is more than %s after this declaration at %s: name a time at most %s ahead, and declare the wait again "+
				"then if it still stands; this declaration recorded nothing",
			fact.WakeAt.UTC().Format(time.RFC3339), aheadWords(MaxWaitAhead), fact.At.UTC().Format(time.RFC3339), aheadWords(MaxWaitAhead))}
	}
	return nil
}

// aheadWords is a bound of a wait's time in words: whole hours in hours, anything else in
// minutes.
func aheadWords(d time.Duration) string {
	n, unit := int64(d/time.Minute), "minute"
	if d%time.Hour == 0 {
		n, unit = int64(d/time.Hour), "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// recordRefusal is the refusal a declaration earns from the record: cause is the term of
// WaitStands the wait would fail the moment it was recorded (WaitEndCause), named here in the
// record's own terms. A merger the design gate holds is WAIT_HELD_BY_DESIGN_GATE, naming the gate
// row that holds it; every other term is WAIT_NOT_OPEN_PHASE. session is the session the record
// says the claim runs now.
func recordRefusal(cause string, issue record.Issue, gate record.TreeGate, fact intake.WaitDeclared, session string) *intake.Refusal {
	workers := OpenWorkers(issue)
	switch {
	case cause == WaitEndDesignGateClosed:
		closed, _ := HeldByDesignGate(issue, fact.Role, gate)
		return &intake.Refusal{Status: 409, Code: "WAIT_HELD_BY_DESIGN_GATE", Message: fmt.Sprintf(
			"the design gate of %s holds this merger: %s, and %s merges "+
				"nothing until every gated step that someone registered stands open again. The daemon tells this merger when the gate opens, so the hold "+
				"needs no wait of its own; this declaration recorded nothing",
			issue.Tree, GateWithItsReviewer(closed), issue.Key)}
	case cause == WaitEndCompleted:
		return notOpenPhase(fmt.Sprintf("the %s's phases row of %s records the completion of its phase", fact.Role, issue.Key))
	case cause == WaitEndAnotherRolesPhase && issue.Phase == phase.Done:
		return notOpenPhase(fmt.Sprintf("%s is done, so no phase of it is open, and a look of its production check is no phase", issue.Key))
	case cause == WaitEndAnotherRolesPhase && len(workers) == 0:
		return notOpenPhase(fmt.Sprintf("%s stands in %s, which no phase worker works", issue.Key, issue.Phase))
	case cause == WaitEndAnotherRolesPhase:
		return notOpenPhase(fmt.Sprintf("%s stands in %s, which is the %s's phase, not the %s's", issue.Key, issue.Phase, workers[0], fact.Role))
	case cause == WaitEndLeftWorkflow:
		return notOpenPhase(fmt.Sprintf("%s is out of the workflow (Dispatch status %s)", issue.Key, issue.Status))
	case cause == WaitEndTreeLingers:
		return notOpenPhase(fmt.Sprintf("the tree of %s lingers after its close, and nothing in it moves", issue.Tree))
	case cause == WaitEndNewGeneration && fact.Generation == 0:
		return notOpenPhase(fmt.Sprintf("this claim's worker has taken no task of run %d of %s", issue.Generation, issue.Key))
	case cause == WaitEndNewGeneration:
		return notOpenPhase(fmt.Sprintf("this claim's worker is on run %d of %s, and the issue runs %d now",
			fact.Generation, issue.Key, issue.Generation))
	case cause == WaitEndFreshSession:
		return notOpenPhase(fmt.Sprintf("the claim runs session %s now, not %s, which declared this wait", session, fact.Session))
	}
	return notOpenPhase(fmt.Sprintf("the wait would end the moment it was recorded (%s)", cause))
}

// notOpenPhase is the WAIT_NOT_OPEN_PHASE refusal, fault being what the record shows.
func notOpenPhase(fault string) *intake.Refusal {
	return &intake.Refusal{Status: 409, Code: "WAIT_NOT_OPEN_PHASE", Message: fault +
		": a wait is declared only by the worker of its issue's open phase, and this declaration recorded nothing"}
}

// WaitReconciler is the fact handler that ends, in each fact's own transaction, every wait the
// fact stopped standing (Engine.EndStaleWaits): R3's fourth and fifth ends, a claim that stops
// working its issue's open phase — a completion, a move of the phase, a move to held, the issue
// leaving the workflow, its tree's linger, a new generation — and a claim that runs a fresh
// session. No one function moves a phase, so no write of one ends a wait itself: this handler
// reads, once every other handler of the fact has written, what each wait's terms read now.
//
// Its place is last among the daemon's fact handlers (internal/daemon's factHandlers), after the
// engine and after admission, which writes inside the same fact (admit.Admission.Apply): a
// re-admission's new generation and a promotion end the waits they stop in that fact too.
type WaitReconciler struct{ engine *Engine }

var _ intake.Handler = WaitReconciler{}

// NewWaitReconciler is the handler that ends, through engine, the waits each fact stops.
func NewWaitReconciler(engine *Engine) WaitReconciler { return WaitReconciler{engine: engine} }

// Apply ends the waits the fact stopped, each ended by that fact (factEndedBy). It refuses
// nothing, whatever the fact.
func (r WaitReconciler) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, r.engine.EndStaleWaits(ctx, tx)
}

// EndStaleWaits ends, in tx, every wait of the project's claims that a term of the record no
// longer lets stand (WaitEndCause), with that term's cause, ended at the engine's now by the fact
// whose transaction ctx scopes (factEndedBy), and logs each `wait: ended` once tx commits. That
// fact is the fact itself inside a fact (WaitReconciler), and the pass that writes outside one
// names itself as one (internal/daemon's reconcileListing, the boot's and a recovery's admission
// of a Dispatch listing, through intake.WithAppliedFact). The waits are read in one statement
// (record.Store.StaleWaits), which keeps only those whose record moved under them, so the cost is
// one indexed query whatever the number of waits.
//
// Every term is asked but the design gate's: each wait is judged under no gate
// (record.TreeGate{}), so no merger the gate holds is ended here. The gate's closing ends the
// waits of the mergers it holds in its own fact, where it closes (putGateTold,
// endHeldMergersWaits), so the end names the fact that closed the gate. A hold that began with
// no gate row written — the steps `gates.design` names, changed across a restart — has no fact
// that closed it, and is not ended under the name of whatever fact ran next: WaitStands answers
// false for that wait from the moment the hold began, so nothing waits on its end, and its time
// ends it, with the cause WaitEndCause names then (D5 of dispatch://INFRA-2040's plan).
func (e *Engine) EndStaleWaits(ctx context.Context, tx pgx.Tx) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	stale, err := e.store.StaleWaits(ctx, tx, project)
	if err != nil {
		return err
	}
	endedBy := factEndedBy(ctx)
	for _, reading := range stale {
		cause := WaitEndCause(reading.Issue, reading.Root, reading.Row, reading.Run(), record.TreeGate{})
		if cause == "" {
			continue
		}
		if _, err := e.endWait(ctx, tx, *reading.Claim.Wait, cause, endedBy); err != nil {
			return err
		}
	}
	return nil
}

// endHeldMergersWaits ends the wait of every merger of tree, the gated tree as the closing of its
// standing design gate read it (putGateTold), that the closing now holds, in the transaction of
// the fact that closed it: R3's seventh end, written with the cause WaitEndDesignGateClosed and
// ended by that fact. A tree holds a merger in merging for each member that has reached its merge
// (dispatch://BET-790's held six), and the closing ends every one's wait. gates is the tree's rows
// as the closing left them.
//
// Each merger's wait is judged by the one rule under the closed gate (WaitEndCause), and ended
// here only where the gate is the term that ends it. A wait an earlier term stopped first — a
// session the claim replaced since the last fact, say — is the reconciler's to end, with that
// term's cause, at this same fact's end (WaitReconciler). The mergers' claims are read in one
// read, and the phases rows of those with a wait row that has no end in one more (PhasesOf).
func (e *Engine) endHeldMergersWaits(ctx context.Context, tx pgx.Tx, tree gatedTree, gates map[record.DesignStep]record.DesignGate) error {
	if len(tree.mergers) == 0 {
		return nil
	}
	tokens := make([]claim.Token, 0, len(tree.mergers))
	for _, m := range tree.mergers {
		tokens = append(tokens, m.token)
	}
	claims, err := e.store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return err
	}
	var waiting []string
	for _, m := range tree.mergers {
		if held := claims[m.token]; held != nil && held.Wait != nil {
			waiting = append(waiting, m.issue.Key)
		}
	}
	if len(waiting) == 0 {
		return nil
	}
	phases, err := e.store.PhasesOf(ctx, tx, waiting)
	if err != nil {
		return err
	}
	gate, endedBy := record.TreeGate{Steps: e.cfg.Steps, Rows: gates}, factEndedBy(ctx)
	for _, m := range tree.mergers {
		held := claims[m.token]
		if held == nil || held.Wait == nil {
			continue
		}
		row := record.PhaseRowOf(phases[m.issue.Key], claim.RoleMerger)
		if WaitEndCause(m.issue, tree.root, row, record.RoleRun{Claim: held}, gate) != WaitEndDesignGateClosed {
			continue
		}
		if _, err := e.endWait(ctx, tx, *held.Wait, WaitEndDesignGateClosed, endedBy); err != nil {
			return err
		}
	}
	return nil
}

// waitNews applies one intake.WaitNews, the plugin of the claim's session reporting news after the
// declaration of the wait it names: R3's second end. It ends that wait of the claim with the cause
// WaitEndNews, ended by this fact, if it has no end yet, and answers whether it did
// (intake.Result.WaitEnded). The end is a compare-and-set on the claim and the wait's id
// (record.Store.EndWait), so a report naming a wait a newer declaration replaced, or one already
// ended, matches no row: it answers false and writes nothing. It refuses nothing.
func (e *Engine) waitNews(ctx context.Context, tx pgx.Tx, fact intake.WaitNews) (intake.Result, error) {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	wait := record.ClaimWait{ID: fact.WaitID, Project: project, Token: fact.Token, Issue: fact.Issue, Role: fact.Role}
	ended, err := e.endWait(ctx, tx, wait, WaitEndNews, factEndedBy(ctx))
	return intake.Result{WaitEnded: ended}, err
}

// waitDue applies one intake.WaitDue, the wait_due row of a wait coming to its time: R3's first
// end (D5 of dispatch://INFRA-2040's plan). It decides on the record read in the fact's own
// transaction:
//   - a wait that is not the claim's wait with no end — a newer declaration replaced it, or
//     something else ended it first — changes nothing, and this is logged: the time of a replaced
//     wait sends nothing;
//   - a wait with no end that no longer stands — a merger the design gate holds with no closing of
//     the gate (EndStaleWaits leaves such a wait for its time), or an end the reconciler did not
//     see — ends with the cause WaitEndCause names, ended by this fact, and no task is written: the
//     worker was waiting on nothing that its time brings;
//   - a wait that still stands (WaitStands) ends with the cause WaitEndTimeCame, ended by this fact,
//     and its own task is written in the same transaction (writeWaitTimeTask), logged
//     `wait: its time came` with the row of that task.
//
// The end is a compare-and-set on the wait's id (record.Store.EndWait), so the fact applied twice,
// or after another transaction ended the wait, writes no second end and no task.
func (e *Engine) waitDue(ctx context.Context, tx pgx.Tx, fact intake.WaitDue) (intake.Result, error) {
	held, err := waitingClaim(ctx, tx, e.store, fact.Token)
	if err != nil {
		return intake.Result{}, err
	}
	if held == nil || held.Wait.ID != fact.WaitID {
		standing := ""
		if held != nil {
			standing = held.Wait.ID
		}
		e.logOnCommit(ctx, "wait: its time came to a wait that is over; nothing is sent", "claim", fact.Token,
			"issue", fact.Issue, "wait", fact.WaitID, "standing", standing)
		return intake.Result{}, nil
	}
	wait := *held.Wait
	terms, err := readWaitTerms(ctx, tx, e.store, e.cfg.Steps, held)
	if err != nil {
		return intake.Result{}, err
	}
	if terms == nil || unendedWait(terms.run) == nil {
		// The record holds no issue, root or claim of the wait, so there is nothing to judge it by
		// and no claim to send its task to.
		e.logOnCommit(ctx, "wait: its time came to a wait the record holds no issue or claim of; nothing is sent",
			"claim", wait.Token, "issue", wait.Issue, "role", wait.Role, "wait", wait.ID)
		return intake.Result{}, nil
	}
	endedBy := factEndedBy(ctx)
	if cause := terms.cause(); cause != "" {
		_, err := e.endWait(ctx, tx, wait, cause, endedBy)
		return intake.Result{}, err
	}
	ended, err := e.endWait(ctx, tx, wait, WaitEndTimeCame, endedBy)
	if err != nil || !ended {
		return intake.Result{}, err
	}
	row, woke, err := e.writeWaitTimeTask(ctx, tx, terms.issue, wait)
	if err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "wait: its time came", "claim", wait.Token, "issue", wait.Issue, "role", wait.Role, "wait", wait.ID,
		"row", row, "wake", woke)
	return intake.Result{}, nil
}

// writeWaitTimeTask writes the task of wait's time (waitTimeTask) for the claim that declared it,
// on issue as the record holds it now, and answers the outbox row it wrote and whether that row is
// a wake, through wakeOrStart with the wake kind pods.WakeWaitTime. Its start names the wait
// (record.SuperviseRequest.WaitID), as a plain start and as a wake alike, and the outbox finishes
// it with no delivery while a newer wait of the claim stands (internal/daemon's waitTimeReplaced).
func (e *Engine) writeWaitTimeTask(ctx context.Context, tx pgx.Tx, issue record.Issue, wait record.ClaimWait) (int64, bool, error) {
	return e.wakeOrStart(ctx, tx, issue, pods.WakeWaitTime, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
		Role: wait.Role, Generation: issue.Generation, Task: waitTimeTask(wait), WaitID: wait.ID})
}

// wakeOrStart writes start's task for the claim of start's role on issue, as the record holds the
// issue now, and answers the outbox row it wrote and whether that row is a wake. It is the one
// helper the task of a wait's time (writeWaitTimeTask) and the design gate's own start of a merger
// (writeGateStart) are written with. start is a start that names no phase and no entry and carries
// the task, with the mark of its own kind (WaitID, GateMessage).
//
// A claim an idle release took (Pods.ReleasedClaimOfRole) is woken with the wake kind kind
// (wakeReleasedWith), so its pod comes back with the task and the resume is recorded as every
// wake's is; the wake's start row carries start's marks, so the outbox and the send read the same
// marks on a wake as on a plain start. Every other claim is given start itself: one that runs, one
// whose wake another pass took and whose pod is on its way back, and one whose pod's release is
// still in progress, which the release has not suspended yet. That start overtakes such a release
// (store's IssueReleaseStop and IssueRelease read a start queued above the release's own rows),
// and it brings back a claim the release has suspended by the time it runs (the outbox's
// RequestRuleResume), so the task reaches the worker once its pod is back.
func (e *Engine) wakeOrStart(ctx context.Context, tx pgx.Tx, issue record.Issue, kind string,
	start record.SuperviseRequest) (int64, bool, error) {
	if e.cfg.Pods != nil {
		released, found, err := e.cfg.Pods.ReleasedClaimOfRole(ctx, tx, issue.Key, start.Role)
		if err != nil {
			return 0, false, err
		}
		if found {
			row, err := e.wakeReleasedWith(ctx, tx, &issue, released, kind, start.Task, start)
			if err != nil || row != 0 {
				return row, row != 0, err
			}
		}
	}
	row, err := e.enqueueID(ctx, tx, issue.Key, start)
	return row, false, err
}

// waitTimeTask is the task a worker is given when the time of its wait comes: the wait's id and
// what it waited on, that its time came, and what to do now. A woken worker reads it behind the
// wake's own preamble (WakeTask, pods.WakeWaitTime). It says to go on with the phase as it stands
// and not from where the worker stopped, for the reason the backstop's wake says so: a held
// merger reads it behind the closed design gate's note (MergerGateNote), and its phase as it
// stands then is to merge nothing.
func waitTimeTask(wait record.ClaimWait) string {
	return fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\n"+
		"Go on with your phase as it stands. If you must wait more, declare a new wait "+
		"with the legion tool's declare_wait operation.",
		wait.ID, strings.TrimSpace(wait.WaitingOn))
}

// wakeEndsWait is whether a wake of kind ends the wait of the claim it brings back: R3's third
// end names a wake of the claim's released pod whose cause is a CI settlement (pods.WakeChecks), a
// message to its role (pods.WakeRoleMessage), a message to its session (pods.WakeAgentMessage) or
// a message on a topic its session follows (pods.WakeFollowedTopic), each news the worker may wait
// on: a message that reaches the worker on a topic it follows is news as a role message is. The
// backstop's wake (pods.WakeBackstop) ends none: it is the release's own timer, not news
// that reached the worker. Nor does the wake of a wait's time (pods.WakeWaitTime): its fact ended
// the wait before it woke the pod (waitDue), so there is no wait left for the wake to end. A
// delivery's wake (pods.WakeDelivery) is no wake of wakeReleased's: the delivery resumes the claim
// itself, and is judged at its send as any task is.
func wakeEndsWait(kind string) bool {
	switch kind {
	case pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic:
		return true
	default:
		return false
	}
}

// endWokenWait ends the wait of token, the released claim of role a wake of kind is bringing back,
// in the wake's own transaction (wakeReleased): R3's third end, written with the cause WaitEndWoken
// names and ended by the wake's fact, when wakeEndsWait names the kind and the wait stands
// (WaitStands). issue and root are the claim's issue and its tree root as the wake read them.
//
// A wait whose terms an earlier event broke is not ended here under the wake's name, as
// endHeldMergersWaits leaves such a wait: a session the claim replaced since the last fact is the
// reconciler's to end at this fact's end, with that term's cause (WaitReconciler), and a merger
// the design gate holds with no closing of it is its time's to end (D5 of dispatch://INFRA-2040's
// plan).
func (e *Engine) endWokenWait(ctx context.Context, tx pgx.Tx, issue, root record.Issue, token claim.Token, role claim.Role, kind, detail string) error {
	if !wakeEndsWait(kind) {
		return nil
	}
	held, err := waitingClaim(ctx, tx, e.store, token)
	if err != nil || held == nil {
		return err
	}
	terms, err := readClaimTerms(ctx, tx, e.store, e.cfg.Steps, issue, root, held, role)
	if err != nil {
		return err
	}
	wait, stands := terms.stands()
	if !stands {
		return nil
	}
	_, err = e.endWait(ctx, tx, wait, WaitEndWoken(kind, detail), factEndedBy(ctx))
	return err
}

// WaitHoldsSend answers, in tx, the wait of the claim token's worker that stands now
// (WaitStandsNow), "" for none, and whether that wait holds the send of d back: d hands no new
// work — a task a death in its turn took back, or one of a nonzero entry no higher than the entry
// the claim had taken (HandsNoNewWork), or the daemon's own delivery of a relaunch's record
// (supervise.Delivery.Relaunch), which hands no work at all. That delivery carries only the
// sentence of what the last let-go of the claim's process ended (supervise's queueRelaunch, given
// a claim that holds nothing at its ready), and a relaunch of the same session ends no wait (R3),
// so it is held and ends nothing, and goes at the first send after the wait ends. It is
// supervise.Deps.WaitHolds, which the daemon answers through it.
//
// Any other task is new work, and its send is R3's third end. This only decides, and writes
// nothing: the send ends the wait just before d leaves (EndWaitAtSend), once every other hold of
// the send has let d through, so no end names a send that did not happen. A delivery carries no
// resume mark, and needs none: while a wait stands the outbox queues no task that hands no new
// work, so a task of no entry the claim holds is new work — an operator's, a pod wake's, or one
// queued before the declaration and never taken — unless it is the relaunch's record. A task of
// new work queued while the record waits takes its place, since no prompt of the record is out
// (supervise's replaceable), and carries its sentence in front of itself.
//
// tx is a transaction of the caller's own, and takes no fact lock: the machine asks this holding
// its own lock, and the lock is not needed, because a claim's send and its declaration never run
// at once — sendPending sends only to a ready or idle claim, and a wait is declared only in a
// turn.
func (e *Engine) WaitHoldsSend(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery) (string, bool, error) {
	wait, stands, err := WaitStandsNow(ctx, tx, e.store, e.cfg.Steps, token)
	if err != nil || !stands {
		return "", false, err
	}
	return wait.ID, d.Relaunch() || HandsNoNewWork(wait, d.Entry, false, d.Interrupted), nil
}

// EndWaitAtSend ends the wait waitID of c's worker, which stood when the send of d asked
// (WaitHoldsSend) and does not hold d: d is new work, and its send is R3's third end, written with
// the cause WaitEndNewWork names and ended by the send of d ("supervise/send:" and its id) at the
// engine's now. The machine asks it just before d leaves, so the send goes on once the wait is
// ended (D4 of dispatch://INFRA-2040's plan). It is supervise.Deps.EndWait, which the daemon
// answers through it.
//
// The end is a compare-and-set on the wait's id (record.Store.EndWait), so a fact that ended or
// replaced the wait meanwhile keeps its own end. tx is a transaction of the caller's own, which
// takes no fact lock, for the reason WaitHoldsSend's takes none. `wait: ended` is logged once tx
// commits, so ctx carries the transaction's commit scope (store.Transact, store.OnCommit).
func (e *Engine) EndWaitAtSend(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery, waitID string) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	wait := record.ClaimWait{ID: waitID, Project: project, Token: c.Token, Issue: c.Issue, Role: c.Role}
	_, err = e.endWait(ctx, tx, wait, WaitEndNewWork(d.ID), "supervise/send:"+d.ID)
	return err
}

// endWait ends wait with cause, ended by endedBy at the engine's now (record.Store.EndWait),
// answers whether this call ended it, and logs `wait: ended` once the transaction commits, so a
// fact rolled back logs no end. A wait another transaction ended first, or a newer declaration
// replaced, is left as it was ended, and logged by what ended it.
func (e *Engine) endWait(ctx context.Context, tx pgx.Tx, wait record.ClaimWait, cause, endedBy string) (bool, error) {
	ended, err := e.store.EndWait(ctx, tx, wait.Project, wait.Token, wait.ID, cause, endedBy, e.now())
	if err != nil || !ended {
		return false, err
	}
	e.logOnCommit(ctx, "wait: ended", "claim", wait.Token, "issue", wait.Issue, "role", wait.Role, "wait", wait.ID,
		"cause", cause, "ended_by", endedBy)
	return true, nil
}

// factEndedBy is how a wait's end names the fact whose transaction ctx scopes
// (record.ClaimWait.EndedBy): its source and event id, as ApplyFact applies it under them
// (intake.AppliedFact), and "" outside a fact, which EndWait refuses to write.
func factEndedBy(ctx context.Context) string {
	source, eventID, ok := intake.AppliedFact(ctx)
	if !ok {
		return ""
	}
	return source + "/" + eventID
}
