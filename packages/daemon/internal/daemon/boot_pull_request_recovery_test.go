package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The start read must recover both lifecycle events that arrived while the daemon was down.
func TestAPullRequestMergedWhileTheDaemonWasDownSettlesAfterBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := workflowConfig(t, workflowNATS(t))
	bootPool := isolatedOutboxPool(t)
	livePool := isolatedOutboxPool(t)
	cfg.PostgresDSN = bootPool.Config().ConnString()
	at := time.Now().UTC().Truncate(time.Second)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{cfg.Project + "-1", cfg.Project + "-2"}
	seed := func(pool *store.Pool) {
		t.Helper()
		records := record.NewStore()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			for i, key := range keys {
				issue := runningRoot(key, phase.Merging)
				if err := records.PutIssue(ctx, tx, issue); err != nil {
					return err
				}
				if _, err := records.OpenTreeLifecycle(ctx, tx, project, key, treelifecycle.AuthorityWorkflow); err != nil {
					return err
				}
				if err := records.MarkRunStarted(ctx, tx, key, 1, key, at.Add(-time.Hour), false); err != nil {
					return err
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: i + 1,
					Branch: claim.IssueBranch(key), Base: "main", HeadSHA: "head", HeadUpdatedAt: at.Add(-time.Minute),
					State: record.PullRequestOpen, Failing: []string{}}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seed open pull requests: %v", err)
		}
	}
	seed(bootPool)
	seed(livePool)
	engine := workflow.New(record.NewStore(), engineConfig(cfg, "", nil), quietLogger())
	for i, fact := range []intake.Fact{
		intake.PullRequestMerged{Repo: "acme/widgets", Number: 1, HeadSHA: "merged-head", Base: "main", MergeSHA: "merge", MergedAt: at},
		intake.PullRequestClosed{Repo: "acme/widgets", Number: 2, HeadSHA: "closed-head", UpdatedAt: at},
	} {
		if _, err := intake.ApplyFact(ctx, livePool, "github", fmt.Sprintf("live-%d", i), fact, engine); err != nil {
			t.Fatalf("apply live fact %d: %v", i, err)
		}
	}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		var number int
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/1":
			number = 1
		case "/repos/acme/widgets/pulls/2":
			number = 2
		case "/repos/acme/widgets":
			_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"main"}`))
			return
		default:
			http.NotFound(w, r)
			return
		}
		head := []string{"merged-head", "closed-head"}[number-1]
		answer := map[string]any{"number": number, "state": "closed", "merged": number == 1,
			"updated_at": at, "head": map[string]any{"sha": head, "ref": claim.IssueBranch(keys[number-1])},
			"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": "acme/widgets"}}}
		if number == 1 {
			answer["merged_at"], answer["merge_commit_sha"] = at, "merge"
		}
		_ = json.NewEncoder(w).Encode(answer)
	}})
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = server.URL
	// Compare the immediate effect of the read with the live fact before either outbox runs.
	o.holdOutbox = func(record.OutboxRow) bool { return true }
	startDaemon(t, cfg, o)

	type observation struct {
		phase phase.Phase
		state record.PullRequestState
		head  string
		clock int64
	}
	read := func(pool *store.Pool, key string) observation {
		t.Helper()
		var result observation
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := record.NewStore().Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			pr, err := record.NewStore().PullRequest(ctx, tx, key)
			if err != nil {
				return err
			}
			if issue == nil || pr == nil {
				return fmt.Errorf("missing issue or pull request %s", key)
			}
			result = observation{issue.Phase, pr.State, pr.HeadSHA, pr.HeadUpdatedAt.UnixNano()}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return result
	}
	for i, key := range keys {
		want := read(livePool, key)
		expected := []record.PullRequestState{record.PullRequestMerged, record.PullRequestClosed}[i]
		if want.state != expected {
			t.Fatalf("live control for %s: state %s, want %s", key, want.state, expected)
		}
		var got observation
		if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
			got = read(bootPool, key)
			return got == want
		}) {
			t.Errorf("boot pull request #%d: %+v; live fact: %+v", i+1, got, want)
		}
	}
}
