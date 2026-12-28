package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func keptFactsRuntime(pool *store.Pool, api string) *workflowRuntime {
	return keptFactsRuntimeRenamed(pool, api, ghrepo.Renames{})
}

func keptFactsRuntimeRenamed(pool *store.Pool, api string, renames ghrepo.Renames) *workflowRuntime {
	return keptFactsRuntimeLogging(pool, api, renames, quietLogger())
}

func keptFactsRuntimeLogging(pool *store.Pool, api string, renames ghrepo.Renames, log *slog.Logger) *workflowRuntime {
	w := reviewReadRuntime(pool, api)
	w.repositories = newRepositories("CAPTURE", renames)
	cfg := config.Config{Project: "CAPTURE", Gates: config.Gates{Design: config.DesignGateRootIssues.Steps()}, RepositoryRenames: renames, AdmissionCap: 1,
		Projects: map[string]config.Project{"CAPTURE": {}}}
	engineCfg := engineConfig(cfg, reviewReadApp, nil)
	engineCfg.Repositories = testRepositories
	w.keptFactsConfig(&engineCfg)
	w.engine, w.admission, w.handlers = composeWorkflow(record.NewStore(), cfg, engineCfg, workflowtest.Core, time.Now, log)
	return w
}

func forgetCapturePullRequest(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `delete from pull_requests where lower(repo) = 'acme/widgets' and number = 86`); err != nil {
		t.Fatalf("forget CAPTURE-1's pull request: %v", err)
	}
}

func keptFactRows(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select kind from kept_pull_request_facts where number = 86 order by stream_created, stream_seq`)
	if err != nil {
		t.Fatalf("read the kept facts of #86: %v", err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds
}

func keptReviewStandIn(t *testing.T, reviews func() string, reads, writerReads *atomic.Int64) string {
	t.Helper()
	return githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			_, _ = w.Write([]byte(`{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"` + captureHead +
				`"},"mergeable":true,"mergeable_state":"clean"}`))
		case "/repos/acme/widgets/pulls/86/reviews":
			reads.Add(1)
			_, _ = w.Write([]byte(reviews()))
		case "/repos/acme/widgets/collaborators/a-writer/permission":
			writerReads.Add(1)
			_, _ = w.Write([]byte(`{"permission":"write","user":{"login":"a-writer"}}`))
		default:
			http.NotFound(w, r)
		}
	}}).URL
}

func captureOpened() intake.PullRequestOpened {
	return intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: captureHead, Base: "main",
		URL: "https://github.com/acme/widgets/pull/86", UpdatedAt: captureHeadUpdated.Add(time.Minute)}
}

func keptReviewOf(id int64, state string, minute int) intake.PullRequestReview {
	at := time.Date(2026, 10, 8, 22, 17, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
	return intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: id, SubmittedAt: at, State: state, CommitID: captureHead,
		HeadSHA: captureHead, Author: "a-writer", Body: state}
}

func keepAt(w *workflowRuntime, seq uint64, review intake.PullRequestReview) error {
	ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: seq}, time.Now())
	_, err := intake.ApplyFact(ctx, w.pool, "github", "review-"+strconv.FormatInt(review.ID, 10), review, w.handlers...)
	return err
}

var keptStream = time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
