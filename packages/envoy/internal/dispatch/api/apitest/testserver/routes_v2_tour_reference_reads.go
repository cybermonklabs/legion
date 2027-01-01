//go:build testhooks

package testserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
)

func init() {
	addTourSteps("reference-reads", referenceReadsTourSteps)
	addTourSteps("reference-reads, each read", func() []TourStep { return ReferenceReadSteps(graph.ReferenceReadRoutes) })
}

func referenceReadsTourSteps() []TourStep {
	return []TourStep{{
		Method: http.MethodGet, Pattern: "/reference-reads", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *RouteTour) TourRequest {
			key := tour.Issue(t).Key
			return TourRequest{
				Query: url.Values{"read": {
					"/api/v1/issues/" + key + "/summary", "/api/v1/comments/" + uuid.NewString(),
					"/api/v2/issues/" + key, "/api/v2/comments/" + uuid.NewString(),
				}},
				As: TourPerson("alice"),
			}
		},
	}}
}

// ReferenceReadSteps answers one step for each single read that GET /api/v2/reference-reads serves,
// from the program's own list, so that a read added to it is sent, or is named as unserved, with no edit
// here. They are Compared: the tour holds the route by one step, and these are for the side-by-side run.
func ReferenceReadSteps(routes []string) []TourStep {
	var steps []TourStep
	for _, route := range routes {
		_, pattern, _ := strings.Cut(route, " ")
		steps = append(steps, TourStep{
			Method: http.MethodGet, Pattern: "/reference-reads", Name: "read " + route, Status: http.StatusOK, Compared: true,
			Unowned: strings.HasPrefix(pattern, "/api/v1/agents/"), Unserved: unservedReference(pattern), Refused: refusedReference,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"read": {referenceReadOf(t, tour, pattern)}}, As: TourPerson("alice")}
			},
		})
	}
	return steps
}

var referenceItems = map[string]func(t *testing.T, tour *RouteTour, named map[string]string) string{
	"agents/{session_id}": func(*testing.T, *RouteTour, map[string]string) string {
		return "session-tour-files-" + uuid.NewString()[:8]
	},
	"agents/{session_id}/artifacts/{slug}": func(t *testing.T, tour *RouteTour, named map[string]string) string {
		return tour.AgentFile(t, named["session_id"]).Slug
	},
	"asks/{id}": func(t *testing.T, tour *RouteTour, _ map[string]string) string {
		return tour.Ask(t, tour.Issue(t))
	},
	"comments/{id}": func(t *testing.T, tour *RouteTour, _ map[string]string) string {
		return tour.Comment(t, tour.Issue(t))
	},
	"issues/{key}": func(t *testing.T, tour *RouteTour, _ map[string]string) string {
		return tour.Issue(t).Key
	},
	"issues/{key}/messages/{id}": func(t *testing.T, tour *RouteTour, named map[string]string) string {
		return tour.TargetedMessage(t, apitest.TourIssue{Key: named["key"]})
	},
	"projects/{key}": func(t *testing.T, tour *RouteTour, _ map[string]string) string {
		project, _ := tour.ArchitectureSource(t)
		return project
	},
	"projects/{key}/artifacts/{slug}": func(t *testing.T, tour *RouteTour, named map[string]string) string {
		document := CreateProjectDocument(t, tour.Handler, named["key"], "tour-notes.md", "# Notes\n\nA passage the tour reads.")
		AwaitSettled(t, tour.Database, document.ID)
		return document.Slug
	},
}

var referenceQueries = map[string]func(t *testing.T, tour *RouteTour) url.Values{
	"/api/v1/reference-targets": func(t *testing.T, tour *RouteTour) url.Values {
		return url.Values{"ref": {"dispatch://" + tour.Issue(t).Key}}
	},
	"/api/v1/references": func(t *testing.T, tour *RouteTour) url.Values {
		return url.Values{"to": {"dispatch://" + tour.Issue(t).Key}}
	},
	"/api/v1/references/questions": func(t *testing.T, tour *RouteTour) url.Values {
		return url.Values{"kind": {"artifact"}, "id": {tour.Document(t)}}
	},
}

func referenceItemOf(pattern, name string) string {
	before, _, _ := strings.Cut(strings.TrimPrefix(pattern, "/api/v1/"), "{"+name)
	return before + "{" + name + "}"
}

func unservedReference(pattern string) string {
	for _, name := range core.PatternWildcards(pattern) {
		if item := referenceItemOf(pattern, name); referenceItems[item] == nil {
			return "the tour makes no record that " + item + " names"
		}
	}
	return ""
}

func referenceReadOf(t *testing.T, tour *RouteTour, pattern string) string {
	t.Helper()
	read, named := pattern, map[string]string{}
	for _, name := range core.PatternWildcards(pattern) {
		named[name] = referenceItems[referenceItemOf(pattern, name)](t, tour, named)
		read = strings.Replace(read, "{"+name+"}", url.PathEscape(named[name]), 1)
	}
	if query := referenceQueries[pattern]; query != nil {
		read += "?" + query(t, tour).Encode()
	}
	return read
}

func refusedReference(body []byte) string {
	var page struct {
		Items []struct {
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil || len(page.Items) != 1 {
		return "the answer is no page of the one read that the request names"
	}
	read := page.Items[0]
	if read.Status == http.StatusOK {
		return ""
	}
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(read.Body, &refusal)
	return fmt.Sprintf("the read itself is answered %d %s for what the tour makes", read.Status, refusal.Code)
}
