package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// wakeForDelivery brings a released pod back for a delivery the daemon already has for one of its
// roles and cannot hand over any other way: a notice whose owning architect is released, a
// phase-ended message whose role is (phaseEnded), a hook prompt whose role is (hookPrompt), a kept
// prompt to an agent of a task whose claim is (capPrompt), the message that tells a released
// merger its pull request left the merge queue (mergeQueueRemoval), and a message of a merge
// forward whose role is released (mergeForwardMessage). Every other delivery is an outbox `start`
// or a task, for which the supervise machine already resumes a suspended agent (deliverResuming);
// these publish to a live session instead, so the row's own retry is what waits for the pod, and
// this is what makes the pod come back for it to find. The kept role messages reach its body,
// deliveryWake, through publishKeptToRole, on the claim's one read of their attempt (claimWakeOf).
//
// It answers the wait the delivery makes for a launch of the claim, an error carrying its own
// sentence, and nil when the delivery waits for nothing. The row waits for a released claim,
// which it resumes here (releasedPodWait), and for a claim whose launch the wake pacing has
// parked over no process, which is what that resume leaves while it waits for its turn. The
// pacing does not exempt the resume (supervise's exemptWake lets only an operator's requests
// through), so over a wave it can wait more than an hour, the machine holding the claim launching
// with no process and its view naming the waiting wake (supervise's waitOnMachine,
// ClaimView.WakeWaiting). The row waits through that park because a kept role message published
// then would be kept for the listener's one hour from that publish, which can end before the pod
// starts. So a waiting wake that starts a process
// (supervise.StartsProcess) over a claim that records no process holds the row until the launch
// runs, whichever launch it is, the boot's start of a claim the project release stopped among
// them. A relaunch parked over a process the claim still records holds nothing: the machine keeps
// that claim's state, and its live session can take the publish now.
//
// For such a park the wait is launchParked's, which parkedWait builds from the wake's turn
// (supervise.WakeWaiting.At): the row runs again at the turn, or parkedWakeBound on when that
// comes first, and reads the claim again then. The turn lives only in the machine's memory, and
// the park can end before it — an operator's request, a restart or a suspension (parkedWakeBound
// says how) — so a row that slept to the turn could publish long after the pod came back and
// would hold that pod from idle release the whole time; the bound caps what such an early end
// costs. A row that climbed its backoff instead would try again every 64 s and log a Warn at
// every attempt from the seventh (settle), about once a minute for as long as the turn is away;
// this wait is routine (wait.Routine), so its attempts stay at debug. A turn already past when
// the row settles — the row ran a moment before the machine's own timer — is the backoff's
// (retry). A released claim this call resumes is waited for on the backoff even where the resume
// parks, and the row's next attempt reads the park.
//
// A released claim is not woken while any release of its issue still stands, whether or not that
// release has recorded this role (store.Store.TakeDeliveryWake). The resume here runs in process,
// so it does not wait for the release's teardown as a workflow wake's `start` does (record's
// outboxInOrder), and it would launch the role in the pod the teardown is about to take. The
// role's record on the mark comes too late to tell: the release's stop suspends the claim as
// `released` first and records the role after it, in a transaction of its own (store's
// ReleaseSuspendedClaim). A wake in that gap would resume the role, and the record would then make
// the release pass over that wake (store's releaseOvertaken) and tear the pod down under it. The
// store reads the mark under the take's own lock, in the take's own transaction, so nothing comes
// between the read and the take. While a mark stands, the call takes nothing and answers, as its
// error, a routine wait of deliveryWakeInRelease (wait.Routine, wait.Until), whose text names
// the release it waits for: the attempts stay at debug, and the text is not the wake pacing's.
// Once the teardown has cleared the mark, the row's next attempt takes the wake against the
// newest release recorded (store.LatestPodRelease): the release the teardown recorded, or the
// release before it where the teardown gave up on its record (recordGivenUp,
// store.Store.SettleUnrecordedRelease). It resumes the role in the new pod. A cancel clears the
// mark too, but it resumes no claim itself. It queues a start for each claim it resumes
// (store.Store.CancelIssueRelease), and the claim reads released until that start runs, though its
// pod never went away. While such a start is queued and the role has no open resume, the call
// takes nothing and answers the same routine wait, whose text names the start: a wake taken then
// would record a resume of a pod that no release took, and the records would count that pod's
// return. The start resumes the role in the same pod, and the row's next attempt finds the claim
// live and publishes. A queued marked merger start holds the delivery even with an open resume:
// it must mark the claim before its first launch (store.SignOffStartQueued). Once that start runs,
// or finishes without acting because the issue left its entry, the delivery retries. Otherwise a
// role with an open resume refuses the take, and the call resumes it below. A claim the cancel did
// not resume is still released with no start queued, and the attempt wakes it in the same pod.
//
// The role's one open resume is what makes the wake one wake however often the row retries, so a
// notice that backs off for ten minutes resumes the claim once. A claim of an issue that has left
// the workflow, or whose tree lingers, is not woken: that pod is a close's to stop. Two exceptions
// are read for the claim itself, not for its pod (wakeableIssue). One is the worker of an open
// production check that waits between looks (workflow.CheckWakeOf). The other is a claim a retro
// after a close holds the pod for (retroHoldsClaim): that retro's agent, and its tree root's
// architect, which the workflow's own wake brings back too. An open check keeps the pod eligible
// for release (pods.InWorkflowNotLingering), and that makes no other claim of the issue wakeable.
// An outbox with no supervisor — a test's, which supervises nothing — wakes nothing: there is no
// machine to read a claim's state from.
//
// A claim the daemon's boot starts after a project release waits as well, and is woken by
// nothing here (claimWake.bootStart, bootStartWait): the delivery waits on its own row's retry, as
// it waits for a released pod coming back, until the claim's session holds its role again. The
// claim's one read (claimWakeOf) decides both waits, and the park is waited for first, so a
// coming-back claim whose start the wake pacing holds waits on that park as every other claim
// does.
//
// mark is the pause that held the row the wake is for (record.OutboxRow.HeldByPause), 0 for a row
// no pause held: the resume writes it on every row its pause holds, whatever the row's kind or due
// time. The store reads which pause holds the wake with it (store.PodRecords.PauseOfWake). So a
// row the pause held, which runs only after the resume, wakes
// its role with a held wake of that pause, and so does a row written after the resume for a role
// that pause stopped, as the workflow's wake of that role is.
//
// The claim is read from the machine's View, which never waits on the decision in flight: a
// machine holds its lock through the runtime call its decision makes, so a read that waited
// would hold the notice and the hook prompt behind a Sandbox relaunch waiting on the
// cluster.
func (r *outbox) wakeForDelivery(ctx context.Context, token claim.Token, detail string, mark int64) error {
	wake, err := r.claimWakeOf(ctx, token)
	if err != nil {
		return err
	}
	return r.deliveryWake(ctx, token, wake, detail, mark)
}

// claimWake is the one read of a claim a delivery row's attempt makes, and what it decides about a
// wake of that claim, for both the rows that wake a released claim (deliveryWake) and the kept role
// messages that wait past their hour only while a wake is coming (keptRoleMessageEnded,
// wakeComing). machine is nil where no claim is supervised, and then nothing else is set.
type claimWake struct {
	machine *supervise.Machine
	view    supervise.ClaimView
	// resume is a released claim, or a tree root's architect its own exit suspended
	// (supervise.Claim.ExitSuspended), of an issue a wake can still reach (wakeableIssue), whose
	// record issue is: a delivery row resumes it (deliveryWake; exitWake for the exit's).
	resume bool
	issue  record.Issue
	// parked is a launch the wake pacing parked over no process (parkedLaunch).
	parked bool
	// bootStart is a claim the daemon's boot starts after a project release, which a delivery
	// waits for until its session holds its role again and which nothing here wakes
	// (bootStartComing); bootUntil is the moment a claim that stands ready holds its role by, zero
	// for none.
	bootStart bool
	bootUntil time.Time
}

// claimWakeOf reads the claim of token from its machine's View and decides whether a wake of it
// is to be made or is under way: a released claim of a wakeable issue, a claim its own exit
// suspended of a wakeable issue, a launch the wake pacing parked, or the start the daemon's boot
// gives a claim the project release stopped (bootStartComing). A claim of an issue that has left
// the workflow, or whose tree lingers, is not woken but for wakeableIssue's exceptions: that pod
// is a close's to stop. An outbox with no supervisor — a test's, which supervises nothing — reads
// no claim: there is no machine to read a claim's state from.
func (r *outbox) claimWakeOf(ctx context.Context, token claim.Token) (claimWake, error) {
	if r.supervisor == nil {
		return claimWake{}, nil
	}
	machine, found := r.supervisor.Machine(token)
	if !found {
		return claimWake{}, nil
	}
	wake := claimWake{machine: machine, view: machine.View()}
	var err error
	if wake.bootUntil, wake.bootStart, err = r.bootStartComing(ctx, wake.view); err != nil {
		return claimWake{}, err
	}
	if !wake.view.Released() && !wake.view.ExitSuspended() {
		_, wake.parked = parkedLaunch(wake.view)
		return wake, nil
	}
	issue, wakeable, err := r.wakeableIssue(ctx, wake.view.Issue, token)
	if err != nil {
		return claimWake{}, err
	}
	wake.resume, wake.issue = wakeable, issue
	return wake, nil
}

// wakeComing is whether a wake of the claim wake read is coming or under way, which holds a kept
// role message's row past its hour (keptRoleMessageEnded): a released claim of an issue a wake can
// still reach, which the row's own attempt wakes (deliveryWake), and a claim its own exit
// suspended of such an issue, which that attempt resumes, or a start already queued for the role
// does (exitWake); a launch the wake pacing parked over no process; the start the daemon's boot
// gives a claim the project release stopped, until that claim's session holds its role again
// (claimWake.bootStart); or a launch under a resume of the role that has had no first turn yet
// (store.Store.OpenPodResume), which a wake opened. The first three are claimWakeOf's, the
// decision deliveryWake acts on, so the two cannot disagree.
// So a row the project release held, which runs only after the next boot, perhaps more than an
// hour after it was made, is not ended at its hour while the boot's start of its role is coming;
// its hour runs from that session's ready (supervise.Claim.LastReady). A released claim of an
// issue that has left the workflow, or whose tree lingers, gets no wake but for wakeableIssue's
// exceptions, and a launch no wake opened is the role starting as any role starts, so the hour
// holds for both: without it, a row of an issue moved out of the workflow would be tried about
// once a minute for as long as the issue stayed out, and its end would never come.
func (r *outbox) wakeComing(ctx context.Context, issue string, wake claimWake) (bool, error) {
	if wake.resume || wake.parked || wake.bootStart {
		return true, nil
	}
	if wake.view.State != supervise.StateLaunching {
		return false, nil
	}
	_, _, open, err := r.trees.OpenPodResume(ctx, r.project, issue, wake.view.Token)
	return open, err
}

func (r *outbox) deliveryWake(ctx context.Context, token claim.Token, wake claimWake, detail string, mark int64) error {
	if wake.parked {
		return r.launchParked(wake.view, detail)
	}
	if wake.bootStart {
		return bootStartWait(detail, wake.view, wake.bootUntil)
	}
	if !wake.resume {
		return nil
	}
	if wake.view.ExitSuspended() {
		return r.exitWake(ctx, token, wake, detail)
	}
	machine, issue, held := wake.machine, wake.issue, wake.view
	// The take's line is a hook of its commit. The resume below is not: it is order-sensitive and
	// runs after the commit, so a take whose outcome is unknown fails the row, and the row's retry
	// meets the open resume the take recorded and resumes the claim (the refused branch below).
	// A start of the role is looked for at the generation it serves (record.Issue.GenerationOf), the
	// one every writer of a start puts on its row: the tree's run for a root's architect.
	var took store.DeliveryWake
	if err := store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if took, err = r.trees.TakeDeliveryWake(ctx, r.project, issue.Key, token, held.Role, issue.GenerationOf("start", held.Role), r.now().UTC(), mark); err != nil || !took.Taken {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("wake: a released pod is coming back for a delivery the daemon holds for one of its roles",
				"issue", held.Issue, "role", held.Role, "detail", detail)
		})
		return nil
	}); err != nil {
		return err
	}
	if took.InRelease {
		return wait.Routine(wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
			fmt.Sprintf("a wake for %s waits for the release of %s's pod to finish", detail, issue.Key)))
	}
	if took.StartQueued {
		return r.startQueuedWait(detail, issue.Key, held.Role)
	}
	// The record no longer holds the claim released: a start resumed it, or a path took it over,
	// after the machine's view above. The row waits on its backoff and reads the claim again.
	if took.NotReleased {
		return releasedPodWait(detail, held)
	}
	taken := took.Taken
	// A wake the role's open resume refused is a pod already on its way back — unless no resume
	// of that claim ever ran. This take commits before the resume it leads to, and that resume is
	// in process rather than a row of the take's own transaction (the workflow's wakes queue a
	// `start`, this one calls the machine), so a resume refused by the store, or a daemon that
	// restarted between the two, would leave the claim released with the role's resume open —
	// and that open resume would then refuse every later wake of the role for as long as the
	// issue lives, since only a release closes one and a pod fully released is never released
	// again. So the claim is read again here, and one that is still not running is resumed
	// whatever took the wake: resuming is idempotent — the machine serializes on its own lock and
	// a claim already running is left alone (supervise's RequestRuleResume) — so the wake that
	// meets a stuck resume heals it rather than reading it as a pod coming back.
	reason := "a wake for " + detail
	if !taken {
		if !machine.View().Released() {
			return releasedPodWait(detail, held)
		}
		reason = "a wake for " + detail + ", whose resume the record already held open"
		r.logRefusedByOpenResume(issue.Key, held.Role, detail, took)
	}
	if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason}); err != nil {
		return fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	return releasedPodWait(detail, held)
}

func releasedPodWait(detail string, held supervise.ClaimView) error {
	return wait.Errorf("%s waits for the released pod of %s's %s to come back", detail, held.Issue, held.Role)
}

// exitWake is deliveryWake for a tree root's architect its own exit suspended, of an issue a wake
// can still reach (claimWake.resume with supervise.Claim.ExitSuspended): the delivery resumes it by
// rule (supervise's RequestRuleResume), which an exit's suspension allows
// (supervise.Claim.RuleMayResume), and the row waits on its backoff until the woken session holds
// its role (exitWakeWait), as it waits for a released claim coming back. It takes no delivery wake
// (store.Store.TakeDeliveryWake): that pairs a resume with a release, and an exit is none. A resume
// is idempotent, so each attempt of a row that waits for the role makes it again, and a claim
// already running is left alone.
//
// The claim is read again after the resume, since the rule may resume nothing: an operator's or
// the controller's suspension took the claim over after this attempt read it, or the claim records
// a session it does not hold (supervise's resumeByRule). A claim still suspended then gets no line
// and no wait, and the delivery holds as a notice to a suspended root architect holds, so no
// attempt says a role is starting again when it is not.
//
// While a start that brings the role back is queued (store.StartQueuedTx), the call
// resumes nothing and answers, as its error, the routine wait a released claim's delivery answers
// for such a start (startQueuedWait). That start resumes the claim when it runs, and the start a
// wake of the role queued carries a task that tells the role its own exit stopped its session and
// this wake starts it again (workflow's listenerWakeExited, workflow.WakeTask). A resume made here
// first would race that start, which would then find the claim running and finish without acting,
// so the session would start again with no word of why. A start that finishes without acting is
// deleted, and the row's next attempt then resumes the claim. A start a wake queues after this read
// finds the claim running and finishes without acting (the outbox's start executor,
// record.SuperviseRequest.ExitWake), so no stale task reaches the session.
//
// The pause is read before the start. While a project's pause stands (Deps.Paused), nothing is
// resumed and the delivery holds as a notice to a suspended root architect holds: the pause's
// resume is what starts roles again.
func (r *outbox) exitWake(ctx context.Context, token claim.Token, wake claimWake, detail string) error {
	if _, held := supervise.PauseHolding(r.supervisor.deps.Paused, false); held {
		return nil
	}
	var queued bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		queued, err = store.StartQueuedTx(ctx, tx, wake.issue.Key, token, wake.issue.GenerationOf("start", wake.view.Role))
		return err
	}); err != nil {
		return fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	if queued {
		return r.startQueuedWait(detail, wake.issue.Key, wake.view.Role)
	}
	reason := "a wake for " + detail + ", of a role its own exit stopped"
	if err := wake.machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: reason}); err != nil {
		return fmt.Errorf("wake claim %s for %s: %w", token, detail, err)
	}
	if wake.machine.View().State == supervise.StateSuspended {
		return nil
	}
	r.log.Info("wake: a role its own exit stopped is starting again for a delivery the daemon holds for it",
		"issue", wake.issue.Key, "role", wake.view.Role, "detail", detail)
	return exitWakeWait(detail, wake.view)
}

func exitWakeWait(detail string, held supervise.ClaimView) error {
	return wait.Errorf("%s waits for %s's %s, which its own exit stopped, to start again", detail, held.Issue, held.Role)
}

// startQueuedWait is the wait of a delivery row whose role waits for a queued start, with detail
// as what the row's wake is for: the row reads its role again deliveryWakeInRelease on. The wait is
// routine (wait.Routine), so its attempts stay at debug: the start's run ends it, and a start
// that fails or waits long logs that itself.
func (r *outbox) startQueuedWait(detail, issue string, role claim.Role) error {
	return wait.Routine(wait.Until(r.now().UTC().Add(deliveryWakeInRelease),
		fmt.Sprintf("a wake for %s waits for the start queued for %s's %s to run", detail, issue, role)))
}

func (r *outbox) launchParked(held supervise.ClaimView, detail string) error {
	turn, parked := parkedLaunch(held)
	if !parked {
		return nil
	}
	return r.parkedWait(turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
		detail, held.Role, turn.UTC().Format(time.RFC3339)))
}

// wakeableIssue reads issue key and whether its released claim token can be woken. A live
// workflow qualifies normally. After a close, only the worker of an open check's inter-look
// wait or a claim an eligible retro uses qualifies. No other role is revived.
func (r *outbox) wakeableIssue(ctx context.Context, key string, token claim.Token) (record.Issue, bool, error) {
	issue, err := r.issue(ctx, key)
	if err != nil {
		return record.Issue{}, false, err
	}
	root, err := r.treeRoot(ctx, issue.LifecycleTree())
	if err != nil {
		return record.Issue{}, false, err
	}
	if root == nil {
		return issue, false, nil
	}
	live := pods.InWorkflowNotLingering(issue.Standing(), root.Standing(), record.OutOfWorkflow)
	if !live {
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			check, err := workflow.CheckWakeOf(ctx, r.records, tx, issue, token, time.Time{})
			live = check != nil
			return err
		}); err != nil {
			return record.Issue{}, false, err
		}
	}
	if !live {
		if live, err = r.retroHoldsClaim(ctx, issue, token); err != nil {
			return record.Issue{}, false, err
		}
	}
	return issue, live, nil
}

// retroHoldsClaim is whether a retro after a close holds issue's pod for its released claim token
// (pods.Standing.RetroHolds): token is the agent of the issue's open retro after its close, which
// an idle release took once its turn ended, or the architect of a tree root while its tree takes the
// wake of a retro's finding (a retro after the close of an issue of the tree open, or the last one
// ended within the hour Envoy keeps the finding's message), for the finding that retro sends it. It
// is the rule the workflow's wake of a released claim reads (workflow.RetroWakeOf), read here in a
// transaction of its own at the outbox's clock, so the wake of a delivery the daemon holds and a
// listener's wake bring the same claims back. Any other released claim of a closed issue, or of a
// lingering tree, is not held.
func (r *outbox) retroHoldsClaim(ctx context.Context, issue record.Issue, token claim.Token) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, architect, err := workflow.RetroWakeOf(ctx, r.records, tx, issue, token, r.now())
		holds = run != 0 || architect
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether a retro after a close holds the pod of %s for %s: %w", issue.Key, token, err)
	}
	return holds, nil
}

// parkedLaunch is whether view's launch is parked by the wake pacing over no process, and that
// launch's turn: the claim is launching, records no process, and its view names a waiting wake
// that starts one (supervise.StartsProcess). wakeForDelivery says why a delivery row waits through
// such a park and not through a relaunch parked over a process the claim still records;
// launchParked builds the wait.
func parkedLaunch(view supervise.ClaimView) (turn time.Time, parked bool) {
	if view.State == supervise.StateLaunching && view.Locator == nil &&
		view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind) {
		return view.WakeWaiting.At, true
	}
	return time.Time{}, false
}

// parkedWait is the wait of a delivery row whose role's launch the wake pacing has parked over no
// process (launchParked), with text as its message: the row runs again at turn, the launch's
// turn, or parkedWakeBound from now when that comes first, and reads the claim again then. A turn
// already past is the backoff's, as every moment a wait.Until names is once it has passed
// (retry). The wait is routine (wait.Routine): the launch's turn ends it, or an earlier end of
// the park the row's next read finds, so nobody has to act on it, and a park of an hour would
// otherwise be logged as a warning at every attempt from the seventh (waitWarnAttempts).
func (r *outbox) parkedWait(turn time.Time, text string) error {
	at := r.now().UTC().Add(parkedWakeBound)
	if turn.Before(at) {
		at = turn
	}
	return wait.Routine(wait.Until(at, text))
}

// logRefusedByOpenResume says why a delivery wake whose take the role's open resume refused
// resumes a claim that is still released (wakeForDelivery), by whose that open resume is
// (store.DeliveryWake.OpenResumePause) and by whether a wake's own start of the role is queued
// (WakeStartQueued), both read by the take in its own transaction, after the refusal and under
// the lock it holds on the claim's row, so a resume another wake took while that take waited for
// the lock is in them; this does not read either again. One a pause held (its pause, the held
// wake) is one of three wakes. The pause's owed launch, and the workflow's
// wake of a role the pause stopped, which store.PodRecords.PauseOfWake gives the pause (the
// listener's report of a role message the pause held, or of a message another session sent the
// role, a CI settlement or a backstop), each queue a start row, and the claim reads released until
// that start runs. An unmarked queued start holds no delivery of a role with an open resume
// (store.Store.TakeDeliveryWake), and the resume wakes every lane at once (projectPause.Resumed),
// so a held delivery of the same role can run first and find it released under the held wake.
// A marked merger start instead holds the delivery until it can mark the claim. The third is the wake
// an earlier delivery row of the role, which the pause held, took after the resume. That row
// resumes the claim in process at once, and the claim reads launching, with no process, while its
// launch waits for its turn in the wake pacing (supervise's parkWake). A later row finds that
// launch and waits for it (parkedLaunch), so it comes here only between the earlier row's take
// and its resume. Nothing is wrong in any of these, and the line says so at Info.
//
// An open resume that no pause holds, whose wake's start is queued, is the workflow's wake taken
// while a release stood, after the release recorded the role (store.PodRecords.TakePodWake). Its
// start waits until the release's teardown row leaves the outbox (record's outboxInOrder), and
// then for its turn on the issue's lane. The delivery takes no wake while the release's mark
// stands, and the teardown clears that mark before its row leaves, so a delivery can meet the open
// resume before that start runs. This is a normal order of the release too, and the line says so
// at Debug.
//
// Any other open resume over a released claim is one whose process never came — a resume the
// store refused after its take committed, or a daemon that stopped between the two — and the line
// says so at Warn: the resume goes ahead either way.
func (r *outbox) logRefusedByOpenResume(issue string, role claim.Role, detail string, wake store.DeliveryWake) {
	if wake.OpenResumePause != 0 {
		r.log.Info("wake: a released role's open resume is its pause's held wake; this wake resumes the role through the wake pacing",
			"issue", issue, "role", role, "detail", detail, "pause", wake.OpenResumePause)
		return
	}
	if wake.WakeStartQueued {
		r.log.Debug("wake: a released role's open resume is a wake whose start is still queued; this wake resumes the role",
			"issue", issue, "role", role, "detail", detail)
		return
	}
	r.log.Warn("wake: a released pod's resume stands open with no process behind it; this wake resumes it",
		"issue", issue, "role", role, "detail", detail)
}
