package registry

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestBrokenSidecarsDoNotBlockOtherTeams(t *testing.T) {
	cases := []struct {
		name         string
		breakSidecar func(*testing.T, Entry)
	}{
		{"empty after power loss", func(t *testing.T, e Entry) {
			if err := os.WriteFile(identityPath(e), nil, 0600); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(identityPath(e))
			if err != nil || len(data) != 0 {
				t.Fatalf("empty sidecar control = %q, %v", data, err)
			}
		}},
		{"state directory replaced by file", func(t *testing.T, e Entry) {
			if err := os.Rename(e.StateDir, e.StateDir+"-old"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(e.StateDir + "-old") })
			if err := os.WriteFile(e.StateDir, []byte("file"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := os.ReadFile(identityPath(e)); !errors.Is(err, syscall.ENOTDIR) {
				t.Fatalf("file directory control = %v", err)
			}
		}},
		{"state directory unreadable", func(t *testing.T, e Entry) {
			if os.Geteuid() == 0 {
				t.Skip("root can read a mode-000 directory")
			}
			if err := os.Chmod(e.StateDir, 0000); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(e.StateDir, 0700) })
			if _, err := os.ReadFile(identityPath(e)); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("unreadable directory control = %v", err)
			}
		}},
		{"undecodable", func(t *testing.T, e Entry) {
			if err := os.WriteFile(identityPath(e), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := registryFile(t)
			broken := entry("BROKEN", -1)
			broken.StateDir = t.TempDir()
			broken.ProcessStart, broken.Control = "boot:123", filepath.Join(broken.StateDir, "legiond.sock")
			mustClaim(t, path, broken)
			good := entry("GOOD", -2)
			mustClaim(t, path, good)
			tc.breakSidecar(t, broken)
			entries, err := Read(path)
			if err != nil {
				t.Fatalf("legions: %v", err)
			}
			if len(entries) != 2 {
				t.Fatalf("legions = %v, want both entries", entries)
			}
			got, found, err := Find(path, "BROKEN")
			if err != nil || !found || got.ProcessStart != "" || got.Control != "" || got.Revision != "" {
				t.Fatalf("broken entry = %+v, %v, %v", got, found, err)
			}
			if _, found, err := Find(path, "GOOD"); err != nil || !found {
				t.Fatalf("other status: found=%v, %v", found, err)
			}
			mustClaim(t, path, entry("NEW", -3))
			if err := RemoveIf(path, good); err != nil {
				t.Fatalf("other stop: %v", err)
			}
			if _, found, err := Find(path, "GOOD"); err != nil || found {
				t.Fatalf("other entry after stop: found=%v, %v", found, err)
			}
		})
	}
}

func TestABoundSidecarWithMissingFieldsDoesNotBlockOtherTeams(t *testing.T) {
	for _, tc := range []struct {
		name, start, control string
	}{
		{"missing process start", "", "/control"},
		{"missing control", "boot:123", ""},
		{"both missing", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := registryFile(t)
			e := entry("BROKEN", -1)
			e.StateDir = t.TempDir()
			e.ProcessStart, e.Control, e.Revision = "boot:123", filepath.Join(e.StateDir, "legiond.sock"), "rev"
			mustClaim(t, path, e)
			good := entry("GOOD", -2)
			mustClaim(t, path, good)
			bound, found, err := Find(path, e.Team)
			if err != nil || !found || bound.ProcessStart != e.ProcessStart || bound.Control != e.Control {
				t.Fatalf("valid sidecar control = %+v, %v, %v", bound, found, err)
			}
			data, err := json.Marshal(identityRecord{Team: e.Team, PID: e.PID, StartedAt: e.StartedAt, ProcessStart: tc.start, Control: tc.control, Revision: "rev"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(identityPath(e), data, 0600); err != nil {
				t.Fatal(err)
			}
			got, found, err := Find(path, e.Team)
			if err != nil || !found || got.ProcessStart != "" || got.Control != "" || got.Revision != "" {
				t.Fatalf("incomplete bound sidecar = %+v, %v, %v", got, found, err)
			}
			if _, found, err := Find(path, good.Team); err != nil || !found {
				t.Fatalf("other entry found=%v: %v", found, err)
			}
			mustClaim(t, path, entry("NEW", -3))
			if err := RemoveIf(path, good); err != nil {
				t.Fatalf("remove other entry: %v", err)
			}
		})
	}
}

func TestIdentitySyncFailureDoesNotPublishTheSidecar(t *testing.T) {
	e := entry("LEGION", 123)
	e.StateDir = t.TempDir()
	e.ProcessStart, e.Control = "boot:123", filepath.Join(e.StateDir, "legiond.sock")
	called := false
	err := writeIdentityWithSync(e, func(f *os.File) error {
		called = true
		if _, err := os.Stat(identityPath(e)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("target exists before sync: %v", err)
		}
		return fs.ErrInvalid
	})
	if !called || !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("sync = %v, called=%v", err, called)
	}
	if _, err := os.Stat(identityPath(e)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed sync published sidecar: %v", err)
	}
	if err := writeIdentity(e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(identityPath(e)); err != nil {
		t.Fatalf("successful write did not publish: %v", err)
	}
}

func TestJSONNullDoesNotBindAnEmptyEntry(t *testing.T) {
	path := registryFile(t)
	e := Entry{StateDir: t.TempDir()}
	if err := write(path, []Entry{e}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(identityPath(e), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path)
	if err != nil || len(got) != 1 || got[0].ProcessStart != "" {
		t.Fatalf("null sidecar = %+v, %v", got, err)
	}
}
