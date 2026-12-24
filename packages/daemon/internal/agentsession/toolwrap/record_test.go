package toolwrap

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// WriteRecord does not sync, so a host that loses power can leave a renamed record empty, cut
// short, or with its tail as zero bytes. None of those reads as a record: ReadRecord refuses each,
// so no torn record yields an exit status, and recovery settles the call as one that may have run.
func TestATornRecordNeverReadsAsARecord(t *testing.T) {
	t.Parallel()
	code := 0
	whole, err := json.Marshal(&Record{
		State: StateExited, Session: uuid.New(), Call: "c1", Epoch: 3, Supervisor: 10, SupervisorStart: 11,
		PID: 12, PGID: 12, Start: 13, Output: "/run/c1.out", ExitCode: &code, RunNS: 14,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "c1.json")
	refused := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if rec, err := ReadRecord(path); err == nil || rec != nil {
			t.Fatalf("a torn record of %d bytes, %q, read as %+v, %v; want it refused", len(data), data, rec, err)
		}
	}
	for n := range len(whole) {
		refused(whole[:n])
		refused(append(bytes.Clone(whole[:n]), make([]byte, len(whole)-n)...))
	}
	if err := os.WriteFile(path, whole, 0o600); err != nil {
		t.Fatal(err)
	}
	if rec, err := ReadRecord(path); err != nil || rec == nil || rec.ExitCode == nil || *rec.ExitCode != 0 {
		t.Fatalf("the whole record read as %+v, %v; want its exit status 0", rec, err)
	}
}
