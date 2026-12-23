package toolwrap

import (
	"os"
	"path/filepath"
	"testing"
)

// A record's new bytes are synced before the rename puts them in place, so a host that loses power
// keeps the old record or the new one, never an empty or partial file.
func TestWriteRecordSyncsTheNewRecordBeforeItsRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "call.json")
	if err := WriteRecord(path, &Record{State: StateStarting, Call: "c"}); err != nil {
		t.Fatal(err)
	}
	type sync struct {
		name string
		at   State
	}
	var syncs []sync
	real := syncFile
	t.Cleanup(func() { syncFile = real })
	syncFile = func(f *os.File) error {
		rec, err := ReadRecord(path)
		if err != nil {
			t.Fatal(err)
		}
		syncs = append(syncs, sync{f.Name(), rec.State})
		return real(f)
	}
	if err := WriteRecord(path, &Record{State: StateRunning, Call: "c"}); err != nil {
		t.Fatal(err)
	}
	if len(syncs) != 1 || syncs[0].name == path || filepath.Dir(syncs[0].name) != filepath.Dir(path) || syncs[0].at != StateStarting {
		t.Fatalf("the write synced %+v; want one sync of the new record's file beside %s while the path still held the starting record", syncs, path)
	}
	if rec, err := ReadRecord(path); err != nil || rec.State != StateRunning {
		t.Fatalf("the record reads %+v, %v; want the running record", rec, err)
	}
}
