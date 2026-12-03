package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// The claim of a role's worker is the claim its row names while that row runs a step of the
// issue's plan: a keyed agent on its second step works the tester's step in the claim it started
// on its first. Every other row gives the role's own token: a row a new generation cleared, a row
// of the release before with no claim on it, a row naming another project's claim (a row of that
// project's issue on a shared database, whose claim this daemon does not run), and a role with no
// row at all.
func TestWorkerClaimIsTheClaimOfTheRolesStep(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-infra-12-implementer"
	const own claim.Token = "legion-legion-infra-12-tester"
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := WorkerClaim("legion", "INFRA-12", claim.RoleTester, tc.rows)
			if err != nil {
				t.Fatalf("WorkerClaim: %v", err)
			}
			if got != tc.want {
				t.Fatalf("WorkerClaim(tester) = %q, want %q", got, tc.want)
			}
		})
	}
}

// Rows that hold several of one role are read by every reader with no walk as one row, the row
// with the highest entry, whichever step it runs and whatever order the rows come in: a row no
// entry was raised on is below one that was, and of two rows on one entry the later step is above,
// by task and then place (rowAbove). The claim of the role's worker is that row's (WorkerClaim).
// The phases table keys a row by issue and role, so the rows here are written as a reader is
// handed them.
func TestARolesRowNowIsTheRowWithTheHighestEntry(t *testing.T) {
	t.Parallel()
	const first, second claim.Token = "legion-legion-infra-12-implementer", "legion-legion-infra-12-reviewer"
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
		{name: "two rows on one entry, the later task above the later place", place: 1, rows: []PhaseRow{
			{Role: claim.RoleImplementer, StepTask: "s", StepPlace: 3, Claim: second, Entry: 3},
			{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: first, Entry: 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PhaseRowOf(tc.rows, claim.RoleImplementer); got.StepPlace != tc.place {
				t.Fatalf("PhaseRowOf(implementer) = the row at place %d, want the row at place %d", got.StepPlace, tc.place)
			}
			want := map[int]claim.Token{1: first, 3: second}[tc.place]
			if got, err := WorkerClaim("legion", "INFRA-12", claim.RoleImplementer, tc.rows); err != nil || got != want {
				t.Fatalf("WorkerClaim(implementer) = %q, %v, want %q", got, err, want)
			}
		})
	}
}

// phaseRowsStore is a Store whose Phases answers rows for every issue and whose MergePullRequestRow
// answers no pull request, so a reader of an issue's phases rows can be handed several rows of one
// role, which the phases table, keyed by issue and role, does not hold. Every other method is the
// embedded store's, nil here: a reader that calls one fails the test.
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

// The idle view reads each claim's role off its row now (PhaseRowOf), the row with the highest
// entry: its entry, and whether it records a completion, whatever another row of the role holds.
// Here the tester's row on entry 3 records none, between two rows on lower entries that do.
func TestTheIdleClaimsReadTheRolesRowNow(t *testing.T) {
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
		t.Fatalf("the tester's claim reads entry %d, completed %t; want entry 3, not completed: its row now", got.RowEntry, got.RowCompleted)
	}
}

// A key that names no role yields no claim, as claim.NewToken refuses it, so a caller that reads
// that refusal as "no claim of this key" keeps reading it. A deployment's role is any name of the
// role grammar, so the name here is outside it.
func TestWorkerClaimRefusesARoleThatIsNoRole(t *testing.T) {
	t.Parallel()
	if got, err := WorkerClaim("legion", "INFRA-12", claim.Role("Operator"), nil); err == nil {
		t.Fatalf("WorkerClaim(Operator) = %q, want the refusal of a role that is no role", got)
	}
}

// WorkerClaimOf reads the same rule over a batched read of many issues' rows (Store.PhaseEntries):
// the claim an entry names while it runs a step, the role's own token for an entry that runs none
// and for an issue or role the read holds no entry of, each issue's entries its own.
func TestWorkerClaimOfReadsTheRuleOverABatchedRead(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-infra-12-implementer"
	entries := map[PhaseRole]PhaseEntry{
		{Issue: "INFRA-12", Role: claim.RoleTester}:   {Entry: 4, Claim: keyed, StepTask: "t"},
		{Issue: "INFRA-12", Role: claim.RoleReviewer}: {Entry: 5, Claim: keyed},
		{Issue: "INFRA-13", Role: claim.RoleTester}:   {Entry: 2, Claim: "legion-legion-infra-13-tester", StepTask: "t"},
	}
	for _, tc := range []struct {
		issue string
		role  claim.Role
		want  claim.Token
	}{
		{"INFRA-12", claim.RoleTester, keyed},
		{"INFRA-12", claim.RoleReviewer, "legion-legion-infra-12-reviewer"},
		{"INFRA-12", claim.RoleMerger, "legion-legion-infra-12-merger"},
		{"INFRA-13", claim.RoleTester, "legion-legion-infra-13-tester"},
		{"INFRA-14", claim.RoleTester, "legion-legion-infra-14-tester"},
	} {
		got, err := WorkerClaimOf("legion", tc.issue, tc.role, entries)
		if err != nil || got != tc.want {
			t.Errorf("WorkerClaimOf(%s, %s) = %q, %v; want %q", tc.issue, tc.role, got, err, tc.want)
		}
	}
}
