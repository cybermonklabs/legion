package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The CI news of a task (record.CINews) keeps three purposes apart: a report of the GitHub
// listener's new runs and statuses at the task's head (reportRuns), a prompt to read Dispatch's
// state again when what Dispatch holds of a check at that head changed (promptReaders), and the
// fix rule's one repair assignment of a check at a head (assignRepair). None of them decides
// another: no report and no prompt assigns work, starts a fix or allows an approval, since
// Dispatch's state of each check decides and each reader reads it itself.

// ciReceivers is who is told of a settlement of issue's pull request, w being the walk of the pull
// request's task, nil where no one task is selected (reportRunsWithoutTask): the architect that
// owns the issue (owningArchitect), the role of each step that runs where the task stands (each
// running step of the task at its own standing, as settlementReachOn reads them; for no task, or
// a run with no plan rows, each running step of the issue where it stands), the step the task's
// stop ended (record.Store.StoppedStep), and the implementer, whose code the checks ran on, except
// in merging, where the merge and what breaks it are the merger's. A phase the architect itself
// holds (accepting) is the owner's own step, so the owner is told once, as the owner. A step no
// worker holds (no role) and the implementer named twice, as the role of its own step, are left to
// eachRecipient, which tells nobody for the one and each token once (addressRoles). Who is told is
// not who reads: each receiver's row carries the work ciReaders gives it (readerOf), so a receiver
// that reads for no current work gets a row the outbox finishes undelivered.
func (e *Engine) ciReceivers(ctx context.Context, tx pgx.Tx, issue record.Issue, w *Walk) ([]roleRecipient, error) {
	at, hold, task, steps := issue.Phase, issue.Hold, "", issue.Running
	if w != nil && w.Stored {
		s := walkScope(issue, *w)
		at, hold = s.standing()
		task = w.Task
		running, err := e.running(ctx, tx, s)
		if err != nil {
			return nil, err
		}
		steps = slices.DeleteFunc(running, func(step record.RunningStep) bool { return step.Task != task })
	}
	standsAt := record.StandsAtOf(at, hold)
	owner := issue.Key
	var err error
	if at != phase.Accepting {
		owner, err = e.owningArchitect(ctx, tx, issue)
	}
	if err != nil {
		return nil, err
	}
	recipients := []roleRecipient{{issue: owner, role: claim.RoleArchitect, row: issue.Key}}
	for _, step := range steps {
		if step.Phase == standsAt && step.Role != claim.RoleArchitect {
			recipients = append(recipients, roleRecipient{issue: issue.Key, role: step.Role, row: issue.Key, agent: step.RunsAsAgent})
		}
	}
	stopped, ok, err := e.store.StoppedStep(ctx, tx, issue, task)
	if err != nil {
		return nil, err
	}
	if ok {
		recipients = append(recipients, roleRecipient{issue: issue.Key, role: stopped.Role, row: issue.Key})
	}
	if standsAt != phase.Merging {
		recipients = append(recipients, roleRecipient{issue: issue.Key, role: claim.RoleImplementer, row: issue.Key})
	}
	return recipients, nil
}

// walkPullRequest is the own pull request of w's task of issue, read whole: the stored task's
// (record.Store.PullRequestOfTask, by the task's stored identity, Walk.ID), and, for a run with no
// plan rows, whose walk names no stored task, the issue's own (record.Store.MergePullRequest), as
// scopePullRequest reads a scope with no task row.
func (e *Engine) walkPullRequest(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (*record.PullRequest, error) {
	if !w.Stored {
		return e.store.MergePullRequest(ctx, tx, issue.Key)
	}
	return e.store.PullRequestOfTask(ctx, tx, w.ID)
}

// ciNextOf is what Legion itself does next for a task, as one receiver of a settlement is told it
// (ciNext): Next, "" for nothing, the task, and the fix, check and head the act is of; Tested is the
// head the tester's completion reported where Next is testing-move and that head is not the pull
// request's, and testedHoldsSet whether the daemon holds a set of checks there; stops, where Next
// is end-hold-ci, whether a failure there stops the task, which has no implementation step
// (noStepTakesTheWork).
type ciNextOf struct {
	Next                record.CINext
	Task                string
	Fix                 int
	Check, Head, Tested string
	testedHoldsSet      bool
	stops               bool
}

// ciNext is what Legion itself does next for issue's task, w being the walk of its run, where that
// task stands (walkScope), as to, a receiver of a settlement, is told it: the first of these that
// applies. fix-runs: a fix of the task reads its job or runs, and to is the implementer, which runs
// the fix, or the task is not held at its end (a hold beside the fix, from a step before the end,
// among them). end-hold-ci: the task is held before its retro for its CI. end-hold-fix: it is held
// there for its fix, for every receiver but the fix's own implementer. testing-move: the task
// stands in testing with its tester's completion written, so the testing move waits for Dispatch's
// states. Else nothing. So no receiver beside a running fix, and not the fix's own agent, is told
// that its own act is asked for, and none is told that nothing is asked of it while it runs the fix.
func (e *Engine) ciNext(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, to claim.Role) (ciNextOf, error) {
	pr, err := e.walkPullRequest(ctx, tx, issue, w)
	if err != nil {
		return ciNextOf{}, err
	}
	next := ciNextOf{Task: w.Task}
	_, next.Head = taskHead(pr)
	var fix *record.TaskFix
	if w.Stored {
		if fix, err = e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, w.Task); err != nil {
			return ciNextOf{}, err
		}
	}
	at, hold := walkScope(issue, w).standing()
	atEnd := atTaskEndOf(at, hold)
	switch {
	case fix != nil && (to == claim.RoleImplementer || !atEnd):
		next.Next = record.CINextFixRuns
	case atEnd && record.HeldForOf(at, hold, record.HoldForCI):
		// A task held for its CI takes a fix (retroHold), so one with no implementation step
		// stops at a failure there.
		next.Next, next.stops = record.CINextEndHoldCI, noStepTakesTheWork(w)
		return next, nil
	case atEnd:
		next.Next = record.CINextEndHoldFix
	case at == phase.Testing:
		return e.testingNext(ctx, tx, issue, w, pr, next)
	default:
		return ciNextOf{}, nil
	}
	if fix == nil && w.Stored {
		if fix, err = e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task); err != nil {
			return ciNextOf{}, err
		}
	}
	if fix != nil {
		next.Fix, next.Check, next.Head = fix.Fix, fix.Check, fix.Head
	}
	return next, nil
}

// testingNext is ciNext of an issue in testing, next holding its task and its pull request's head:
// testing-move once the tester's completion is written, naming the head that completion reported
// where it is not the pull request's (testedHead), and whether the daemon holds a set of checks
// there; nothing while the tester works.
func (e *Engine) testingNext(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, pr *record.PullRequest, next ciNextOf) (ciNextOf, error) {
	row, err := e.phaseRowOn(ctx, tx, issue, w, claim.RoleTester)
	if err != nil || !row.Completed() || row.StatesSerial == nil {
		return ciNextOf{}, err
	}
	next.Next = record.CINextTestingMove
	repo, tested := testedHead(issue, row, pr)
	if tested == "" || tested == next.Head {
		return next, nil
	}
	held, err := e.store.HeadStates(ctx, tx, issue.Key, e.cfg.RepositoryRenames.CanonicalKey(repo), tested)
	if err != nil {
		return ciNextOf{}, err
	}
	next.Tested, next.testedHoldsSet = tested, held.Checks != nil
	return next, nil
}

// nextSentence is the sentence that says what Legion does next (next.Next), and names no act of
// the one told: "" where Legion does nothing next. It is the one builder of these sentences, which
// the reports (runsBody) and the wake of a released claim (settlementDetail) both read. The fix's
// check is quoted, as tellChecks quotes a check's name (strconv.Quote).
func nextSentence(next ciNextOf) string {
	switch next.Next {
	case record.CINextEndHoldCI:
		failure := "A failure there starts a fix where the task takes one; otherwise Legion tells the owner once."
		if next.stops {
			failure = fmt.Sprintf("Task %s has no implementation step, so a failure there stops it, and Legion tells the owner once.", next.Task)
		}
		return fmt.Sprintf("Legion holds task %s before its retro until each check that a CI job runs reads yes at %s in Dispatch. %s Nothing is asked of you now.",
			next.Task, next.Head, failure)
	case record.CINextEndHoldFix:
		return fmt.Sprintf("Legion holds task %s before its retro while fix %d runs for check %s at %s. Nothing is asked of you now.",
			next.Task, next.Fix, strconv.Quote(next.Check), next.Head)
	case record.CINextFixRuns:
		return fmt.Sprintf("Fix %d of task %s runs for check %s at %s. That failure is the fix's.", next.Fix, next.Task, strconv.Quote(next.Check), next.Head)
	case record.CINextTestingMove:
		if next.Tested != "" && !next.testedHoldsSet {
			return fmt.Sprintf("Legion holds the testing step of task %s: %s.", next.Task, offHeadWaitReason(next.Tested, next.Head))
		}
		at := next.Head
		if next.Tested != "" {
			at = next.Tested
		}
		return fmt.Sprintf("Legion decides the testing step of task %s by Dispatch's states at %s. Nothing is asked of you now.", next.Task, at)
	}
	return ""
}

// newObservations is what a settlement newly put on the record at head: each run the record holds
// there after (pr) whose id it did not hold there before (before), and each commit status of head
// whose context, time and state it did not hold there before. Every job is kept, whether a check
// names it or not, and no run is mapped to a check; each run is named by GitHub's word where the
// settlement carried one (shownAs).
func newObservations(before, pr record.PullRequest, head string) ([]record.CIRun, []record.CIStatus) {
	held := map[int64]bool{}
	for _, run := range before.CheckRuns {
		if run.Head == head {
			held[run.ID] = true
		}
	}
	var runs []record.CIRun
	for _, run := range pr.CheckRuns {
		if run.Head == head && !held[run.ID] {
			runs = append(runs, record.CIRun{Name: run.Name, ID: run.ID, Head: head, Conclusion: shownAs(run, run.Conclusion)})
		}
	}
	slices.SortFunc(runs, func(a, b record.CIRun) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	heldStatuses := keptStatuses(before, head)
	var statuses []record.CIStatus
	for _, status := range keptStatuses(pr, head) {
		if !slices.ContainsFunc(heldStatuses, func(s record.CommitStatus) bool {
			return s.Context == status.Context && s.State == status.State && s.CreatedAt.Equal(status.CreatedAt)
		}) {
			statuses = append(statuses, record.CIStatus{Context: status.Context, State: string(status.State), CreatedAt: status.CreatedAt})
		}
	}
	return runs, statuses
}

// settledRuns is every run and commit status the record holds at the checked head of pr: what a
// settlement of a task that takes no fix says, as its role message (settledChecks) names it, which
// a report of what Legion does next carries in that message's place.
func settledRuns(pr record.PullRequest) ([]record.CIRun, []record.CIStatus) {
	return newObservations(record.PullRequest{}, pr, pr.CheckedHead)
}

// runsBody is the body of a report to a receiver of issue key's pull request number at head:
// each run with its name, its id and GitHub's conclusion, and each commit status, then that these
// are GitHub's conclusions and Dispatch's state of each check decides. Where Legion does next
// what next says, its sentence (nextSentence) follows; otherwise the reader is told to read
// Dispatch. It names no act of the reader beside that read.
func runsBody(key string, number int, head string, runs []record.CIRun, statuses []record.CIStatus, next ciNextOf) string {
	observed := make([]string, 0, len(runs)+len(statuses))
	for _, run := range runs {
		observed = append(observed, fmt.Sprintf("CI run %s %d %s", strconv.Quote(run.Name), run.ID, run.Conclusion))
	}
	for _, status := range statuses {
		observed = append(observed, fmt.Sprintf("commit status %s %s", strconv.Quote(status.Context), status.State))
	}
	body := fmt.Sprintf("Pull request #%d at %s: %s.", number, head, strings.Join(observed, ", "))
	if next.Next == record.CINextNone {
		return body + " These are GitHub's conclusions. Dispatch's state of each check decides: read it with dispatch results --issue " + key + "."
	}
	return body + " These are GitHub's conclusions; Dispatch's state of each check decides. " + nextSentence(next)
}

// eachRecipient calls tell for each of recipients the daemon can name, with its claim token, each
// token once, in the order given (addressRoles). A holder it cannot name is an error, and with it
// the fact's transaction.
func (e *Engine) eachRecipient(ctx context.Context, tx pgx.Tx, project string, recipients []roleRecipient, tell func(to roleRecipient, token claim.Token) error) error {
	told := make([]claim.Token, 0, len(recipients))
	for _, to := range recipients {
		addressed, err := e.addressRoles(ctx, tx, project, []roleRecipient{to}, nil, nil)
		if err != nil {
			return err
		}
		for _, a := range addressed {
			if slices.Contains(told, a.token) {
				continue
			}
			told = append(told, a.token)
			if err := tell(to, a.token); err != nil {
				return err
			}
		}
	}
	return nil
}

// reportRuns is the listener's report of a settlement of pr, the pull request of issue's task
// that takes a fix, w being the walk of its run, and before the record as it stood before the
// settlement was applied. A settlement at a head the task has left tells nothing. Otherwise its
// new observations at the task's head (newObservations), every job whether a check names it or
// not, go to each receiver of a settlement (ciReceivers) once, in one row (record.CINewsRuns) that
// names the receiver's current work where it is a current reader (ciReaders), so the row wakes
// it, and what Legion does next for it (ciNext). A settlement with no new observation, a replay
// or the same runs under a new fact id, writes nothing. The text the settlement leaves is not read
// here: a rerun that fails again says what was said, and is news. The report assigns no work and
// claims no pass of a check: Dispatch's state of each check decides, and the fix rule alone
// assigns a repair (fixRule).
func (e *Engine) reportRuns(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, before, pr record.PullRequest) error {
	_, head := taskHead(&pr)
	if head == "" || pr.CheckedHead != head {
		return nil
	}
	runs, statuses := newObservations(before, pr, head)
	if len(runs) == 0 && len(statuses) == 0 {
		return nil
	}
	readers, err := e.ciReaders(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	recipients, err := e.ciReceivers(ctx, tx, issue, &w)
	if err != nil {
		return err
	}
	return e.eachRecipient(ctx, tx, issue.Project, recipients, func(to roleRecipient, token claim.Token) error {
		next, err := e.ciNext(ctx, tx, issue, w, to.role)
		if err != nil {
			return err
		}
		return e.enqueue(ctx, tx, to.row, record.CINews{Purpose: record.CINewsRuns, Role: string(token), Generation: issue.Generation,
			Task: w.Task, Repo: pr.Repo, PullRequest: pr.Number, Head: head, Reader: readerOf(readers, to, false), Next: next.Next,
			Tested: next.Tested, Runs: runs, Statuses: statuses, Body: runsBody(issue.Key, pr.Number, head, runs, statuses, next)})
	})
}

// reportRunsWithoutTask queues a marked run's new observations when no one task of its plan
// merges. It keeps settlementReach's issue view and ciReceivers' addressing, but names no reader,
// fix assignment or next act: none can be chosen without a task. Workers get ordinary role
// messages, which take no wake and end undelivered for released claims outside a project's pause.
// When the head holds a failed or cancelled run or a failing commit status, the owner instead gets
// a ci-failed notice through the existing notice delivery route, to decide which task holds the
// failure. A head with no failure gives the owner no copy. The processed fact mark and
// newObservations suppress replay and repeated observations, not genuinely new runs or statuses.
func (e *Engine) reportRunsWithoutTask(ctx context.Context, tx pgx.Tx, issue record.Issue, before, pr record.PullRequest) error {
	_, head := taskHead(&pr)
	if head == "" || pr.CheckedHead != head {
		return nil
	}
	runs, statuses := newObservations(before, pr, head)
	if len(runs) == 0 && len(statuses) == 0 {
		return nil
	}
	recipients, err := e.ciReceivers(ctx, tx, issue, nil)
	if err != nil {
		return err
	}
	const noFix = "Legion starts no fix: the plan holds no one task that merges."
	body := runsBody(issue.Key, pr.Number, head, runs, statuses, ciNextOf{}) + " " + noFix
	message := settlementMessage("", pr, body)
	failed := len(pr.Failing) > 0 || len(pr.Cancelled) > 0 || slices.ContainsFunc(pr.Statuses, func(status record.CommitStatus) bool {
		return status.StampedWith(head) && status.Failed()
	})
	return e.eachRecipient(ctx, tx, issue.Project, recipients, func(to roleRecipient, token claim.Token) error {
		if to.role == claim.RoleArchitect {
			if !failed {
				return nil
			}
			return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "ci-failed", Role: claim.RoleArchitect, Phase: record.StandsAt(issue),
				Reason: fmt.Sprintf("Pull request %s: %s. These are GitHub's conclusions; Dispatch's state of each check decides. "+
					noFix+" The owner must decide which task holds the failure.",
					prName(pr.Repo, pr.Number), settledChecks(pr))})
		}
		message.Role = string(token)
		return e.enqueue(ctx, tx, to.row, message)
	})
}

// promptReaders is the prompt to read Dispatch again (record.CINewsState) of a change that fact,
// one of Dispatch's state events of issue, made to what the daemon holds at its head: states, the
// snapshot of the check whose state changed, and checks, the head's new set of checks, nil where
// the set did not change and present where it did, empty included, so the removal of the head's
// last check reaches the reader as a set of no check. Only a task that takes a fix is prompted,
// and only at its head (taskHead): a state at a head the task has left is held and tells nobody.
// Each current reader (ciReaders) gets one pending prompt for each head and work it reads for: a
// change that comes while one waits joins it (record.Store.EnqueueReadPrompt), so ten checks of
// one run give one row and one wake. The body names the checks and the head, and no state, since a
// yes queued can be overtaken by a no before the row is delivered. A fix the same fact opens reads
// its job first, which reads no prompt; its start task names its failure.
func (e *Engine) promptReaders(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchCheckState, states []record.CIStateSnapshot, checks *[]string) error {
	if len(states) == 0 && checks == nil {
		return nil
	}
	fixesCI, err := e.store.RunFixesCI(ctx, tx, issue.Key, issue.Generation)
	if err != nil || !fixesCI {
		return err
	}
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return err
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	for _, s := range scopes {
		pr, err := e.scopePullRequest(ctx, tx, s)
		if err != nil {
			return err
		}
		repo, head := taskHead(pr)
		if head == "" || fact.Repo != e.cfg.RepositoryRenames.CanonicalKey(repo) || fact.Head != head {
			continue
		}
		readers, err := e.ciReaders(ctx, tx, s.issue, s.walk)
		if err != nil {
			return err
		}
		for _, r := range readers {
			reader := r.reader
			if err := e.eachRecipient(ctx, tx, issue.Project, []roleRecipient{{issue: r.issue, role: r.role, row: issue.Key}}, func(to roleRecipient, token claim.Token) error {
				prompt := record.CINews{Purpose: record.CINewsState, Role: string(token), Generation: issue.Generation, Task: s.walk.Task,
					Repo: fact.Repo, PullRequest: pr.Number, Head: fact.Head, Reader: &reader, States: states, Checks: checks}
				_, err := e.store.EnqueueReadPrompt(ctx, tx, to.row, prompt, e.now())
				return err
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// snapshotOf is the snapshot of state a prompt to read Dispatch carries (record.CIStateSnapshot),
// for tests and logs.
func snapshotOf(state record.HeldCheckState) record.CIStateSnapshot {
	roles := slices.Clone(state.Roles)
	if roles == nil {
		roles = []string{}
	}
	return record.CIStateSnapshot{Check: state.Check, State: state.State, Reason: state.Reason, CICase: state.CICase, Roles: roles, Seq: state.Seq}
}

// acceptedChange says whether a write of Dispatch's state of a check, after, changed what the
// daemon holds of it at its head: the store took the write (written, a higher Dispatch sequence)
// and its content differs from the state held before (before, held false for none) in its state,
// its reason, its CI case or its set of roles. A first state of the check at the head is a
// change; the same content at a higher sequence is none, and so is a lower sequence the store
// refused.
func acceptedChange(written, held bool, before, after record.HeldCheckState) bool {
	if !written {
		return false
	}
	return !held || !sameFailure(before, after) || !sameRoles(before.Roles, after.Roles)
}

// acceptedSetChange says whether a write of the head's set of checks, after, changed the set the
// daemon holds there, before (nil for none held): the store took the write and the list of checks
// differs. A first set at a head is a change, an empty one included.
func acceptedSetChange(written bool, before, after []string) bool {
	return written && (before == nil || !slices.Equal(before, after))
}

// sameRoles says whether a and b name the same roles, in whatever order.
func sameRoles(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// offHeadWaitReason is why the testing move waits where the tester's completion named head, at
// which Legion holds no set of check states, and the open pull request stands at prHead, another
// commit: Dispatch computes states only at a pull request's heads and former heads, so no state
// comes at a commit that is neither, such as one of a step's own branch beside a fix, and the
// tester is to record its results at the pull request's head and complete again.
func offHeadWaitReason(head, prHead string) string {
	return fmt.Sprintf("the move waits for Dispatch's states at %s, which is not the head of the pull request (%s) and at which Legion holds no state. "+
		"Dispatch computes states only at a pull request's heads and former heads, so where %s is neither, none comes: "+
		"the tester records its results at the pull request's head and completes again", head, prHead, head)
}

// reportSentence is what the fix is told of the report of step, a step beside it that failed and
// returned the task to the fix's own step, handoff being that step's completion, and branch the
// step's own branch beside the fix that its start was bound to, where its commits are ("" for
// none), which the fix takes before its end push: the one wording of the message a running fix
// gets (reportToFix) and of the task of the start of a fix that got the report before (fixTask).
// The step's summary is its own text, so it is quoted (quotedList): one value on one line, which
// nothing in it can turn into the daemon's words.
func reportSentence(step standing, handoff record.PhaseRow, branch string) string {
	body := fmt.Sprintf("The %s of step %d reports: %q. Its report is %s. It is part of your fix.", step.role, step.place.Place, handoff.Summary, handoff.HandoffRecord)
	if branch != "" {
		body += fmt.Sprintf(" Its commits are on its own branch %s: take them before your end push, as your task says.", branch)
	}
	return body
}
