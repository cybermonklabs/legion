//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestIssueTimelineChildSpansStartAtCreation(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	parent := tour.Issue(t)
	private := tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	child := apitest.CreateIssue(t, tour.Handler, map[string]string{
		"project": tour.ProjectOf(t, parent), "parent": parent.Key, "title": "Started when filed",
	}, "alice")
	apitest.SeedExec(t, tour.Database, "record a child filed in progress by a private team", `with active as (
		update issues set status = 'in_progress' where key = $1 returning key
	)
	update events e set payload = jsonb_set(e.payload, '{status}', '"in_progress"'),
		actor = jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || $2::text, 'project', $2::text)
	from active where e.issue_key = active.key and e.type = 'issue.created'`, child.Key, private)
	hidden := apitest.CreateIssue(t, tour.Handler, map[string]string{
		"project": private, "parent": child.Key, "title": "Private grandchild",
	}, "alice")
	apitest.WantStatus(t, "change the private grandchild's status",
		apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+hidden.Key, map[string]string{"status": "testing"}, "alice"), http.StatusOK)
	apitest.SeedExec(t, tour.Database, "record a pull close with the issue's earlier status", `
		with next as (
			update issues set last_seq = last_seq + 1 where key = $1 returning key, last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select key, last_seq, 'issue.pull_request_closed', '{"kind":"system","id":"pull-request-close"}',
			'{"status":"todo","repo":"example/widgets","number":42}', false from next`, child.Key)
	activity := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+child.Key+"/events", nil, "bob")
	page := apitest.DecodeBody[struct {
		Items []struct {
			Type      string    `json:"type"`
			CreatedAt time.Time `json:"created_at"`
			Payload   struct {
				Status string `json:"status"`
			} `json:"payload"`
		} `json:"items"`
	}](t, apitest.WantStatus(t, "read the child's own activity", activity, http.StatusOK))
	var created time.Time
	var withheld bool
	var stalePullStatus bool
	for _, event := range page.Items {
		if event.Type == "issue.created" && event.Payload.Status == "in_progress" {
			created = event.CreatedAt
		}
		if event.Type == contracts.DispatchWithheldEvent && event.Payload.Status == "" {
			withheld = true
		}
		if event.Type == "issue.pull_request_closed" && event.Payload.Status == "todo" {
			stalePullStatus = true
		}
	}
	if created.IsZero() {
		t.Fatalf("the child's activity has no in_progress creation mark: %+v", page.Items)
	}
	if !withheld {
		t.Fatalf("the outsider's activity did not withhold the private grandchild's event: %+v", page.Items)
	}
	if !stalePullStatus {
		t.Fatalf("the child's activity did not show the stale pull status used by the control: %+v", page.Items)
	}
	response := tour.Serve(timelineRequest(t, parent.Key, "bob"))
	timeline := timelineOf[struct {
		ChildIssues []struct {
			Key   string `json:"key"`
			Spans []struct {
				Status    string     `json:"status"`
				StartedAt time.Time  `json:"started_at"`
				EndedAt   *time.Time `json:"ended_at"`
			} `json:"spans"`
		} `json:"child_issues"`
	}](t, apitest.WantStatus(t, "read the parent timeline", response, http.StatusOK))
	if len(timeline.ChildIssues) != 1 || timeline.ChildIssues[0].Key != child.Key {
		t.Fatalf("want one child issue %s without a plan, got %+v", child.Key, timeline.ChildIssues)
	}
	spans := timeline.ChildIssues[0].Spans
	if len(spans) != 1 || spans[0].Status != "in_progress" || !spans[0].StartedAt.Equal(created) || spans[0].EndedAt != nil {
		t.Fatalf("want an open in_progress span from the creation mark %s, got %+v", created, spans)
	}
}
