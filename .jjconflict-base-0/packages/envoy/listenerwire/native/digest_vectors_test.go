//go:build natslive

package native_test

import (
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// publicationIDVector is a vector's publication id: a message id's text, or a stream position's
// identity and sequence with the text they make.
type publicationIDVector struct {
	Kind           string `json:"kind"`
	Text           string `json:"text"`
	SourceStreamID string `json:"source_stream_id"`
	SourceSeq      string `json:"source_seq"`
}

// publicationID is v as the digest takes it, the position form built from its identity and
// sequence and held to its committed text.
func (v publicationIDVector) publicationID(t *testing.T) native.PublicationID {
	t.Helper()
	switch v.Kind {
	case "msg_id":
		return native.MsgIDPublicationID(v.Text)
	case "position":
		seq, err := strconv.ParseUint(v.SourceSeq, 10, 64)
		if err != nil {
			t.Fatalf("source_seq %q: %v", v.SourceSeq, err)
		}
		id := native.PositionPublicationID(v.SourceStreamID, seq)
		if id.Text != v.Text {
			t.Fatalf("the position of %s at %d reads %q, want %q", v.SourceStreamID, seq, id.Text, v.Text)
		}
		return id
	}
	t.Fatalf("no publication id kind %q", v.Kind)
	return native.PublicationID{}
}

// asWritten is v's kind and text as a copy header's input names them.
func (v publicationIDVector) asWritten(t *testing.T) native.PublicationID {
	t.Helper()
	kinds := map[string]native.PublicationIDKind{"msg_id": native.PublicationIDKindMsgID, "position": native.PublicationIDKindPosition}
	kind, ok := kinds[v.Kind]
	if !ok {
		t.Fatalf("no publication id kind %q", v.Kind)
	}
	return native.PublicationID{Kind: kind, Text: v.Text}
}

type digestVectors struct {
	PublicationDigests []struct {
		Name               string              `json:"name"`
		Sender             string              `json:"sender"`
		PublicationID      publicationIDVector `json:"publication_id"`
		DestinationSubject string              `json:"destination_subject"`
		Digest             string              `json:"digest"`
	} `json:"publication_digests"`
	EqualConcatenations      [][]string `json:"equal_concatenations"`
	KindPairs                [][]string `json:"kind_pairs"`
	PublicationDigestHeaders []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		OK    bool   `json:"ok"`
	} `json:"publication_digest_headers"`
	CopyIDs []struct {
		Name           string `json:"name"`
		Digest         string `json:"digest"`
		MailboxSubject string `json:"mailbox_subject"`
		CopyID         string `json:"copy_id"`
	} `json:"copy_ids"`
	CopyHeaders []struct {
		Name    string          `json:"name"`
		Writer  string          `json:"writer"`
		AtBound bool            `json:"at_bound"`
		Input   copyHeaderInput `json:"input"`
		Headers [][2]string     `json:"headers"`
		Bytes   int             `json:"bytes"`
	} `json:"copy_headers"`
	SessionContextsValues []struct {
		Name       string   `json:"name"`
		Contexts   []string `json:"contexts"`
		ContextCap int      `json:"context_cap"`
		Value      string   `json:"value"`
		Refused    bool     `json:"refused"`
	} `json:"session_contexts_values"`
	SessionContextsHeaders []struct {
		Name       string   `json:"name"`
		Value      string   `json:"value"`
		ContextCap int      `json:"context_cap"`
		Contexts   []string `json:"contexts"`
		Refused    bool     `json:"refused"`
	} `json:"session_contexts_headers"`
}

type copyHeaderInput struct {
	SourceSubject   string              `json:"source_subject"`
	SourceStreamID  string              `json:"source_stream_id"`
	SourceSeq       uint64              `json:"source_seq,string"`
	SourceHeaders   [][2]string         `json:"source_headers"`
	OriginSubject   string              `json:"origin_subject"`
	Sender          string              `json:"sender"`
	PublicationID   publicationIDVector `json:"publication_id"`
	OriginProject   string              `json:"origin_project"`
	MailboxSubject  string              `json:"mailbox_subject"`
	MailboxStreamID string              `json:"mailbox_stream_id"`
	SessionContexts []string            `json:"session_contexts"`
	ContextCap      int                 `json:"context_cap"`
	FencePartition  uint64              `json:"fence_partition,string"`
	FenceSeq        uint64              `json:"fence_seq,string"`
	Nonce           string              `json:"nonce"`
	Predecessor     uint64              `json:"predecessor,string"`
}

// TestPublicationDigestVectors runs the committed publication digest vectors (empty fields,
// multi-byte UTF-8, a sender ending with the start of the publication id, subjects at the longest
// admitted subject, publication ids of both kinds), the tuples whose plain concatenations are
// equal, which the length prefixes keep apart, the message id and position of one text, which the
// kind byte keeps apart, the Envoy-Publication-Digest header's decode and the copy ids.
func TestPublicationDigestVectors(t *testing.T) {
	var vectors digestVectors
	readVectors(t, "digest", &vectors)
	atLeast(t, "publication digests", len(vectors.PublicationDigests), 14)
	atLeast(t, "equal concatenations", len(vectors.EqualConcatenations), 2)
	atLeast(t, "kind pairs", len(vectors.KindPairs), 1)
	atLeast(t, "publication digest headers", len(vectors.PublicationDigestHeaders), 8)
	atLeast(t, "copy ids", len(vectors.CopyIDs), 4)
	digests := map[string]native.PublicationDigest{}
	kinds := map[string]publicationIDVector{}
	for _, vector := range vectors.PublicationDigests {
		t.Run(vector.Name, func(t *testing.T) {
			digest, err := native.ComputePublicationDigest(vector.Sender, vector.PublicationID.publicationID(t), vector.DestinationSubject)
			if err != nil {
				t.Fatalf("ComputePublicationDigest: %v", err)
			}
			if got := digest.String(); got != vector.Digest {
				t.Fatalf("digest = %s, want %s", got, vector.Digest)
			}
			digests[vector.Name] = digest
			kinds[vector.Name] = vector.PublicationID
		})
	}
	distinct := func(group []string, why string) {
		seen := map[native.PublicationDigest]string{}
		for _, name := range group {
			digest, ok := digests[name]
			if !ok {
				t.Fatalf("no digest vector %q", name)
			}
			if other, taken := seen[digest]; taken {
				t.Errorf("%q and %q share digest %s: %s", other, name, digest, why)
			}
			seen[digest] = name
		}
	}
	for _, group := range vectors.EqualConcatenations {
		distinct(group, "they concatenate to one string, and the length prefixes must keep them apart")
	}
	for _, pair := range vectors.KindPairs {
		if len(pair) != 2 || kinds[pair[0]].Kind == kinds[pair[1]].Kind || kinds[pair[0]].Text != kinds[pair[1]].Text {
			t.Fatalf("kind pair %q is not one text under the two kinds", pair)
		}
		distinct(pair, "a message id and a position of one text, which the kind byte must keep apart")
	}
	if _, err := native.ComputePublicationDigest("", native.PublicationID{Kind: 3}, ""); err == nil {
		t.Error("a publication id of no kind has a digest")
	}
	for _, vector := range vectors.PublicationDigestHeaders {
		t.Run("header: "+vector.Name, func(t *testing.T) {
			digest, err := native.ParsePublicationDigest(vector.Value)
			if (err == nil) != vector.OK {
				t.Fatalf("ParsePublicationDigest(%q) error = %v, want taken %v", vector.Value, err, vector.OK)
			}
			if vector.OK && digest.String() != vector.Value {
				t.Fatalf("ParsePublicationDigest(%q) = %s", vector.Value, digest)
			}
		})
	}
	if _, err := native.ComputePublicationDigest("\xff", native.MsgIDPublicationID(""), ""); err == nil {
		t.Error("a sender that is not UTF-8 has a digest, which TypeScript cannot compute")
	}
	for _, vector := range vectors.CopyIDs {
		t.Run("copy id: "+vector.Name, func(t *testing.T) {
			digest, err := native.ParsePublicationDigest(vector.Digest)
			if err != nil {
				t.Fatal(err)
			}
			id, err := native.CopyID(digest, vector.MailboxSubject)
			if err != nil {
				t.Fatalf("CopyID: %v", err)
			}
			if id != vector.CopyID {
				t.Fatalf("copy id = %s, want %s", id, vector.CopyID)
			}
		})
	}
}

// TestSessionContextsHeaderVectors runs the committed Envoy-Session-Contexts vectors: the builder
// writes one id, several ids in bytewise order and the cap's number of ids, and refuses no id, more
// than the cap, a repeated id, an id of another alphabet or length and a cap out of range; the
// decoder reads back what the builder writes and refuses an empty value, an id of another length or
// alphabet, a repeated id, ids out of order and more ids than the cap.
func TestSessionContextsHeaderVectors(t *testing.T) {
	var vectors digestVectors
	readVectors(t, "digest", &vectors)
	atLeast(t, "session contexts values", len(vectors.SessionContextsValues), 10)
	atLeast(t, "session contexts headers", len(vectors.SessionContextsHeaders), 14)
	for _, vector := range vectors.SessionContextsValues {
		t.Run("value: "+vector.Name, func(t *testing.T) {
			value, err := native.SessionContextsHeaderValue(vector.Contexts, vector.ContextCap)
			switch {
			case vector.Refused && err == nil:
				t.Fatalf("SessionContextsHeaderValue = %q, want a refusal", value)
			case !vector.Refused && (err != nil || value != vector.Value):
				t.Fatalf("SessionContextsHeaderValue = %q, %v; want %q", value, err, vector.Value)
			}
		})
	}
	for _, vector := range vectors.SessionContextsHeaders {
		t.Run("header: "+vector.Name, func(t *testing.T) {
			contexts, err := native.ParseSessionContextsHeader(vector.Value, vector.ContextCap)
			if vector.Refused {
				if err == nil {
					t.Fatalf("ParseSessionContextsHeader(%q, %d) = %q, want a refusal", vector.Value, vector.ContextCap, contexts)
				}
				return
			}
			if err != nil || !slices.Equal(contexts, vector.Contexts) {
				t.Fatalf("ParseSessionContextsHeader(%q, %d) = %q, %v; want %q", vector.Value, vector.ContextCap, contexts, err, vector.Contexts)
			}
			if again, err := native.SessionContextsHeaderValue(contexts, vector.ContextCap); err != nil || again != vector.Value {
				t.Fatalf("the ids read write back as %q, %v; want %q", again, err, vector.Value)
			}
		})
	}
}
