package emptydisk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/hubcompare"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestFilePermissionAdmitsWithoutLackingMountOrPeers(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	source := FileSource{Files: fstest.MapFS{PermissionDataKey: {Data: []byte(`{"servers":{"n2":"2026-12-01T00:30:00Z"}}`)}}, PermissionFile: PermissionDataKey, LackingDir: "missing", Server: "n2", Now: func() time.Time { return at }}
	evidence, err := source.Read(context.Background())
	if err != nil || !evidence.Permissions.Allows("n2", at) {
		t.Fatalf("own permission did not admit without peers: %v %v", evidence, err)
	}
}

func TestFileSourceReadsProjectedConfigMapKeys(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dataDir := filepath.Join(root, "lacking", "..2026_12_01")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	entry := `{"since":"2026-12-01T00:00:00Z","server":"n1"}`
	if err := os.WriteFile(filepath.Join(dataDir, "person.n1"), []byte(entry), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..2026_12_01", filepath.Join(root, "lacking", "..data")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, topology.LackingPresenceKey), []byte(topology.LackingPresenceValue), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/"+topology.LackingPresenceKey, filepath.Join(root, "lacking", topology.LackingPresenceKey)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/person.n1", filepath.Join(root, "lacking", "person.n1")); err != nil {
		t.Fatal(err)
	}
	source := FileSource{Files: os.DirFS(root), PermissionFile: "missing", LackingDir: "lacking"}
	evidence, err := source.Read(context.Background())
	if err != nil || len(evidence.Lacking) != 1 || evidence.Lacking["person.n1"] != entry {
		t.Fatalf("projected keys not read: %v %v", evidence, err)
	}
}

func TestFileSourceDistinguishesAbsentAndEmptyLackingConfigMap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		present bool
		value   string
		want    bool
	}{
		{"absent optional object", false, "", false},
		{"present empty object", true, "v1", true},
		{"invalid presence marker", true, "unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			mount := filepath.Join(root, "lacking")
			if err := os.Mkdir(mount, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.present {
				data := filepath.Join(mount, "..2026_12_01")
				if err := os.Mkdir(data, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(data, topology.LackingPresenceKey), []byte(tc.value), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("..2026_12_01", filepath.Join(mount, "..data")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("..data/"+topology.LackingPresenceKey, filepath.Join(mount, topology.LackingPresenceKey)); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.present {
				data := filepath.Join(mount, "..2026_12_01")
				if err := os.Mkdir(data, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("..2026_12_01", filepath.Join(mount, "..data")); err != nil {
					t.Fatal(err)
				}
			}
			source := FileSource{Files: os.DirFS(root), PermissionFile: "missing", LackingDir: "lacking"}
			evidence, err := source.Read(t.Context())
			if !tc.want {
				if err == nil || evidence.Lacking != nil {
					t.Fatalf("unproved object became readable lacking evidence: %+v, %v", evidence, err)
				}
				if !tc.present && !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("missing presence error lost: %v", err)
				}
				return
			}
			if err != nil || evidence.Lacking == nil || len(evidence.Lacking) != 0 {
				t.Fatalf("valid empty object refused or marker parsed as an entry: %+v, %v", evidence, err)
			}
			at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			evidence.Peers = completeEvidence(at).Peers
			var admission Admission
			if unmet := admission.Observe(at, "n2", []string{"n0", "n1", "n2"}, evidence); len(unmet) != 0 {
				t.Fatalf("valid empty object blocked complete peer evidence: %v", unmet)
			}
		})
	}
}

func TestGateWaitsForProjectedPresenceMarker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		initial string
		restore bool
	}{
		{"missing remains held", "", false},
		{"invalid remains held", "unknown", false},
		{"missing then invalid then valid", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			mount := filepath.Join(root, "lacking")
			data := filepath.Join(mount, "..2026_12_01")
			if err := os.MkdirAll(data, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("..2026_12_01", filepath.Join(mount, "..data")); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(data, topology.LackingPresenceKey)
			project := func(value string) {
				t.Helper()
				if err := os.WriteFile(marker, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(mount, topology.LackingPresenceKey)
				if _, err := os.Lstat(link); errors.Is(err, fs.ErrNotExist) {
					if err := os.Symlink("..data/"+topology.LackingPresenceKey, link); err != nil {
						t.Fatal(err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			if tc.initial != "" {
				project(tc.initial)
			}
			var peers []hubcompare.Endpoint
			for _, name := range []string{"n0", "n1"} {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/varz":
						fmt.Fprintf(w, `{"server_name":%q,"server_id":%q,"start":"2026-12-01T00:00:00Z"}`, name, name)
					case "/jsz":
						fmt.Fprintf(w, `{"server_id":%q,"streams":0,"consumers":0,"total":0,"meta_cluster":{"leader":"n0","cluster_size":3,"replicas":[{"name":"n1","current":true}]}}`, name)
					case "/healthz":
						w.WriteHeader(http.StatusOK)
					default:
						http.NotFound(w, r)
					}
				}))
				t.Cleanup(server.Close)
				peers = append(peers, hubcompare.Endpoint{Name: name, URL: server.URL})
			}
			client := &http.Client{Timeout: time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}
			t.Cleanup(client.CloseIdleConnections)
			source := FileSource{Files: os.DirFS(root), PermissionFile: "missing", LackingDir: "lacking", Peers: peers, Monitor: hubcompare.Monitor{Client: client}}
			waits := 0
			gate := Gate{StoreDir: t.TempDir(), Server: "n2", Servers: []string{"n0", "n1", "n2"}, Source: source, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Sleep: func(context.Context, time.Duration) error {
				waits++
				if tc.restore {
					if waits == 1 {
						project("unknown")
					}
					if waits == 2 {
						project("v1")
					}
					if waits > 2 {
						return errors.New("valid projection did not admit")
					}
					return nil
				}
				if waits == 2 {
					return context.Canceled
				}
				return nil
			}}
			err := gate.Run(t.Context())
			if tc.restore && err != nil {
				t.Fatalf("valid projection did not end the wait: %v", err)
			}
			if !tc.restore && !errors.Is(err, context.Canceled) {
				t.Fatalf("unproved projection admitted: %v", err)
			}
			if waits != 2 {
				t.Fatalf("gate waited %d times, want missing and invalid readings held", waits)
			}
		})
	}
}

func TestGateLogsRejectedPermissionWithoutItsContents(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, data, reason string
		unreadable         bool
	}{
		{"unreadable", "", "unreadable", true},
		{"malformed", `{"private-content":"do-not-log"}`, "invalid", false},
		{"expired", `{"servers":{"n2":"2026-11-30T23:59:59Z"}}`, "expired", false},
		{"too far", `{"servers":{"n2":"2026-12-01T01:00:01Z"}}`, "one hour", false},
		{"another server", `{"servers":{"n1":"2026-12-01T00:30:00Z"}}`, "no permission", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{}
			if tc.unreadable {
				files[PermissionDataKey] = &fstest.MapFile{Mode: fs.ModeDir | 0700}
			} else {
				files[PermissionDataKey] = &fstest.MapFile{Data: []byte(tc.data)}
			}
			source := FileSource{Files: files, PermissionFile: PermissionDataKey, LackingDir: "missing", Server: "n2", Now: func() time.Time { return at }}
			var output strings.Builder
			gate := Gate{
				StoreDir: t.TempDir(), Server: "n2", Servers: []string{"n0", "n1", "n2"},
				Source: source, Log: slog.New(slog.NewTextHandler(&output, nil)),
				Now:   func() time.Time { return at },
				Sleep: func(context.Context, time.Duration) error { return context.Canceled },
			}
			if err := gate.Run(t.Context()); !errors.Is(err, context.Canceled) {
				t.Fatalf("rejected permission admitted: %v", err)
			}
			if !strings.Contains(output.String(), WaitingMessage) || !strings.Contains(output.String(), "permission=") || !strings.Contains(output.String(), tc.reason) || !strings.Contains(output.String(), "n2") {
				t.Fatalf("permission rejection omitted factual reason %q: %s", tc.reason, output.String())
			}
			if strings.Contains(output.String(), "do-not-log") || strings.Contains(output.String(), "private-content") {
				t.Fatalf("permission contents disclosed: %s", output.String())
			}
		})
	}
	var absentOutput strings.Builder
	absent := Gate{
		StoreDir: t.TempDir(), Server: "n2", Servers: []string{"n0", "n1", "n2"},
		Source: FileSource{Files: fstest.MapFS{}, PermissionFile: PermissionDataKey, LackingDir: "missing", Server: "n2", Now: func() time.Time { return at }},
		Log:    slog.New(slog.NewTextHandler(&absentOutput, nil)),
		Now:    func() time.Time { return at },
		Sleep:  func(context.Context, time.Duration) error { return context.Canceled },
	}
	if err := absent.Run(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("absent permission admitted: %v", err)
	}
	if !strings.Contains(absentOutput.String(), `permission=""`) {
		t.Fatalf("absent permission logged a rejection: %s", absentOutput.String())
	}
}

func TestFileSourceRefusesProjectionThatChangesWhileItIsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		deleted bool
	}{
		{"the link has moved", false},
		{"an entry of the old version is already deleted", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			projectVersion(t, root, "..old")
			projectVersion(t, root, "..new")
			if err := os.Symlink("..old", filepath.Join(root, "lacking", "..data")); err != nil {
				t.Fatal(err)
			}
			files := &movingProjection{FS: os.DirFS(root), root: root, deleted: tc.deleted}
			source := FileSource{Files: files, PermissionFile: "missing", LackingDir: "lacking"}
			if evidence, err := source.Read(t.Context()); err == nil || evidence.Lacking != nil || !files.moved {
				t.Fatalf("a projection that changed counted as read: entries=%v moved=%v err=%v", evidence.Lacking, files.moved, err)
			}
			if evidence, err := source.Read(t.Context()); err != nil || evidence.Lacking["person.n1"] == "" {
				t.Fatalf("the new version was not read: entries=%v err=%v", evidence.Lacking, err)
			}
		})
	}
}

func TestFileSourceReadsEntryBeforeItsLinkIsMade(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projectVersion(t, root, "..new")
	for name, target := range map[string]string{"..data": "..new", topology.LackingPresenceKey: "..data/" + topology.LackingPresenceKey} {
		if err := os.Symlink(target, filepath.Join(root, "lacking", name)); err != nil {
			t.Fatal(err)
		}
	}
	source := FileSource{Files: os.DirFS(root), PermissionFile: "missing", LackingDir: "lacking"}
	if evidence, err := source.Read(t.Context()); err != nil || evidence.Lacking["person.n1"] == "" {
		t.Fatalf("an entry without its link was not read: entries=%v err=%v", evidence.Lacking, err)
	}
}

func projectVersion(t *testing.T, root, version string) {
	t.Helper()
	directory := filepath.Join(root, "lacking", version)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{topology.LackingPresenceKey: topology.LackingPresenceValue, "person.n1": `{"since":"2026-12-01T00:00:00Z","server":"n1"}`} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

type movingProjection struct {
	fs.FS
	root           string
	deleted, moved bool
}

func (s *movingProjection) ReadLink(name string) (string, error) {
	return os.Readlink(filepath.Join(s.root, name))
}

func (s *movingProjection) Lstat(name string) (fs.FileInfo, error) {
	return os.Lstat(filepath.Join(s.root, name))
}

func (s *movingProjection) ReadDir(name string) ([]fs.DirEntry, error) {
	if !s.moved {
		next := filepath.Join(s.root, "lacking", "..next")
		if err := os.Symlink("..new", next); err != nil {
			return nil, err
		}
		if err := os.Rename(next, filepath.Join(s.root, "lacking", "..data")); err != nil {
			return nil, err
		}
		if s.deleted {
			if err := os.Remove(filepath.Join(s.root, "lacking", "..old", "person.n1")); err != nil {
				return nil, err
			}
		}
		s.moved = true
	}
	return fs.ReadDir(s.FS, name)
}
