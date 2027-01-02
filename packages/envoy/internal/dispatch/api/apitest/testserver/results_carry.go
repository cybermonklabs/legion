//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// CarryServerOptions connects a test server to the fixture's worker and synthetic GitHub App.
func CarryServerOptions(t *testing.T, ranges *apitest.CarryRanges, other http.HandlerFunc) TestServerOptions {
	t.Helper()
	if other == nil {
		other = http.NotFound
	}
	options := TestServerOptions{}
	options.ConflictWorker = ranges.Worker
	options.App = &auth.AppConfig{ClientID: "Iv1.dispatch-carry", PEM: apitest.FixtureAppPEM(t)}
	options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: ranges.GitHub(other)})
	return options
}

type CarryRig struct {
	*MarksRig
	ranges *apitest.CarryRanges
}

func NewCarryRig(t *testing.T, verification string) *CarryRig {
	t.Helper()
	ranges := apitest.NewCarryRanges(t)
	handler, database, _ := NewTestServer(t, CarryServerOptions(t, ranges, nil))
	r := &CarryRig{MarksRig: &MarksRig{Handler: handler, Database: database}, ranges: ranges}
	r.Project(t, apitest.MarksProject, apitest.MarksOwnRepo)
	r.FileIssue(t, apitest.MarksProject, 1)
	apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+apitest.CarryIssue, "verification.md", verification)
	HoldRole(t, r.Handler, apitest.CarryIssue, "tester", apitest.CarrySession)
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	return r
}

func (r *CarryRig) ConfirmCarry(t *testing.T, repo string, number int, from, to string) {
	t.Helper()
	r.ranges.Confirm(t, r.Database, repo, number, from, to)
}

// OmitBaseMergesOnly makes the fixture's conflict worker answer as one built before base_merges_only.
func (r *CarryRig) OmitBaseMergesOnly() {
	r.ranges.OmitBaseMergesOnly()
}

func (tour *RouteTour) ConfirmCarry(t *testing.T, repo string, number int, from, to string) {
	t.Helper()
	if tour.CarryRanges == nil {
		apitest.MarkCarryBase(t, tour.Database, repo, number, to)
		return
	}
	tour.CarryRanges.Confirm(t, tour.Database, repo, number, from, to)
}

func (r *CarryRig) CarrySourceResult(t *testing.T, commit, verdict string) string {
	t.Helper()
	return apitest.RecordResultAsSession(t, r.Handler, apitest.CarryIssue, apitest.CarrySession, apitest.ResultBody("k1", verdict, commit, map[string]any{
		"run": "bun test source.test.ts", "surface": "api", "negative_control": "Removed the guard and the run failed.",
	})).ID
}

func (r *CarryRig) RequireNoCarryWrite(t *testing.T) {
	t.Helper()
	var rows, events int
	err := r.Database.Pool.QueryRow(context.Background(), `
		select (select count(*) from check_results where commit_sha = $1),
		       (select count(*) from events where issue_key = $2 and type = 'result.recorded' and payload->>'commit_sha' = $1)
	`, apitest.FormerB, apitest.CarryIssue).Scan(&rows, &events)
	if err != nil || rows != 0 || events != 0 {
		t.Fatalf("carry left %d result rows and %d result events at the new head, want none (read error: %v)", rows, events, err)
	}
}
