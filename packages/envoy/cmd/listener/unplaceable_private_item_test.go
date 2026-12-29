package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
)

func messageTo(t *testing.T, issue, sessionID, words string) string {
	t.Helper()
	return payloadJSON(t, map[string]any{
		"event":    apiEvent(issue, "message.created", message(issue, words, "session:"+sessionID)),
		"delivery": map[string]any{"attempt": 1, "mode": "steer"},
	})
}

func childOf(t *testing.T, parent, words string) string {
	t.Helper()
	return payloadJSON(t, issueEvent("INFRA", "issue.created", map[string]any{"title": words, "parent": parent}))
}

func quoting(t *testing.T, project, sessionID, words string) string {
	t.Helper()
	reply := comment("INFRA-7", words)
	reply.ReplyBlock = &model.ReplyBlock{Node: "comment/" + parentID + "#b1", BlockID: "b1", Text: "the words that it quotes"}
	reply.ReplyBlockProjects = &[]string{project}
	return payloadJSON(t, map[string]any{
		"event":    apiEvent("INFRA-7", "comment.created", reply),
		"delivery": map[string]any{"attempt": 1, "mode": "steer", "comment_id": commentID, "target": "session:" + sessionID},
	})
}

func TestAStoredPrivateItemGivesAStoppedAgentTheWakeAlone(t *testing.T) {
	t.Parallel()
	const (
		target = "ses_stored_private_agent"
		words  = "the words of this message"
	)
	private, public := messageTo(t, "PRIV-7", target, words), messageTo(t, "INFRA-7", target, words)
	direct, unread := messageTo(t, "", target, words), messageTo(t, "", "ses_another", words)
	listed := func(projects ...string) *privateProjects {
		now := time.Now()
		copied := newPrivateProjects(nil, logging.New("test"))
		copied.now = func() time.Time { return now }
		copied.recordRead(projects, "")
		return copied
	}
	unlisted := newPrivateProjects(nil, logging.New("test"))
	for _, row := range []struct {
		name, source, payload string
		private               *privateProjects
		handedOff, givenBack  bool
	}{
		{"a private item", "dispatch", private, listed("PRIV"), false, false},
		{"an item whose project cannot be read", "dispatch", unread, listed("PRIV"), false, false},
		{"a public item", "dispatch", public, listed("PRIV"), true, false},
		{"a public item with a private parent", "dispatch", childOf(t, "PRIV-1", words), listed("PRIV"), false, false},
		{"a public item with a public parent", "dispatch", childOf(t, "CORE-1", words), listed("PRIV"), true, false},
		{"a public item that quotes a private comment", "dispatch", quoting(t, "PRIV", target, words), listed("PRIV"), false, false},
		{"a public item that quotes a public comment", "dispatch", quoting(t, "CORE", target, words), listed("PRIV"), true, false},
		{"a person's direct message, which names no project", "dispatch", direct, listed("PRIV"), true, false},
		{"an item that names no project", "agent", words, listed("PRIV"), true, false},
		{"an item that names no project, the list unread", "agent", words, unlisted, true, false},
		{"an item whose project cannot be read, no project private", "dispatch", unread, listed(), true, false},
		{"a private item on a listener with no list", "dispatch", private, nil, true, false},
		{"an item whose project cannot be read, on a listener with no list", "dispatch", unread, nil, true, false},
		{"an item that names a project, the list unread", "dispatch", public, unlisted, false, true},
		{"an item whose project cannot be read, the list unread", "dispatch", unread, unlisted, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := unplaceableHarness(t)
			cfg := harness.config
			cfg.unplaceableRetryWindow = aloneWindow
			cfg.privateProjects = row.private
			withLegionAgent(t, &listenerDeps{client: harness.client, registry: harness.registry, sessions: harness.sessions, delivery: &cfg},
				legionAgentEntry(target, "INFRA-204", "implementer"))
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "stored-private-item")
			item.Source, item.Payload = row.source, row.payload
			run := startEnvelopeDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), target, item)
			awaitDurableState(t, harness.client, run.consumer, 0, run.seq)

			sentBack := int64(1)
			if row.givenBack {
				sentBack = consumerMaxDeliver - 1
			}
			if got := counterValue(t, metricsBody(t, harness), nakedCounter); got != sentBack {
				t.Errorf("the item was sent back %d times, want %d", got, sentBack)
			}
			wantHandoffs, wantWakes := uint64(1), 0
			if !row.handedOff {
				wantHandoffs, wantWakes = 0, 1
			}
			if count, data := handoffs(t, harness.client, target); count != wantHandoffs || (row.handedOff && !strings.Contains(string(data), words)) {
				t.Errorf("the stream holds %d hand-offs, the last %s; want %d, with the item whole", count, data, wantHandoffs)
			}
			wakes := storedWakeCopies(t, harness.client, wakeKindAgent, target)
			if (len(wakes) > 0) != !row.handedOff {
				t.Errorf("the stream holds the wakes %v, want them only for an item that is not handed off", wakes)
			}
			for subject, copies := range wakes {
				if len(copies) != wantWakes || strings.Contains(string(copies[0].data), words) {
					t.Errorf("the stream holds %d wakes on %s, the first %s; want one, with no word of the item", len(copies), subject, copies[0].data)
				}
			}
		})
	}
}
