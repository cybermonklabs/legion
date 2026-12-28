package bus

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestStoredHeaderBlockReadsTheRawBlock(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, uri := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: public})
	client := serverClient(t, uri, WithEnvironment(testnats.SeedOnly(seed)))
	const stream = "HEADER_BLOCKS"
	if _, err := client.JS().AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"blocks.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create %s: %v", stream, err)
	}
	ctx := testwait.Context(t)
	planted := []byte("NATS/1.0\r\nNats-Msg-Id: planted\r\n\r\nNats-Stream: PLANTED\r\n\r\n")
	testnats.PublishHeaderBlock(t, uri, seed, "blocks.planted", planted, []byte("planted"))
	plantedSeq := testwait.Until(t, stream+" to store the message published with a planted empty line", func() (uint64, bool) {
		info, err := client.JS().StreamInfo(stream)
		if err != nil {
			return 0, false
		}
		return info.State.LastSeq, info.State.LastSeq == 1
	})
	ack, err := client.JS().Publish("blocks.plain", []byte("plain"))
	if err != nil {
		t.Fatalf("publish a message with no headers: %v", err)
	}

	if block, err := client.StoredHeaderBlock(ctx, stream, plantedSeq); err != nil || !bytes.Equal(block, planted) {
		t.Errorf("StoredHeaderBlock of the planted message = %q, %v; want %q", block, err, planted)
	}
	if block, err := client.StoredHeaderBlock(ctx, stream, ack.Sequence); err != nil || block == nil || len(block) != 0 {
		t.Errorf("StoredHeaderBlock of a message with no headers = %#v, %v; want an empty block that is not nil", block, err)
	}
	if block, err := client.StoredHeaderBlock(ctx, stream, ack.Sequence+1); !errors.Is(err, ErrNoMessage) {
		t.Errorf("StoredHeaderBlock past the stream's last message = %q, %v; want ErrNoMessage", block, err)
	}
}

func TestStoredOperatorEndKeyCAS(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := serverClient(t, uri)
	const stream = "OPERATOR_END_KEYS"
	js := client.JS()
	if _, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"ends.>"}, Storage: nats.FileStorage}); err != nil {
		t.Fatalf("create %s: %v", stream, err)
	}
	ctx := testwait.Context(t)
	for _, row := range []struct {
		name    string
		zero    string
		padding string
	}{
		{name: "decimal", zero: "0"},
		{name: "leading_zeroes", zero: "0000", padding: strings.Repeat("0", 64)},
	} {
		t.Run(row.name, func(t *testing.T) {
			subject := "ends." + row.name + ".op"
			publish := func(expectation string, data []byte) (*nats.PubAck, error) {
				msg := nats.NewMsg(subject)
				msg.Header.Set(nats.ExpectedLastSubjSeqHdr, expectation)
				msg.Data = data
				return js.PublishMsg(msg, nats.Context(ctx))
			}
			stored := func(revision uint64, expectation string, data []byte, refused bool) *nats.RawStreamMsg {
				t.Helper()
				current, err := js.GetLastMsg(stream, subject, nats.Context(ctx))
				if err != nil {
					t.Fatalf("read %s: %v", subject, err)
				}
				if current.Subject != subject || current.Sequence != revision || !bytes.Equal(current.Data, data) {
					t.Fatalf("stored %s = subject %q, revision %d, data %q; want revision %d, data %q", subject, current.Subject, current.Sequence, current.Data, revision, data)
				}
				block, err := client.StoredHeaderBlock(ctx, stream, current.Sequence)
				if err != nil {
					t.Fatalf("read the stored header block at revision %d: %v", current.Sequence, err)
				}
				want := []byte("NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: " + expectation + "\r\n\r\n")
				if !bytes.Equal(block, want) {
					t.Fatalf("stored header block = %q, want %q", block, want)
				}
				if err := listenerwire.CheckOperatorEndKey(block); (err != nil) != refused {
					t.Fatalf("CheckOperatorEndKey(%q) = %v, want refused %t", block, err, refused)
				}
				return current
			}

			created, err := publish(row.zero, []byte("created"))
			if err != nil {
				t.Fatalf("create %s at expectation %q: %v", subject, row.zero, err)
			}
			current := stored(created.Sequence, row.zero, []byte("created"), false)
			expectation := row.padding + strconv.FormatUint(current.Sequence, 10)
			updated, err := publish(expectation, []byte("updated"))
			if err != nil {
				t.Fatalf("update %s at observed revision %q: %v", subject, expectation, err)
			}
			if updated.Sequence <= current.Sequence {
				t.Fatalf("update revision %d did not advance past %d", updated.Sequence, current.Sequence)
			}
			current = stored(updated.Sequence, expectation, []byte("updated"), false)

			stale := row.padding + strconv.FormatUint(created.Sequence, 10)
			_, err = publish(stale, []byte("stale"))
			var apiErr *nats.APIError
			if !errors.As(err, &apiErr) || apiErr.ErrorCode != nats.JSErrCodeStreamWrongLastSequence {
				t.Fatalf("update %s at stale revision %q = %v, want the server's wrong-last-sequence refusal", subject, stale, err)
			}
			stored(current.Sequence, expectation, []byte("updated"), false)

			unfenced, err := publish("", []byte("unfenced"))
			if err != nil {
				t.Fatalf("control: an empty expectation on existing %s = %v, want an unfenced write", subject, err)
			}
			if unfenced.Sequence <= current.Sequence {
				t.Fatalf("unfenced write revision %d did not advance past %d", unfenced.Sequence, current.Sequence)
			}
			stored(unfenced.Sequence, "", []byte("unfenced"), true)
		})
	}
}
