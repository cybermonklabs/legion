//go:build unix

package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

func createWaitingItems(t *testing.T, client *bus.Client, maxBytes int64) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() != "KV_"+bus.WaitingItemsBucket {
			continue
		}
		config := store.Config()
		config.Replicas, config.Storage, config.MaxBytes = 1, nats.MemoryStorage, maxBytes
		_, err := client.JS().AddStream(&config)
		require.NoError(t, err)
		return
	}
	t.Fatalf("the hub declares no %s", bus.WaitingItemsBucket)
}

func TestAWaitingItemIsStoredOnceAndLeavesOnlyOnceTheStreamHoldsIt(t *testing.T) {
	t.Parallel()
	client, ctx := keptClient(t), testnats.Context(t)
	createWaitingItems(t, client, 1<<20)
	items := bus.NewWaitingItems(client)
	header := nats.Header{"Envoy-Waits-For": {"session:one"}}
	require.NoError(t, items.Hold(ctx, "key-one", header, []byte("the item")))
	require.NoError(t, items.Hold(ctx, "key-one", header, []byte("the item")), "a second listener that stores the same item")
	require.ErrorContains(t, items.Hold(ctx, "key-one", header, []byte("another item")), "holds another item under its key", "another text under the item's key")
	require.ErrorContains(t, items.Hold(ctx, "key-one", nats.Header{"Envoy-Waits-For": {"session:two"}}, []byte("the item")), "holds another item under its key", "another receiver under the item's key")
	require.NoError(t, items.Hold(ctx, "key-two", header, []byte("the next item")))

	first, err := items.Next(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"key-one", "the item", "session:one"}, []string{first.Key, string(first.Data), first.Header.Get("Envoy-Waits-For")})
	second, err := items.Next(ctx, first.Revision+1)
	require.NoError(t, err)
	require.Equal(t, "key-two", second.Key)
	require.NotEqual(t, first.Nonce(), second.Nonce())

	const subject = "notifications.agent.one"
	require.Error(t, items.HandOut(ctx, first, "no.stream.takes.this", nil, "id-one"), "a subject that no stream stores")
	still, err := items.Next(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, first.Revision, still.Revision, "the item stays while no stream holds it")

	require.NoError(t, items.HandOut(ctx, first, subject, nats.Header{"Envoy-Kept": {"yes"}}, "id-one"))
	require.NoError(t, items.HandOut(ctx, first, subject, nats.Header{"Envoy-Kept": {"yes"}}, "id-one"), "a second listener that hands out the same item")
	require.Equal(t, uint64(1), storedOn(t, client, subject), "the stream holds the item once")
	require.Error(t, items.HandOut(ctx, second, subject, nil, "id-one"), "an id under which the stream holds another item")
	left, err := items.Next(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, "key-two", left.Key)
	require.NoError(t, items.HandOut(ctx, second, subject, nil, "id-two"))
	_, err = items.Next(ctx, 0)
	require.ErrorIs(t, err, nats.ErrMsgNotFound)
}

func TestAWaitingItemThatLeavesIsErased(t *testing.T) {
	t.Parallel()
	client, ctx := keptClient(t), testnats.Context(t)
	createWaitingItems(t, client, 1<<20)
	items := bus.NewWaitingItems(client)
	require.NoError(t, items.Hold(ctx, "key-one", nil, []byte("the text of a private project")))
	item, err := items.Next(ctx, 0)
	require.NoError(t, err)
	deletes, err := client.Connection().SubscribeSync("$JS.API.STREAM.MSG.DELETE.KV_envoy_waiting_items")
	require.NoError(t, err)

	require.NoError(t, items.HandOut(ctx, item, "notifications.agent.one", nil, "id-one"))
	request, err := deletes.NextMsgWithContext(ctx)
	require.NoError(t, err)
	var asked struct {
		Sequence uint64 `json:"seq"`
		NoErase  bool   `json:"no_erase"`
	}
	require.NoError(t, json.Unmarshal(request.Data, &asked))
	require.Equal(t, item.Revision, asked.Sequence)
	require.False(t, asked.NoErase, "the server may leave the item's text on its disk")
}

func TestAStoreThatIsAbsentOrFullTakesNoWaitingItem(t *testing.T) {
	t.Parallel()
	client, ctx := keptClient(t), testnats.Context(t)
	items := bus.NewWaitingItems(client)
	require.Error(t, items.Hold(ctx, "key-one", nil, []byte("the item")), "no store")
	_, err := items.Next(ctx, 0)
	require.Error(t, err)
	require.NotErrorIs(t, err, nats.ErrMsgNotFound, "an absent store is not an empty one")
	_, err = client.JS().StreamInfo("KV_" + bus.WaitingItemsBucket)
	require.ErrorIs(t, err, nats.ErrStreamNotFound, "a listener makes no store")

	createWaitingItems(t, client, 4096)
	require.NoError(t, items.Hold(ctx, "key-one", nil, []byte("the item")))
	require.Error(t, items.Hold(ctx, "key-two", nil, []byte(strings.Repeat("x", 8192))), "more than the store has room for")
	kept, err := items.Next(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, "key-one", kept.Key, "a full store gives up no item for a new one")
}

func TestSessionAccessTellsAMissingAnswerFromAnError(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	request := bus.DispatchSessionAccessRequest{Session: "receiving", Credential: &listenerwire.SessionCredential{Person: "alice@example.com"}}
	access := bus.NewDispatchSessionAccess(client)
	_, err := access.Request(testwait.Context(t), request)
	require.ErrorIs(t, err, bus.ErrAuthorizationAnswerMissing, "no Dispatch serves")
	require.NotErrorIs(t, err, bus.ErrItemUndecided, "no Dispatch serves")

	ended, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	_, err = access.Request(ended, request)
	require.Error(t, err)
	require.NotErrorIs(t, err, bus.ErrAuthorizationAnswerMissing, "a caller that gave up first learned nothing of Dispatch")

	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(ctx context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		switch request.Session {
		case "slow":
			<-ctx.Done()
			return bus.DispatchSessionAccessAnswer{}, ctx.Err()
		case "undecided":
			return bus.DispatchSessionAccessAnswer{Allowed: true, Payload: "text"}, fmt.Errorf("judge the item: %w", bus.ErrItemUndecided)
		}
		return bus.DispatchSessionAccessAnswer{}, errors.New("the item cannot be read")
	})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, client.Connection().Flush())
	for _, session := range []string{"receiving", "slow"} {
		request.Session = session
		_, err = access.Request(testwait.Context(t), request)
		require.Error(t, err)
		require.NotErrorIs(t, err, bus.ErrAuthorizationAnswerMissing, "Dispatch answered %s with an error", session)
	}
	request.Session = "undecided"
	for name, asker := range map[string]*bus.DispatchSessionAccess{"a cluster listener": access, "an edge listener": bus.NewEdgeDispatchSessionAccess(client, "edge-a")} {
		answer, err := asker.Request(testwait.Context(t), request)
		require.ErrorIs(t, err, bus.ErrItemUndecided, name)
		require.ErrorIs(t, err, bus.ErrAuthorizationAnswerMissing, name)
		require.Zero(t, answer, name)
	}
}

func TestEachQuestionThatEndsWithoutADecisionIsCounted(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	const series = "envoy_session_access_answers_missing_total"
	credential := &listenerwire.SessionCredential{Person: "alice@example.com"}
	item, named := &contracts.Envelope{EventID: "event"}, &listenerwire.SessionAccessItem{EventID: "event", SourceEventID: "source"}
	type asker struct {
		name     string
		access   *bus.DispatchSessionAccess
		registry *metrics.Registry
	}
	askers := []asker{
		{"a cluster listener", bus.NewDispatchSessionAccess(client), metrics.New()},
		{"an edge listener", bus.NewEdgeDispatchSessionAccess(client, "edge-a"), metrics.New()},
	}
	requireCounted := func(by asker, when string, noAnswer, undecided int) {
		t.Helper()
		lines := slices.DeleteFunc(strings.Split(strings.TrimSpace(string(by.registry.Text(series))), "\n"), func(line string) bool { return strings.HasPrefix(line, "#") })
		require.ElementsMatch(t, []string{fmt.Sprintf(`%s{reason="no_answer"} %d`, series, noAnswer), fmt.Sprintf(`%s{reason="undecided"} %d`, series, undecided)}, lines, "%s %s", by.name, when)
	}
	for _, by := range askers {
		by.access.CountMissingAnswers(by.registry)
		requireCounted(by, "before its first question", 0, 0)
		for _, request := range []bus.DispatchSessionAccessRequest{
			{Session: "one", Credential: credential, Item: item},
			{Session: "one", Credential: credential, Named: named},
			{Session: "one", Credential: credential},
		} {
			_, err := by.access.Request(testwait.Context(t), request)
			require.ErrorIs(t, err, bus.ErrAuthorizationAnswerMissing, by.name)
		}
		requireCounted(by, "after two questions and a use report that no Dispatch answers", 2, 0)
	}

	stop, err := bus.ServeDispatchSessionAccess(t.Context(), client, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		switch request.Session {
		case "undecided":
			return bus.DispatchSessionAccessAnswer{}, bus.ErrItemUndecided
		case "failing":
			return bus.DispatchSessionAccessAnswer{}, errors.New("the item cannot be read")
		}
		return bus.DispatchSessionAccessAnswer{Allowed: request.Session == "allowed"}, nil
	})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, client.Connection().Flush())
	for _, by := range askers {
		for _, session := range []string{"undecided", "failing", "allowed", "refused"} {
			_, err := by.access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: session, Credential: credential, Item: item})
			require.Equal(t, session == "undecided" || session == "failing", err != nil, "%s asks for the session %s: %v", by.name, session, err)
		}
		requireCounted(by, "after one undecided answer among others", 2, 1)
	}
}

func TestAnEdgesWaitingRequestIsServedOnItsOwnMachinesSubjectsAlone(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	type asked struct {
		machine string
		request bus.EdgeWaitingRequest
	}
	served := make(chan asked, 16)
	stop, err := bus.ServeEdgeWaiting(t.Context(), client, func(_ context.Context, machine string, request bus.EdgeWaitingRequest) error {
		served <- asked{machine, request}
		if request.Session == "refused" {
			return errors.New("the reason that the edge does not learn")
		}
		return nil
	})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, client.Connection().Flush())

	request := bus.EdgeWaitingRequest{Session: "one", StreamID: "stream", Sequence: 7}
	require.NoError(t, bus.AskEdgeWaiting(testwait.Context(t), client, "edge-a", request))
	require.Equal(t, asked{bus.ListenerSpelling("edge-a"), request}, testwait.Receive(t, "the served request", served))

	err = bus.AskEdgeWaiting(testwait.Context(t), client, "edge-a", bus.EdgeWaitingRequest{Session: "refused", StreamID: "stream", Sequence: 8})
	require.Error(t, err, "an item that was not stored")
	require.NotContains(t, err.Error(), "does not learn")
	testwait.Receive(t, "the refused request", served)

	conn := client.Connection()
	data, err := json.Marshal(request)
	require.NoError(t, err)
	watched, err := conn.SubscribeSync(">")
	require.NoError(t, err)
	forged := []string{
		"", "_INBOX.any.answer", "$JS.ACK.ENVOY_NOTIFICATIONS.consumer.1.1.1.1.0", "notifications.agent.ses_other", "_INBOX_envoy._waiting_items.answer",
		"_INBOX_envoy._waiting_edge.answer", "_INBOX_envoy._waiting_edge.edge-a", "_INBOX_envoy._waiting_edge.edge-a.answer.more", "_INBOX_envoy._waiting_edge.edge-b.answer",
	}
	for _, reply := range forged {
		require.NoError(t, conn.PublishMsg(&nats.Msg{Subject: "envoy.waiting.edge.edge-a.v1", Reply: reply, Data: data}))
	}
	require.NoError(t, bus.AskEdgeWaiting(testwait.Context(t), client, "edge-c", request), "a later request, which shows that the forged ones were read")
	require.Equal(t, asked{"edge-c", request}, testwait.Receive(t, "the later request", served))
	stop()
	require.NoError(t, conn.Flush())
	require.Empty(t, served, "a forged request was served")
	for {
		message, err := watched.NextMsg(time.Millisecond)
		if err != nil {
			break
		}
		require.NotContains(t, forged, message.Subject, "a forged request was answered")
	}
}

func TestACopyThatWaitedKeepsItsAttemptUnderItsNewID(t *testing.T) {
	t.Parallel()
	const role, nonce = "reviewer", "0123456789abcdef0123456789abcdef"
	for _, row := range []struct {
		name, key string
		attempt   int
	}{
		{"the first window", "dispatch-1", 1},
		{"the third window", "dispatch-1", 3},
		{"a sender's key that ends as a nonce does", "x:waited:" + nonce, 2},
	} {
		id := bus.KeptAttemptMsgID(row.key, role, row.attempt)
		waited := bus.WaitedKeptMsgID(id, nonce)
		again := bus.WaitedKeptMsgID(waited, strings.Repeat("f", 32))
		if waited == id || again == waited || len(again) != len(waited) {
			t.Errorf("%s: the ids are %q, %q and %q, want each new and none longer for a second wait", row.name, id, waited, again)
		}
		for _, stored := range []string{id, waited, again} {
			if got := bus.KeptCopyAttempt(stored, row.key, role); got != row.attempt {
				t.Errorf("%s: %q reads as attempt %d, want %d", row.name, stored, got, row.attempt)
			}
		}
	}
}
