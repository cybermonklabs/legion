package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

type countingGitHub struct{ calls atomic.Int64 }

func (c *countingGitHub) RoundTrip(*http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return nil, http.ErrNotSupported
}

func TestTheRemovedReviewRoutesReadNothingAndWriteNothing(t *testing.T) {
	github := &countingGitHub{}
	githubrest.SetTransport(github)
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	for _, tc := range []struct {
		route, tool, remedy string
		role                claim.Role
		body                map[string]any
	}{
		{route: "/legion/v1/reviews/submit", tool: "submit_review", remedy: "Post your review on the pull request yourself",
			role: claim.RoleReviewer, body: map[string]any{"event": "approve", "body": ""}},
		{route: "/legion/v1/reviews/assign", tool: "assign_review", remedy: "add a review task for it to the plan",
			role: claim.RoleArchitect, body: map[string]any{"issue": "LEGION-209", "repo": "acme/widgets", "pullRequest": 7,
				"head": "c0de0000000000000000000000000000000000ff"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			h, facts, statuses := newArchitectHarness(t, nil, nil)
			const root, issue = "LEGION-208", "LEGION-209"
			seedTree(t, h, root, issue)
			caller := newLiveClaim(t, h, issue, tc.role)
			if tc.role == claim.RoleArchitect {
				caller = newLiveClaim(t, h, root, tc.role)
			}
			tc.body["grantId"] = caller.grant(t)
			encoded, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatal(err)
			}
			before, outbox := readIssue(t, h, issue), outboxRows(t, h, issue)
			calls := github.calls.Load()

			body := bytes.NewReader(encoded)
			req := httptest.NewRequest(http.MethodPost, tc.route, body)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(pluginContractHeader, strconv.Itoa(reviewSubmissionContract))
			response := httptest.NewRecorder()
			h.handler.ServeHTTP(response, req)

			if read := len(encoded) - body.Len(); read != 0 {
				t.Errorf("%s read %d request bytes, want none", tc.route, read)
			}
			if made := github.calls.Load() - calls; made != 0 {
				t.Errorf("%s made %d GitHub requests, want none", tc.route, made)
			}
			if applied := facts.recorded(); len(applied) != 0 {
				t.Errorf("%s applied %#v, want no facts", tc.route, applied)
			}
			if after := readIssue(t, h, issue); !reflect.DeepEqual(after, before) {
				t.Errorf("%s changed the issue from %#v to %#v", tc.route, before, after)
			}
			if after := outboxRows(t, h, issue); !reflect.DeepEqual(after, outbox) {
				t.Errorf("%s changed the issue's outbox from %v to %v", tc.route, outbox, after)
			}
			if len(statuses.writes) != 0 || len(statuses.taken) != 0 {
				t.Errorf("%s wrote to Dispatch: status writes %#v, other writes %v", tc.route, statuses.writes, statuses.taken)
			}
			message := refused(t, response, http.StatusGone, "ROUTE_REMOVED")
			if !strings.Contains(message, tc.route) || !strings.Contains(message, tc.tool) {
				t.Errorf("removal refusal %q does not name the removed route %s and its tool %s", message, tc.route, tc.tool)
			}
			if !strings.Contains(message, tc.remedy) {
				t.Errorf("removal refusal %q does not say what replaces it (%q)", message, tc.remedy)
			}
		})
	}
}
