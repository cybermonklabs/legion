package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestShortGitHubTopicRegistersAndDeliversChecks(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_short_github"
	const short = "github.acme.widgets.pr.7.>"
	const registered = "notifications.github.acme.widgets.pr.7.>"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", short))
	var interest interestSubscribeAnswer
	if err := json.Unmarshal([]byte(answer.raw), &interest); err != nil {
		t.Fatalf("decode answer %s: %v", answer.raw, err)
	}
	if !slices.Contains(interest.Topics, registered) || slices.Contains(interest.Topics, short) {
		t.Fatalf("answered topics %v, want %s rather than %s", interest.Topics, registered, short)
	}
	stored, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil || !slices.Contains(stored.Topics, registered) {
		t.Fatalf("stored interest %+v, error %v, want %s", stored, err, registered)
	}
	item, _ := rig.storeEvent(t, "notifications.github.acme.widgets.pr.7.checks")
	requireFrames(t, standIn.receive(t, 1), item)
}

func TestWildcardFirstTokenRemainsRefused(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_short_wildcard"
	const topic = "*.acme.pr.7"
	answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	var interest interestSubscribeAnswer
	if err := json.Unmarshal([]byte(answer.raw), &interest); err != nil {
		t.Fatalf("decode answer %s: %v", answer.raw, err)
	}
	for _, name := range []string{topic, "notifications." + topic} {
		if slices.Contains(interest.Topics, name) {
			t.Fatalf("answered topics %v include refused topic %s", interest.Topics, name)
		}
	}
	if !slices.ContainsFunc(answer.Warnings, func(warning string) bool {
		return strings.HasPrefix(warning, topic+" was not registered:")
	}) {
		t.Fatalf("warnings %v, want refusal naming %s", answer.Warnings, topic)
	}
}

func TestShortUnsubscribeRemovesRegisteredTopic(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_short_unsubscribe"
	const registered = "notifications.github.acme.widgets.pr.7.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", registered))
	answer := rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"ses_short_unsubscribe","topics":["github.acme.widgets.pr.7.>"]}`)
	var result struct {
		Removed []string `json:"removed"`
	}
	if err := json.Unmarshal([]byte(answer), &result); err != nil {
		t.Fatalf("decode answer %s: %v", answer, err)
	}
	if !slices.Contains(result.Removed, registered) {
		t.Fatalf("removed %v, want %s", result.Removed, registered)
	}
	stored, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil || slices.Contains(stored.Topics, registered) {
		t.Fatalf("stored interest %+v, error %v, want topic removed", stored, err)
	}
}

func TestShortTopicsAreHeldToEdgeProjectAndRepository(t *testing.T) {
	t.Parallel()
	rig := newEdgeRig(t)
	const sessionID = "ses_short_edge"
	token := rig.personToken(sessionID, "PRIV")
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, "github.acme.priv.>"),
		"repository_not_in_project", "notifications.github.acme.priv.>")
	requireTopicRefusal(t, rig.subscribe(t, token, sessionID, "dispatch.issue.OTHER.example.>"),
		"topic_not_in_project", "notifications.dispatch.issue.OTHER.example.>")
	requireStatus(t, rig.subscribe(t, token, sessionID, "github.acme.pub.>"), 200, "a short topic in an allowed repository")
}

func TestShortDocumentedNamespacesAreNamedCanonically(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	for _, namespace := range []string{"github", "dispatch", "agent", "role", "team", "slack", "legion", "ghostwispr", "whatsapp", "envoy"} {
		sessionID := "ses_namespace_" + namespace
		topic := namespace + ".example"
		canonical := "notifications." + topic
		answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
		var interest interestSubscribeAnswer
		if err := json.Unmarshal([]byte(answer.raw), &interest); err != nil {
			t.Fatalf("decode answer %s: %v", answer.raw, err)
		}
		// Some canonical topics are private or not captured; their warnings must still name
		// the canonical topic rather than treating the short name as outside notifications.
		if !slices.Contains(interest.Topics, canonical) && !slices.ContainsFunc(answer.Warnings, func(warning string) bool {
			return strings.HasPrefix(warning, canonical+" ")
		}) {
			t.Errorf("%s: topics %v, warnings %v: want %s registered or refused by name", namespace, interest.Topics, answer.Warnings, canonical)
		}
	}
}
