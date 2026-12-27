package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const servingUnreadableMetric = "envoy_unreadable_subject_total"

const servingUnreadableLabels = `{stream="` + servingTransfersStream + `",writer="dispatch"}`

const servingTransferReadFailed = "dispatch: a follow removal's transfer read failed; the removal stays pending"

func (r servingRun) case10(t *testing.T) {
	at := servingContext(t, "ses_case_10", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	f.rig.transfer(t, at.SessionID, native.TransferOpen)
	f.requireUnavailable(t, "the DELETE while the transfer is open", at.SessionID, "transfer")
	f.sweep(t)
	change := f.requirePending(t, at.SessionID).change()
	require.Empty(t, f.rig.recorder.sent())
	require.NotContains(t, f.logs.String(), servingTransferReadFailed)

	f.rig.transfer(t, at.SessionID, native.TransferActivated)
	f.sweep(t)
	require.Equal(t, change, f.rig.recorder.requireOneChange(t, at.SessionID))
	require.False(t, f.rig.holds(t, at, f.topics()[0]))
	f.requireRemoved(t, at.SessionID, 1)
}

func (r servingRun) case11(t *testing.T) {
	at := servingContext(t, "ses_case_11", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	reached, opened := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.rig.follows.answering(func(ctx context.Context) int {
		once.Do(func() { close(reached) })
		select {
		case <-opened:
			return 0
		case <-ctx.Done():
			return http.StatusServiceUnavailable
		}
	})
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- f.remove(t, "v1", at.SessionID) }()
	testwait.Receive(t, "the DELETE's legacy write to reach the listener's route", reached)
	f.rig.transfer(t, at.SessionID, native.TransferOpen)
	close(opened)
	requireUnavailableAnswer(t, "the DELETE whose transfer opened after its legacy write", awaitResponse(t, answers), "transfer")
	require.Empty(t, f.rig.legacyTopics(t, at.SessionID))
	change := f.requirePending(t, at.SessionID).change()

	f.requireUnavailable(t, "a retry while the transfer is open", at.SessionID, "transfer")
	require.Empty(t, f.rig.recorder.sent())
	require.NotContains(t, f.logs.String(), servingTransferReadFailed)
	f.rig.transfer(t, at.SessionID, native.TransferActivated)
	requireAnswer(t, "a retry once the transfer is activated", f.remove(t, "v1", at.SessionID), http.StatusNoContent, "")
	require.Equal(t, change, f.rig.recorder.requireOneChange(t, at.SessionID))
	require.False(t, f.rig.holds(t, at, f.topics()[0]))
	f.requireRemoved(t, at.SessionID, 1)
}

func (r servingRun) case16(t *testing.T) {
	t.Run("row_1", func(t *testing.T) {
		r.beside(t)
		const session = "ses_case_16"
		require.NotEqual(t, 0, os.Geteuid(), "a block that its leader cannot open needs an unprivileged process")
		cluster := testnats.StartCluster(t, 3)
		admin := testnats.Connect(t, cluster.URLs()[0])
		bucket := cluster.CreateKeyValue(t, admin, &nats.KeyValueConfig{Bucket: native.TransfersBucket, Replicas: 3, MaxBytes: 100_000})
		data, err := native.EncodeTransfer(servingTransfer(session, native.TransferActivated))
		require.NoError(t, err)
		key, err := native.TransferKey(session)
		require.NoError(t, err)
		_, err = bucket.Put(key, data)
		require.NoError(t, err)
		var last uint64
		for range 4 {
			last, err = bucket.Put("filler", make([]byte, 10_000))
			require.NoError(t, err)
		}
		const leader = 2
		cluster.AwaitStreamStored(t, "$G", servingTransfersStream, 3, last)
		block := filepath.Join(cluster.Servers[leader].StoreDir(), "jetstream", "$G", "streams", servingTransfersStream, "msgs", "1.blk")
		_, err = os.Stat(filepath.Join(filepath.Dir(block), "2.blk"))
		require.NoError(t, err, "the session's key shares its block with the newest write")
		cluster.Servers[leader].Stop(t)
		require.NoError(t, os.Chmod(block, 0))
		t.Cleanup(func() { require.NoError(t, os.Chmod(block, 0o640)) })
		cluster.Servers[leader].Start(t)
		cluster.AwaitReady(t)
		cluster.AwaitStreamStored(t, "$G", servingTransfersStream, 3, last)
		cluster.MoveStreamLeader(t, servingTransfersStream, leader)

		f := newServingFrameOn(t, startServingRigOn(t, cluster.URLs()[0], testnats.CatchupUser{}), true)
		f.rig.heartbeat(t, session, f.topics()...)
		require.Zero(t, f.counter(servingUnreadableMetric, servingUnreadableLabels))
		const requests = 12
		for asked := range requests {
			f.requireUnavailable(t, "a DELETE whose transfer key the leader cannot read", session, "transfer")
			require.Equal(t, int64(asked+1), f.counter(servingUnreadableMetric, servingUnreadableLabels))
			f.requirePending(t, session)
			require.Zero(t, f.count(t, "subscription.remove_legacy_done"))
		}
		require.Empty(t, f.rig.recorder.sent())
		require.Contains(t, f.logs.String(), servingTransferReadFailed)
	})
	t.Run("row_2", func(t *testing.T) {
		r.beside(t)
		at := servingContext(t, "ses_case_16_deleted", "TEST")
		f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
		f.bind(t, at)
		f.rig.transfer(t, at.SessionID, native.TransferActivated)
		key, err := native.TransferKey(at.SessionID)
		require.NoError(t, err)
		transfers, err := f.rig.operatorJetStream(t).KeyValue(testnats.Context(t), native.TransfersBucket)
		require.NoError(t, err)
		require.NoError(t, transfers.Delete(testnats.Context(t), key))

		requireAnswer(t, "the DELETE under a delete marker", f.remove(t, "v1", at.SessionID), http.StatusNoContent, "")
		require.Empty(t, f.rig.legacyTopics(t, at.SessionID))
		require.False(t, f.rig.holds(t, at, f.topics()[0]))
		f.requireRemoved(t, at.SessionID, 1)
		require.Zero(t, f.counter(servingUnreadableMetric, servingUnreadableLabels))
	})
}

func (r servingRun) case21(t *testing.T) {
	rows := []struct {
		state native.TransferState
		route string
	}{
		{"", "legacy"}, {native.TransferAborted, "legacy"},
		{native.TransferPrepared, "unavailable"}, {native.TransferCommitted, "unavailable"}, {native.TransferOpen, "unavailable"},
		{native.TransferActivated, "catch-up"},
	}
	var sessions []testnats.SessionContext
	for _, row := range rows {
		sessions = append(sessions, servingContext(t, "ses_case_21_"+string(row.state), "TEST"))
	}
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: sessions})
	for i, row := range rows {
		at := sessions[i]
		f.bind(t, at)
		if row.state != "" {
			f.rig.transfer(t, at.SessionID, row.state)
		}
		legacy := f.rig.follows.asked()
		if row.route == "unavailable" {
			f.requireUnavailable(t, "the DELETE under "+string(row.state), at.SessionID, "transfer")
			f.requirePending(t, at.SessionID)
			require.Empty(t, f.rig.recorder.sentFor(at.SessionID), "under %s", row.state)
			require.Equal(t, legacy, f.rig.follows.asked(), "under %s", row.state)
			require.True(t, f.rig.holds(t, at, f.topics()[0]))
			require.NotContains(t, f.logs.String(), servingTransferReadFailed)
			continue
		}
		requireAnswer(t, "the DELETE under "+string(row.state), f.remove(t, "v1", at.SessionID), http.StatusNoContent, "")
		f.requireRemoved(t, at.SessionID, 1)
		require.Len(t, f.rig.recorder.sentFor(at.SessionID), 1, "under %s", row.state)
		require.False(t, f.rig.holds(t, at, f.topics()[0]), "under %s", row.state)
		if row.route == "legacy" {
			require.Equal(t, legacy+1, f.rig.follows.asked(), "under %s", row.state)
			require.Empty(t, f.rig.legacyTopics(t, at.SessionID))
		} else {
			require.Equal(t, legacy, f.rig.follows.asked(), "a legacy removal reached the listener under activated")
		}
	}
}

func (r servingRun) case22(t *testing.T) {
	f := newServingFrame(t, servingOptions{build: noCatchup})
	seen := f.rig.createTransfers(t)
	f.sweep(t)
	sighting := func() time.Time {
		t.Helper()
		created, err := f.served.transfersSighting(t.Context())
		require.NoError(t, err)
		require.NotNil(t, created, "the sweep recorded no sighting of the transfer bucket")
		return *created
	}
	require.True(t, seen.Truncate(time.Microsecond).Equal(sighting()))
	unavailable := func(session string, overdue int64) {
		t.Helper()
		f.rig.heartbeat(t, session, f.topics()...)
		f.requireUnavailable(t, "the DELETE", session, "transfer_bucket")
		f.ageAttempts(t)
		f.sweep(t)
		f.requireCounts(t, 0, overdue)
		f.requirePending(t, session)
		f.restart(t, true)
		require.True(t, seen.Truncate(time.Microsecond).Equal(sighting()))
		f.requireUnavailable(t, "the DELETE after a restart", session, "transfer_bucket")
		f.requirePending(t, session)
		require.NotEmpty(t, f.rig.legacyTopics(t, session))
		require.Empty(t, f.rig.recorder.sent())
	}
	f.rig.deleteTransfers(t)
	unavailable("ses_case_22_deleted", 1)
	require.False(t, seen.Equal(f.rig.createTransfers(t)))
	unavailable("ses_case_22_recreated", 1)

	const restored = "ses_case_22_restored"
	f.rig.transfer(t, restored, native.TransferActivated)
	f.rig.heartbeat(t, restored, f.topics()...)
	f.requireUnavailable(t, "the DELETE before the command", restored, "transfer_bucket")
	code, output := runServingDispatch(t, map[string]string{
		"DATABASE_URL": f.database.Pool.Config().ConnString(), "NATS_URLS": f.rig.cluster.URLs()[0], "NATS_NKEY_SEED": f.rig.dispatch.Seed,
		"ENVOY_MACHINE_ID": servingIdentity, "DISPATCH_INBOX_PREFIX": f.rig.dispatch.InboxPrefix,
	}, "transfers-sighting-record")
	require.Zero(t, code, output)
	legacy := f.rig.follows.asked()
	f.requireUnavailable(t, "the DELETE after the command", restored, "no_responders")
	require.Len(t, f.rig.recorder.sentFor(restored), 1)
	require.Equal(t, legacy, f.rig.follows.asked(), "the restored activated state still ran the legacy part")
	require.NotEmpty(t, f.rig.legacyTopics(t, restored))
}

func servingGrant(t *testing.T, lacked ...string) natsgrant.Permissions {
	t.Helper()
	grant := natsgrant.Dispatch(servingIdentity)
	for _, subject := range lacked {
		require.Contains(t, grant.Publish, subject)
	}
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(subject string) bool { return slices.Contains(lacked, subject) })
	inbox, err := listenerwire.CatchupDispatchReplyPrefix(servingIdentity)
	require.NoError(t, err)
	grant.Subscribe = append(slices.Clone(grant.Subscribe), inbox+".>")
	return grant
}

func (r servingRun) case39(t *testing.T) {
	info, get := "$JS.API.STREAM.INFO."+servingTransfersStream, "$JS.API.STREAM.MSG.GET."+servingTransfersStream
	t.Run("healthz_without_the_message_row", func(t *testing.T) {
		r.beside(t)
		database := storetest.Open(t)
		writeTurnOnRecord(t, database)
		_, environment := startGrantedServingBus(t, get)
		startServingProcess(t, database, "on", environment).requireProbes(t, "permitted", "refused")
	})
	for _, row := range []struct {
		name   string
		lacked []string
	}{{"without_the_message_row", []string{get}}, {"without_both_rows", []string{info, get}}} {
		t.Run(row.name, func(t *testing.T) {
			r.beside(t)
			const session = "ses_case_39"
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: prefixServerGrant(servingGrant(t, row.lacked...))})
			bucket := testnats.CreateKeyValueOn(t, testnats.Connect(t, server.AdminURL), &nats.KeyValueConfig{Bucket: native.TransfersBucket})
			data, err := native.EncodeTransfer(servingTransfer(session, native.TransferActivated))
			require.NoError(t, err)
			key, err := native.TransferKey(session)
			require.NoError(t, err)
			_, err = bucket.Put(key, data)
			require.NoError(t, err)

			f := newServingFrameOn(t, startServingRigOn(t, server.URL(), testnats.CatchupUser{Seed: seed, Public: public}), true)
			f.rig.heartbeat(t, session, f.topics()...)
			f.requireUnavailable(t, "the DELETE", session, "transfer")
			f.requirePending(t, session)
			require.Zero(t, f.rig.follows.asked())
			require.NotEmpty(t, f.rig.legacyTopics(t, session))
			require.Zero(t, f.count(t, "subscription.remove_legacy_done"))
			require.Empty(t, f.rig.recorder.sent())
			refused := `Publish Violation - Subject "` + row.lacked[0] + `"`
			logged := testwait.Until(t, "NATS to log the refused transfer read", func() (string, bool) {
				log := server.Log()
				return log, strings.Contains(log, refused)
			})
			require.NotContains(t, logged, "Subscription Violation")
			require.Contains(t, f.logs.String(), servingTransferReadFailed)
		})
	}
}
