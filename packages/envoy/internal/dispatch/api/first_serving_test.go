package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type servingRun struct {
	series *servingSeries
}

func TestAFollowRemovalWaitsForCatchUpOnlyWhereTheNativeRemovalStepIsOn(t *testing.T) {
	run := servingRun{series: newServingSeries(t)}
	t.Run("listener", func(t *testing.T) {
		for _, row := range []struct {
			name string
			run  func(*testing.T)
		}{
			{"case_01", run.case01}, {"case_02", run.case02}, {"case_03", run.case03}, {"case_04", run.case04},
			{"case_05", run.case05}, {"case_06", run.case06}, {"case_07", run.case07}, {"case_08", run.case08},
			{"case_09", run.case09}, {"case_10", run.case10}, {"case_11", run.case11}, {"case_12", run.case12}, {"case_13", run.case13},
			{"case_15", run.case15}, {"case_16", run.case16}, {"case_17", run.case17}, {"case_18", run.case18},
			{"case_19", run.case19}, {"case_20", run.case20}, {"case_21", run.case21}, {"case_22", run.case22},
			{"case_23", run.case23}, {"case_24", run.case24}, {"case_25", run.case25}, {"case_26", run.case26},
			{"case_27", run.case27}, {"case_28", run.case28}, {"case_29", run.case29}, {"case_30", run.case30},
			{"case_31", run.case31}, {"case_32", run.case32}, {"case_34", run.case34}, {"case_35", run.case35},
			{"case_36", run.case36}, {"case_37", run.case37},
			{"case_38", run.case38}, {"case_39", run.case39}, {"case_42", run.case42},
		} {
			t.Run(row.name, func(t *testing.T) {
				run.beside(t)
				started := time.Now()
				t.Cleanup(func() { t.Logf("%s took %s", row.name, time.Since(started).Round(time.Millisecond)) })
				row.run(t)
			})
		}
	})
}

func (r servingRun) beside(t *testing.T) {
	if r.series == nil {
		t.Parallel()
	}
}

type servingFrame struct {
	removalFrame
	rig  *servingRig
	deps Deps
	stop func()
}

type servingOptions struct {
	build      servingBuild
	stepOff    bool
	noListener bool
	sessions   []testnats.SessionContext
}

func newServingFrame(t *testing.T, options servingOptions) *servingFrame {
	t.Helper()
	return newServingFrameOn(t, startServingRig(t, options), !options.stepOff)
}

func newServingFrameOn(t *testing.T, rig *servingRig, stepOn bool) *servingFrame {
	t.Helper()
	database := storetest.Open(t)
	if stepOn {
		writeTurnOnRecord(t, database)
	}
	f := &servingFrame{removalFrame: removalFrame{database: database, logs: &logtest.Buffer{}}, rig: rig}
	f.serve(t, database, stepOn)
	f.key = createTestIssue(t, f.handler, "TEST", "Removal")
	return f
}

func (f *servingFrame) serve(t *testing.T, database *store.Store, stepOn bool) {
	t.Helper()
	user := f.rig.dispatch
	conn, err := envoybus.ConnectNativeRemoval(t.Name(), []string{f.rig.recorder.url}, testnats.SeedOnly(user.Seed), user.InboxPrefix)
	require.NoError(t, err)
	registry := metrics.New()
	handler, deps, served, stop := newStoppableTestServer(t, testServerOptions{
		store: database, envoyURL: f.rig.follows.url, metrics: registry,
		logger:        slog.New(slog.NewTextHandler(f.logs, nil)),
		nativeRemoval: NewBusNativeRemoval(conn, servingIdentity, registry),
	})
	served.deps.Latch = NewLatch(database.Pool, stepOn, true, turnOnRecordCommit, clock.Real(), nil)
	f.handler, f.deps, f.served, f.registry = handler, deps, served, registry
	f.stop = sync.OnceFunc(func() {
		stop()
		conn.Close()
	})
	testcleanup.Add(t, f.stop)
}

func (f *servingFrame) restart(t *testing.T, stepOn bool) {
	t.Helper()
	f.stop()
	f.serve(t, storetest.SecondProcess(t, f.database), stepOn)
}

func (f *servingFrame) bind(t *testing.T, at testnats.SessionContext) {
	t.Helper()
	f.rig.register(t, at, []string{"TEST"}, f.topics()[0])
	f.rig.heartbeat(t, at.SessionID, f.topics()...)
	require.True(t, f.rig.holds(t, at, f.topics()[0]))
	require.NotEmpty(t, f.rig.legacyTopics(t, at.SessionID))
}

func (f *servingFrame) requireUnavailable(t *testing.T, what, session, cause string) {
	t.Helper()
	requireUnavailableAnswer(t, what, f.remove(t, "v1", session), cause)
}

func requireUnavailableAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, cause string) {
	t.Helper()
	requireAnswer(t, what, response, http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	require.Contains(t, response.Body.String(), "(cause "+cause+")", what)
}

func (f *servingFrame) requirePending(t *testing.T, session string) pendingRemoval {
	t.Helper()
	records := f.open(t, session)
	require.Len(t, records, 1, "the pending removals of %s", session)
	require.Empty(t, f.removed(t, session))
	return records[0]
}

func (f *servingFrame) requireRemoved(t *testing.T, session string, times int) subscriptionRemovedPayload {
	t.Helper()
	removed := f.removed(t, session)
	require.Len(t, removed, times, "the subscription.removed events of %s", session)
	require.Empty(t, f.open(t, session), "the pending removals of %s", session)
	for _, event := range removed {
		require.Equal(t, 1, event.NativeRemovalProtocol)
	}
	return removed[times-1]
}

func (f *servingFrame) requireCounts(t *testing.T, noResponders, overdue int64) {
	t.Helper()
	require.Equal(t, noResponders, f.counter(removalUnavailableMetric, `{cause="no_responders"}`), "the 503s that no responders caused")
	require.Equal(t, overdue, f.counter(removalsOverdueMetric, ""), "the removals pending one sweep interval after their answer")
}

func (f *servingFrame) requireCarriesAnswer(t *testing.T, session string, removed subscriptionRemovedPayload) {
	t.Helper()
	change := f.rig.recorder.requireOneChange(t, session)
	result := f.rig.recorder.result(t, change)
	require.Equal(t, change, removed.Change)
	require.Equal(t, &removalAsker{Kind: "person", ID: "alice"}, removed.Asker)
	require.NotNil(t, result.Seq)
	require.Equal(t, result.Seq, removed.Seq)
}

func (f *servingFrame) requireProgressUnpublished(t *testing.T) {
	t.Helper()
	publisher := &recordingOutboxPublisher{}
	runOutboxBeside(t, f.deps, publisher)
	comment := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.key+"/comments", map[string]string{"body": "After the removal."}, "alice")
	require.Equal(t, http.StatusCreated, comment.Code, comment.Body.String())
	published := func() []contracts.Envelope {
		publisher.mu.Lock()
		defer publisher.mu.Unlock()
		return slices.Clone(publisher.items)
	}
	testwait.Until(t, "the outbox to publish the comment made after the removal", func() ([]contracts.Envelope, bool) {
		items := published()
		return items, slices.ContainsFunc(items, func(item contracts.Envelope) bool { return strings.HasSuffix(item.Topic, ".comment.created") })
	})
	for _, item := range published() {
		var event struct {
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal([]byte(item.Payload), &event), "the event published on %s", item.Topic)
		require.NotContains(t, []string{"subscription.remove_legacy_done", "subscription.remove_refused"}, event.Type, "published on %s", item.Topic)
	}
}

func (r servingRun) case01(t *testing.T) {
	at, other := servingContext(t, "ses_case_01", "TEST"), servingContext(t, "ses_case_14", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at, other}})
	t.Run("removal", func(t *testing.T) {
		f.bind(t, at)
		r.series.sample(t, "1", f)
		requireAnswer(t, "the DELETE", f.remove(t, "v1", at.SessionID), http.StatusNoContent, "")
		require.False(t, f.rig.holds(t, at, f.topics()[0]), "the native context follows the topic after the 204")
		f.requireCarriesAnswer(t, at.SessionID, f.requireRemoved(t, at.SessionID, 1))
		f.sweep(t)
		require.Len(t, f.rig.recorder.sent(), 1)
		f.requireCounts(t, 0, 0)
	})

	t.Run("case_14", func(t *testing.T) {
		f.rig.transfer(t, "ses_another", "open")
		f.bind(t, other)
		requireAnswer(t, "case 14's DELETE", f.remove(t, "v1", other.SessionID), http.StatusNoContent, "")
		require.False(t, f.rig.holds(t, other, f.topics()[0]))
		f.requireRemoved(t, other.SessionID, 1)
		require.Empty(t, f.rig.legacyTopics(t, other.SessionID))
		f.requireCounts(t, 0, 0)
	})
}

func (r servingRun) case02(t *testing.T) {
	const session = "ses_case_02"
	f := newServingFrame(t, servingOptions{build: noCatchup})
	f.rig.heartbeat(t, session, f.topics()...)
	r.series.sample(t, "2", f)
	f.requireUnavailable(t, "the DELETE with catch-up absent", session, "no_responders")
	sent := f.rig.recorder.sent()
	require.Len(t, sent, 1)
	f.rig.recorder.requireNoResponders(t, sent[0].removal.Change)
	f.requireCounts(t, 1, 0)
	require.Empty(t, f.rig.legacyTopics(t, session))
	require.Equal(t, sent[0].removal.Change, f.requirePending(t, session).change())

	f.ageAttempts(t)
	f.sweep(t)
	f.requirePending(t, session)
	f.requireCounts(t, 1, 1)
}

func (r servingRun) case03(t *testing.T) {
	at := servingContext(t, "ses_case_03", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	f.rig.stopCatchup(t)
	f.requireUnavailable(t, "the DELETE with catch-up stopped", at.SessionID, "no_responders")
	f.sweep(t)
	require.Len(t, f.rig.recorder.sent(), 2)
	f.requirePending(t, at.SessionID)
	require.True(t, f.rig.holds(t, at, f.topics()[0]))

	f.rig.startCatchup(t)
	f.ageAttempts(t)
	f.sweep(t)
	require.False(t, f.rig.holds(t, at, f.topics()[0]))
	f.requireCarriesAnswer(t, at.SessionID, f.requireRemoved(t, at.SessionID, 1))
	f.requireCounts(t, 1, 0)
}

func (r servingRun) case04(t *testing.T) {
	at := servingContext(t, "ses_case_04", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	f.rig.stopCatchup(t)
	f.requireUnavailable(t, "the DELETE with catch-up stopped", at.SessionID, "no_responders")
	before := len(f.rig.recorder.sent())
	f.restart(t, true)
	f.rig.startCatchup(t)
	f.sweep(t)
	require.False(t, f.rig.holds(t, at, f.topics()[0]))
	f.requireRemoved(t, at.SessionID, 1)
	require.Greater(t, len(f.rig.recorder.sent()), before)
	f.rig.recorder.requireOneChange(t, at.SessionID)
}

func (r servingRun) case05(t *testing.T) {
	at := servingContext(t, "ses_case_05", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	f.rig.follows.refusing(true)
	f.requireUnavailable(t, "the DELETE whose legacy part the listener refuses", at.SessionID, "legacy")
	require.Equal(t, 1, f.rig.follows.asked())
	change := f.requirePending(t, at.SessionID).change()
	require.NotEmpty(t, f.rig.legacyTopics(t, at.SessionID))
	require.Empty(t, f.rig.recorder.sent())

	f.rig.follows.refusing(false)
	f.sweep(t)
	require.Empty(t, f.rig.legacyTopics(t, at.SessionID))
	require.False(t, f.rig.holds(t, at, f.topics()[0]))
	f.requireRemoved(t, at.SessionID, 1)
	require.Equal(t, change, f.rig.recorder.requireOneChange(t, at.SessionID))
	require.Equal(t, 1, f.count(t, "subscription.remove_legacy_done"))
	f.requireProgressUnpublished(t)
}

func (r servingRun) case06(t *testing.T) {
	at := servingContext(t, "ses_case_06", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	f.rig.stopCatchup(t)
	f.requireUnavailable(t, "the first DELETE", at.SessionID, "no_responders")
	require.Empty(t, f.rig.legacyTopics(t, at.SessionID))
	for range 2 {
		f.requireUnavailable(t, "a retry with the legacy follow gone", at.SessionID, "no_responders")
		require.True(t, f.rig.holds(t, at, f.topics()[0]))
		f.requirePending(t, at.SessionID)
	}
	f.rig.recorder.requireOneChange(t, at.SessionID)
}

func (r servingRun) case07(t *testing.T) {
	const session = "ses_case_07"
	f := newServingFrame(t, servingOptions{build: noCatchup, stepOff: true})
	f.rig.heartbeat(t, session, f.topics()...)
	r.series.sample(t, "7", f)
	requireAnswer(t, "the DELETE with the step off", f.remove(t, "v1", session), http.StatusNoContent, "")
	require.Empty(t, f.rig.legacyTopics(t, session))
	f.requireRemoved(t, session, 1)
	f.ageAttempts(t)
	f.sweep(t)
	require.Empty(t, f.rig.recorder.sent())
	f.requireCounts(t, 0, 0)
}
