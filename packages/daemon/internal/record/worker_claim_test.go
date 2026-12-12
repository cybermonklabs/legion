package record

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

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

// openRun mints a stored reference, ends that row immediately, and returns an in-memory open
// run worked by role for pure readers. Its stored row is not an OpenRuns answer.
func openRun(t *testing.T, tx pgx.Tx, issue string, place int, role claim.Role, token claim.Token) Run {
	t.Helper()
	run := start(t, tx, issue, StepPlace{Task: "t", Kind: PlaceStep, Place: place}, token, planGivenAt)
	end(t, tx, run.Ref)
	run.Role = role
	return run
}

// The claim of a role's worker is the claim of the open run the role works: a second agent of the
// tester role works the tester's step in its own numbered claim, `…-tester-2`, the one its run
// names beside the tester's own token. A run of another project's issue on a shared database names
// that project's claim, which this daemon does not run, so it gives none of this project's, and a
// role that works no open run, or works one only of another issue, has none: such a caller builds
// the role's own token (claim.NewToken).
func TestTheWorkerOfARoleIsTheClaimOfItsOpenRun(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const second claim.Token = "legion-legion-infra-12-tester-2"
	const implementer claim.Token = "legion-legion-infra-12-implementer"
	for _, tc := range []struct {
		name string
		runs []Run
		want claim.Token
	}{
		{name: "the open run of a step names its agent's claim", want: second,
			runs: []Run{openRun(t, tx, "INFRA-12", 2, claim.RoleTester, second)}},
		{name: "a run naming another project's claim",
			runs: []Run{openRun(t, tx, "INFRA-12", 2, claim.RoleTester, "legion-acme-infra-12-tester")}},
		{name: "no open run of the role",
			runs: []Run{openRun(t, tx, "INFRA-12", 1, claim.RoleImplementer, implementer)}},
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

// entryRun mints and ends a stored run, then returns an in-memory ended run with the requested
// role and entry for pure readers. The stored row does not hold that entry.
func entryRun(t *testing.T, tx pgx.Tx, issue string, place int, role claim.Role, entry int64) Run {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	must(t, err)
	run := openRun(t, tx, issue, place, role, token)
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

// Tied run entries use task byte order and then place, as rowNowOrder does, independent of the
// order EntryRuns supplies. Every entry here is read from a stored run rather than a phases row.
func TestTiedRunEntriesChooseTheLaterTaskAndPlace(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const issue = "LEGION-208"
	const token claim.Token = "legion-legion-legion-208-implementer"
	v := PlanVersion{Issue: issue, Generation: 1, Version: 1, Source: PlanSourceOwner,
		ArtifactID: planAuthor, GivenBy: planOwner, GivenAt: planGivenAt}
	var tasks []PlanTask
	var steps []PlanStep
	for _, task := range []string{"a-c", "ab"} {
		tasks = append(tasks, PlanTask{Issue: issue, Generation: 1, Task: task, PlanVersion: 1,
			BlockText: task, State: TaskWaiting})
		for position := 1; position <= 2; position++ {
			steps = append(steps, PlanStep{Issue: issue, Generation: 1, Task: task,
				Position: position, Role: string(claim.RoleImplementer), Type: "implementation"})
		}
	}
	putPlan(t, tx, v, tasks, steps)
	var rows []PhaseRow
	for _, place := range []StepPlace{
		{Task: "a-c", Kind: PlaceStep, Place: 2},
		{Task: "ab", Kind: PlaceStep, Place: 1},
		{Task: "ab", Kind: PlaceStep, Place: 2},
	} {
		start := runStart(place, token, planGivenAt)
		start.Entry = RunEntry{Entry: 7, Task: "Work."}
		_, err := NewStore().StartRun(t.Context(), tx, taskOf(t, tx, issue, 1, place.Task).ID, place.TaskPlace(), start)
		must(t, err)
		rows = append(rows, PhaseRow{Issue: issue, Role: claim.RoleImplementer, StepTask: place.Task, StepPlace: place.Place})
	}
	runs, err := NewStore().EntryRuns(t.Context(), tx, []string{issue})
	must(t, err)
	for range 2 {
		got, found := RoleEntryRun(runs, issue, claim.RoleImplementer)
		if !found || got.Ref.Task().String() != "ab" || got.Ref.Position() != 2 {
			t.Fatalf("the tied entry run = %+v, found %t; want task ab at place 2", got, found)
		}
		if row := RoleRowNow(rows, runs, issue, claim.RoleImplementer); row.StepTask != "ab" || row.StepPlace != 2 {
			t.Fatalf("the row of tied run entries = %+v; want task ab at place 2", row)
		}
		slices.Reverse(runs)
	}
}

// phaseRowsStore is a Store whose Phases answers rows for every issue, whose EntryRuns answers runs
// and whose MergePullRequestRow and MergeRunPullRequestRow answer no pull request, so a reader of an
// issue's phases rows can be handed several rows of one role in any order, with the runs whose
// starts raised its entries.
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

func (s phaseRowsStore) OpenRuns(context.Context, pgx.Tx, []string) ([]Run, error) {
	return slices.DeleteFunc(slices.Clone(s.runs), func(run Run) bool { return run.Mark != RunOpen }), nil
}

func (phaseRowsStore) TaskPullRequestRows(context.Context, pgx.Tx, string) ([]PullRequest, error) {
	return nil, nil
}

func (phaseRowsStore) MergePullRequestRow(context.Context, pgx.Tx, string) (*PullRequest, error) {
	return nil, nil
}

func (phaseRowsStore) MergeRunPullRequestRow(context.Context, pgx.Tx, string) (*PullRequest, error) {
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
	claims := []pods.IdleClaim{{Token: "legion-legion-infra-12-tester", Role: claim.RoleTester}}
	if err := FillIdleClaims(context.Background(), store, nil, "INFRA-12", 1, pods.StepStanding{Phase: phase.Testing}, claims); err != nil {
		t.Fatalf("FillIdleClaims: %v", err)
	}
	if got := claims[0]; got.RowEntry != 3 || got.RowCompleted {
		t.Fatalf("the tester's claim reads entry %d, completed %t; want entry 3, not completed: its row now", got.RowEntry, got.RowCompleted)
	}
}

// A row whose producer holds the claim it is for carries it, and a row the release before wrote
// carries none: each payload that names a claim decodes both, the claim it names kept and none
// read as "", which its reader takes as its role's own token (ClaimOrOwn), and the claim an
// encoded row names comes back from its decode. The notice is the controller's provider-errors
// notice, the one kind that speaks for one claim of its role (NoticePerClaim), and the workspace
// check is a role's, which a claim's shim reads.
func TestAPayloadNamesTheClaimItsProducerHolds(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-legion-208-implementer"
	const reason = "6 turns in a row ended in a provider error"
	const children = "these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"
	for _, tc := range []struct {
		name      string
		kind      OutboxKind
		named     string
		unnamed   string
		claimOf   func(OutboxPayload) claim.Token
		roundTrip OutboxPayload
	}{
		{
			name:      "a supervise request",
			kind:      OutboxKindSupervise,
			named:     `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","entry":2,"claim":"` + string(keyed) + `"}`,
			unnamed:   `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","entry":2}`,
			claimOf:   func(p OutboxPayload) claim.Token { return p.(SuperviseRequest).Claim },
			roundTrip: SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1, Claim: keyed},
		},
		{
			name:      "a release's workspace check",
			kind:      OutboxKindIssueBundle,
			named:     `{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"tester","claim":"` + string(keyed) + `"}`,
			unnamed:   `{"tree":"LEGION-208","generation":1,"treeGeneration":1,"role":"tester"}`,
			claimOf:   func(p OutboxPayload) claim.Token { return p.(IssueWorkspaceCheck).Claim },
			roundTrip: IssueWorkspaceCheck{Tree: "LEGION-208", Generation: 1, TreeGeneration: 1, Role: claim.RoleTester, Claim: keyed},
		},
		{
			name:      "an update round's ask",
			kind:      OutboxKindUpdateAsk,
			named:     `{"role":"tester","round":"r1","text":"Push.","claim":"` + string(keyed) + `"}`,
			unnamed:   `{"role":"tester","round":"r1","text":"Push."}`,
			claimOf:   func(p OutboxPayload) claim.Token { return p.(UpdateAsk).Claim },
			roundTrip: UpdateAsk{Role: claim.RoleTester, Round: "r1", Text: "Push.", Claim: keyed},
		},
		{
			name:      "the controller's provider-errors notice",
			kind:      OutboxKindControllerNotice,
			named:     `{"kind":"provider-errors","role":"tester","reason":"` + reason + `","claim":"` + string(keyed) + `"}`,
			unnamed:   `{"kind":"provider-errors","role":"tester","reason":"` + reason + `"}`,
			claimOf:   func(p OutboxPayload) claim.Token { return p.(ControllerNotice).Claim },
			roundTrip: ControllerNotice{Kind: ProviderErrorsNotice, Role: claim.RoleTester, Claim: keyed, Reason: reason},
		},
		{
			name:      "a phase-ended message",
			kind:      OutboxKindPhaseEnded,
			named:     `{"role":"tester","from":"testing","to":"awaiting_children","reason":"` + children + `","claim":"` + string(keyed) + `"}`,
			unnamed:   `{"role":"tester","from":"testing","to":"awaiting_children","reason":"` + children + `"}`,
			claimOf:   func(p OutboxPayload) claim.Token { return p.(PhaseEnded).Claim },
			roundTrip: PhaseEnded{Role: claim.RoleTester, Claim: keyed, From: phase.Testing, To: phase.AwaitingChildren, Reason: children},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			named, err := DecodeOutboxPayload(OutboxRow{ID: 1, Issue: "LEGION-208", Kind: tc.kind, Payload: json.RawMessage(tc.named)})
			if err != nil {
				t.Fatalf("decode a row that names its claim: %v", err)
			}
			if got := tc.claimOf(named); got != keyed {
				t.Fatalf("the claim of a row that names one = %q, want %q", got, keyed)
			}
			unnamed, err := DecodeOutboxPayload(OutboxRow{ID: 2, Issue: "LEGION-208", Kind: tc.kind, Payload: json.RawMessage(tc.unnamed)})
			if err != nil {
				t.Fatalf("decode a row of the release before: %v", err)
			}
			if got := tc.claimOf(unnamed); got != "" {
				t.Fatalf("the claim of a row of the release before = %q, want none", got)
			}
			row, err := NewOutboxRow("LEGION-208", tc.roundTrip, time.Now())
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			back, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode what was encoded: %v", err)
			}
			if got := tc.claimOf(back); got != keyed {
				t.Fatalf("the claim after a round trip = %q, want %q", got, keyed)
			}
		})
	}
}

// A claim a row names is an agent's claim token on an issue; anything else is refused when the row
// is written, rather than reaching no machine when it runs. Each payload is written first with a
// claim token in the same place, so the refusal is of the claim and of nothing else in the row.
func TestAPayloadRefusesAClaimThatIsNoClaimToken(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-legion-208-implementer"
	for _, tc := range []struct {
		name   string
		naming func(claim.Token) OutboxPayload
	}{
		{"a supervise request", func(named claim.Token) OutboxPayload {
			return SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1, Claim: named}
		}},
		{"a release's workspace check", func(named claim.Token) OutboxPayload {
			return IssueWorkspaceCheck{Tree: "LEGION-208", Generation: 1, TreeGeneration: 1, Role: claim.RoleTester, Claim: named}
		}},
		{"an update round's ask", func(named claim.Token) OutboxPayload {
			return UpdateAsk{Role: claim.RoleTester, Round: "r1", Text: "Push.", Claim: named}
		}},
		{"a hook prompt", func(named claim.Token) OutboxPayload {
			return HookPrompt{Hook: "back", Role: claim.RoleTester, Claim: named, From: phase.Testing, To: phase.Implementing, Count: 1, Prompt: "Read it."}
		}},
		{"a merge-forward message", func(named claim.Token) OutboxPayload {
			return MergeForwardMessage{Role: claim.RoleImplementer, Claim: named, Step: MergeForwardAsk, Head: "c0de", Base: "main",
				Phase: phase.Testing, PullRequest: 42, Why: ConflictMergeNext}
		}},
		{"the controller's provider-errors notice", func(named claim.Token) OutboxPayload {
			return ControllerNotice{Kind: ProviderErrorsNotice, Role: claim.RoleTester, Claim: named, Reason: "6 turns in a row ended in a provider error"}
		}},
		{"a phase-ended message", func(named claim.Token) OutboxPayload {
			return PhaseEnded{Role: claim.RoleTester, Claim: named, From: phase.Testing, To: phase.AwaitingChildren,
				Reason: "these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewOutboxRow("LEGION-208", tc.naming(keyed), time.Now()); err != nil {
				t.Fatalf("%T naming the claim %q was refused, want it written: %v", tc.naming(keyed), keyed, err)
			}
			if _, err := NewOutboxRow("LEGION-208", tc.naming("tester"), time.Now()); err == nil {
				t.Errorf("%T naming the claim %q was written, want it refused: it is no agent's claim token on an issue", tc.naming("tester"), "tester")
			}
		})
	}
}

// Three rows speak for no one claim of a role, and refuse a claim though it is a claim token: an
// architect's notice of any kind, provider-errors among them, since only the controller's copy of
// that notice speaks for one claim of its role; a controller notice of any kind but
// provider-errors, the one kind that stands per claim of a role (NoticePerClaim; the other kind
// it answers for, tree-stalled, names a root and no role); and a workspace check the pod's
// launcher reads, which no claim's shim reads. Each is written where it names no claim, so the
// refusal is of the claim.
func TestARowThatSpeaksForNoClaimOfARoleRefusesAClaim(t *testing.T) {
	t.Parallel()
	const keyed claim.Token = "legion-legion-legion-208-implementer"
	for _, tc := range []struct {
		name   string
		naming func(claim.Token) OutboxPayload
	}{
		{"an architect's provider-errors notice", func(named claim.Token) OutboxPayload {
			return Notice{Kind: ProviderErrorsNotice, Role: claim.RoleTester, Claim: named, Reason: "6 turns in a row ended in a provider error"}
		}},
		{"a controller notice of a claim's refused writes", func(named claim.Token) OutboxPayload {
			return ControllerNotice{Kind: ClaimWriteRefusedNotice, Role: claim.RoleTester, Claim: named, Reason: "the claim's writes are refused"}
		}},
		{"a controller notice of a stalled tree", func(named claim.Token) OutboxPayload {
			return ControllerNotice{Kind: TreeStalledNotice, Claim: named, Reason: "LEGION-208's tree has stopped"}
		}},
		{"a workspace check the pod's launcher reads", func(named claim.Token) OutboxPayload {
			return IssueWorkspaceCheck{Tree: "LEGION-208", Generation: 1, TreeGeneration: 1, Launcher: true, Claim: named}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewOutboxRow("LEGION-208", tc.naming(""), time.Now()); err != nil {
				t.Fatalf("%T naming no claim was refused, want it written: %v", tc.naming(""), err)
			}
			if _, err := NewOutboxRow("LEGION-208", tc.naming(keyed), time.Now()); err == nil {
				t.Errorf("%T naming the claim %q was written, want it refused: the row speaks for no one claim of a role", tc.naming(keyed), keyed)
			}
		})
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

// The claim a start runs a step on is chosen before any run of the step exists, by one rule
// (StepRunClaim over the plan step StepOfPlace finds at the place): the token of the name of its
// claim (PlaceAgents), or the role's own token where that name is "". The task's steps are
// `implementer reviewer implementer`, the third step's agent implementer-2: its third step and its
// retro, which the agent of its last step of the type implementation runs, start on
// implementer-2's claim, and its first step on the implementer's own. No phases row plays a part,
// a row a new generation cleared among them: the claim a row kept names no step's worker.
func TestTheClaimAStartRunsAStepOnIsTheClaimOfItsPlanStep(t *testing.T) {
	t.Parallel()
	const project, issue = "legion", "INFRA-12"
	token := func(agent claim.Agent) claim.Token {
		t.Helper()
		got, err := claim.AgentToken(project, issue, agent)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	own, second := token("implementer"), token("implementer-2")
	steps := []PlanStep{
		{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Task: "a", Position: 3, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
	}
	for _, tc := range []struct {
		name string
		at   TaskPlace
		want claim.Token
	}{
		{"a numbered agent's step", TaskPlace{Kind: PlaceStep, Position: 3}, second},
		{"the retro after a numbered agent's step", TaskPlace{Kind: PlaceRetro}, second},
		{"the role's own step", TaskPlace{Kind: PlaceStep, Position: 1}, own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			step, planned := StepOfPlace(steps, tc.at)
			got, err := StepRunClaim(project, issue, claim.RoleImplementer, step, planned)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("the claim a start runs the step at %+v on = %q, want %q", tc.at, got, tc.want)
			}
		})
	}
}
