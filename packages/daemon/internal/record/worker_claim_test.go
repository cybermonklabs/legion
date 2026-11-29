package record

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// The claim of a role's worker is the claim its row names while that row runs a step of the
// issue's plan: a keyed agent on its second step works the tester's step in the claim it started
// on its first. Every other row gives the role's own token: a row a new generation cleared, a row
// of the release before with no claim on it, and a role with no row at all.
func TestWorkerClaimIsTheClaimOfTheRolesStep(t *testing.T) {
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

// A key that names no role yields no claim, as claim.NewToken refuses it, so a caller that reads
// that refusal as "no claim of this key" keeps reading it. A deployment's role is any name of the
// role grammar, so the name here is outside it.
func TestWorkerClaimRefusesARoleThatIsNoRole(t *testing.T) {
	if got, err := WorkerClaim("legion", "INFRA-12", claim.Role("Operator"), nil); err == nil {
		t.Fatalf("WorkerClaim(Operator) = %q, want the refusal of a role that is no role", got)
	}
}

// A row whose producer holds the claim it is for carries it, and a row the release before wrote
// carries none: each of the three payloads decodes both, the claim it names kept and none read as
// "" so the runner reads the worker's claim from the record.
func TestAPayloadNamesTheClaimItsProducerHolds(t *testing.T) {
	const keyed claim.Token = "legion-legion-legion-208-implementer"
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			named, err := DecodeOutboxPayload(OutboxRow{ID: 1, Kind: tc.kind, Payload: json.RawMessage(tc.named)})
			if err != nil {
				t.Fatalf("decode a row that names its claim: %v", err)
			}
			if got := tc.claimOf(named); got != keyed {
				t.Fatalf("the claim of a row that names one = %q, want %q", got, keyed)
			}
			unnamed, err := DecodeOutboxPayload(OutboxRow{ID: 2, Kind: tc.kind, Payload: json.RawMessage(tc.unnamed)})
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
// is written, rather than reaching no machine when it runs.
func TestAPayloadRefusesAClaimThatIsNoClaimToken(t *testing.T) {
	for _, payload := range []OutboxPayload{
		SuperviseRequest{Op: "suspend", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1, Claim: "tester"},
		IssueWorkspaceCheck{Tree: "LEGION-208", Generation: 1, TreeGeneration: 1, Role: claim.RoleTester, Claim: "tester"},
		UpdateAsk{Role: claim.RoleTester, Round: "r1", Text: "Push.", Claim: "tester"},
		HookPrompt{Hook: "back", Role: claim.RoleTester, Claim: "tester", From: phase.Testing, To: phase.Implementing, Count: 1, Prompt: "Read it."},
		MergeForwardMessage{Role: claim.RoleImplementer, Claim: "tester", Step: MergeForwardAsk, Head: "c0de", Base: "main",
			Phase: phase.Testing, PullRequest: 42, Why: ConflictMergeNext},
	} {
		if _, err := NewOutboxRow("LEGION-208", payload, time.Now()); err == nil {
			t.Errorf("%T naming the claim %q was written, want it refused", payload, "tester")
		}
	}
}

// A start that waits for its issue's pod reaches a claim when it runs: the one its row names, else
// the claim of the worker on its role's step (WorkerClaim), a keyed agent's where the role's phases
// row runs a step of the plan and names that agent's claim, and the role's own claim otherwise.
// The store answers that claim (WaitingStart.Claim), so each reader of the waiting starts reads the
// slot a start runs in from the store's answer as it is. Here key a's agent works the tester's step
// of LEGION-840, whose waiting start a row names the claim of and an older row names none: both
// reach that agent and are one start, dated by the older row. LEGION-841 runs no plan, so its
// tester's waiting start, which names no claim, reaches the tester's own claim, and its reviewer's
// start, which waits for no pod, is none. A read for one issue answers that issue's starts alone.
func TestAStartWaitingForItsPodNamesTheClaimItReaches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	keyed, plain := issueFixture("LEGION-840"), issueFixture("LEGION-841")
	const agent claim.Token = "legion-legion-legion-840-implementer"
	own, err := claim.NewToken("legion", plain.Key, claim.RoleTester)
	must(t, err)
	older := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	waits := pods.StartWaitsForPodPrefix + "tester of the issue: the pod pod-1 was built before the deployment defined checker; its update round or its release replaces it"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, keyed))
		must(t, records.PutIssue(ctx, tx, plain))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: keyed.Key, Role: claim.RoleTester, Claim: agent, StepTask: "t", StepPlace: 2, Entry: 2}))
		for _, row := range []struct {
			issue, payload, lastError string
			queued                    time.Time
		}{
			{keyed.Key, `{"op":"start","tree":"LEGION-840","role":"tester","claim":"` + string(agent) + `","generation":1}`, waits, older.Add(time.Minute)},
			{keyed.Key, `{"op":"start","tree":"LEGION-840","role":"tester","generation":1}`, waits, older},
			{plain.Key, `{"op":"start","tree":"LEGION-841","role":"tester","generation":1}`, waits, older},
			{plain.Key, `{"op":"start","tree":"LEGION-841","role":"reviewer","generation":1}`, "", older},
		} {
			_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token)
				values ('supervise', $1, $2, 1, $3, $4, $5, '')`, row.issue, row.payload, older.Add(24*time.Hour), row.lastError, row.queued)
			must(t, err)
		}
	})
	sameStart := func(a, b WaitingStart) bool {
		return a.Role == b.Role && a.Claim == b.Claim && a.QueuedAt.Equal(b.QueuedAt)
	}
	sameStarts := func(a, b []WaitingStart) bool { return slices.EqualFunc(a, b, sameStart) }
	inTx(t, st, func(tx pgx.Tx) {
		waiting, err := records.StartsWaitingForPod(ctx, tx, "LEGION", "")
		must(t, err)
		want := map[string][]WaitingStart{
			keyed.Key: {{Role: claim.RoleTester, Claim: agent, QueuedAt: older}},
			plain.Key: {{Role: claim.RoleTester, Claim: own, QueuedAt: older}},
		}
		if !maps.EqualFunc(waiting, want, sameStarts) {
			t.Fatalf("the starts that wait for their pod = %+v, want %+v: each start once, by the claim it reaches", waiting, want)
		}
		waiting, err = records.StartsWaitingForPod(ctx, tx, "LEGION", keyed.Key)
		must(t, err)
		if want := map[string][]WaitingStart{keyed.Key: want[keyed.Key]}; !maps.EqualFunc(waiting, want, sameStarts) {
			t.Fatalf("the starts of %s that wait for their pod = %+v, want %+v: that issue's starts alone", keyed.Key, waiting, want)
		}
	})
}
