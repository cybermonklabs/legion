package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// keepingListener is a listener stand-in for a role nobody holds whose project states no
// answering: a role read gets the no-holder 404 with no answering field, and a role publish is kept
// for the role's first holder as the listener's publish route keeps Dispatch's delivery of a post
// (bus.KeptCopyDispatchDelivery): the copy is stored on the role's kept lane on the real bus, under
// the message id the listener keeps it under (bus.KeptMsgID), and answered 202 with its envelope.
type keepingListener struct {
	*httptest.Server
	mu   sync.Mutex
	kept []bus.StoredMessage
}

func newKeepingListener(t *testing.T, client *bus.Client) *keepingListener {
	t.Helper()
	listener := &keepingListener{}
	listener.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "no holder for role " + strings.TrimPrefix(r.URL.Path, "/v1/roles/"), "reason": "unclaimed"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
			var input listenerwire.PublishRequest
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.DispatchPost == nil {
				t.Errorf("decode the role publish: %v, dispatch post %v", err, input.DispatchPost)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			role := strings.TrimPrefix(input.Topic, contracts.RoleTopicPrefix)
			item := contracts.MessageEnvelope(contracts.Message{Source: input.Source, Text: input.Message},
				input.Topic, bus.PublishDedupePrefix+input.IdempotencyKey)
			item.SourceEventID = bus.DispatchPostEventID(*input.DispatchPost)
			data, err := json.Marshal(item)
			if err != nil {
				t.Errorf("encode the kept copy: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			ack, err := client.JS().Publish(bus.KeptRoleSubject(role), data, natsgo.MsgId(bus.KeptMsgID(item.DedupeKey, role)))
			if err != nil {
				t.Errorf("keep the copy on role %s's kept lane: %v", role, err)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			stored, err := client.NextStoredMessage(r.Context(), bus.KeptRoleSubject(role), ack.Sequence)
			if err != nil {
				t.Errorf("read the kept copy at %d back: %v", ack.Sequence, err)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			listener.mu.Lock()
			listener.kept = append(listener.kept, stored)
			listener.mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"event_id": item.EventID, "topic": input.Topic, "kept": true, "kept_reason": "unclaimed",
				"kept_until": stored.Time.Add(time.Hour).UnixMilli(),
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

// copies is every copy the stand-in kept, in order.
func (l *keepingListener) copies() []bus.StoredMessage {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]bus.StoredMessage{}, l.kept...)
}

// TestAnUnheldRoleMentionWhoseKeepEndsWithNoHolderSettlesFailed holds the architect's conditions 1
// and 3 for a comment's mention of a Legion role of the comment's own issue that no session holds
// and whose project states no answering,
// through the API's own paths: the comment's creation resolves the mention into the kept form
// (keptForIssueRole) and publishes it once on the role's topic for its first holder, as Dispatch's
// delivery of the comment (publishForRole), and the attempt reads queued under the kept copy's
// envelope, naming no session. When that keep ends with no holder, the listener's expiry notice,
// which the outbox reads through Envoy's public reader (envoybus.ConnectKeptExpiries), settles the
// attempt failed through the kept delivery's expiry settlement
// (settleKeptDelivery), clearing its envelope and appending the comment.delivery receipt, so the
// person who wrote the comment sees it failed and can retry it. With the kept form taken away,
// the attempt fails at once with the listener's no-holder answer and nothing is published; with
// the settlement taken away, the attempt stays queued.
func TestAnUnheldRoleMentionWhoseKeepEndsWithNoHolderSettlesFailed(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the bus client: %v", err)
	}
	testcleanup.Add(t, func() { bustest.Close(t, client) })
	listener := newKeepingListener(t, client)
	// The one outbox of the test's database is the test's own, started before the comment: it
	// relays the mention's delivery intent through the server (dispatch://INFRA-7343) and, holding
	// the publisher hold, reads the kept lanes' expiry notices. A relay beside the server
	// (testServerOptions.relay) would hold that hold itself, and this outbox would stand by and
	// read no notice.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	notices, err := envoybus.ConnectKeptExpiries("first-message-mention-test", []string{url}, func(string) (string, bool) { return "", false }, "")
	if err != nil {
		t.Fatalf("connect the expiry notices' reader: %v", err)
	}
	testcleanup.Add(t, notices.Close)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	holders := roles.NewBuckets(client, roles.Windows{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Publisher: client, Broker: events.NewBroker(), Listen: database.Pool.Listener,
			RoleClaims: holders, Sessions: holders, KeptLanes: client, KeptExpiryNotices: notices,
			Intents: served.background().RelayIntent,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	issue := createInteractionIssue(t, handler, "TEST", "A future reviewer", "before")
	role := legionclaim.RoleToken("test", issue.Key, "reviewer")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Review this change.", "mentions": []map[string]any{{"target": "role:" + role}},
	}))

	// The mention's attempt settles once its send reports, so the copy the send kept is read after.
	deliveries := settledCommentDeliveries(t, database, comment.ID)
	copies := listener.copies()
	if len(copies) != 1 {
		t.Fatalf("the listener kept %d copies of the mention, want one; the attempts are %+v", len(copies), deliveries)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(copies[0].Data, &item); err != nil {
		t.Fatalf("decode the kept copy: %v", err)
	}
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID}
	if item.Topic != contracts.RoleTopicPrefix+role || item.Source != "dispatch" || item.SourceEventID != bus.DispatchPostEventID(post) {
		t.Fatalf("the kept copy = topic %q, source %q, source event %q; want Dispatch's delivery of comment %s on %s's topic",
			item.Topic, item.Source, item.SourceEventID, comment.ID, role)
	}
	if len(deliveries) != 1 || deliveries[0].State != model.DeliveryStateQueued || deliveries[0].SessionID != nil ||
		deliveries[0].EnvelopeID == nil || *deliveries[0].EnvelopeID != item.EventID || deliveries[0].Error != nil {
		t.Fatalf("deliveries = %+v, want one queued for the role's first holder under the kept copy's envelope %s, naming no session and no error",
			deliveries, item.EventID)
	}

	// The keep ends with no holder: the listener's walk stores the copy's expiry notice.
	stored := copies[0]
	if err := client.PublishKeptCopyExpiry(testwait.Context(t), bus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
		Attempt:   bus.KeptCopyAttempt(stored.MsgID, item.DedupeKey, role),
		DedupeKey: item.DedupeKey, Sequence: stored.Sequence,
		KeptAt: stored.Time.UnixMilli(), DroppedAt: stored.Time.Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatalf("store the expiry notice of the kept copy: %v", err)
	}
	failure := model.KeptDeliveryExpiredError(false)
	testwait.Until(t, "the outbox to settle the mention's attempt failed at its copy's expiry", func() ([]model.CommentDelivery, bool) {
		settled := settledCommentDeliveries(t, database, comment.ID)
		return settled, len(settled) == 1 && settled[0].State == model.DeliveryStateFailed && settled[0].EnvelopeID == nil &&
			settled[0].Error != nil && *settled[0].Error == failure
	})
	var receipts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'state' = 'failed'
	`, comment.ID).Scan(&receipts); err != nil {
		t.Fatalf("count the failed attempt's receipts: %v", err)
	}
	if receipts != 1 {
		t.Fatalf("comment %s has %d failed comment.delivery receipts, want the settlement's one", comment.ID, receipts)
	}
}
