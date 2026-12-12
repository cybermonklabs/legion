//go:build unix

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func TestStoredRecordConflictChecksSubjectAndPublishTime(t *testing.T) {
	payload := []byte("same-bytes")
	hash := sha256.Sum256(payload)
	published := time.Unix(1700000000, 123000000).UTC()
	for _, tc := range []struct {
		name     string
		subject  string
		millis   int64
		conflict bool
	}{
		{name: "identical record", subject: "notifications.legion.p.worker", millis: published.UnixMilli()},
		{name: "same bytes on different subject", subject: "notifications.legion.p.state", millis: published.UnixMilli(), conflict: true},
		{name: "same bytes at different publish time", subject: "notifications.legion.p.worker", millis: published.UnixMilli() - 1, conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, "{\"sequence\":\"1\",\"raw_hash\":\"%s\",\"subject\":%q,\"published_ms\":\"%d\"}\n", hex.EncodeToString(hash[:]), tc.subject, tc.millis)
			}))
			defer h.Close()
			writer := writer{incarnation: "ENVOY_NOTIFICATIONS@stable-id#0", clickhouse: clickhouse{url: h.URL, client: h.Client()}}
			messages := []*nats.Msg{{Subject: "notifications.legion.p.worker", Data: payload}}
			metadata := []*nats.MsgMetadata{{Sequence: nats.SequencePair{Stream: 1}, Timestamp: published}}
			got, err := writer.batchHasConflict(context.Background(), messages, metadata)
			if err != nil || got != tc.conflict {
				t.Fatalf("conflict = %v, %v; want %v", got, err, tc.conflict)
			}
		})
	}
}
