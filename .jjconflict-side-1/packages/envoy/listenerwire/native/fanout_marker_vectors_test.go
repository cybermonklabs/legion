//go:build natslive

// The fan-out marker vectors of packages/contracts/fixtures/envoy-native/frames.json, which the
// TypeScript twin runs too (src/envoy-native-frames.test.ts). The file sits behind the natslive tag
// because the contracts' checks name the envoy-go natslive run as their proof.

package native_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// fanoutMarkerInput is a vector's builder input, each sequence a decimal string and "" for none, so
// a value no uint64 holds reaches the test, which refuses it as the Go type does.
type fanoutMarkerInput struct {
	Kind            string `json:"kind"`
	MailboxSubject  string `json:"mailbox_subject"`
	MailboxStreamID string `json:"mailbox_stream_id"`
	SourceStreamID  string `json:"source_stream_id"`
	SourceSeq       string `json:"source_seq"`
	RecoveryID      string `json:"recovery_id"`
	GapStreamID     string `json:"gap_stream_id"`
	GapFirstSeq     string `json:"gap_first_seq"`
	FencePartition  string `json:"fence_partition"`
	FenceSeq        string `json:"fence_seq"`
	Nonce           string `json:"nonce"`
}

// fanoutMarker is in as the builder takes it, or an error naming a sequence no uint64 holds.
func (in fanoutMarkerInput) fanoutMarker() (native.FanoutMarker, error) {
	var seqs [4]uint64
	for i, text := range []string{in.SourceSeq, in.GapFirstSeq, in.FencePartition, in.FenceSeq} {
		if text == "" {
			continue
		}
		seq, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			return native.FanoutMarker{}, err
		}
		seqs[i] = seq
	}
	return native.FanoutMarker{
		Kind:            in.Kind,
		MailboxSubject:  in.MailboxSubject,
		MailboxStreamID: in.MailboxStreamID,
		SourceStreamID:  in.SourceStreamID,
		SourceSeq:       seqs[0],
		RecoveryID:      in.RecoveryID,
		GapStreamID:     in.GapStreamID,
		GapFirstSeq:     seqs[1],
		FencePartition:  seqs[2],
		FenceSeq:        seqs[3],
		Nonce:           in.Nonce,
	}, nil
}

// idInputs is in without the inputs a marker's id does not read: its fence, its mailbox stream
// identity and its nonce.
func (in fanoutMarkerInput) idInputs() fanoutMarkerInput {
	in.FencePartition, in.FenceSeq, in.MailboxStreamID, in.Nonce = "", "", "", ""
	return in
}

type fanoutMarkerVectors struct {
	FanoutMarkers []struct {
		Name      string            `json:"name"`
		Input     fanoutMarkerInput `json:"input"`
		ID        string            `json:"id"`
		Headers   [][2]string       `json:"headers"`
		Republish [][2]string       `json:"republish"`
		Frame     json.RawMessage   `json:"frame"`
	} `json:"fanout_markers"`
	FanoutMarkerIDs []struct {
		Name  string            `json:"name"`
		Input fanoutMarkerInput `json:"input"`
		ID    string            `json:"id"`
	} `json:"fanout_marker_ids"`
	FanoutMarkerRefusals []struct {
		Name  string            `json:"name"`
		Input fanoutMarkerInput `json:"input"`
	} `json:"fanout_marker_refusals"`
	FanoutMarkerFrameRefusals []struct {
		Name    string        `json:"name"`
		Marker  string        `json:"marker"`
		Headers [][2]string   `json:"headers"`
		Refused *frameRefusal `json:"refused"`
	} `json:"fanout_marker_frame_refusals"`
}

// withoutSourceLines is pairs without Envoy-Source-Stream-Id and Envoy-Source-Seq.
func withoutSourceLines(pairs [][2]string) [][2]string {
	return slices.DeleteFunc(slices.Clone(pairs), func(pair [2]string) bool {
		return pair[0] == native.HeaderSourceStreamID || pair[0] == native.HeaderSourceSeq
	})
}

// TestFanoutMarkerHeaderVectors runs the committed fan-out marker vectors. Each marker of every
// kind fan-out writes is built byte for byte: its block opens with the lines BuildFanoutCopyHeader
// opens a copy with (Nats-TTL 72h, Nats-Msg-Id envoy-fanout: and the marker's id, the mailbox
// fence pair), keeps CopyHeaderMaxBytes(1), and with the vector's republish lines decodes as the
// marker of its kind, a registration marker naming its registration record. Each id is the
// vector's, and two markers share an id exactly when they differ only in fence, mailbox stream
// identity and nonce. Each refused input is refused, and a marker's frame without a registration
// marker's source, or with a source on a rebuild_complete marker, is refused for that source alone.
func TestFanoutMarkerHeaderVectors(t *testing.T) {
	t.Parallel()
	var vectors fanoutMarkerVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "fan-out markers", len(vectors.FanoutMarkers), 6)
	atLeast(t, "fan-out marker ids", len(vectors.FanoutMarkerIDs), 29)
	atLeast(t, "fan-out marker refusals", len(vectors.FanoutMarkerRefusals), 25)
	atLeast(t, "fan-out marker frame refusals", len(vectors.FanoutMarkerFrameRefusals), 3)

	kinds := map[string]bool{}
	received := map[string][][2]string{}
	for _, vector := range vectors.FanoutMarkers {
		t.Run("marker: "+vector.Name, func(t *testing.T) {
			marker, err := vector.Input.fanoutMarker()
			if err != nil {
				t.Fatalf("the vector's input: %v", err)
			}
			headers, err := native.BuildFanoutMarkerHeader(marker)
			if err != nil {
				t.Fatalf("BuildFanoutMarkerHeader: %v", err)
			}
			if got := pairsOf(headers); !slices.Equal(got, vector.Headers) {
				t.Fatalf("headers = %q,\nwant %q", got, vector.Headers)
			}
			id, err := native.FanoutMarkerID(marker)
			if err != nil || id != vector.ID {
				t.Fatalf("FanoutMarkerID = %s (%v), want %s", id, err, vector.ID)
			}
			msgID := native.FanoutMsgIDPrefix + id
			if marker.Nonce != "" {
				msgID += ":" + marker.Nonce
			}
			writer := [][2]string{
				{native.HeaderNatsTTL, native.FanoutCopyTTL},
				{native.HeaderNatsMsgID, msgID},
				{native.HeaderNatsExpectedLastSubjectSequence, native.FormatSequence(marker.FenceSeq)},
				{native.HeaderNatsExpectedLastSubjectSequenceSubject, native.MailboxFenceSubject(marker.FencePartition)},
			}
			if got := pairsOf(headers); len(got) < len(writer) || !slices.Equal(got[:len(writer)], writer) {
				t.Fatalf("the block opens with %q, want the writer lines %q", got, writer)
			}
			if size := encodedSize(t, headers); !native.CopyHeaderFits(size, 1) {
				t.Fatalf("the block is %d bytes, past the copy header bound of a context cap of 1", size)
			}

			frameHeaders := append(slices.Clone(vector.Headers), vector.Republish...)
			frame, err := native.DecodeFrame(headersOf(frameHeaders).Map())
			if err != nil {
				t.Fatalf("DecodeFrame(the block and its republish lines): %v", err)
			}
			if got, want := frameJSON(t, frame), compactJSON(t, vector.Frame); !bytes.Equal(got, want) {
				t.Fatalf("frame = %s,\nwant %s", got, want)
			}
			item := frame.Item
			switch marker.Kind {
			case native.MarkerRegistration:
				want := native.MarkerSource{StreamID: marker.SourceStreamID, Seq: marker.SourceSeq}
				if item.Type != native.ItemTypeMarker || item.Marker != native.MarkerRegistration || item.MarkerSource == nil || *item.MarkerSource != want {
					t.Fatalf("the registration marker decodes to %+v, want a registration marker of %+v", item, want)
				}
			case native.MarkerRebuildComplete:
				if item.Type != native.ItemTypeMarker || item.Marker != native.MarkerRebuildComplete || item.MarkerSource != nil {
					t.Fatalf("the rebuild_complete marker decodes to %+v, want one naming no source", item)
				}
			default:
				if item.Type != native.ItemTypeGap || item.Gap == nil || item.Gap.Kind != marker.Kind || item.Gap.Digest != "" {
					t.Fatalf("the %s marker decodes to %+v, want a gap of that kind", marker.Kind, item)
				}
			}
			kinds[marker.Kind] = true
			received[vector.Name] = frameHeaders
		})
	}
	for _, kind := range []string{native.MarkerRegistration, native.MarkerRebuildComplete, native.GapKindRetention, native.GapKindStreamReplaced, native.GapKindRepositoryWithheld} {
		if !kinds[kind] {
			t.Errorf("no fan-out marker vector of kind %s was built", kind)
		}
	}

	idsOf := map[fanoutMarkerInput]string{}
	for _, vector := range vectors.FanoutMarkerIDs {
		t.Run("id: "+vector.Name, func(t *testing.T) {
			marker, err := vector.Input.fanoutMarker()
			if err != nil {
				t.Fatalf("the vector's input: %v", err)
			}
			id, err := native.FanoutMarkerID(marker)
			if err != nil || id != vector.ID {
				t.Fatalf("FanoutMarkerID = %s (%v), want %s", id, err, vector.ID)
			}
			headers, err := native.BuildFanoutMarkerHeader(marker)
			if err != nil {
				t.Fatalf("BuildFanoutMarkerHeader: %v", err)
			}
			msgID := native.FanoutMsgIDPrefix + id
			if marker.Nonce != "" {
				msgID += ":" + marker.Nonce
			}
			if got := headers.Map()[native.HeaderNatsMsgID]; len(got) != 1 || got[0] != msgID {
				t.Fatalf("Nats-Msg-Id = %q, want %q", got, msgID)
			}
		})
		key := vector.Input.idInputs()
		if id, seen := idsOf[key]; seen && id != vector.ID {
			t.Errorf("%s: id %s, while another marker of the same kind's inputs and mailbox has %s", vector.Name, vector.ID, id)
		}
		idsOf[key] = vector.ID
	}
	owners := map[string]fanoutMarkerInput{}
	for key, id := range idsOf {
		if other, taken := owners[id]; taken {
			t.Errorf("id %s belongs to the inputs %+v and %+v", id, other, key)
		}
		owners[id] = key
	}

	for _, vector := range vectors.FanoutMarkerRefusals {
		t.Run("refused: "+vector.Name, func(t *testing.T) {
			marker, err := vector.Input.fanoutMarker()
			if err != nil {
				return
			}
			if headers, err := native.BuildFanoutMarkerHeader(marker); err == nil {
				t.Fatalf("BuildFanoutMarkerHeader = %q, want a refusal", pairsOf(headers))
			}
		})
	}

	for _, vector := range vectors.FanoutMarkerFrameRefusals {
		t.Run("frame refused: "+vector.Name, func(t *testing.T) {
			_, err := native.DecodeFrame(headersOf(vector.Headers).Map())
			checkRefusal(t, err, vector.Refused)
			base, ok := received[vector.Marker]
			if !ok {
				t.Fatalf("no fan-out marker vector %q decoded", vector.Marker)
			}
			if got, want := withoutSourceLines(vector.Headers), withoutSourceLines(base); !slices.Equal(got, want) {
				t.Fatalf("the refused frame differs from %q's in more than its source lines:\n%q\nwant\n%q", vector.Marker, got, want)
			}
		})
	}
}
