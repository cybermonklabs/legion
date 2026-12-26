package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const originWire = "Envoy-Origin-Subject"

func originsOf(t *testing.T, client *bus.Client, subject, eventID string) []string {
	t.Helper()
	ctx := testwait.Context(t)
	seq := testwait.Until(t, fmt.Sprintf("event %s on %s", eventID, subject), func() (uint64, bool) {
		messages, err := readStoredFrom(ctx, client, subject, 1)
		if err != nil {
			t.Fatalf("read what the stream holds on %s: %v", subject, err)
		}
		for _, message := range messages {
			var item contracts.Envelope
			if json.Unmarshal(message.Data, &item) == nil && item.EventID == eventID {
				return message.Sequence, true
			}
		}
		return 0, false
	})
	raw, err := client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the message at %d on %s: %v", seq, subject, err)
	}
	return raw.Header[originWire]
}

func requireOrigin(t *testing.T, what string, got []string, source string) {
	t.Helper()
	var want []string
	if _, form := contracts.PerSessionFormOf(source); form {
		want = []string{source}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s, first stored on %s, carries Envoy-Origin-Subject %q, want %q", what, source, got, want)
	}
}
