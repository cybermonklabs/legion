//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("follows", followsTourSteps) }

func followsTourSteps() []TourStep {
	alice := TourPerson("alice")
	issue := func(t *testing.T, tour *RouteTour) (string, string) {
		key := tour.Issue(t).Key
		return tour.SubscribeToIssue(t, key), key
	}
	ask := func(t *testing.T, tour *RouteTour) (string, string) {
		return apitest.TourSession, tour.Ask(t, tour.Issue(t))
	}
	comment := func(t *testing.T, tour *RouteTour) (string, string) {
		return apitest.TourSession, tour.Comment(t, tour.Issue(t))
	}
	listed := func(name string, object func(*testing.T, *RouteTour) (string, string), query func(agent, node string) url.Values) TourStep {
		return TourStep{
			Method: http.MethodGet, Pattern: "/follows", Name: name, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: query(object(t, tour)), As: alice}
			},
		}
	}
	ofNode := func(_, node string) url.Values { return url.Values{"node": {node}} }
	ofAgent := func(agent, _ string) url.Values { return url.Values{"agent": {agent}} }
	changed := func(kind, state string, status int, object func(*testing.T, *RouteTour) (string, string), missing TourMissing) TourStep {
		missing.Param = "node"
		return TourStep{
			Method: http.MethodPut, Pattern: "/follows/{follower}/{node}", Name: kind + " " + state, Status: status,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				agent, node := object(t, tour)
				return TourRequest{Path: map[string]string{"follower": agent, "node": node}, Body: map[string]any{"kind": kind, "state": state}, As: alice}
			},
			Missing: []TourMissing{missing},
		}
	}
	askMissing := TourMissing{Value: uuid.NewString(), Code: apicode.AskNotFound}
	commentMissing := TourMissing{Value: uuid.NewString(), Code: apicode.CommentNotFound}
	return []TourStep{
		listed("an issue's", issue, ofNode),
		listed("a question's", ask, ofNode),
		listed("an agent's", ask, ofAgent),
		{
			Method: http.MethodGet, Pattern: "/follows", Name: "a first page that keeps a continuation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				agent, _ := ask(t, tour)
				ask(t, tour)
				return TourRequest{Query: url.Values{"agent": {agent}, "limit": {"1"}}, As: alice}
			},
		},
		changed("ask", "following", http.StatusOK, ask, askMissing),
		changed("ask", "stopped", http.StatusOK, ask, askMissing),
		changed("comment", "following", http.StatusOK, comment, commentMissing),
		changed("comment", "stopped", http.StatusOK, comment, commentMissing),
		changed("issue", "stopped", http.StatusAccepted, issue, TourMissing{Value: "NOPE-404", Code: apicode.IssueNotFound}),
	}
}
