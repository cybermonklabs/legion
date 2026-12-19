package bus

import (
	"encoding/json"
	"flag"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/releaserecordtest"
	"github.com/sjawhar/envoy/listenerwire"
)

var updateReleaseRecords = flag.Bool("update", false, "rewrite testdata/release-records/head/kept-copy-expiry.json from what the head writes")

// expiryNoticeRecord is the record name of an expiry notice as ENVOY_NOTIFICATIONS stores it on
// KeptExpiredSubject, and expiryNoticeCases the cases each build writes of it: the notice of an
// outbox copy, of a copy of Dispatch's delivery of a post whose forward no walk confirmed, of a
// copy kept for a time Dispatch chose, and an outbox copy's notice that carries a field of a later
// release.
const expiryNoticeRecord = "kept-copy-expiry"

var expiryNoticeCases = []string{"outbox-copy", "dispatch-delivery", "dispatch-kept", "unknown-field"}

// streamConfigRecord is the record name of the configuration a release creates ENVOY_NOTIFICATIONS
// with, its generation and identity in its metadata; a release writes the one case
// "created". Dispatch's two-build test holds the other direction
// (cmd/dispatch/twobuild_messages_test.go).
const streamConfigRecord = "stream-config"

// readExpiryNotice is how Dispatch's outbox takes a notice (recordKeptExpiry): decoded, and judged
// by its kind (KeptCopyExpiry.CopyKind).
func readExpiryNotice(_ string, data []byte) (any, map[string]any, error) {
	var notice KeptCopyExpiry
	if err := json.Unmarshal(data, &notice); err != nil {
		return nil, nil, err
	}
	return notice, map[string]any{"copy_kind": notice.CopyKind()}, nil
}

// headExpiryNotices are the head's notices, every field set in the one each case names.
func headExpiryNotices(t *testing.T) []releaserecordtest.HeadCase {
	t.Helper()
	post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: "3f6a1c2e-8b7d-4e5f-9a0b-1c2d3e4f5a6b"}
	outbox := KeptCopyExpiry{
		EventID:       "evt-head-outbox",
		SourceEventID: "4242",
		Role:          "lead-reviewer",
		Attempt:       1,
		DedupeKey:     "dispatch-4242",
		Sequence:      17,
		KeptAt:        1796845400000,
		DroppedAt:     1796845700000,
	}
	values := []KeptCopyExpiry{
		outbox,
		{
			EventID:            "evt-head-delivery",
			SourceEventID:      DispatchPostEventID(post),
			Role:               "lead-reviewer",
			Attempt:            3,
			DedupeKey:          PublishDedupePrefix + post.ID,
			Sequence:           18,
			KeptAt:             1796845400000,
			DroppedAt:          1796845700000,
			ForwardUnconfirmed: true,
		},
		{
			EventID:       "evt-head-kept",
			SourceEventID: "src-head-kept",
			Role:          "lead-reviewer",
			Attempt:       1,
			DedupeKey:     "dispatch-send-head",
			Sequence:      19,
			KeptAt:        1796845400000,
			DroppedAt:     1796845700000,
			KeepFor:       "2h0m0s",
		},
		outbox,
	}
	cases := make([]releaserecordtest.HeadCase, 0, len(values))
	for i, value := range values {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the head's %s: %v", expiryNoticeCases[i], err)
		}
		if expiryNoticeCases[i] == "unknown-field" {
			if data, err = releaserecordtest.WithUnknownField(data); err != nil {
				t.Fatal(err)
			}
		}
		cases = append(cases, releaserecordtest.HeadCase{Name: expiryNoticeCases[i], Key: KeptExpiredSubject(value.Role), Bytes: data, Value: value})
	}
	return cases
}

// The head's outbox reads each expiry notice a deployed release's listener wrote, field by field as
// the release encoded it, judges it the kind the release judges it, and takes a field it does not
// know. Each release's cases set every field its notice type declares.
func TestTheHeadReadsTheDeployedReleasesExpiryNotice(t *testing.T) {
	t.Parallel()
	for _, tag := range releaserecordtest.Tags(t) {
		releaserecordtest.RequireFieldCoverage(t, tag, expiryNoticeRecord)
		releaserecordtest.RequireHeadReads(t, tag, expiryNoticeRecord, expiryNoticeCases, readExpiryNotice)
	}
}

// Each deployed release's outbox read the head's expiry notices, as they are written now, field by
// field, judged each the kind the head judges it, and took a field it does not know. The head's
// cases set every field its notice type declares.
func TestTheDeployedReleaseReadsTheHeadsExpiryNotice(t *testing.T) {
	t.Parallel()
	cases := headExpiryNotices(t)
	releaserecordtest.RequireHead(t, expiryNoticeRecord, "go test ./internal/bus -run '^TestTheDeployedReleaseReadsTheHeadsExpiryNotice$' -update", cases, readExpiryNotice, *updateReleaseRecords)
	releaserecordtest.RequireFieldCoverage(t, releaserecordtest.HeadDir, expiryNoticeRecord)
	for _, tag := range releaserecordtest.Tags(t) {
		releaserecordtest.RequireReleaseReads(t, tag, expiryNoticeRecord, cases, readExpiryNotice)
	}
}

// readStreamConfig is how the head takes a deployed stream's configuration: decoded as STREAM.INFO
// answers it, with the generation and the identity its metadata holds under the head's keys.
func readStreamConfig(_ string, data []byte) (any, map[string]any, error) {
	var config nats.StreamConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, nil, err
	}
	return config, map[string]any{
		"generation": MetadataGeneration(config.Metadata, streamGenerationKey),
		"stream_id":  config.Metadata[StreamIDMetadataKey],
	}, nil
}

// The head reads the configuration each deployed release creates the stream with: the generation
// and identity under the keys the release wrote them, the settings the release ships equal to the
// pinned row of the generation it stamps (streamGenerations), and a start of the head on that
// stream keeps its identity and leaves it a generation the head compiles or the release's newer
// one, as the head's own stamp or untouched.
func TestTheHeadReadsTheDeployedReleasesStreamMetadata(t *testing.T) {
	t.Parallel()
	for _, tag := range releaserecordtest.Tags(t) {
		written := releaserecordtest.ReadWritten(t, tag, streamConfigRecord)
		releaserecordtest.RequireCaseNames(t, tag+"'s "+streamConfigRecord, written.Cases, []string{"created"})
		for _, c := range written.Cases {
			t.Run(tag+"/"+c.Name, func(t *testing.T) {
				releaserecordtest.RequireHeadReadsCase(t, c, readStreamConfig)
				var deployed nats.StreamConfig
				if err := json.Unmarshal([]byte(c.Bytes), &deployed); err != nil {
					t.Fatal(err)
				}
				generation := MetadataGeneration(deployed.Metadata, streamGenerationKey)
				row, ok := streamGenerations[generation]
				if !ok {
					t.Fatalf("%s stamps generation %d, which has no pinned row", tag, generation)
				}
				if deployed.MaxAge != row.maxAge || deployed.Duplicates != row.duplicates || !slices.Equal(deployed.Subjects, row.subjects) {
					t.Errorf("%s ships generation %d as MaxAge=%s Duplicates=%s Subjects=%v, but its pinned row is MaxAge=%s Duplicates=%s Subjects=%v",
						tag, generation, deployed.MaxAge, deployed.Duplicates, deployed.Subjects, row.maxAge, row.duplicates, row.subjects)
				}
				id := deployed.Metadata[StreamIDMetadataKey]
				if id == "" {
					t.Fatalf("%s creates the stream with no %s", tag, StreamIDMetadataKey)
				}

				js := &streamInfoJetStream{config: deployed}
				own := *streamCfg
				own.Replicas, own.MaxBytes = deployed.Replicas, deployed.MaxBytes
				if _, err := ensureStreamWithConfig(t.Context(), slog.New(slog.DiscardHandler), js, &own, capsAnUnsetStream, atStart); err != nil {
					t.Fatalf("a start of the head on %s's stream: %v", tag, err)
				}
				if got := js.config.Metadata[StreamIDMetadataKey]; got != id {
					t.Errorf("a start of the head on %s's stream left its identity %q, want %q", tag, got, id)
				}
				if generation > streamConfigGeneration {
					if !reflect.DeepEqual(js.config, deployed) {
						t.Errorf("a start of the head changed the stream of %s's newer generation %d: %+v, want %+v", tag, generation, js.config, deployed)
					}
					return
				}
				want := maps.Clone(deployed.Metadata)
				want[streamGenerationKey] = strconv.Itoa(streamConfigGeneration)
				if !maps.Equal(js.config.Metadata, want) {
					t.Errorf("a start of the head left %s's stream the metadata %v, want %v", tag, js.config.Metadata, want)
				}
			})
		}
	}
}
