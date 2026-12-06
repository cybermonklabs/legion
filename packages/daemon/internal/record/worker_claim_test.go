package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// The claim of a step's worker is the claim that step's own row names while it runs a step of the
// issue's plan: a keyed agent on its second step works the tester's step in the claim it started
// on its first. Every other row gives the role's own token: a row a new generation cleared, a row
// of the release before with no claim on it, a row naming another project's claim (a row of that
// project's issue on a shared database, whose claim this daemon does not run), and a step with no
// row at all. A row of another task's step of the role, on a higher entry, names no claim of this
// one.
func TestStepClaimIsTheClaimOfTheStepsOwnRow(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-infra-12-implementer"
	const own claim.Token = "legion-legion-infra-12-tester"
	task, _ := TaskOf("t")
	for _, tc := range []struct {
		name string
		rows []PhaseRow
		want claim.Token
	}{
		{name: "the row of a step names its agent's claim", want: keyed,
			rows: []PhaseRow{{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: keyed}, {Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: keyed}}},
		{name: "a row a new generation cleared", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, Claim: keyed}}},
		{name: "a row of the release before, whose entry no completion wrote a claim on", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Entry: 3}}},
		{name: "a row naming another project's claim", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: "legion-acme-infra-12-tester"}}},
		{name: "no row of the role", want: own,
			rows: []PhaseRow{{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: keyed}}},
		{name: "another task's step of the role on a higher entry", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Entry: 3}, {Role: claim.RoleTester, StepTask: "u", StepPlace: 2, Entry: 5, Claim: keyed}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, _ := StepRowOf(tc.rows, claim.RoleTester, task, 2)
			got, err := StepClaim("legion", "INFRA-12", row)
			if err != nil {
				t.Fatalf("StepClaim: %v", err)
			}
			if got != tc.want {
				t.Fatalf("StepClaim(the tester's step) = %q, want %q", got, tc.want)
			}
		})
	}
}

// Rows that hold several of one role in one task are read by a reader of the task with no place as
// one row, the row with the highest entry, whichever step it runs and whatever order the rows come
// in: a row no entry was raised on is below one that was, and of two rows on one entry the later
// step is above (rowAbove). A row of another task's step is no row of the task. The claim of the
// role's worker in the task is that row's (TaskClaim). The rows here are written as a reader is
// handed them.
func TestARolesLatestRowInATaskIsTheRowWithTheHighestEntry(t *testing.T) {
	t.Parallel()
	const first, second claim.Token = "legion-legion-infra-12-implementer", "legion-legion-infra-12-reviewer"
	task, _ := TaskOf("t")
	for _, tc := range []struct {
		name  string
		rows  []PhaseRow
		place int
	}{
		{name: "the later step's entry is the highest", place: 3, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 1},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second, Entry: 3}}},
		{name: "the earlier step's entry is the highest", place: 1, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 4},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second, Entry: 3}}},
		{name: "a row no entry was raised on loses", place: 3, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second, Entry: 3}}},
		{name: "two rows on one entry, the earlier step read first", place: 3, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 3},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second, Entry: 3}}},
		{name: "two rows on one entry, the later step read first", place: 3, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Claim: second, Entry: 3},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 3}}},
		{name: "a row of another task's step on a higher entry is no row of the task", place: 1, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "u", StepPlace: 3, Claim: second, Entry: 5},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TaskRowOf(tc.rows, claim.RoleImplementer, task); got.StepPlace != tc.place || got.StepTask != "t" {
				t.Fatalf("TaskRowOf(implementer, t) = the row at place %d of task %q, want the row at place %d of t", got.StepPlace, got.StepTask, tc.place)
			}
			want := map[int]claim.Token{1: first, 3: second}[tc.place]
			if got, err := TaskClaim("legion", "INFRA-12", claim.RoleImplementer, task, tc.rows); err != nil || got != want {
				t.Fatalf("TaskClaim(implementer, t) = %q, %v, want %q", got, err, want)
			}
		})
	}
}

// Where the role has no row in a task, its row of no step - a row a new generation cleared or the
// release before wrote - stands for its row in the task (TaskRowOf), as it stands for a step's
// (StepRowOf), whatever row of another task's step stands above it; beside a row of the task it is
// never read; with neither the row is the zero row stamped with the role and the task; and the
// zero TaskID reads the zero row stamped with the role, never the row of no step.
func TestARolesRowOfNoStepStandsForItsRowInATaskThatHasNone(t *testing.T) {
	t.Parallel()
	task, _ := TaskOf("t")
	noStep := PhaseRow{Role: claim.RoleImplementer, Claim: "legion-legion-infra-12-implementer", Entry: 7}
	inTask := PhaseRow{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Entry: 3}
	other := PhaseRow{Role: claim.RoleImplementer, StepTask: "u", StepPlace: 1, Entry: 9}
	for _, tc := range []struct {
		name string
		rows []PhaseRow
		task TaskID
		want PhaseRow
	}{
		{"no row in the task, another task's row above", []PhaseRow{other, noStep}, task, noStep},
		{"a row of the task beside it", []PhaseRow{noStep, inTask}, task, inTask},
		{"neither", []PhaseRow{other}, task, PhaseRow{Role: claim.RoleImplementer, StepTask: "t"}},
		{"the zero TaskID", []PhaseRow{noStep}, TaskID{}, PhaseRow{Role: claim.RoleImplementer}},
	} {
		if got := TaskRowOf(tc.rows, claim.RoleImplementer, tc.task); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: TaskRowOf(implementer, %q) = %+v, want %+v", tc.name, tc.task, got, tc.want)
		}
	}
}

// phaseRowsStore is a Store whose Phases answers rows for every issue and whose MergePullRequestRow
// answers no pull request, so a reader of an issue's phases rows can be handed several rows of one
// role in any order. Every other method is the embedded store's, nil here: a reader that calls one
// fails the test.
type phaseRowsStore struct {
	Store
	rows []PhaseRow
}

func (s phaseRowsStore) Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error) {
	return s.rows, nil
}

func (phaseRowsStore) MergePullRequestRow(context.Context, pgx.Tx, string) (*PullRequest, error) {
	return nil, nil
}

// The idle view reads each claim's role's highest entry (RoleEntryNow), the entry the role's one
// claim is compared with, and whether the row that entry raised records a completion, whatever
// another row of the role holds. Here the tester's row on entry 3 records none, between two rows on
// lower entries that do.
func TestTheIdleClaimsReadTheRolesEntryNow(t *testing.T) {
	t.Parallel()
	store := phaseRowsStore{rows: []PhaseRow{
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "t", StepPlace: 1, Entry: 1, HandoffRecord: "test-1"},
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "t", StepPlace: 3, Entry: 3},
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Entry: 2, HandoffRecord: "test-2"},
	}}
	claims := []pods.IdleClaim{{Role: claim.RoleTester}}
	if err := FillIdleClaims(context.Background(), store, nil, Issue{Key: "INFRA-12", Phase: phase.Testing}, claims); err != nil {
		t.Fatalf("FillIdleClaims: %v", err)
	}
	if got := claims[0]; got.RowEntry != 3 || got.RowCompleted {
		t.Fatalf("the tester's claim reads entry %d, completed %t; want entry 3, not completed: the row its entry raised", got.RowEntry, got.RowCompleted)
	}
}

// A tied entry uses the later task and place, the same row the latest-row order chooses.
// A role with no row has neither an entry nor a completed row.
func TestTheIdleClaimsReadTheLatestTiedRowAndAnAbsentRolesZeroRow(t *testing.T) {
	t.Parallel()
	store := phaseRowsStore{rows: []PhaseRow{
		{Role: claim.RoleTester, StepTask: "b", StepPlace: 2, Entry: 3, HandoffRecord: "test-b"},
		{Role: claim.RoleTester, StepTask: "a", StepPlace: 3, Entry: 3},
		{Role: claim.RoleTester, StepTask: "b", StepPlace: 1, Entry: 3},
	}}
	claims := []pods.IdleClaim{{Role: claim.RoleTester}, {Role: claim.RoleReviewer}}
	if err := FillIdleClaims(context.Background(), store, nil, Issue{Key: "LEGION-12"}, claims); err != nil {
		t.Fatal(err)
	}
	if got := claims[0]; got.RowEntry != 3 || !got.RowCompleted {
		t.Fatalf("the tester reads entry %d, completed %t, want the later tied row's entry 3 and completion", got.RowEntry, got.RowCompleted)
	}
	if got := claims[1]; got.RowEntry != 0 || got.RowCompleted {
		t.Fatalf("the absent reviewer reads entry %d, completed %t, want zero and false", got.RowEntry, got.RowCompleted)
	}
}

// A key that names no role yields no claim, as claim.NewToken refuses it, so a caller that reads
// that refusal as "no claim of this key" keeps reading it. A deployment's role is any name of the
// role grammar, so the name here is outside it.
func TestStepClaimRefusesARoleThatIsNoRole(t *testing.T) {
	t.Parallel()
	if got, err := StepClaim("legion", "INFRA-12", PhaseRow{Role: claim.Role("Operator")}); err == nil {
		t.Fatalf("StepClaim(Operator) = %q, want the refusal of a role that is no role", got)
	}
}

// The claim of a role as a whole, for a reader that holds the role alone, is the claim the rows of
// the role's running steps name, each step's own row (RoleStepsClaim): the keyed agent's where the
// tester's one step's row names it, whatever another task's row of no running step names; and the
// role's own token where the role runs no step, and where its two steps' rows name two claims, a
// role naming no one step for the role.
func TestRoleStepsClaimReadsEachRunningStepsOwnRow(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-infra-12-implementer"
	const own claim.Token = "legion-legion-infra-12-tester"
	at := func(task string) RunningStep {
		return RunningStep{Task: task, Place: TaskPlace{Kind: PlaceStep, Position: 2}, Role: claim.RoleTester, Phase: phase.Testing}
	}
	rows := []PhaseRow{
		{Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 3, Claim: keyed},
		{Role: claim.RoleTester, StepTask: "b", StepPlace: 2, Entry: 5},
		{Role: claim.RoleTester, StepTask: "c", StepPlace: 2, Entry: 7, Claim: "legion-legion-infra-12-reviewer"},
	}
	for _, tc := range []struct {
		name    string
		running []RunningStep
		want    claim.Token
	}{
		{"one running step whose row names a keyed agent", []RunningStep{at("a")}, keyed},
		{"one running step whose row names none", []RunningStep{at("b")}, own},
		{"two running steps whose rows name two claims", []RunningStep{at("a"), at("b")}, own},
		{"no running step of the role", nil, own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RoleStepsClaim("legion", Issue{Key: "INFRA-12", Running: tc.running}, claim.RoleTester, rows)
			if err != nil || got != tc.want {
				t.Fatalf("RoleStepsClaim(tester) = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}
