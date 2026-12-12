package restoreverify

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/s2"
	"github.com/nats-io/nats-server/v2/server/archive"

	"github.com/sjawhar/envoy/infra/archivecheck"
	"github.com/sjawhar/envoy/internal/testwait"
)

// editRecords uses the archive codec, never a parallel parser, to plant a fault in a small real
// server snapshot. The original compressed DATA and its authenticated hash stay unchanged.
func editRecords(t *testing.T, original string, edit func(*archive.Header, []byte) bool) string {
	t.Helper()
	input, err := os.Open(original)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	path := filepath.Join(t.TempDir(), "changed.s2")
	output, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	compressed := s2.NewWriter(output, s2.WriterConcurrency(1))
	writer := archive.NewWriter(compressed)
	reader := archive.NewReader(s2.NewReader(input))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		// Only this fixture's few short records are held in memory, not production archives.
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if !edit(header, body) {
			continue
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if len(body) > 0 {
			if _, err := writer.Write(body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRestoreVerificationComparesExactRecordBytesAndSequence(t *testing.T) {
	t.Parallel()
	nc, _, saved := fixture(t)
	v := saved.restore(t, nc)
	if _, err := v.Verify(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, want string
		edit       func(*archive.Header, []byte) bool
	}{
		{"body", "body differs", func(h *archive.Header, b []byte) bool {
			if h.Sequence == 2 {
				b[len(b)-1] ^= 1
			}
			return true
		}},
		{"raw headers", "raw headers differ", func(h *archive.Header, b []byte) bool {
			if h.Sequence == 2 {
				b[0] ^= 1
			}
			return true
		}},
		{"subject", "subject differs", func(h *archive.Header, _ []byte) bool {
			if h.Sequence == 2 {
				h.Name = "$KV.roles.wrong"
			}
			return true
		}},
		{"timestamp", "timestamp differs", func(h *archive.Header, _ []byte) bool {
			if h.Sequence == 2 {
				h.Timestamp++
			}
			return true
		}},
		{"sequence", "missing unexpired original record at sequence 2", func(h *archive.Header, _ []byte) bool { return h.Sequence != 2 }},
		{"server deletion marker", "has no subject", func(h *archive.Header, _ []byte) bool {
			if h.Sequence == 2 {
				h.Name = ""
			}
			return true
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := editRecords(t, saved.source.Data, row.edit)
			wantError(t, v.compare(t.Context(), changed, v.last), row.want)
		})
	}
	// An extra physical record inside a valid sequence hole is forbidden even though the
	// snapshot-start count and last sequence can be identical on both sides.
	original := v.source
	hole := editRecords(t, original.Data, func(h *archive.Header, _ []byte) bool { return h.Sequence != 2 })
	v.source.Data, v.source.SHA256 = hole, digest(t, hole)
	wantError(t, v.compare(t.Context(), original.Data, v.last), "extra restored record at sequence 2")
	v.source = original
	v.source.LastSeq++
	wantError(t, v.compare(t.Context(), saved.source.Data, v.last), "the archive's data ends at last_seq 3, and the archive records 4")
	v.source = original
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := v.compare(canceled, original.Data, v.last); !errors.Is(err, context.Canceled) {
		t.Fatalf("comparison ignored cancellation or claimed a partial hash: %v", err)
	}
}

// A record expiring during the lazy transfer may be absent or exact. The opening time remains
// fixed while T_c advances. This comparison still reads both real compressed record streams.
func TestRestoreVerificationUsesBothEndsOfTheTransferBracket(t *testing.T) {
	t.Parallel()
	nc, js, saved := fixture(t)
	middle, err := js.GetMsg(saved.source.Stream, 2)
	if err != nil {
		t.Fatal(err)
	}
	v := Start(nc, saved.source)
	v.source.MaxAge = time.Hour
	v.first.TimeStamp = middle.Time.Add(30 * time.Minute)
	missing := editRecords(t, saved.source.Data, func(h *archive.Header, _ []byte) bool { return h.Sequence != 2 })
	// Before the individual deadline, absence is a loss, even though a later clock would
	// make that same absence permissible. This is why a failure cannot choose a new T_r.
	wantError(t, v.compare(t.Context(), missing, middle.Time.Add(59*time.Minute)), "missing unexpired original record at sequence 2")
	if err := v.compare(t.Context(), missing, middle.Time.Add(61*time.Minute)); err != nil {
		t.Fatalf("expiry inside the transfer bracket was refused: %v", err)
	}
	if err := v.compare(t.Context(), saved.source.Data, middle.Time.Add(61*time.Minute)); err != nil {
		t.Fatalf("exact presence inside the transfer bracket was refused: %v", err)
	}
	v.first.TimeStamp = middle.Time.Add(61 * time.Minute)
	if err := v.compare(t.Context(), saved.source.Data, v.first.TimeStamp); !errors.Is(err, archivecheck.ErrExpiredStillPresent) {
		t.Fatalf("records already due at T_r were accepted as present: %v", err)
	}
}
