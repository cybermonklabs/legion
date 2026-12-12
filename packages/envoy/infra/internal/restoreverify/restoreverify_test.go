package restoreverify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/jsm.go/api"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/archivecheck"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// saved is an actual server snapshot, not a stand-in for verification. Each test restores its
// compressed DATA through jsm.go and Verify takes another real snapshot to compare with it.
type saved struct {
	dir    string
	source Source
}

func take(t *testing.T, nc *nats.Conn, name string) saved {
	t.Helper()
	mgr, err := jsm.New(nc, jsm.WithTimeout(snapshotRequest))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := mgr.LoadStream(name)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := stream.SnapshotToDirectory(testwait.Context(t), dir); err != nil {
		t.Fatal(err)
	}
	data, err := jsm.SnapshotDataPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, jsm.SnapshotMetaFile))
	if err != nil {
		t.Fatal(err)
	}
	var meta api.JSApiStreamRestoreRequest
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	return saved{dir: dir, source: Source{Stream: name, Data: data, SHA256: digest(t, data), LastSeq: meta.State.LastSeq, MaxAge: meta.Config.MaxAge}}
}

func digest(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (s saved) restore(t *testing.T, nc *nats.Conn) *Verifier {
	t.Helper()
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(s.source.Stream); err != nil {
		t.Fatal(err)
	}
	mgr, err := jsm.New(nc, jsm.WithTimeout(snapshotRequest))
	if err != nil {
		t.Fatal(err)
	}
	_, state, err := mgr.RestoreSnapshotFromDirectory(testwait.Context(t), s.source.Stream, s.dir)
	v := Start(nc, s.source)
	if err != nil {
		t.Fatal(err)
	}
	if state.LastSeq != s.source.LastSeq {
		t.Fatalf("restore answered last_seq %d, want %d", state.LastSeq, s.source.LastSeq)
	}
	return v
}

func fixture(t *testing.T) (*nats.Conn, nats.JetStreamContext, saved) {
	t.Helper()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "KV_roles", Subjects: []string{"$KV.roles.>"}, Storage: nats.FileStorage, Replicas: 1, MaxMsgsPerSubject: 1}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b", "c"} {
		msg := nats.NewMsg("$KV.roles." + key)
		msg.Header.Add("X-Original", key)
		msg.Header.Add("X-Original", "second value")
		msg.Data = []byte("original " + key)
		if _, err := js.PublishMsg(msg); err != nil {
			t.Fatal(err)
		}
	}
	return nc, js, take(t, nc, "KV_roles")
}

func wantError(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatalf("want failure containing %q, got %v", text, err)
	}
}

func TestRestoreVerificationChecksRealSnapshotsAndCleansScratch(t *testing.T) {
	// Not parallel: t.Setenv makes the owned snapshot directories observable through TMPDIR.
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	nc, js, archive := fixture(t)
	// A trailing sequence hole is valid and must not be confused with an extra write.
	if err := js.DeleteMsg(archive.source.Stream, 3); err != nil {
		t.Fatal(err)
	}
	archive = take(t, nc, archive.source.Stream)
	v := archive.restore(t, nc)
	for range 2 {
		info, err := v.Verify(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if info.State.LastSeq != 3 || info.State.Msgs != 2 || info.TimeStamp.IsZero() || info.TimeStamp.Before(v.first.TimeStamp) {
			t.Fatalf("wrong closing reading: %+v", info)
		}
	}
	entries, err := os.ReadDir(scratch)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "envoy-restore-verify-") {
			t.Fatalf("verification left its scratch directory %s", entry.Name())
		}
	}
}

// This replaces the restored-count regression: purging a key keeps last_seq unchanged. An
// archive message count or any Writes/Replaced arithmetic cannot prove that this key survived.
func TestARestoreThatLostAKeyFailsAndStaysFailed(t *testing.T) {
	t.Parallel()
	nc, js, archive := fixture(t)
	v := archive.restore(t, nc)
	if err := js.DeleteMsg(archive.source.Stream, 2); err != nil {
		t.Fatal(err)
	}
	_, err := v.Verify(testwait.Context(t))
	wantError(t, err, "missing unexpired original record at sequence 2")
	nc.Close()
	// Removing the source and closing the connection would make any new comparison fail
	// differently. The failed instance must return exactly its earlier failure without I/O.
	if removeErr := os.Remove(archive.source.Data); removeErr != nil {
		t.Fatal(removeErr)
	}
	_, again := v.Verify(context.Background())
	if again != err {
		t.Fatalf("a failed verifier changed its failure: first %v, later %v", err, again)
	}
}

func TestRestoreVerificationRejectsAnExtraWrite(t *testing.T) {
	t.Parallel()
	nc, js, archive := fixture(t)
	v := archive.restore(t, nc)
	if _, err := v.Verify(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("$KV.roles.a", []byte("replacement hides the loss of a")); err != nil {
		t.Fatal(err)
	}
	_, err := v.Verify(testwait.Context(t))
	wantError(t, err, "last_seq 4, and its archive's is 3")
}

func TestRestoreVerificationRehashesTheWholeOriginalOnEarlyFailure(t *testing.T) {
	t.Parallel()
	nc, js, archive := fixture(t)
	v := archive.restore(t, nc)
	if err := js.DeleteMsg(archive.source.Stream, 1); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(archive.source.Data, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Compare stops at the first missing record. Bytes beyond its decoder's buffer must
	// still contribute to the reported full-file hash, not just the consumed prefix.
	if _, err := io.CopyN(file, zeroReader{}, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	want := digest(t, archive.source.Data)
	_, err = v.Verify(testwait.Context(t))
	wantError(t, err, "hashes to "+want)
	if errors.Is(err, archivecheck.ErrExpiredStillPresent) {
		t.Fatalf("a hash mismatch is retryable: %v", err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestRestoreVerificationKeepsItsOriginalSettleDeadline(t *testing.T) {
	t.Parallel()
	nc, _, archive := fixture(t)
	v := archive.restore(t, nc)
	if _, err := v.Verify(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	// A complete valid comparison after the original deadline is allowed. Only retries for
	// expired-still-present records are bounded, not the full transfer or a later postcheck.
	v.settled = time.Now().Add(-time.Second)
	deadline := v.settled
	if _, err := v.Verify(testwait.Context(t)); err != nil {
		t.Fatalf("a complete valid comparison after the settle deadline failed: %v", err)
	}
	// The server has no MaxAge and retains the records. An authenticated source with MaxAge
	// already elapsed must not use the restored configuration to excuse their presence.
	v.source.MaxAge = time.Nanosecond
	_, err := v.Verify(testwait.Context(t))
	wantError(t, err, "settle limit")
	if !errors.Is(err, archivecheck.ErrExpiredStillPresent) || v.settled != deadline {
		t.Fatalf("wrong settle failure or deadline reset: %v, %s -> %s", err, deadline, v.settled)
	}
	nc.Close()
	_, again := v.Verify(context.Background())
	if again != err {
		t.Fatalf("a later callback cleared the settle failure: %v -> %v", err, again)
	}
}

func TestRestoreVerificationAllowsIndividualMaxAgeAndNeverTTL(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const name = "expiry"
	const maxAge = 5 * time.Second
	if _, err := js.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{"expiry.>"}, Storage: nats.FileStorage, Replicas: 1, MaxAge: maxAge, AllowMsgTTL: true}); err != nil {
		t.Fatal(err)
	}
	for _, ttl := range []string{"", "never"} {
		msg := nats.NewMsg("expiry.item")
		msg.Data = []byte("retained bytes " + ttl)
		if ttl != "" {
			msg.Header.Set("Nats-TTL", ttl)
		}
		if _, err := js.PublishMsg(msg); err != nil {
			t.Fatal(err)
		}
	}
	archive := take(t, nc, name)
	original, err := js.GetMsg(name, 1)
	if err != nil {
		t.Fatal(err)
	}
	until := time.NewTimer(time.Until(original.Time.Add(maxAge)))
	defer until.Stop()
	select {
	case <-testwait.Context(t).Done():
		t.Fatal("waiting for the archive's first record's MaxAge")
	case <-until.C:
	}
	v := archive.restore(t, nc)
	closing, err := v.Verify(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if closing.State.LastSeq != 2 || closing.State.Msgs != 1 {
		t.Fatalf("expiry or never-TTL comparison lost the exact last sequence/content: %+v", closing.State)
	}
	if _, err := js.GetMsg(name, 1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("expired record was not removed: %v", err)
	}
	if _, err := js.GetMsg(name, 2); err != nil {
		t.Fatalf("never-TTL record was removed by MaxAge: %v", err)
	}
}

func TestRestoreVerificationRejectsAToBToAOnARealCluster(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	nc := testnats.Connect(t, cluster.URL())
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const name = "tenure"
	if _, err := js.AddStream(&nats.StreamConfig{Name: name, Subjects: []string{name}, Replicas: 3, Storage: nats.FileStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(name, []byte("exact restored content")); err != nil {
		t.Fatal(err)
	}
	archive := take(t, nc, name)
	v := archive.restore(t, nc)
	first, err := v.Verify(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	a := first.Cluster.Leader
	b := cluster.Name((cluster.Member(a) + 1) % 3)
	for _, leader := range []string{b, a} {
		stepdown := func() error {
			return streams.Request(testwait.Context(t), nc, "$JS.API.STREAM.LEADER.STEPDOWN."+name,
				map[string]any{"placement": map[string]string{"preferred": leader}}, nil)
		}
		if err := stepdown(); err != nil {
			t.Fatal(err)
		}
		// A stepdown names a preferred member, but the election can seat another one that is
		// current, as it does under load: ask again, once a leader serves, until leader serves.
		testwait.Eventually(t, "the requested serving tenure "+leader, func() bool {
			info, found, err := streams.StreamInfo(testwait.Context(t), nc, name)
			if err != nil || !found || bus.LeaderNotServing(&info.StreamInfo) != "" {
				return false
			}
			if info.Cluster.Leader == leader {
				return true
			}
			_ = stepdown()
			return false
		})
	}
	_, err = v.Verify(testwait.Context(t))
	wantError(t, err, "and T_r's of leader "+a)
	nc.Close()
	_, again := v.Verify(context.Background())
	if again != err {
		t.Fatalf("A-to-B-to-A failure was cleared: %v -> %v", err, again)
	}
}

func reading() streamset.Info {
	since := time.Unix(1700000000, 0).UTC()
	return streamset.Info{StreamInfo: nats.StreamInfo{
		Config: nats.StreamConfig{Name: "records", Replicas: 3}, Created: since.Add(-time.Hour),
		State: nats.StreamState{LastSeq: 7}, Cluster: &nats.ClusterInfo{Leader: "A", LeaderSince: &since, RaftGroup: "R1"},
	}, TimeStamp: since.Add(time.Second)}
}

// These are classifier inputs, not stand-ins for a successful verifier. Actual Verify successes
// above stream real server snapshots through archivecheck.Compare.
func TestRestoreVerificationRejectsUnverifiedClockAndTenureReadings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want string
		change     func(*streamset.Info)
	}{
		{"no cluster", "no leader that takes writes", func(i *streamset.Info) { i.Cluster = nil }},
		{"no leader", "no leader that takes writes", func(i *streamset.Info) { i.Cluster.Leader = "" }},
		{"not serving", "takes no write yet", func(i *streamset.Info) { i.Cluster.LeaderSince = nil }},
		{"no ts", "no server ts", func(i *streamset.Info) { i.TimeStamp = time.Time{} }},
		{"no created identity", "no created identity", func(i *streamset.Info) { i.Created = time.Time{} }},
		{"no replica count", "no valid replica count", func(i *streamset.Info) { i.Config.Replicas = 0 }},
		{"no raft group", "no raft group", func(i *streamset.Info) { i.Cluster.RaftGroup = "" }},
		{"before tenure", "before its leader's leader_since", func(i *streamset.Info) { i.TimeStamp = i.Cluster.LeaderSince.Add(-time.Second) }},
		{"zero tenure", "zero leader_since", func(i *streamset.Info) { i.Cluster.LeaderSince = new(time.Time) }},
		{"wrong stream", "names stream", func(i *streamset.Info) { i.Config.Name = "other" }},
		{"wrong sequence", "last_seq 8", func(i *streamset.Info) { i.State.LastSeq = 8 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			info := reading()
			row.change(&info)
			v := Start(nil, Source{Stream: "records", LastSeq: 7})
			wantError(t, v.accept(info), row.want)
		})
	}
	for _, row := range []struct {
		name, want string
		change     func(*streamset.Info)
	}{
		{"clock inversion", "before the previous reading", func(i *streamset.Info) { i.TimeStamp = i.TimeStamp.Add(-time.Nanosecond) }},
		{"leader B", "and T_r's", func(i *streamset.Info) { i.Cluster.Leader = "B" }},
		{"A to B to A", "and T_r's", func(i *streamset.Info) {
			since := i.Cluster.LeaderSince.Add(time.Nanosecond)
			i.Cluster.LeaderSince = &since
		}},
		{"raft group", "and T_r's", func(i *streamset.Info) { i.Cluster.RaftGroup = "R2" }},
		{"created", "another stream holds its name", func(i *streamset.Info) { i.Created = i.Created.Add(time.Second) }},
		{"config", "another configuration", func(i *streamset.Info) { i.Config.MaxAge = time.Second }},
		{"schedules", "another configuration", func(i *streamset.Info) { i.AllowMsgSchedules = true }},
	} {
		t.Run(row.name, func(t *testing.T) {
			v := Start(nil, Source{Stream: "records", LastSeq: 7})
			if err := v.accept(reading()); err != nil {
				t.Fatal(err)
			}
			info := reading()
			row.change(&info)
			wantError(t, v.accept(info), row.want)
		})
	}
	// The existing one-copy exception stays exact: a named member serves with no Raft tenure,
	// but nil Cluster is not made serving by a new standalone exemption.
	one := reading()
	one.Config.Replicas, one.Cluster.LeaderSince, one.Cluster.RaftGroup = 1, nil, ""
	v := Start(nil, Source{Stream: "records", LastSeq: 7})
	if err := v.accept(one); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreVerificationDeadlineDoesNotResetOnAnExpiryRetry(t *testing.T) {
	t.Parallel()
	v := start(nil, Source{}, 5*time.Millisecond)
	deadline := v.settled
	err := v.settle(testwait.Context(t), fmt.Errorf("record 1: %w", archivecheck.ErrExpiredStillPresent))
	wantError(t, err, "settle limit")
	if v.settled != deadline {
		t.Fatalf("expiry retry reset the deadline: %s -> %s", deadline, v.settled)
	}
}

func TestRestoreVerificationKeepsReadAndCancellationFailuresSticky(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"absent", "canceled"} {
		t.Run(fault, func(t *testing.T) {
			nc, js, archive := fixture(t)
			v := archive.restore(t, nc)
			ctx := testwait.Context(t)
			if fault == "absent" {
				if err := js.DeleteStream(archive.source.Stream); err != nil {
					t.Fatal(err)
				}
			} else {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			}
			_, err := v.Verify(ctx)
			if err == nil {
				t.Fatalf("%s read was accepted", fault)
			}
			nc.Close()
			_, again := v.Verify(context.Background())
			if again != err {
				t.Fatalf("%s failure chose a new reading: %v -> %v", fault, err, again)
			}
		})
	}
}

func TestRestoreVerificationRejectsMalformedSnapshotAPIResponses(t *testing.T) {
	t.Parallel()
	v := Start(nil, Source{Stream: "records", LastSeq: 7})
	validation := snapshotValidation{v: v}
	for _, response := range []any{
		api.JSApiStreamInfoResponse{},
		api.JSApiStreamInfoResponse{StreamInfo: &api.StreamInfo{}},
		api.JSApiStreamSnapshotResponse{},
		api.JSApiStreamSnapshotResponse{Config: api.StreamConfig{Name: "records"}, State: api.StreamState{LastSeq: 8}},
	} {
		if ok, errs := validation.ValidateStruct(response, ""); ok || len(errs) == 0 {
			t.Fatalf("malformed snapshot API response was accepted: %#v", response)
		}
	}
}

func TestRestoreVerificationKeepsTheExactClosingInfoAndNewerConfiguration(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(reading())
	if err != nil {
		t.Fatal(err)
	}
	var opening api.StreamInfo
	if err := json.Unmarshal(raw, &opening); err != nil {
		t.Fatal(err)
	}
	v := Start(nil, Source{Stream: "records", LastSeq: 7})
	validation := snapshotValidation{v: v}
	if err := validation.validate(api.JSApiStreamInfoResponse{StreamInfo: &opening}); err != nil {
		t.Fatal(err)
	}
	closing := opening
	closing.TimeStamp = opening.TimeStamp.Add(time.Second)
	closing.State.Msgs = 2
	if err := validation.validate(api.JSApiStreamInfoResponse{StreamInfo: &closing}); err != nil {
		t.Fatal(err)
	}
	if validation.info.TimeStamp != closing.TimeStamp || validation.info.State.Msgs != 2 {
		t.Fatalf("the verifier substituted another reading for its closing INFO: %+v", validation.info)
	}
	// This field exists in jsm's configuration but not legacy nats.StreamConfig. Changing it
	// must still fail the complete configuration/identity bracket.
	changed := closing
	changed.Config.AllowAtomicPublish = true
	wantError(t, validation.validate(api.JSApiStreamInfoResponse{StreamInfo: &changed}), "another configuration")
}
