package heldstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jsm.go"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/store"
	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/holdtest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestRestoreVerificationFailureKeepsWritersHeld proves each real-surface restore-verification
// failure class journals its restored data and failure, keeps writers held, refuses release,
// new-epoch and ordinary restore, and clears only after an intent-owned empty-store
// restore-restart with serving still stopped.
func TestRestoreVerificationFailureKeepsWritersHeld(t *testing.T) {
	// Not parallel: the archive-data hash-mismatch subtest sets TMPDIR with t.Setenv to observe
	// the staged snapshot data file of this restore alone.
	const bucket = bus.InterestBucket
	const name = "KV_" + bucket
	const restoreLine = `"event":"` + store.RestoreEvent + `","store":"` + name + `"`

	cases := []struct {
		name  string
		setup func(*testing.T) string
		plant func(t *testing.T, h *heldStore, scratchRoot string) (string, error)
	}{
		{
			name: "missing required record",
			plant: func(t *testing.T, h *heldStore, _ string) (string, error) {
				return "missing unexpired original record at sequence 1", evictSequenceOneKeepingConfig(t, h, name, 3)
			},
		},
		{
			name: "unexpected record and sequence mismatch",
			plant: func(t *testing.T, h *heldStore, _ string) (string, error) {
				nc, err := h.s.ConnectOperator(h.ctx)
				if err != nil {
					return "", err
				}
				defer nc.Close()
				js, err := nc.JetStream(testnats.MaxWait(t))
				if err != nil {
					return "", err
				}
				_, err = js.Publish("$KV."+bucket+".hold.barrier", []byte("unexpected write after restore"))
				return "last_seq 4, and its archive's is 3", err
			},
		},
		{
			name: "archive data hash mismatch",
			setup: func(t *testing.T) string {
				root := t.TempDir()
				t.Setenv("TMPDIR", root)
				return root
			},
			plant: func(t *testing.T, _ *heldStore, scratchRoot string) (string, error) {
				sum, err := corruptStagedArchiveData(scratchRoot, name)
				return "hashes to " + sum, err
			},
		},
		{
			name: "changed tenure via forced A-to-B-to-A stepdown",
			plant: func(t *testing.T, h *heldStore, _ string) (string, error) {
				leader, err := forceAToBToAStepdown(t, h, name)
				return "and T_r's of leader " + leader, err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := startHeldStore(t)
			source := testnats.StartCluster(t, 3)
			run := archivesOn(t, h.fake, map[string]int{name: 3}, source.URL(), 3)
			scratchRoot := ""
			if tc.setup != nil {
				scratchRoot = tc.setup(t)
			}
			op := writerhold.NewOperator(h.hub, h.host)
			var want string
			var plantErr error
			plant := &atLine{line: restoreLine, do: func() {
				want, plantErr = tc.plant(t, h, scratchRoot)
			}}

			code, stdout, stderr := h.restoreWith(h.deps(op), plant, run, "--probe-token-file", h.hub.ProbeTokenFile)
			if !plant.ran || plantErr != nil {
				t.Fatalf("plant %s after immediate verification: ran=%v err=%v", tc.name, plant.ran, plantErr)
			}
			id := requireVerificationFailureHeld(t, h, run, code, stdout, stderr, want)
			operator := h.deps(writerhold.NewOperator(h.hub, h.host))
			requireRestoreRestartDischargesHold(t, h, operator, run, id, name, 3, 3)
		})
	}
}

// TestRestoreVerificationFailureCannotBeClearedByWaiting proves that waiting past a missing
// record's own expiry deadline, or forcing a leader tenure refusal, cannot clear a journaled
// verification failure or authorize release; only a fresh empty-store restore-restart discharges it.
func TestRestoreVerificationFailureCannotBeClearedByWaiting(t *testing.T) {
	// KV_envoy_session_consumers is the declared backed-up store whose production configuration
	// enables AllowMsgTTL with no delete-marker TTL (packages/envoy/topology/rows_infra-4015.go),
	// so a record's Nats-TTL sets an individual expiry deadline without altering declared settings.
	const bucket = bus.SessionConsumersBucket
	const name = "KV_" + bucket
	// The refusal must land before this deadline, under -race on 2.15.1 too, and the wait past it
	// stays inside testwait.Eventually's one minute, since it never exceeds the TTL.
	const ttl = 45 * time.Second
	const restoreLine = `"event":"` + store.RestoreEvent + `","store":"` + name + `"`

	h := startHeldStore(t)
	// Set the store-recovery hold before publishing the short-TTL record so the initial backup
	// and restore run finish well ahead of its finite expiry deadline, without waiting on hold set.
	id := h.s.Prepare(t, holdrecord.WorkflowStoreRecovery)
	h.s.HoldWithoutTheSteps(t, id)

	source := testnats.StartCluster(t, 3)
	run := archivesOn(t, h.fake, map[string]int{name: 2}, source.URL(), 3, func(msg *nats.Msg) {
		if msg.Subject == archivedSubject("$KV."+bucket+".>", 0) {
			msg.Header.Set("Nats-TTL", ttl.String())
		}
	})
	deadline, err := messageDeadlineOn(t, source.URL(), name, 1, ttl)
	if err != nil {
		t.Fatalf("read source record deadline: %v", err)
	}

	var plantErr error
	plant := &atLine{line: restoreLine, do: func() {
		plantErr = evictSequenceOneKeepingConfig(t, h, name, 2)
	}}
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	code, stdout, stderr := h.restoreWith(operator, plant, run, "--hold", id)
	if !plant.ran || plantErr != nil {
		t.Fatalf("plant missing TTL record after immediate verification: ran=%v err=%v", plant.ran, plantErr)
	}
	requireVerificationFailureHeld(t, h, run, code, stdout, stderr, "missing unexpired original record at sequence 1")
	failedJournal := h.journal(id)

	// Confirm the refusal happened before the missing record's deadline on the server's own clock.
	beforeNow := h.serverTimestamp(name)
	if !beforeNow.Before(deadline) {
		t.Fatalf("missing-record refusal already landed at %s >= deadline %s; widen TTL or shorten setup", beforeNow, deadline)
	}
	requireStillHeldAndFenced(t, h, operator, run, id, failedJournal)

	// Wait on the server's own STREAM.INFO ts until past the missing record's expiry deadline.
	testwait.Eventually(t, "server clock past the missing record's expiry deadline", func() bool {
		return h.serverTimestamp(name).After(deadline)
	})
	requireStillHeldAndFenced(t, h, operator, run, id, failedJournal)
	// No verify-only subcommand exists to re-verify or clear the failed attempt.
	requireNoVerifyOnlyCommand(t, h, operator, id)
	requireStillHeldAndFenced(t, h, operator, run, id, failedJournal)

	// A restore-restart that encounters a forced A-to-B-to-A tenure change must fail anew,
	// journal the new stop, keep writers held, and still refuse release.
	var leader string
	var stepdownErr error
	stepdownPlant := &atLine{line: restoreLine, do: func() {
		leader, stepdownErr = forceAToBToAStepdown(t, h, name)
	}}
	code, stdout, stderr = h.restoreRestartWith(operator, stepdownPlant, run, id)
	if !stepdownPlant.ran || stepdownErr != nil {
		t.Fatalf("plant A-to-B-to-A stepdown during restart: ran=%v err=%v", stepdownPlant.ran, stepdownErr)
	}
	requireVerificationFailureHeld(t, h, run, code, stdout, stderr, "and T_r's of leader "+leader)
	afterStepdownJournal := h.journal(id)
	if len(afterStepdownJournal.Ops) <= len(failedJournal.Ops) {
		t.Fatalf("forced A-to-B-to-A refusal did not append a new stop: before=%d after=%d", len(failedJournal.Ops), len(afterStepdownJournal.Ops))
	}
	requireStillHeldAndFenced(t, h, operator, run, id, afterStepdownJournal)

	// Only an unperturbed empty-store restore-restart discharges the journal; by now sequence 1
	// is past its Nats-TTL so the fresh verified restore retains only unexpired sequence 2.
	requireRestoreRestartDischargesHold(t, h, operator, run, id, name, 2, 1)
}

func requireVerificationFailureHeld(t *testing.T, h *heldStore, run archivedRun, code int, stdout, stderr, want string) string {
	t.Helper()
	if code != 1 || !strings.Contains(stderr, want) || strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
		t.Fatalf("verification failure missed %q or printed completion: code=%d\nstdout:\n%s\nstderr:\n%s", want, code, stdout, stderr)
	}
	row := h.row()
	if row.Phase != natsgrant.OperatorPhaseHeld {
		t.Fatalf("hold left held phase after verification failure: %+v", row)
	}
	id := row.HoldID
	d := h.journal(id)
	stop := d.Ops[len(d.Ops)-1]
	if d.Complete || stop.State != holdrecord.StateStop || !strings.Contains(stop.Outputs["reason"], want) {
		t.Fatalf("verification failure was not journaled as stop naming %q: %+v", want, d)
	}
	for _, name := range store.BackedUpStores() {
		newID := h.streamInfo(name).Config.Metadata[bus.StreamIDMetadataKey]
		if newID == "" || !strings.Contains(stop.Outputs["left"], name+" restored under the new stream id "+newID) ||
			!strings.Contains(stop.Outputs["left"], name+" restored with 0 writes") {
			t.Fatalf("verification stop lost %s's id/change account: %+v", name, stop)
		}
	}
	operator := h.deps(writerhold.NewOperator(h.hub, h.host))
	requireStillHeldAndFenced(t, h, operator, run, id, d)
	return id
}

func requireStillHeldAndFenced(t *testing.T, h *heldStore, operator store.Deps, run archivedRun, id string, wantJournal holdrecord.Done) {
	t.Helper()
	requireServingStopped(t, h)
	h.requireReleaseRefused(id)
	if code, _, stderr := h.newEpoch(operator, id); code == 0 || !strings.Contains(stderr, "unresolved") {
		t.Fatalf("new-epoch after verification failure = %d, want unresolved refusal: %s", code, stderr)
	}
	if code, _, stderr := h.restore(operator, run, "--hold", id); code == 0 || !strings.Contains(stderr, "unresolved") {
		t.Fatalf("ordinary restore after verification failure = %d, want unresolved refusal: %s", code, stderr)
	}
	if got := h.journal(id); !reflect.DeepEqual(got, wantJournal) {
		t.Fatalf("failed attempts or waiting altered the journal:\n got=%+v\nwant=%+v", got, wantJournal)
	}
}

func requireServingStopped(t *testing.T, h *heldStore) {
	t.Helper()
	nc, err := nats.Connect(h.s.Cluster.URL(), h.s.ListenerCredential(holdtest.ListenerMachines[0]),
		nats.NoReconnect(), nats.Timeout(10*time.Second))
	if err == nil {
		nc.Close()
		t.Fatal("serving listener was admitted while writers must stay held")
	}
	if !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("serving listener refused for unexpected reason: %v", err)
	}
}

func requireNoVerifyOnlyCommand(t *testing.T, h *heldStore, operator store.Deps, id string) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := store.Command(h.ctx, []string{"verify", "--as", "operator", "--hold", id}, &stdout, &stderr, operator)
	if code != 2 {
		t.Fatalf("verify-only subcommand = %d, want the usage refusal (2): %s%s", code, stdout.String(), stderr.String())
	}
}

func requireRestoreRestartDischargesHold(t *testing.T, h *heldStore, operator store.Deps, run archivedRun, id, stream string, wantLastSeq, wantMsgs uint64) {
	t.Helper()
	requireServingStopped(t, h)
	code, stdout, stderr := h.restoreRestart(operator, run, id)
	if code != 0 || !strings.Contains(stdout, `"event":"`+store.RestoreRunEvent+`"`) {
		t.Fatalf("owned restore-restart = %d:\n%s%s", code, stdout, stderr)
	}
	d := h.journal(id)
	if !d.Complete || holdrecord.UnresolvedRestore(d.Ops) {
		t.Fatalf("restore-restart did not discharge journal: %+v", d)
	}
	info := h.streamInfo(stream)
	if info.Config.Replicas != 3 || info.State.LastSeq != wantLastSeq || info.State.Msgs != wantMsgs {
		t.Fatalf("restarted %s state mismatch: got %+v, want replicas=3 last_seq=%d msgs=%d", stream, info.State, wantLastSeq, wantMsgs)
	}
	h.s.Release(t, id)
}

func (h *heldStore) serverTimestamp(stream string) time.Time {
	h.t.Helper()
	nc, err := h.s.ConnectOperator(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer nc.Close()
	info, found, err := streams.StreamInfo(h.ctx, nc, stream)
	if err != nil || !found || info.TimeStamp.IsZero() {
		h.t.Fatalf("read server timestamp of %s: found=%v info=%+v err=%v", stream, found, info, err)
	}
	return info.TimeStamp
}

func messageDeadlineOn(t *testing.T, uri, stream string, seq uint64, ttl time.Duration) (time.Time, error) {
	t.Helper()
	nc := testnats.Connect(t, uri)
	defer nc.Close()
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		return time.Time{}, err
	}
	msg, err := js.GetMsg(stream, seq)
	if err != nil {
		return time.Time{}, err
	}
	return msg.Time.Add(ttl), nil
}

// evictSequenceOneKeepingConfig uses the harness-only STREAM.PURGE grant to remove sequence 1
// while checking that last_seq and the full jsm StreamConfig stay identical to T_r's reading.
func evictSequenceOneKeepingConfig(t *testing.T, h *heldStore, name string, wantLastSeq uint64) error {
	t.Helper()
	nc, err := h.s.ConnectOperator(h.ctx)
	if err != nil {
		return err
	}
	defer nc.Close()
	mgr, err := jsm.New(nc, jsm.WithTimeout(30*time.Second))
	if err != nil {
		return err
	}
	stream, err := mgr.LoadStream(name)
	if err != nil {
		return err
	}
	before, err := stream.LatestInformation()
	if err != nil {
		return err
	}
	if err := purgeSequenceOne(t, h.s.Cluster.Servers[0], h.s.Keys, name); err != nil {
		return err
	}
	after, err := stream.Information()
	if err != nil {
		return fmt.Errorf("read %s after purge: %w", name, err)
	}
	if after.State.LastSeq != wantLastSeq || after.State.FirstSeq <= 1 || after.State.Msgs != wantLastSeq-1 {
		return fmt.Errorf("purge did not evict sequence 1 while keeping last_seq %d: state=%+v", wantLastSeq, after.State)
	}
	if !reflect.DeepEqual(before.Config, after.Config) {
		return fmt.Errorf("purge drifted %s api.StreamConfig: before=%+v after=%+v", name, before.Config, after.Config)
	}
	return nil
}

// corruptStagedArchiveData appends bytes to the staged snapshot data file under scratchRoot
// after immediate verification passed, forcing postcheck's verifier to report a sha256 mismatch.
func corruptStagedArchiveData(scratchRoot, stream string) (string, error) {
	matches, err := filepath.Glob(filepath.Join(scratchRoot, "envoy-store-restore-*", stream, "snapshot"))
	if err != nil {
		return "", err
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("found %d staged snapshot directories for %s under %s, want 1", len(matches), stream, scratchRoot)
	}
	dataPath, err := jsm.SnapshotDataPath(matches[0])
	if err != nil {
		return "", err
	}
	file, err := os.OpenFile(dataPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write([]byte("tampered-after-restore"))
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return "", errors.Join(writeErr, closeErr)
	}
	return sha256File(dataPath)
}

func sha256File(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// forceAToBToAStepdown moves stream's Raft leader from its current leader A to peer B and back
// to A through a harness-only temporary static-user grant, changing leader_since while keeping
// the leader name identical.
func forceAToBToAStepdown(t *testing.T, h *heldStore, stream string) (string, error) {
	t.Helper()
	nc, err := h.s.ConnectOperator(h.ctx)
	if err != nil {
		return "", err
	}
	defer nc.Close()
	before, found, err := streams.StreamInfo(h.ctx, nc, stream)
	if err != nil || !found || before.Cluster == nil || before.Cluster.Leader == "" || before.Cluster.LeaderSince == nil {
		return "", fmt.Errorf("read initial leader tenure of %s: found=%v info=%+v err=%v", stream, found, before, err)
	}
	a := before.Cluster.Leader
	b := h.s.Cluster.Name((h.s.Cluster.Member(a) + 1) % len(h.s.Cluster.Servers))
	stepdownSubject := "$JS.API.STREAM.LEADER.STEPDOWN." + stream
	err = withHeldStoreHarnessGrant(t, h.s.Cluster.Servers[0], h.s.Keys, stepdownSubject, func(harnessNC *nats.Conn) error {
		for _, target := range []string{b, a} {
			stepdown := func() error {
				return streams.Request(h.ctx, harnessNC, stepdownSubject,
					map[string]any{"placement": map[string]string{"preferred": target}}, nil)
			}
			if err := stepdown(); err != nil {
				return fmt.Errorf("stepdown %s to %s: %w", stream, target, err)
			}
			// A stepdown names a preferred member, but the election can seat another one that is
			// current, as it does under load: ask again, once a leader serves, until target serves.
			testwait.Eventually(t, "serving leader "+target+" on "+stream, func() bool {
				info, ok, readErr := streams.StreamInfo(h.ctx, nc, stream)
				if readErr != nil || !ok || bus.LeaderNotServing(&info.StreamInfo) != "" {
					return false
				}
				if info.Cluster.Leader == target {
					return true
				}
				_ = stepdown()
				return false
			})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	after, found, err := streams.StreamInfo(h.ctx, nc, stream)
	if err != nil || !found || after.Cluster == nil || after.Cluster.Leader != a || after.Cluster.LeaderSince == nil || after.Cluster.LeaderSince.Equal(*before.Cluster.LeaderSince) {
		return "", fmt.Errorf("stepdown did not return %s to leader %s with a new leader_since: before=%+v after=%+v err=%v", stream, a, before.Cluster, after.Cluster, err)
	}
	return a, nil
}

// withHeldStoreHarnessGrant temporarily widens the callout service's static-user permissions on
// member for one harness-only JetStream API subject and always restores member's original config.
func withHeldStoreHarnessGrant(t *testing.T, member *testnats.Server, keys testnats.CalloutKeys, subject string, fn func(*nats.Conn) error) (err error) {
	t.Helper()
	origConfig := member.Config(t)
	serviceEntry := fmt.Sprintf(
		"{ nkey: %q, permissions: { publish: { allow: [%q] }, subscribe: { allow: [%q] } } }",
		keys.ServicePublic, "$SYS._INBOX.>", "$SYS.REQ.USER.AUTH",
	)
	widenedEntry := fmt.Sprintf(
		"{ nkey: %q, permissions: { publish: { allow: [%q, %q] }, subscribe: { allow: [%q, %q] } } }",
		keys.ServicePublic, "$SYS._INBOX.>", subject, "$SYS.REQ.USER.AUTH", "_INBOX.>",
	)
	reloadedConfig := strings.Replace(origConfig, serviceEntry, widenedEntry, 1)
	if reloadedConfig == origConfig {
		return fmt.Errorf("server config did not contain auth service user entry")
	}
	if err := member.Reload(t, reloadedConfig); err != nil {
		return fmt.Errorf("reload member %s with harness grant %s: %w", member.Name(), subject, err)
	}
	defer func() {
		if rerr := member.Reload(t, origConfig); rerr != nil && err == nil {
			err = fmt.Errorf("restore member %s config: %w", member.Name(), rerr)
		}
	}()
	nc, err := testnats.ConnectSeed(t, member.URL(), keys.ServiceSeed)
	if err != nil {
		return fmt.Errorf("connect static user for %s: %w", subject, err)
	}
	defer nc.Close()
	return fn(nc)
}
