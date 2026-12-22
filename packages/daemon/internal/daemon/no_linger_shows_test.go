package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestShowNoLingerARootsDoneClosesItsTreeAtOnce proves that a root's done queues the close of
// every member in that fact. Delaying the close by 72 hours leaves a future close row instead
// of member cleanup and leaves the child's claims unretired on the next outbox pass.
func TestShowNoLingerARootsDoneClosesItsTreeAtOnce(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	startNoLingerChild(rig)
	root := closeNoLingerRoot(rig)
	doneAt := time.Now()

	// Read the on-disk kind and generation field so this check also runs on the base schema.
	rows, err := rig.pool.Query(rig.ctx, `select issue, kind, coalesce(payload->>'role', ''),
		coalesce(payload->>'tree', ''), coalesce((payload->>'linger')::bigint, 0), next_at
		from outbox where issue = any($1) and (kind in ('linger_close', 'workspace_remove')
		or (kind = 'supervise' and payload->>'op' = 'tree_close'))`, []string{doorRoot, doorChild})
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	closes := map[string]map[claim.Role]bool{doorRoot: {}, doorChild: {}}
	removals := map[string]int{}
	for rows.Next() {
		var issue, kind, tree string
		var role claim.Role
		var generation uint64
		var due time.Time
		if err := rows.Scan(&issue, &kind, &role, &tree, &generation, &due); err != nil {
			t.Fatal(err)
		}
		if due.After(doneAt) {
			t.Fatalf("%s of %s is due at %s, after the root's done at %s", kind, issue, due, doneAt)
		}
		if kind == "linger_close" {
			continue
		}
		if tree != doorRoot || generation != root.Generation {
			t.Fatalf("%s of %s names tree %q and root generation %d, want %s at %d", kind, issue, tree, generation, doorRoot, root.Generation)
		}
		if kind == "workspace_remove" {
			removals[issue]++
		} else {
			closes[issue][role] = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !closes[doorRoot][claim.RoleArchitect] || !closes[doorRoot][claim.RoleImplementer] ||
		!closes[doorChild][claim.RoleArchitect] || !closes[doorChild][claim.RolePlanner] ||
		removals[doorRoot] != 1 || removals[doorChild] != 1 {
		t.Fatalf("the root's done queued stops %v and workspace removals %v, want a close for each live claim and one removal per issue", closes, removals)
	}

	runNoLingerOutboxOnce(rig)
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		held, found, err := rig.sup.deps.Store.ReadClaim(rig.ctx, mustClaimToken(t, doorChild, role))
		if err != nil || !found || held.State != supervise.StateRetired {
			t.Fatalf("the child's %s claim after one outbox pass = %s (found %t, error %v), want retired", role, held.State, found, err)
		}
	}

	var phaseColumns, lingerColumns int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) filter (where column_name = 'phase'),
		count(*) filter (where column_name = 'linger_until') from information_schema.columns
		where table_schema = current_schema() and table_name = 'issues'`).Scan(&phaseColumns, &lingerColumns); err != nil {
		t.Fatal(err)
	}
	if phaseColumns != 1 || lingerColumns != 0 {
		t.Fatalf("the issues table has %d phase columns and %d linger_until columns, want one phase column and no linger_until", phaseColumns, lingerColumns)
	}
}

// TestShowNoPromotionAChildUnderAClosedRootStaysAChild proves that closing a tree leaves its
// unfinished child in that tree, without a status write to Dispatch. Restoring the handover at
// the old deadline makes the tree assertion fail when the outbox runs 73 hours after done.
func TestShowNoPromotionAChildUnderAClosedRootStaysAChild(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	before := startNoLingerChild(rig)
	written := len(rig.dispatch.statuses)
	closeNoLingerRoot(rig)
	drainAt := time.Now().Add(73 * time.Hour)
	rig.drain()
	rig.runner.now = func() time.Time { return drainAt }
	for range 4 {
		runNoLingerOutboxOnce(rig)
	}

	got := readIssue(t, rig.pool, doorChild)
	if got == nil || got.Tree != doorRoot || claim.IsTreeRoot(got.Key, got.Tree) || got.HandedOverFrom != "" {
		t.Fatalf("the child's record 73 hours after its root's done = %+v, want a member of %s's tree with no handover", got, doorRoot)
	}
	if got.Parent == nil || *got.Parent != doorRoot || got.Generation != before.Generation || got.Phase != before.Phase {
		t.Fatalf("the child 73 hours after its root's done = parent %v, generation %d, phase %s; want parent %s, generation %d, phase %s",
			got.Parent, got.Generation, got.Phase, doorRoot, before.Generation, before.Phase)
	}
	if after := rig.dispatch.statuses[written:]; len(after) != 0 {
		t.Fatalf("the daemon wrote statuses %v to Dispatch after the root's done, want none", after)
	}
}

func startNoLingerChild(rig *childArchitectRig) record.Issue {
	t := rig.t
	t.Helper()
	// The child has already had one run, so a close fenced by its generation rather than the
	// root's cannot pass the cleanup check by coincidence.
	rig.put(rig.member(doorChild, doorRoot, phase.Done, record.DoneStatus, "V"))
	confirmOutboxNeverMerged(t, rig.pool, doorChild)
	rig.written("release", childAt("todo", 2), smoke)
	rig.drain()
	child := readIssue(t, rig.pool, doorChild)
	if child == nil || child.Tree != doorRoot || child.Phase != phase.Planning || child.Generation != 2 {
		t.Fatalf("the released child's record = %+v, want generation 2 in planning in %s's tree", child, doorRoot)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		if got := rig.machine(doorChild, role).Claim(); got.State == supervise.StateRetired {
			t.Fatalf("the released child's %s claim is already retired", role)
		}
	}
	return *child
}

func closeNoLingerRoot(rig *childArchitectRig) record.Issue {
	t := rig.t
	t.Helper()
	// A child's first phase marks its parent's run started. This close has no retro still owed.
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.MarkRetroStarted(ctx, tx, doorRoot, 1, time.Now())
	}); err != nil {
		t.Fatalf("record the root's earlier retro: %v", err)
	}
	rig.apply("root-done", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed",
		Status: record.DoneStatus, PersonActor: "operator", HandedOver: true, Title: "root", Rank: "U"})
	root := readIssue(t, rig.pool, doorRoot)
	if root == nil || record.InWorkflow(*root) || root.Status != record.DoneStatus {
		t.Fatalf("the root after done = %+v, want it out of the workflow at done", root)
	}
	return *root
}

func runNoLingerOutboxOnce(rig *childArchitectRig) {
	rig.t.Helper()
	if err := rig.runner.RunOnce(rig.ctx); err != nil {
		rig.t.Fatalf("run the outbox at %s: %v", rig.runner.now(), err)
	}
	for _, m := range rig.sup.supervised() {
		m.Wait()
	}
}

// TestARequestOnAClosedChildUnderAReopenedRootStartsItsNextChangeAsAChild proves that one
// Dispatch request reopens both a direct parent and, when present, its parent, without running
// either ancestor's completed work. Reopening only the child leaves the ancestors done in
// Dispatch and fails the status reads. Removing tree reopening keeps the child at done in its
// old generation; restoring orphan admission fails the child's Tree assertion.
func TestARequestOnAClosedChildUnderAReopenedRootStartsItsNextChangeAsAChild(t *testing.T) {
	t.Parallel()
	t.Run("one ancestor", func(t *testing.T) {
		t.Parallel()
		showNoLingerReopen(t, false)
	})
	t.Run("two ancestors", func(t *testing.T) {
		t.Parallel()
		showNoLingerReopen(t, true)
	})
}

func showNoLingerReopen(t *testing.T, nested bool) {
	t.Helper()
	r, _ := newParentStatusRig(t, make(chan time.Time), &replayClock{})
	root := r.key
	pool, ctx := r.st.Pool(), t.Context()
	recordOutboxWrites(t, pool)
	r.walkToMerging(doneByChecksPull, stepRecordsHead)
	merged := r.mergeOf(root, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitCloseRead(root, "the root's merge", merged, namesMerge(doneByChecksCheck, doneByChecksMergeCommit))
	r.awaitIssue(root, "the root's merge", inVerifying)

	parent, ancestors := root, []string{root}
	const middleCheck = "c-gearbox-after-merge"
	if nested {
		parent = mergeNoLingerMember(r, root, root, doneByChecksIssueSpec{
			title:        "Calibrate the gearbox",
			verification: strings.Replace(doneByChecksVerification, doneByChecksCheck, middleCheck, 1),
			number:       doneByChecksGearsPull,
			head:         doneByChecksGearsHead,
		}, middleCheck, doneByChecksGearsMerge)
		if middle := r.issueRow(parent); middle.Tree != root || middle.Parent == nil || *middle.Parent != root {
			t.Fatalf("the middle issue before filing its child = %+v, want a member directly under %s", middle, root)
		}
		ancestors = append(ancestors, parent)
	}
	child := mergeNoLingerMember(r, root, parent, doneByChecksIssueSpec{title: nextChangeWriteChildTitle, verification: nextChangeWriteVerification,
		number: nextChangeWriteChildPull, head: nextChangeWriteChildHead}, nextChangeWriteCheck, nextChangeWriteChildMerge)
	closesOnPassOf(r, nextChangeWriteCheck, nextChangeWriteChildMerge)
	if nested {
		r.on(parent)
		closesOnPassOf(r, middleCheck, nextChangeWriteChildMerge)
	}
	r.on(root)
	closesOnPassOf(r, doneByChecksCheck, nextChangeWriteChildMerge)
	awaitParentStatusRows(r)
	r.awaitApplied("the root's done", root, func(event doneByChecksEvent) bool { return treeStatusChange(event) == record.DoneStatus })

	// The base still has a 72-hour close row. Let it finish setup too, so the comparison
	// reaches orphan admission instead of failing because the root's cleanup has not run.
	if _, err := pool.Exec(ctx, `update outbox set next_at = now() where issue = $1 and kind = 'linger_close'
		and attempts = 0 and lease_token = '' and not (payload ? 'retrosEnded') and next_at > now()
		and next_at <= $2`, root, time.Now().Add(73*time.Hour)); err != nil {
		t.Fatalf("bring the old close deadline due: %v", err)
	}
	var closedEpoch uint64
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the closed root's tree cleanup to confirm", func() bool {
		var confirmed bool
		if err := pool.QueryRow(ctx, `select epoch, cleanup_confirmed_at is not null from tree_lifecycles
			where project = $1 and tree = $2`, r.project, root).Scan(&closedEpoch, &confirmed); err != nil {
			t.Fatalf("read the closed tree of %s: %v", root, err)
		}
		return confirmed
	})
	r.restartWith(func() {
		r.dispatch.stop()
		r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
		r.dispatch.start()
	})

	childBefore := r.issueRow(child)
	if childBefore.Phase != phase.Done || childBefore.Tree != root || childBefore.Parent == nil || *childBefore.Parent != parent {
		t.Fatalf("before the request, child = %+v; want done under %s in %s's tree", childBefore, parent, root)
	}
	before := make([]record.Issue, 0, len(ancestors))
	for _, key := range ancestors {
		issue := r.issueRow(key)
		if issue.Phase != phase.Done || issue.Tree != root {
			t.Fatalf("before the request, ancestor = %+v; want done in %s's tree", issue, root)
		}
		before = append(before, issue)
	}
	recordNoLingerPhaseChanges(t, r)
	var mark int64
	if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from outbox_written`).Scan(&mark); err != nil {
		t.Fatal(err)
	}

	requestSeq := requestNoLingerChild(t, r, child, ancestors)
	for _, key := range append([]string{child}, ancestors...) {
		r.awaitApplied("the Dispatch reopen", key, func(event doneByChecksEvent) bool { return event.Seq == requestSeq[key] })
	}
	next := childBefore.Generation + 1
	r.awaitIssue(child, "its next generation", func(issue api.Issue) error {
		if issue.Tree != root {
			t.Fatalf("%s after its request is in tree %s, want %s's tree", child, issue.Tree, root)
		}
		if issue.Generation != next {
			return fmt.Errorf("generation %d in phase %s, want generation %d", issue.Generation, issue.Phase, next)
		}
		return nil
	})
	r.waitStands(child, next, phase.Planning)
	got := r.issueRow(child)
	if got.Tree != root || claim.IsTreeRoot(got.Key, got.Tree) || got.HandedOverFrom != "" ||
		got.Parent == nil || *got.Parent != parent || got.NextChange != next || got.NextChanges != childBefore.NextChanges+1 {
		t.Fatalf("the child after its request = %+v, want its next change %d in %s's tree without a handover", got, next, root)
	}
	var wentThroughAdmitted bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from no_linger_phase_changes
		where issue = $1 and generation = $2 and tree = $3 and phase = 'admitted')`, child, next, root).Scan(&wentThroughAdmitted); err != nil || !wentThroughAdmitted {
		t.Fatalf("%s at generation %d entered admitted in %s's tree = %t (error %v), want true before planning", child, next, root, wentThroughAdmitted, err)
	}
	var epoch uint64
	var open bool
	if err := pool.QueryRow(ctx, `select epoch, authority = 'workflow' and not cleanup_started from tree_lifecycles
		where project = $1 and tree = $2`, r.project, root).Scan(&epoch, &open); err != nil || !open || epoch != closedEpoch+1 {
		t.Fatalf("the lifecycle of %s after the request = epoch %d, open %t (error %v), want epoch %d open", root, epoch, open, err, closedEpoch+1)
	}
	for _, prior := range before {
		got := r.issueRow(prior.Key)
		if got.Phase != phase.Done || got.Tree != root || got.Generation != prior.Generation || got.TreeRun() != prior.TreeRun() {
			t.Fatalf("%s after reopening = %s in tree %s, generation %d, tree run %d; want done in %s, generation %d, tree run %d",
				got.Key, got.Phase, got.Tree, got.Generation, got.TreeRun(), root, prior.Generation, prior.TreeRun())
		}
		var original, restarted int
		if err := pool.QueryRow(ctx, `select count(*) filter (where id <= $1), count(*) filter (where id > $1)
			from outbox_written where issue = $2 and kind = 'supervise' and payload->>'op' = 'start'`,
			mark, prior.Key).Scan(&original, &restarted); err != nil {
			t.Fatalf("read the recorded starts of %s: %v", prior.Key, err)
		}
		if original == 0 || restarted != 0 {
			t.Fatalf("%s queued %d starts before the child's request and %d after, want original starts and no new architect or phase start",
				prior.Key, original, restarted)
		}
	}
}

// Leave the member verifying with its retro completed so it can take a child before it closes.
func mergeNoLingerMember(r *doneByChecksRig, root, parent string, spec doneByChecksIssueSpec, check, commit string) string {
	t := r.t
	t.Helper()
	r.on(parent)
	member := r.childFiled(spec)
	r.on(root)
	r.stepOf(member, claim.RolePlanner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	r.stepOf(member, claim.RoleImplementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: spec.head}, phase.Testing)
	r.stepOf(member, claim.RoleTester, "test", testCompletion(spec.head), r.testedInto(member))
	r.reviewOf(member, spec.number, spec.head, phase.Accepting)
	r.signOff(member)
	r.stepOf(member, claim.RoleImplementer, "", r.retroAt(spec.head), phase.Merging)
	r.workerOf(member, claim.RoleMerger)
	r.on(member)
	merged, status, body := r.mergeAndComplete(spec.number, commit)
	if status != http.StatusOK {
		t.Fatalf("complete %s's merge: %d %s", member, status, body)
	}
	r.awaitCloseRead(member, "its merge", merged, namesMerge(check, commit))
	r.awaitIssue(member, "its merge", inVerifying)
	return member
}

// Admission and planning can occur in one daemon transaction; polling the final phase cannot
// establish that the issue passed through admitted.
func recordNoLingerPhaseChanges(t *testing.T, r *doneByChecksRig) {
	t.Helper()
	if _, err := r.st.Pool().Exec(t.Context(), `
		create table no_linger_phase_changes (issue text, generation bigint, tree text, phase text);
		create function record_no_linger_phase() returns trigger language plpgsql as $$
		begin
			insert into no_linger_phase_changes values (new.key, new.generation, new.tree, new.phase);
			return null;
		end $$;
		create trigger record_no_linger_phase after update of phase on issues
		for each row when (new.phase is distinct from old.phase) execute function record_no_linger_phase();`); err != nil {
		t.Fatalf("record the child's phase changes: %v", err)
	}
}

func requestNoLingerChild(t *testing.T, r *doneByChecksRig, child string, ancestors []string) map[string]int64 {
	t.Helper()
	keys := append([]string{child}, ancestors...)
	seqs := make(map[string]int64, len(keys))
	for _, key := range keys {
		var closed struct {
			createdIssue
			Status string `json:"status"`
		}
		r.person(http.MethodGet, "/api/v1/issues/"+key, nil, http.StatusOK, &closed)
		if closed.Status != record.DoneStatus {
			t.Fatalf("Dispatch shows %s as %q before the request, want done", key, closed.Status)
		}
		seqs[key] = closed.LastSeq
	}
	ctx := t.Context()
	db, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch database: %v", err)
	}
	defer db.Close(context.Background())
	// Publication updates the event rows after commit, so their current row versions cannot
	// identify the transaction that wrote them.
	if _, err := db.Exec(ctx, `
		create table no_linger_event_transactions (event_id bigint primary key, transaction_id text);
		create function record_no_linger_event_transaction() returns trigger language plpgsql as $$
		begin
			insert into no_linger_event_transactions values (new.id, pg_current_xact_id()::text);
			return null;
		end $$;
		create trigger record_no_linger_event_transaction after insert on events
		for each row when (new.type = 'issue.updated') execute function record_no_linger_event_transaction();`); err != nil {
		t.Fatalf("record the scratch Dispatch event transactions: %v", err)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, http.StatusOK, nil)
	var requestTx string
	for _, key := range keys {
		want := "in_progress"
		if key == child {
			want = "todo"
		}
		var seq int64
		var transaction string
		if err := db.QueryRow(ctx, `select e.seq, x.transaction_id from events e
			join no_linger_event_transactions x on x.event_id = e.id
			where e.issue_key = $1 and e.seq > $2 and e.type = 'issue.updated'
			and e.payload->>'status' = $3 and e.payload->'changed' ? 'status'
			order by e.seq limit 1`, key, seqs[key], want).Scan(&seq, &transaction); err != nil {
			t.Fatalf("read Dispatch's move of %s to %s: %v", key, want, err)
		}
		if key == child {
			requestTx = transaction
		} else if transaction != requestTx {
			t.Fatalf("Dispatch moved %s in transaction %s, not in the child's request transaction %s", key, transaction, requestTx)
		}
		seqs[key] = seq
	}
	return seqs
}
