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

func TestStoredOperatorEndKeyCAS(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := serverClient(t, uri)
	const stream = "CONDITIONAL_WRITES"
	js := client.JS()
	if _, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"writes.>"}, Storage: nats.FileStorage}); err != nil {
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
			subject := "writes." + row.name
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
				exact, err := ReadExactValue(ctx, JetStreamAPI{Requests: client.Connection()}, stream, current.Sequence)
				if err != nil {
					t.Fatalf("read the stored header block at revision %d: %v", current.Sequence, err)
				}
				block := exact.Value.Header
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
