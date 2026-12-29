package emptydisk

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/hubcompare"
)

func TestPermissionsOnlyAdmitNamedUnexpiredServer(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		data string
		want bool
	}{
		{"named", `{"servers":{"n0":"2026-12-01T00:30:00Z"}}`, true},
		{"wrong server", `{"servers":{"n1":"2026-12-01T00:30:00Z"}}`, false},
		{"expired", `{"servers":{"n0":"2026-11-30T23:59:59Z"}}`, false},
		{"expiry now", `{"servers":{"n0":"2026-12-01T00:00:00Z"}}`, false},
		{"one hour", `{"servers":{"n0":"2026-12-01T01:00:00Z"}}`, true},
		{"over one hour", `{"servers":{"n0":"2026-12-01T01:00:01Z"}}`, false},
		{"empty", `{"servers":{}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			permission, err := DecodePermissions([]byte(tc.data))
			if err != nil {
				t.Fatal(err)
			}
			if got := permission.Allows("n0", at); got != tc.want {
				t.Fatalf("allowed=%v want%v", got, tc.want)
			}
		})
	}
	for _, data := range []string{`null`, `{"server":"n0"}`, `{"servers":null}`, `{"servers":{"n0":null}}`, `{"servers":{"":"2026-12-01T01:00:00Z"}}`, `{"servers":{"n0":"not a date"}}`, `{"servers":{},"servers":{"n0":"2026-12-01T00:30:00Z"}}`} {
		if _, err := DecodePermissions([]byte(data)); err == nil {
			t.Fatalf("malformed permission accepted: %s", data)
		}
	}
	data, err := EncodePermissions(Permissions{Servers: map[string]time.Time{"n0": at.Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodePermissions(data)
	if err != nil || !decoded.Allows("n0", at) {
		t.Fatalf("serialization lost permission: %s %v", data, err)
	}
}

func TestMetadataStateUsesConfiguredStoreRootAndAccount(t *testing.T) {
	t.Parallel()
	for _, account := range []string{"$SYS", "CUSTOM_SYS"} {
		t.Run(account, func(t *testing.T) {
			root := t.TempDir()
			if whole, err := HasMetadata(root); err != nil || whole {
				t.Fatalf("empty disk: %v %v", whole, err)
			}
			messages := filepath.Join(root, "jetstream", "$G", "streams", "old", "msgs")
			if err := os.MkdirAll(messages, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(messages, "1.blk"), []byte("old stream data"), 0600); err != nil {
				t.Fatal(err)
			}
			if whole, err := HasMetadata(root); err != nil || whole {
				t.Fatalf("stream data counted as metadata: %v %v", whole, err)
			}
			meta := filepath.Join(root, "jetstream", account, "_js_", "_meta_")
			if err := os.MkdirAll(meta, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(meta, "peers.idx"), []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0}, 0600); err != nil {
				t.Fatal(err)
			}
			if whole, err := HasMetadata(root); err != nil || !whole {
				t.Fatalf("whole disk held: %v %v", whole, err)
			}
		})
	}
}

func TestWholeMetadataNeverReadsExternalAdmissionState(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	meta := filepath.Join(root, "jetstream", "$SYS", "_js_", "_meta_")
	if err := os.MkdirAll(meta, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(meta, "peers.idx"), []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0}, 0600); err != nil {
		t.Fatal(err)
	}
	gate := Gate{StoreDir: root, Source: failSource{t}, Log: slog.Default()}
	if err := gate.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

type failSource struct{ t *testing.T }

func (f failSource) Read(context.Context) (Evidence, error) {
	f.t.Fatal("whole disk read external admission state")
	return Evidence{}, errors.New("unexpected read")
}

func TestAdmissionNeedsHealthRaftAndComparison(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name            string
		health, current bool
		hole            bool
		want            bool
	}{
		{"all three", true, true, false, true},
		{"no health", false, true, false, false},
		{"no raft", true, false, false, false},
		{"old hole", true, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := completeEvidence(at)
			evidence.Peers[1].Healthy = tc.health
			evidence.Peers[0].Groups["metadata"] = hubcompare.Group{Leader: "n0", Replicas: []hubcompare.Replica{{Name: "n1", Current: tc.current}}}
			if tc.hole {
				evidence.Peers[1].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = hubcompare.State{First: 1, Last: 10, Messages: 7}
			}
			var admission Admission
			if unmet := admission.Observe(at, "n2", []string{"n0", "n1", "n2"}, evidence); (len(unmet) == 0) != tc.want {
				t.Fatalf("unmet=%v want pass%v", unmet, tc.want)
			}
		})
	}
}

func TestAdmissionLackingServerAndRestart(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	evidence := completeEvidence(at)
	evidence.Lacking["person.n1"] = `{"since":"2026-12-01T00:00:00Z","server":"n1"}`
	var admission Admission
	if unmet := admission.Observe(at, "n2", []string{"n0", "n1", "n2"}, evidence); len(unmet) == 0 {
		t.Fatal("named peer counted as whole")
	}
	delete(evidence.Lacking, "person.n1")
	if unmet := admission.Observe(at, "n2", []string{"n0", "n1", "n2"}, evidence); len(unmet) != 0 {
		t.Fatal(unmet)
	}
	evidence.Peers[1].Reading.Start = at.Add(time.Second)
	evidence.Peers[1].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = hubcompare.State{First: 1, Last: 10, Messages: 7}
	if unmet := admission.Observe(at.Add(time.Second), "n2", []string{"n0", "n1", "n2"}, evidence); len(unmet) == 0 {
		t.Fatal("new peer process kept old passes")
	}
}

func TestFileSourceMissingLackingObjectDoesNotAdmit(t *testing.T) {
	t.Parallel()
	source := FileSource{Files: fstest.MapFS{PermissionDataKey: &fstest.MapFile{Data: []byte(`{"servers":{}}`)}}, PermissionFile: PermissionDataKey, LackingDir: "lacking"}
	evidence, err := source.Read(context.Background())
	if err == nil && evidence.Lacking != nil {
		t.Fatal("missing lacking object counted as empty")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing mount error lost: %v", err)
	}
}

func TestGateAlarmContinuesWaitingForPermission(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var output strings.Builder
	source := &changingSource{at: at}
	gate := Gate{StoreDir: t.TempDir(), Server: "n2", Servers: []string{"n0", "n1", "n2"}, Source: source, Log: slog.New(slog.NewTextHandler(&output, nil)), Now: func() time.Time { return at }, Sleep: func(context.Context, time.Duration) error { at = at.Add(5 * time.Minute); return nil }}
	if err := gate.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if source.calls != 4 {
		t.Fatalf("alarm stopped the wait: reads%d", source.calls)
	}
	if !strings.Contains(output.String(), WaitingMessage) || !strings.Contains(output.String(), AlarmMessage) || !strings.Contains(output.String(), "n2") {
		t.Fatalf("missing waiting/alarm sign: %s", output.String())
	}
}

type changingSource struct {
	calls int
	at    time.Time
}

func (s *changingSource) Read(context.Context) (Evidence, error) {
	s.calls++
	if s.calls < 4 {
		return Evidence{}, errors.New("KV_missing cannot be read")
	}
	return Evidence{Permissions: Permissions{Servers: map[string]time.Time{"n2": s.at.Add(time.Hour)}}}, nil
}

func completeEvidence(at time.Time) Evidence {
	store := hubcompare.Store{Account: "$G", Name: "KV_store"}
	group := hubcompare.Group{Leader: "n0", Replicas: []hubcompare.Replica{{Name: "n1", Current: true}}}
	return Evidence{Lacking: map[string]string{}, Peers: []hubcompare.Snapshot{
		{Reading: hubcompare.Reading{Server: "n0", Start: at, Stores: map[hubcompare.Store]hubcompare.State{store: {First: 1, Last: 10, Messages: 8}}}, Healthy: true, Groups: map[string]hubcompare.Group{"metadata": group, "stream/$G/KV_store": group}},
		{Reading: hubcompare.Reading{Server: "n1", Start: at, Stores: map[hubcompare.Store]hubcompare.State{store: {First: 1, Last: 10, Messages: 8}}}, Healthy: true, Groups: map[string]hubcompare.Group{"metadata": group, "stream/$G/KV_store": group}},
	}}
}
