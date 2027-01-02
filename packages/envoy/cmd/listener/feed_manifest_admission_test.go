package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const admissionFeedRole = "legion-tt-controller"

const admissionFeedPayload = `{"id":41,"issue_key":null,"artifact_id":null,"project":"TT","seq":1,"type":"controller.feed","actor":{"kind":"system","id":%q},"notify":true,"created_at":"2026-01-01T00:00:00Z","quiet":false,"payload":{"project":"TT","write":{"event_type":"issue.created","event_id":40,"actor":{"kind":"user","id":"alice"}},"changes":[{"kind":"created","issue":"TT-1","title":"Test issue"},{"kind":"membership","issue":"TT-1","priority":"board"}],"text":%q}}`

func admissionFeed(actor, text string) contracts.Envelope {
	return contracts.Envelope{
		EventID: "dispatch-41", Source: "dispatch", SourceEventID: "41",
		Topic: contracts.RoleTopicPrefix + admissionFeedRole, DedupeKey: contracts.RoleForwardDedupePrefix + "dispatch-41",
		IssuedAt: 1767225600000, TraceID: "dispatch-41", PayloadSummary: "TT controller feed: Created TT-1",
		Payload: fmt.Sprintf(admissionFeedPayload, actor, text),
	}
}

// TestKeyedAdmissionTakesAControllerFeedWhoseManifestFits measures a Dispatch controller feed at keyed
// admission in the form its kept lane stores: a feed too large for the lane is admitted when its
// manifest fits, and the lane then stores that manifest. A feed with no valid manifest, and a copy of
// another source at the same size, are still refused as too large.
func TestKeyedAdmissionTakesAControllerFeedWhoseManifestFits(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "max_payload: 8192\n", []string{"-js"}, true)
	reader := setupPublishTestClientOn(t, uri)
	harness := newListenerDeliveryHarnessOn(t, reader)
	writer := keyedReaderWriter(t, uri)
	if !writer.UsesKeyedMessageIDs() {
		t.Fatal("the writer does not use keyed message ids")
	}
	cfg := harness.config
	cfg.keepPublish = writer.PublishStoredAckKeptFor
	text := strings.Repeat("m", int(writer.PayloadLimit()))
	feed := admissionFeed("controller-feed", text)
	if _, isFeed, err := contracts.DispatchControllerFeedManifest(feed); !isFeed || err != nil {
		t.Fatalf("the fixture is no controller feed with a manifest: %t, %v", isFeed, err)
	}
	other := feed
	other.Source = "agent"
	for _, row := range []struct {
		name     string
		item     contracts.Envelope
		admitted bool
	}{
		{name: "a controller feed whose manifest fits", item: feed, admitted: true},
		{name: "a controller feed with no valid manifest", item: admissionFeed("someone", text)},
		{name: "a copy of another source", item: other},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, check := range []struct {
				name string
				err  error
			}{
				{name: "a role copy", err: roleCopyAdmissionTooLarge(writer, admissionFeedRole, row.item, bus.Keep{})},
				{name: "a send to the role", err: keptRoleAdmissionTooLarge(writer, admissionFeedRole, row.item, bus.ForwardKeep(row.item.Topic, bus.Keep{}))},
			} {
				if row.admitted && check.err != nil {
					t.Errorf("keyed admission of %s refused it: %v", check.name, check.err)
				}
				if !row.admitted && !errors.Is(check.err, bus.ErrTooLarge) {
					t.Errorf("keyed admission of %s answered %v, want it refused as too large", check.name, check.err)
				}
			}
			if !row.admitted {
				return
			}
			if _, err := keepTakenRoleFrame(testwait.Context(t), cfg, originCopyTakeover, admissionFeedRole, row.item, 7, bus.Keep{}); err != nil {
				t.Fatalf("the kept lane refused the admitted feed: %v", err)
			}
			kept := storedEnvelopes(t, reader, bus.KeptRoleSubject(admissionFeedRole))
			if len(kept) != 1 || kept[0].item.EventID != row.item.EventID {
				t.Fatalf("the kept lane holds %d copies, want the feed's one", len(kept))
			}
			var manifest struct {
				Quiet   bool `json:"quiet"`
				Payload struct {
					Parts struct {
						TextBytes    int    `json:"text_bytes"`
						SourceSHA256 string `json:"source_sha256"`
					} `json:"parts"`
				} `json:"payload"`
			}
			if err := json.Unmarshal([]byte(kept[0].item.Payload), &manifest); err != nil || !manifest.Quiet ||
				manifest.Payload.Parts.TextBytes != len(text) || manifest.Payload.Parts.SourceSHA256 != contracts.ControllerFeedPayloadDigest(row.item.Payload) {
				t.Fatalf("the kept lane holds %.512s (%v), want the feed's manifest", kept[0].item.Payload, err)
			}
		})
	}
}
