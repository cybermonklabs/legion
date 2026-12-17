package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/daemon/daemontest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// completionHeldSource pauses once after the real source reads the record (StateSource.Record).
// A second transaction commits while that read transaction is still open. The route
// must read its claim, issue, phase rows, plan and retro from the original snapshot afterwards.
type completionHeldSource struct {
	api.StateSource
	once    sync.Once
	read    chan struct{}
	release chan struct{}
}

func (s *completionHeldSource) Record(ctx context.Context, tx pgx.Tx, key string, caller *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	state, claims, err := s.StateSource.Record(ctx, tx, key, caller)
	if err != nil {
		return api.State{}, nil, err
	}
	s.once.Do(func() {
		close(s.read)
		select {
		case <-s.release:
		case <-ctx.Done():
		}
	})
	if err := ctx.Err(); err != nil {
		return api.State{}, nil, err
	}
	return state, claims, nil
}

func TestTheClaimedRecordKeepsClaimIssueRowsAndPlanInOneSnapshot(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	const key = "LEGION-390"
	const token claim.Token = "legion-legion-legion-390-implementer"
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-300", Issue: key,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateRetired}
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		// The run's first phase writes its row before any task starts, and the run takes task
		// attestations, the column's default, from then on.
		if err := records.MarkRunStarted(ctx, tx, key, 1, "LEGION-300", observedAt, true); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-completion-snapshot",
			Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: observedAt}
		// A's implementer step passed at head-a before its tester started.
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Test the widget.", State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, PassedHead: "head-a"},
			{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Merge the widget.", Needs: []string{"a"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
			{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		}
		if err := recordtest.PutPlan(ctx, tx, records, version, tasks, steps); err != nil {
			return err
		}
		if err := daemontest.WriteIssue(ctx, tx, records, observedIssue(key, "LEGION-300", "LEGION-300", "testing", phase.Testing)); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: token,
			StepTask: "a", StepPlace: 2, Entry: 1, EntryRaisedAt: observedAt}); err != nil {
			return err
		}
		if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"),
			record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.RunStart{Claim: token, StartedAt: observedAt,
				Entry: record.RunEntry{Entry: 1}, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleTester),
						Agent: string(token), Generation: 1, StartedAt: &observedAt}
				}}); err != nil {
			return err
		}
		return r.claims.PutClaimTx(ctx, tx, c)
	})

	held := &completionHeldSource{StateSource: r.src, read: make(chan struct{}), release: make(chan struct{}, 1)}
	t.Cleanup(func() { close(held.release) })
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Project: "legion", State: held, StateTransactions: r.claims.Pool(), Record: r.scoped, OperatorToken: testOperatorToken, Log: quietLogger(),
	}).Handler
	request := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorStateRequest("/legion/v1/issues/"+key+"/record?claim="+string(token)))
		return response
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- request() }()
	testwait.Receive(t, "the real state source to read its claims and issue", held.read)

	// The issue, retained claim entry, latest phases row, task places and stored run change in one
	// transaction, without changing the claim's immutable primary role. The retained snapshot must
	// still name the testing run; a retro read outside it also changes false to true.
	r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		c.ServingGeneration, c.ServedEntry = 1, 2
		if err := r.claims.PutClaimTx(ctx, tx, c); err != nil {
			return err
		}
		prior, found, err := records.RunOfClaim(ctx, tx, key, 1, token)
		if err != nil {
			return err
		}
		if !found {
			t.Fatal("the concurrent update found no testing run")
		}
		if _, _, err := records.EndRun(ctx, tx, prior.Ref, ""); err != nil {
			return err
		}
		// A's tester reports a pass of A's work at head-a, which its completion keeps as the
		// attestation that lets A finish done (workflow's keepCompletionAttestations).
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "a", Position: 2,
			Entry: 1, SourceHead: "head-a", ReadHead: "head-a", Verdict: "pass"}); err != nil {
			return err
		}
		// B starts once A is done, its join reads A's passed head, and its implementer step passes
		// at head-b, the head its pass writes as its joined head too.
		if err := recordtest.PutTasks(ctx, tx, records, observedAt.Add(time.Second), []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
			{Issue: key, Generation: 1, Task: "b", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge},
				JoinedHead: "head-b", JoinedInputs: map[string]string{"a": "head-a"}, PassedHead: "head-b"},
		}); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := daemontest.WriteIssue(ctx, tx, records, *issue); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: token,
			StepTask: "b", StepPlace: 1, Entry: 2, EntryRaisedAt: observedAt.Add(time.Second)}); err != nil {
			return err
		}
		started := observedAt.Add(time.Second)
		if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "b"),
			record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{Claim: token, StartedAt: started,
				Entry: record.RunEntry{Entry: 2}, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "b", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer),
						Agent: string(token), Generation: 1, StartedAt: &started}
				}}); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, key, 1, observedAt); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(ctx, tx, key, 1, "LEGION-300", observedAt.Add(time.Minute),
			observedAt.Add(time.Hour), token, 2)
	})
	held.release <- struct{}{}
	assertRecord := func(response *httptest.ResponseRecorder, standing, completion string, retroReport bool) {
		t.Helper()
		var body struct {
			Phase                 string `json:"phase"`
			CompletionPhase       string `json:"completionPhase"`
			CompletionRetroReport *bool  `json:"completionRetroReport"`
		}
		if response.Code != http.StatusOK {
			t.Fatalf("claimed record = %d %s", response.Code, response.Body)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Phase != standing || body.CompletionPhase != completion || body.CompletionRetroReport == nil || *body.CompletionRetroReport != retroReport {
			t.Fatalf("claimed record = %+v, want phase %s, completionPhase %s and completionRetroReport %t", body, standing, completion, retroReport)
		}
	}
	assertRecord(testwait.Receive(t, "the claimed record from the retained snapshot", answered), "testing", "testing", false)
	assertRecord(request(), "merging", "retro", true)
	// No ServingRetro marker backs this retained phase turn. Its generation/entry fallback
	// identifies only an open retro, so closing the row changes the descriptor back to false.
	r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		_, _, err := records.EndRetroAfterClose(ctx, tx, key, 1, observedAt.Add(2*time.Minute),
			record.RetroOutcomePassed, record.RetroEndReport)
		return err
	})
	assertRecord(request(), "merging", "retro", false)
}
