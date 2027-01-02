package contracts

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"testing"
)

func TestDispatchControllerFeedManifest(t *testing.T) {
	t.Parallel()
	full := Envelope{
		EventID: "dispatch-41", Source: "dispatch", SourceEventID: "41",
		Topic: "notifications.role.legion-tt-controller", DedupeKey: "envoy.role.forward.dispatch-41",
		PayloadSummary: "TT controller feed", TraceID: "dispatch-41",
		Payload: `{"id":41,"type":"controller.feed","project":"TT","actor":{"kind":"system","id":"controller-feed"},"notify":true,"quiet":false,"payload":{"project":"TT","changes":[{"kind":"created"},{"kind":"membership"}],"text":"界\nx"}}`,
	}
	want := full
	want.Payload = fmt.Sprintf(`{"actor":{"kind":"system","id":"controller-feed"},"id":41,"notify":true,"payload":{"project":"TT","parts":{"changes":2,"text_bytes":5,"source_sha256":"%x"}},"project":"TT","quiet":true,"type":"controller.feed"}`, sha256.Sum256([]byte(full.Payload)))
	got, feed, err := DispatchControllerFeedManifest(full)
	if err != nil || !feed || !reflect.DeepEqual(got, want) {
		t.Fatalf("manifest = %+v, feed = %t, error = %v, want %+v", got, feed, err, want)
	}
	mismatched := full
	mismatched.SourceEventID = "42"
	if _, feed, err := DispatchControllerFeedManifest(mismatched); !feed || err == nil {
		t.Fatalf("controller feed with a mismatched source event id: feed = %t, error = %v", feed, err)
	}
	if _, feed, err := DispatchControllerFeedManifest(want); !feed || err == nil {
		t.Fatalf("controller feed that already carries a reference: feed = %t, error = %v", feed, err)
	}
	ordinary := full
	ordinary.Payload = `{"id":41,"type":"message.created","project":"TT"}`
	if got, feed, err := DispatchControllerFeedManifest(ordinary); feed || err != nil || !reflect.DeepEqual(got, ordinary) {
		t.Fatalf("ordinary Dispatch event = %+v, feed = %t, error = %v", got, feed, err)
	}
}
