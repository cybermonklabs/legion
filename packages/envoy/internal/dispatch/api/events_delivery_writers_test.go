package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
)

func prepareEventGitHubRepository(t *testing.T, tour *routeTour, repository string) {
	t.Helper()
	const repoID int64 = 37
	installation := map[string]any{
		"id": tourInstallation, "app_slug": "dispatch-tour",
		"permissions": map[string]string{"contents": "read", "pull_requests": "write"},
	}
	tour.github.answer(http.MethodGet, "/repos/"+repository+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, installation)
	})
	tour.github.answer(http.MethodGet, fmt.Sprintf("/app/installations/%d", tourInstallation), func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, installation)
	})
	tour.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation), func(w http.ResponseWriter, r *http.Request) {
		var mint struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&mint)
		answer := map[string]any{
			"token": "ghs_r3_event_writer", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
			"permissions": mint.Permissions,
		}
		if len(mint.RepositoryIDs) > 0 {
			answer["repositories"] = []any{map[string]any{"id": repoID, "full_name": repository}}
		}
		WriteJSON(w, http.StatusCreated, answer)
	})
	tour.github.answer(http.MethodGet, "/repos/"+repository, func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"id": repoID, "full_name": repository, "default_branch": "main", "archived": false})
	})
	tour.github.answer(http.MethodGet, "/repos/"+repository+"/commits/"+shaOne, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			_, _ = w.Write([]byte(shaOne))
			return
		}
		WriteJSON(w, http.StatusOK, map[string]any{"sha": shaOne})
	})
}

// createEventsIssue adds an issue to eventsProject, which writeEventsFixture made.
func createEventsIssue(t *testing.T, handler http.Handler, title, spec string) eventsIssueCreated {
	t.Helper()
	response := createIssueRequest(t, handler, map[string]any{"project": eventsProject, "title": title, "spec": spec})
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[eventsIssueCreated](t, response)
}

type eventsIssueCreated struct {
	Key string `json:"key"`
}

func (f *eventsFixture) writeDeliveryProducers(t *testing.T, tour *routeTour) {
	t.Helper()
	const repository = "acme/widgets"
	prepareEventGitHubRepository(t, tour, repository)
	issue := createEventsIssue(t, tour.handler, "The real deploy event producer", "A deployment recipient.")
	if _, err := f.database.Pool.Exec(t.Context(), `update issues set repo = $2 where key = $1`, issue.Key, repository); err != nil {
		t.Fatal(err)
	}
	createIssueDocument(t, tour.handler, issue.Key, "verification.md", ":::check{#r3-live when=\"after_merge\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
	f.observeWriter(t, "recordResult/liveCheck", []string{"result.recorded"}, func() { recordStored(t, tour.handler, issue.Key, "r3-live", shaOne) })
	at := eventsScalar[time.Time](t, f.database, "the deploy fixture time", `select clock_timestamp()`)
	if _, created, err := delivery.RecordDeploy(t.Context(), f.database.Pool, displaymodel.Deploy{
		Repo: repository, Program: "worker", Commit: shaOne, DeployedAt: at, RecordedBy: eventsPerson,
	}); err != nil || !created {
		t.Fatalf("prepare the deploy work item: created=%t error=%v", created, err)
	}
	f.observeWriter(t, "delivery.FanOutDeploys", []string{"deploy.recorded"}, func() {
		if count, err := delivery.FanOutDeploys(t.Context(), f.database.Pool, f.broker); err != nil || count < 1 {
			t.Fatalf("the actual deploy fan-out: count=%d error=%v", count, err)
		}
	})
	seedAttributedHistory(t, t.Context(), f.database.Pool)
	if _, err := f.database.Pool.Exec(t.Context(), `update delivery_pull_requests set issue_key = $1 where repo = 'acme/widgets' and number = 1`, issue.Key); err != nil {
		t.Fatal(err)
	}
	f.observeWriter(t, "delivery.RecordDeployedEvents", []string{"issue.deployed"}, func() {
		if count, err := delivery.RecordDeployedEvents(t.Context(), f.database.Pool, delivery.DeliverySettings{DeployRepo: repository}, f.broker); err != nil || count != 1 {
			t.Fatalf("the actual deployed event writer: count=%d error=%v", count, err)
		}
	})
	f.observeWriter(t, "delivery.UpsertPullRequestHead/attribution", []string{"issue.pull_request_attribution_changed"}, func() {
		if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.broker, delivery.PullRequestHead{
			Repo: repository, Number: 90001, HeadSHA: shaOne, HeadRef: "r3-events", BaseRef: "main", State: "open",
			IssueKey: &issue.Key, AttributionComplete: true, AttributionSource: "title", AttributionReason: "the fixture's real attribution inputs name its issue",
			Title: issue.Key + ": real attribution producer", URL: "https://github.com/acme/widgets/pull/90001", EventAt: &at,
		}); err != nil {
			t.Fatal(err)
		}
	})
	f.producerReads = append(f.producerReads, "/api/v1/issues/"+issue.Key)
}

func (f *eventsFixture) writePullCloseProducer(t *testing.T, tour *routeTour) {
	t.Helper()
	const repository = "acme/widgets"
	const number = 90002
	prepareEventGitHubRepository(t, tour, repository)
	issue := createEventsIssue(t, tour.handler, "The real pull-close producer", "The completed issue.")
	if _, err := f.database.Pool.Exec(t.Context(), `update issues set repo = $2 where key = $1`, issue.Key, repository); err != nil {
		t.Fatal(err)
	}
	f.observeWriter(t, "patchIssue/close", []string{"issue.closed"}, func() { closeIssue(t, tour.handler, issue.Key) })
	at := eventsScalar[time.Time](t, f.database, "the pull-close fixture time", `select clock_timestamp()`)
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", repository, number)
	commentsPath := fmt.Sprintf("/repos/%s/issues/%d/comments", repository, number)
	pull := func(state string) map[string]any {
		return map[string]any{
			"number": number, "title": issue.Key + ": real close producer", "body": "", "state": state, "merged": false,
			"html_url": "https://github.com/acme/widgets/pull/90002", "updated_at": at.Format(time.RFC3339), "locked": false,
			"head": map[string]any{"sha": shaOne, "ref": "r3-events", "repo": map[string]any{"full_name": repository}},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": repository, "archived": false}},
		}
	}
	tour.github.answer(http.MethodGet, pullPath, func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, pull("open")) })
	tour.github.answer(http.MethodGet, pullPath+"/commits", func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, []any{}) })
	tour.github.answer(http.MethodPost, commentsPath, func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusCreated, map[string]any{"id": int64(88001), "html_url": "https://github.com/acme/widgets/pull/90002#issuecomment-88001", "created_at": at.Format(time.RFC3339)})
	})
	tour.github.answer(http.MethodPatch, pullPath, func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, pull("closed")) })
	tour.github.answer(http.MethodGet, "/app", func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{"id": 500, "slug": "dispatch-tour"})
	})
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.broker, delivery.PullRequestHead{
		Repo: repository, Number: number, HeadSHA: shaOne, HeadRef: "r3-events", BaseRef: "main", State: "open",
		IssueKey: &issue.Key, AttributionComplete: true, AttributionSource: "title", AttributionReason: "the completed fixture's title names its issue",
		Title: issue.Key + ": real close producer", URL: "https://github.com/acme/widgets/pull/90002", EventAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	f.observeWriter(t, "prclose.Closer.ClosePass", []string{"issue.pull_request_closed"}, func() {
		closer := prclose.New(f.database.Pool, tour.served.deps.GitHub, f.broker, tour.served.deps.Attributor, nil)
		if err := closer.ClosePass(t.Context(), at.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	})
	f.producerReads = append(f.producerReads, "/api/v1/issues/"+issue.Key)
}
