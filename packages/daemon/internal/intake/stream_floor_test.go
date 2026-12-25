package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/streamfloor"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheConsumersReadNoStoredMessageBySubjectBelowTheReadFloor stores a pull request event the
// GitHub consumer leaves waiting and three messages no consumer reads, with the read floor two
// messages from the end. The Dispatch consumer, which holds nothing, must read as idle; the GitHub
// consumer must read as not caught up because its waiting message lies below the floor, and its
// lag must name the oldest waiting message as below the floor, with no time, rather than a time no
// read found. None of those reads may read the stream by subject from below the floor, which the
// control shows the wire records.
func TestTheConsumersReadNoStoredMessageBySubjectBelowTheReadFloor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	github := githubConsumerName(spec.Project)
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	waiting := publishStored(t, js, stream, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	for range 3 {
		publish(t, js, "notifications.team.floor-filler", pullRequestOpenedEnvelope(t, 2))
	}
	awaitWaiting(t, stream, github, 1)
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state := info.State
	if state.Msgs != 4 || state.LastSeq != 4 {
		t.Fatalf("UNKNOWN: the stream holds %d messages through %d, want 4 through 4: the case's premise", state.Msgs, state.LastSeq)
	}
	consumers.spec.ReadFloor = streamfloor.Bounds{Window: time.Hour, Bytes: 2*state.Bytes/state.Msgs + 1}
	const floor = 3
	wire := watchReadsBySubject(t, js.Conn())

	t.Run("control: a read by subject is seen on the wire", func(t *testing.T) {
		if _, err := stream.GetMsg(ctx, 1, jetstream.WithGetMsgSubject("notifications.github.>")); err != nil {
			t.Fatalf("read the GitHub event by subject from 1: %v", err)
		}
		if sent := wire.since(t, js.Conn()); !slices.Equal(sent, []uint64{1}) {
			t.Fatalf("the wire shows reads by subject from %v, want the control's from 1", sent)
		}
	})

	if position, err := consumers.DispatchPosition(ctx); err != nil || !position.Idle {
		t.Errorf("the Dispatch consumer, which holds nothing, reads %+v (%v), want idle", position, err)
	}
	if caught, err := consumers.GitHubCaughtUp(ctx, int64(state.LastSeq)); err != nil || caught.CaughtUp || !caught.BelowFloor || caught.Waiting != 1 {
		t.Errorf("the GitHub consumer with its waiting message at 1 below the floor %d reads %+v (%v), want not caught up, below the floor, 1 waiting", floor, caught, err)
	}
	lag := lagNamed(t, consumers.Lag(ctx), github)
	if lag.Waiting != 1 || !lag.OldestAt.IsZero() || !strings.Contains(lag.Unavailable, "below the read floor 3") {
		t.Errorf("the GitHub consumer's lag is %+v, want 1 waiting, no oldest time and the oldest named as below the read floor 3; the waiting message was stored at %s", lag, waiting)
	}
	var below []uint64
	for _, start := range wire.since(t, js.Conn()) {
		if start < floor {
			below = append(below, start)
		}
	}
	if len(below) != 0 {
		t.Fatalf("the consumers read the stream by subject from %v, below the floor %d", below, floor)
	}
}

func TestAHeldKeyBelowTheReadFloorNeedsItsOwnHistory(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = holdClockForTest(t)
	pool := testpg.ForProject(migratedPool(t))
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	const delayed = "CAPTURE-14"
	earlier := json.RawMessage(`{"id":103,"issue_key":"CAPTURE-14","seq":1,"notify":true,"type":"issue.claimed","payload":{"claim":{"actor":{"kind":"user","id":"operator"}}}}`)
	later := json.RawMessage(`{"id":104,"issue_key":"CAPTURE-14","seq":2,"notify":true,"type":"issue.updated","payload":{"key":"CAPTURE-14","status":"todo"}}`)
	publish(t, js, "notifications.team.floor-filler", pullRequestOpenedEnvelope(t, 2))
	publish(t, js, "notifications.dispatch.issue.CAPTURE.CAPTURE-14.issue.claimed", newDispatchFeed().published(t, string(earlier)))
	for range 2 {
		publish(t, js, "notifications.team.floor-filler", pullRequestOpenedEnvelope(t, 2))
	}
	awaitWaiting(t, stream, dispatchConsumerName(spec.Project), 1)
	if _, err := ApplyFact(ctx, pool, "dispatch", "dispatch-104", DispatchIssue{Key: delayed, Seq: 2, Status: "todo"}); err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state := info.State
	if state.Msgs != 4 || state.FirstSeq != 1 || state.LastSeq != 4 {
		t.Fatalf("fixture stream holds %d messages from %d through %d, want four from 1 through 4", state.Msgs, state.FirstSeq, state.LastSeq)
	}
	consumers.spec.ReadFloor = streamfloor.Bounds{Window: time.Hour, Bytes: 2*state.Bytes/state.Msgs + 1}
	wire := watchReadsBySubject(t, js.Conn())
	key := spec.Project + "-11"
	candidates := map[string]DispatchHold{key: {Stamp: 1, AppliedSeq: 2, ListedSeq: 2}}

	noNewEvents := func(_ context.Context, _ string, after int64) (dispatch.EventPage, error) {
		return dispatch.EventPage{Last: after}, nil
	}
	unchanged := func(_ context.Context, issue string) (dispatch.Issue, error) {
		return dispatch.Issue{Key: issue, LastSeq: 2}, nil
	}
	confirmAt := func(_ context.Context, issue string, seq int64) (bool, error) {
		return issue == key && seq == 2, nil
	}
	proof, err := consumers.CheckDispatchHolds(ctx, 2, 4, candidates, noNewEvents, unchanged, confirmAt)
	if _, confirmed := proof.Keys[key]; !confirmed || err != nil {
		t.Errorf("the same key with its unread range starting at the read floor yielded %v, error %v, want %s confirmed", proof.Keys, err, key)
	}
	starts := wire.since(t, js.Conn())
	if len(starts) == 0 || slices.ContainsFunc(starts, func(start uint64) bool { return start != 3 }) {
		t.Errorf("the proof within the floor issued subject reads from %v, want at least one from 3 and none from elsewhere", starts)
	}

	pending := spec.Project + "-12"
	incomplete := spec.Project + "-13"
	candidates[pending] = DispatchHold{Stamp: 1, AppliedSeq: 2, ListedSeq: 2}
	candidates[incomplete] = DispatchHold{Stamp: 1, AppliedSeq: 2, ListedSeq: 3}
	candidates[delayed] = DispatchHold{Stamp: 1, AppliedSeq: 2, ListedSeq: 2}
	history := map[string][]json.RawMessage{delayed: {earlier, later}}
	for i, issue := range []string{key, pending, incomplete} {
		for seq := range 2 {
			history[issue] = append(history[issue], json.RawMessage(fmt.Sprintf(
				`{"id":%d,"issue_key":%q,"seq":%d,"notify":true,"type":"comment.created","payload":{"id":"note"}}`,
				201+i*2+seq, issue, seq+1)))
		}
	}
	history[key] = append(history[key], json.RawMessage(`{"id":101,"issue_key":"CAPTURE-11","seq":3,"notify":true,"type":"comment.created","payload":{"id":"note"}}`))
	history[pending] = append(history[pending], json.RawMessage(`{"id":102,"issue_key":"CAPTURE-12","seq":3,"notify":true,"type":"issue.updated","payload":{"key":"CAPTURE-12","status":"backlog"}}`))
	page := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
		events := history[issue]
		return dispatch.EventPage{Last: int64(len(events)), Events: events[min(after, int64(len(events))):]}, nil
	}
	issueRow := func(_ context.Context, issue string) (dispatch.Issue, error) {
		return dispatch.Issue{Key: issue, LastSeq: int64(len(history[issue]))}, nil
	}
	confirm := func(_ context.Context, issue string, seq int64) (bool, error) {
		return seq == int64(len(history[issue])), nil
	}
	proof, err = consumers.CheckDispatchHolds(ctx, 1, 4, candidates, page, issueRow, confirm)
	if _, confirmed := proof.Keys[key]; !confirmed || len(proof.Keys) != 1 || err != nil {
		t.Errorf("own history below the read floor yielded %v, error %v, want only %s confirmed", proof.Keys, err, key)
	}
	if _, err := ApplyFact(ctx, pool, "dispatch", "dispatch-103", DispatchClaim{Key: delayed, Seq: 1, ClaimedBy: "user:operator"}); err != nil {
		t.Fatal(err)
	}
	proof, err = consumers.CheckDispatchHolds(ctx, 1, 4, candidates, page, issueRow, confirm)
	if through := proof.Keys[delayed].CheckedSeq; through != 2 || len(proof.Keys) != 2 || err != nil {
		t.Errorf("after the older claim applied, own history yielded %v, error %v, want %s and %s confirmed", proof.Keys, err, key, delayed)
	}
	if starts := wire.since(t, js.Conn()); len(starts) != 0 {
		t.Errorf("the history proof issued subject reads from %v, want none", starts)
	}
}

type readsBySubject struct {
	msgs chan *nats.Msg
	mark string
}

func watchReadsBySubject(t *testing.T, conn *nats.Conn) *readsBySubject {
	t.Helper()
	w := &readsBySubject{msgs: make(chan *nats.Msg, 1<<12), mark: nats.NewInbox()}
	for _, subject := range []string{"$JS.API.STREAM.MSG.GET." + notificationStream, "$JS.API.DIRECT.GET." + notificationStream, w.mark} {
		subscription, err := conn.ChanSubscribe(subject, w.msgs)
		if err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
		t.Cleanup(func() { _ = subscription.Unsubscribe() })
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *readsBySubject) since(t *testing.T, conn *nats.Conn) []uint64 {
	t.Helper()
	if err := conn.Publish(w.mark, nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	var starts []uint64
	for {
		msg := testwait.Receive(t, "the mark published after the reads", w.msgs)
		if msg.Subject == w.mark {
			return starts
		}
		var read struct {
			Seq  uint64 `json:"seq"`
			Next string `json:"next_by_subj"`
		}
		if json.Unmarshal(msg.Data, &read) == nil && read.Next != "" {
			starts = append(starts, read.Seq)
		}
	}
}
