package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store/noticelog"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type builtSQL string

var idleWaitingKinds = []string{"supervise", "notice", "phase_ended", "hook_prompt", "cap_prompt", "update_ask", "merge_queue_read",
	"merge_queue_removal", "conflict_confirm", "merge_forward", "pull_request_link_read", "pull_request_branch_read", "agent_message"}

var idleWaitingRow = builtSQL(`kind = any($2) and not (kind = 'supervise' and coalesce(payload->>'news', '') = 'true')
	and not (` + slotWaitingStart + `)
	and not (` + heldMessageForNoClaimThisPodAnswers + `) and not ` + pods.StartWaitsForPodSQL("outbox"))

const slotWaitingStart = `kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'needsSlot', '') = 'true'
	and not exists (select 1 from slots where slots.issue = outbox.issue)`

const heldMessageForNoClaimThisPodAnswers = `kind in ('hook_prompt', 'cap_prompt', 'phase_ended') and not exists (select 1 from claims c
	where c.issue = outbox.issue and c.project = lower(split_part(outbox.issue, '-', 1))
		and c.token = coalesce(outbox.payload->>'claim',
			'legion-' || c.project || '-' || lower(outbox.issue) || '-' || (outbox.payload->>'role'))
		and (c.state not in ('suspended', 'failed', 'retired') or (c.state = 'suspended' and c.suspended_by = 'released')))`

var retroHoldsPod = builtSQL(`(exists (select 1 from run_retros rr where rr.opened_at is not null and rr.ended_at is null and rr.issue = i.key)
	or (i.key = i.tree and ` + pods.RetroWakeHoldsSQL("i.key", "now()") + `))`)

const checkHoldsPod = `exists (select 1 from production_checks pc where pc.issue = i.key and pc.closed_at is null)`

// StandsForUnstartedClaim is whether issue still asks a claim no start has run against to stand,
// read in tx with the issue's row and its root's locked for share. A start that has just stored a
// claim of issue asks it in a transaction of its own: a leave or a linger reads the issue's claims
// after it writes the issue's or the root's row, in its own READ COMMITTED transaction, so this read
// waits for one that wrote its row and has not committed, and one that writes its row after this
// read reads the claims after the stored claim committed. The issue and its root are both the
// workflow's to run and neither lingers (pods.InWorkflowNotLingering), with a retro after a close
// left out: a workflow claim of an issue a retro holds is retired, since the retro's own start, not
// a workflow start, runs after the close. An open production check keeps the issue standing, so no
// unstarted claim of it — the checking role's and every other's — is retired by another start. An
// issue the record no longer holds
// does not stand. outOfWorkflow is the workflow's rule for a status that takes an issue out of it
// (record.OutOfWorkflow), which the store does not restate.
func StandsForUnstartedClaim(ctx context.Context, tx pgx.Tx, issue string, outOfWorkflow func(status string) bool) (bool, error) {
	var issuePhase, status, rootPhase, rootStatus string
	var lingering, rootLingering, openCheck bool
	err := tx.QueryRow(ctx, `select i.phase, i.status, i.linger_until is not null,
		root.phase, root.status, root.linger_until is not null,
		exists (select 1 from production_checks pc where pc.issue = i.key and pc.closed_at is null)
		from issues i join issues root on root.key = i.tree where i.key = $1 for share of i, root`, issue).Scan(
		&issuePhase, &status, &lingering, &rootPhase, &rootStatus, &rootLingering, &openCheck)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether %s stands for a claim no start has run against: %w", issue, err)
	}
	if openCheck {
		return true, nil
	}
	return pods.InWorkflowNotLingering(
		pods.Standing{Phase: phase.Phase(issuePhase), Status: status, Lingers: lingering},
		pods.Standing{Phase: phase.Phase(rootPhase), Status: rootStatus, Lingers: rootLingering},
		outOfWorkflow), nil
}

// IdleReleaseRow is one outbox row a release writes, encoded by its caller (record.NewOutboxRow),
// in the order the issue's lifecycle lane runs them: the check of the workspace for unpushed
// work, then one role stop per live claim, then the teardown. The store writes them rather than
// record's Enqueue because the boundary row's id must be read back under the same transaction.
//
// Boundary marks the one row whose id is the release's boundary: the stop of the first role
// process of the pod, which is what every later decision about this release reads
// (IssueRelease). The check before it is not the boundary — it stops nothing, so a delivery
// queued while it runs still cancels the whole release.
type IdleReleaseRow struct {
	Kind     string
	Payload  []byte
	Boundary bool
}

// IdleReleaseMark is what a decision to release writes: the rows above and the role whose shim
// the workspace is read through, which is also the role told when the read finds unpushed work.
// Rows empty means the pod is not released, and nothing is written.
//
// SuspendsNoRole is the release of a pod no role can use (workflow.UnownedPodRelease), whose
// every claim is already failed, retired or suspended: it suspends no role, so it names no role,
// and queues the teardown, behind the workspace check its pod's launcher reads where the release
// deletes the disk (record.IssueWorkspaceCheck.Launcher). The mark records which of the two rules
// wrote it (issue_releases.kind), because what a release did is what its teardown and its
// cancel must read: a release that suspended nothing has nothing to resume and no roles to
// record. A mark that suspends a role names it, and one that suspends none leaves Role empty.
type IdleReleaseMark struct {
	Generation     uint64
	Role           claim.Role
	SuspendsNoRole bool
	Close          bool
	Rows           []IdleReleaseRow
}

// IdleReleaseDecide is what ReleaseIdleIssue hands the view it reads to: a rule's decision as the
// rows it writes (IdleReleaseMark), none where the rule writes nothing. It is an alias, so a caller
// that names it and one that spells the func type out name one type.
type IdleReleaseDecide = func(pods.IdleView) (IdleReleaseMark, error)

const (
	releaseKindIdle    = "idle"
	releaseKindUnowned = "unowned"
)

// IdlePods is every issue of project whose pod has a live claim — one neither failed, retired nor
// already suspended — in key order: the issues the idle tick decides. An issue whose claims are
// all stopped has no role to read the workspace through and no claim to suspend, so there is nothing for a
// release to do with it. It reads the project's live claims through claims_live, planned as
// LiveClaims plans (storetext.LiveRead): under PostgreSQL's own random_page_cost, on a table whose
// pg_class still counts the pages it had before autovacuum fell behind while its heap grew a
// hundred times over, the planner read every page of claims each minute instead
// (TestIdlePodsAndStepAgentClaimsOnATableOfProductionsShape).
func (s *Store) IdlePods(ctx context.Context, project string) ([]string, error) {
	what := "list the pods of " + project
	var issues []string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		var err error
		issues, err = storetext.LiveRead(ctx, tx, func() ([]string, error) {
			rows, err := tx.Query(ctx, `select distinct issue from claims
			where project = $1 and not retired and state not in ('failed', 'suspended') and issue <> '' order by issue`, project)
			if err != nil {
				return nil, err
			}
			return issueKeys(rows)
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return issues, nil
}

func issueKeys(rows pgx.Rows) ([]string, error) {
	defer rows.Close()
	var issues []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return issues, nil
}

// UnownedPods is every issue of project whose pod no role can use, in key order: one that holds
// at least one claim, holds no claim whose state is outside ('failed', 'retired', 'suspended')
// — no live claim, that is — and whose own row and whose tree root's row both still stand in
// the workflow, or whose pod an open production check or a retro after a close holds.
// The pod gate reads those pods as the workflow's to release too. This is the candidate list
// (workflow.UnownedPodRelease), beside IdlePods, which answers the other half: the pods a live
// claim still holds. Such a pod holds its reservation (2 CPU and 8 GiB at the defaults) with no
// role that can take a turn in it, which is what the rule releases.
//
// The project is spelled two ways, and the two are not the same string, so this read takes
// both. project is the issue record's own project (issues.project, the Dispatch project key
// the records carry, "LEGION"), and claimProject is the claim token's spelling the claims
// table holds (claims.project, "legion"), which is what IdlePods and ReleaseIdleIssue read.
// The caller has both already (daemon.releaseUnownedPods: w.dispatchProject and w.projectID).
// The claims this read asks about are this project's, as they are in every other claim read of
// this file and of the cancel's (IdlePods, readIdleView, release_cancel.go's stillReleasedClaims),
// and the predicate costs nothing: the subqueries scan the same rows either way.
//
// outOfWorkflow is the workflow's list of statuses that take an issue out of it
// (record.OutOfWorkflowStatuses), which the store does not restate: the gate every other path
// reads is a Go predicate (pods.InWorkflowNotLingering) and a select cannot call one, so the
// rule arrives as a list and the filter is this statement's three conditions per row — the
// status outside that list, the phase short of done, and no linger — or a pod still used by
// an open production check or eligible retro.
//
// Those three conditions are what the filter is for, since the claim states alone would answer
// every issue of the deployment whose roles ever stopped. Every candidate costs one read-only
// snapshot of ReleaseIdleIssue, and a candidate whose decision writes rows also one transaction
// under the project barrier held exclusive (TransactScoped, treelock) — the same barrier the
// intake takes for
// every fact. The reading behind the filter: on one deployment, 1,136 issues held claims while 5
// stood in the workflow under a live tree.
//
// The production-check part is driven by open checks and reaches each issue by key.
// It adds no index of its own, and the answer is read once a minute. It lists only an issue
// whose open check the gate counts: one in verifying, or one out of the workflow by its phase or
// its status (pods.InWorkflowNotLingering). An issue running again with an earlier run's check
// still open is the live part's while its tree runs, and no candidate under a linger: the root's
// close that began the linger suspended it, since a member that runs again is never spared
// (workflow's beginLinger). The statement is the union
// of three parts, so that each keeps the index that serves it. The partial index issues_live
// (migrations/0062_live_issue_reads.up.sql) serves the issue rows of the live part: its
// i.phase <> 'done' implies that index's predicate, which an `or` of the retro predicate in the
// same filter would no longer imply. The retro part is driven by the rows of run_retros that hold
// a retro after a close, each reaching its issue, and its tree's root, by key, and each candidate
// is held to retroHoldsPod, the gate's own predicate. An ended retro's row stays, so the part reads
// every retro after a close the table holds, one for each closed run that owed one, where an open
// one stands a day at most; the predicate's read of a tree's retros has no index for the ended
// ones and reads that table. Each of the two subqueries over claims (unownedClaims) probes
// claims_issue, on (issue, project), for its candidate issue, and IdlePods reads the live claims
// through claims_live.
func (s *Store) UnownedPods(ctx context.Context, project, claimProject string, outOfWorkflow []string) ([]string, error) {
	what := "list the pods of " + project + " no claim owns"
	var issues []string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select i.key from issues i join issues root on root.key = i.tree
			where i.project = $1
			and i.status <> all($2) and i.phase <> 'done' and i.linger_until is null
			and root.status <> all($2) and root.phase <> 'done' and root.linger_until is null
			and `+unownedClaims+`
			union
			select i.key from run_retros rr
			join issues i on i.key = rr.issue or (i.key = rr.tree and i.tree = rr.tree)
			join issues root on root.key = i.tree
			where rr.opened_at is not null and i.project = $1
			and `+string(retroHoldsPod)+`
			and `+unownedClaims+`
			union
			select i.key from production_checks pc join issues i on i.key = pc.issue
			where pc.closed_at is null and i.project = $1
			and (i.phase in ('verifying', 'done') or i.status = any($2))
			and `+unownedClaims+`
			order by key`, project, outOfWorkflow, claimProject)
		if err != nil {
			return err
		}
		issues, err = issueKeys(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return issues, nil
}

const unownedClaims = `exists (select 1 from claims c where c.issue = i.key and c.project = $3)
	and not exists (select 1 from claims c where c.issue = i.key and c.project = $3
		and c.state not in ('failed', 'retired', 'suspended'))`

// LeftPods is every child issue of project that has left the workflow while its tree runs on —
// its phase done and its status one outOfWorkflow names, under a tree root that is in the
// workflow and does not linger — and whose claims have all stopped, in key order: the candidates
// of the close of such a pod (workflow.LeftPodClose), beside IdlePods and UnownedPods, which
// answer the pods with a live claim and the pods of issues still in the workflow. Its arguments
// are UnownedPods's, spelled as that method says.
//
// Such an issue's own departure was its one close, and nothing of its running tree closes it
// again, so a pod of it that still stands — one an operator's resume, task or retry, or the
// controller's fresh session, built again after that close and whose roles have stopped since —
// is a pod no other rule takes. Nearly every issue this answers has no pod at all, because its
// close deleted it; the caller asks the runtime before it opens a transaction for one. Two pods
// are none of these. One is a pod a retro after the close holds (retroHoldsPod): its retro's agent
// works in it, the idle release takes it as an issue's in the workflow, and the retro's end stops
// it. The other is a pod of an issue whose production check is still open (checkHoldsPod): the
// idle rules decide it (workflow.IdleRelease), and the close of the issue's last open check stops
// it. That eligibility is the pod's alone: of the issue's claims, a wake reaches only the check's
// own worker between looks (workflow.CheckWakeOf).
func (s *Store) LeftPods(ctx context.Context, project, claimProject string, outOfWorkflow []string) ([]string, error) {
	what := "list the pods of " + project + " whose issue left the workflow under a running tree"
	var issues []string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select i.key from issues i join issues root on root.key = i.tree
			where i.project = $1 and i.key <> i.tree
			and i.phase = 'done' and i.status = any($2) and i.linger_until is null
			and root.status <> all($2) and root.phase <> 'done' and root.linger_until is null
			and exists (select 1 from claims c where c.issue = i.key and c.project = $3)
			and not exists (select 1 from claims c where c.issue = i.key and c.project = $3
				and c.state not in ('failed', 'retired', 'suspended'))
			and not `+string(retroHoldsPod)+`
			and not (`+checkHoldsPod+`)
			order by i.key`, project, outOfWorkflow, claimProject)
		if err != nil {
			return err
		}
		issues, err = issueKeys(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return issues, nil
}

var errReleaseInOpenTransaction = errors.New("an idle release opens its own transactions, and is refused inside an open one")

// ReleaseIdleIssue is the release of an idle pod, the idle tick's one entry for the idle release,
// the unowned release and the left-pod close: it reads issue's idle view in one read-only,
// repeatable-read snapshot that takes no advisory lock, and hands it to decide. Where that
// decision writes no rows by the rules below, it answers false and takes neither a write
// transaction nor the project barrier: nearly every tick finds a pod that is working, or one whose
// idle period has not passed, and such a candidate writes nothing. A snapshot that says "keep" is
// not read again: a change after it is acted on at the next tick.
//
// Where the first decision writes rows, it opens one write transaction under the project barrier
// held exclusive (TransactScoped), reads the view again, so it sees each commit before the barrier
// (a pause included), and hands that view to decide a second time. The second decision is the one
// that counts: its rows are written, and none where it writes none (ReleaseIdleIssueTx's body).
// Where it wrote, marked, when not nil, runs inside that transaction, on its context, where the
// caller registers its commit hooks (OnCommit) and makes its own writes. decide runs once or twice,
// so each closure sets every value it reports on each call.
//
// It refuses a context that carries an open transaction (CommitScoped): no caller wraps it.
func (s *Store) ReleaseIdleIssue(ctx context.Context, project, issue string, decide IdleReleaseDecide, marked func(ctx context.Context) error) (bool, error) {
	if project == "" || issue == "" {
		return false, errors.New("an idle release needs its project and its issue")
	}
	if pg.CommitScoped(ctx) {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, errReleaseInOpenTransaction)
	}
	records := s.idleRecordsOf()
	var view pods.IdleView
	if err := TransactWith(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = readIdleView(ctx, tx, project, issue, records)
		return err
	}); err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	mark, err := decide(view)
	if err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	writes, err := idleMarkWrites(issue, view, mark)
	if err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	if !writes {
		return false, nil
	}
	var wrote bool
	if err := TransactScoped(ctx, s.pool, "release an idle pod", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if wrote, err = releaseIdleIssueTx(ctx, tx, project, issue, records, decide); err != nil || !wrote || marked == nil {
			return err
		}
		return marked(ctx)
	}); err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	return wrote, nil
}

func idleMarkWrites(issue string, view pods.IdleView, mark IdleReleaseMark) (bool, error) {
	if len(mark.Rows) == 0 {
		return false, nil
	}
	if !mark.Close && mark.Role == "" && !mark.SuspendsNoRole {
		return false, fmt.Errorf("the release of %s names no role and is not a release that suspends none", issue)
	}
	return !view.Releasing && !view.Paused, nil
}

// ReleaseIdleIssueTx is the release's write inside tx, the caller's transaction: the workspace
// check's (internal/daemon's checkLeftPodWorkspace), which takes the lock itself, clears a decline
// before its decision and finishes its leased row whatever the decision is, so it keeps one locked
// write transaction.
//
// It takes the project barrier, reads issue's idle view under it and hands it to decide, and
// when decide answers rows it writes them and the release's mark together, so the view the
// decision rests on and the mark that records it are one atomic act. It is the close's write too,
// for the pod of an issue the workflow has taken out (IdleReleaseMark.Close): the rows that close
// writes rest on the same view, and nothing else.
//
// The mark records the ids the rows were given: first_row and last_row are the release's own
// first and last, which is how a row of this release is told from a row of one that is over
// (IssueReleaseStop, IssueRelease), and boundary_row is the row the mark names its boundary —
// the stop of the first role process of the pod — which is where a delivery that reached the
// pod after the mark, while every role still ran, cancels the release. Once a stop has recorded
// its role's claim as `released`, a wake of that role no longer cancels the release: the release
// runs to its end, and the role comes back in the new pod (releaseOvertaken).
//
// It answers whether it wrote the decision's rows: a release's with its mark, or a close's
// (IdleReleaseMark.Close), which carries none. decide answering no rows writes nothing. A project
// release no boot has ended refuses either (refuseWhileProjectReleasing).
//
// A project that is paused is marked no release and written no close, whatever decide answers:
// the pause starts no release (#4115's project pause). decide is still handed the
// view, which carries the pause (pods.IdleView.Paused), so its caller can record what kept the
// pod. The view is read under the project barrier, which the pause's transaction takes too,
// so a pause and a mark commit one after the other.
//
// A mark that names no role and does not say it suspends none is refused before anything is
// written, as a fault of the rule that decided it rather than of the database: the check of the
// workspace is read through the role the mark names, so a release without one and without the
// second rule's kind is a release nobody can carry out.
func (s *Store) ReleaseIdleIssueTx(ctx context.Context, tx pgx.Tx, project, issue string, decide IdleReleaseDecide) (bool, error) {
	if project == "" || issue == "" {
		return false, errors.New("an idle release needs its project and its issue")
	}
	marked, err := releaseIdleIssueTx(ctx, tx, project, issue, s.idleRecordsOf(), decide)
	if err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	return marked, nil
}

func releaseIdleIssueTx(ctx context.Context, tx pgx.Tx, project, issue string, records IdleRecords, decide IdleReleaseDecide) (bool, error) {
	if err := treelock.Ensure(ctx, tx); err != nil {
		return false, err
	}
	if err := refuseWhileProjectReleasing(ctx, tx, project); err != nil {
		return false, err
	}
	view, err := readIdleView(ctx, tx, project, issue, records)
	if err != nil {
		return false, err
	}
	mark, err := decide(view)
	if err != nil {
		return false, err
	}
	writes, err := idleMarkWrites(issue, view, mark)
	if err != nil || !writes {
		return false, err
	}
	if mark.Close {
		for _, row := range mark.Rows {
			if _, err := insertOutboxRow(ctx, tx, project, issue, row); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	var first, boundary, last int64
	for _, row := range mark.Rows {
		id, err := insertOutboxRow(ctx, tx, project, issue, row)
		if err != nil {
			return false, err
		}
		if first == 0 {
			first = id
		}
		last = id
		if row.Boundary {
			boundary = id
		}
	}
	if boundary == 0 {
		return false, fmt.Errorf("the release of %s named no boundary row", issue)
	}
	var started int64
	for _, c := range view.Claims {
		started = max(started, c.LastStartRow)
	}
	var turned *time.Time
	if newest := view.NewestTurnStart(); !newest.IsZero() {
		turned = &newest
	}
	var wake int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from pod_resumes where project = $1 and issue = $2`,
		project, issue).Scan(&wake); err != nil {
		return false, fmt.Errorf("read the newest wake of %s: %w", issue, err)
	}
	kind, role := releaseKindIdle, string(mark.Role)
	if mark.SuspendsNoRole {
		kind, role = releaseKindUnowned, ""
	}
	if _, err := tx.Exec(ctx, `insert into issue_releases
			(project, issue, generation, first_row, boundary_row, last_row, started_row, wake_row, role, kind, marked_at, turn_start, teardown)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now(), $11, $12)`,
		project, issue, int64(mark.Generation), first, boundary, last, started, wake, role, kind, turned,
		string(TeardownNotReached)); err != nil {
		return false, fmt.Errorf("mark the release of %s: %w", issue, err)
	}
	if !mark.SuspendsNoRole {
		if err := CloseOpenResumes(ctx, tx, project, issue); err != nil {
			return false, err
		}
	}
	return true, nil
}

func insertOutboxRow(ctx context.Context, tx pgx.Tx, project, issue string, row IdleReleaseRow) (int64, error) {
	if !claim.KeyOfProject(project, issue) {
		return 0, fmt.Errorf("queue the %s row of %s for project %s: %w", row.Kind, issue, project, claim.ErrKeyOfAnotherProject)
	}
	var id int64
	if err := tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ($1, $2, $3, 0, now(), '', '') returning id`, row.Kind, issue, string(row.Payload)).Scan(&id); err != nil {
		return 0, fmt.Errorf("queue the %s row of %s: %w", row.Kind, issue, err)
	}
	noticelog.Queued(ctx, id, row.Kind, issue, row.Payload)
	return id, nil
}

// IdleReleaseDecline is what the workspace check found when it declines a release, or the close of
// a left pod (DeclineIssueRelease, DeclineLeftPodClose). At is the moment of the check, by the
// caller's clock, which the rules compare a later turn's start with (pods.IdleDecline.Stands).
// Role is the role the workspace was read through, and Reason is one of pods.DeclineUnpushedWork,
// pods.DeclineWorkspaceUnread and pods.DeclineWorkspaceNoReader. Head, Commits and Changed are
// what the read found: the working-copy commit, how many commits under its counted roots no branch
// or tag on origin holds, and whether the working copy holds a change; a read that failed found
// none of them. PodUID is the pod the read was made in, "" where the runtime
// could not say. Claim is the recipient of a role's workspace message, if any. Message tells that
// claim that the release waits for its push. A nil Message sends nothing.
//
// Kept is the decline of a pod in which no role process runs, whose launcher made the read (R6 of
// #5285): the release of a pod no claim owns or the close of a left pod with no live
// claim. Its Role is the issue's architect and its Message the architect's workspace-kept notice,
// which recordDecline queues once for each pod, whether the read found work or failed.
//
// NoReader is the record of a read of a pod that no path can read (runtime.ErrNoWorkspaceReader),
// set exactly where Reason is pods.DeclineWorkspaceNoReader: the act, the evidence and the two
// notices that tell the architect and the controller, which recordNoReader writes with the
// observation once for each pod. Such a decline names its pod, found no work of its own, and
// carries no Message: its notices belong to the observation, not to the decline row. The row keeps
// the work an earlier read of the same pod found (recordDecline).
type IdleReleaseDecline struct {
	At       time.Time
	Role     claim.Role
	Claim    claim.Token
	Reason   string
	Head     string
	Commits  int
	Changed  bool
	PodUID   string
	Message  *IdleReleaseRow
	Kept     bool
	NoReader *WorkspaceNoReader
}

func (d IdleReleaseDecline) check(issue string) error {
	if d.At.IsZero() || d.Role == "" || (d.Reason != pods.DeclineUnpushedWork && d.Reason != pods.DeclineWorkspaceUnread &&
		d.Reason != pods.DeclineWorkspaceNoReader) || d.Commits < 0 {
		return fmt.Errorf("the decline of %s's release needs its moment, its role and a reason the idle rule reads (%q)", issue, d.Reason)
	}
	if noReader := d.Reason == pods.DeclineWorkspaceNoReader; noReader != (d.NoReader != nil) {
		return fmt.Errorf("the decline of %s's release carries the record of a pod no path can read exactly where its reason is %s (%q)",
			issue, pods.DeclineWorkspaceNoReader, d.Reason)
	}
	if d.NoReader == nil {
		return nil
	}
	if d.PodUID == "" || d.Message != nil || d.Head != "" || d.Commits != 0 || d.Changed {
		return fmt.Errorf("the decline of %s's pod that no path can read names its pod, found no work and carries no message of its own", issue)
	}
	return d.NoReader.check(issue)
}

// DeclineLeftPodClose records the decline of a left pod's close, whose workspace check found work
// that origin does not hold, could not read the workspace, or found no path of the pod that can
// read it (internal/daemon's checkLeftPodWorkspace), under the project barrier as every writer of
// the issue's lifecycle takes it. That close marked no release, so there is nothing to cancel: the
// check queued no stop, and the pod stays with its roles as they are. It answers whether the
// decline's message was queued, or for a pod no path can read whether the observation's two
// notices were (recordDecline). It joins the caller's transaction where one is open.
func (s *Store) DeclineLeftPodClose(ctx context.Context, project, issue string, decline IdleReleaseDecline) (bool, error) {
	return s.declinePodDelete(ctx, project, issue, decline, "decline the close of")
}

// DeclinePodReplacement records an update round's keep of issue's pod, whose read of the workspace
// before the round's replacement found work that origin does not hold, could not be made, or found
// no path of the pod that can make it, in a round that does not break the pod (internal/daemon's
// keepPodForRound), or over the read of every head of a pod a stop of a project's pause covers;
// and a launch's keep of such a pod over the same read (internal/daemon's recordPauseStopKept).
// It records this as a release's decline is recorded (recordDecline), under the project barrier:
// the pod (PodUID), the work, the moment, and the role told. The idle rule reads the same row as its
// own decline (pods.IdleDecline). It answers whether the decline's message, or the observation's
// two notices, were queued.
func (s *Store) DeclinePodReplacement(ctx context.Context, project, issue string, decline IdleReleaseDecline) (bool, error) {
	return s.declinePodDelete(ctx, project, issue, decline, "record the keep of")
}

func (s *Store) declinePodDelete(ctx context.Context, project, issue string, decline IdleReleaseDecline, what string) (bool, error) {
	if project == "" || issue == "" {
		return false, errors.New("the decline of a pod's delete needs its project and its issue")
	}
	if err := decline.check(issue); err != nil {
		return false, err
	}
	var told bool
	err := TransactScoped(ctx, s.pool, "decline pod delete", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) (err error) {
		told, err = recordDecline(ctx, tx, project, issue, decline)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("%s %s's pod: %w", what, issue, err)
	}
	return told, nil
}

var podKeepSQL = builtSQL(`select i.phase, coalesce(i.held_from, ''), ` + pods.RunningColumn("i.key", "i.generation") + `
		from issues i where i.key = $1 and lower(i.project) = $2`)

// PodKeepOf reads what an update round's keep of issue's pod reads (internal/daemon's
// keepPodForRound): where the issue stands (pods.StepStanding), whose steps that take work
// (workflow.OpenStepsOf, of record.IssueStanding) name the role the keep tells where it runs in
// the pod, and no phase where the store holds no such issue.
func (s *Store) PodKeepOf(ctx context.Context, project, issue string) (pods.StepStanding, error) {
	var keep pods.StepStanding
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var issuePhase, heldFrom string
		var running []byte
		err := tx.QueryRow(ctx, string(podKeepSQL), issue, project).Scan(&issuePhase, &heldFrom, &running)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		keep.Phase, keep.HeldFrom = phase.Phase(issuePhase), phase.Phase(heldFrom)
		keep.Running, keep.Planned, err = pods.DecodeRunning(ctx, running)
		return err
	})
	if err != nil {
		return pods.StepStanding{}, fmt.Errorf("read the kept pod of %s: %w", issue, err)
	}
	return keep, nil
}

// IdleDeclineOf is the decline of issue's pod the store holds (idle_release_declines): the idle
// release's own, or an update round's keep of the pod (DeclinePodReplacement), which is the same
// row, and the zero pods.IdleDecline where none stands. It is the read of an update round that
// only a start waiting on the pod would open, which a decline that stands by the idle rule
// (pods.IdleDecline.Stands) and was checked since the wait began (pods.IdleDecline.CheckedSince)
// holds back.
func (s *Store) IdleDeclineOf(ctx context.Context, project, issue string) (pods.IdleDecline, error) {
	var declined pods.IdleDecline
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		declined, err = readIdleDecline(ctx, tx, project, issue)
		return err
	})
	if err != nil {
		return pods.IdleDecline{}, fmt.Errorf("read the declined release of %s: %w", issue, err)
	}
	return declined, nil
}

func readIdleDecline(ctx context.Context, tx pgx.Tx, project, issue string) (pods.IdleDecline, error) {
	var declined pods.IdleDecline
	var confirmation, confirmedRow *int64
	var confirmedTurn *time.Time
	err := tx.QueryRow(ctx, `select d.declined_at, d.checked_at, d.reason, d.started_row, d.pod_uid, d.commits > 0 or d.changed,
		`+declineControllerTold+`, dc.id, dc.started_row, dc.turn_start
		from idle_release_declines d `+declineConfirmation+`
		where d.project = $1 and d.issue = $2`, project, issue).Scan(&declined.At,
		&declined.CheckedAt, &declined.Reason, &declined.StartedRow, &declined.PodUID, &declined.Work,
		&declined.ControllerTold, &confirmation, &confirmedRow, &confirmedTurn)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pods.IdleDecline{}, err
	}
	declined.Confirmation = confirmationOfDecline(declined.PodUID, confirmation, confirmedRow, confirmedTurn)
	return declined, nil
}

const declineControllerTold = `d.role = '` + string(claim.RoleController) + `' and d.told_pod is not null
	and (d.told_pod = '' or d.pod_uid = '' or d.told_pod = d.pod_uid)`

const declineConfirmation = `left join lateral (select c.id, c.started_row, c.turn_start
		from workspace_release_confirmations c
		where c.project = d.project and c.issue = d.issue and c.pod_uid = d.pod_uid
		order by c.id desc limit 1) dc on true`

func confirmationOfDecline(pod string, id, startedRow *int64, turnStart *time.Time) pods.ReleaseConfirmation {
	if id == nil || startedRow == nil {
		return pods.ReleaseConfirmation{}
	}
	return pods.ReleaseConfirmation{ID: *id, PodUID: pod, StartedRow: *startedRow, TurnStart: orZero(turnStart)}
}

// LeftPodTurned is whether a claim of issue went on working after turnStart, the newest turn start
// of the pass that queued a left pod's close check (record.IssueWorkspaceCheck's TurnStart): it
// started a turn since, or is in a turn now, starting, or of a launch not yet known, by the one
// condition a release's mark is overtaken on (claimWorkedSince). A read that such a turn ran beside
// is no word of the disk: the turn can have pushed the work the read found, or made more, so
// internal/daemon's checkLeftPodWorkspace records no decline from it (the Legion reviewer's point
// 2 on R6 of #5285). It joins the caller's transaction, under the project
// barrier the caller holds.
func (s *Store) LeftPodTurned(ctx context.Context, project, issue string, turnStart time.Time) (bool, error) {
	var turned bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, string(leftPodTurnedQuery), project, issue, turnStart).Scan(&turned)
	})
	if err != nil {
		return false, fmt.Errorf("read whether a claim of %s turned since its close was queued: %w", issue, err)
	}
	return turned, nil
}

var leftPodTurnedQuery = builtSQL(`select exists (select 1 from claims where project = $1 and issue = $2
	and ` + claimWorkedSince(`$3`) + `)`)

func recordDecline(ctx context.Context, tx pgx.Tx, project, issue string, decline IdleReleaseDecline) (bool, error) {
	var named claim.Token
	if decline.Claim != "" {
		var err error
		if named, err = decline.Claim.NamedForRole(project, issue, decline.Role); err != nil {
			return false, err
		}
	}
	const startedRow = `(select coalesce(max(last_start_row), 0) from claims where project = $1 and issue = $2)`
	var told bool
	if decline.Kept {
		err := tx.QueryRow(ctx, `select told_pod is not null and (told_pod = $3 or told_pod = '' or $3 = '')
			and case when $4 then role = $5 and told_reason is not distinct from $6 else role <> $5 end
			from idle_release_declines where project = $1 and issue = $2 for update`,
			project, issue, decline.PodUID, decline.Role == claim.RoleController, string(claim.RoleController),
			decline.Reason).Scan(&told)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("read the decline of %s's release: %w", issue, err)
		}
	}
	unread := decline.Reason == pods.DeclineWorkspaceUnread
	noReader := decline.Reason == pods.DeclineWorkspaceNoReader
	var same bool
	if !unread && !noReader {
		err := tx.QueryRow(ctx, `select head = $3 and commits = $4 and changed = $5 and (role = $6 and claim = $7
			or $8 and pod_uid = $9 and (role <> $11 or told_reason is not distinct from $10))
			from idle_release_declines where project = $1 and issue = $2 for update`,
			project, issue, decline.Head, decline.Commits, decline.Changed, string(decline.Role), string(named),
			decline.Kept && decline.Message == nil, decline.PodUID, decline.Reason, string(claim.RoleController)).Scan(&same)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("read the decline of %s's release: %w", issue, err)
		}
	}
	tells := decline.Message != nil && !told && (decline.Kept || (!unread && !same))
	switch {
	case noReader:
		const again = `idle_release_declines.reason = excluded.reason and idle_release_declines.pod_uid = excluded.pod_uid`
		if _, err := tx.Exec(ctx, `insert into idle_release_declines
			(project, issue, declined_at, checked_at, role, reason, started_row, pod_uid, claim)
			values ($1, $2, $3, $3, $4, $5, `+startedRow+`, $6, $7)
			on conflict (project, issue) do update set
				declined_at = case when `+again+` then idle_release_declines.declined_at else excluded.declined_at end,
				checked_at = `+latestDeclineCheck+`,
				claim = case when idle_release_declines.role = excluded.role then idle_release_declines.claim else excluded.claim end,
				role = excluded.role, reason = excluded.reason, `+keptWork+`,
				started_row = excluded.started_row, pod_uid = excluded.pod_uid`,
			project, issue, decline.At, string(decline.Role), decline.Reason, decline.PodUID, string(named)); err != nil {
			return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
		}
	case unread:
		if _, err := tx.Exec(ctx, `insert into idle_release_declines
			(project, issue, declined_at, checked_at, role, reason, started_row, pod_uid)
			values ($1, $2, $3, $3, $4, $5, `+startedRow+`, $6)
			on conflict (project, issue) do update set reason = excluded.reason,
				checked_at = greatest(idle_release_declines.declined_at, `+latestDeclineCheck+`), `+keptWork+`,
				started_row = excluded.started_row, pod_uid = excluded.pod_uid`,
			project, issue, decline.At, string(decline.Role), decline.Reason, decline.PodUID); err != nil {
			return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
		}
		if tells {
			if _, err := tx.Exec(ctx, `update idle_release_declines set role = $3, declined_at = $4, claim = $5
				where project = $1 and issue = $2`, project, issue, string(decline.Role), decline.At, string(named)); err != nil {
				return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
			}
		}
	case same:
		if _, err := tx.Exec(ctx, `update idle_release_declines set checked_at = greatest(checked_at, $3),
			reason = $4, started_row = `+startedRow+`, pod_uid = $5 where project = $1 and issue = $2`,
			project, issue, decline.At, decline.Reason, decline.PodUID); err != nil {
			return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
		}
	default:
		if _, err := tx.Exec(ctx, `insert into idle_release_declines
			(project, issue, declined_at, checked_at, role, reason, head, commits, changed, started_row, pod_uid, claim)
			values ($1, $2, $3, $3, $4, $5, $6, $7, $8, `+startedRow+`, $9, $10)
			on conflict (project, issue) do update set declined_at = excluded.declined_at,
				checked_at = `+latestDeclineCheck+`, role = excluded.role, reason = excluded.reason,
				head = excluded.head, commits = excluded.commits, changed = excluded.changed,
				started_row = excluded.started_row, pod_uid = excluded.pod_uid, claim = excluded.claim`,
			project, issue, decline.At, string(decline.Role), decline.Reason, decline.Head, decline.Commits, decline.Changed,
			decline.PodUID, string(named)); err != nil {
			return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
		}
	}
	if decline.Kept {
		if _, err := tx.Exec(ctx, `update idle_release_declines
			set told_pod = case when $3 then $4 when told_pod = '' and $4 <> '' then $4 else told_pod end,
				told_reason = case when $5 then $6 else told_reason end
			where project = $1 and issue = $2`, project, issue, tells, decline.PodUID,
			tells && decline.Role == claim.RoleController, decline.Reason); err != nil {
			return false, fmt.Errorf("record whom the decline of %s's release told: %w", issue, err)
		}
	}
	if noReader {
		return recordNoReader(ctx, tx, project, issue, decline)
	}
	if !tells {
		return false, nil
	}
	if _, err := insertOutboxRow(ctx, tx, project, issue, *decline.Message); err != nil {
		return false, err
	}
	return true, nil
}

const otherPod = `idle_release_declines.pod_uid <> '' and excluded.pod_uid <> ''
	and idle_release_declines.pod_uid <> excluded.pod_uid`

const latestDeclineCheck = `case when ` + otherPod + ` then excluded.checked_at
	else greatest(idle_release_declines.checked_at, excluded.checked_at) end`

const keptWork = `head = case when ` + otherPod + ` then '' else idle_release_declines.head end,
	commits = case when ` + otherPod + ` then 0 else idle_release_declines.commits end,
	changed = case when ` + otherPod + ` then false else idle_release_declines.changed end`

// DeclinedWork is the work the decline on record of an issue names (idle_release_declines): the
// working-copy commit of the last successful read (Head), how many commits it found that no
// branch or tag on origin holds (Commits), and whether the working copy held a change (Changed).
// The zero DeclinedWork names no work.
type DeclinedWork struct {
	Head    string
	Commits int
	Changed bool
}

// Holds is whether w names work that no branch or tag on origin holds.
func (w DeclinedWork) Holds() bool { return w.Commits > 0 || w.Changed }

// DeclinedWorkOf is the work the decline on record of issue names for pod, the pod a read that
// found no reader names (declinedWorkTx): the work that a later decline of pod that no path can
// read keeps (recordDecline), so that read's notices can name it. It reads in a read-only
// transaction of its own: its callers read it before the decline's own transaction, so a decline
// written or deleted between the two can make a notice name other work than the row then keeps.
// The store's refusal of a confirmation reads the row itself (ConfirmPodRelease, confirmationHolds).
func (s *Store) DeclinedWorkOf(ctx context.Context, project, issue, pod string) (DeclinedWork, error) {
	what := fmt.Sprintf("read the work the decline of %s's pod %s names", issue, pod)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (DeclinedWork, error) {
		work, err := declinedWorkTx(ctx, tx, project, issue, pod)
		if err != nil {
			return DeclinedWork{}, fmt.Errorf("%s: %w", what, err)
		}
		return work, nil
	})
}

func declinedWorkTx(ctx context.Context, tx pgx.Tx, project, issue, pod string) (DeclinedWork, error) {
	var work DeclinedWork
	err := tx.QueryRow(ctx, `select head, commits, changed from idle_release_declines
		where project = $1 and issue = $2 and (pod_uid = '' or $3 = '' or pod_uid = $3)`, project, issue, pod).
		Scan(&work.Head, &work.Commits, &work.Changed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return DeclinedWork{}, nil
	case err != nil:
		return DeclinedWork{}, err
	}
	return work, nil
}

// ForgetIdleDecline deletes the decline of issue's release, if one stands: the issue is done or
// its tree is closing, so no idle release of its pod is coming, or a workspace check has just read
// the workspace and found nothing that origin does not hold, so the work the decline named is gone
// and no rule may keep the pod for it. A decline the table does not hold is success, so a retried
// delete finishes.
//
// It takes no barrier of its own. A caller that joins it to a transaction that also writes the
// issue's lifecycle takes the project barrier (TransactScoped) first, before this
// delete, as every writer of the decline row does (recordDecline's callers): a delete of the row
// ahead of the barrier would hold the row while waiting for the barrier, and a writer that
// holds the barrier and writes the row would wait for it, a deadlock
// (checkLeftPodWorkspace in internal/daemon).
func (s *Store) ForgetIdleDecline(ctx context.Context, project, issue string) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from idle_release_declines where project = $1 and issue = $2`, project, issue)
		return err
	}); err != nil {
		return fmt.Errorf("forget the declined release of %s: %w", issue, err)
	}
	return nil
}

// ClearIssueRelease forgets the mark of issue's release once the release finished. A cancel
// forgets its mark in the transaction that queues its resumes (CancelIssueRelease). A mark
// already gone is success, so a retried finish finishes.
func (s *Store) ClearIssueRelease(ctx context.Context, project, issue string) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return deleteIssueRelease(ctx, tx, project, issue)
	}); err != nil {
		return fmt.Errorf("clear the release mark of %s: %w", issue, err)
	}
	return nil
}

// NoteReleaseTeardown notes on the mark of release, issue's release, whether an attempt of its
// teardown came to the runtime's first write (ReleaseTeardown). A mark that is gone, or that
// belongs to another release, takes nothing: that release is over, and its teardown reads it so.
func (s *Store) NoteReleaseTeardown(ctx context.Context, project, issue string, release int64, teardown ReleaseTeardown) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issue_releases set teardown = $4 where project = $1 and issue = $2 and id = $3`,
			project, issue, release, string(teardown))
		return err
	}); err != nil {
		return fmt.Errorf("note the teardown of the release of %s: %w", issue, err)
	}
	return nil
}

func deleteIssueRelease(ctx context.Context, tx pgx.Tx, project, issue string) error {
	_, err := tx.Exec(ctx, `delete from issue_releases where project = $1 and issue = $2`, project, issue)
	return err
}

// IdleRecords is the record's half of the idle view: through tx, the view's own transaction, it
// gives each of claims, the claims of issue's pod while issue stands where standing says (the
// issue's phase and its running steps, pods.IdleView's StepStanding), what the workflow's record
// holds of its role (pods.IdleClaim's RowEntry, RowCompleted, MergeForwardHeld and
// MergedInMerging), in a fixed number of statements per issue and never one per claim. Its one
// implementation is record.FillIdleClaims. The running steps name the worker a merge forward holds
// at step (record.MergeForwardHolds), which the phase alone cannot.
//
// The store reads none of it itself. The rules those four fields are written by are record's
// (record.PhaseRow.Completed, record.MergeForwardHolds, record.MergedInMerging), as are the reads
// of the phases rows and the pull request they are read from, and this package cannot import
// record: record's own tests import this package. So the daemon hands the reader in
// (ReadIdleRecordsWith), as it hands UnownedPods and CancelIssueRelease the workflow's rule for a
// status out of the workflow (record.OutOfWorkflow).
type IdleRecords func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error

// ReadIdleRecordsWith hands the idle view the record's half of it (IdleRecords): from this call
// on, each view ReleaseIdleIssue reads gives its claims what the record holds of their roles,
// which is what the reminder hold asks of a claim that works the open phase (record.PhaseOwed,
// workflow.IdleRelease). The daemon calls it where it wires the idle release (internal/daemon's
// attachIdleRelease). Until it is called the view reads none of it, as on a store a test builds
// by hand: every claim reads its role as having no phases row, no merge forward and no merged
// pull request.
func (s *Store) ReadIdleRecordsWith(read IdleRecords) {
	s.idleRecords.Store(&read)
}

func (s *Store) idleRecordsOf() IdleRecords {
	if read := s.idleRecords.Load(); read != nil {
		return *read
	}
	return nil
}

var idleIssueSQL = builtSQL(`with claims as materialized (
		select token, role from claims where issue = $1 and project = $2)
	select i.tree, i.phase, coalesce(i.held_from, ''), i.status, i.generation, i.linger_until,
		root.phase, root.status, root.tree_generation, root.linger_until,
		root.phase = 'awaiting_person', root.awaiting_answered_at is not null, ` + string(retroHoldsPod) + `, ` + checkHoldsPod + `, ` + pods.RunningColumn("i.key", "i.generation") + `
		from issues i join issues root on root.key = i.tree where i.key = $1 and lower(i.project) = $2`)

func readIdleView(ctx context.Context, tx pgx.Tx, project, issue string, records IdleRecords) (pods.IdleView, error) {
	view := pods.IdleView{Issue: issue, Project: project}
	var issueGeneration, rootGeneration int64
	var issuePhase, rootPhase, heldFrom string
	var running []byte
	err := tx.QueryRow(ctx, string(idleIssueSQL), issue, project).Scan(
		&view.Tree, &issuePhase, &heldFrom, &view.Status, &issueGeneration, &view.LingerUntil,
		&rootPhase, &view.Root.Status, &rootGeneration, &view.Root.LingerUntil,
		&view.Root.AwaitingPerson, &view.Root.Answered, &view.RetroHolds, &view.CheckOpen, &running)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return view, nil
	case err != nil:
		return pods.IdleView{}, fmt.Errorf("read %s for its idle view: %w", issue, err)
	}
	view.Found = true
	view.Phase, view.Root.Phase, view.HeldFrom = phase.Phase(issuePhase), phase.Phase(rootPhase), phase.Phase(heldFrom)
	if view.Running, view.Planned, err = pods.DecodeRunning(ctx, running); err != nil {
		return pods.IdleView{}, fmt.Errorf("read %s for its idle view: %w", issue, err)
	}
	view.Generation, view.Root.Generation = uint64(issueGeneration), uint64(rootGeneration)
	var served []supervise.Claim

	claims, err := tx.Query(ctx, `select c.token, c.role, c.state, c.plugin_contract,
		c.last_start_row, c.activity_at, c.activity_background, c.activity_kinds, c.activity_next_reminder_at,
		c.update_round, c.updated_at, c.locator is not null, c.suspended_by,
		greatest(d.delivered_at, d.confirmed_at), c.last_turn_start,
		c.serving_generation, c.served_entry, c.role_entries, c.update_signalled_at,
		d.delivery_id is not null, coalesce(d.delivery_id, ''), coalesce(d.phase, ''), coalesce(d.generation, 0), coalesce(d.entry, 0),
		d.delivered_at, d.confirmed_at, coalesce(d.prompted, false), coalesce(d.role, '')
		from claims c left join pending_task_deliveries d on d.claim_token = c.token
		where c.project = $1 and c.issue = $2 order by c.token`, project, issue)
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
	}
	defer claims.Close()
	for claims.Next() {
		var c pods.IdleClaim
		var of supervise.Claim
		var pending supervise.Delivery
		var servingGeneration, pendingGeneration int64
		var roleEntries []byte
		var pendingPhase, pendingRole string
		var hasPending bool
		var delivered, confirmed *time.Time
		var token, role, state, kinds, suspendedBy string
		var activityAt, reminder, lastTurn, lastTurnStart *time.Time
		if err := claims.Scan(&token, &role, &state, &c.PluginContract, &c.LastStartRow,
			&activityAt, &c.ActivityBackground, &kinds, &reminder, &c.UpdateRound, &c.UpdatedAt,
			&c.HasProcess, &suspendedBy, &lastTurn, &lastTurnStart,
			&servingGeneration, &of.ServedEntry, &roleEntries, &of.UpdateSignalledAt,
			&hasPending, &pending.ID, &pendingPhase, &pendingGeneration, &pending.Entry,
			&delivered, &confirmed, &pending.Prompted, &pendingRole); err != nil {
			return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
		}
		c.Token, c.Role, c.State = claim.Token(token), claim.Role(role), supervise.ClaimState(state)
		c.SuspendedBy = supervise.SuspendSource(suspendedBy)
		c.ActivityAt, c.ActivityNextReminderAt, c.LastTurnAt = orZero(activityAt), orZero(reminder), orZero(lastTurn)
		c.LastTurnStart = orZero(lastTurnStart)
		if kinds != "" {
			c.ActivityKinds = strings.Split(kinds, ",")
		}
		view.Claims = append(view.Claims, c)
		of.Token, of.Role, of.ServingGeneration, of.UpdateRound = c.Token, c.Role, uint64(servingGeneration), c.UpdateRound
		if of.RoleEntries, err = supervise.DecodeRoleEntries(roleEntries); err != nil {
			return pods.IdleView{}, fmt.Errorf("read the entries of claim %s for its idle view: %w", token, err)
		}
		if hasPending {
			pending.Phase, pending.Role, pending.Generation = phase.Phase(pendingPhase), claim.Role(pendingRole), uint64(pendingGeneration)
			pending.DeliveredAt, pending.ConfirmedAt = orZero(delivered), orZero(confirmed)
			of.Pending = &pending
		}
		served = append(served, of)
	}
	if err := claims.Err(); err != nil {
		return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
	}
	if records != nil {
		if err := records(ctx, tx, issue, view.Generation, view.StepStanding, view.Claims); err != nil {
			return pods.IdleView{}, fmt.Errorf("read the record of %s's roles for its idle view: %w", issue, err)
		}
	}
	for i := range view.Claims {
		at := view.Phase
		if view.Claims[i].WorkTask != "" {
			at = view.Claims[i].WorkPhase
		}
		view.Claims[i].ReadServing(served[i], view.Generation, at)
	}

	if err := tx.QueryRow(ctx, `select
		exists (select 1 from outbox where issue = $1 and `+string(idleWaitingRow)+`),
		exists (select 1 from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' in ('suspend', 'issue_close', 'tree_close', 'release')),
		exists (select 1 from outbox where issue = $1 and kind = 'issue_suspend'),
		exists (select 1 from production_checks where issue = $1 and closed_at is null and look_open),
		exists (select 1 from outbox where issue = $1 and kind = 'issue_bundle')`,
		issue, idleWaitingKinds).Scan(&view.Waiting, &view.RoleStopQueued,
		&view.IssueSuspendQueued, &view.CheckLookOpen, &view.WorkspaceCheckQueued); err != nil {
		return pods.IdleView{}, fmt.Errorf("read the queued rows of %s for its idle view: %w", issue, err)
	}
	waitingForPod, err := tx.Query(ctx, `select payload->>'role', coalesce(payload->>'claim', '') from outbox
		where issue = $1 and `+pods.StartWaitsForPodSQL("outbox")+` order by id`, issue)
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the starts of %s that wait for its pod: %w", issue, err)
	}
	starts, err := pgx.CollectRows(waitingForPod, func(row pgx.CollectableRow) (pods.PodWaitingStart, error) {
		var role, claimed string
		if err := row.Scan(&role, &claimed); err != nil {
			return pods.PodWaitingStart{}, err
		}
		_, slot, err := claim.ResolveSlot(project, issue, claim.Role(role), claim.Token(claimed))
		if err != nil {
			return pods.PodWaitingStart{}, err
		}
		return pods.PodWaitingStart{Role: claim.Role(role), Slot: slot}, nil
	})
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the starts of %s that wait for its pod: %w", issue, err)
	}
	for _, start := range starts {
		if !slices.Contains(view.WaitingStarts, start) {
			view.WaitingStarts = append(view.WaitingStarts, start)
		}
	}
	if err := tx.QueryRow(ctx, `select coalesce((select reason from pod_holds
		where project = $1 and issue = $2 and not ended order by id desc limit 1), '')`,
		project, issue).Scan(&view.HeldFor); err != nil {
		return pods.IdleView{}, fmt.Errorf("read the running hold streak of %s: %w", issue, err)
	}
	if err := tx.QueryRow(ctx, `select exists (select 1 from issue_releases where project = $1 and issue = $2)`,
		project, issue).Scan(&view.Releasing); err != nil {
		return pods.IdleView{}, fmt.Errorf("read whether %s is being released: %w", issue, err)
	}
	view.Declined, err = readIdleDecline(ctx, tx, project, issue)
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the declined release of %s: %w", issue, err)
	}
	var pauseRolesOnly []string
	if err := tx.QueryRow(ctx, `select
		exists (select 1 from project_pauses where project = upper($1) and lower(project) = $1 and ended_at is null),
		exists (select 1 from project_pause_pod_holds where project = upper($1) and lower(project) = $1 and issue = $2 and ended_at is null),
		`+unusedPausePod("$1", "$2")+`,
		case when `+pausePodNeededOnlyByRoles("$1", "$2")+`
			then `+pausePodRolesNeeded("$1", "$2")+` else '{}'::text[] end`,
		project, issue).Scan(&view.Paused, &view.PauseHeld, &view.PauseUnused, &pauseRolesOnly); err != nil {
		return pods.IdleView{}, fmt.Errorf("read whether a pause holds %s: %w", issue, err)
	}
	if view.PauseHeld && !view.PauseUnused && len(pauseRolesOnly) > 0 {
		view.PauseRolesOnly = claimRoles(pauseRolesOnly)
	}
	stops, err := issuePauseStopPodsTx(ctx, tx, project, issue)
	if err != nil {
		return pods.IdleView{}, err
	}
	view.PauseStops = stops
	holding, err := openPodHold(ctx, tx, project, issue)
	if err != nil {
		return pods.IdleView{}, err
	}
	view.Holding = holding
	return view, nil
}
