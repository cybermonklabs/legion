package archivecheck_test

import (
	"bytes"
	"math"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server/archive"

	"github.com/sjawhar/envoy/infra/archivecheck"
)

func TestCompareRequiresStrictSnapshotGrammar(t *testing.T) {
	one, two := message(1, "", "one"), message(2, "", "two")
	for _, row := range []struct {
		name string
		edit func(*fixture)
		want string
	}{
		{"missing sentinel", func(f *fixture) { f.omitSentinel = true }, "missing end sentinel"},
		{"cut sentinel", func(f *fixture) { f.truncate = 1 }, "read entry"},
		{"cut payload", func(f *fixture) {
			f.omitSentinel = true
			f.truncate = 1
		}, "read record sequence 2 bytes"},
		{"entry after sentinel", func(f *fixture) { f.after = []testEntry{message(3, "", "extra")} }, "entry after end sentinel"},
		{"duplicate sentinel", func(f *fixture) { f.after = []testEntry{{}} }, "entry after end sentinel"},
		{"trailing partial entry", func(f *fixture) { f.trailer = []byte{0x80} }, "after end sentinel"},
		{"descending sequences", func(f *fixture) { f.entries = []testEntry{two, one} }, "record"},
		{"duplicate sequences", func(f *fixture) { f.entries = []testEntry{one, one} }, "duplicate"},
		{"zero sequence is not a sentinel", func(f *fixture) { f.entries[1].header.Sequence = 0 }, "sequence 0"},
		{"nonzero sentinel timestamp", func(f *fixture) {
			f.entries = append(f.entries, testEntry{header: archive.Header{Timestamp: 1}})
		}, "sequence 0"},
		{"above state last sequence", func(f *fixture) { f.entries[1].header.Sequence = 4 }, "exceeds state last sequence"},
		{"empty subject", func(f *fixture) { f.entries[1].header.Name = "" }, "has no subject"},
		{"wrong first entry name", func(f *fixture) { f.stateHeader = &archive.Header{Name: "not-state.json"} }, "expected state.json"},
		{"state entry sequence", func(f *fixture) { f.stateHeader = &archive.Header{Name: "state.json", Sequence: 1} }, "expected state.json"},
		{"state entry raw headers", func(f *fixture) { f.stateHeaders = []byte("NATS/1.0\r\n\r\n") }, "expected state.json"},
		{"null state", func(f *fixture) { f.stateJSON = "null" }, "invalid state.json"},
		{"array state", func(f *fixture) { f.stateJSON = "[]" }, "invalid state.json"},
		{"missing state fields", func(f *fixture) { f.stateJSON = "{}" }, "invalid state.json"},
		{"state with trailing JSON", func(f *fixture) {
			f.stateJSON = `{"messages":2,"first_seq":1,"last_seq":3,"consumer_count":0} {}`
		}, "invalid state.json"},
		{"negative consumer count", func(f *fixture) {
			f.stateJSON = `{"messages":2,"first_seq":1,"last_seq":3,"consumer_count":-1}`
		}, "invalid state.json"},
		{"null last sequence", func(f *fixture) {
			f.stateJSON = `{"messages":2,"first_seq":1,"last_seq":null,"consumer_count":0}`
		}, "invalid state.json"},
		{"duplicate framing field", func(f *fixture) {
			f.stateJSON = `{"messages":2,"first_seq":1,"last_seq":3,"consumer_count":0,"last_seq":3}`
		}, "invalid state.json"},
		{"inconsistent zero first sequence", func(f *fixture) { f.state.FirstSeq = 0 }, "inconsistent state sequence range"},
		{"inconsistent empty range", func(f *fixture) { f.state.FirstSeq = 5 }, "inconsistent empty state sequence range"},
		{"message count exceeds range", func(f *fixture) { f.state.Messages = 4 }, "state message count exceeds sequence range"},
		{"undeclared consumer", func(f *fixture) {
			f.entries = append([]testEntry{{header: archive.Header{Name: "consumers/example"}, body: []byte(`{}`)}}, f.entries...)
		}, "sequence 0"},
		{"consumer count cannot eat a message", func(f *fixture) { f.state.Consumers = 1 }, "expected declared consumer entry"},
		{"oversized headers", func(f *fixture) {
			f.entries[1].headers = bytes.Repeat([]byte{'x'}, math.MaxUint16+1)
		}, "headers exceed JetStream's maximum"},
	} {
		for _, side := range []string{"original", "restored"} {
			t.Run(row.name+"/"+side, func(t *testing.T) {
				original, restored := snapshot(3, one, two), snapshot(3, one, two)
				if side == "original" {
					row.edit(&original)
				} else {
					row.edit(&restored)
				}
				got, err := compare(t, original, restored, policy())
				requireFailure(t, got, err, row.want)
			})
		}
	}
}

func TestCompareConsumesDeclaredConsumers(t *testing.T) {
	consumerA := testEntry{header: archive.Header{Name: "consumers/reader-a"}, body: []byte(`{"config":{"name":"reader-a"},"state":{}}`)}
	consumerB := testEntry{header: archive.Header{Name: "consumers/reader-b"}, body: []byte(`{"config":{"name":"reader-b"},"state":{}}`)}
	kept := message(3, "", "message, not consumer state")
	original, restored := snapshot(5, consumerA, consumerB, kept), snapshot(5, consumerB, consumerA, kept)
	original.state.Consumers, restored.state.Consumers = 2, 2
	original.state.Messages, restored.state.Messages = 1, 1
	got, err := compare(t, original, restored, policy())
	if err != nil {
		t.Fatal(err)
	}
	if got.Present != 1 || got.Original.Records != 1 || got.Restored.Records != 1 || got.Original.Consumers != 2 || got.Restored.Consumers != 2 {
		t.Fatalf("consumer framing counted as message records: %+v", got)
	}
	for _, row := range []struct {
		name string
		edit func(*testEntry)
	}{
		{"missing name", func(e *testEntry) { e.header.Name = "consumers/" }},
		{"wrong prefix", func(e *testEntry) { e.header.Name = "consumer/reader-a" }},
		{"message sequence", func(e *testEntry) { e.header.Sequence = 1 }},
		{"message headers", func(e *testEntry) { e.headers = []byte("NATS/1.0\r\n\r\n") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			bad := consumerA
			row.edit(&bad)
			broken := snapshot(5, bad, consumerB, kept)
			broken.state.Consumers, broken.state.Messages = 2, 1
			got, err := compare(t, original, broken, policy())
			requireFailure(t, got, err, "expected declared consumer entry")
		})
	}
}

func TestCompareSkipsNonFramingStateFields(t *testing.T) {
	kept := message(1, "", "payload")
	original, restored := snapshot(1, kept), snapshot(1, kept)
	original.stateJSON = `{"messages":1,"first_seq":1,"last_seq":1,"consumer_count":0,"deleted":[2,3,4],"extra":{"nested":[true,null,{"value":"ignored"}]}}`
	got, err := compare(t, original, restored, policy())
	if err != nil {
		t.Fatal(err)
	}
	if got.Present != 1 {
		t.Fatalf("wrong physical count: %+v", got)
	}
}

func TestCompareChecksAbsentExpiredRecordBytes(t *testing.T) {
	expired := message(1, "NATS/1.0\r\nNats-TTL: 1s\r\n\r\n", strings.Repeat("x", 70000))
	original := snapshot(2, expired)
	original.omitSentinel, original.truncate = true, 1
	got, err := compare(t, original, snapshot(2), policy())
	requireFailure(t, got, err, "read record sequence 1 bytes")
}

func TestCompareAcceptsMaximumJetStreamHeader(t *testing.T) {
	header := "NATS/1.0\r\nNats-TTL: never\r\nX-Padding: "
	header += strings.Repeat("x", math.MaxUint16-len(header)-4) + "\r\n\r\n"
	kept := message(1, header, "payload")
	p := policy()
	p.MaxAge = 1
	got, err := compare(t, snapshot(1, kept), snapshot(1, kept), p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Present != 1 {
		t.Fatalf("wrong physical count: %+v", got)
	}
}

func TestCompareRejectsInvalidCompressionAndLegacyData(t *testing.T) {
	valid := snapshot(1, message(1, "", "payload")).compressed(t)
	for _, row := range []struct {
		name string
		data []byte
	}{
		{"empty data", nil},
		{"not S2", []byte("not a compressed snapshot")},
		{"legacy data has no V2 magic", compress(t, []byte("legacy tar snapshot contents"))},
		{"truncated S2", valid[:len(valid)-1]},
		{"trailing compressed garbage", append(bytes.Clone(valid), []byte("not a compressed frame")...)},
	} {
		for _, side := range []string{"original", "restored"} {
			t.Run(row.name+"/"+side, func(t *testing.T) {
				original, restored := valid, row.data
				if side == "original" {
					original, restored = row.data, valid
				}
				got, err := archivecheck.Compare(bytes.NewReader(original), bytes.NewReader(restored), policy())
				if err == nil || got != (archivecheck.Observations{}) {
					t.Fatalf("invalid compressed snapshot passed: %+v, %v", got, err)
				}
			})
		}
	}
}

func TestCompareRejectsIdenticalOutOfOrderRecords(t *testing.T) {
	one, two := message(1, "", "one"), message(2, "", "two")
	for _, entries := range [][]testEntry{{two, one}, {one, one}} {
		malformed := snapshot(3, entries...)
		got, err := compare(t, malformed, malformed, policy())
		requireFailure(t, got, err, "duplicate, or out of order")
	}
}
