//go:build natslive

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// TestEdgeCurrentProjectsGitHubTopicIsRefused holds the hold's rule of its own for GitHub: an
// edge-forwarded registration that names a GitHub topic, in its public form or in the private form
// of a project the token sees (private.<P>.notifications.github.…), is refused 403
// github_not_served, naming each GitHub topic it refused and no other, and stores nothing, not
// even the record of its binding; beside a topic of a project the token does not see it is
// topic_not_in_project, naming both; a publish to a GitHub subject is refused as no publish of a
// session at the edge; and the same registration with the GitHub topic dropped is served. An
// in-house registration of a GitHub topic on the same listener is served as it is today. Control:
// a registration rule that reads a GitHub topic in its public form alone takes the private form
// as a topic of the seen project, and the refusal does not name it.
func TestEdgeCurrentProjectsGitHubTopicIsRefused(t *testing.T) {
	t.Parallel()
	const (
		sessionID     = "ses_current_github"
		github        = "notifications.github.acme.site.pr.>"
		wildcard      = "notifications.github.>"
		privateGitHub = "private." + boundSeen + ".notifications.github.acme.site.pr.>"
	)
	rig := newBoundRig(t, edgeAgentShared)
	shared := rig.startShared(t, edgeAgentShared, rig.hub.url)
	token := newEdgeAgentCredential(t, "ada", "tok-github", boundSeen)
	rig.dispatch.live(t, token)
	seen := issueTopic(boundSeen, boundSeen+"-50")

	status, body := rig.register(t, shared, token, sessionID, "epoch-"+sessionID, seen, github, wildcard, privateGitHub)
	requireEdgeRefusalReason(t, status, body, http.StatusForbidden, listenerwire.EdgeReasonGitHubNotServed,
		"the registration of "+sessionID+" naming GitHub topics")
	var refusal listenerwire.EdgeRefusal
	if err := json.Unmarshal([]byte(body), &refusal); err == nil && !slices.Equal(refusal.Refused, []string{github, wildcard, privateGitHub}) {
		t.Errorf("the refusal names %v, want exactly the GitHub topics %v", refusal.Refused, []string{github, wildcard, privateGitHub})
	}
	if _, found := rig.record(t, sessionID); found {
		t.Errorf("the refused registration of %s stored a record", sessionID)
	}

	status, body = rig.register(t, shared, token, sessionID, "epoch-"+sessionID, github, issueTopic(boundUnseen, boundUnseen+"-50"))
	requireEdgeRefusalReason(t, status, body, http.StatusForbidden, edgeTopicNotInProject,
		"the registration of "+sessionID+" naming a GitHub topic and a topic of a project the token does not see")

	rig.mustRegister(t, shared, token, sessionID, "epoch-"+sessionID, seen)
	status, body = rig.edge(t, shared, token, http.MethodPost, "/v1/messages/publish",
		fmt.Sprintf(`{"topic":"notifications.github.acme.site.pr.1.opened","source_session":%q,"message":"to GitHub","source":"agent"}`, sessionID))
	requireEdgeRefusalReason(t, status, body, http.StatusForbidden, edgeTopicNotPublished, "a publish of "+sessionID+" to a GitHub subject")

	if status, body := rig.inHouse(t, shared, http.MethodPost, "/v1/interests/subscribe",
		consumerRegistration("ses_current_github_in_house", "epoch-in-house", github)); status != http.StatusOK {
		t.Errorf("the in-house registration of a GitHub topic was answered %d %s, want 200, as today", status, body)
	}
}

// TestEdgeCurrentProjectsSessionsAreBoundedForEachPerson holds the bound on one person's sessions
// at the edge (edgeSessionsPerPerson, 16): a person's token registers 16 sessions, and the first
// registration of a 17th is refused 429 edge_sessions_at_bound with Retry-After and leaves no
// record, as is the same person's second token's, while each of the 16 registers again (a
// heartbeat adds no session) and another person's token registers. Once one of the 16 is stopped,
// the 17th registers.
func TestEdgeCurrentProjectsSessionsAreBoundedForEachPerson(t *testing.T) {
	t.Parallel()
	rig := newBoundRig(t, edgeAgentShared)
	shared := rig.startShared(t, edgeAgentShared, rig.hub.url)
	token := newEdgeAgentCredential(t, "bea", "tok-bounded", boundSeen)
	second := newEdgeAgentCredential(t, "bea", "tok-bounded-second", boundSeen)
	other := newEdgeAgentCredential(t, "cal", "tok-bounded-other", boundSeen)
	for _, credential := range []edgeAgentCredential{token, second, other} {
		rig.dispatch.live(t, credential)
	}
	topic := issueTopic(boundSeen, boundSeen+"-40")
	sessionOf := func(n int) string { return fmt.Sprintf("ses_bounded_%02d", n) }
	for n := range edgeSessionsPerPerson {
		rig.mustRegister(t, shared, token, sessionOf(n), "epoch", topic)
	}
	for _, credential := range []edgeAgentCredential{token, second} {
		status, header, body := rig.client.call(t, shared.port, http.MethodPost, "/v1/interests/subscribe",
			consumerRegistration(sessionOf(edgeSessionsPerPerson), "epoch", topic), rig.forwarded(credential))
		requireEdgeRefusalReason(t, status, body, http.StatusTooManyRequests, listenerwire.EdgeReasonSessionsAtBound,
			fmt.Sprintf("token %s's registration of a 17th session of person %s", credential.id, credential.owner))
		if header.Get("Retry-After") == "" {
			t.Errorf("the refusal of token %s's 17th session carries no Retry-After", credential.id)
		}
	}
	if _, found := rig.record(t, sessionOf(edgeSessionsPerPerson)); found {
		t.Errorf("the refused registration of %s left a record", sessionOf(edgeSessionsPerPerson))
	}
	rig.mustRegister(t, shared, token, sessionOf(0), "epoch", topic)
	rig.mustRegister(t, shared, other, "ses_bounded_other", "epoch", topic)

	if status, body := rig.edge(t, shared, token, http.MethodDelete, "/v1/sessions/"+sessionOf(0), ""); status/100 != 2 {
		t.Fatalf("the stop of %s through the edge was answered %d %s", sessionOf(0), status, body)
	}
	rig.mustRegister(t, shared, second, sessionOf(edgeSessionsPerPerson), "epoch", topic)
}
