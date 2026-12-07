package record

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// The claim of a role's worker is the claim its row names while that row runs a step of the
// issue's plan: a second agent of the tester role works the tester's step in its own numbered
// claim, `…-tester-2`, the one its row names beside the tester's own token. Every other row gives
// the role's own token: a row a new generation cleared, a row of the release before with no claim
// on it, a row naming another project's claim (a row of that project's issue on a shared database,
// whose claim this daemon does not run), and a role with no row at all.
func TestWorkerClaimIsTheClaimOfTheRolesStep(t *testing.T) {
	t.Parallel()
	const second claim.Token = "legion-legion-infra-12-tester-2"
	const own claim.Token = "legion-legion-infra-12-tester"
	const implementer claim.Token = "legion-legion-infra-12-implementer"
	for _, tc := range []struct {
		name string
		rows []PhaseRow
		want claim.Token
	}{
		{name: "the row of a step names its agent's claim", want: second,
			rows: []PhaseRow{{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: implementer}, {Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: second}}},
		{name: "a row a new generation cleared", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, Claim: second}}},
		{name: "a row of the release before, whose entry no completion wrote a claim on", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Entry: 3}}},
		{name: "a row naming another project's claim", want: own,
			rows: []PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: "legion-acme-infra-12-tester"}}},
		{name: "no row of the role", want: own,
			rows: []PhaseRow{{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Claim: implementer}}},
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
// by task and then place (RowAbove). The claim of the role's worker is that row's (WorkerClaim).
// The rows here are written as a reader is handed them.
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

// The idle view reads the role of a claim that runs no step (here a claim of no token, on an issue
// of no running step) off its row now (PhaseRowOf), the row with the highest entry: its entry, and
// whether it records a completion, whatever another row of the role holds. Here the tester's row on
// entry 3 records none, between two rows on lower entries that do.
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

// Two tasks of a plan of several that each stand at a step of one role run them on claims of
// their own (PlaceClaim): the idle view reads each claim's entry and completion off the row of the
// step it runs (Issue.StepOfClaimAgent, RunningStep.RowOf), whatever the other task's row of the
// role holds. Task a's tester row on entry 3 records its completion; task b's on entry 7, the
// role's row now, records none.
//
// The fault it catches is each claim of the role read on the role's row now (its control:
// FillIdleClaimsFrom reading PhaseRowOf for every claim, under which task a's tester reads task b's
// entry 7, not completed, in place of its own entry 3, completed).
func TestTheIdleClaimsOfTwoTasksOfOneRoleReadEachOwnStepsRow(t *testing.T) {
	t.Parallel()
	testerA, err := claim.AgentToken("legion", "INFRA-12", "tester")
	if err != nil {
		t.Fatal(err)
	}
	testerB, err := claim.AgentToken("legion", "INFRA-12", "tester-2")
	if err != nil {
		t.Fatal(err)
	}
	at := TaskPlace{Kind: PlaceStep, Position: 2}
	issue := Issue{Key: "INFRA-12", Phase: phase.Testing, Generation: 1, ClaimsByTask: true, Running: []RunningStep{
		{Task: "a", Place: at, Role: claim.RoleTester, Phase: phase.Testing, Agent: "tester", RunsAsAgent: "tester"},
		{Task: "b", Place: at, Role: claim.RoleTester, Phase: phase.Testing, Agent: "tester-2", RunsAsAgent: "tester-2"},
	}}
	rows := []PhaseRow{
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Claim: testerA, Entry: 3, HandoffRecord: "test-a"},
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "b", StepPlace: 2, Claim: testerB, Entry: 7},
	}
	claims := []pods.IdleClaim{{Token: testerA, Role: claim.RoleTester}, {Token: testerB, Role: claim.RoleTester}}
	if err := FillIdleClaimsFrom(context.Background(), taskRowsStore{}, nil, issue, rows, claims); err != nil {
		t.Fatalf("FillIdleClaimsFrom: %v", err)
	}
	if got := claims[0]; got.RowEntry != 3 || !got.RowCompleted {
		t.Errorf("task a's tester reads entry %d, completed %t; want entry 3, completed: its own step's row", got.RowEntry, got.RowCompleted)
	}
	if got := claims[1]; got.RowEntry != 7 || got.RowCompleted {
		t.Errorf("task b's tester reads entry %d, completed %t; want entry 7, not completed: its own step's row", got.RowEntry, got.RowCompleted)
	}
}

// A plan of one task still reads its running step's row, even when the task is named default.
// A synthetic step of a run with no plan rows instead keeps the role-wide lookup. This isolates
// both the tempting ClaimsByTask-only fix and an unconditional planned lookup for legacy runs.
func TestTheIdleClaimsDistinguishAPlannedStepFromANoPlanRolesRow(t *testing.T) {
	t.Parallel()
	token, err := claim.AgentToken("legion", "INFRA-12", "tester")
	if err != nil {
		t.Fatal(err)
	}
	rows := []PhaseRow{
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "default", StepPlace: 2, Entry: 3, HandoffRecord: "test"},
		{Issue: "INFRA-12", Role: claim.RoleTester, StepTask: "old-task", StepPlace: 3, Entry: 7},
	}
	for _, tc := range []struct {
		name      string
		planned   bool
		entry     int64
		completed bool
	}{
		{"a plan of one task", true, 3, true},
		{"a run with no plan rows", false, 7, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := Issue{Key: "INFRA-12", Phase: phase.Testing}
			if tc.planned {
				issue.Running = []RunningStep{{Task: "default", Place: TaskPlace{Kind: PlaceStep, Position: 2},
					Role: claim.RoleTester, Phase: phase.Testing, Agent: "tester", RunsAsAgent: "tester"}}
			} else {
				issue.Running = RunningOf(issue, false, nil)
			}
			claims := []pods.IdleClaim{{Token: token, Role: claim.RoleTester}}
			if err := FillIdleClaims(context.Background(), phaseRowsStore{rows: rows}, nil, issue, claims); err != nil {
				t.Fatal(err)
			}
			if got := claims[0]; got.RowEntry != tc.entry || got.RowCompleted != tc.completed {
				t.Fatalf("the idle claim reads entry %d, completed %t; want entry %d, completed %t",
					got.RowEntry, got.RowCompleted, tc.entry, tc.completed)
			}
		})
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

// The worker of a step whose own row does not stand yet is the claim the step's entry will name
// (StepWorkerAt over PlaceClaim), whether no row of the role stands for the step (NoRowOfTheStep)
// or the role's row of no step does (RowOfNoStep: a row a new generation cleared, which keeps the
// claim it named). The task's steps are `implementer reviewer implementer`, the third step's agent
// implementer-2: its third step and its retro, which the agent of its last step of the type
// implementation runs, are implementer-2's, and its first step is the implementer's own, whatever
// claim the cleared row kept. Each cleared row's case names the fault it catches and the control
// under which it fails, the other case passing.
func TestTheWorkerOfAStepBeforeItsRowStandsIsTheClaimItsEntryWillName(t *testing.T) {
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
	cleared := func(kept claim.Token) PhaseRow {
		return PhaseRow{Issue: issue, Role: claim.RoleImplementer, Claim: kept, Entry: 4}
	}
	for _, tc := range []struct {
		name  string
		row   PhaseRow
		found RowFound
		at    TaskPlace
		want  claim.Token
	}{
		{"no row of a numbered agent's step", PhaseRow{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 3}, NoRowOfTheStep,
			TaskPlace{Kind: PlaceStep, Position: 3}, second},
		{"no row of the retro after a numbered agent's step", PhaseRow{Role: claim.RoleImplementer, StepTask: "a"}, NoRowOfTheStep,
			TaskPlace{Kind: PlaceRetro}, second},
		// The fault: a row of no step read as the step's own row, which names the role's own token
		// here. Its control: StepWorkerAt reading WorkerClaimOfRow for RowOfNoStep.
		{"a cleared row of the role's own claim beside a numbered agent's step", cleared(""), RowOfNoStep,
			TaskPlace{Kind: PlaceStep, Position: 3}, second},
		// The fault: a read of the cleared row's raw Claim, which names implementer-2 here, where
		// WorkerClaimOfRow reads no claim of a row of no step. Its control: StepWorkerAt answering
		// row.Claim for RowOfNoStep where the row names one.
		{"a cleared row of a numbered agent's claim beside the role's own step", cleared(second), RowOfNoStep,
			TaskPlace{Kind: PlaceStep, Position: 1}, own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := StepWorkerAt(project, issue, claim.RoleImplementer, tc.row, tc.found, tc.at, steps, false, "")
			if err != nil || got != tc.want {
				t.Fatalf("StepWorkerAt(%+v, found %d, at %+v) = %q, %v; want %q, the claim the step's entry will name", tc.row, tc.found, tc.at, got, err, tc.want)
			}
		})
	}
}
