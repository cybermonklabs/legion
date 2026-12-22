package record

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ClaimLeftReason is why a claim release left the issue's Dispatch claim where it stands: one word
// for each arm of the release that leaves a claim on purpose. ClaimLeftReasons lists them all.
type ClaimLeftReason string

const (
	// ClaimLeftUnread is a claim Dispatch shows with no actor named for it.
	ClaimLeftUnread ClaimLeftReason = "unread"
	// ClaimLeftPerson is a claim a person holds.
	ClaimLeftPerson ClaimLeftReason = "person"
	// ClaimLeftDaemon is a claim the daemon's own session holds.
	ClaimLeftDaemon ClaimLeftReason = "daemon"
	// ClaimLeftController is a claim a session the project controller's claim recorded holds.
	ClaimLeftController ClaimLeftReason = "controller"
	// ClaimLeftOtherTree is a claim a session a claim of another tree recorded holds: that claim's
	// current session, or one it left behind.
	ClaimLeftOtherTree ClaimLeftReason = "other-tree"
	// ClaimLeftUnattributed is a claim whose holder's name no claim of the daemon's project holds
	// in claim_sessions (Store.SessionClaim finds none), so the daemon cannot attribute it.
	ClaimLeftUnattributed ClaimLeftReason = "unattributed"
	// ClaimLeftOperatorTree is a claim on an issue whose tree the operator holds.
	ClaimLeftOperatorTree ClaimLeftReason = "operator-tree"
	// ClaimLeftIssueRuns is a move's row that ran after the issue was in the workflow again.
	ClaimLeftIssueRuns ClaimLeftReason = "issue-runs"
	// ClaimLeftWorksNow is a left session's row that found a claim of the issue's tree naming that
	// session as its current session again.
	ClaimLeftWorksNow ClaimLeftReason = "works-now"
	// ClaimLeftHeldAnHour is a release Dispatch kept refusing (409 ISSUE_CLAIMED) for an hour.
	ClaimLeftHeldAnHour ClaimLeftReason = "held-an-hour"
	// ClaimLeftRefused is a read or a release Dispatch refused with an answer no retry repairs.
	ClaimLeftRefused ClaimLeftReason = "refused"
)

// ClaimLeftReasons is every ClaimLeftReason, in the order they are declared: the values the API's
// enumerated row of claimLeft.reason names, which its tests iterate.
func ClaimLeftReasons() []ClaimLeftReason {
	return []ClaimLeftReason{ClaimLeftUnread, ClaimLeftPerson, ClaimLeftDaemon, ClaimLeftController, ClaimLeftOtherTree,
		ClaimLeftUnattributed, ClaimLeftOperatorTree, ClaimLeftIssueRuns, ClaimLeftWorksNow, ClaimLeftHeldAnHour, ClaimLeftRefused}
}

// ClaimLeft is the entry Issue.ClaimLeft holds, as issues.claim_left stores it in JSON: the holder a
// claim release left the claim with, why, and when.
type ClaimLeft struct {
	// Holder is the holder Dispatch named (dispatch.Claim.Holder, "<kind>:<id>"), empty where it
	// named none: a claim with no actor (ClaimLeftUnread) and a read Dispatch refused
	// (ClaimLeftRefused).
	Holder string          `json:"holder,omitempty"`
	Reason ClaimLeftReason `json:"reason"`
	// At is the executor's clock when its row left the claim.
	At time.Time `json:"at"`
}

// SessionClaim is the claim claim_sessions holds a session's name for (kind session), read with
// that claim's row (Store.SessionClaim). Session tells whether the claim names that session now or
// left it behind.
type SessionClaim struct {
	Token string
	// Tree and Issue are "" for the project controller's claim, which stands on no issue.
	Tree  string
	Issue string
	Role  claim.Role
	// Session is the claim's current session (claims.session): the asked name when the claim names
	// it now, and another name, or "", when the claim left it behind.
	Session string
}

// SuspendedClaim is one suspended claim as Store.SuspendedClaims names it: its token, the issue
// it is on and its role. The reader asks the rest of the claim of the role's run
// (Store.RoleRuns), as its issue's record stands (RunKey).
type SuspendedClaim struct {
	Token claim.Token
	Issue string
	Role  claim.Role
}

// WaitingStart is a start row that waits because its issue's pod was built without the slot its
// claim runs in or the role of its step, and when that wait began: the oldest awaits_pod_since of
// the rows that wait with that role and claim (Store.StartsWaitingForPodSince). Role is the role
// of the step; Token is the claim the start acts on, the claim its row names or the role's own,
// which the served state names it by; Slot is the slot that claim runs in, by claim.ResolveSlot, a
// name no role need have (`implementer-2`), which the walk and a launch ask the pod for.
type WaitingStart struct {
	Role  claim.Role
	Token claim.Token
	Slot  claim.Agent
	Since time.Time
}

// RoleRunKey identifies one claim's run of an issue as the issue's record stands: the claim with its
// token, and the role's supervise rows of that claim (rows that name it, or name none where it is
// the role's own claim) the outbox's generation fence lets act (Issue.GenerationOf), a start at the
// generation a start of the role serves and every other row at the issue's own generation. The
// two differ for a tree root's architect after the root's next change, whose starts serve the
// tree's run and whose stops serve the root's own generation. RunKey is its one constructor, so no
// reader picks a generation the fence does not hold the row to.
type RoleRunKey struct {
	token  claim.Token
	issue  string
	role   claim.Role
	starts uint64
	others uint64
}

// RunKey is the key of the run of the claim token, of role, of issue, as issue's record stands.
func RunKey(token claim.Token, issue Issue, role claim.Role) RoleRunKey {
	return RoleRunKey{token: token, issue: issue.Key, role: role, starts: issue.GenerationOf("start", role), others: issue.Generation}
}

// Token is the claim token whose run the key reads.
func (k RoleRunKey) Token() claim.Token { return k.token }

// RoleRun is what the store holds of one claim's run of an issue (RoleRunKey): the queued
// supervise rows of that claim of the role (rows that name it, or name none where it is the role's
// own claim), oldest first (finishing deletes a row, so each is one the outbox has not run), and
// the claim with the key's token, nil when this daemon has none.
type RoleRun struct {
	Queued []QueuedSupervise
	Claim  *RoleClaim
}

// QueuedSupervise is one queued supervise row: its id, which orders it against the others and
// against the newest start run on the claim, its request, how many of its runs ended without
// success, whether a lane holds it under a live lease, how long ago it was queued and when.
//
// Attempts is the row's attempts. The outbox adds one each time a run of the row ends without
// success and leaves the row queued for its backoff, a failure or a wait alike (wait.ErrWaiting:
// internal/daemon's outbox settle, then Store.RetryOutbox), and a run that succeeds deletes the
// row.
//
// Running is whether a lane holds a live lease on the row: its lease_token is set and its
// lease_until is after now(), so the outbox is running the row now. A lapsed lease holds nothing.
// A lane that dies mid-run records neither the row's finish nor its retry, so the row keeps that
// lane's token and a lease_until in the past until the outbox's sweep wakes its lane and the lane
// runs it again (internal/daemon's outbox_lanes.go); the store's own due predicate reads such a
// row as free (outboxUnleasedDue), and Running reads it as a row between runs: a live lease is a
// token that is set and a lease_until after now().
// lease_until is the daemon's clock at the claim, or at the lane's latest renewal, plus the
// outbox's lease (internal/daemon's outboxLease), and it is compared here with the store's now(),
// as Age is; the two clocks agree on a deployment to far less than that lease. The
// other ends of a run leave no lease at all: Store.RetryOutbox clears it, and a finished row is
// deleted.
//
// Age is now(), the start of the reading transaction, less created_at, both in the store's own
// clock. A row a transaction that began later wrote reads a negative age, which is inside any
// bound. It is read from created_at because a row the outbox runs again in place keeps it, where
// next_at moves with every backoff. It is read in the store's clock because created_at is the
// database's now() at the start of the transaction that wrote the row, and subtracting it from
// the daemon's clock would read the skew between the two clocks as age (the same reason
// Notice.PacedFrom gives).
//
// QueuedAt is created_at itself, for the one reader that measures from it on the daemon's clock as
// the outbox does when it runs the row: the end of a first message's keep, which the outbox
// measures from the row it runs (internal/daemon's awaitFirstMessageTurn) and the reviewer's launch
// from this (internal/daemon's workflowRuntime.firstMessageKeepEnds), so both read the one moment.
type QueuedSupervise struct {
	ID       int64
	Request  SuperviseRequest
	Attempts int
	Running  bool
	Age      time.Duration
	QueuedAt time.Time
}

// RoleClaim is a claim as RoleRun reads it: its state, its launch (generation), the word for what
// last failed it (failure_cause), the tree it is in, who suspended it while it is suspended, the
// newest start the outbox ran against it (last_start_row), the update round it is in
// (update_round), the write mark its retirement took (retired_at_write_mark), the phase entry
// it was last given work of (given_entry), the moment its agent last said it was ready
// (last_ready), its handshake of the last entry it was queued a task of (handshake_entry,
// handshake_generation, handshake_queued_at, handshake_confirmed_at), the moment its agent last
// stepped (step_at, turn_started_at), what its own session last reported it was doing
// (activity_at, activity_background, activity_background_since, activity_next_reminder_at), the
// retro run and the production check look it was left serving (serving_retro_run,
// serving_check_look, serving_check_opened_at), and the task it holds, nil for none, with the
// task's delivery id, generation, phase, entry, the moments it was queued and confirmed, whether
// a let-go took it back from a turn (interrupted), the production check look it was queued for
// with that look's id (check_look, check_opened_at, look_id), and the retro run it is of
// (retro_run). The delivery id is what says the task is the
// daemon's own delivery of a relaunch's record (supervise.Delivery.Relaunch), which a reader of a
// run reads as no work of the claim's (supervise.HoldsTask: workflow's owed and readyWorkerTask),
// and the look and its id are what say a look's task whose look no longer holds is no work either
// (LookHolds: readyWorkerTask). The two served values and the task's retro run are what say a
// turn is a retro's or a look's rather than its phase's (workflow's phaseTurn).
type RoleClaim struct {
	State supervise.ClaimState
	// Launch is the claim's launch (claims.generation, supervise.Claim.Generation). Its one reader
	// is the move into merging, which tells the merger's launch the merge forward it owes
	// (workflow's askMergerAtEntry).
	Launch         uint64
	Tree           string
	Session        string
	CompletedPhase supervise.PhaseCompletion
	WorkRevision   supervise.WorkRevision
	SuspendedBy    supervise.SuspendSource
	LastStartRow   int64
	// UpdateRound is the round the claim is in, "" when none is open: a pod round over its pod
	// or its own plugin round (supervise.Claim.UpdateRound). A rule over a run reads it to tell
	// a worker the round itself prompts, whose replacement is what starts it again, from one
	// nothing will prompt (workflow.SilentPhaseWorker).
	UpdateRound string
	// Step is the claim's record of its agent's last step as far as the two columns this read
	// takes it: At from step_at and TurnStartedAt from turn_started_at, both of them the zero
	// time where the column is null, and none of the call's own fields (supervise.StepRecord,
	// whose other columns say which call was open and are no rule's to read). It is the whole
	// record rather than one moment so that a reader asks it the one question the record
	// answers, supervise.StepRecord.LastStep, as the daemon's stall backstop asks it, and so no
	// second reading of "the last step" is written anywhere.
	//
	// What it is for: a rule over a run that must tell a worker still moving from one nothing
	// will prompt (workflow.SilentPhaseWorker, whose lastStep this is) needs the moment from
	// the record, because the one reader that has the live claim at hand is the sweep over the
	// supervisor, and admission has no claim of that supervisor at all (admit's silentWorkers).
	Step supervise.StepRecord
	// ActivityAt, ActivityBackground and ActivityNextReminderAt are the activity report of the
	// process this claim runs now (POST /legion/v1/claims/activity, store's PutClaimActivity):
	// when that session read what it was doing, zero for one that has reported nothing; whether
	// that reading found background work of the session's own running; and when the phase
	// reminder armed in that session is due, zero when none was live. ActivityBackgroundSince is
	// when that work was first reported running, in the stretch of reports that have each said it
	// runs since (supervise.Claim's ActivityBackgroundSince), zero where the newest report says
	// nothing runs. The kinds that report named (activity_kinds) are no part of this read: a rule
	// over a run asks whether such work is running and how long it has run, never what it is,
	// where the idle release names the kinds in the hold it records.
	//
	// A report an earlier process of this claim made is no report, and these four read as the
	// zero values that say nothing has been reported: the launch that replaced that process
	// cleared it (store's putClaim, which clears the five activity columns on every write that
	// moves the claim's generation). So a worker whose pod was replaced while a background task
	// of its own ran reads here as what it is — a session that has said nothing yet — rather
	// than as one still waiting on work its replacement killed.
	//
	// What they are for: a worker that waits on its own async job or subagent, and one whose own
	// phase reminder is still ahead of it, take no step and are no workers nothing will prompt
	// (workflow.SilentPhaseWorker). The idle release holds a pod on these same two readings
	// (workflow's IdleRelease, IdleHoldBackgroundWork and IdleHoldReminder), the reminder only of
	// the worker of the open phase that owes it, so not of the agent of a retro after a close. A
	// worker whose work has run past the background bound is named to its architect and on the
	// controller's tick (workflow.BackgroundStalledWorker), by ActivityBackgroundSince.
	ActivityAt              time.Time
	ActivityBackground      bool
	ActivityBackgroundSince time.Time
	ActivityNextReminderAt  time.Time
	// RetiredAtWriteMark is the number outbox_write_mark_seq handed the write that recorded this
	// claim's retirement (store's putClaim, whose doc holds what that sequence orders and what it
	// does not), and 0 for a claim that has never retired and for one an earlier release retired,
	// which recorded the moment nowhere. What it is for: its one reader weighs the write mark of a
	// start row the issue owes against it, to tell a row the workflow wrote after the stop from one
	// already written when the stop was recorded (admit's stopOutlivedStart). It says nothing about
	// a claim that is not retired now, which is the only state that reader looks at.
	RetiredAtWriteMark int64
	// Role is the claim's own role (claims.role, supervise.Claim.Role), the role whose entries
	// GivenEntry and Handshake are. A RoleRun read for a step of another role, which a claim whose
	// agent works steps of two roles is, reads that role's entry through GivenEntryOf.
	Role claim.Role
	// GivenEntry is the phase entry of the last task of the claim's own role this claim was queued
	// (supervise.Claim.GivenEntry), and 0 for a claim that has been queued no task carrying one.
	// Its reader is the admission pass, which tells a claim behind the entry its role's phases
	// row names — one owed that entry's work — from one already holding it, through
	// GivenEntryOf.
	GivenEntry int64
	// RoleEntries is what the claim records of the entries of each other role whose step's task it
	// was queued (supervise.Claim.RoleEntries, claims.role_entries), none for a claim that works
	// its own role alone.
	RoleEntries supervise.RoleEntries
	// LastReady is when the claim's agent last said it could be prompted (supervise.Claim.LastReady,
	// last_ready), and the zero time for a claim whose agent never has. The ready of every launch
	// writes it, a relaunch's included (supervise's ready). Its readers are the first stall arm
	// (admit's architectTookNothing): a task waits for an agent that is up to take it, so while
	// the claim is ready, working or idle the arm counts the task from the later of its entry's
	// first queueing and this moment; and a production check's look bound after a project's
	// pause (internal/daemon's lookBoundAfterPause), which counts from no earlier than this moment
	// where it is after the pause's end.
	LastReady time.Time
	// Handshake is the claim's handshake of the last entry it was queued a task of
	// (supervise.Claim.Handshake): that entry, the run its task was of, when a task of it was
	// first queued to the claim and when a turn first confirmed one, the zero value where the
	// claim was queued no task carrying an entry. The claim's machine writes the queued moment
	// at the first queue of an entry and keeps it through every later task of the same entry and
	// run, a re-send after an unconfirmed retirement among them (supervise's EntryHandshake
	// queued), where the task's own QueuedAt is that later task's, and it keeps the first
	// confirmation through every later relaunch, but for one a refusal or a let-go says no turn
	// of the worker made (supervise's EntryHandshake unconfirmed). Its readers are the first
	// stall arm (admit's architectTookNothing), which counts the task of an entry from when that
	// entry was first queued, as R7 says (dispatch://INFRA-2614), and the third (admit's
	// architectSlowBeforeGate), which counts its bound from no earlier than that first
	// confirmation where there is one.
	Handshake supervise.EntryHandshake
	// ServingRetroRun and ServingCheckLook are what the claim was left serving when it retired its
	// last confirmed task (supervise.Claim.ServingRetroRun and ServingCheckLook): the retro of no
	// phase and the production check look a turn with no task of its own behind it still works,
	// zero for none. Their one reader is the close's notice to a kept turn, which tells no turn of
	// a retro or of an open look that its phase work stops (workflow's phaseTurn).
	ServingRetroRun  supervise.RetroRun
	ServingRetroTask string
	ServingCheckLook supervise.CheckLook
	Pending          *supervise.Delivery
}

// GivenEntryOf is the entry of role's last task the claim was queued (supervise.GivenEntryOf):
// GivenEntry for the claim's own role, and what RoleEntries records of any other, 0 for a role
// whose task it was never queued. Every reader that weighs a run's claim against a role's entry
// reads it for that role, so a claim whose agent works steps of two roles is never weighed against
// the other role's entry.
func (c RoleClaim) GivenEntryOf(role claim.Role) int64 {
	return supervise.GivenEntryOf(c.Role, c.GivenEntry, c.RoleEntries, role)
}

// ProjectReleased is whether the project release stopped the claim and the claim waits for the
// daemon's next boot to start it: the same rule as supervise.Claim.ProjectReleased, for the
// store's read of a role's claim. A nil claim, a role that holds none, is not one.
func (c *RoleClaim) ProjectReleased() bool {
	return c != nil && c.State == supervise.StateSuspended && c.SuspendedBy == supervise.SuspendedByProjectRelease
}

// TreeLingers says whether tree lingers after its close: its root is recorded with a linger
// deadline, which a re-admission or a request on the root clears (Issue.Lingers; a request that
// waits for its merge read clears it only once the read answers). Linger holds each member where
// it stood, and the table's transitions of a running tree do not run in it. Among the facts a
// lingering tree still takes, which move a member or start an agent there, are these: a member's
// close on the checks of its goal writes it done (workflow's closeOnChecks, closeLingeringMember);
// a merge that lands is taken for its member's task, which ends done at its merge (workflow's
// writeTake, through takeCarried), and only the take of the member's last unfinished task, or
// the workflow core's issue-final decision where no task is left to take one, stands the member in
// verifying (workflow's recheckMerges); a stacked merge that a later merge carries on opens the
// member's production check, whose look's start wakes the checking role's suspended claim
// (workflow's openStackedChecks, openCheck); the next look of a production check the close spared
// starts that check's role, which reads no linger (workflow's checkWakeDue and checkBound, through
// startLook; the wake of its pod allows it after a close, workflow's CheckWakeOf); a finding its
// agent publishes of a retro after the close wakes the root's architect, suspended by a rule, or
// retired (workflow's retroWake, RetroWakeOf); a later done on a root a park lingered opens that
// root's retro after its close, whose start resumes the root's agent (workflow's leave, retroAtClose);
// and the linger's end hands each member it names over to a tree of its own (workflow's
// lingerExpired, through handOver).
func TreeLingers(ctx context.Context, store Store, tx pgx.Tx, tree string) (bool, error) {
	root, err := store.Issue(ctx, tx, tree)
	return root != nil && root.Lingers(), err
}

// ArchitectOfTree says whether architect is an architect of issue's tree now: the architect of the
// tree's root (issue.Tree), or of a member the record holds in that tree, a sub-architect. It is
// the one rule of who owns an issue, and both readers of that hold to it: an architect's call on a
// recorded issue (api's architectForIssue, register_plan, and rerun_child's childOfTree over the
// tree it read, ArchitectOfTreeIn) and the giver of a stored plan at the issue's first step
// (PlansOfEarlierOwners, which the workflow's gateOpened reads). So an
// architect whose issue moved to another tree, or whose tree the issue left, is no owner of it any
// longer, whatever tree its claim was registered in. A claim that ends in no architect role is
// none; a member whose key yields no claim token holds no claim, so it matches nothing. The tree
// root's architect, the owner of most issues, is answered from issue alone; only another
// architect costs the read of the tree.
func ArchitectOfTree(ctx context.Context, store Store, tx pgx.Tx, architect claim.Token, issue Issue) (bool, error) {
	return architectOfTree(architect, issue, func() ([]Issue, error) { return store.TreeIssues(ctx, tx, issue.Tree) })
}

// ArchitectOfTreeIn is ArchitectOfTree over members, the records of issue's tree that the caller
// read already (Store.TreeIssues), so a request that judges more of the tree than its owner reads
// the tree once (api's childOfTree).
func ArchitectOfTreeIn(architect claim.Token, issue Issue, members []Issue) (bool, error) {
	return architectOfTree(architect, issue, func() ([]Issue, error) { return members, nil })
}

// architectOfTree is the rule of ArchitectOfTree, with members the records of issue's tree, read
// only where the architect is not the tree root's.
func architectOfTree(architect claim.Token, issue Issue, members func() ([]Issue, error)) (bool, error) {
	if _, agent, ok := architect.Cut(); !ok || agent != claim.Agent(claim.RoleArchitect) {
		return false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, fmt.Errorf("the architects of the tree of %s: %w", issue.Key, err)
	}
	architectOf := func(key string) bool {
		token, err := claim.NewToken(project, key, claim.RoleArchitect)
		return err == nil && token == architect
	}
	if architectOf(issue.Tree) {
		return true, nil
	}
	tree, err := members()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(tree, func(member Issue) bool { return architectOf(member.Key) }), nil
}

// OwnerRule is which architects own an issue for an architect's request on it, the rule the
// request's route judges and its fact judges again under the fact lock (workflow's Engine.Apply):
// OwnerOfTree, every architect of the issue's tree (ArchitectOfTree), for register_plan and
// stop_task; or OwnerAbove, of those the issue's own architect or one above it in its tree
// (ArchitectAbove), for sign_off, request_backward_move, retry_or_escalate, close_root and
// register_gate.
type OwnerRule int

const (
	OwnerOfTree OwnerRule = iota
	OwnerAbove
)

// ArchitectAbove says whether architect owns issue for a request that only the issue's own
// architect or one above it in its tree makes: architect is the architect of issue, or of an issue
// above it through its recorded parents in its tree, and the tree root's architect owns every
// issue of the tree. So a sub-architect, which holds a grant for the whole tree and can name any
// issue of it, owns its own issue and those under it, never the root or a sibling. A chain that
// leaves the tree before it reaches architect's issue (no parent on a child, a parent not recorded
// or recorded in another tree, a cycle) ends at the tree root, whose architect owns the issue: a
// human's re-parent in Dispatch leaves an issue's tree as it was (admit's recordObservation),
// except a root that never ran, which joins its parent's live tree (workflow/adopt.go), and the
// notice router ends the same walk at the same place (OwningArchitect), so the architect the
// reviewer's phase-finished notice reaches is the one that may accept the issue. An architect this
// answers true for is an architect of the issue's tree (ArchitectOfTree), since the
// walk stays in that tree. The route judges it on its own read and the fact again under the lock,
// so the two never judge different rules.
func ArchitectAbove(ctx context.Context, store Store, tx pgx.Tx, architect claim.Token, issue Issue) (bool, error) {
	if _, agent, ok := architect.Cut(); !ok || agent != claim.Agent(claim.RoleArchitect) {
		return false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, fmt.Errorf("the architects above %s: %w", issue.Key, err)
	}
	architectOf := func(key string) bool {
		token, err := claim.NewToken(project, key, claim.RoleArchitect)
		return err == nil && token == architect
	}
	seen := map[string]bool{}
	for current := &issue; ; {
		if architectOf(current.Key) {
			return true, nil
		}
		if current.Parent == nil || claim.IsTreeRoot(current.Key, current.Tree) || seen[current.Key] {
			return architectOf(issue.Tree), nil
		}
		seen[current.Key] = true
		parent, err := store.Issue(ctx, tx, *current.Parent)
		if err != nil {
			return false, err
		}
		if parent == nil || parent.Tree != issue.Tree {
			return architectOf(issue.Tree), nil
		}
		current = parent
	}
}

// FillIdleClaims gives each of claims, the claims of the pod of the issue keyed key as the idle
// view reads them (pods.IdleView), what the record holds of its role while the issue stands where
// standing says (the read of its pod, pods.StepStanding, whose phase is the copy the workflow's one
// writer keeps), with the running steps that read gives (IssueStanding): the entry its role stands
// on and whether the row of that entry's step records a completion, for a phase worker the entry
// of its run now and that run's step's row (RoleEntryRun, RoleRowNowRun, over Store.EntryRuns) and
// for the architect its own row (ArchitectRow), zero and false where the role holds none; whether
// a merge forward of the pull request of the claim's task holds the role, the one the claim's run
// names, an ended run's too (PullRequestOfRunIn), and for a claim that runs none, the pull request
// of the issue's task that merges (MergeForwardHolds, whose worker at step is the role of the open
// run of the pull request's task there); and whether the pull request of the task that merges is
// merged while the issue stands in merging (MergedInMerging): the merge of an issue is the work of
// the task that merges, and a merged pull request of another of its tasks finishes no merging,
// nor does a pull request of that task's branch the merger's run does not name. Those are the
// facts the idle release's reminder hold reads beside each claim (workflow's IdleRelease, through
// PhaseOwed), and the ones a backstop's writer reads of the one claim it would arm a backstop for
// (internal/daemon's getsBackstop). It reads them through tx, the caller's own transaction: the
// issue's phases rows, its entry runs (Store.EntryRuns), its open runs (Store.OpenRuns), the rows
// of its tasks' pull requests (Store.TaskPullRequestRows), and, for the task of each claim's run,
// the row of that task's merge alone, the one that task's run names where its place has one and,
// before it has, the one the record ranks for the merge (Store.MergeRunPullRequestRow; the issue's
// one task that merges for a claim with no run), as workflow's PhaseFinished judges it. Whether a
// declared wait stands (WaitStanding) it judges with
// WaitEndCause on the issue's complete record (Store.Issue), read once and only when a run
// declares an open wait. The pod view carries neither the issue's tree nor its status, which that
// rule reads. The store's idle view calls this through the reader the daemon supplies
// (store.IdleRecords), since that package cannot import this one.
func FillIdleClaims(ctx context.Context, store Store, tx pgx.Tx, key string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
	issue := IssueStanding(key, standing)
	issue.Generation = generation
	return FillIdleClaimsAt(ctx, store, tx, issue, standing.Phase, claims)
}

// FillIdleClaimsAt is FillIdleClaims for a caller that holds the issue's running steps already
// (issue's Key and Running, which MergeForwardHolds reads) and the phase at it stands at, the copy
// the workflow's one writer keeps, rather than a read of its pod: a backstop's writer
// (internal/daemon's getsBackstop). It reads nothing of issue's Phase or Hold. Declared waits are
// judged on the issue's own record, read through tx, not on a partial issue built from its pod.
func FillIdleClaimsAt(ctx context.Context, store Store, tx pgx.Tx, issue Issue, at phase.Phase, claims []pods.IdleClaim) error {
	rows, err := store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	entries, err := store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	open, err := store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	prs, err := store.TaskPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	// mergeOf is the row of the merge of task (MergeRunPullRequestRow), read once for each task.
	merges := make(map[string]*PullRequest)
	mergeOf := func(task string) (*PullRequest, error) {
		if pr, read := merges[task]; read {
			return pr, nil
		}
		pr, err := store.MergeRunPullRequestRow(ctx, tx, issue.Key, task)
		merges[task] = pr
		return pr, err
	}
	var waitIssue *Issue
	waitIssueRead := false
	for i := range claims {
		var run Run
		found := false
		claims[i].WorkTask, claims[i].WorkRole, claims[i].WorkPhase = "", "", ""
		claims[i].WorkAuxiliary = false
		claims[i].WaitStanding = false
		for _, candidate := range open {
			if candidate.Claim == claims[i].Token && candidate.Ref.Generation() == issue.Generation {
				run, found = candidate, true
				claims[i].WorkAuxiliary = run.AuxiliaryRead != nil
				if current, ok := run.Phase(); ok {
					claims[i].WorkTask, claims[i].WorkRole, claims[i].WorkPhase = run.Ref.Task().String(), run.Role, current
				}
				break
			}
		}
		if !found {
			for _, candidate := range entries {
				if candidate.Claim == claims[i].Token && (!found || candidate.StartedAt.After(run.StartedAt) ||
					candidate.StartedAt.Equal(run.StartedAt) && candidate.Entry.Entry > run.Entry.Entry) {
					run, found = candidate, true
				}
			}
		}
		if found && run.Wait != nil && run.Wait.EndedAt == nil {
			if !waitIssueRead {
				waitIssue, err = store.Issue(ctx, tx, issue.Key)
				if err != nil {
					return err
				}
				waitIssueRead = true
			}
			if waitIssue != nil {
				cause, err := WaitEndCause(ctx, store, tx, *waitIssue, run)
				if err != nil {
					return err
				}
				claims[i].WaitStanding = cause == ""
			}
		}
		if found && run.AuxiliaryRead != nil {
			claims[i].RowEntry, claims[i].RowCompleted = run.Entry.Entry, run.Mark != RunOpen
			claims[i].MergeForwardHeld, claims[i].MergedInMerging = false, false
			continue
		}
		task := ""
		if found {
			task = run.Ref.Task().String()
		}
		merge, err := mergeOf(task)
		if err != nil {
			return err
		}
		heldAt, pr := at, merge
		if claims[i].Role == claim.RoleArchitect {
			row := ArchitectRow(rows)
			claims[i].RowEntry, claims[i].RowCompleted = row.Entry, row.Completed()
		} else if found {
			row, _ := StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Place().Place)
			claims[i].RowEntry, claims[i].RowCompleted = run.Entry.Entry, row.Completed()
			if phaseAt, ok := run.Phase(); ok {
				heldAt = phaseAt
			}
			// The task's pull request the claim's run names, an ended run's too: a later row of
			// the same branch is no run's own.
			pr = PullRequestOfRunIn(prs, run.PullRequest)
		}
		claims[i].MergeForwardHeld = MergeForwardHolds(pr, issue, entries, heldAt, claims[i].Role)
		claims[i].MergedInMerging = MergedInMerging(merge, at)
	}
	return nil
}
