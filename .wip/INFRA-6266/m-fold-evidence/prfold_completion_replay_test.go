package api

//ci:reads packages/daemon/internal/workflow/prfoldmodel/** TestPullRequestFoldModelCompletionAgreesWithTheCode drives the real completion route

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestPullRequestFoldModelCompletionAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	// The fixture is GitHub, not an adapter implementation of the completion read. The API has to
	// make the request and count the deciding review before it applies the completion itself.
	var mu sync.Mutex
	reviewList := "[]"
	api := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/42/reviews":
			io.WriteString(w, reviewList)
		case "/repos/acme/widgets/pulls/42":
			fmt.Fprintf(w, `{"number":42,"state":"open","head":{"sha":%q,"ref":"legion/LEGION-208"},"base":{"ref":"main"},"mergeable":true,"mergeable_state":"clean"}`, headSHA)
		default:
			http.NotFound(w, r)
		}
	}})
	h := newWorkflowHandoffHarness(t, &handoffGitHub{url: api.URL}, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Reviewing)
	seedEntry(t, h, "LEGION-208", claim.RoleReviewer, 1)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
	handoff := reviewer.writeHandoff("review", 1)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3, ReviewAppLogin: "legion-reviewer[bot]"}, nil)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records, Handlers: []intake.Handler{engine}, Dispatch: h.handoffs,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Tokens: handoffTokens{}, GitHubAPI: api.URL,
	}).Handler
	q := modelreplay.Quint(t)
	for _, trace := range q.Run(t, modelreplay.RunOptions{Main: "packages/daemon/internal/workflow/prfoldmodel/replay.qnt", Module: "fold_replay_completion", Seed: "0x626604", Traces: 1, Samples: 1, Steps: 5}) {
		modelreplay.Replay(t, trace, func(st modelreplay.State) error {
			state := foldAPIVar(st.Vars, "s").(modelreplay.Record)
			want := state["r"].(modelreplay.Record)
			event := foldAPIVar(st.Vars, "last").(modelreplay.Record)
			var fact intake.Fact
			switch event["k"] {
			case "settle":
				fact = intake.PullRequestChecks{Repo: "acme/widgets", Number: 42, HeadSHA: headSHA, Generation: 1, Snapshot: "ok", CheckRuns: []record.AttemptRun{{Name: "A", ID: 1}, {Name: "B", ID: 1}}}
			case "merge-read":
				fact = intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, HeadSHA: headSHA, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: time.Unix(1700000001, 0).UTC(), ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded}
			case "submit":
				body := fmt.Sprintf("reviewed\n\n<!-- legion: {\"session\":%q,\"phase\":\"review\",\"head\":%q,\"entry\":\"1\"} -->", reviewer.session, headSHA)
				mu.Lock()
				reviewList = fmt.Sprintf(`[{"id":1,"user":{"login":"legion-reviewer[bot]"},"state":"APPROVED","body":%q,"commit_id":%q,"submitted_at":"2026-09-23T00:00:05Z"}]`, body, headSHA)
				mu.Unlock()
			case "complete":
				response := h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Commit: headSHA, HandoffID: handoff, HandoffVersion: 1})
				if response.Code != http.StatusOK {
					return fmt.Errorf("completion HTTP=%d body=%s", response.Code, response.Body.String())
				}
			}
			if fact != nil {
				result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "model-replay", fmt.Sprintf("completion-%d", st.Index), fact, engine)
				if err != nil || result.Refusal != nil {
					return fmt.Errorf("apply %s: %v %v", event["k"], result.Refusal, err)
				}
			}
			var gotPhase string
			if err := h.store.Pool().QueryRow(t.Context(), "select phase from issues where key=$1", "LEGION-208").Scan(&gotPhase); err != nil {
				return err
			}
			row := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer)
			if gotPhase != want["phase"].(string) {
				return fmt.Errorf("phase Go=%s model=%s: completing reviewer did not count the review GitHub holds before judging", gotPhase, want["phase"])
			}
			expectedRow := want["row"].(modelreplay.Record)
			completed := row != nil && row.Completed()
			if completed != expectedRow["completed"].(bool) {
				return fmt.Errorf("completion persisted Go=%v model=%v", completed, expectedRow["completed"])
			}
			if row != nil && row.Decision != nil {
				if row.Decision.State != expectedRow["dstate"].(string) {
					return fmt.Errorf("decision Go=%s model=%s", row.Decision.State, expectedRow["dstate"])
				}
				if row.Decision.State != "" && row.Decision.Head != headSHA {
					return fmt.Errorf("decision names head %s, want %s", row.Decision.Head, headSHA)
				}
			}
			if completed && (row.HandoffRecord != handoff || row.HandoffVersion != 1) {
				return fmt.Errorf("completion records %s v%d, want %s v1", row.HandoffRecord, row.HandoffVersion, handoff)
			}
			return nil
		})
	}
}
func foldAPIVar(values modelreplay.Record, name string) modelreplay.Value {
	var found modelreplay.Value
	n := 0
	for k, v := range values {
		if k == name || strings.HasSuffix(k, "::"+name) {
			found = v
			n++
		}
	}
	if n != 1 {
		panic(fmt.Sprintf("expected one %s, found %d", name, n))
	}
	return found
}
