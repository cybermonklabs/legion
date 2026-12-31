//go:build testhooks

package apitest

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func ciNumberOf(value any) int64 {
	switch number := value.(type) {
	case float64:
		return int64(number)
	case int:
		return int64(number)
	case int64:
		return number
	}
	return 0
}

func ciRunAppOf(run map[string]any) int64 {
	app, _ := run["app"].(map[string]any)
	return ciNumberOf(app["id"])
}

func ciRunSuiteOf(run map[string]any) int64 {
	suite, _ := run["check_suite"].(map[string]any)
	return ciNumberOf(suite["id"])
}

func DeliverListenerCIRuns(t *testing.T, rig *ListenerCIRig, repo string, number int, sha string, runs []map[string]any, workflows ...CiWorkflowRun) {
	t.Helper()
	RecordListenerCIRuns(t, rig, repo, number, sha, runs)
	DeliverListenerCISuites(t, rig, repo, number, sha, runs, workflows...)
}

func DeliverListenerCISuites(t *testing.T, rig *ListenerCIRig, repo string, number int, sha string, runs []map[string]any, workflows ...CiWorkflowRun) {
	t.Helper()
	folded := map[int64]bool{}
	for _, run := range workflows {
		FoldListenerCIWorkflowRun(t, rig, repo, number, sha, run)
		folded[run.Suite] = true
	}
	for _, run := range runs {
		suite := ciRunSuiteOf(run)
		if ciRunAppOf(run) != cichecks.GitHubActionsAppID || suite == 0 || folded[suite] {
			continue
		}
		FoldListenerCIWorkflowRun(t, rig, repo, number, sha, CiWorkflowRun{Suite: suite, Path: CiWorkflowPath, Event: "pull_request",
			RunID: suite, Attempt: 1, StartedAt: CiSuiteStartedAt})
		folded[suite] = true
	}
}

func RecordListenerCIRuns(t *testing.T, rig *ListenerCIRig, repo string, number int, sha string, runs []map[string]any) {
	t.Helper()
	for _, observation := range ListenerCIObservations(repo, number, sha, runs) {
		if _, err := rig.Store.Record(testnats.Context(t), observation); err != nil {
			t.Fatalf("record %s#%d's check run %d: %v", repo, number, observation.CheckRunID, err)
		}
	}
}

func ListenerCIObservations(repo string, number int, sha string, runs []map[string]any) []contracts.CIObservation {
	owner, name, _ := strings.Cut(repo, "/")
	observations := make([]contracts.CIObservation, 0, len(runs))
	for _, run := range runs {
		runName, _ := run["name"].(string)
		status, _ := run["status"].(string)
		conclusion, _ := run["conclusion"].(string)
		url, _ := run["html_url"].(string)
		started, _ := run["started_at"].(string)
		completed, _ := run["completed_at"].(string)
		observedAt := completed
		if observedAt == "" {
			observedAt = started
		}
		observation := contracts.CIObservation{Owner: owner, Repo: name, Number: strconv.Itoa(number), SHA: sha,
			CheckName: contracts.CheckNameKey(runName), CheckRunID: uint64(CiRunIDOf(run)), URL: url,
			Status: status, Conclusion: conclusion, ObservedAt: observedAt, StartedAt: started, CompletedAt: completed}
		if app := ciRunAppOf(run); app != 0 {
			observation.AppID = strconv.FormatInt(app, 10)
		}
		if suite := ciRunSuiteOf(run); suite != 0 {
			observation.SuiteID = strconv.FormatInt(suite, 10)
		}
		observations = append(observations, observation)
	}
	return observations
}

func FoldListenerCIWorkflowRun(t *testing.T, rig *ListenerCIRig, repo string, number int, sha string, run CiWorkflowRun) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	if _, err := rig.Store.RecordSuiteEvent(testnats.Context(t), contracts.SuiteEventObservation{Owner: owner, Repo: name,
		Number: strconv.Itoa(number), SHA: sha, SuiteID: strconv.FormatInt(run.Suite, 10), Event: run.Event, Path: run.Path,
		RunID: strconv.FormatInt(run.RunID, 10), Attempt: run.Attempt, RunStartedAt: run.StartedAt}); err != nil {
		t.Fatalf("fold suite %d's workflow run into %s#%d's record: %v", run.Suite, repo, number, err)
	}
}

func CiReadWholeSHA(t *testing.T, database *store.Store, repo string, number int) string {
	t.Helper()
	var sha *string
	if err := database.Pool.QueryRow(t.Context(),
		`select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&sha); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("Dispatch holds no row of %s#%d", repo, number)
		}
		t.Fatalf("read the whole-read request of %s#%d: %v", repo, number, err)
	}
	if sha == nil {
		return ""
	}
	return *sha
}
