package bus

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/streamfloor"
)

// TestReadFloorNowBoundsTheReadsByTimeAndByBytes stores one message, waits two seconds, and
// stores four more of the same size. A one-second window must start at the first message after
// the wait, with its store time, and an hour's window at the stream's first message. A byte bound
// of two messages' worth by the stream's own count, under an hour's window, must start two
// messages before the end instead. An empty stream admits every start, and a window that starts
// past the newest message, which the server answers with no message, must fail rather than read
// as the end of the stream.
func TestReadFloorNowBoundsTheReadsByTimeAndByBytes(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	empty, err := client.ReadFloorNow(ctx, streamfloor.Bounds{Window: time.Hour, Bytes: math.MaxUint64})
	if err != nil || !empty.Admits(1) || !empty.Admits(1_000) {
		t.Fatalf("the floor of an empty stream is %+v (%v), want one that admits every start", empty, err)
	}
	var stored []uint64
	store := func() {
		t.Helper()
		ack, err := client.JS().Publish(KeptRoleSubject("read-floor"), []byte("{}"), nats.Context(ctx))
		if err != nil {
			t.Fatalf("store a message: %v", err)
		}
		stored = append(stored, ack.Sequence)
	}
	store()
	time.Sleep(2 * time.Second)
	for range 4 {
		store()
	}
	info, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	afterGap, err := client.StoredMessageAt(ctx, stored[1])
	if err != nil {
		t.Fatal(err)
	}
	twoMessages := 2 * info.State.Bytes / info.State.Msgs

	for _, row := range []struct {
		name   string
		bounds streamfloor.Bounds
		want   uint64
	}{
		{name: "a one-second window starts after the two-second gap", bounds: streamfloor.Bounds{Window: time.Second, Bytes: math.MaxUint64}, want: stored[1]},
		{name: "control: an hour's window with no byte bound starts at the stream's first message", bounds: streamfloor.Bounds{Window: time.Hour, Bytes: math.MaxUint64}, want: stored[0]},
		{name: "an hour's window bounded to two messages' bytes starts two messages before the end", bounds: streamfloor.Bounds{Window: time.Hour, Bytes: twoMessages}, want: stored[len(stored)-2]},
	} {
		got, err := client.ReadFloorNow(ctx, row.bounds)
		if err != nil || got.Seq != row.want || got.First != stored[0] {
			t.Errorf("%s: the floor is %+v (%v); want %d over a stream that starts at %d", row.name, got, err, row.want, stored[0])
		}
		if row.want == stored[1] && !got.At.Equal(afterGap.Time) {
			t.Errorf("%s: the floor's store time is %v, want %v, the store time of the message at %d", row.name, got.At, afterGap.Time, stored[1])
		}
	}
	got, err := client.ReadFloorNow(ctx, streamfloor.Bounds{Window: -time.Hour, Bytes: math.MaxUint64})
	if !errors.Is(err, streamfloor.ErrStreamMoved) {
		t.Errorf("a window that starts an hour past the newest message gave the floor %+v (%v), want the server's answer of no message as an error", got, err)
	}
}

// TestAReadBySubjectBelowTheFloorIsRefusedUnsent stores a copy on a lane, then about 27 MB of
// filler on another subject, closes every block but the first and the last, reads the floor at the
// stream's end and stores a second copy there. The control sends the read by subject from past the
// first copy and must fail on a closed block. Through NextStoredMessageAbove the same start, and
// a start at the stream's first sequence, must be refused with ErrBelowFloor, which no sent read
// could answer; a start at the floor must find the second copy.
func TestAReadBySubjectBelowTheFloorIsRefusedUnsent(t *testing.T) {
	server, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	lane := KeptRoleSubject("floor-reads")
	first, err := client.JS().Publish(lane, []byte(`{"copy":1}`), nats.Context(ctx))
	if err != nil {
		t.Fatalf("store the lane's first copy: %v", err)
	}
	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish(NotificationTopicPrefix+"team.floor-reads-filler", filler, nats.Context(ctx)); err != nil {
			t.Fatalf("store filler: %v", err)
		}
	}
	blocks := server.StreamBlocks(t, Stream)
	if len(blocks) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the copy's, two of filler and the one a write goes to", len(blocks))
	}
	server.Stop(t)
	testnats.CloseBlocks(t, blocks[1:len(blocks)-1])
	server.Start(t)
	testwait.Until(t, "the client to reconnect once its server started again", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})
	floor, err := client.ReadFloorNow(ctx, streamfloor.Bounds{Window: time.Hour, Bytes: 1})
	if err != nil {
		t.Fatalf("read the floor: %v", err)
	}
	later, err := client.JS().Publish(lane, []byte(`{"copy":2}`), nats.Context(ctx))
	if err != nil {
		t.Fatalf("store the lane's copy past the floor: %v", err)
	}
	t.Logf("the lane's copies are at %d and %d; the floor is %+v", first.Sequence, later.Sequence, floor)

	t.Run("control: a read by subject from past the first copy does not reach the second past the closed blocks", func(t *testing.T) {
		if found, err := readBySubjectRaw(t, client, lane, first.Sequence+1); err == nil && found == later.Sequence {
			t.Fatalf("the read by subject from %d found the copy at %d past the closed blocks: the blocks are not the ones the walk loads", first.Sequence+1, later.Sequence)
		}
	})

	wire := watchReadsBySubject(t, uri)
	below, err := client.NextStoredMessageAbove(ctx, floor, lane, first.Sequence+1)
	var refused *BelowFloorError
	if !errors.Is(err, ErrBelowFloor) || !errors.As(err, &refused) || refused.Start != first.Sequence+1 || refused.Floor != floor || refused.Subject != lane {
		t.Fatalf("a read from %d below the floor %d answered %d (%v), want a refusal naming that start, the lane and the floor", first.Sequence+1, floor.Seq, below.Sequence, err)
	}
	if _, err := client.NextStoredMessageAbove(ctx, floor, lane, floor.First); !errors.Is(err, ErrBelowFloor) {
		t.Fatalf("a read from the stream's first sequence %d answered %v, want a refusal", floor.First, err)
	}
	if above, err := client.NextStoredMessageAbove(ctx, floor, lane, floor.Seq); err != nil || above.Sequence != later.Sequence {
		t.Fatalf("a read from the floor %d answered %d (%v), want the copy at %d", floor.Seq, above.Sequence, err, later.Sequence)
	}
	if sent := wire.of(client, lane); len(sent) != 1 || sent[0] != floor.Seq {
		t.Fatalf("the reads of %s by subject sent from %v, want the one from the floor %d alone", lane, sent, floor.Seq)
	}
}

// readBySubjectRaw sends a stored-message read of subject by subject from start and answers the
// sequence it found, or the server's error.
func readBySubjectRaw(t *testing.T, client *Client, subject string, start uint64) (uint64, error) {
	t.Helper()
	body, err := json.Marshal(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{Seq: start, NextFor: subject})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := client.Connection().RequestWithContext(testwait.Context(t), storedMessageAPI, body)
	if err != nil {
		return 0, err
	}
	var answer struct {
		Message *struct {
			Sequence uint64 `json:"seq"`
		} `json:"message"`
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return 0, err
	}
	if answer.Error != nil {
		return 0, answer.Error
	}
	if answer.Message == nil {
		return 0, errors.New("the answer holds no message")
	}
	return answer.Message.Sequence, nil
}

// readsBySubject records the stored-message reads of the stream that name a subject, as the server
// receives them.
type readsBySubject struct {
	t    *testing.T
	msgs chan *nats.Msg
	mark string
}

func watchReadsBySubject(t *testing.T, uri string) *readsBySubject {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	w := &readsBySubject{t: t, msgs: make(chan *nats.Msg, 1<<12), mark: "readsbysubject.mark." + t.Name()}
	w.mark = strings.Map(func(r rune) rune {
		if r == ' ' || r == '/' || r == '*' || r == '>' {
			return '_'
		}
		return r
	}, w.mark)
	for _, subject := range []string{storedMessageAPI, w.mark} {
		if _, err := conn.ChanSubscribe(subject, w.msgs); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return w
}

// of is the starts of the reads of subject by subject the server received since the last call,
// of those client sent before it.
func (w *readsBySubject) of(client *Client, subject string) []uint64 {
	w.t.Helper()
	if err := client.Connection().Publish(w.mark, nil); err != nil {
		w.t.Fatal(err)
	}
	if err := client.Connection().Flush(); err != nil {
		w.t.Fatal(err)
	}
	var starts []uint64
	for {
		msg := testwait.Receive(w.t, "the mark published after the reads", w.msgs)
		if msg.Subject == w.mark {
			return starts
		}
		var read struct {
			Seq  uint64 `json:"seq"`
			Next string `json:"next_by_subj"`
		}
		if json.Unmarshal(msg.Data, &read) == nil && read.Next == subject {
			starts = append(starts, read.Seq)
		}
	}
}

func TestACachedReadFloorIsReusedAndAFreshOneReplacesIt(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	publish := func() uint64 {
		t.Helper()
		ack, err := client.JS().Publish(KeptRoleSubject("cached-floor"), []byte("{}"), nats.Context(ctx))
		if err != nil {
			t.Fatalf("store a message: %v", err)
		}
		return ack.Sequence
	}
	publish()
	bounds := streamfloor.Bounds{Window: time.Hour, Bytes: 1}
	read, err := client.CachedReadFloor(ctx, bounds)
	if err != nil {
		t.Fatal(err)
	}
	last := publish()
	if cached, err := client.CachedReadFloor(ctx, bounds); err != nil || cached != read {
		t.Fatalf("the cached floor after a store is %+v (%v), want %+v, the floor read before it", cached, err, read)
	}
	fresh, err := client.ReadFloorNow(ctx, bounds)
	if err != nil || fresh.Seq != last+1 {
		t.Fatalf("a fresh floor is %+v (%v), want %d, past the newest message", fresh, err, last+1)
	}
	if cached, err := client.CachedReadFloor(ctx, bounds); err != nil || cached != fresh {
		t.Fatalf("the cached floor after a fresh read is %+v (%v), want %+v", cached, err, fresh)
	}
}

func TestSequenceAtFindsTheFirstMessageStoredSinceATime(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client, err := ConnectOwningStream([]string{uri}, WithReplicas(1), WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	before, err := client.JS().Publish(KeptRoleSubject("sequence-at"), []byte("{}"), nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	since := time.Now()
	after, err := client.JS().Publish(KeptRoleSubject("sequence-at-other"), []byte("{}"), nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	seq, at, err := client.SequenceAt(ctx, since)
	if err != nil || seq != after.Sequence || at.Before(since) {
		t.Fatalf("SequenceAt(%v) is %d at %v (%v), want %d, the message stored after it, not %d", since, seq, at, err, after.Sequence, before.Sequence)
	}
	if seq, _, err := client.SequenceAt(ctx, time.Now().Add(time.Hour)); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("SequenceAt an hour from now is %d (%v), want nats.ErrMsgNotFound", seq, err)
	}
}
