package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A local part has no repository in the proof. With a different joined head the route must
// still ask GitHub about that part in the issue's repository. The same-head control needs no
// comparison, and the diverged control cannot be accepted as a join.
func TestALocalPartSinkComparesHeadsInTheIssuesRepository(t *testing.T) {
	t.Parallel()
	const issueKey = "LEGION-208"
	const source = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const joined = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	h := newHarness(t)
	seedIssueAt(t, h, issueKey, phase.Admitted)
	pool, records := h.store.Pool(), record.NewStore()
	var position completionPosition
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		version := record.PlanVersion{Issue: issueKey, Generation: issue.Generation, Version: 1,
			ArtifactID: planDoc, Source: record.PlanSourceOwner, GivenAt: time.Now().UTC()}
		tasks := []record.PlanTask{
			{Issue: issueKey, Generation: issue.Generation, Task: "group", PlanVersion: 1, Owner: "architect",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			{Issue: issueKey, Generation: issue.Generation, Task: "part", PlanVersion: 1, PartOf: "group", State: record.TaskDone},
		}
		steps := []record.PlanStep{
			{Issue: issueKey, Generation: issue.Generation, Task: "group", Position: 1, Role: "sub-owner", Agent: "sub-owner"},
			{Issue: issueKey, Generation: issue.Generation, Task: "part", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issueKey, issue.Generation, "part", source); err != nil {
			return err
		}
		seeded, err := recordtest.SeedAt(ctx, tx, records, *issue, phase.Step)
		if err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issueKey, issue.Generation)
		position = completionPosition{issue: &seeded, plan: stored, task: "group"}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, head, comparison, refusal string
		calls                           int32
	}{
		{name: "same head needs no compare", head: source},
		{name: "different head includes the part", head: joined, comparison: "ahead", calls: 1},
		{name: "different head misses the part", head: joined, comparison: "diverged", calls: 1, refusal: "PARTS_NOT_JOINED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				if want := "/repos/acme/widgets/compare/" + source + "..." + tc.head; req.Method != http.MethodGet || req.URL.Path != want {
					t.Errorf("GitHub request = %s %s; want GET %s", req.Method, req.URL.Path, want)
					http.NotFound(w, req)
					return
				}
				fmt.Fprintf(w, `{"status":%q}`, tc.comparison)
			}))
			defer github.Close()
			s := &server{pool: pool, records: records, tokens: handoffTokens{}, githubAPI: github.URL, log: slog.New(slog.DiscardHandler),
				serving: func(repo ghrepo.Repository) ghrepo.Repository { return repo }}
			answer := httptest.NewRecorder()
			proof, ok := s.readSubOwnerParts(answer, httptest.NewRequest(http.MethodPost, "/legion/v1/handoff/complete", nil), position, tc.head)
			if got := calls.Load(); got != tc.calls {
				t.Errorf("GitHub comparisons = %d; want %d; response %d %s", got, tc.calls, answer.Code, answer.Body)
			}
			if tc.refusal != "" {
				if ok || proof != nil {
					t.Fatalf("an unjoined part produced a proof: %+v", proof)
				}
				refused(t, answer, http.StatusConflict, tc.refusal)
				return
			}
			want := intake.PartInput{Task: "part", Head: source}
			if !ok || proof == nil || proof.Head != tc.head || len(proof.Inputs) != 1 || proof.Inputs[0] != want {
				t.Fatalf("parts read = %+v, accepted %t; want a local proof for %+v at %s; response %d %s", proof, ok, want, tc.head, answer.Code, answer.Body)
			}
		})
	}
}
