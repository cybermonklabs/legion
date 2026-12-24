package archivecheck_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/s2"
	"github.com/nats-io/nats-server/v2/server/archive"

	"github.com/sjawhar/envoy/infra/archivecheck"
)

var recordTime = time.Unix(1700000000, 123456789).UTC()

type testState struct {
	Messages  uint64 `json:"messages"`
	FirstSeq  uint64 `json:"first_seq"`
	LastSeq   uint64 `json:"last_seq"`
	Consumers uint64 `json:"consumer_count"`
}

type testEntry struct {
	header  archive.Header
	headers []byte
	body    []byte
}

type fixture struct {
	state        testState
	entries      []testEntry
	stateJSON    string
	stateHeader  *archive.Header
	stateHeaders []byte
	omitSentinel bool
	after        []testEntry
	truncate     int
	trailer      []byte
	serverTime   time.Time
}

func message(sequence uint64, headers, body string) testEntry {
	return testEntry{
		header:  archive.Header{Name: "events.item", Sequence: sequence, Timestamp: recordTime.UnixNano()},
		headers: []byte(headers),
		body:    []byte(body),
	}
}

func snapshot(last uint64, entries ...testEntry) fixture {
	first := uint64(1)
	if len(entries) == 0 {
		first = last + 1
	}
	return fixture{state: testState{Messages: uint64(len(entries)), FirstSeq: first, LastSeq: last}, entries: entries}
}

// Every fixture is encoded with the real archive.Writer. Malformed framing is
// made by omitting its sentinel entry, changing its inputs, or cutting its output.
func (f fixture) compressed(t *testing.T) []byte {
	t.Helper()
	var plain bytes.Buffer
	writer := archive.NewWriter(&plain)
	state, err := json.Marshal(f.state)
	if err != nil {
		t.Fatal(err)
	}
	if f.stateJSON != "" {
		state = []byte(f.stateJSON)
	}
	serverTime := f.serverTime
	if serverTime.IsZero() {
		serverTime = recordTime.Add(10 * time.Second)
	}
	stateHeader := archive.Header{Name: "state.json", Timestamp: serverTime.UnixNano()}
	if f.stateHeader != nil {
		stateHeader = *f.stateHeader
	}
	writeEntry(t, writer, testEntry{header: stateHeader, headers: f.stateHeaders, body: state})
	for _, entry := range f.entries {
		writeEntry(t, writer, entry)
	}
	if !f.omitSentinel {
		writeEntry(t, writer, testEntry{})
	}
	for _, entry := range f.after {
		writeEntry(t, writer, entry)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data := plain.Bytes()
	if f.truncate > 0 {
		data = data[:len(data)-f.truncate]
	}
	data = append(data, f.trailer...)
	return compress(t, data)
}

func writeEntry(t *testing.T, writer *archive.Writer, entry testEntry) {
	t.Helper()
	entry.header.HeaderSize = int64(len(entry.headers))
	entry.header.PayloadSize = int64(len(entry.body))
	if err := writer.WriteHeader(&entry.header); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{entry.headers, entry.body} {
		if len(data) == 0 {
			continue
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
}

func compress(t *testing.T, plain []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	writer := s2.NewWriter(&compressed, s2.WriterConcurrency(1))
	if _, err := writer.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

func policy() archivecheck.Policy {
	return archivecheck.Policy{
		MustBeAbsentThrough: recordTime.Add(time.Second),
		MustBePresentAfter:  recordTime.Add(2 * time.Second),
	}
}

func compare(t *testing.T, original, restored fixture, p archivecheck.Policy) (archivecheck.Observations, error) {
	t.Helper()
	return archivecheck.Compare(bytes.NewReader(original.compressed(t)), bytes.NewReader(restored.compressed(t)), p)
}

func requireFailure(t *testing.T, got archivecheck.Observations, err error, contains string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), contains) {
		t.Fatalf("want error containing %q, got %v", contains, err)
	}
	if got != (archivecheck.Observations{}) {
		t.Fatalf("failure returned observations: %+v", got)
	}
}

func TestCompareRetainedRecordsExact(t *testing.T) {
	entries := []testEntry{
		message(2, "NATS/1.0\r\nX-Key: one\r\nX-Key: two\r\nx-key: three\r\n\r\n", "\x00\xffpayload\r\n"),
		message(5, "", ""),
	}
	entries[1].header.Name = "events.other"
	entries[1].header.Timestamp++
	original, restored := snapshot(5, entries...), snapshot(5, entries...)
	original.serverTime = recordTime.Add(3 * time.Second)
	restored.serverTime = recordTime.Add(4 * time.Second)
	got, err := compare(t, original, restored, policy())
	if err != nil {
		t.Fatal(err)
	}
	if got.Present != 2 || got.Original.Records != 2 || got.Restored.Records != 2 || got.Expired != 0 || got.InWindow != 0 {
		t.Fatalf("wrong observations: %+v", got)
	}
	if got.Original.LastSeq != 5 || got.Restored.LastSeq != 5 || !got.Original.ServerTime.Equal(original.serverTime) || !got.Restored.ServerTime.Equal(restored.serverTime) {
		t.Fatalf("state observations lost: %+v", got)
	}
}

func TestCompareAllowsTrailingDeletedSequences(t *testing.T) {
	for _, entries := range [][]testEntry{
		{message(2, "", "retained")},
		nil,
	} {
		original := snapshot(9, entries...)
		// The snapshot may lose every message after recording its start state.
		original.state.FirstSeq, original.state.Messages = 1, 5
		restored := snapshot(9, entries...)
		got, err := compare(t, original, restored, policy())
		if err != nil {
			t.Fatal(err)
		}
		if got.Original.LastSeq != 9 || got.Restored.LastSeq != 9 || got.Present != uint64(len(entries)) {
			t.Fatalf("wrong observations: %+v", got)
		}
	}
}

func TestCompareUsesPhysicalRecordsNotSnapshotCount(t *testing.T) {
	entries := []testEntry{message(2, "", "a"), message(5, "", "b")}
	original, restored := snapshot(6, entries...), snapshot(6, entries...)
	original.state.Messages = 5
	restored.state.Messages = 3
	got, err := compare(t, original, restored, policy())
	if err != nil {
		t.Fatal(err)
	}
	if got.Original.DeclaredMessages != 5 || got.Restored.DeclaredMessages != 3 || got.Original.Records != 2 || got.Restored.Records != 2 || got.Present != 2 {
		t.Fatalf("snapshot-start counts replaced physical contents: %+v", got)
	}
}

func TestCompareExpiryWindowPolicy(t *testing.T) {
	expired := message(1, "NATS/1.0\r\nNats-TTL: 1s\r\n\r\n", "expired")
	window := message(2, "NATS/1.0\r\nNats-TTL: 2s\r\n\r\n", "window")
	retained := message(3, "NATS/1.0\r\nNats-TTL: 3s\r\n\r\n", "retained")
	for _, row := range []struct {
		name    string
		entries []testEntry
		present uint64
	}{
		{"window absent", []testEntry{retained}, 1},
		{"window present", []testEntry{window, retained}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := compare(t, snapshot(6, expired, window, retained), snapshot(6, row.entries...), policy())
			if err != nil {
				t.Fatal(err)
			}
			if got.Present != row.present || got.Expired != 1 || got.InWindow != 1 || got.Original.Records != 3 {
				t.Fatalf("wrong classifications: %+v", got)
			}
		})
	}
	got, err := compare(t, snapshot(6, expired, window, retained), snapshot(6, expired, window, retained), policy())
	requireFailure(t, got, err, "expired record still present")
	if !errors.Is(err, archivecheck.ErrExpiredStillPresent) {
		t.Fatalf("expiry failure is not distinguishable: %v", err)
	}
}

func TestCompareRejectsPlantedFaults(t *testing.T) {
	window := message(1, "NATS/1.0\r\nNats-TTL: 2s\r\n\r\n", "may expire")
	retained := message(3, "NATS/1.0\r\nX-Key: secret-value\r\n\r\n", strings.Repeat("body-secret", 9000))
	original := snapshot(5, window, retained)
	for _, row := range []struct {
		name string
		edit func(*fixture)
		want string
	}{
		{"drop unexpired", func(f *fixture) { f.entries = f.entries[:1] }, "missing unexpired"},
		{"corrupt body", func(f *fixture) {
			f.entries[1].body = bytes.Clone(f.entries[1].body)
			f.entries[1].body[len(f.entries[1].body)-1] ^= 1
		}, "body differs"},
		{"corrupt raw header", func(f *fixture) {
			f.entries[1].headers = []byte("NATS/1.0\r\nX-Key: secret-valuE\r\n\r\n")
		}, "raw headers differ"},
		{"change header whitespace", func(f *fixture) {
			f.entries[1].headers = []byte("NATS/1.0\r\nX-Key:  secret-value\r\n\r\n")
		}, "raw headers differ"},
		{"change subject", func(f *fixture) { f.entries[1].header.Name = "events.changed" }, "subject differs"},
		{"change timestamp", func(f *fixture) { f.entries[1].header.Timestamp++ }, "timestamp differs"},
		{"change body length", func(f *fixture) { f.entries[1].body = []byte("shorter") }, "body size differs"},
		{"extra write in a sequence hole", func(f *fixture) { f.entries = append(f.entries, message(4, "", "extra")) }, "extra restored record"},
		{"extra write above last sequence", func(f *fixture) {
			f.state.LastSeq = 6
			f.entries = append(f.entries, message(6, "", "extra"))
		}, "last sequence"},
		{"extra write hiding under old state", func(f *fixture) { f.entries = append(f.entries, message(6, "", "extra")) }, "exceeds state last sequence"},
		{"corrupt optional record", func(f *fixture) { f.entries[0].body = []byte("bad window") }, "body differs"},
	} {
		t.Run(row.name, func(t *testing.T) {
			restored := snapshot(5, window, retained)
			row.edit(&restored)
			got, err := compare(t, original, restored, policy())
			requireFailure(t, got, err, row.want)
			if errors.Is(err, archivecheck.ErrExpiredStillPresent) {
				t.Fatal("a planted fault became a settle/retry error")
			}
			if strings.Contains(err.Error(), "secret-value") || strings.Contains(err.Error(), "body-secret") {
				t.Fatalf("error exposed message contents: %v", err)
			}
		})
	}
}

func TestCompareNeverSpendsAnotherRecordsExpiry(t *testing.T) {
	expired := message(1, "NATS/1.0\r\nNats-TTL: 1s\r\n\r\n", "due")
	window := message(2, "NATS/1.0\r\nNats-TTL: 2s\r\n\r\n", "may expire")
	retained := message(3, "", "must remain")
	for _, entries := range [][]testEntry{
		nil,
		{window},
		{expired},
		{expired, window},
	} {
		got, err := compare(t, snapshot(5, expired, window, retained), snapshot(5, entries...), policy())
		requireFailure(t, got, err, "missing unexpired original record at sequence 3")
		if errors.Is(err, archivecheck.ErrExpiredStillPresent) {
			t.Fatalf("missing unexpired record became a retry: %v", err)
		}
	}
}

func TestCompareExpiryRetryNeverHidesOtherFaults(t *testing.T) {
	expired := message(1, "NATS/1.0\r\nNats-TTL: 1s\r\n\r\n", "due")
	retained := message(2, "", "same")
	for _, row := range []struct {
		name string
		edit func(*fixture)
		want string
	}{
		{"corrupt expired", func(f *fixture) { f.entries[0].body = []byte("bad") }, "body differs"},
		{"corrupt retained", func(f *fixture) { f.entries[1].body = []byte("diff") }, "body differs"},
		{"extra write", func(f *fixture) { f.entries = append(f.entries, message(3, "", "extra")) }, "extra restored record"},
		{"missing sentinel", func(f *fixture) { f.omitSentinel = true }, "missing end sentinel"},
	} {
		t.Run(row.name, func(t *testing.T) {
			restored := snapshot(4, expired, retained)
			row.edit(&restored)
			got, err := compare(t, snapshot(4, expired, retained), restored, policy())
			requireFailure(t, got, err, row.want)
			if errors.Is(err, archivecheck.ErrExpiredStillPresent) {
				t.Fatal("non-retryable fault hidden by an expired present record")
			}
		})
	}
}

func TestCompareRejectsUnexpectedMarkers(t *testing.T) {
	kept := message(1, "", "kept")
	for _, reason := range []string{"MaxAge", "TTL", "Purge", "Remove"} {
		t.Run(reason, func(t *testing.T) {
			marker := message(2, "NATS/1.0\r\nNats-Marker-Reason: "+reason+"\r\nNats-TTL: 1s\r\n\r\n", "")
			got, err := compare(t, snapshot(3, kept), snapshot(3, kept, marker), policy())
			requireFailure(t, got, err, "extra restored record")
			got, err = compare(t, snapshot(1, kept), snapshot(2, kept, marker), policy())
			requireFailure(t, got, err, "last sequence")
		})
	}
	got, err := compare(t, snapshot(1, kept), snapshot(2, kept), policy())
	requireFailure(t, got, err, "last sequence")
}

func TestCompareRejectsInvalidPolicy(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*archivecheck.Policy)
		want string
	}{
		{"absent bound omitted", func(p *archivecheck.Policy) { p.MustBeAbsentThrough = time.Time{} }, "both server-time bounds"},
		{"present bound omitted", func(p *archivecheck.Policy) { p.MustBePresentAfter = time.Time{} }, "both server-time bounds"},
		{"reversed", func(p *archivecheck.Policy) { p.MustBeAbsentThrough = p.MustBePresentAfter.Add(time.Nanosecond) }, "reversed"},
		{"negative MaxAge", func(p *archivecheck.Policy) { p.MaxAge = -time.Nanosecond }, "negative"},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := policy()
			row.edit(&p)
			got, err := archivecheck.Compare(unreadable{}, unreadable{}, p)
			requireFailure(t, got, err, row.want)
		})
	}
	got, err := archivecheck.Compare(nil, unreadable{}, policy())
	requireFailure(t, got, err, "both compressed DATA readers")
}

type unreadable struct{}

func (unreadable) Read([]byte) (int, error) {
	panic("invalid policy must be refused before reading")
}
