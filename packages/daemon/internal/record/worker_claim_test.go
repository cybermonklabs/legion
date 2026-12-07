package record

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func runFixtureTx(t *testing.T) pgx.Tx {
	t.Helper()
	st := migratedStore(t)
	tx, err := st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	must(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// openRun is an open run of issue's task t at the step place, run by token and worked by role, as
// a read of the store answers one (Store.OpenRuns).
func openRun(t *testing.T, tx pgx.Tx, issue string, place int, role claim.Role, token claim.Token) Run {
	t.Helper()
	run := start(t, tx, issue, StepPlace{Task: "t", Kind: PlaceStep, Place: place}, token, planGivenAt)
	end(t, tx, run.Ref)
	run.Role = role
	return run
}

// The claim of a role's worker is the claim of the open run the role works: a keyed agent on its
// second step works the tester's step in the claim it started on its first. A run of another
// project's issue on a shared database names that project's claim, which this daemon does not run,
// so it gives none of this project's, and a role that works no open run, or works one only of
// another issue, has none: such a caller builds the role's own token (claim.NewToken).
func TestTheWorkerOfARoleIsTheClaimOfItsOpenRun(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const keyed claim.Token = "legion-legion-infra-12-implementer"
	for _, tc := range []struct {
		name string
		runs []Run
		want claim.Token
	}{
		{name: "the open run of a step names its agent's claim", want: keyed,
			runs: []Run{openRun(t, tx, "INFRA-12", 2, claim.RoleTester, keyed)}},
		{name: "a run naming another project's claim",
			runs: []Run{openRun(t, tx, "INFRA-12", 2, claim.RoleTester, "legion-acme-infra-12-tester")}},
		{name: "no open run of the role",
			runs: []Run{openRun(t, tx, "INFRA-12", 1, claim.RoleImplementer, keyed)}},
		{name: "an open run of the role on another issue",
			runs: []Run{openRun(t, tx, "INFRA-13", 2, claim.RoleTester, "legion-legion-infra-13-tester")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got claim.Token
			if run, works := RunOfRole(tc.runs, "INFRA-12", claim.RoleTester); works {
				got, _ = run.ClaimOf("legion")
			}
			if got != tc.want {
				t.Fatalf("the claim of the tester's open run = %q, want %q", got, tc.want)
			}
		})
	}
}

// entryRun is a run of issue's task t at the step place, worked by role, whose start raised entry,
// as a read of the store answers one (Store.EntryRuns).
func entryRun(t *testing.T, tx pgx.Tx, issue string, place int, role claim.Role, entry int64) Run {
	t.Helper()
	run := openRun(t, tx, issue, place, role, claim.Token("legion-legion-"+strings.ToLower(issue)+"-"+string(role)))
	run.Entry, run.Mark = RunEntry{Entry: entry}, RunEnded
	return run
}

// Rows that hold several of one role are read by every reader with no walk as one row, the role's
// row now (RoleRowNow): the row of the step whose run raised the role's highest entry, whichever
// step it runs and whatever order the rows come in, so a row of a step no run of the role raised
// an entry at is below one whose run did. A phase worker's row holds no entry of its own but the
// one a release before this one raised there (PhaseRowsEntry): where the role's runs hold none
// above it, the row of that entry is the row now, and of two rows on one such entry the later
// step is above, by task and then place. The rows and runs here are written as a reader is handed
// them.
func TestARolesRowNowIsTheRowOfItsRunOfTheHighestEntry(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const first, second claim.Token = "legion-legion-infra-12-implementer", "legion-legion-infra-12-reviewer"
	run := func(place int, entry int64) Run {
		return entryRun(t, tx, "INFRA-12", place, claim.RoleImplementer, entry)
	}
	for _, tc := range []struct {
		name  string
		rows  []PhaseRow
		runs  []Run
		place int
	}{
		{name: "the later step's entry is the highest", place: 3, runs: []Run{run(1, 1), run(3, 3)}, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second}}},
		{name: "the earlier step's entry is the highest", place: 1, runs: []Run{run(1, 4), run(3, 3)}, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second}}},
		{name: "a row no entry was raised on loses", place: 3, runs: []Run{run(3, 3)}, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second}}},
		{name: "a run above the entry a release before raised on a row", place: 3, runs: []Run{run(3, 5)}, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 4},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second}}},
		{name: "the entry a release before raised on a row above every run", place: 1, runs: []Run{run(3, 3)}, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 4},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second}}},
		{name: "two rows a release before raised on one entry, the earlier step read first", place: 3, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 3},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second, Entry: 3}}},
		{name: "two rows a release before raised on one entry, the later step read first", place: 3, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second, Entry: 3},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 3}}},
		{name: "two rows a release before raised on one entry, the later task above the later place", place: 1, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "s", StepPlace: 3, Claim: second, Entry: 3},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RoleRowNow(tc.rows, tc.runs, "INFRA-12", claim.RoleImplementer); got.StepPlace != tc.place {
				t.Fatalf("RoleRowNow(implementer) = the row at place %d, want the row at place %d", got.StepPlace, tc.place)
			}
		})
	}
}

// phaseRowsStore is a Store whose Phases answers rows for every issue, whose EntryRuns answers runs
// and whose MergePullRequestRow answers no pull request, so a reader of an issue's phases rows can
// be handed several rows of one role in any order, with the runs whose starts raised its entries.
// Every other method is the embedded store's, nil here: a reader that calls one fails the test.
type phaseRowsStore struct {
	Store
	rows []PhaseRow
	runs []Run
}

func (s phaseRowsStore) Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error) {
	return s.rows, nil
}

func (s phaseRowsStore) EntryRuns(context.Context, pgx.Tx, []string) ([]Run, error) {
	return s.runs, nil
}

func (phaseRowsStore) MergePullRequestRow(context.Context, pgx.Tx, string) (*PullRequest, error) {
	return nil, nil
}

// The idle view reads each claim's role off its row now (RoleRowNow, the row of the step of its
// run of the highest entry) and that run (RoleEntryRun): its entry, and whether its row records a
// completion, whatever another row of the role holds. Here the tester's run of step 3 raised entry
// 3, and that step's row records none, between two rows of steps whose runs raised lower entries
// that do.
func TestTheIdleClaimsReadTheRolesRowNow(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	store := phaseRowsStore{rows: []PhaseRow{
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "t", StepPlace: 1, HandoffRecord: "test-1"},
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "t", StepPlace: 3},
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "t", StepPlace: 2, HandoffRecord: "test-2"},
	}, runs: []Run{
		entryRun(t, tx, "INFRA-12", 1, claim.RoleTester, 1),
		entryRun(t, tx, "INFRA-12", 3, claim.RoleTester, 3),
		entryRun(t, tx, "INFRA-12", 2, claim.RoleTester, 2),
	}}
	claims := []pods.IdleClaim{{Role: claim.RoleTester}}
	if err := FillIdleClaims(context.Background(), store, nil, "INFRA-12", pods.StepStanding{Phase: phase.Testing}, claims); err != nil {
		t.Fatalf("FillIdleClaims: %v", err)
	}
	if got := claims[0]; got.RowEntry != 3 || got.RowCompleted {
		t.Fatalf("the tester's claim reads entry %d, completed %t; want entry 3, not completed: its row now", got.RowEntry, got.RowCompleted)
	}
}

// RunOfRole reads one rule over a batched read of many issues' open runs (Store.OpenRuns): the run
// a role works on an issue, each issue's runs its own, the first in the order the read gives where
// a role works two, and none for an issue or a role the read holds no run of.
func TestRunOfRoleReadsTheRuleOverABatchedRead(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const keyed claim.Token = "legion-legion-infra-12-implementer"
	runs := []Run{
		openRun(t, tx, "INFRA-12", 2, claim.RoleTester, keyed),
		openRun(t, tx, "INFRA-12", 3, claim.RoleTester, "legion-legion-infra-12-tester"),
		openRun(t, tx, "INFRA-13", 2, claim.RoleTester, "legion-legion-infra-13-tester"),
	}
	for _, tc := range []struct {
		issue string
		role  claim.Role
		want  claim.Token
	}{
		{"INFRA-12", claim.RoleTester, keyed},
		{"INFRA-12", claim.RoleReviewer, ""},
		{"INFRA-13", claim.RoleTester, "legion-legion-infra-13-tester"},
		{"INFRA-14", claim.RoleTester, ""},
	} {
		run, works := RunOfRole(runs, tc.issue, tc.role)
		if works != (tc.want != "") || run.Claim != tc.want {
			t.Errorf("RunOfRole(%s, %s) = %q, %t; want %q", tc.issue, tc.role, run.Claim, works, tc.want)
		}
	}
}

// The role that works an issue at a phase is the role of the open run of its running step there:
// at step, where the plan names the role, the role of the task whose run is open, whichever task
// comes first; of the task asked where one is named; the role of the step the plan names where no
// run there is open yet; and the phase's own role where no step runs at it.
func TestTheWorkerAtAPhaseIsTheRoleOfItsOpenRun(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	issue := Issue{Key: "INFRA-12", Phase: phase.Step, Running: []RunningStep{
		{Task: "s", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: "linter", Phase: phase.Step},
		{Task: "t", Place: TaskPlace{Kind: PlaceStep, Position: 2}, Role: "checker", Phase: phase.Step},
	}}
	open := []Run{openRun(t, tx, "INFRA-12", 2, "checker", "legion-legion-infra-12-checker")}
	for _, tc := range []struct {
		name string
		runs []Run
		task string
		at   phase.Phase
		want claim.Role
	}{
		{"the open run of the second task", open, "", phase.Step, "checker"},
		{"the task asked, whose run is not open", open, "s", phase.Step, "linter"},
		{"no open run, the first task's step the plan names", nil, "", phase.Step, "linter"},
		{"a phase no step runs at", open, "", phase.Testing, claim.RoleTester},
	} {
		if got := issue.RunWorkerAt(tc.runs, tc.task, tc.at); got != tc.want {
			t.Errorf("%s: RunWorkerAt(%q, %s) = %q, want %q", tc.name, tc.task, tc.at, got, tc.want)
		}
	}
}
