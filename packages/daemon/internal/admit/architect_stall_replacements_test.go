package admit

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAFailedRootArchitectIsRetriedWithoutAControllerNotice(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				registerController(t, pool)
			}
			a := quiet(t, 1)
			f := architectWakeRoot("LEGION-820")
			f.state, f.task = supervise.StateFailed, false
			seedArchitectWakeRoot(t, pool, f)
			if !entrySweepGateOpens(t, pool, a) {
				t.Fatal("the entry sweep did not open for the failed root architect")
			}
			applySweep(t, pool, a, "failed-1")
			starts := architectStartsOf(t, pool, f.key)
			if len(starts) != 1 || starts[0].FreshSession || starts[0].Task != "" || starts[0].Tree != f.key || starts[0].Generation != f.generation {
				t.Fatalf("failed claim starts = %+v; want one taskless retry of its session", starts)
			}
			if entrySweepGateOpens(t, pool, a) {
				t.Fatal("the entry sweep still opens while the retry is queued")
			}
			applySweep(t, pool, a, "failed-2")
			if starts := architectStartsOf(t, pool, f.key); len(starts) != 1 {
				t.Fatalf("a second pass queued %d starts; want the one retry", len(starts))
			}
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("the failed root architect reached the controller: %v", wakes)
			}
		})
	}
}

func TestAFailingRetryKeepsItsBackoffAndANewFailureGetsANewRetry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	a := quiet(t, 1)
	f := architectWakeRoot("LEGION-820")
	f.state, f.task = supervise.StateFailed, false
	seedArchitectWakeRoot(t, pool, f)
	applySweep(t, pool, a, "first-failure")
	var row int64
	if err := pool.QueryRow(t.Context(), `update outbox set attempts = 1 where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' returning id`, f.key).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update claims set last_start_row = $1 where issue = $2`, row, f.key); err != nil {
		t.Fatal(err)
	}
	applySweep(t, pool, a, "retry-failed-against-the-claim")
	if starts := architectStartsOf(t, pool, f.key); len(starts) != 1 {
		t.Fatalf("a retry that failed against the claim gained %d starts; want its own row alone, on its backoff", len(starts))
	}
	if _, err := pool.Exec(t.Context(), `delete from outbox where id = $1`, row); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update claims set generation = generation + 1 where issue = $1`, f.key); err != nil {
		t.Fatal(err)
	}
	applySweep(t, pool, a, "next-failure")
	if starts := architectStartsOf(t, pool, f.key); len(starts) != 1 || starts[0].Task != "" {
		t.Fatalf("the next failed launch queued %+v; want one new taskless retry", starts)
	}
}

func TestOnlyAFailedRootArchitectIsRetried(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateRetired, supervise.StateSuspended} {
		t.Run(string(state), func(t *testing.T) {
			pool := migratedPool(t)
			a := quiet(t, 1)
			f := architectWakeRoot("LEGION-820")
			f.state, f.task = state, false
			seedArchitectWakeRoot(t, pool, f)
			applySweep(t, pool, a, "held-1")
			applySweep(t, pool, a, "held-2")
			if starts := architectStartsOf(t, pool, f.key); len(starts) != 0 {
				t.Fatalf("%s claim queued starts: %+v", state, starts)
			}
		})
	}
}

func TestAFailedRootArchitectWaitsOnlyForItsDeclaredOpenAsk(t *testing.T) {
	t.Parallel()
	const issue, waited = "LEGION-820", "ask-waited"
	for _, tc := range []struct {
		name, ask string
		open      bool
		starts    int
	}{
		{name: "matching open ask", ask: waited, open: true},
		{name: "unrelated open ask", ask: "ask-other", open: true, starts: 1},
		{name: "matching closed ask", ask: waited, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			f := architectWakeRoot(issue)
			f.state, f.task, f.stands = supervise.StateFailed, false, phase.AwaitingPerson
			f.awaiting = &record.Awaiting{Ask: waited, Since: record.EventMark{Seq: 2, At: fixedNow}}
			seedArchitectWakeRoot(t, pool, f)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutRootAsk(t.Context(), tx, record.RootAsk{
					Issue: issue, Ask: tc.ask, Kind: record.AskQuestion, Seq: 2,
					Open: tc.open, ByTree: true, WaitingOn: "human", WaitingOnSeq: 2,
				}); err != nil {
					t.Fatalf("record the ask: %v", err)
				}
			})
			applySweep(t, pool, quiet(t, 1), "failed-person-wait")
			if starts := architectStartsOf(t, pool, issue); len(starts) != tc.starts {
				t.Fatalf("admission queued %d starts of the failed architect, want %d", len(starts), tc.starts)
			}
		})
	}
}

func TestAFailedRootArchitectWaitsForItsOpenSpecReview(t *testing.T) {
	t.Parallel()
	const issue, artifact = "LEGION-822", "artifact-LEGION-822"
	for _, tc := range []struct {
		name, requestArtifact string
		open                  bool
		starts                int
	}{
		{name: "matching open review", requestArtifact: artifact, open: true},
		{name: "matching closed review", requestArtifact: artifact, starts: 1},
		{name: "unrelated open review", requestArtifact: "artifact-other", open: true, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			f := architectWakeRoot(issue)
			f.state, f.task, f.stands, f.registered = supervise.StateFailed, false, phase.AwaitingPerson, true
			f.awaiting = &record.Awaiting{GateVersion: 1, Artifact: artifact, Since: record.EventMark{Seq: 3, At: fixedNow}}
			seedArchitectWakeRoot(t, pool, f)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutRootAsk(t.Context(), tx, record.RootAsk{
					Issue: issue, Ask: "ask-review", Kind: record.AskApproval, Artifact: tc.requestArtifact,
					Open: tc.open, Seq: 2, WaitingOn: "human", WaitingOnSeq: 3, ByTree: true,
				}); err != nil {
					t.Fatalf("record the approval request: %v", err)
				}
			})
			applySweep(t, pool, quiet(t, 1), "failed-spec-review-wait")
			if starts := architectStartsOf(t, pool, issue); len(starts) != tc.starts {
				t.Fatalf("admission queued %d starts of the failed architect, want %d", len(starts), tc.starts)
			}
		})
	}
}

func TestAdmissionRetriesAFailedArchitectAccordingToTheRegisteredSpecReview(t *testing.T) {
	t.Parallel()
	const key, artifact, request = "LEGION-822", "artifact-LEGION-822", "ask-review"
	for _, tc := range []struct {
		name      string
		policy    config.DesignGate
		stands    phase.Phase
		agentTurn bool
		starts    int
	}{
		{name: "open gate with unanswered review", policy: config.DesignGateOff, stands: phase.AwaitingPerson, starts: 1},
		{name: "committed hand-back before reconciliation", policy: config.DesignGateRootIssues, stands: phase.Admitted},
		{name: "review waits on the agent", policy: config.DesignGateRootIssues, stands: phase.Admitted, agentTurn: true, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			f := architectWakeRoot(key)
			f.state, f.task, f.stands = supervise.StateFailed, false, tc.stands
			if tc.stands == phase.AwaitingPerson {
				f.awaiting = &record.Awaiting{GateVersion: 1, Artifact: artifact, Since: record.EventMark{Seq: 3, At: fixedNow}}
			}
			seedArchitectWakeRoot(t, pool, f)
			a := newAdmissionWithGate(t, 1, tc.policy, nil)
			fact := intake.GateRegistered{Issue: key, ArtifactID: artifact, Version: 1, DispatchVersion: 1,
				Since: record.EventMark{Seq: 4, At: fixedNow}, RequestAsk: request, RequestWaitsOnAgent: tc.agentTurn}
			if got, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", "register", fact, a.engine); err != nil || got.Refusal != nil {
				t.Fatalf("register the spec without a reconciliation pass: %+v, %v", got, err)
			}
			root := issue(t, pool, key)
			openGate := tc.policy == config.DesignGateOff
			if root.Phase != tc.stands || record.GateOpen(*storedGate(t, pool, key)) != openGate {
				t.Fatalf("registration left %s in %s, want %s and gate open=%v", key, root.Phase, tc.stands, openGate)
			}
			if openGate && (root.Awaiting == nil || root.Awaiting.AnsweredAt != nil) {
				t.Fatalf("the open gate wait = %+v, want it still unanswered", root.Awaiting)
			}
			if tc.stands == phase.Admitted && (root.DeclaredSeq != 0) == tc.agentTurn {
				t.Fatalf("hand-back at %d with the request waiting on the agent=%v", root.DeclaredSeq, tc.agentTurn)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				ask, err := record.NewStore().RootAsk(t.Context(), tx, key, request)
				if err != nil || ask == nil || !ask.Open || !ask.GateRequestOf(artifact) || ask.WithHuman() == tc.agentTurn {
					t.Fatalf("mirrored approval request = %+v, %v", ask, err)
				}
			})
			if starts := architectStartsOf(t, pool, key); len(starts) != 0 {
				t.Fatalf("registration queued %d starts, want none before the entry sweep", len(starts))
			}
			if owed := entrySweepGateOpens(t, pool, a); owed != (tc.starts != 0) {
				t.Errorf("entry work owed = %v, want %v", owed, tc.starts != 0)
			}
			applySweep(t, pool, a, "failed-architect")
			if starts := architectStartsOf(t, pool, key); len(starts) != tc.starts {
				t.Fatalf("admission queued %d starts of the failed architect, want %d", len(starts), tc.starts)
			}
		})
	}
}

func ageUnattemptedArchitectStarts(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update outbox set created_at = now() - make_interval(secs => $2)
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and attempts = 0 and lease_token = ''`,
		key, (workflow.StrandedReleaseWake + time.Minute).Seconds())
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("age the queued architect start of %s past the bound: %v, %v; want at least one row", key, tag, err)
	}
}
