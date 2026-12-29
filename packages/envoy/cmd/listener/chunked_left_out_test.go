package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAChunkedRecordKeepsNoTopicTheFilterLeavesOut(t *testing.T) {
	t.Parallel()
	const (
		fourth   = "*.team.chunked"
		matched  = "notifications.team.chunked"
		covering = "notifications.team.counted.>"
		counted  = "notifications.team.counted.k-0"
	)
	for _, tc := range []struct {
		name       string
		sessionID  string
		tokenBytes int
		pastMax    bool
	}{
		{"a record past the max payload, stored in chunks", "ses_chunked_left_out", recordTestLongToken, true},
		{"control: a record under the max payload", "ses_whole_left_out", recordTestShortToken, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, url := recordSizeBus(t, 0)
			wide := wideTopics(recordTestTopicCount, tc.tokenBytes, "legion-controller")
			wide = wide[:len(wide)-1]
			topics := append(slices.Clone(wide), covering, fourth)
			if size, maxPayload := len(mustJSON(t, topics)), int(client.Conn.MaxPayload()); (size > maxPayload) != tc.pastMax {
				t.Fatalf("UNKNOWN: the topics take %d bytes as JSON against the server's max payload of %d bytes: the case wants past it %v", size, maxPayload, tc.pastMax)
			}

			rig := newRecipientRigOn(t, client, url)
			rig.stillClock()
			rig.register(t, recipientSender, []string{counted})
			encoded, err := json.Marshal(map[string]any{
				"session_id":      tc.sessionID,
				"self_subscribed": true,
				"title":           "a wide session",
				"topics":          topics,
				"delivery":        map[string]any{"consumer": true, "epoch": "epoch-" + tc.sessionID},
			})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", bytes.NewReader(encoded))
			answered := routeAnswer(t, rig.mux.ServeHTTP, request)
			recorder := testwait.Receive(t, "the registration of "+tc.sessionID+" to answer with the routes' clock unmoved", answered)
			if recorder.Code != http.StatusOK {
				t.Fatalf("the registration of %s was answered %d, want 200: %s", tc.sessionID, recorder.Code, recorder.Body.String())
			}
			var answer listenerwire.SubscribeResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatalf("decode the registration's answer: %v", err)
			}
			if !slices.ContainsFunc(answer.Warnings, func(warning string) bool { return strings.HasPrefix(warning, fourth+" was not registered") }) {
				t.Errorf("the answer's warnings %q name no %s as not registered", answer.Warnings, fourth)
			}

			row, _, err := rig.harness.registry.RefreshAt(testwait.Context(t), tc.sessionID)
			if err != nil {
				t.Fatalf("read %s's interest row from the bucket: %v", tc.sessionID, err)
			}
			if rowBytes, maxPayload := len(mustJSON(t, row)), int(client.Conn.MaxPayload()); (rowBytes > maxPayload) != tc.pastMax {
				t.Fatalf("UNKNOWN: the stored row takes %d bytes against the max payload of %d: the case wants past it %v", rowBytes, maxPayload, tc.pastMax)
			}
			var record []string
			testwait.Eventually(t, "the known-session store to hold "+tc.sessionID+"'s record", func() bool {
				known, ok := rig.known.Get(tc.sessionID)
				record = known.Topics
				return ok && slices.Contains(known.Topics, wide[1])
			})
			if slices.Contains(row.Topics, fourth) {
				t.Errorf("the interest row holds %s", fourth)
			}
			if slices.Contains(record, fourth) {
				t.Errorf("the known-session record holds %s", fourth)
			}
			for _, kept := range wide {
				if !slices.Contains(row.Topics, kept) {
					t.Fatalf("the interest row lacks %s, one of the %d wide topics registered", kept, len(wide))
				}
			}

			assertCounts(t, rig.publish(t, matched, "fourth-"+tc.sessionID), 0, 0)
			assertCounts(t, rig.publish(t, counted, "counted-"+tc.sessionID), 1, 1)
		})
	}
}
