package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// releaseBeforeMigrations are this release's own migrations, the ones main, the release before the
// one that stores no tree, does not carry, as `comm` reads the up.sql files of this tree against
// those of main's tip (main 3602398c, whose newest is 20261205174728; this release's
// 20261206050310_gate_run stands above it). A store migrated with every migration but these is the
// store main leaves.
var releaseBeforeMigrations = []int{20261122154644, 20261122154645, 20261126035722, 20261129055642, 20261203194500, 20261203194600, migrations.GateRun}

// TestReleaseBeforeDoesNotTrackStatusOwners checks the pre-release schema, not
// just the migration list that constructs it.
func TestReleaseBeforeDoesNotTrackStatusOwners(t *testing.T) {
	t.Parallel()
	st, _ := storeWithholding(t, "before_status_owners", releaseBeforeMigrations...)
	var column bool
	if err := st.Pool().QueryRow(t.Context(), `select exists (
		select from information_schema.columns where table_schema = 'public' and table_name = 'issues' and column_name = 'status_owner'
	)`).Scan(&column); err != nil {
		t.Fatal(err)
	}
	if column {
		t.Fatal("the schema from before the release already records status owners")
	}
}

// oldestReleaseNewest is the newest migration that legion-v22.16.2, the oldest release a project's
// daemon runs before the upgrade, holds: 20261119003157_conflict_reads_and_merge_forward, the last
// up.sql that `git show legion-v22.16.2:packages/daemon/internal/store/migrations/` lists.
const oldestReleaseNewest = 20261119003157

// oldestReleaseLacksBelowItsNewest are the migrations dated below oldestReleaseNewest that
// legion-v22.16.2 does not hold, since each merged to main after that release: 20261112012123 and
// 20261112215432 (dispatch://INFRA-3136's issue_repository_correction and delivery_resume, of
// cybermonklabs/legion#3712), 20261114064234 and 20261114232555 (INFRA-4728's design-gate basis
// and awaiting_children), 20261115060739 (claim_suspended_by_controller), 20261115121838
// (drop_controller_wakes_for_nothing), 20261117034837 (issue_plans) and 20261118073048
// (dispatch://INFRA-3136's phase_entry_awaiting, of cybermonklabs/legion#3712). A forward merge
// of main can bring in a migration dated below that release's newest, since a migration keeps the
// date it was written under however late it merges, so at each such merge this list is checked
// against the up.sql files that `git show legion-v22.16.2:packages/daemon/internal/store/migrations/`
// lists.
var oldestReleaseLacksBelowItsNewest = []int{20261112012123, 20261112215432, 20261114064234, 20261114232555, 20261115060739,
	20261115121838, 20261117034837, 20261118073048}

// oldestReleaseMigrations are the migrations that legion-v22.16.2 does not carry: every embedded
// migration above its newest (oldestReleaseNewest), this release's own among them, and the ones
// dated below it that merged after it (oldestReleaseLacksBelowItsNewest). So a migration main adds
// later is withheld with no change here. A store migrated with every migration but these is the
// store that release leaves.
func oldestReleaseMigrations(t *testing.T) []int {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	withheld := slices.Clone(oldestReleaseLacksBelowItsNewest)
	for _, migration := range all {
		if migration.Version > oldestReleaseNewest {
			withheld = append(withheld, migration.Version)
		}
	}
	return withheld
}

// The members of the world the release before left (seedMembersBackWorld).
const (
	backRoot             = "CAPTURE-10" // a root back in Legion's work, which owes its members
	backReturned         = "CAPTURE-11" // a member of CAPTURE-10 in implementing, suspended by the daemon
	backWaiting          = "CAPTURE-12" // a member of CAPTURE-10 in implementing, suspended by the daemon, with an open child
	backOperator         = "CAPTURE-13" // a member of CAPTURE-10 whose implementer the operator suspended
	backReleased         = "CAPTURE-14" // a member of CAPTURE-10 whose implementer the idle release suspended
	backStopped          = "CAPTURE-15" // a member of CAPTURE-10 a person set to backlog
	backPersonHeld       = "CAPTURE-16" // a member of CAPTURE-10 whose Dispatch claim a person holds
	backHandedOver       = "CAPTURE-17" // a member of CAPTURE-20 with a hand-over in flight
	backAccepting        = "CAPTURE-18" // a member of CAPTURE-10 in accepting, suspended by the daemon
	backChild            = "CAPTURE-19" // an open Dispatch child of CAPTURE-12, which the daemon does not record
	backParked           = "CAPTURE-20" // a root a person set to backlog, whose tree lingers
	backTesting          = "CAPTURE-21" // a member of CAPTURE-20 in testing, suspended before the source existed
	backAcceptingWaiting = "CAPTURE-22" // a member of CAPTURE-10 in accepting, suspended by the daemon, with an open child
	backAcceptingChild   = "CAPTURE-29" // an open Dispatch child of CAPTURE-22, which the daemon does not record
	backClosed           = "CAPTURE-30" // a root a person set to backlog, whose tree's linger close ended
	backLingered         = "CAPTURE-31" // a member of CAPTURE-30 in implementing, its implementer retired by that close
	backStill            = "CAPTURE-35" // a root a person set to backlog, whose tree's lifecycle is open
	backRetired          = "CAPTURE-36" // a member of CAPTURE-35 in implementing, its implementer retired by a stop
	backClosing          = "CAPTURE-40" // a root a person set to backlog, whose tree's linger close was under way
	backClosingSuspended = "CAPTURE-41" // a member of CAPTURE-40 in implementing, suspended by the daemon, its close not yet run
	backClosingRetired   = "CAPTURE-42" // a member of CAPTURE-40 in implementing, its implementer retired by that close
)

// seedMembersBackWorld writes, on st, a store at the schema of a release before the one that
// stores no tree (storeWithholding with releaseBeforeMigrations or oldestReleaseMigrations), what
// that release leaves of the project CAPTURE when a root's departure has suspended its tree, and
// answers the listing the first boot on this release reads. Every member's phase worker holds its
// phases row at entry 3, or 2 for the tester, and its claim is suspended by the source the case
// names:
//
//   - CAPTURE-10, a root whose re-admission has started run 2 and that no promotion has opened, so
//     it owes its members: issues.members_owed where the store holds the column, and the state its
//     migration marks where it does not. CAPTURE-11 and CAPTURE-12 are suspended by the daemon,
//     CAPTURE-12 under CAPTURE-19, an open Dispatch child; CAPTURE-13 by the operator; CAPTURE-14
//     by the idle release; CAPTURE-15, which a person set to backlog, by the daemon; CAPTURE-16,
//     whose Dispatch claim a person holds, by the daemon; and CAPTURE-18 and CAPTURE-22, in
//     accepting, whose architect, the role of that phase, and implementer, a role that ran, are each
//     suspended by the daemon, CAPTURE-22 under CAPTURE-29, an open Dispatch child;
//   - CAPTURE-20, a root a person set to backlog, whose linger is ahead, with CAPTURE-21 in testing,
//     its tester's claim suspended before the source existed (unknown), and CAPTURE-17, suspended
//     by the daemon, which its linger's close handed over with a write that did not land;
//   - CAPTURE-30, a root a person set to backlog whose linger's close ended: its tree's cleanup,
//     under the workflow's authority, confirmed, with CAPTURE-31's implementer retired by that close;
//   - CAPTURE-35, a root a person set to backlog whose tree's lifecycle is open, with CAPTURE-36's
//     implementer retired by a stop, a claim retired for another reason than a linger's close;
//   - CAPTURE-40, a root a person set to backlog whose linger's close was under way when the
//     release before stopped: its tree's cleanup reserved under the workflow's authority and not
//     confirmed, with CAPTURE-41's implementer still suspended by the daemon, its own tree_close not
//     yet run, and CAPTURE-42's retired by that close.
func seedMembersBackWorld(t *testing.T, st *store.Store) *copyBoard {
	t.Helper()
	ctx := context.Background()
	pool := st.Pool()
	lingers := time.Now().Add(48 * time.Hour).UTC()
	type seeded struct {
		key, tree, status string
		at                phase.Phase
		generation        int
		role              claim.Role
		by                supervise.SuspendSource
		// state is the claim's state, suspended where it is "".
		state string
	}
	cases := []seeded{
		{key: backRoot, tree: backRoot, status: "todo", at: phase.Admitted, generation: 2},
		{key: backParked, tree: backParked, status: "backlog", at: phase.Done, generation: 1},
		{key: backReturned, tree: backRoot, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, by: supervise.SuspendedByDaemon},
		{key: backWaiting, tree: backRoot, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, by: supervise.SuspendedByDaemon},
		{key: backOperator, tree: backRoot, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, by: supervise.SuspendedByOperator},
		{key: backReleased, tree: backRoot, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, by: supervise.SuspendedByReleased},
		{key: backStopped, tree: backRoot, status: "backlog", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, by: supervise.SuspendedByDaemon},
		{key: backPersonHeld, tree: backRoot, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, by: supervise.SuspendedByDaemon},
		{key: backHandedOver, tree: backParked, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, by: supervise.SuspendedByDaemon},
		{key: backTesting, tree: backParked, status: "testing", at: phase.Testing, generation: 1, role: claim.RoleTester, by: supervise.SuspendedByUnknown},
		{key: backAccepting, tree: backRoot, status: "in_progress", at: phase.Accepting, generation: 1, role: claim.RoleArchitect, by: supervise.SuspendedByDaemon},
		{key: backAcceptingWaiting, tree: backRoot, status: "in_progress", at: phase.Accepting, generation: 1, role: claim.RoleArchitect, by: supervise.SuspendedByDaemon},
		{key: backClosed, tree: backClosed, status: "backlog", at: phase.Done, generation: 1},
		{key: backLingered, tree: backClosed, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, state: "retired"},
		{key: backStill, tree: backStill, status: "backlog", at: phase.Done, generation: 1},
		{key: backRetired, tree: backStill, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, state: "retired"},
		{key: backClosing, tree: backClosing, status: "backlog", at: phase.Done, generation: 1},
		{key: backClosingSuspended, tree: backClosing, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, by: supervise.SuspendedByDaemon},
		{key: backClosingRetired, tree: backClosing, status: "in_progress", at: phase.Implementing, generation: 1, role: claim.RoleImplementer, state: "retired"},
	}
	board := &copyBoard{}
	for _, c := range cases {
		var lingerUntil *time.Time
		if c.key == backParked {
			lingerUntil = &lingers
		}
		if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank,
			last_dispatch_seq, repo, default_branch, github_repo, linger_until)
			values ($1, $2, 'CAPTURE', $1, $3, $4, $5, $5, $1, 1, 'acme/widgets', 'main', 'acme/widgets', $6)`,
			c.key, c.tree, string(c.at), c.generation, c.status, lingerUntil); err != nil {
			t.Fatalf("record %s on the release before's schema: %v", c.key, err)
		}
		parent := ""
		if c.key != c.tree {
			parent = c.tree
		}
		summary := conversionSummary(c.key, c.status, 3, parent)
		if c.key == backRoot {
			summary = conversionSummary(c.key, c.status, 3, parent, "legion")
		}
		if c.key == backPersonHeld {
			summary["claim"] = map[string]any{"actor": map[string]any{"kind": "user", "id": "pat"}}
		}
		board.listing = append(board.listing, summary)
		if c.role == "" {
			continue
		}
		state := c.state
		if state == "" {
			state = "suspended"
		}
		seedConversionClaim(t, pool, c.key, c.role, c.tree, state, "")
		token, err := claim.NewToken("capture", c.key, c.role)
		if err != nil {
			t.Fatal(err)
		}
		entry := 3
		if c.role == claim.RoleTester {
			entry = 2
		}
		for _, statement := range []struct {
			sql  string
			args []any
		}{
			{`update claims set suspended_by = $2 where token = $1`, []any{string(token), string(c.by)}},
			{`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_raised_at)
				values ($1, $2, $3, '', 0, '', $4, now())`, []any{c.key, string(c.role), string(token), entry}},
		} {
			if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
				t.Fatalf("seed the %s of %s: %v", c.role, c.key, err)
			}
		}
	}
	for _, statement := range []string{
		`insert into dispatch_claims (key, claimed_by, claim_seq) values ('CAPTURE-16', 'user:pat', 1)`,
		`insert into handovers (issue, tree, linger_generation) values ('CAPTURE-17', 'CAPTURE-20', 1)`,
		`insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at)
			values ('capture', 'CAPTURE-30', 1, 'workflow', true, now()), ('capture', 'CAPTURE-35', 1, 'workflow', false, null),
				('capture', 'CAPTURE-40', 1, 'workflow', true, null)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed what the release before left: %v", err)
		}
	}
	// The implementer of each member in accepting ran before it and stands suspended with its tree.
	for _, key := range []string{backAccepting, backAcceptingWaiting} {
		seedConversionClaim(t, pool, key, claim.RoleImplementer, backRoot, "suspended", "")
		token, err := claim.NewToken("capture", key, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `update claims set suspended_by = $2 where token = $1`, string(token), string(supervise.SuspendedByDaemon)); err != nil {
			t.Fatalf("seed the implementer of %s: %v", key, err)
		}
	}
	var owedKept bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from information_schema.columns where table_name = 'issues'
		and column_name = 'members_owed')`).Scan(&owedKept); err != nil {
		t.Fatalf("read whether the schema holds issues.members_owed: %v", err)
	}
	if owedKept {
		if _, err := pool.Exec(ctx, `update issues set members_owed = true where key = $1`, backRoot); err != nil {
			t.Fatalf("mark %s as owing its members: %v", backRoot, err)
		}
	}
	board.listing = append(board.listing, conversionSummary(backChild, "todo", 3, backWaiting),
		conversionSummary(backAcceptingChild, "todo", 3, backAcceptingWaiting))
	// A person's todo left each unrecorded child todo, which the listing reads from its log, as it
	// reads the writer of any unrecorded todo child under a parent at work (childTransition).
	board.logs = map[string][]map[string]any{backChild: {boardStatusEvent(backChild, "todo", 3)},
		backAcceptingChild: {boardStatusEvent(backAcceptingChild, "todo", 3)}}
	return board
}

// listMembersBack is what `legion members-back` reads of CAPTURE on pool (ListMembersBack), in a
// read-only transaction, as the command reads it.
func listMembersBack(t *testing.T, pool *store.Pool) MembersBackListing {
	t.Helper()
	var listing MembersBackListing
	if err := store.TransactWith(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		listing, err = ListMembersBack(ctx, tx, "CAPTURE")
		return err
	}); err != nil {
		t.Fatalf("list the members the first boot brings back: %v", err)
	}
	return listing
}

// convertMembersBackWorld migrates st to this release and runs its first boot's conversion over
// board as the daemon boots, through its last step and before its first admission pass
// (bootConversionStoppedAt).
func convertMembersBackWorld(t *testing.T, st *store.Store, board *copyBoard) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate to this release: %v", err)
	}
	w := copyRuntime(t, st.Pool(), board, 3)
	w.projectID = "capture"
	if err := bootConversionStoppedAt(ctx, w, convertRecord); !errors.Is(err, errStoppedAfterStep) {
		t.Fatalf("the first boot's conversion ended with %v, want it to reach its last step", err)
	}
}

// memberRecord is the daemon's record of key on pool.
func memberRecord(t *testing.T, pool *store.Pool, key string) record.Issue {
	t.Helper()
	var issue *record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(ctx, tx, key)
		return err
	}); err != nil || issue == nil {
		t.Fatalf("read %s: %v (recorded %t)", key, err, issue != nil)
	}
	return *issue
}

// phaseEntry is the entry of role's phases row of key on pool.
func phaseEntry(t *testing.T, pool *store.Pool, key string, role claim.Role) int64 {
	t.Helper()
	var entry int64
	if err := pool.QueryRow(context.Background(), `select entry from phases where issue = $1 and role = $2`, key, string(role)).Scan(&entry); err != nil {
		t.Fatalf("read the %s entry of %s: %v", role, key, err)
	}
	return entry
}

// roleStarts is each start of role's claim of key that the outbox holds, in id order.
func roleStarts(t *testing.T, pool *store.Pool, key string, role claim.Role) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, row := range rowsOfKind(t, pool, record.OutboxKindSupervise) {
		if row.Issue != key {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode outbox row %d: %v", row.ID, err)
		}
		if request := payload.(record.SuperviseRequest); request.Op == "start" && request.Role == role {
			starts = append(starts, request)
		}
	}
	return starts
}

// The first boot on the release that stores no tree brings back each member that its root's
// departure suspended under the release before (step 9 of the conversion, bringMembersBack; item
// 46 of dispatch://INFRA-4730, R20 and R21 of dispatch://INFRA-3320). The world is the release
// before's (seedMembersBackWorld), migrated and converted as the daemon boots. CAPTURE-11, whose
// root CAPTURE-10 is back in Legion's work, and CAPTURE-21, whose root CAPTURE-20 a person set to
// backlog, each resume their phase at a new phase entry, with the return's task, and each keeps the
// P0 Dispatch resolves it to from an ancestor outside its tree with no priority of its own
// (record.Resolved, which the return reads off the record: recordedReading). CAPTURE-12, whose
// open Dispatch child holds the start of its phase, waits in awaiting_children with no worker
// start. CAPTURE-13, which the operator suspended, CAPTURE-14, which the idle release suspended,
// CAPTURE-15, which a person stopped, CAPTURE-16, whose Dispatch claim a person holds, and
// CAPTURE-17, whose hand-over the conversion's next step decides, stay as they were. Negative
// control, run when this was written, failing this test and then reverted: with the step left out
// of listedConversionSteps, CAPTURE-11's implementer stands at entry 3 after the boot.
//
// A member whose implementer the release before's linger close retired comes back the same way:
// CAPTURE-31, whose tree's cleanup confirmed, has its own lifecycle opened for its return, and
// CAPTURE-42, whose tree's cleanup was still reserved, comes back beside CAPTURE-41, whose
// implementer that close had not reached. Neither of the two is reserved with the tree's other
// issues (step 5): each one's lifecycle is open and no issue_close or issue_suspend of it is
// queued, since the return's starts would leave such a close of an earlier entry closing nothing
// and its cleanup waiting for good. CAPTURE-36, whose implementer a stop retired while its tree's
// lifecycle stood open, stays as it was.
func TestTheFirstBootBringsBackEachMemberItsRootsDepartureSuspended(t *testing.T) {
	t.Parallel()
	st, _ := storeWithholding(t, "legion_members_back", releaseBeforeMigrations...)
	board := seedMembersBackWorld(t, st)
	// The members the boot brings back have no priority of their own, and Dispatch resolves each to
	// the P0 of an issue above it in another project, as the release before's schema holds it.
	inherited := record.Resolved{Priority: record.P0, From: "OTHER-7", Known: true}
	inheriting := []string{backReturned, backTesting, backLingered, backClosingSuspended, backClosingRetired}
	if _, err := st.Pool().Exec(context.Background(), `update issues set resolved_known = $2, resolved_priority = $3, priority_from = $4 where key = any($1)`,
		inheriting, inherited.Known, inherited.Priority.Level(), inherited.From); err != nil {
		t.Fatalf("seed the priority Dispatch resolves %v to: %v", inheriting, err)
	}
	convertMembersBackWorld(t, st, board)
	pool := st.Pool()

	for _, back := range []struct {
		key   string
		at    phase.Phase
		role  claim.Role
		entry int64
	}{
		{backReturned, phase.Implementing, claim.RoleImplementer, 4},
		{backTesting, phase.Testing, claim.RoleTester, 3},
		{backLingered, phase.Implementing, claim.RoleImplementer, 4},
		{backClosingSuspended, phase.Implementing, claim.RoleImplementer, 4},
		{backClosingRetired, phase.Implementing, claim.RoleImplementer, 4},
	} {
		if entry := phaseEntry(t, pool, back.key, back.role); entry != back.entry {
			t.Fatalf("the %s of %s stands at entry %d after the first boot, want %d: a new entry of the phase it stood in", back.role, back.key, entry, back.entry)
		}
		starts := roleStarts(t, pool, back.key, back.role)
		if len(starts) != 1 || starts[0].Entry != back.entry || starts[0].Phase != back.at || starts[0].Generation != 1 ||
			!strings.Contains(starts[0].Task, "came back into Legion's work after a stop") {
			t.Fatalf("the starts of %s's %s are %+v, want one of entry %d of run 1 in %s on the return's task", back.key, back.role, starts, back.entry, back.at)
		}
		issue := memberRecord(t, pool, back.key)
		if issue.Phase != back.at || issue.Generation != 1 {
			t.Fatalf("%s stands in %s at run %d after the first boot, want %s at run 1", back.key, issue.Phase, issue.Generation, back.at)
		}
		if issue.Priority != record.NoPriority || issue.Resolved != inherited {
			t.Fatalf("%s is at its own priority %q resolved to %+v after the first boot, want none of its own and the inherited %+v its record held",
				back.key, issue.Priority, issue.Resolved, inherited)
		}
	}

	waiting := memberRecord(t, pool, backWaiting)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Implementing ||
		!slices.Contains(waiting.ChildrenWait.Children, backChild) {
		t.Fatalf("%s stands in %s holding %+v after the first boot, want awaiting_children holding the implementing start for %s",
			backWaiting, waiting.Phase, waiting.ChildrenWait, backChild)
	}
	if starts := roleStarts(t, pool, backWaiting, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the implementer of %s is owed the starts %+v, want none while its child is open", backWaiting, starts)
	}

	for _, kept := range []string{backOperator, backReleased, backStopped, backPersonHeld, backHandedOver, backRetired} {
		if entry := phaseEntry(t, pool, kept, claim.RoleImplementer); entry != 3 {
			t.Fatalf("the implementer of %s stands at entry %d after the first boot, want 3: nothing brings it back", kept, entry)
		}
		if starts := roleStarts(t, pool, kept, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("the implementer of %s is owed the starts %+v, want none", kept, starts)
		}
		if issue := memberRecord(t, pool, kept); issue.Phase != phase.Implementing {
			t.Fatalf("%s stands in %s after the first boot, want implementing as the release before left it", kept, issue.Phase)
		}
	}

	for _, key := range []string{backLingered, backClosingSuspended, backClosingRetired} {
		var reserved bool
		if err := pool.QueryRow(context.Background(), `select cleanup_started from issue_lifecycles where project = 'capture' and issue = $1`,
			key).Scan(&reserved); err != nil || reserved {
			t.Fatalf("the lifecycle of %s after the first boot is reserved: %t (%v), want it open for the member's return", key, reserved, err)
		}
	}
	suspensions := rowsOfKind(t, pool, record.OutboxKindIssueSuspend)
	supervises := rowsOfKind(t, pool, record.OutboxKindSupervise)
	for _, key := range []string{backClosingSuspended, backClosingRetired} {
		for _, row := range suspensions {
			if row.Issue == key {
				t.Fatalf("the outbox holds the issue_suspend %s of %s, want none: it comes back and is not cleaned up", row.Payload, key)
			}
		}
		for _, row := range supervises {
			if row.Issue != key {
				continue
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode outbox row %d: %v", row.ID, err)
			}
			if payload.(record.SuperviseRequest).Op == "issue_close" {
				t.Fatalf("the outbox holds the issue_close %s of %s, want none: it comes back and is not closed", row.Payload, key)
			}
		}
	}
}

// stepStartsOf is each start of a step the outbox holds for key, in id order.
func stepStartsOf(t *testing.T, pool *store.Pool, key string) []record.StepRecord {
	t.Helper()
	var starts []record.StepRecord
	for _, row := range rowsOfKind(t, pool, record.OutboxKindStepRecord) {
		if row.Issue != key {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode outbox row %d: %v", row.ID, err)
		}
		if step := payload.(record.StepRecord); step.StartedAt != nil && step.EndedAt == nil {
			starts = append(starts, step)
		}
	}
	return starts
}

// R9 of dispatch://INFRA-3320 judges a member the first boot brings back before its return starts
// anything (bringMembersBack, workflow.Engine.ReturnMemberToWork), and a member in accepting, whose
// return starts no phase worker and brings back every role of it that ran, is held as a member in
// implementing is (CAPTURE-12 in TestTheFirstBootBringsBackEachMemberItsRootsDepartureSuspended).
// CAPTURE-22, under CAPTURE-29, an open Dispatch child of its own project, waits in
// awaiting_children holding the start of accepting, and the outbox holds nothing that starts,
// stops or tells a role of it — no start of its architect or its implementer, no task retirement
// and no phase-ended message — and no start of its step. The control is CAPTURE-18, the same
// member with no open child: it stands in accepting with one start of each role of it that ran,
// its architect and its implementer, with no task, and one start of its step. Negative control,
// run when this was written, failing this test and then reverted: with bringMembersBack calling
// workflow.Engine.ReturnToWork and then the admission pass's stop (StopForChildren), as before,
// CAPTURE-22 waits in awaiting_children with a start of its architect queued in accepting.
func TestTheFirstBootHoldsAMemberInAcceptingOnItsOpenChildAndStartsNoRoleOfIt(t *testing.T) {
	t.Parallel()
	st, _ := storeWithholding(t, "legion_members_back_accepting", releaseBeforeMigrations...)
	board := seedMembersBackWorld(t, st)
	convertMembersBackWorld(t, st, board)
	pool := st.Pool()

	if control := memberRecord(t, pool, backAccepting); control.Phase != phase.Accepting || control.ChildrenWait != nil {
		t.Fatalf("%s with no open child stands in %s holding %+v after the first boot, want accepting, holding nothing",
			backAccepting, control.Phase, control.ChildrenWait)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		if starts := roleStarts(t, pool, backAccepting, role); len(starts) != 1 || starts[0].Task != "" || starts[0].Phase != phase.Accepting {
			t.Fatalf("the starts of %s's %s are %+v, want one in accepting with no task: each role of it that ran comes back", backAccepting, role, starts)
		}
	}
	if steps := stepStartsOf(t, pool, backAccepting); len(steps) != 1 {
		t.Fatalf("the step starts of %s are %+v, want one: its step starts again with its return", backAccepting, steps)
	}

	waiting := memberRecord(t, pool, backAcceptingWaiting)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Accepting ||
		!slices.Equal(waiting.ChildrenWait.Children, []string{backAcceptingChild}) {
		t.Fatalf("%s stands in %s holding %+v after the first boot, want awaiting_children holding the accepting start for %s alone",
			backAcceptingWaiting, waiting.Phase, waiting.ChildrenWait, backAcceptingChild)
	}
	for _, kind := range []record.OutboxKind{record.OutboxKindSupervise, record.OutboxKindPhaseEnded} {
		for _, row := range rowsOfKind(t, pool, kind) {
			if row.Issue == backAcceptingWaiting {
				t.Fatalf("the outbox holds the %s row %s of %s, want none: no role of it starts, stops or is told while its child is open",
					kind, row.Payload, backAcceptingWaiting)
			}
		}
	}
	if steps := stepStartsOf(t, pool, backAcceptingWaiting); len(steps) != 0 {
		t.Fatalf("the step starts of %s are %+v, want none: its step starts again only with the return from its children", backAcceptingWaiting, steps)
	}
}

// `legion members-back` lists, before the upgrade, exactly the members that the first boot brings
// back: it reads the store through the one reading that the conversion's step makes
// (ListMembersBack, record.ReadMembersBack), on the schema of the release before, main,
// and on that of legion-v22.16.2, which holds no issues.members_owed and whose root owing its
// members is read by that column's migration's own mark. It gives the same answer once the store
// has migrated to this release and before the boot, and a store whose conversion has run lists
// none. The world is seedMembersBackWorld's: the listing names CAPTURE-11, CAPTURE-12, CAPTURE-18
// and CAPTURE-22 under CAPTURE-10, back in work and owing its members, CAPTURE-21 under
// CAPTURE-20, set to backlog, CAPTURE-31 under CAPTURE-30, whose implementer its tree's linger
// close retired, and CAPTURE-41 and CAPTURE-42 under CAPTURE-40, whose linger close was under way,
// each root set to backlog; and not CAPTURE-36, whose implementer a stop retired. The boot then
// brings back each member it names, by a start of a role of it or a wait on its open children,
// and no other.
func TestTheMembersBackListingIsTheMembersTheFirstBootBringsBack(t *testing.T) {
	t.Parallel()
	for _, schema := range []struct {
		name, database string
		withheld       []int
	}{
		{"main, the release before", "legion_members_back_listing", releaseBeforeMigrations},
		{"legion-v22.16.2, with no members_owed", "legion_members_back_oldest", oldestReleaseMigrations(t)},
	} {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			st, _ := storeWithholding(t, schema.database, schema.withheld...)
			board := seedMembersBackWorld(t, st)
			pool := st.Pool()

			before := listMembersBack(t, pool)
			want := []record.MemberBack{
				{Key: backReturned, Phase: phase.Implementing, Root: backRoot, Left: record.TreeLeftReturned},
				{Key: backWaiting, Phase: phase.Implementing, Root: backRoot, Left: record.TreeLeftReturned},
				{Key: backAccepting, Phase: phase.Accepting, Root: backRoot, Left: record.TreeLeftReturned},
				{Key: backTesting, Phase: phase.Testing, Root: backParked, Left: "backlog"},
				{Key: backAcceptingWaiting, Phase: phase.Accepting, Root: backRoot, Left: record.TreeLeftReturned},
				{Key: backLingered, Phase: phase.Implementing, Root: backClosed, Left: "backlog"},
				{Key: backClosingSuspended, Phase: phase.Implementing, Root: backClosing, Left: "backlog"},
				{Key: backClosingRetired, Phase: phase.Implementing, Root: backClosing, Left: "backlog"},
			}
			if before.BroughtBack || before.ConvertedAt != nil || !slices.Equal(before.Members, want) {
				t.Fatalf("the listing on the store before the upgrade reads %+v, want the members %+v and no conversion", before, want)
			}
			if _, err := st.Migrate(context.Background()); err != nil {
				t.Fatalf("migrate to this release: %v", err)
			}
			if migrated := listMembersBack(t, pool); !slices.Equal(migrated.Members, before.Members) || migrated.BroughtBack {
				t.Fatalf("the listing once the store migrated reads %+v, want the members it named before, %+v", migrated, before.Members)
			}

			convertMembersBackWorld(t, st, board)
			var brought []string
			for _, key := range []string{backReturned, backWaiting, backOperator, backReleased, backStopped, backPersonHeld, backHandedOver,
				backAccepting, backTesting, backAcceptingWaiting, backLingered, backRetired, backClosingSuspended, backClosingRetired} {
				role := claim.RoleImplementer
				switch key {
				case backTesting:
					role = claim.RoleTester
				case backAccepting, backAcceptingWaiting:
					role = claim.RoleArchitect
				}
				if memberRecord(t, pool, key).Phase == phase.AwaitingChildren || len(roleStarts(t, pool, key, role)) > 0 {
					brought = append(brought, key)
				}
			}
			var listed []string
			for _, member := range before.Members {
				listed = append(listed, member.Key)
			}
			if !slices.Equal(brought, listed) {
				t.Fatalf("the first boot brought back %v, want exactly the members the listing named before it, %v", brought, listed)
			}

			after := listMembersBack(t, pool)
			if !after.BroughtBack || after.ConvertedAt == nil || len(after.Members) != 0 {
				t.Fatalf("the listing after the conversion reads %+v, want the conversion ended and no member", after)
			}
		})
	}
}
