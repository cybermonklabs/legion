package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ClaimRelease releases the issue's Dispatch claim; the row's issue column names the issue. The
// holder and the issue's record are read when the row runs, not when it is queued, so a
// re-admission, a second park or a person who claims the issue meanwhile each end the row on their
// own, with no generation or holder to fence it.
type ClaimRelease struct {
	// Session, when set, is the session the daemon left behind for a claim of the issue: store's
	// putClaim queued the row in the claim write that moved the claim off it, and the row acts only
	// while Dispatch shows that session as the holder. Empty is the row of a move out of the
	// workflow and of the boot pass, which judge whatever holder Dispatch shows. A release before
	// this one decodes the payload strictly (DisallowUnknownFields) and would retry a row that
	// carries it for ever, so the way back of 20261127193428_claim_left deletes those rows.
	Session string `json:"session,omitempty"`
}

func (ClaimRelease) OutboxKind() OutboxKind { return OutboxKindClaimRelease }

// GateSeed records the design document version that starts a gate, and the step whose row it
// starts: the seed reads that document from Dispatch and applies what it finds there.
type GateSeed struct {
	ArtifactID string `json:"artifactId"`
	// Step is the design-gate step the registered document is that of. A row written before a
	// deployment could name a list carries none, and the facts its seed builds name no step.
	Step    DesignStep `json:"step,omitempty"`
	Version int        `json:"version"`
	// Generation is the issue generation that registered the gate; the seed's fact is that
	// generation's.
	Generation uint64 `json:"generation"`
}

func (GateSeed) OutboxKind() OutboxKind { return OutboxKindGateSeed }

// EnqueueGateSeed queues seed, the gate seed of a step of issue, due at at, unless the outbox
// holds a gate_seed row of issue with the same payload that no live lease holds: that row reads
// Dispatch when it runs, the read this one would make, so it queues nothing. A row a lane holds
// may have read Dispatch already, so a row is queued beside it. It answers whether it queued one.
// Three queues of a seed go through it, each of which can repeat before the row runs: the
// workflow's seed of a review of an older version in hash mode, the
// read of Dispatch before a start the design gate holds, which a held start makes again at each
// try, and the boot's seeds of many steps (EnqueueGateSeeds: each closed step, and every
// registered step after an earlier release's boot), which a restart loop makes again. It
// adds no kind and no field: the row is the gate seed every queue writes.
func EnqueueGateSeed(ctx context.Context, tx pgx.Tx, store Store, issue string, seed GateSeed, at time.Time) (bool, error) {
	row, err := NewOutboxRow(issue, seed, at)
	if err != nil {
		return false, err
	}
	var pending bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where kind = $1 and issue = $2 and payload = $3::jsonb
		and (lease_until is null or lease_until <= $4))`, string(OutboxKindGateSeed), issue, string(row.Payload), at).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether %s has the gate seed of %s pending: %w", issue, seed.Step, err)
	}
	if pending {
		return false, nil
	}
	return true, store.Enqueue(ctx, tx, row)
}

// EnqueueGateSeeds queues, due at now, the gate seed (GateSeed) of each of gates whose step the
// deployment takes (TakesStep, asked once for each gate) and whose issue is recorded in a tree
// whose root is in the workflow (InWorkflow), each through EnqueueGateSeed, which queues none
// beside a seed still pending, and answers how many it queued. issues is the records of the gates'
// issues and of their trees' roots, by key, as ReadIssuesAndTreeRoots reads them: a gate whose
// issue or root it lacks is one of an issue the record does not hold, and gets none. It is the one
// rule of which steps a pass over many rows seeds: the boot's seed of each closed step (the
// daemon's queueRecordedGatesPublish), and the seed of every registered step by the boot's reset
// after an earlier release's boot (ResetGatesAfterEarlierRelease).
func EnqueueGateSeeds(ctx context.Context, tx pgx.Tx, store Store, steps []DesignStep, gates []DesignGate, issues map[string]Issue,
	now time.Time) (int, error) {
	seeded := 0
	for _, gate := range gates {
		step := gate.Step.OrSpec()
		issue, recorded := issues[gate.Issue]
		if root, ok := issues[issue.Tree]; !TakesStep(steps, step) || !recorded || !ok || !InWorkflow(root) {
			continue
		}
		added, err := EnqueueGateSeed(ctx, tx, store, gate.Issue,
			GateSeed{ArtifactID: gate.ArtifactID, Step: step, Version: gate.LatestVersion, Generation: issue.Generation}, now)
		if err != nil {
			return 0, err
		}
		if added {
			seeded++
		}
	}
	return seeded, nil
}

// PendingBasisSeed reads, from Dispatch, the ancestor's document and issue a root's step waits on
// through the ancestor's approval request (DesignGate.Basis.Pending) and applies what it finds, as
// a fact of its own rather than the gate seed's: a person's approval of the version opens the
// step, a changes request, a newer version, the request's close with no approval or the
// ancestor's leave ends the wait, and a request still waiting changes nothing. The row's issue is
// the root, and RegisteredAt names which registration of the step it reads for (normalized once,
// by PendingBasisSeedOf, to UTC microsecond precision, matching the stored row), so a second wait
// registered again on the same request is a fact of its own. Its read is the one that opens or
// ends such a wait, and it is queued whenever the daemon must learn what Dispatch shows of it:
// when the step is registered on the request, for every such step of the project at the daemon's
// boot, whatever phase its root stands in, and on every event that is a cue for the step
// (workflow's pendingBasisCue), which itself opens and ends nothing.
type PendingBasisSeed struct {
	// Step and ArtifactID are the root's step and its own document the step was registered on.
	Step       DesignStep `json:"step"`
	ArtifactID string     `json:"artifactId"`
	// BasisArtifactID is the ancestor's document, and BasisVersion the version of it the request
	// asks a person to approve.
	BasisArtifactID string `json:"basisArtifactId"`
	BasisVersion    int    `json:"basisVersion"`
	// Ask is the approval request the step waits on (PendingBasis.Ask).
	Ask string `json:"ask"`
	// Generation is the root generation that registered the step; the seed's fact is that
	// generation's.
	Generation uint64 `json:"generation"`
	// RegisteredAt is the daemon's own time of the registration the seed reads for
	// (GateBasis.RegisteredAt, which PendingBasisSeedOf normalizes once to UTC microseconds as the
	// store keeps it), so each registration of the step on the same request is a wait of its own.
	RegisteredAt time.Time `json:"registeredAt"`
}

func (PendingBasisSeed) OutboxKind() OutboxKind { return OutboxKindPendingBasisSeed }

// PendingBasisSeedOf is the seed of gate, a step that waits on an ancestor's approval request
// (DesignGate.PendingOnBasis), for the root generation that registered it: the one row every
// queue of such a read writes, so each reads the same ancestor, version, request and registration.
// RegisteredAt is normalized here, and nowhere else, to UTC at microsecond precision, the precision
// Postgres stores and reads back, so a seed queued from an in-memory gate names the same wait as
// one queued from the stored row.
func PendingBasisSeedOf(gate DesignGate, generation uint64) PendingBasisSeed {
	return PendingBasisSeed{Step: gate.Step.OrSpec(), ArtifactID: gate.ArtifactID, BasisArtifactID: gate.Basis.ArtifactID,
		BasisVersion: gate.Basis.Version, Ask: gate.Basis.Pending.Ask, Generation: generation,
		RegisteredAt: gate.Basis.RegisteredAt.UTC().Truncate(time.Microsecond)}
}

// ReparentSeed reads the new Dispatch parent of a root that ran as a tree of its own and that a
// person has made a child of a live tree (workflow's tellReparented), and applies what it finds
// as a fact that posts the message on the row's issue, the re-parented root, and queues the
// child-status notice to the architect of the parent's tree. The engine does no I/O, so the read
// of whether the parent carries the legion label, whether a person's approval of its primary
// document stands for that document's latest version (dispatch.Approval.Stands, whatever version
// the person approved), and whether that latest version marks requirement blocks, which decides
// whether the words name the path of a view on that parent, waits on this row.
type ReparentSeed struct {
	// Parent is the root's new Dispatch parent, whose labels and primary document the row reads.
	Parent string `json:"parent"`
	// Tree is the root of the live tree Parent belongs to, whose architect the notice goes to.
	Tree string `json:"tree"`
	// Ran is why the root stays a tree of its own (workflow's RanAsRoot), which the words name.
	Ran string `json:"ran"`
}

func (ReparentSeed) OutboxKind() OutboxKind { return OutboxKindReparentSeed }

// LingerClose records the issue generation whose linger should close. RetrosEnded, set, makes it
// the hour after the end of the tree's last retro after a close (at RetrosEnded) coming due: the
// end of that retro queues it, due then. In a tree whose linger still runs it stops the root
// architect a retro's wake brought back, and the root's pod with it (the workflow's
// suspendArchitectAfterRetros and suspendAfterRetros); in a tree past its linger it closes what the
// linger's end left to the tree's retros (the workflow's closeTreeAfterRetros and
// closeAfterRetros). A row with none is the linger's own end.
type LingerClose struct {
	Generation  uint64     `json:"generation"`
	RetrosEnded *time.Time `json:"retrosEnded,omitempty"`
}

func (LingerClose) OutboxKind() OutboxKind { return OutboxKindLingerClose }

// IssueSuspend stops an issue's pod after its close has stopped every role, and deletes the
// Sandbox the roles ran in (runtime.IssueSuspender). Both workflow generations and this row's ID
// fence a later re-admission or start. The issue keeps nothing: an ephemeral disk is its pod's own
// and goes with the pod, and a kept volume goes with the Sandbox, so a later todo re-enters the
// issue fresh on a Sandbox its next launch makes.
//
// TurnStart, on the suspension of a left pod's close that stops a role, is the turn start its
// workspace check read, as each of that close's `suspend` rows carries it
// (SuperviseRequest.TurnStart): the suspension finishes without acting where a claim of the issue
// started a turn after it (store.IssueSuspension), as the stop of that claim's role did, so
// nothing of the close outlives a stop its fence held and the next idle pass decides the close
// again with a read of its own. Every other suspension carries none: nil is no fence, and the
// zero moment is a fence that any turn passes. A release before this field refuses a row that
// carries it (DisallowUnknownFields), so a rollback waits for such rows to run
// (docs/rollbacks/20261123050533_idle_release_keeps_no_workspace.md, "Rolling back the release that keeps no saved workspace").
//
// PodUID, on the suspension a left pod's close queues after its check, is the pod that check's
// read named, else the pod the check was queued over (IssueWorkspaceCheck.PodUID): the pod a clean
// read, through a live role or the pod's launcher, found clean, or the pod a person's confirmation
// let go where no path of it could read the workspace (internal/daemon's checkLeftPodWorkspace).
// The suspension takes that pod or nothing, read under the runtime's pod lock (internal/daemon's
// suspendIssue). "" binds no pod. A release before this field refuses a row that carries it
// (DisallowUnknownFields), so a rollback waits for such rows to run too (docs/rollbacks/20261123050533_idle_release_keeps_no_workspace.md,
// "Rolling back the release that keeps no saved workspace").
type IssueSuspend struct {
	Tree           string     `json:"tree"`
	Generation     uint64     `json:"generation"`
	TreeGeneration uint64     `json:"treeGeneration"`
	TurnStart      *time.Time `json:"turnStart,omitempty"`
	PodUID         string     `json:"podUid,omitempty"`
}

func (IssueSuspend) OutboxKind() OutboxKind { return OutboxKindIssueSuspend }

// IssueWorkspaceCheck is the first act of an idle pod's release: it asks the shim of Role — a role
// whose process is still running in the pod, because this row runs before the `release` rows that
// stop them — to read whether the workspace every role of the issue shares holds work that no
// branch or tag on origin holds (runtime.WorkspaceWorkReader). Only a shim can read it: it runs the
// `jj` of the workspace it already works in, and it dies with its role's process, so the read has
// to happen while that process is there. A read that finds work, or that fails, declines the
// release: the pod stays with the work, and Role is told once that the release waits for its push
// (internal/daemon's checkIssueWorkspace). The daemon pushes nothing for a role.
//
// It stops nothing, so a release cancelled here costs only the read, and it sits before the
// release's boundary (the first `release` row), so a delivery queued while it runs, save a start
// that waits for its pod, still cancels the whole release (outbox.cancelRelease). The teardown
// waits for it (store.IssueRelease).
//
// CloseRoles, where it names any role, makes the row the first act of another act: the close of a
// pod whose issue left the workflow while its tree runs on (workflow.LeftPodClose), which marks no
// release. Those are the live roles the close stops. The check reads the same way and declines the
// same way, and on a read that finds nothing origin does not hold it queues the close's stops and
// the Sandbox suspension itself (internal/daemon's checkLeftPodWorkspace). A row with no
// CloseRoles is a release's, and its JSON is the one an earlier release wrote.
//
// TurnStart, on a close's row, is the newest turn start of the issue's claims in the view the pass
// queued the close from (pods.IdleView.NewestTurnStart), zero where none had had a turn: the close
// stops no role after a turn that started since, as a release's mark holds the same moment for its
// own stops (issue_releases.turn_start). The check holds the close on a turn before its decision
// (workflow.LeftPodCloseAfterCheck), and each `suspend` it queues carries the moment on
// (SuperviseRequest.TurnStart), so a turn between the decision and the stop holds that stop. A
// release's row leaves it zero, since its mark holds it.
//
// Launcher makes the pod's launcher read the workspace rather than Role's shim (R6 of
// #5285, runtime.PodWorkspaceReader): no role process runs in the pod, so no shim
// is there to read through. It is the check of the release of a pod no claim owns
// (workflow.UnownedPodRelease), inside that release's mark, and, with Close, of the close of a left
// pod with no live claim, which marks no release and stops no role: its clean read queues the
// Sandbox suspension alone, fenced on TurnStart. Such a row names no Role, since no role's shim
// reads it; a decline it records tells the issue's architect (workspace-kept, WorkspaceKeptNotice).
// With AllHeads it is also the check of the idle release of a pod a stop of a project's pause
// covers (internal/daemon's idleReleaseRows), since no role's shim
// makes that read: the release's mark names the role it tells, and the row names none.
// A release before these two fields refuses a row that carries either (DisallowUnknownFields), so
// a rollback waits for such rows to run (docs/rollbacks/20261123050533_idle_release_keeps_no_workspace.md, "Rolling back the release that keeps
// no saved workspace").
//
// PodUID, on a launcher's row and on a role's row alike, is the pod the pass read the runtime
// holding when it queued the check (pods.IdleView.PodUID), "" where it could not say: a read made
// in another pod, through the launcher, through a role's shim or the fallback reader of a shim that
// cannot read, is evidence of that pod alone, and is discarded (internal/daemon's
// checkIssueWorkspace and checkLeftPodWorkspace), and the teardown and the suspension that a clean
// read or a person's confirmation lets through take that pod or nothing (IssueRelease.PodUID,
// IssueSuspend.PodUID).
type IssueWorkspaceCheck struct {
	Tree           string     `json:"tree"`
	Generation     uint64     `json:"generation"`
	TreeGeneration uint64     `json:"treeGeneration"`
	Role           claim.Role `json:"role"`
	// Claim is the claim whose shim is asked, the live claim that works the first of the steps the
	// check reads for (internal/daemon's checkClaim), where it is not Role's own token
	// (SuperviseClaimNamed). A row that names none asks Role's own claim (ClaimOrOwn), as a row the
	// release before wrote does. A launcher's row names none, since no claim's shim reads it. A
	// release before this field refuses a row that carries it (DisallowUnknownFields).
	Claim      claim.Token  `json:"claim,omitempty"`
	CloseRoles []claim.Role `json:"closeRoles,omitempty"`
	TurnStart  time.Time    `json:"turnStart,omitzero"`
	Launcher   bool         `json:"launcher,omitempty"`
	Close      bool         `json:"close,omitempty"`
	PodUID     string       `json:"podUid,omitempty"`
	// AllHeads, on a launcher's row of the release of a pod a pause holds (pods.IdleView.PauseHeld)
	// or one a stop of a project's pause covers (pods.IdleView.PauseStopCovers; internal/daemon's
	// unownedReleaseRows and idleReleaseRows), asks the launcher for its all-heads read
	// (workspace.ReadAllWork) rather than the ordinary one, and takes the read as made only where
	// the launcher's reply affirms that scope (shimwire.WorkspaceWorkResult.AllHeads): a launcher
	// that cannot make it keeps the pod and its hold. A release before this field refuses a row
	// that carries it (DisallowUnknownFields), so a rollback waits for such rows to run
	// (docs/rollbacks/20261129151407_pod_replacement_pause_hold.md, "Rolling back the release that reads every head of a held pod").
	AllHeads bool `json:"allHeads,omitempty"`
}

// LeftPodClose is whether the check is the first act of a left pod's close (CloseRoles, or Close
// for a close that stops no role) rather than of a release.
func (c IssueWorkspaceCheck) LeftPodClose() bool { return len(c.CloseRoles) > 0 || c.Close }

func (IssueWorkspaceCheck) OutboxKind() OutboxKind { return OutboxKindIssueBundle }

// IssueRelease is the last act of an idle pod's release, queued behind the workspace check
// (IssueWorkspaceCheck) and the per-role `release` supervise rows that stopped the pod's role
// processes: it asks the runtime's release (runtime.IssueReleaser), which suspends the issue's
// Sandbox and waits its pod out, keeps a Sandbox that owns the issue's kept volume and deletes
// every other Sandbox with the role Secrets it owns, and records the release. Both workflow
// generations and this row's ID fence a start or a re-admission that came after, as an
// IssueSuspend's do.
//
// Unlike a close, the release ends no claim: the claims keep their phase and their pending task,
// and the next wake of a claim the pod serves brings a new pod, whose workspace provisioning makes
// again from what was pushed to the issue's branch. For an issue in the workflow that is a wake of
// any of its roles; for a pod an open production check or a retro after a close keeps, only the
// check's worker between looks (workflow.CheckWakeOf) or a claim the retro uses
// (workflow.RetroWakeOf). The check took the pod only because the workspace held nothing that was
// not pushed. A new pod of a kept Sandbox mounts the volume the last pod used.
//
// PodUID, on the teardown of a release whose check reads the workspace first, through a live role
// or the pod's launcher, is the pod that check was queued over (IssueWorkspaceCheck.PodUID): the
// teardown takes that pod or nothing, read under the runtime's pod lock, whether a clean read or a
// person's confirmation of a pod no path can read let it through, and a pod that took its place
// since cancels the release (internal/daemon's releaseIssue). "" binds no pod. A release before
// this field refuses a row that carries it (DisallowUnknownFields), so a rollback waits for such
// rows to run, an issue_release row behind its check among them (docs/rollbacks/20261123050533_idle_release_keeps_no_workspace.md, "Rolling back
// the release that keeps no saved workspace").
//
// ReadScope is the scope of the read the release's workspace check made before the teardown, in
// the words the daemon's lines name a read's scope by (shimwire.ReadScope):
// shimwire.ReadScopeAllHeads for the pod's launcher's read of every head of the disk, which a
// release of a pod a project's pause holds or one of its stops covers makes
// (IssueWorkspaceCheck.AllHeads), and shimwire.ReadScopeOrdinary for the read of the work under
// working copies and bookmarks. The teardown names it in its line, with the pod and what the read
// found. "" is a release whose check read no disk (the release of a pod no claim owns whose Sandbox
// keeps the volume), and on an idle release's row one the release before wrote, whose check made
// the ordinary read. No row carries "unrecorded", which is only a word of the teardown's line
// (internal/daemon's teardownScope). A release before this field refuses a row that carries it
// (DisallowUnknownFields), so the way back of 20261222022812_pause_stop_pod takes the key off each
// queued issue_release row; the release before then names no scope.
//
// ReadConfirmed is true when explicit no-reader confirmation let the workspace check proceed,
// rather than a read proving the workspace clean. ReadScope stays set for the teardown's log, but
// a confirmed all-head check is no clean-read proof. Missing or false preserves existing clean
// checks. A release before this field refuses a row that carries it (DisallowUnknownFields), so
// the way back of 20261222022812_pause_stop_pod takes it off each queued issue_release row.
type IssueRelease struct {
	Tree           string `json:"tree"`
	Generation     uint64 `json:"generation"`
	TreeGeneration uint64 `json:"treeGeneration"`
	PodUID         string `json:"podUid,omitempty"`
	ReadScope      string `json:"readScope,omitempty"`
	ReadConfirmed  bool   `json:"readConfirmed,omitempty"`
}

func (IssueRelease) OutboxKind() OutboxKind { return OutboxKindIssueRelease }

// WorkspaceRemove removes the workspace named by the row's issue.
type WorkspaceRemove struct {
	// Linger is the root generation whose linger the removal expires. Like a tree close, it acts
	// only while the tree lingers at that root generation: once re-admission moves the root on, the
	// workspace there is the tree's next run's, whatever generation the issue itself keeps.
	Linger uint64 `json:"linger"`
	// Tree is the tree whose linger queued the removal. An issue adopted into another tree since
	// (workflow.Engine.Adopt) works there now, so the removal finishes without acting. A row queued
	// by an earlier release has none, and is fenced by Linger against the issue's current tree.
	Tree string `json:"tree,omitempty"`
}

func (WorkspaceRemove) OutboxKind() OutboxKind { return OutboxKindWorkspaceRemove }

// IssueBranch creates the row's issue's branch, legion/<KEY>, on GitHub at the repository's default
// branch, where GitHub does not have it yet, before any role of the issue starts: GitHub can refuse
// the push that creates a branch of a large repository, where it takes a push that moves one. A
// start of the issue waits while the row is unfinished (outboxInOrder).
type IssueBranch struct {
	// Generation is the issue generation the branch is created for. A row of an earlier generation,
	// or of a tree that lingers, finishes without acting.
	Generation uint64 `json:"generation"`
	// From is where a next change's branch starts: the base the merge it starts from merged into
	// and the head that was merged (Issue.NextChangeStart, the newest merge of the run it left in
	// the issue's own repository). It is nil for every generation that is no next change, and for a
	// next change whose run merged nothing in the issue's own repository, whose branch is made at
	// the default branch as before. A next change whose start merge knows neither carries a From
	// that names neither, which starts at the recorded default branch and moves no branch GitHub
	// has (the daemon's startBranchAtBase).
	// A release before the field refuses a row that carries it (DisallowUnknownFields), so the way
	// back of the done-by-checks migration deletes such rows.
	From *BranchFrom `json:"from,omitempty"`
}

// BranchFrom is where a next change's branch starts (IssueBranch.From): Base, the branch the merge
// it starts from merged into, and MergedHead, the final head that was merged
// (Issue.NextChangeStart). A field that merge does not know is empty, and stays so: no reader
// invents it.
type BranchFrom struct {
	Base       string `json:"base,omitempty"`
	MergedHead string `json:"mergedHead,omitempty"`
}

// IssueBranchOf builds an issue's branch row: the row of the issue's generation, with From set
// from the merge its next change starts from (Issue.NextChangeStart) where that generation is a
// next change (Issue.NextChange is the generation) and such a merge stands, and nil for any other
// generation. It never reads the merge snapshot (Issue.Merge), which can be a linked merge of
// another repository. The engine builds the row of every first phase here (workflow's
// gateOpened), and admission builds its two rows here too: the row of the root a promotion opens a
// tree for (admit's promoteHolds, LineQueuedRoot) and the row of each member past admitted that a
// re-admitted tree's first run brings back (admit's startMidPhaseMembers). Either can stand on a
// next change: a root on the next change a request started waits in the line as a queued root
// until that promotion (QueuedRoot, ran), and a member keeps its own generation. Such a change
// queues two rows with the same From, the promotion's before its first phase's for a root, the
// first phase's before the return's for a member, and the later row finds the branch where the
// earlier one left it (the daemon's startBranchAtBase): at the base, which it leaves as it stands,
// or left as someone's work, which the earlier row already told the owning architect of.
func IssueBranchOf(issue Issue) IssueBranch {
	row := IssueBranch{Generation: issue.Generation}
	if issue.NextChange != 0 && issue.NextChange == issue.Generation && issue.NextChangeStart.Merged() {
		row.From = &BranchFrom{Base: issue.NextChangeStart.Base, MergedHead: issue.NextChangeStart.Head}
	}
	return row
}

func (IssueBranch) OutboxKind() OutboxKind { return OutboxKindIssueBranch }

// TaskBranch makes on GitHub the branch of a task of the plan of the row's issue
// (PlanTask.BranchOf, Postgres.AssignTaskBranch) from the work of the tasks it needs: at the
// repository's default branch for a task with no needs, at the head of its one need, and, for a
// task with several, on its join branch (claim.JoinBranchSuffix) at its first need with a merge of
// each other need, the task's branch then standing at the join branch's head. It ends with the
// fact intake.TaskJoined, which names the needs whose merge conflicted and whether the join branch
// merged into the task's branch, and which the workflow writes on the task as it ends the wait of
// the task's step for this join (StepWaitJoin). The workflow queues one for each start of a task
// that does not take the issue's own branch, and of a task on the issue's own branch that has
// needs, whose work IssueBranch's branch at the default branch lacks (workflow's Engine.start); a
// task on the issue's own branch with no needs queues none, since IssueBranch makes that branch,
// so the one task of a plan of one queues none. No start of the issue waits for a row of this
// kind, as one waits for IssueBranch (outboxInOrder): the step of its task waits for the join
// itself, so a branch GitHub keeps refusing holds back that task's step alone.
type TaskBranch struct {
	// Generation is the issue generation of the task's plan. A row that serves no task that starts,
	// one of an earlier generation among them, finishes without acting.
	Generation uint64 `json:"generation"`
	// Task is the id of the task, as the plan's rows name it.
	Task string `json:"task"`
	// Attempt is the attempt of the join the row makes (PlanTask.JoinAttempt, which each write of
	// the task's wait for a join makes one more than the last): the row acts only for the task's
	// current attempt, and the end of the join it applies names it, so the row and the end of a
	// join that a stop and a later start of the task replaced start nothing. 0 is a row a release
	// before the attempts queued, which serves no attempt and finishes without acting.
	Attempt int `json:"attempt"`
	// ReadAttestations only compares the task's head with its attested inputs. It neither
	// moves a ref nor starts a step, and retries outside the fact lock until coverage exists.
	ReadAttestations    bool  `json:"readAttestations,omitempty"`
	AttestationPosition int   `json:"attestationPosition,omitempty"`
	AttestationEntry    int64 `json:"attestationEntry,omitempty"`
	// Heads is the full commit id each need's branch stood at when the row first read it, by
	// branch, kept on the row under its lease before its first merge (store.CheckpointTaskBranch):
	// each merge of a need sends that commit as its head. Under task attestations a need's head is
	// the commit the plan records, kept by itself once the join branch's head is kept beside it.
	// Under the join branch's name it holds the commit the join branch stood at once the needs were
	// merged into it, kept before the join branch's merge into the task's branch, which sends that
	// commit while the needs the row joins are the ones kept beside it. GitHub's merge API takes no
	// idempotency key, so a retry after an answer that was lost merges what the first attempt
	// merged, never a commit pushed to a need or the join branch since. Nil until the row's first
	// run reads them, and again once a newer row of the task is queued (supersedeTaskBranchHeads),
	// so the row then joins the needs as they stand.
	// A release before this field refuses a row that carries it (DisallowUnknownFields), so a
	// rollback past this field first takes it off every row:
	// update outbox set payload = payload - 'heads' where kind = 'task_branch'.
	Heads map[string]string `json:"heads,omitempty"`
}

func (TaskBranch) OutboxKind() OutboxKind { return OutboxKindTaskBranch }

// CheckWakeDue is the one row that can start a production check's next look beside the check's
// own bound (CheckBound): the wake the checking agent named for itself on a pending report
// (ProductionCheck.WakeAt), or the retry of a look nobody reported. It is enqueued at the end of a
// look and consumed when it fires. Two writes queue another while it waits, each in the
// transaction that moves the check's wake: workflow's checkWakeDue, for an issue back in the
// workflow, which finishes the row it came from, and a failure of the checking role's claim
// between looks, which names the next look later (workflow's failedBetweenLooks) and leaves the
// row before it standing. Nothing else starts a look: no boot, no build and no deploy event reads
// production any more. A message can resume the checking session without starting a look.
//
// Look is the look the check stood at when the wake was named, so a row left over from an earlier
// look starts nothing. OpenedAt identifies the check, since each merge's check counts
// its looks from one. A zero opening can identify only the newest check at generation zero.
// WakeAt is when the row was queued to run (ProductionCheck.WakeAt, at the microsecond).
// A wake the check no longer records starts nothing, such as one a failure between looks
// moved. A zero wake, from a release before the field, is not fenced by time. Reason names
// the cause in the task and log: an agent's requested wake or a retry of a silent look.
type CheckWakeDue struct {
	Look     int       `json:"look"`
	OpenedAt time.Time `json:"openedAt,omitzero"`
	WakeAt   time.Time `json:"wakeAt,omitzero"`
	Reason   string    `json:"reason"`
	// RecheckHold tests whether the role can start before opening another look. It has
	// no WakeAt because it does not reserve a look. The rollback removes these rows.
	RecheckHold bool `json:"recheckHold,omitempty"`
}

func (CheckWakeDue) OutboxKind() OutboxKind { return OutboxKindCheckWake }

// CheckLook is a look's bound: due at the look's wake plus the look bound, it ends look Look of
// the issue's production check as a pending report would, when the look is still open then.
// OpenedAt identifies the check whose look ends. A look bound from one merge must not end a
// look of another check just because its number matches. A zero opening can identify only
// the newest check at generation zero.
type CheckLook struct {
	Look     int       `json:"look"`
	OpenedAt time.Time `json:"openedAt,omitzero"`
}

func (CheckLook) OutboxKind() OutboxKind { return OutboxKindCheckLook }

// CheckBound is the whole check's bound, due at its bound_at: it starts the check's last look, or
// defers while a look is open.
type CheckBound struct {
	// OpenedAt identifies the check whose whole-check bound is due. A zero opening from the
	// release before reads as the issue's newest check.
	OpenedAt time.Time `json:"openedAt,omitzero"`
}

func (CheckBound) OutboxKind() OutboxKind { return OutboxKindCheckBound }

// RetroBound is the bound of the retro Legion runs after the issue's close, due at the run's
// row's bound_at (RunRetro.BoundAt, RetroAfterCloseBound after the retro's start): it ends the
// retro as stopped, with no rating, when it is still open at that run. Generation is the run the
// retro is of, so a row left over from an earlier run of the issue ends nothing, and a row that
// names no run (0) is refused. It runs on the lifecycle lane, and a project's pause does not hold
// it: it ends a retro and starts no turn. The release before it refuses the kind, and the way
// back of migration 20261126164240_run_retros deletes such rows.
type RetroBound struct {
	Generation uint64 `json:"generation"`
}

func (RetroBound) OutboxKind() OutboxKind { return OutboxKindRetroBound }
