package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The Envoy listener reports each message it holds for a role, an agent or a followed topic. The
// report is a mark on the claim it names, whatever that claim's state (listenerWake): a launch of
// that claim that waits in the daemon's pacing goes ahead of
// the launches that carry no message, because Envoy keeps a role's message an hour and then drops
// it. A role report may also wake the architect of a tree root whose tree takes the wake of a
// retro's finding (retroWake).

// Pods is the daemon's record of its issue pods as the workflow reads and writes it: the claims a
// listener's report names and their message marks, and the notices of a pod's filling volume. The
// daemon hands one in (Config.Pods, the store's own PodRecordsOf), which holds the project as the
// claim-keyed tables spell it, so the engine carries one project and reaches Postgres through an
// interface here as it does through record.Store.
type Pods interface {
	// ClaimByToken and ClaimBySession are the claim a listener's report names, by the role token a
	// message was published to and by the session one was sent to, or that follows the topic one
	// was published on, in whatever state it is. Every daemon reads the report and only the one
	// holding a claim of that name acts.
	ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error)
	ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error)
	// MarkMessage marks the claim token for an Envoy message that has waited since at, and
	// answers the mark it wrote, or else the mark that stands once it has: the earliest of the
	// marks the role has taken no turn since, and the zero time for a claim that takes none. A mark
	// written where none stood can be one the role has taken a turn since, which stands not at all
	// (the store's MarkClaimMessageTx).
	MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error)
	// VolumeNoticeCounts and RecordVolumeNotice are the bounds on what an issue's architect is
	// told about its pod's volume filling, counted in the store rather than in this process:
	// a daemon that restarts in the middle of a filling pod's episode must not start the count
	// over and tell that architect three more times (volumeNearFull). The read answers the
	// notices already written for this trimmer and episode and the newest notice of the pod
	// whatever line it was on; the write counts one against that line and answers the count it
	// now stands at. Both run inside the fact's transaction, the one that writes the notice's
	// outbox row, so a notice held for an absent architect has still spent its count.
	VolumeNoticeCounts(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int) (store.VolumeNoticeCounts, error)
	RecordVolumeNotice(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int, at time.Time) (int, error)
}

// wakeRow is the outbox row a wake writes: a `start` of the woken role at the generation a start of
// that role serves (record.Issue.GenerationOf: the tree's run for a root's architect, the issue's
// own generation for every other role), naming no phase, carrying the task that says why the role
// came back. It is the same row a phase start writes: the outbox's start executor spawns a
// queued claim (RequestSpawn) and delivers the row's task once the relaunched agent
// is ready. Naming no phase keeps the row out of every phase fence: the issue's phase may move
// between the wake and the relaunch, and the wake's task is never the phase's work.
//
// The row is marked with the wake's kind and carries the wake's detail beside it
// (record.SuperviseRequest.WakeDetail). The start path's own reads of the issue's desired state
// finish it without acting where the issue is in backlog, out of the workflow or in a lingering
// tree. The outbox holds every start of a paused project.
func wakeRow(issue record.Issue, role claim.Role, kind, detail, task string) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.GenerationOf("start", role), Task: task,
		WakeKind: kind, WakeDetail: detail}
}

// listenerWake applies one wake report of the Envoy listener (intake.ListenerWake). A role report
// names a role token, and an agent or followed-topic report names a session. This daemon acts only
// on one of its own claims under that name: every daemon consumes the subject, because the
// listener does not know which daemon owns a session and must not learn. It marks the claim of
// that name for the message it carried, in this transaction and whatever the claim's state
// (markMessage), so a launch of the claim that waits in the pacing moves
// to the message queue. A role report that names the architect of a tree root the tree's close took
// over wakes it while its tree takes the wake of a retro's finding (retroWake). A report of the
// earlier release's `listener_ready` names no claim and does nothing.
func (e *Engine) listenerWake(ctx context.Context, tx pgx.Tx, fact intake.ListenerWake) (intake.Result, error) {
	if e.cfg.Pods == nil {
		return intake.Result{}, nil
	}
	name, readNamed := fact.Role, e.cfg.Pods.ClaimByToken
	switch fact.Kind {
	case intake.ListenerWakeAgent, intake.ListenerWakeFollowed:
		name, readNamed = fact.Session, e.cfg.Pods.ClaimBySession
	case intake.ListenerWakeRole:
	default:
		return intake.Result{}, nil
	}
	named, found, err := readNamed(ctx, tx, name)
	if err != nil {
		return intake.Result{}, err
	}
	if !found {
		if fact.Kind == intake.ListenerWakeRole && fact.Kept {
			return intake.Result{}, e.firstMessageWake(ctx, tx, claim.Token(fact.Role))
		}
		// A followed-topic report can name a session this daemon never held.
		return intake.Result{Unspent: fact.Kind == intake.ListenerWakeFollowed}, nil
	}
	if err := e.markMessage(ctx, tx, named.Token, fact.At); err != nil {
		return intake.Result{}, err
	}
	if fact.Kind == intake.ListenerWakeRole {
		return intake.Result{}, e.retroWake(ctx, tx, named)
	}
	return intake.Result{}, nil
}

// markMessage marks the claim token for the message a listener's report carried, which has
// waited since at (Pods.MarkMessage), and once the fact commits tells the claim's machine the mark
// the store holds (Config.MessageMarked).
func (e *Engine) markMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) error {
	mark, err := e.cfg.Pods.MarkMessage(ctx, tx, token, at)
	if err != nil {
		return err
	}
	if notify := e.cfg.MessageMarked; notify != nil && !mark.IsZero() {
		pg.OnCommit(ctx, func() { notify(token, mark) })
	}
	return nil
}

// OpenStepsOf is each running step of issue that takes work (record.Issue.Running), in task id
// order. An issue that stands at no step has none (record.RunningOf: admitted, awaiting_person,
// awaiting_children, verifying and done), a stopped task's step is no running step, and a held
// issue's or a held task's steps come back only with a release of the hold. For an issue of one
// task it answers the one step whose role works the phase it stands in, and none where no worker
// does. Whether a step takes work is record.Issue.TakesWork.
func OpenStepsOf(issue record.Issue) []record.RunningStep {
	var open []record.RunningStep
	for _, step := range issue.Running {
		if issue.TakesWork(step) {
			open = append(open, step)
		}
	}
	return open
}

// RetroWakeOf is the retro after a close that a wake of issue's claim token is for, at now: run is
// the run of the issue's open retro after its close where token is that retro's agent, and
// architect is true where issue is its tree's root, token is that root's own architect and the tree
// takes the wake of a retro's finding (record.Store.TreeTakesRetroWake: a retro after a close of an
// issue of the tree is open, or the last one ended within the hour Envoy keeps the finding's
// message, pods.RetroWakeWindow, since the retro's agent reports a moment after it publishes);
// neither where the claim serves no such retro. It is the one rule of which claims a retro after a
// close holds the pod for (pods.Standing.RetroHolds), which the workflow's wake of a root architect
// a role message names (retroWake) reads.
func RetroWakeOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, now time.Time) (run uint64, architect bool, err error) {
	open, err := records.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return 0, false, err
	}
	if open != nil && open.Agent == token {
		return open.Generation, false, nil
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return 0, false, nil
	}
	own, err := stepClaim(issue, issue.Key, claim.RoleArchitect)
	if err != nil || own != token {
		return 0, false, err
	}
	architect, err = records.TreeTakesRetroWake(ctx, tx, issue.Tree, now)
	return 0, architect, err
}

// wakeChecksBytes bounds the entries of the list of check runs and commit statuses a CI message
// carries (ciListed). A settlement can name thousands of checks, up to the listener's bound on its
// bytes, near a megabyte, and the message is read into each live role's prompt.
const wakeChecksBytes = 8 << 10

// The fixed words of the list of a head's CI that ciListed writes, each named so a test builds or
// reads a list back from them and from its own data rather than from the words: the lead of the
// check runs, the text for none, the count of entries the bound left out, the parts of a check's
// parenthesis (its red run, its App, no App), the lead of the commit statuses, the sentence for a
// settlement whose statuses the decoder could not read, and the sentence that ends the list.
const (
	listedChecksLead     = ". Check runs, the newest of each name: "
	listedNoChecks       = ". Check runs: none listed"
	listedLeftOut        = "; %d more not listed"
	listedRun            = "run "
	listedApp            = "App "
	listedNoApp          = "no App named"
	listedStatusesLead   = ". Commit statuses, each context's last state that reached an end (no pending state is recorded): "
	listedStatusesUnread = ". This settlement's commit statuses were unread"
	listedStatusesEnd    = ". A commit status's current state is on GitHub"
)

// ciListed is the head's CI as a role reads it from the CI message a live role is told
// (tellChecks), in two parts. checks is each check of pr's settlement as settledChecks names it,
// quoted, with the word it is named by, the id of the run whose log tells why the check failed or
// was cancelled (its own run, or the older run that decides it beside a newer one GitHub skipped),
// and the App that posted the run, or that no settlement named one. statuses is each commit status
// pr keeps for the checked head, with its state, which is the context's last state that reached an
// end: the listener records no pending status (cistore's RecordStatus), and a context run again
// keeps its older state until another ends. So statuses says that a status's current state is on
// GitHub, and, where statusesUnread says the decoder could not read this settlement's statuses
// (intake.PullRequestChecks .StatusesUnread), that they were unread. The checks that failed or
// were cancelled come first, then the rest, each in name order. wakeChecksBytes bounds the
// entries, taken in this order: the failed and cancelled checks, then the statuses, then the
// checks that passed, so a cut takes the passed checks first and never a failed check's run id for
// a status. Each list says how many entries the bound left out of it, the statuses keep their lead
// whenever pr keeps any, and the sentence on where a status's state is always ends statuses. pr is
// the record once the settlement applied, whose checked head is the settlement's (Engine.checks).
func ciListed(pr record.PullRequest, statusesUnread bool) (checks, statuses string) {
	view := settledViewOf(pr)
	runs := make(map[string]record.AttemptRun, len(pr.CheckRuns))
	for _, run := range pr.CheckRuns {
		runs[run.Name] = run
	}
	redNames := make(map[string]struct{}, len(pr.Failing)+len(pr.Cancelled))
	for _, name := range slices.Concat(pr.Failing, pr.Cancelled) {
		redNames[name] = struct{}{}
	}
	red := func(name string) bool {
		_, isRed := redNames[name]
		return isRed
	}
	names := slices.Sorted(maps.Keys(view.shown))
	slices.SortStableFunc(names, func(a, b string) int {
		switch redA, redB := red(a), red(b); {
		case redA && !redB:
			return -1
		case redB && !redA:
			return 1
		}
		return 0
	})
	budget := wakeChecksBytes
	fits := func(entry string) bool {
		if len(entry)+len(", ") > budget {
			budget = 0
			return false
		}
		budget -= len(entry) + len(", ")
		return true
	}
	entry := func(name string) string {
		run := runs[name]
		var about []string
		// A red check whose newest run GitHub skipped is red by an older run of it (its verdict,
		// record.AttemptRun.Verdict), and that run's log holds the failure: the skipped one ran
		// nothing.
		logRunID := run.ID
		if run.RanNothing() && run.Verdict.ID != 0 {
			logRunID = run.Verdict.ID
		}
		if logRunID > 0 && red(name) {
			about = append(about, listedRun+strconv.FormatInt(logRunID, 10))
		}
		if run.AppID > 0 {
			about = append(about, listedApp+strconv.FormatInt(run.AppID, 10))
		} else {
			about = append(about, listedNoApp)
		}
		return strconv.Quote(name) + " " + view.shown[name] + " (" + strings.Join(about, ", ") + ")"
	}
	reds := 0
	for reds < len(names) && red(names[reds]) {
		reds++
	}
	// Once an entry does not fit, fits has spent the budget and no later entry fits, so each loop
	// stops there rather than write entries the bound would drop.
	var listedChecks, listedStatuses []string
	for _, name := range names[:reds] {
		listed := entry(name)
		if !fits(listed) {
			break
		}
		listedChecks = append(listedChecks, listed)
	}
	kept := keptStatuses(pr, pr.CheckedHead)
	for _, status := range kept {
		if budget == 0 {
			break
		}
		listed := strconv.Quote(status.Context) + " " + string(status.State)
		if !fits(listed) {
			break
		}
		listedStatuses = append(listedStatuses, listed)
	}
	for _, name := range names[reds:] {
		if budget == 0 {
			break
		}
		listed := entry(name)
		if !fits(listed) {
			break
		}
		listedChecks = append(listedChecks, listed)
	}
	checks = listedChecksLead + strings.Join(listedChecks, ", ")
	if len(listedChecks) == 0 {
		checks = listedNoChecks
	}
	if left := len(names) - len(listedChecks); left > 0 {
		checks += fmt.Sprintf(listedLeftOut, left)
	}
	if len(kept) > 0 {
		statuses = listedStatusesLead + strings.Join(listedStatuses, ", ")
	}
	if left := len(kept) - len(listedStatuses); left > 0 {
		statuses += fmt.Sprintf(listedLeftOut, left)
	}
	if statusesUnread {
		statuses += listedStatusesUnread
	}
	return checks, statuses + listedStatusesEnd
}
