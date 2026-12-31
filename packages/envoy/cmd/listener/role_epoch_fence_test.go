//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const droppedRenewalLine = "registry dropped a role claim renewal a claim landed under"

func runUnchangedHeartbeatStatedEpochRows(t *testing.T) {
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"a claim of the session's process", unchangedEpochRowOwnClaim},
		{"an adoption between the two heartbeats", unchangedEpochRowAdoption},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func unchangedEpochRowOwnClaim(t *testing.T) {
	const role = "epoch-unchanged-own"
	c := newQuietCauseCase(t, causeRigConfig{})
	registry := c.a.harness.registry
	s := newCauseSession(t, "epoch_unchanged_own", "notifications.team.epoch")
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	claim, err := json.Marshal(map[string]string{"session_id": s.id, "role": role, "client_instance_id": holdingProcess})
	if err != nil {
		t.Fatal(err)
	}
	c.a.postOK(t, "/v1/roles/set", string(claim))
	c.register(t, s, "the registration after the claim of "+role, wantFullPath)
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	before := epochLeaderClaim(t, registry, role)
	if before.HolderSessionID != s.id || before.ClientInstanceID != holdingProcess || before.HolderEpoch() <= 1 {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s, not a claim of %s's process %s at an epoch above 1, so the row tests nothing", before, role, s.id, holdingProcess)
	}
	requireUnchangedHeartbeatRefused(t, c, s, role, before.HolderEpoch()-1, before)
	requireUnchangedHeartbeatRenews(t, c, s, role, before)
}

func unchangedEpochRowAdoption(t *testing.T) {
	const role = "epoch-unchanged-adopted"
	c := newQuietCauseCase(t, causeRigConfig{})
	registry := c.a.harness.registry
	s := newCauseSession(t, "epoch_unchanged_adopted", "notifications.team.epoch")
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	causeClaim(t, c.a, s, role)
	claimed := epochLeaderClaim(t, registry, role)
	if claimed.HolderSessionID != s.id || claimed.ClientInstanceID != "" || claimed.HolderEpoch() == 0 {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s, not a claim of %s naming no process at an epoch, so the row tests nothing", claimed, role, s.id)
	}
	c.register(t, s, "the registration after the claim of "+role+", which adopts it", wantFullPath)
	adopted := epochLeaderClaim(t, registry, role)
	if adopted.HolderSessionID != s.id || adopted.ClientInstanceID != holdingProcess || adopted.HolderEpoch() <= claimed.HolderEpoch() {
		t.Fatalf("UNKNOWN: after the adoption the leader holds %+v for %s, not a claim of %s's process %s at an epoch above %d, so no adoption lies between the heartbeats",
			adopted, role, s.id, holdingProcess, claimed.HolderEpoch())
	}
	c.register(t, s, "the heartbeat that finds the session kept", wantUnchangedPath)
	before := epochLeaderClaim(t, registry, role)
	requireUnchangedHeartbeatRefused(t, c, s, role, claimed.HolderEpoch(), before)
	requireUnchangedHeartbeatRenews(t, c, s, role, before)
}

func requireUnchangedHeartbeatRefused(t *testing.T, c *causeCase, s *causeSession, role string, stated uint64, before store.RoleClaim) {
	t.Helper()
	kept := s.body
	defer func() { s.body = kept }()
	s.body = kept.with("holder_epochs", map[string]uint64{role: stated})
	what := fmt.Sprintf("the unchanged heartbeat stating epoch %d for %s, whose claim carries %d", stated, role, before.HolderEpoch())
	answer, _ := requireHeartbeatRequests(t, c, s, what, statedHeartbeatRequests(t, s.id, holdingProcess, []string{role}, nil))
	if want := []listenerwire.RoleEffectRefusal{{Role: role, Reason: supersededReason}}; !slices.Equal(heartbeatRefusals(t, what, answer), want) {
		t.Errorf("%s answered %s, want role_refusals %+v", what, strings.TrimSpace(answer.raw), want)
	}
	if after := epochLeaderClaim(t, c.a.harness.registry, role); !reflect.DeepEqual(after, before) {
		t.Errorf("after %s the leader holds %+v for %s, want %+v at its revision: a refused renewal writes nothing", what, after, role, before)
	}
}

func requireUnchangedHeartbeatRenews(t *testing.T, c *causeCase, s *causeSession, role string, before store.RoleClaim) {
	t.Helper()
	kept := s.body
	defer func() { s.body = kept }()
	s.body = kept.with("holder_epochs", map[string]uint64{role: before.HolderEpoch()})
	what := fmt.Sprintf("the unchanged heartbeat stating %s's epoch %d", role, before.HolderEpoch())
	answer, _ := requireHeartbeatRequests(t, c, s, what, statedHeartbeatRequests(t, s.id, holdingProcess, nil, []string{role}))
	if refusals := heartbeatRefusals(t, what, answer); refusals != nil || strings.Contains(answer.raw, `"role_refusals"`) {
		t.Errorf("%s answered %s, want no role_refusals", what, strings.TrimSpace(answer.raw))
	}
	if after := epochLeaderClaim(t, c.a.harness.registry, role); after.Revision <= before.Revision || after.HolderSessionID != before.HolderSessionID ||
		after.ClientInstanceID != before.ClientInstanceID || after.HolderEpoch() != before.HolderEpoch() {
		t.Errorf("after %s the leader holds %+v for %s, want %+v renewed: a later revision, the same holder, process and epoch", what, after, role, before)
	}
}

func heartbeatRefusals(t *testing.T, what string, answer subscribeAnswer) []listenerwire.RoleEffectRefusal {
	t.Helper()
	var registered listenerwire.SubscribeResponse
	if err := json.Unmarshal([]byte(answer.raw), &registered); err != nil {
		t.Fatalf("decode the answer to %s: %v: %s", what, err, answer.raw)
	}
	return registered.RoleRefusals
}

// An unchanged heartbeat whose admission fence fails runs the full path in the same request, and
// each path renews the session's claims (store.HolderStatement.JudgedBy). The full path answers each
// refusal the unchanged path made again, with no read of its claim. It weighs every other role the
// heartbeat states an epoch for against the stated epoch, but never refuses the claim that the
// unchanged path's own write sent, told by its session, process, grant and epoch: the request's own
// adoption refuses nothing it stated, also where that write's answer was lost, and a claim granted
// after it is refused as superseded. Each row keeps the session on the unchanged path and fails the fence's
// leader read of the session's known-session record (fenceFailure.heartbeat). Controls: JudgedBy
// keying a renewed role by its name alone renews the later grant with no refusal, and a renewal that
// forgets the claim of a write that ended in an error refuses the adoption whose answer was lost.
func TestAnUnchangedHeartbeatWhoseFenceFailsIsWeighedAgainOnTheFullPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"the request's own adoption refuses nothing it stated", fenceRowOwnAdoption},
		{"the request's own adoption whose answer was lost refuses nothing it stated", fenceRowLostAdoption},
		{"a renewal that failed leaves the epoch to the full path", fenceRowFailedRenewal},
		{"a refusal stays refused", fenceRowRefused},
		{"a claim granted inside the fence's read after the renewal is refused superseded", fenceRowLaterGrant},
		{"a dropped renewal is judged against the claim the full path reads", fenceRowDroppedRenewal},
		{"a full path that fails records no failure of a role the unchanged path renewed", func(t *testing.T) {
			fenceRowFailedFullPath(t, "epoch_renewed_then_failed", 0, false)
		}},
		{"a full path that fails records no failure of a role the unchanged path refused", func(t *testing.T) {
			fenceRowFailedFullPath(t, "epoch_refused_then_failed", 1, true)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

type fenceFailure struct {
	c        *causeCase
	reads    *knownLeaderReads
	registry *store.Registry
	s        *causeSession
	role     string
}

func newFenceFailure(t *testing.T, sessionName, topic, role string) *fenceFailure {
	t.Helper()
	url := testnats.URL(t)
	reads := &knownLeaderReads{}
	c := newCauseCaseOn(t, url, causeRigConfig{knownOptions: []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(reads.wrap)}})
	reads.open(t, url)
	s := newCauseSession(t, sessionName, topic)
	s.body = s.body.with("client_instance_id", holdingProcess)
	return &fenceFailure{c: c, reads: reads, registry: c.a.harness.registry, s: s, role: role}
}

func (f *fenceFailure) claimedByItsProcess(t *testing.T) store.RoleClaim {
	t.Helper()
	f.c.register(t, f.s, "the first registration", wantFullPath)
	awaitPulled(t, f.c.a.consumers, []string{f.s.id})
	claim, err := json.Marshal(map[string]string{"session_id": f.s.id, "role": f.role, "client_instance_id": holdingProcess})
	if err != nil {
		t.Fatal(err)
	}
	f.c.a.postOK(t, "/v1/roles/set", string(claim))
	f.c.fullThenUnchanged(t, f.s, "the session's claim of "+f.role)
	before := epochLeaderClaim(t, f.registry, f.role)
	if before.HolderSessionID != f.s.id || before.ClientInstanceID != holdingProcess || before.HolderEpoch() <= 1 {
		t.Fatalf("UNKNOWN: the leader holds %+v for %s, not a claim of %s's process %s at an epoch above 1, so the row tests nothing", before, f.role, f.s.id, holdingProcess)
	}
	return before
}

func (f *fenceFailure) claimedNamingNoProcess(t *testing.T, standIn string) store.RoleClaim {
	t.Helper()
	f.c.keep(t, f.s)
	return mustStoreUnlanedEpochClaim(t, f.registry, standIn, f.s.id, "", f.role)
}

func (f *fenceFailure) heartbeat(t *testing.T, what string, stated uint64, atRead func(n int)) (subscribeAnswer, []supersededRenewalLogLine) {
	t.Helper()
	return f.heartbeatAnswered(t, what, stated, wantFullPath, atRead)
}

func (f *fenceFailure) heartbeatAnswered(t *testing.T, what string, stated uint64, want causeWant, atRead func(n int)) (subscribeAnswer, []supersededRenewalLogLine) {
	t.Helper()
	var fenced atomic.Bool
	f.reads.arm(f.s.id, func(_ context.Context, n int) error {
		if atRead != nil {
			atRead(n)
		}
		if n != 2 {
			return nil
		}
		fenced.Store(true)
		return errors.New("the fence's leader read failed")
	}, nil)
	fullBefore, unchangedBefore := f.c.a.registrations(t)
	linesBefore := len(supersededRenewalLines(t, f.c.a, f.s.id))

	answer := f.c.registerBody(t, f.s, f.s.body.with("holder_epochs", map[string]uint64{f.role: stated}), what, want)

	f.reads.disarm()
	fullAfter, unchangedAfter := f.c.a.registrations(t)
	if !fenced.Load() || unchangedAfter-unchangedBefore != 1 || fullAfter-fullBefore != 1 {
		t.Fatalf("UNKNOWN: %s failed its fence %t and moved envoy_listener_registrations_total unchanged by %d and full by %d, not an unchanged path whose fence failed and the full path after it, so the row tests nothing",
			what, fenced.Load(), unchangedAfter-unchangedBefore, fullAfter-fullBefore)
	}
	return answer, supersededRenewalLines(t, f.c.a, f.s.id)[linesBefore:]
}

func fenceRowOwnAdoption(t *testing.T) {
	f := newFenceFailure(t, "epoch_judged_once", "notifications.team.judged", "epoch-judged-once")
	before := f.claimedNamingNoProcess(t, "ses_epoch_judged_once_stand_in")
	what := "the heartbeat stating " + f.role + "'s epoch before its adoption, whose fence fails"

	answer, lines := f.heartbeat(t, what, before.HolderEpoch(), nil)

	if refusals := heartbeatRefusals(t, what, answer); slices.ContainsFunc(refusals, func(refusal listenerwire.RoleEffectRefusal) bool { return refusal.Role == f.role }) {
		t.Errorf("%s answered role_refusals %+v, want none for %s: the request's own adoption refuses nothing it stated", what, refusals, f.role)
	}
	if after := epochLeaderClaim(t, f.registry, f.role); after.HolderSessionID != f.s.id || after.ClientInstanceID != holdingProcess || after.HolderEpoch() <= before.HolderEpoch() {
		t.Errorf("after %s the leader holds %+v for %s, want %s's claim naming %s at the epoch its adoption raised above %d", what, after, f.role, f.s.id, holdingProcess, before.HolderEpoch())
	}
	if len(lines) != 0 {
		t.Errorf("%s wrote the lines %q, want none: the request's own adoption refuses nothing it stated", what, lines)
	}
}

type lostClaimWriteAnswer struct {
	jetstream.KeyValue
	role   string
	losing *atomic.Bool
	lost   *atomic.Int64
}

func (kv lostClaimWriteAnswer) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	stored, err := kv.KeyValue.Update(ctx, key, value, revision)
	if err != nil || key != kv.role || !kv.losing.Load() {
		return stored, err
	}
	kv.lost.Add(1)
	return 0, bus.ErrRequestLostWithConnection
}

func fenceRowLostAdoption(t *testing.T) {
	f := newFenceFailure(t, "epoch_lost_adoption", "notifications.team.lost-adoption", "epoch-lost-adoption")
	before := f.claimedNamingNoProcess(t, "ses_epoch_lost_adoption_stand_in")
	var losing atomic.Bool
	var lost atomic.Int64
	swapRegistryRoleHandle(t, f.registry, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(old.Legacy(), lostClaimWriteAnswer{KeyValue: old.WatchHandle(), role: f.role, losing: &losing, lost: &lost}, old.Streams())
	})
	var adopted atomic.Uint64
	what := "the heartbeat stating " + f.role + "'s epoch before its adoption, whose write lands and loses its answer and whose fence fails"

	answer, lines := f.heartbeat(t, what, before.HolderEpoch(), func(n int) {
		losing.Store(n == 1)
		if n == 2 {
			adopted.Store(epochLeaderClaim(t, f.registry, f.role).HolderEpoch())
		}
	})

	if lost.Load() != 1 || adopted.Load() <= before.HolderEpoch() {
		t.Fatalf("UNKNOWN: %s lost %d answers and left the claim at epoch %d before its fence, not one adoption landed above %d with its answer lost, so the row tests nothing", what, lost.Load(), adopted.Load(), before.HolderEpoch())
	}
	if refusals := heartbeatRefusals(t, what, answer); len(refusals) != 0 {
		t.Errorf("%s answered role_refusals %+v, want none: the request's own adoption refuses nothing it stated", what, refusals)
	}
	if after := epochLeaderClaim(t, f.registry, f.role); after.HolderSessionID != f.s.id || after.ClientInstanceID != holdingProcess || after.HolderEpoch() != adopted.Load() {
		t.Errorf("after %s the leader holds %+v for %s, want %s's claim naming %s at the epoch %d its adoption raised", what, after, f.role, f.s.id, holdingProcess, adopted.Load())
	}
	if len(lines) != 0 {
		t.Errorf("%s wrote the lines %q, want none: the request's own adoption refuses nothing it stated", what, lines)
	}
}

type failingClaimLeaderReads struct {
	natsgo.KeyValue
	leader  bus.KeyValue
	role    string
	failing *atomic.Bool
}

var errFailedClaimLeaderRead = errors.New("injected failure of a leader read of the claim")

func (kv failingClaimLeaderReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.role && kv.failing.Load() {
		return nil, errFailedClaimLeaderRead
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func fenceRowFailedRenewal(t *testing.T) {
	f := newFenceFailure(t, "epoch_full_path_judges", "notifications.team.full-path-judges", "epoch-judged-on-the-full-path")
	before := f.claimedByItsProcess(t)
	stated := before.HolderEpoch() - 1
	var failing atomic.Bool
	swapRegistryRoleHandle(t, f.registry, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(failingClaimLeaderReads{KeyValue: old.Legacy(), leader: old, role: f.role, failing: &failing}, old.WatchHandle(), old.Streams())
	})
	failedBefore := f.c.a.logCount(errFailedClaimLeaderRead.Error(), f.s.id)
	what := fmt.Sprintf("the heartbeat stating epoch %d for %s, whose renewal of it and whose fence fail", stated, f.role)

	answer, lines := f.heartbeat(t, what, stated, func(n int) { failing.Store(n == 1) })

	failing.Store(false)
	if failed := f.c.a.logCount(errFailedClaimLeaderRead.Error(), f.s.id) - failedBefore; failed != 1 {
		t.Fatalf("UNKNOWN: %s wrote %d lines naming the failed read of the claim, not an unchanged path whose renewal of %s failed once, so the row tests nothing", what, failed, f.role)
	}
	superseded := []listenerwire.RoleEffectRefusal{{Role: f.role, Reason: supersededReason}}
	if refusals := heartbeatRefusals(t, what, answer); !slices.Equal(refusals, superseded) {
		t.Errorf("%s answered role_refusals %+v, want %+v: the unchanged path judged no epoch for %s, so the full path judges it against the claim at epoch %d", what, refusals, superseded, f.role, before.HolderEpoch())
	}
	if after := epochLeaderClaim(t, f.registry, f.role); after.Revision != before.Revision {
		t.Errorf("after %s the leader holds %+v for %s at revision %d, want the claim it held before at revision %d: the full path renewed a claim whose epoch is later than the one stated", what, after, f.role, after.Revision, before.Revision)
	}
	if len(lines) != 1 || lines[0].Level != "INFO" {
		t.Errorf("%s wrote the lines %q, want one at INFO: the full path's own refusal, which no earlier renewal of the request logged", what, lines)
	}
}

func fenceRowRefused(t *testing.T) {
	f := newFenceFailure(t, "epoch_refused_once", "notifications.team.refused-once", "epoch-refused-once")
	before := f.claimedByItsProcess(t)
	stated := before.HolderEpoch() - 1
	what := fmt.Sprintf("the heartbeat stating epoch %d for %s, whose fence fails", stated, f.role)

	answer, lines := f.heartbeat(t, what, stated, nil)

	superseded := []listenerwire.RoleEffectRefusal{{Role: f.role, Reason: supersededReason}}
	if refusals := heartbeatRefusals(t, what, answer); !slices.Equal(refusals, superseded) {
		t.Errorf("%s answered role_refusals %+v, want %+v: the unchanged path refused %s, and the full path answers that refusal again", what, refusals, superseded, f.role)
	}
	if after := epochLeaderClaim(t, f.registry, f.role); !reflect.DeepEqual(after, before) {
		t.Errorf("after %s the leader holds %+v for %s, want %+v: a refused renewal writes nothing on either path", what, after, f.role, before)
	}
	if len(lines) != 1 || lines[0].Level != "DEBUG" ||
		lines[0].Stated == nil || *lines[0].Stated != stated || lines[0].HolderEpoch == nil || *lines[0].HolderEpoch != before.HolderEpoch() {
		t.Errorf("%s wrote the lines %q, want one at DEBUG, the unchanged path's, carrying stated_holder_epoch %d and holder_epoch %d: the full path answers that path's refusal again and does not log it twice",
			what, lines, stated, before.HolderEpoch())
	}
}

func fenceRowLaterGrant(t *testing.T) {
	const other = "ses_epoch_taken_back_other"
	f := newFenceFailure(t, "epoch_taken_back", "notifications.team.taken-back", "epoch-taken-back-between-passes")
	before := f.claimedByItsProcess(t)
	ctx := testwait.Context(t)
	var takenBack atomic.Pointer[store.RoleClaim]
	what := fmt.Sprintf("the heartbeat stating %s's epoch %d, whose fence fails while the role moves to another session and back", f.role, before.HolderEpoch())

	answer, lines := f.heartbeat(t, what, before.HolderEpoch(), func(n int) {
		if n != 2 {
			return
		}
		if err := grantEpochRole(ctx, f.registry, other, "other-process", f.role); err != nil {
			t.Errorf("grant %s to %s inside the fence's read: %v", f.role, other, err)
			return
		}
		if err := grantEpochRole(ctx, f.registry, f.s.id, holdingProcess, f.role); err != nil {
			t.Errorf("grant %s back to %s inside the fence's read: %v", f.role, f.s.id, err)
			return
		}
		claim, err := f.registry.RoleClaimFromLeader(ctx, f.role)
		if err != nil {
			t.Errorf("read %s's claim from the leader once it was taken back: %v", f.role, err)
			return
		}
		takenBack.Store(&claim)
	})

	back := takenBack.Load()
	if back == nil || back.HolderSessionID != f.s.id || back.HolderEpoch() <= before.HolderEpoch() {
		t.Fatalf("UNKNOWN: inside the fence's read the role was taken back as %+v, not %s's claim at an epoch above %d, so the row tests nothing", back, f.s.id, before.HolderEpoch())
	}
	superseded := []listenerwire.RoleEffectRefusal{{Role: f.role, Reason: supersededReason}}
	if refusals := heartbeatRefusals(t, what, answer); !slices.Equal(refusals, superseded) {
		t.Errorf("%s answered role_refusals %+v, want %+v: the claim the full path reads was granted at epoch %d, after the unchanged path renewed it at %d", what, refusals, superseded, back.HolderEpoch(), before.HolderEpoch())
	}
	if after := epochLeaderClaim(t, f.registry, f.role); !reflect.DeepEqual(after, *back) {
		t.Errorf("after %s the leader holds %+v for %s, want the claim taken back, %+v, at its revision: the full path writes nothing over a grant later than the stated epoch", what, after, f.role, *back)
	}
	if len(lines) != 1 || lines[0].Level != "INFO" ||
		lines[0].Stated == nil || *lines[0].Stated != before.HolderEpoch() || lines[0].HolderEpoch == nil || *lines[0].HolderEpoch != back.HolderEpoch() {
		t.Errorf("%s wrote the lines %q, want one at INFO, the full path's, carrying stated_holder_epoch %d and holder_epoch %d", what, lines, before.HolderEpoch(), back.HolderEpoch())
	}
}

func fenceRowDroppedRenewal(t *testing.T) {
	const role, other = "epoch-dropped-then-taken", "ses_epoch_dropped_other"
	f := newFenceFailure(t, "epoch_dropped", epochLane(role), role)
	before := f.claimedByItsProcess(t)
	ctx := testwait.Context(t)
	var rewriting atomic.Bool
	var rewritten atomic.Uint64
	swapRegistryRoleHandle(t, f.registry, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(claimReadInterleave{KeyValue: old.Legacy(), leader: old, role: f.role, after: func() {
			if !rewriting.CompareAndSwap(true, false) {
				return
			}
			entry, err := old.NewestFromLeader(ctx, f.role)
			if err != nil {
				t.Errorf("read %s's claim to write it again: %v", f.role, err)
				return
			}
			revision, err := old.Legacy().Put(f.role, entry.Value())
			if err != nil {
				t.Errorf("write %s's claim again at its epoch: %v", f.role, err)
				return
			}
			rewritten.Store(revision)
		}}, old.WatchHandle(), old.Streams())
	})
	droppedBefore := f.c.a.logCount(droppedRenewalLine, f.s.id)
	var taken atomic.Pointer[store.RoleClaim]
	what := fmt.Sprintf("the heartbeat stating %s's epoch %d, whose renewal is dropped and whose fence fails while another session takes the role", f.role, before.HolderEpoch())

	answer, lines := f.heartbeat(t, what, before.HolderEpoch(), func(n int) {
		switch n {
		case 1:
			rewriting.Store(true)
		case 2:
			rewriting.Store(false)
			if err := grantEpochRole(ctx, f.registry, other, "other-process", f.role); err != nil {
				t.Errorf("grant %s to %s inside the fence's read: %v", f.role, other, err)
				return
			}
			claim, err := f.registry.RoleClaimFromLeader(ctx, f.role)
			if err != nil {
				t.Errorf("read %s's claim from the leader once %s took it: %v", f.role, other, err)
				return
			}
			taken.Store(&claim)
		}
	})

	took := taken.Load()
	if dropped := f.c.a.logCount(droppedRenewalLine, f.s.id) - droppedBefore; rewritten.Load() == 0 || dropped != 1 || took == nil ||
		took.HolderSessionID != other || took.HolderEpoch() <= before.HolderEpoch() {
		t.Fatalf("UNKNOWN: %s wrote the claim again at revision %d, logged %d dropped renewals, and inside the fence's read left %+v, not one renewal dropped under a write at epoch %d and %s's grant above it, so the row tests nothing",
			what, rewritten.Load(), dropped, took, before.HolderEpoch(), other)
	}
	superseded := []listenerwire.RoleEffectRefusal{{Role: f.role, Reason: supersededReason}}
	if refusals := heartbeatRefusals(t, what, answer); !slices.Equal(refusals, superseded) {
		t.Errorf("%s answered role_refusals %+v, want %+v: the unchanged path landed nothing for %s, so the full path judges it against %s's claim at epoch %d", what, refusals, superseded, f.role, other, took.HolderEpoch())
	}
	if after := epochLeaderClaim(t, f.registry, f.role); !reflect.DeepEqual(after, *took) {
		t.Errorf("after %s the leader holds %+v for %s, want %s's claim %+v at its revision", what, after, f.role, other, *took)
	}
	if len(lines) != 1 || lines[0].Level != "INFO" || lines[0].HolderEpoch == nil || *lines[0].HolderEpoch != took.HolderEpoch() {
		t.Errorf("%s wrote the lines %q, want one at INFO, the full path's, carrying holder_epoch %d", what, lines, took.HolderEpoch())
	}
}

func fenceRowFailedFullPath(t *testing.T, name string, below uint64, superseded bool) {
	f := newFenceFailure(t, name, "notifications.team."+strings.ReplaceAll(name, "_", "-"), strings.ReplaceAll(name, "_", "-"))
	before := f.claimedByItsProcess(t)
	entry := &causeWriteFault{}
	swapSessionHandle(t, f.c.a.deps.consumers, f.c.a.harness.sessions, entry.wrap)
	what := fmt.Sprintf("the heartbeat stating epoch %d for %s, whose fence fails and whose full path cannot write the session's entry", before.HolderEpoch()-below, f.role)

	_, lines := f.heartbeatAnswered(t, what, before.HolderEpoch()-below, causeWant{path: causeFull, status: http.StatusServiceUnavailable}, func(n int) {
		if n == 2 {
			entry.arm(f.s.id, errors.New("injected failure of a session entry write"))
		}
	})

	if entry.takenCount() != 1 {
		t.Fatalf("UNKNOWN: %s met %d refused writes of the session's entry, want 1, so the row tests nothing", what, entry.takenCount())
	}
	after := epochLeaderClaim(t, f.registry, f.role)
	if renewed := after.Revision != before.Revision; renewed == superseded || (len(lines) != 0) != superseded {
		t.Fatalf("UNKNOWN: %s left the claim at revision %d from %d and wrote the lines %q, want its unchanged path to refuse it %t, so the row tests nothing", what, after.Revision, before.Revision, lines, superseded)
	}
	if failure, failed := f.registry.RenewalFailedWithin(f.role, f.s.id, time.Hour); failed {
		t.Errorf("%s recorded a failed renewal of %s: %v; want none, since the unchanged path renewed or refused it", what, f.role, failure.Err)
	}
}

func TestAKeptRegistrationHoldsNoStatedHolderEpochs(t *testing.T) {
	t.Parallel()
	f := newFenceFailure(t, "epoch_kept_registration", "notifications.team.kept-registration", "epoch-kept-registration")
	before := f.claimedByItsProcess(t)
	f.s.body = f.s.body.with("title", "a title that sends the heartbeat to the full path")

	f.c.registerBody(t, f.s, f.s.body.with("holder_epochs", map[string]uint64{f.role: before.HolderEpoch()}), "the full registration stating "+f.role+"'s epoch", wantFullPath)

	kept, _ := f.c.a.deps.consumers.registrations.get(f.s.id)
	if kept == nil {
		t.Fatalf("UNKNOWN: the listener keeps no registration of %s, so the test proves nothing", f.s.id)
	}
	if kept.body.HolderEpochs != nil {
		t.Errorf("the kept registration of %s holds the stated epochs %v, want none: no later request reads them", f.s.id, kept.body.HolderEpochs)
	}
	f.c.registerBody(t, f.s, f.s.body.with("holder_epochs", map[string]uint64{f.role: before.HolderEpoch()}), "the heartbeat after it stating the same epoch", wantUnchangedPath)
}

type supersededRenewalLogLine struct {
	raw         string
	Level       string  `json:"level"`
	Stated      *uint64 `json:"stated_holder_epoch"`
	HolderEpoch *uint64 `json:"holder_epoch"`
}

func (l supersededRenewalLogLine) String() string { return l.raw }

func supersededRenewalLines(t *testing.T, rig *causeRig, sessionID string) []supersededRenewalLogLine {
	t.Helper()
	var lines []supersededRenewalLogLine
	for entry := range strings.Lines(rig.harness.logs.String()) {
		if !strings.Contains(entry, supersededRenewalLine) || !strings.Contains(entry, sessionID) {
			continue
		}
		line := supersededRenewalLogLine{raw: strings.TrimSpace(entry)}
		if err := json.Unmarshal([]byte(entry), &line); err != nil {
			t.Fatalf("decode the listener's line %s: %v", entry, err)
		}
		lines = append(lines, line)
	}
	return lines
}
