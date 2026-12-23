package cistore

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestZZRecordSizeOfTheLinux3358Fixture(t *testing.T) {
	dir := os.Getenv("RECORD_SIZE_FIXTURES")
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := testnats.Context(t)
	const owner, repo, number, sha = "example-org", "example-repo", "1", "abcdef1234567890abcdef1234567890abcdef12"
	runs, err := os.ReadFile(filepath.Join(dir, "check-runs-two-workflows.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for line := range bytes.Lines(runs) {
		var run struct {
			ID          uint64 `json:"id"`
			Name        string `json:"name"`
			Status      string `json:"status"`
			Conclusion  string `json:"conclusion"`
			URL         string `json:"html_url"`
			StartedAt   string `json:"started_at"`
			CompletedAt string `json:"completed_at"`
			App         struct {
				ID int64 `json:"id"`
			} `json:"app"`
			Suite struct {
				ID int64 `json:"id"`
			} `json:"check_suite"`
		}
		if err := json.Unmarshal(line, &run); err != nil {
			t.Fatal(err)
		}
		observed := run.CompletedAt
		if observed == "" {
			observed = run.StartedAt
		}
		observation := contracts.CIObservation{Owner: owner, Repo: repo, Number: number, SHA: sha,
			CheckName: contracts.CheckNameKey(run.Name), CheckRunID: run.ID, URL: run.URL, Status: run.Status,
			Conclusion: run.Conclusion, ObservedAt: observed, StartedAt: run.StartedAt,
			AppID: strconv.FormatInt(run.App.ID, 10), SuiteID: strconv.FormatInt(run.Suite.ID, 10), CompletedAt: run.CompletedAt}
		if err := s.Record(ctx, observation); err != nil {
			t.Fatalf("record run %d: %v", run.ID, err)
		}
		count++
	}
	suites := 0
	workflows, err := os.ReadFile(filepath.Join(dir, "workflow-runs-two-workflows.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.Lines(workflows) {
		var run struct {
			ID           int64  `json:"id"`
			CheckSuiteID int64  `json:"check_suite_id"`
			Path         string `json:"path"`
			Event        string `json:"event"`
			RunAttempt   int    `json:"run_attempt"`
			RunStartedAt string `json:"run_started_at"`
		}
		if err := json.Unmarshal(line, &run); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordSuiteEvent(ctx, contracts.SuiteEventObservation{Owner: owner, Repo: repo, Number: number, SHA: sha,
			SuiteID: strconv.FormatInt(run.CheckSuiteID, 10), Event: run.Event, Path: run.Path,
			RunID: strconv.FormatInt(run.ID, 10), Attempt: run.RunAttempt, RunStartedAt: run.RunStartedAt}); err != nil {
			t.Fatalf("fold suite %d: %v", run.CheckSuiteID, err)
		}
		suites++
	}
	entry, err := s.watcher.KV().WatchHandle().Get(ctx, Key(owner, repo, number, sha))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("RECORDSIZE runs=%d suites=%d bytes=%d", count, suites, len(entry.Value()))
}
