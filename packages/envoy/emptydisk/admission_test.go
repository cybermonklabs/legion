package emptydisk

import (
	"context"
	"errors"
	"fmt"
	"io"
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
			meta := filepath.Join(root, "jetstream", account, "_js_", "_meta_")
			if err := os.MkdirAll(meta, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(meta, "peers.idx"), []byte{3, 0, 0, 0, 0, 0, 0, 0, 0, 0}, 0600); err != nil {
				t.Fatal(err)
			}
			if whole, err := HasMetadata(root); err != nil || whole {
				t.Fatalf("peer identities without metadata admitted: %v %v", whole, err)
			}
			log := filepath.Join(meta, "msgs")
			if err := os.Mkdir(log, 0700); err != nil {
				t.Fatal(err)
			}
			block := filepath.Join(log, "1.blk")
			if err := os.WriteFile(block, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if whole, err := HasMetadata(root); err != nil || whole {
				t.Fatalf("empty metadata log admitted: %v %v", whole, err)
			}
			if err := os.WriteFile(block, []byte("metadata log entry"), 0600); err != nil {
				t.Fatal(err)
			}
			if whole, err := HasMetadata(root); err != nil || !whole {
				t.Fatalf("metadata log held: %v %v", whole, err)
			}
			if err := os.Remove(block); err != nil {
				t.Fatal(err)
			}
			snapshots := filepath.Join(meta, "snapshots")
			if err := os.Mkdir(snapshots, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(snapshots, "snap.1.1.tmp"), []byte("staged snapshot"), 0600); err != nil {
				t.Fatal(err)
			}
			if whole, err := HasMetadata(root); err != nil || whole {
				t.Fatalf("staged snapshot admitted: %v %v", whole, err)
			}
			if err := os.WriteFile(filepath.Join(snapshots, "snap.1.1"), []byte("metadata snapshot"), 0600); err != nil {
				t.Fatal(err)
			}
			if whole, err := HasMetadata(root); err != nil || !whole {
				t.Fatalf("metadata snapshot held: %v %v", whole, err)
			}
		})
	}
}

func TestWholeMetadataNeverReadsExternalAdmissionState(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	meta := filepath.Join(root, "jetstream", "$SYS", "_js_", "_meta_", "msgs")
	if err := os.MkdirAll(meta, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(meta, "1.blk"), []byte("metadata log entry"), 0600); err != nil {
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

func TestGateRetainsCompletePassesAcrossFailedReading(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint(restart), func(t *testing.T) {
			at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			source := &interruptedSource{at: at, restart: restart}
			waits := 0
			gate := Gate{
				StoreDir: t.TempDir(), Server: "n2", Servers: []string{"n0", "n1", "n2"},
				Source: source, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
				Now: func() time.Time { return at.Add(time.Duration(waits) * time.Second) },
				Sleep: func(context.Context, time.Duration) error {
					waits++
					if waits == 3 {
						return context.Canceled
					}
					return nil
				},
			}
			err := gate.Run(t.Context())
			if restart {
				if !errors.Is(err, context.Canceled) || waits != 3 {
					t.Fatalf("restart kept earlier evidence: waits=%d err=%v", waits, err)
				}
			} else if err != nil || waits != 2 {
				t.Fatalf("transient failed reading lost complete passes: waits=%d err=%v", waits, err)
			}
			if source.calls != 3 {
				t.Fatalf("incomplete current reading admitted: reads=%d", source.calls)
			}
		})
	}
}

type interruptedSource struct {
	at      time.Time
	restart bool
	calls   int
}

func (s *interruptedSource) Read(context.Context) (Evidence, error) {
	s.calls++
	evidence := completeEvidence(s.at)
	other := hubcompare.Store{Account: "$G", Name: "OTHER"}
	for i := range evidence.Peers {
		evidence.Peers[i].Reading.Stores[other] = hubcompare.State{First: 1, Last: 10, Messages: 8}
	}
	if s.calls == 1 {
		evidence.Peers[1].Reading.Stores[other] = hubcompare.State{First: 2, Last: 11, Messages: 8}
	} else if s.calls == 2 {
		return Evidence{}, errors.New("peer n1 failed its current monitoring read")
	} else {
		evidence.Peers[1].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = hubcompare.State{First: 2, Last: 11, Messages: 8}
		if s.restart {
			evidence.Peers[1].Reading.Start = s.at.Add(time.Second)
		}
	}
	return evidence, nil
}

func TestGateAlarmNamesStoreAndBothServersFigures(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var output strings.Builder
	evidence := completeEvidence(at)
	evidence.Peers[1].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = hubcompare.State{First: 1, Last: 10, Messages: 7}
	waits := 0
	gate := Gate{
		StoreDir: t.TempDir(), Server: "n2", Servers: []string{"n0", "n1", "n2"},
		Source: fixedSource{evidence}, Log: slog.New(slog.NewTextHandler(&output, nil)),
		Now: func() time.Time { return at.Add(time.Duration(waits) * 10 * time.Minute) },
		Sleep: func(context.Context, time.Duration) error {
			waits++
			if waits == 2 {
				return context.Canceled
			}
			return nil
		},
	}
	if err := gate.Run(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("hole admitted: %v", err)
	}
	for _, fact := range []string{AlarmMessage, "$G/KV_store", "n0", "n1", "first=1", "last=10", "messages=8", "messages=7", "gap=2", "gap=3"} {
		if !strings.Contains(output.String(), fact) {
			t.Fatalf("alarm omitted %q: %s", fact, output.String())
		}
	}
}

type fixedSource struct{ evidence Evidence }

func (s fixedSource) Read(context.Context) (Evidence, error) { return s.evidence, nil }

func TestAdmissionIgnoresEntriesForOtherKnownHub(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	otherHub := []string{"envoy-nats-accounts-0", "envoy-nats-accounts-1", "envoy-nats-accounts-2"}
	for _, value := range []string{
		`{"since":"2026-12-01T00:00:00Z","server":"envoy-nats-accounts-1"}`,
		`{"since":"2026-12-01T00:00:00Z","stores":["ENVOY_NOTIFICATIONS"],"explained":{"envoy-nats-accounts-1":1000}}`,
	} {
		evidence := completeEvidence(at)
		evidence.Lacking["other-hub"] = value
		admission := Admission{OtherServers: otherHub}
		if unmet := admission.Observe(at, "n2", []string{"n0", "n1", "n2"}, evidence); len(unmet) != 0 {
			t.Fatalf("other known hub blocked this hub: %v", unmet)
		}
	}
	evidence := completeEvidence(at)
	evidence.Lacking["unknown"] = `{"since":"2026-12-01T00:00:00Z","server":"envoy-nats-accounts-3"}`
	admission := Admission{OtherServers: otherHub}
	if unmet := admission.Observe(at, "n2", []string{"n0", "n1", "n2"}, evidence); len(unmet) == 0 {
		t.Fatal("unknown server spelling admitted")
	}
}

func TestGateBoundsAlarmAndListsStoreBeforeReaders(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	evidence := completeEvidence(at)
	evidence.Peers[1].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = hubcompare.State{First: 1, Last: 10, Messages: 7}
	for i := range 22000 {
		name := fmt.Sprintf("consumer/$G/KV_store/reader-%05d", i)
		for peer := range evidence.Peers {
			evidence.Peers[peer].Groups[name] = hubcompare.Group{}
		}
	}
	var output strings.Builder
	waits := 0
	gate := Gate{
		StoreDir: t.TempDir(), Server: "n2", Servers: []string{"n0", "n1", "n2"},
		Source: fixedSource{evidence}, Log: slog.New(slog.NewJSONHandler(&output, nil)),
		Now: func() time.Time { return at.Add(time.Duration(waits) * 10 * time.Minute) },
		Sleep: func(context.Context, time.Duration) error {
			waits++
			if waits == 2 {
				return context.Canceled
			}
			return nil
		},
	}
	if err := gate.Run(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
		if len(line) >= 64<<10 {
			t.Fatalf("alarm line is %d bytes", len(line))
		}
		store, reader := strings.Index(line, "$G/KV_store: "), strings.Index(line, "consumer/")
		if store < 0 || reader <= store || !strings.Contains(line, "omitted") {
			t.Fatalf("store evidence was not first or omitted readers were not counted: %s", line)
		}
	}
}

type readings struct {
	evidence []Evidence
	calls    int
}

func (r *readings) Read(context.Context) (Evidence, error) {
	r.calls++
	return r.evidence[r.calls-1], nil
}

func alarmLine(t *testing.T, at time.Time, evidence ...Evidence) string {
	t.Helper()
	source := &readings{evidence: evidence}
	var output strings.Builder
	gate := Gate{
		StoreDir: t.TempDir(), Server: "n2", Servers: []string{"n0", "n1", "n2"},
		Source: source, Log: slog.New(slog.NewJSONHandler(&output, nil)),
		Now: func() time.Time { return at.Add(time.Duration(min(source.calls, 1)*9+source.calls) * time.Minute) },
		Sleep: func(context.Context, time.Duration) error {
			if source.calls == len(evidence) {
				return context.Canceled
			}
			return nil
		},
	}
	if err := gate.Run(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("empty server admitted beside a server that still fills: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	line := lines[len(lines)-1]
	if !strings.Contains(line, AlarmMessage) {
		t.Fatalf("no alarm after ten minutes: %s", line)
	}
	return line
}

func withoutLeader(evidence Evidence, name string) {
	for i := range evidence.Peers {
		evidence.Peers[i].Groups[name] = hubcompare.Group{Replicas: []hubcompare.Replica{{Name: "n0"}, {Name: "n1"}, {Name: "n2", Offline: true}}}
	}
}

func TestGateAlarmNamesGroupWithoutLeaderAndServerThatStillFills(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"metadata", "stream/$G/KV_store", "consumer/$G/KV_store/reader"} {
		t.Run(name, func(t *testing.T) {
			evidence := completeEvidence(at)
			evidence.Peers[0].Healthy = false
			evidence.Peers[1].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = hubcompare.State{First: 1, Last: 9, Messages: 7}
			withoutLeader(evidence, name)
			line := alarmLine(t, at, evidence, evidence)
			if want := name + ": no leader although n0 and n1 run; n1 still fills"; !strings.Contains(line, want) {
				t.Fatalf("alarm omitted %q: %s", want, line)
			}
		})
	}
}

func TestGateAlarmShowsFillingThatStoppedAfterItsComparisonPassed(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	filling := func(whole, partial uint64) Evidence {
		evidence := completeEvidence(at)
		evidence.Peers[1].Healthy = false
		for i, last := range []uint64{whole, partial} {
			evidence.Peers[i].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = hubcompare.State{First: 1, Last: last, Messages: last}
		}
		return evidence
	}
	line := alarmLine(t, at, filling(8000, 4000), filling(12000, 8100), filling(20000, 16100))
	for _, want := range []string{"$G/KV_store: comparison passed", "n0: first=1 last=20000 messages=20000 gap=0", "n1: first=1 last=16100 messages=16100 gap=0"} {
		if !strings.Contains(line, want) {
			t.Fatalf("alarm hides the stopped filling, it lacks %q: %s", want, line)
		}
	}
}

func TestGateAlarmKeepsGroupsWithoutLeaderWhenItIsCut(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	evidence := completeEvidence(at)
	evidence.Peers[1].Healthy = false
	for i := range 200 {
		for peer, last := range []uint64{8000, 900} {
			evidence.Peers[peer].Reading.Stores[hubcompare.Store{Account: "$G", Name: fmt.Sprintf("KV_%03d", i)}] = hubcompare.State{First: 1, Last: last, Messages: last}
		}
	}
	for i := range 200 {
		withoutLeader(evidence, fmt.Sprintf("consumer/$G/KV_store/reader-%02d", i))
	}
	line := alarmLine(t, at, evidence, evidence)
	for _, want := range []string{"consumer/$G/KV_store/reader-00: no leader although n0 and n1 run; n1 still fills", "$G/KV_000: ", "omitted"} {
		if !strings.Contains(line, want) {
			t.Fatalf("cut alarm lacks %q: %s", want, line)
		}
	}
	if len(line) >= 16<<10 {
		t.Fatalf("alarm line is %d bytes", len(line))
	}
}

func TestAdmissionHoldsEntryForUndeclaredServer(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	evidence := completeEvidence(at)
	evidence.Lacking["person.other"] = `{"since":"2026-12-01T00:00:00Z","server":"envoy-nats-accounts-1"}`
	var admission Admission
	if unmet := admission.Observe(at, "n2", []string{"n0", "n1", "n2"}, evidence); len(unmet) == 0 {
		t.Fatal("an entry for an undeclared server was skipped")
	}
}

func TestAdmissionComparesWhileAnEntryNamesAServer(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var admission Admission
	for _, step := range []struct {
		second         int
		left, right    hubcompare.State
		named, current bool
		want           []string
	}{
		{0, hubcompare.State{First: 1, Last: 100, Messages: 80}, hubcompare.State{First: 2, Last: 103, Messages: 82}, false, false, []string{"$G/KV_store: ", "metadata: "}},
		{60, hubcompare.State{First: 2, Last: 105, Messages: 82}, hubcompare.State{First: 1, Last: 104, Messages: 80}, false, false, []string{"metadata: "}},
		{65, hubcompare.State{First: 2, Last: 105, Messages: 82}, hubcompare.State{First: 2, Last: 105, Messages: 81}, true, false, []string{"n1: named by ", "$G/KV_store: "}},
		{70, hubcompare.State{First: 2, Last: 106, Messages: 83}, hubcompare.State{First: 1, Last: 105, Messages: 81}, false, true, []string{"$G/KV_store: "}},
	} {
		evidence := completeEvidence(at)
		for i, state := range []hubcompare.State{step.left, step.right} {
			evidence.Peers[i].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = state
		}
		evidence.Peers[0].Groups["metadata"] = hubcompare.Group{Leader: "n0", Replicas: []hubcompare.Replica{{Name: "n1", Current: step.current}}}
		if step.named {
			evidence.Lacking["person.n1"] = `{"since":"2026-12-01T00:00:00Z","server":"n1"}`
		}
		unmet := strings.Join(admission.Observe(at.Add(time.Duration(step.second)*time.Second), "n2", []string{"n0", "n1", "n2"}, evidence), "\n")
		for _, want := range step.want {
			if !strings.Contains(unmet, want) {
				t.Fatalf("a hole beside an entry went unseen: at %ds the reasons lack %q: %q", step.second, want, unmet)
			}
		}
	}
}

func TestAdmissionAsksAgainOnceAGroupHasNoLeader(t *testing.T) {
	t.Parallel()
	const reader = "consumer/$G/KV_store/reader"
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := start
	var admission Admission
	for _, step := range []struct {
		readings              int
		filling, led, current bool
		want                  string
	}{
		{1, true, true, true, "n1: "},
		{12, true, false, false, reader + ": no leader although n0 and n1 run; n1 still fills"},
		{1, false, false, false, reader + ": no leader although n0 and n1 run"},
		{1, false, true, false, reader + ": agreed leader has not shown"},
		{1, false, true, true, ""},
	} {
		for range step.readings {
			evidence := completeEvidence(start)
			evidence.Peers[1].Healthy = !step.filling
			if step.filling {
				evidence.Peers[1].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = hubcompare.State{First: 1, Last: 9, Messages: 7}
			}
			for peer := range evidence.Peers {
				evidence.Peers[peer].Groups[reader] = hubcompare.Group{Leader: "n0", Replicas: []hubcompare.Replica{{Name: "n1", Current: step.current}, {Name: "n2", Offline: true}}}
			}
			if !step.led {
				withoutLeader(evidence, reader)
			}
			unmet := strings.Join(admission.Observe(at, "n2", []string{"n0", "n1", "n2"}, evidence), "\n")
			if (unmet == "") != (step.want == "") || !strings.Contains(unmet, step.want) {
				t.Fatalf("a group without a leader kept or lost its pass: after %v the reasons are %q, want %q", at.Sub(start), unmet, step.want)
			}
			at = at.Add(5 * time.Second)
		}
	}
}

func TestAdmissionTakesAPassAway(t *testing.T) {
	t.Parallel()
	const reader = "consumer/$G/KV_store/reader"
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	led := func(current bool) hubcompare.Group {
		return hubcompare.Group{Leader: "n0", Replicas: []hubcompare.Replica{{Name: "n1", Current: current}, {Name: "n2", Offline: true}}}
	}
	same, shorter := hubcompare.State{First: 1, Last: 10, Messages: 8}, hubcompare.State{First: 3, Last: 10, Messages: 8}
	type reading struct {
		second int
		store  hubcompare.State
		group  hubcompare.Group
		whole  bool
	}
	for _, tc := range []struct {
		name     string
		readings []reading
	}{
		{"a later minute disagrees", []reading{{0, same, led(true), true}, {5, shorter, led(true), true}, {65, shorter, led(true), false}, {70, same, led(true), true}}},
		{"the group has no leader", []reading{{0, same, led(true), true}, {5, same, hubcompare.Group{Replicas: led(false).Replicas}, false}, {10, same, led(false), false}, {15, same, led(true), true}}},
		{"the group cannot be read", []reading{{0, same, led(true), true}, {5, same, hubcompare.Group{}, false}, {10, same, led(false), false}, {15, same, led(true), true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var admission Admission
			for _, r := range tc.readings {
				evidence := completeEvidence(at)
				evidence.Peers[1].Reading.Stores[hubcompare.Store{Account: "$G", Name: "KV_store"}] = r.store
				for peer := range evidence.Peers {
					evidence.Peers[peer].Groups[reader] = r.group
				}
				unmet := admission.Observe(at.Add(time.Duration(r.second)*time.Second), "n2", []string{"n0", "n1", "n2"}, evidence)
				if (len(unmet) == 0) != r.whole {
					t.Fatalf("a pass stayed or did not come back: at %ds unmet=%v, want whole=%v", r.second, unmet, r.whole)
				}
			}
		})
	}
}
