package archivecheck_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server/archive"

	"github.com/sjawhar/envoy/infra/archivecheck"
)

func TestInspectReadsConsumersAndEveryPhysicalRecord(t *testing.T) {
	consumer := testEntry{header: archive.Header{Name: "consumers/epoch_1"}, body: []byte(`{"config":{"name":"epoch_1"}}`)}
	for _, consumers := range []uint64{0, 1} {
		f := snapshot(8, message(3, "NATS/1.0\r\nX-Head: a\r\n\r\n", "a"), message(7, "", strings.Repeat("large payload", 10000)))
		f.state.Consumers = consumers
		if consumers != 0 {
			f.entries = append([]testEntry{consumer}, f.entries...)
		}
		got, err := archivecheck.Inspect(bytes.NewReader(f.compressed(t)))
		if err != nil {
			t.Fatal(err)
		}
		if got.LastSeq != 8 || got.Records != 2 || got.DeclaredMessages != 2 || got.Consumers != consumers {
			t.Fatalf("wrong archive inspection: %+v", got)
		}
	}
}

func TestInspectRejectsIncompleteOrMalformedSnapshots(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*fixture)
		want string
	}{
		{"missing sentinel", func(f *fixture) { f.omitSentinel = true }, "missing end sentinel"},
		{"truncated payload", func(f *fixture) { f.omitSentinel, f.truncate = true, 2 }, "read record sequence"},
		{"missing consumer entry", func(f *fixture) { f.state.Consumers = 1 }, "expected declared consumer entry"},
		{"extra consumer entry", func(f *fixture) {
			f.entries = append([]testEntry{{header: archive.Header{Name: "consumers/hidden"}, body: []byte(`{}`)}}, f.entries...)
		}, "sequence 0"},
		{"duplicate sequence", func(f *fixture) { f.entries = append(f.entries, f.entries[0]) }, "duplicate"},
		{"past last sequence", func(f *fixture) { f.state.LastSeq = 1 }, "exceeds state last sequence"},
		{"entry after sentinel", func(f *fixture) { f.after = []testEntry{message(4, "", "extra")} }, "after end sentinel"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := snapshot(3, message(2, "", "head"))
			row.edit(&f)
			got, err := archivecheck.Inspect(bytes.NewReader(f.compressed(t)))
			if err == nil || !strings.Contains(err.Error(), row.want) || got != (archivecheck.Snapshot{}) {
				t.Fatalf("Inspect = %+v, %v; want no observations and %q", got, err, row.want)
			}
		})
	}
	if got, err := archivecheck.Inspect(nil); err == nil || got != (archivecheck.Snapshot{}) {
		t.Fatalf("nil archive = %+v, %v", got, err)
	}
}
