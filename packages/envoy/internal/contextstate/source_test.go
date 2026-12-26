package contextstate_test

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// sourceVectors is testdata/source_origin.json, which fan-out's tests read too: the name of the
// bucket's stream, names with the hash nats-server's getHash gives each, and Nats-Stream-Source
// values, each with the external API prefix of the source its reader is configured with, and the
// origin that reader takes from it, or refused.
type sourceVectors struct {
	Stream string       `json:"stream"`
	Hashes []sourceHash `json:"hashes"`
	Cases  []sourceCase `json:"cases"`
}

type sourceHash struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

type sourceCase struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	APIPrefix string `json:"api_prefix"`
	Origin    *struct {
		Revision     uint64 `json:"revision"`
		ConsumerHash string `json:"consumer_hash"`
	} `json:"origin"`
	Refused bool `json:"refused"`
}

func readSourceVectors(t *testing.T) sourceVectors {
	t.Helper()
	data, err := os.ReadFile("testdata/source_origin.json")
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var vectors sourceVectors
	if err := decoder.Decode(&vectors); err != nil {
		t.Fatalf("decode testdata/source_origin.json: %v", err)
	}
	if vectors.Stream == "" || len(vectors.Hashes) == 0 || len(vectors.Cases) == 0 {
		t.Fatalf("testdata/source_origin.json names stream %q, %d hashes and %d cases; want a stream and some of each", vectors.Stream, len(vectors.Hashes), len(vectors.Cases))
	}
	for _, row := range vectors.Cases {
		if (row.Origin == nil) != row.Refused {
			t.Fatalf("the case %q names an origin %v and refused %v; want exactly one", row.Name, row.Origin, row.Refused)
		}
	}
	return vectors
}

// sourceCaseNamed is the case of vectors named name.
func sourceCaseNamed(t *testing.T, vectors sourceVectors, name string) sourceCase {
	t.Helper()
	for _, row := range vectors.Cases {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("testdata/source_origin.json holds no case %q", name)
	return sourceCase{}
}

// A reader takes a Nats-Stream-Source value of the bucket's stream in its direct form, and in its
// cross-account form only under the hash of the external API prefix its source is configured
// with, and reads the revision and the consumer's hash from it; every other value it refuses.
func TestReadSourceOrigin(t *testing.T) {
	vectors := readSourceVectors(t)
	for _, h := range vectors.Hashes {
		if got := contextstate.SourceHash(h.Name); got != h.Hash {
			t.Errorf("SourceHash(%q) = %q, want getHash's %q", h.Name, got, h.Hash)
		}
	}
	for _, row := range vectors.Cases {
		t.Run(row.Name, func(t *testing.T) {
			got, ok := contextstate.ReadSourceOrigin(row.Value, vectors.Stream, row.APIPrefix)
			if row.Refused {
				if ok {
					t.Errorf("ReadSourceOrigin(%q, %q, %q) = %+v, want it refused", row.Value, vectors.Stream, row.APIPrefix, got)
				}
				return
			}
			want := contextstate.SourceOrigin{Revision: row.Origin.Revision, ConsumerHash: row.Origin.ConsumerHash}
			if !ok || got != want {
				t.Errorf("ReadSourceOrigin(%q, %q, %q) = %+v, %v; want %+v", row.Value, vectors.Stream, row.APIPrefix, got, ok, want)
			}
		})
	}
}

// The longest header block the bucket's source stores in ENVOY_NOTIFICATIONS, in its cross-account
// form with each field at its longest, fits the 4,608 bytes the least source limit keeps beside the
// largest head: a context record's own header block, the source's header line with the stream's
// name, the external API prefix's hash and the consumer's hash, a 20-digit revision, the source's
// two filters and two transforms, the longest head key subject as the origin subject and the
// bucket's identity hash. The header a write is charged at is never shorter than that value.
func TestTheLongestCrossAccountSourceHeaderFitsItsBlock(t *testing.T) {
	// ownHeaderBlockMax is R7's bound on the header block of a context record as the bucket stores
	// it, its framing included, beside which the source adds its one header line.
	const ownHeaderBlockMax = 256
	sourcedHeaderBlockMax := native.NotificationsSourceLimitMinBytes - listenerwire.CatchupContextHeadMaxBytes
	key, err := native.ContextHeadKeySubject(strings.Repeat("s", native.NativeSessionIDMaxBytes), strings.Repeat("f", 64))
	if err != nil {
		t.Fatal(err)
	}
	revision := strconv.FormatUint(math.MaxUint64, 10)
	filters := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*\f" + native.ContextSyncKeySubject
	destinations := native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}\f" + native.ContextSyncSubject
	first := "KV_" + native.ContextRecordsBucket + ":" + contextstate.SourceHash("JS.store.API") + ":C=" + contextstate.SourceHash("envoy_context_heads_18446744073709551615")
	identity := contextstate.SourceHash("2026-12-20T07:40:12.501856Z")
	longest := strings.Join([]string{first, revision, filters, destinations, key, identity}, " ")
	block := ownHeaderBlockMax + len("Nats-Stream-Source: ") + len(longest) + len("\r\n")
	t.Logf("the longest cross-account source header: a %d-byte value, a %d-byte origin subject, a %d-byte header block of %d", len(longest), len(key), block, sourcedHeaderBlockMax)
	if block > sourcedHeaderBlockMax {
		t.Errorf("the longest cross-account sourced header block is %d bytes, past %d", block, sourcedHeaderBlockMax)
	}
	if charged := contextstate.ChargedSourceHeader(key, math.MaxUint64); len(charged) < len(longest) {
		chargedFirst, _, _ := strings.Cut(charged, " ")
		t.Errorf("a write of the longest head key at revision %s is charged a %d-byte source header whose first field is %q, below the %d bytes of the cross-account form, whose first field is %q", revision, len(charged), chargedFirst, len(longest), first)
	}
}
