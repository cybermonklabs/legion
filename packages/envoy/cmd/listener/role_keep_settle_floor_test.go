package main

import (
	"encoding/json"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestASettleOfALostCursorWriteReadsNoBlockSinceTheWriteBefore writes a role's lane cursor,
// stores about 27 MB of filler, closes every block but the first and the last, and writes the
// cursor again, as an end write whose answer the walk lost. The control reads the cursor by
// subject from past the first write, and the closed blocks keep it from the second. The settles of
// that end write, the one right after the lost answer (settleEnd) and the one once the connection
// is back (unsettledConfirm.stored), must each find it stored and send no read by subject. A write
// in its place from another walk must read as the cursor moved, and with no write after the
// expected one the lost write's own error stands.
func TestASettleOfALostCursorWriteReadsNoBlockSinceTheWriteBefore(t *testing.T) {
	server, url := testnats.Start(t)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
	cfg, client := harness.config, harness.client
	ctx := testwait.Context(t)
	const role, holder = "settle-below-the-floor", "ses_settle_below_the_floor"
	subject := bus.KeptRoleCursorSubject(role)
	write := func(cursor bus.KeptRoleCursor, after uint64) uint64 {
		t.Helper()
		body, err := json.Marshal(cursor)
		if err != nil {
			t.Fatal(err)
		}
		seq, err := client.PublishCursorAt(ctx, subject, body, after)
		if err != nil {
			t.Fatalf("write role %s's cursor %+v after %d: %v", role, cursor, after, err)
		}
		return seq
	}
	expected := write(bus.KeptRoleCursor{Kept: 1}, 0)
	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(ctx)); err != nil {
			t.Fatalf("store filler: %v", err)
		}
	}
	blocks := server.StreamBlocks(t, bus.Stream)
	if len(blocks) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the cursor's, two of filler and the one a write goes to", len(blocks))
	}
	server.Stop(t)
	testnats.CloseBlocks(t, blocks[1:len(blocks)-1])
	server.Start(t)
	testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})
	ended := bus.KeptRoleCursor{Kept: 5, EndID: "end-whose-answer-was-lost"}
	landed := write(ended, expected)

	t.Run("control: a read by subject from past the write before does not reach it past the closed blocks", func(t *testing.T) {
		if found, err := readBySubjectRaw(t, client, subject, expected+1); err == nil && found == landed {
			t.Fatalf("the read by subject from %d found the write at %d past the closed blocks: the blocks are not the ones the walk loads", expected+1, landed)
		}
	})

	wire := watchReadsBySubject(t, url, subject)
	lost := errors.New("the end write's answer was lost")
	lane := &roleKeepLaneCursor{cfg: cfg, role: role, holder: holder, subject: subject, seq: expected}
	if err := lane.settleEnd(ctx, ended, expected, lost); err != nil || lane.seq != landed {
		t.Fatalf("the settle of the end write stored at %d after %d answered %v with the lane at %d, want it found stored and the lane at %d", landed, expected, err, lane.seq, landed)
	}
	unsettled := &unsettledConfirm{role: role, holder: holder, subject: subject, kept: ended.Kept, endID: ended.EndID, after: expected}
	if stored, err := unsettled.stored(ctx, cfg); !stored || err != nil {
		t.Fatalf("the settle once the connection was back found the end write stored=%t (%v), want it stored", stored, err)
	}
	other := &roleKeepLaneCursor{cfg: cfg, role: role, holder: holder, subject: subject, seq: expected}
	if err := other.settleEnd(ctx, bus.KeptRoleCursor{Kept: 5, EndID: "end-never-stored"}, expected, lost); !errors.Is(err, bus.ErrCursorMoved) {
		t.Fatalf("the settle of an end write another walk's write stands in place of answered %v, want the cursor moved", err)
	}
	none := &roleKeepLaneCursor{cfg: cfg, role: role, holder: holder, subject: subject, seq: landed}
	if err := none.settleEnd(ctx, bus.KeptRoleCursor{Kept: 6, EndID: "end-never-sent"}, landed, lost); !errors.Is(err, lost) || errors.Is(err, bus.ErrCursorMoved) {
		t.Fatalf("the settle of an end write with no cursor write after %d answered %v, want the write's own error", landed, err)
	}
	if sent := wire.since(client); len(sent) != 0 {
		t.Fatalf("the settles read role %s's cursor by subject from %v, want no read by subject", role, sent)
	}
}

// readBySubjectRaw sends a stored-message read of subject by subject from start and answers the
// sequence it found, or the server's error.
func readBySubjectRaw(t *testing.T, client *bus.Client, subject string, start uint64) (uint64, error) {
	t.Helper()
	body, err := json.Marshal(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{Seq: start, NextFor: subject})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := client.Connection().RequestWithContext(testwait.Context(t), "$JS.API.STREAM.MSG.GET."+bus.Stream, body)
	if err != nil {
		return 0, err
	}
	var answer struct {
		Message *struct {
			Sequence uint64 `json:"seq"`
		} `json:"message"`
		Error *natsgo.APIError `json:"error"`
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

// readsBySubject records the stored-message reads of the stream that name one subject, as the
// server receives them.
type readsBySubject struct {
	t       *testing.T
	msgs    chan *natsgo.Msg
	mark    string
	subject string
}

func watchReadsBySubject(t *testing.T, url, subject string) *readsBySubject {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	w := &readsBySubject{t: t, msgs: make(chan *natsgo.Msg, 1<<12), mark: "readsbysubject.mark", subject: subject}
	for _, watched := range []string{"$JS.API.STREAM.MSG.GET." + bus.Stream, w.mark} {
		if _, err := conn.ChanSubscribe(watched, w.msgs); err != nil {
			t.Fatalf("subscribe to %s: %v", watched, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return w
}

// since is the starts of the reads of the subject by subject the server received since the last
// call, of those client sent before it.
func (w *readsBySubject) since(client *bus.Client) []uint64 {
	w.t.Helper()
	if err := client.Conn.Publish(w.mark, nil); err != nil {
		w.t.Fatal(err)
	}
	if err := client.Conn.Flush(); err != nil {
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
		if json.Unmarshal(msg.Data, &read) == nil && read.Next == w.subject {
			starts = append(starts, read.Seq)
		}
	}
}
