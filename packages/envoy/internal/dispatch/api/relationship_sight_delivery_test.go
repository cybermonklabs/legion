package api

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/linearhistory"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() {
	sightWalkSeeds = append(sightWalkSeeds, relationshipSeedReadControls, relationshipSeedDeliveryReads)
}

func relationshipSeedDeliveryReads(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	settings := pipelineSettings()
	if _, err := delivery.PutSettings(t.Context(), tour.database.Pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("seed the relationship delivery settings: %v", err)
	}
	at, err := time.Parse(time.RFC3339, pipelineAt)
	if err != nil {
		t.Fatal(err)
	}
	from := at.AddDate(0, 0, -7)
	window := url.Values{"from": {from.Format(time.RFC3339)}, "to": {at.Format(time.RFC3339)}}.Encode()
	for _, place := range []struct {
		of       projectFixture
		values   map[string]string
		number   int
		checks   int64
		deploy   int64
		openedAt time.Time
		sessions []string
	}{
		{f.hidden, f.walkValues, 7007, 87001, 87002, at.Add(-6 * time.Hour), []string{f.hiddenSession}},
		{f.seen, f.seenValues, 7008, 88001, 88002, at.Add(-30 * time.Hour), nil},
	} {
		merged := place.openedAt.Add(time.Hour)
		head := fmt.Sprintf("%040x", place.number)
		seedRelationshipHead(t, tour.database, settings.DeployRepo, place.number, head, place.of.issue)
		seedExec(t, tour.database, "the relationship delivery pull request's merge", `
			update pull_request_heads set state = 'merged', merged_at = $3, attribution_rule = $4
			where repo = $1 and number = $2`, settings.DeployRepo, place.number, merged, delivery.AttributionRuleVersion)
		prURL := fmt.Sprintf("https://github.com/%s/pull/%d", settings.DeployRepo, place.number)
		if err := delivery.UpsertPullRequest(t.Context(), tour.database.Pool, delivery.DeliveryPullRequest{
			Repo: settings.DeployRepo, Number: place.number, Title: "Ship " + place.of.issue,
			URL: prURL, Author: settings.PopulationAuthors[0], CreatedAt: new(place.openedAt), MergedAt: new(merged),
			FirstCommitAt: new(place.openedAt), MergeCommitSHA: new(head), Additions: new(3), Deletions: new(1),
			IssueKey: new(place.of.issue), Sessions: place.sessions,
		}); err != nil {
			t.Fatalf("seed %s's delivery pull request: %v", place.of.key, err)
		}
		checksAt := place.openedAt.Add(10 * time.Minute)
		seedPipelineRun(t, tour.database.Pool, delivery.DeliveryRun{
			RunID: place.checks, RunAttempt: new(1), Kind: delivery.DeliveryRunKindPRChecks, PRNumber: new(place.number),
			StartedAt: checksAt, CreatedAt: new(checksAt), CompletedAt: new(checksAt.Add(20 * time.Minute)),
			Conclusion: new(delivery.DeliveryRunConclusionFailure), HeadBranch: new("legion/work"), Event: new("pull_request"),
		}, []pipelineFixtureJob{
			{name: "build / " + place.of.issue, conclusion: "failure", start: checksAt, end: checksAt.Add(20 * time.Minute)},
			{name: *settings.PRChecksRollupJobName, conclusion: "failure", start: checksAt, end: checksAt.Add(20 * time.Minute)},
		})
		deployAt := merged.Add(30 * time.Minute)
		seedPipelineRun(t, tour.database.Pool, delivery.DeliveryRun{
			RunID: place.deploy, RunAttempt: new(1), Kind: delivery.DeliveryRunKindDeploy,
			StartedAt: deployAt, CreatedAt: new(deployAt), CompletedAt: new(deployAt.Add(time.Hour)),
			Conclusion: new(delivery.DeliveryRunConclusionSuccess), HeadBranch: new("main"), Event: new("push"),
		}, []pipelineFixtureJob{
			{name: "build / " + place.of.issue, conclusion: "success", start: deployAt, end: deployAt.Add(5 * time.Minute)},
			{name: *settings.StagingApplyJobName, conclusion: "success", start: deployAt.Add(5 * time.Minute), end: deployAt.Add(15 * time.Minute)},
			{name: *settings.StagingE2EJobName, conclusion: "success", start: deployAt.Add(15 * time.Minute), end: deployAt.Add(45 * time.Minute)},
			{name: settings.ProductionJobNames[0], conclusion: "success", start: deployAt.Add(45 * time.Minute), end: deployAt.Add(time.Hour)},
		})
		seedExec(t, tour.database, "the relationship deploy's commit identity", `
			update delivery_runs set head_sha = $3 where repo = $1 and run_id = $2`,
			settings.DeployRepo, place.deploy, fmt.Sprintf("%040x", place.deploy))
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, family := range []string{"timeline", "measures"} {
				place.values["GET "+version+"/delivery/"+family+" ?"] = window
			}
			place.values["GET "+version+"/delivery/pipeline ?"] = url.Values{"at": {pipelineAt}}.Encode()
			place.values["GET "+version+"/deploys ?"] = url.Values{"repo": {settings.DeployRepo}}.Encode()
			head := ciVerificationHead()
			head.Owner, head.Repo, _ = strings.Cut(sightSnippetRepository, "/")
			place.values["GET "+version+"/ci-verification ?"] = ciVerificationQueryValues(place.of.issue, head).Encode()
		}
		place.values["GET /api/v1/delivery/runs/{id} {id}"] = strconv.FormatInt(place.checks, 10)
		place.values["GET /api/v2/deploy-runs/{id} {id}"] = strconv.FormatInt(place.checks, 10)
		if place.of.key == sightHidden {
			f.walkMarkers = append(f.walkMarkers, prURL, fmt.Sprintf("%040x", place.deploy))
			for _, run := range []int64{place.checks, place.deploy} {
				f.walkMarkers = append(f.walkMarkers, fmt.Sprintf("https://github.com/%s/actions/runs/%d", settings.DeployRepo, run))
			}
		}
	}
	if _, err := delivery.RecordProductionDeploys(t.Context(), tour.database.Pool, tour.served.deps.Events, settings); err != nil {
		t.Fatalf("record the relationship production deploys: %v", err)
	}
	if _, err := linearhistory.ShipLinearly(t.Context(), tour.database.Pool, settings); err != nil {
		t.Fatalf("attribute the relationship delivery history: %v", err)
	}
	f.walkValues["GET /api/v2/me/marks ?"] = "kind=issue"
	f.walkValues["GET /api/v2/me/marks/{kind}/{id} {kind}"] = "document"
	f.walkValues["GET /api/v2/me/marks/{kind}/{id} {id}"] = f.hidden.document
	f.seenValues["GET /api/v2/me/marks ?"] = "kind=issue"
	f.seenValues["GET /api/v2/me/marks/{kind}/{id} {kind}"] = "document"
	f.seenValues["GET /api/v2/me/marks/{kind}/{id} {id}"] = f.seen.document
	for _, name := range []string{
		"GET /api/v2/merge-bot/groups", "GET /api/v2/merge-bot/journal", "GET /api/v2/merge-bot/shadow",
		"GET /api/v2/merge-bot/staging", "GET /api/v2/merge-bot/tree-checks",
		"GET /api/v2/merge-window/labels", "GET /api/v2/merge-window/decisions",
	} {
		read, err := url.Parse(readRowDrives[name].target)
		if err != nil || read.RawQuery == "" {
			t.Fatalf("the canonical aggregate request for %s has no query: %v", name, err)
		}
		f.walkValues[name+" ?"], f.seenValues[name+" ?"] = read.RawQuery, read.RawQuery
	}
	read, err := url.Parse(readRowDrives["GET /api/v2/merge-bot/groups"].target)
	if err != nil {
		t.Fatal(err)
	}
	owner, name, _ := strings.Cut(read.Query().Get("repo"), "/")
	for _, values := range []map[string]string{f.walkValues, f.seenValues} {
		values["GET /api/v1/merge-window/repos/{owner}/{name}/tail {owner}"] = owner
		values["GET /api/v1/merge-window/repos/{owner}/{name}/tail {name}"] = name
	}
}

func relationshipDeliveryEmptyValues(f *sightFixture) map[string]string {
	values := map[string]string{
		"GET /api/v1/delivery/runs/{id} {id}":                        "899999",
		"GET /api/v2/deploy-runs/{id} {id}":                          "899999",
		"GET /api/v2/me/marks ?":                                     "kind=issue&id=" + url.QueryEscape(f.empty.issue),
		"GET /api/v2/me/marks/{kind}/{id} {kind}":                    "document",
		"GET /api/v2/me/marks/{kind}/{id} {id}":                      f.empty.document,
		"GET /api/v1/merge-window/repos/{owner}/{name}/tail {owner}": "acme",
		"GET /api/v1/merge-window/repos/{owner}/{name}/tail {name}":  "relationship-empty",
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, family := range []string{"timeline", "measures"} {
			values["GET "+version+"/delivery/"+family+" ?"] = "from=2026-08-25T12%3A00%3A00Z&to=2026-09-01T12%3A00%3A00Z"
		}
		values["GET "+version+"/delivery/pipeline ?"] = "at=2026-09-01T12%3A00%3A00Z"
		values["GET "+version+"/deploys ?"] = "repo=acme%2Frelationship-empty"
		head := ciVerificationHead()
		head.Owner, head.Repo, _ = strings.Cut(sightSnippetRepository, "/")
		values["GET "+version+"/ci-verification ?"] = ciVerificationQueryValues(f.empty.issue, head).Encode()
	}
	for _, family := range []string{
		"merge-bot/groups", "merge-bot/journal", "merge-bot/shadow", "merge-bot/staging",
		"merge-bot/tree-checks", "merge-window/labels", "merge-window/decisions",
	} {
		values["GET /api/v2/"+family+" ?"] = "repo=" + url.QueryEscape(driveWindowRepo) + "&day=2026-12-08"
	}
	return values
}

func relationshipMarkReadCalls(f *sightFixture, route apiRoute, of projectFixture) []sightCall {
	session := f.hiddenSession
	if of.key != sightHidden {
		session = "relationship-empty-session"
	}
	var calls []sightCall
	for _, target := range []struct{ kind, id string }{
		{"issue", of.issue}, {"agent", session}, {"document", of.document},
		{"thread", of.comment}, {"message", of.message}, {"ask", of.ask},
	} {
		path := strings.ReplaceAll(strings.ReplaceAll(route.Pattern, "{kind}", target.kind), "{id}", url.PathEscape(target.id))
		calls = append(calls, sightCall{target: path, sent: []string{target.id}})
	}
	return calls
}
