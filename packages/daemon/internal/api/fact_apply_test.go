package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var (
	implementingPlace = record.StepPlace{Task: "default", Kind: "step", Place: 2}
	testingPlace      = record.StepPlace{Task: "default", Kind: "step", Place: 3}
	acceptingPlace    = record.StepPlace{Task: "default", Kind: "step", Place: 5}
	retroPlace        = record.StepPlace{Task: "default", Kind: "retro", Place: 0}
)

type streamWait struct {
	claim   claim.Token
	applied int
}

type awaitRig struct {
	h        *harness
	facts    *factRecorder
	statuses *statusRecorder
	mu       sync.Mutex
	waits    []streamWait
}

func newAwaitRig(t *testing.T) *awaitRig {
	t.Helper()
	h := newHarness(t)
	r := &awaitRig{h: h, facts: &factRecorder{}, statuses: &statusRecorder{issues: map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", LastSeq: 7}}}}
	h.handoffs = r.statuses
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{r.facts}, Dispatch: r.statuses, PluginRelaunchable: true,
		Releaser: h.runtime, Trees: h.store, Tokens: handoffTokens{}, GitHubAPI: newHandoffGitHub(t).url,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AwaitStream: func(_ context.Context, token claim.Token) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.waits = append(r.waits, streamWait{claim: token, applied: len(r.facts.recorded())})
		},
	}).Handler
	return r
}

func (r *awaitRig) made() []streamWait {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.waits)
}

func (r *awaitRig) runs(t *testing.T, issue string, place record.StepPlace, agent claim.Token) {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(context.Background(), r.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		recorded, err := records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if recorded == nil {
			return fmt.Errorf("%s is not recorded", issue)
		}
		open, err := records.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		for _, run := range open {
			if run.Ref.Place() != place {
				continue
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		_, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, issue, recorded.Generation, place.Task), record.TaskPlace{Kind: place.Kind, Position: place.Place}, record.RunStart{Claim: agent, StartedAt: at,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: place.Task, Step: place.Place, Kind: place.Kind, Agent: string(agent), Generation: recorded.Generation, StartedAt: &at}
			}})
		return err
	}); err != nil {
		t.Fatalf("start the step of %s at %+v under %s: %v", issue, place, agent, err)
	}
}

func TestAFactNoAgentRequestedWaitsForNothing(t *testing.T) {
	t.Parallel()
	r := newAwaitRig(t)
	worker, _ := r.h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	r.h.ready(worker, "ses_implementer", 1)
	workingIssue(t, r.h, phase.Implementing)
	r.runs(t, "LEGION-209", implementingPlace, worker)
	if recorder := r.h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(worker)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if recorder := r.h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(worker)+"/retry", nil); recorder.Code != http.StatusAccepted {
		t.Fatalf("the operator's retry = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	if applied := r.facts.recorded(); len(applied) != 1 {
		t.Fatalf("the operator's retry applied %#v, want its one fact", applied)
	}

	seedTree(t, r.h, "LEGION-300", "LEGION-301", "LEGION-302")
	setIssue(t, r.h, "LEGION-301", func(issue *record.Issue) { issue.Phase = phase.Accepting })
	setIssue(t, r.h, "LEGION-302", func(issue *record.Issue) { issue.Phase = phase.Implementing })
	architect := newLiveClaim(t, r.h, "LEGION-300", claim.RoleArchitect)
	implementer, _ := r.h.launchIn("LEGION-300", "LEGION-302", claim.RoleImplementer)
	r.runs(t, "LEGION-301", acceptingPlace, architect.token)
	r.runs(t, "LEGION-302", implementingPlace, implementer)
	if back := r.h.request(http.MethodPost, "/legion/v1/phase/backward", map[string]any{
		"grantId": architect.grant(t), "issue": "LEGION-302", "to": "planning", "reason": "the plan needs another look",
	}, nil); back.Code != http.StatusOK {
		t.Fatalf("the architect's move back of LEGION-302 = %d: %s", back.Code, back.Body)
	}

	seedIssueAt(t, r.h, "LEGION-208", phase.Testing)
	tester := newLiveClaim(t, r.h, "LEGION-208", claim.RoleTester)
	r.runs(t, "LEGION-208", testingPlace, tester.token)
	written := tester.report("test", 1)
	refused(t, r.h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "ran the suite", Report: written}),
		http.StatusBadRequest, "TESTER_VERDICT_REQUIRED")
	seedIssueAt(t, r.h, "LEGION-400", phase.Implementing)
	other := newLiveClaim(t, r.h, "LEGION-400", claim.RoleArchitect)
	refused(t, r.h.request(http.MethodPost, "/legion/v1/phase/backward", map[string]any{
		"grantId": other.grant(t), "issue": "LEGION-301", "to": "implementing", "reason": "not this architect's tree",
	}, nil), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")

	if made := r.made(); len(made) != 0 {
		t.Fatalf("the waits made = %+v, want none", made)
	}
	if applied := r.facts.recorded(); len(applied) != 2 {
		t.Fatalf("the facts applied = %#v, want the operator's retry and the move back", applied)
	}
}
