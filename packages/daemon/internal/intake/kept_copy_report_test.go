package intake

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheListenersReportOfAKeptCopyNamesTheDaemonsKeyAndWhatEndedIt(t *testing.T) {
	t.Parallel()
	const (
		subject = "notifications.legion.LEGION.reports"
		key     = "legion-outbox:42:1798800000000000"
	)
	report := func(dedupeKey, source, summary string) []byte {
		t.Helper()
		body, err := json.Marshal(listenerwire.Envelope{EventID: "event-" + dedupeKey, Source: "envoy", SourceEventID: "copy-" + dedupeKey,
			Topic: subject, DedupeKey: dedupeKey, SourceDedupeKey: source, IssuedAt: 1798800000000, PayloadSummary: summary, Payload: "text"})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	for _, tc := range []struct {
		name, subject string
		body          []byte
		want          Fact
	}{
		{"a dead letter", subject, report("envoy.dead-letter.legion-legion-208-implementer.7", key,
			"Envoy dropped your message to role legion-legion-208-implementer: Envoy found no live session that holds the role after its hour ended."),
			KeptCopyEnded{Key: key, Dropped: "Envoy found no live session that holds the role after its hour ended"}},
		{"a dead letter of a summary it cannot read", subject, report("envoy.dead-letter.x.8", key, "something else"),
			KeptCopyEnded{Key: key, Dropped: reportDroppedFallback}},
		{"a receipt", subject, report("envoy.receipt.legion-legion-208-implementer.m1", key, "Session s took your message to role r."),
			KeptCopyEnded{Key: key, Taken: true}},
		{"a report of another sender's key", subject, report("envoy.dead-letter.x.9", "someone-else:1", "Envoy dropped your message to role x: y."), nil},
		{"another project's reports", "notifications.legion.OTHER.reports", report("envoy.dead-letter.x.10", key, "Envoy dropped your message to role x: y."), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			decoded, err := decodeDelivery(tc.subject, nil, tc.body, "LEGION", nil)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if tc.want == nil {
				if decoded.Fact != nil {
					t.Fatalf("decoded %+v, want nothing", decoded.Fact)
				}
				return
			}
			if !reflect.DeepEqual(decoded.Fact, tc.want) || decoded.Source != KeptCopySource || decoded.EventID == "" {
				t.Fatalf("decoded %+v from %s under %s, want %+v under %s", decoded.Fact, decoded.EventID, decoded.Source, tc.want, KeptCopySource)
			}
		})
	}
}
