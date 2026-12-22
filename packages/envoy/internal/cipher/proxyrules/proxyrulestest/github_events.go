// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_events.go
// The GitHub stand-in's Event Streams (https://docs.github.com/en/integrations/how-tos/using-github-event-streams):
// POST /event-subscriptions makes a subscription to a pull request its resource_url names, under the
// installation whose token made it; GET /event-subscriptions lists that installation's own; and GET
// and DELETE /event-subscriptions/{id} and GET /event-subscriptions/{id}/events answer a
// subscription to the installation that made it alone, and 404 to every other, as GitHub ties a
// subscription to the token identity that made it.
package proxyrulestest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// GitHubEventSubscription is one Event Streams subscription the stand made: its id, the pull
// request's URL as the create named it, the repository it is of, and the installation whose token
// made it.
type GitHubEventSubscription struct {
	ID           string
	ResourceURL  string
	Owner        string
	Repository   string
	Installation int64
}

// EventSubscriptions is every subscription the stand made, oldest first, as a copy of its own.
func (g *GitHubStand) EventSubscriptions() []GitHubEventSubscription {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]GitHubEventSubscription(nil), g.eventSubscriptions...)
}

// githubEventSubscriptionsPath is the Event Streams collection on the API host.
const githubEventSubscriptionsPath = "/event-subscriptions"

// eventSubscriptionsRoute is the route of an Event Streams call: "event-subscriptions" for the
// collection (POST makes one, GET lists them), "event-subscription" for one subscription's GET and
// DELETE, and "event-stream" for its events' GET, the subscription's id as the route's id; false for
// every other request.
func eventSubscriptionsRoute(seen Request) (githubRoute, bool) {
	rest, under := strings.CutPrefix(seen.Path, githubEventSubscriptionsPath)
	switch {
	case !under:
		return githubRoute{}, false
	case rest == "" && (seen.Method == http.MethodPost || seen.Method == http.MethodGet):
		return githubRoute{name: "event-subscriptions"}, true
	}
	id, events, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	switch {
	case id == "" || !strings.HasPrefix(rest, "/"):
		return githubRoute{}, false
	case events == "" && (seen.Method == http.MethodGet || seen.Method == http.MethodDelete):
		return githubRoute{name: "event-subscription", id: id}, true
	case events == "events" && seen.Method == http.MethodGet:
		return githubRoute{name: "event-stream", id: id}, true
	}
	return githubRoute{}, false
}

// answerEventSubscriptions answers an Event Streams call (eventSubscriptionsRoute) for a live token
// of an installation the stand minted: the create of a subscription to a pull request of a
// repository the token reaches, 201 with GitHub's fields; the list of the token's installation's own
// subscriptions; and one subscription, its delete and its events, to the installation that made it,
// 404 to every other. A credential the stand never minted is answered 401, and a create whose
// resource_url names no pull request 422.
func (g *GitHubStand) answerEventSubscriptions(w http.ResponseWriter, seen Request, route githubRoute, call *GitHubCall) {
	credential := githubCredential(seen)
	scope, live := g.readerScope(credential)
	if !live || !call.Minted {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	installation := g.options.Installations[scope.owner]
	switch route.name {
	case "event-subscriptions":
		if seen.Method == http.MethodGet {
			var own []map[string]any
			for _, subscription := range g.EventSubscriptions() {
				if subscription.Installation == installation {
					own = append(own, g.subscriptionAnswer(subscription))
				}
			}
			_ = json.NewEncoder(w).Encode(own)
			return
		}
		var asked struct {
			ResourceURL string `json:"resource_url"`
		}
		owner, repository, ok := "", "", json.Unmarshal([]byte(seen.Body), &asked) == nil
		if ok {
			owner, repository, ok = pullRequestOf(asked.ResourceURL)
		}
		if !ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "resource_url is not a pull request URL"})
			return
		}
		if g.refused(w, credential, githubRoute{name: "event-subscriptions", owner: owner, repository: repository, permission: "metadata", level: "read"}) {
			return
		}
		g.mu.Lock()
		g.nextEventSubscription++
		subscription := GitHubEventSubscription{
			ID: "es_" + strconv.Itoa(g.nextEventSubscription), ResourceURL: asked.ResourceURL,
			Owner: owner, Repository: repository, Installation: installation,
		}
		g.eventSubscriptions = append(g.eventSubscriptions, subscription)
		g.mu.Unlock()
		call.EventSubscription = subscription.ID
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(g.subscriptionAnswer(subscription))
		return
	}
	call.EventSubscription = route.id
	subscription, own := g.ownSubscription(route.id, installation)
	if !own {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		return
	}
	switch {
	case route.name == "event-subscription" && seen.Method == http.MethodDelete:
		g.mu.Lock()
		for i, held := range g.eventSubscriptions {
			if held.ID == route.id {
				g.eventSubscriptions = append(g.eventSubscriptions[:i], g.eventSubscriptions[i+1:]...)
				break
			}
		}
		g.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case route.name == "event-subscription":
		_ = json.NewEncoder(w).Encode(g.subscriptionAnswer(subscription))
	default:
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "event: github.heartbeat\ndata: {}\n\nevent: pull_request\ndata: {\"subscription\":%q}\n\nevent: github.stream.end\ndata: {}\n\n", route.id)
	}
}

// ownSubscription is the subscription id, where installation made it.
func (g *GitHubStand) ownSubscription(id string, installation int64) (GitHubEventSubscription, bool) {
	for _, subscription := range g.EventSubscriptions() {
		if subscription.ID == id {
			return subscription, subscription.Installation == installation
		}
	}
	return GitHubEventSubscription{}, false
}

// subscriptionAnswer is a subscription as GitHub answers it.
func (g *GitHubStand) subscriptionAnswer(subscription GitHubEventSubscription) map[string]any {
	now := g.options.Now
	if now == nil {
		now = time.Now
	}
	created := now().UTC().Truncate(time.Second)
	return map[string]any{
		"id": subscription.ID, "resource_url": subscription.ResourceURL, "event_types": []string{"pull_request"},
		"created_at": created, "expires_at": created.Add(24 * time.Hour),
		"url":        "https://api.github.com/event-subscriptions/" + subscription.ID,
		"events_url": "https://api.github.com/event-subscriptions/" + subscription.ID + "/events",
	}
}

// pullRequestOf is the repository a pull request URL names, in GitHub's web form
// (https://github.com/OWNER/REPO/pull/N) or its API form (https://<api host>/repos/OWNER/REPO/pulls/N),
// and false for anything else.
func pullRequestOf(resource string) (owner, repository string, ok bool) {
	parsed, err := url.Parse(resource)
	if err != nil || parsed.Scheme != "https" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", "", false
	}
	segments := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	if len(segments) == 5 && segments[0] == "repos" && segments[3] == "pulls" {
		segments = []string{segments[1], segments[2], "pull", segments[4]}
	}
	if len(segments) != 4 || segments[0] == "" || segments[1] == "" || segments[2] != "pull" {
		return "", "", false
	}
	if _, err := strconv.ParseUint(segments[3], 10, 64); err != nil {
		return "", "", false
	}
	return segments[0], segments[1], true
}
