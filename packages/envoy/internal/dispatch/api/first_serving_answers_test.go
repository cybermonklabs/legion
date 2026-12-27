package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func badRequestResponder(t *testing.T, rig *servingRig) {
	t.Helper()
	conn := rig.cluster.Connect(t, 0, rig.cluster.Operator)
	_, err := conn.Subscribe(rig.unfollow, func(msg *nats.Msg) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowRequest](msg.Data)
		if err != nil {
			t.Error(err)
			return
		}
		replyUnfollow(t, msg, req, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest})
	})
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
}

func (f *servingFrame) requireRefusedEvent(t *testing.T, code string) {
	t.Helper()
	var requestID int64
	require.NoError(t, f.database.Pool.QueryRow(t.Context(), `
		select id from events where issue_key = $1 and type = 'subscription.remove_requested' order by id desc limit 1`, f.key).Scan(&requestID))
	var raw []byte
	require.NoError(t, f.database.Pool.QueryRow(t.Context(), `
		select payload from events where issue_key = $1 and type = 'subscription.remove_refused' order by id desc limit 1`, f.key).Scan(&raw))
	var payload subscriptionRemoveRefusedPayload
	require.NoError(t, json.Unmarshal(raw, &payload))
	require.Equal(t, requestID, payload.RequestEventID)
	require.Equal(t, code, payload.Code)
}

func (r servingRun) case17(t *testing.T) {
	const session = "ses_case_17"
	f := newServingFrame(t, servingOptions{build: noCatchup})
	badRequestResponder(t, f.rig)
	f.rig.heartbeat(t, session, f.topics()...)
	r.series.sample(t, "17", f)
	requireAnswer(t, "the DELETE catch-up refuses bad_request", f.remove(t, "v1", session), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	f.requireRefusedEvent(t, "bad_request")
	require.Equal(t, int64(1), f.counter(removalsRefusedMetric, `{code="bad_request"}`))
	require.Empty(t, f.open(t, session))
	require.Zero(t, f.count(t, "subscription.removed"))
	f.sweep(t)
	require.Len(t, f.rig.recorder.sent(), 1)
	f.requireProgressUnpublished(t)
}

func (r servingRun) case19(t *testing.T) {
	at := servingContext(t, "ses_case_19", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	oldForm := issueSubscriberBase(f.key) + ".>"
	projectForm := strings.TrimSuffix(contracts.DispatchIssueSubject("TEST", f.key, ""), ".") + ".>"
	require.NotEqual(t, oldForm, projectForm)
	f.rig.register(t, at, []string{"TEST"}, projectForm)
	f.rig.heartbeat(t, at.SessionID, oldForm)

	requireAnswer(t, "the DELETE matching old and project forms", f.remove(t, "v1", at.SessionID), http.StatusNoContent, "")
	change := f.rig.recorder.requireOneChange(t, at.SessionID)
	require.Equal(t, uint64(1), f.rig.recorder.result(t, change).Contexts)
	require.False(t, f.rig.holds(t, at, projectForm))
	f.requireRemoved(t, at.SessionID, 1)
}

func (r servingRun) case20(t *testing.T) {
	const session = "ses_case_20"
	f := newServingFrame(t, servingOptions{build: noCatchup})
	badRequestResponder(t, f.rig)
	f.rig.heartbeat(t, session, f.topics()...)
	requireAnswer(t, "the first refused DELETE", f.remove(t, "v1", session), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	require.Equal(t, 1, f.count(t, "subscription.remove_refused"))
	f.requireRefusedEvent(t, "bad_request")

	second := f.remove(t, "v1", session)
	require.NotEqual(t, http.StatusNotFound, second.Code)
	requireAnswer(t, "the second DELETE after refusal", second, http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
	require.Equal(t, 2, f.count(t, "subscription.remove_requested"))
	f.requireRefusedEvent(t, "bad_request")
	sent := f.rig.recorder.sentFor(session)
	require.Len(t, sent, 2)
	require.NotEqual(t, sent[0].removal.Change, sent[1].removal.Change)
}

func (r servingRun) case24(t *testing.T) {
	at := servingContext(t, "ses_case_24", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.rig.register(t, at, []string{"TEST"}, f.topics()[0])
	require.Empty(t, f.rig.legacyTopics(t, at.SessionID))
	requireAnswer(t, "the DELETE with no legacy follow", f.remove(t, "v1", at.SessionID), http.StatusNoContent, "")
	require.False(t, f.rig.holds(t, at, f.topics()[0]))
	removed := f.requireRemoved(t, at.SessionID, 1)
	f.requireCarriesAnswer(t, at.SessionID, removed)
	for _, form := range contracts.TopicForms(f.topics()[0]) {
		require.Contains(t, removed.Topics, form)
	}
}

func (r servingRun) case25(t *testing.T) {
	at := servingContext(t, "ses_case_25", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	const otherTopic = "notifications.dispatch.issue.TEST-999.>"
	f.rig.register(t, at, []string{"TEST"}, otherTopic)
	f.rig.heartbeat(t, at.SessionID, otherTopic)

	requireAnswer(t, "the DELETE matching no follow of this issue", f.remove(t, "v1", at.SessionID), http.StatusNotFound, apicode.SubscriberNotFound.Name())
	require.Equal(t, 1, f.count(t, "subscription.remove_requested"))
	change := f.rig.recorder.requireOneChange(t, at.SessionID)
	require.Zero(t, f.rig.recorder.result(t, change).Contexts)
	f.requireRemoved(t, at.SessionID, 1)
	f.sweep(t)
	require.Len(t, f.rig.recorder.sent(), 1)
}

func (r servingRun) case26(t *testing.T) {
	at := servingContext(t, "ses_case_26", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.rig.register(t, at, []string{"TEST"}, f.topics()[0])
	f.rig.stopCatchup(t)
	f.requireUnavailable(t, "the DELETE with no legacy follow and catch-up absent", at.SessionID, "no_responders")
	sent := f.rig.recorder.sent()
	require.Len(t, sent, 1)
	f.rig.recorder.requireNoResponders(t, sent[0].removal.Change)
	f.requirePending(t, at.SessionID)

	f.rig.startCatchup(t)
	f.sweep(t)
	require.False(t, f.rig.holds(t, at, f.topics()[0]))
	f.requireRemoved(t, at.SessionID, 1)
	f.rig.recorder.requireOneChange(t, at.SessionID)
}

func (r servingRun) case30(t *testing.T) {
	t.Run("row_2", func(t *testing.T) {
		const session = "ses_case_30"
		f := newServingFrame(t, servingOptions{build: noCatchup, stepOff: true})
		unproven := personalTokenHolding(t, f.database)
		f.rig.heartbeat(t, session, f.topics()...)
		f.rig.follows.refusing(true)
		path := "/api/v1/issues/" + f.key + "/subscribers/" + session
		refused := agentRequest(t, f.handler, http.MethodDelete, path, namingSession(session, nil), unproven)
		requireAnswer(t, "the step-off DELETE by an unproven credential", refused, http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
		require.Contains(t, refused.Body.String(), "POST /v1/interests/unsubscribe returned 503")
		require.Equal(t, 1, f.rig.follows.asked())
		f.requirePending(t, session)

		f.rig.follows.refusing(false)
		writeTurnOnRecord(t, f.database)
		f.restart(t, true)
		r.series.sample(t, "30", f)
		f.sweep(t)
		f.requireRefusedEvent(t, apicode.OAuthScopeRequired.Name())
		require.Equal(t, int64(1), f.counter(removalsRefusedMetric, `{code="OAUTH_SCOPE_REQUIRED"}`))
		require.Empty(t, f.open(t, session))
		require.Empty(t, f.rig.recorder.sent())
		require.Subset(t, f.rig.legacyTopics(t, session), f.topics())
		f.requireCounts(t, 0, 0)
	})
}

func (r servingRun) case31(t *testing.T) {
	c1 := servingContext(t, "ses_case_31_1", "TEST")
	c2a, c2b := servingContext(t, "ses_case_31_2", "TEST"), servingContext(t, "ses_case_31_2", "OTHER", "TEST")
	c3 := servingContext(t, "ses_case_31_3", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{c1, c2a, c2b, c3}})

	t.Run("row_1", func(t *testing.T) {
		f.bind(t, c1)
		requireAnswer(t, "the first DELETE", f.remove(t, "v1", c1.SessionID), http.StatusNoContent, "")
		require.False(t, f.rig.holds(t, c1, f.topics()[0]))
		f.requireRemoved(t, c1.SessionID, 1)

		requireAnswer(t, "the repeated DELETE", f.remove(t, "v1", c1.SessionID), http.StatusNotFound, apicode.SubscriberNotFound.Name())
		sent := f.rig.recorder.sentFor(c1.SessionID)
		require.Len(t, sent, 2)
		require.NotEqual(t, sent[0].removal.Change, sent[1].removal.Change)
		require.Zero(t, f.rig.recorder.result(t, sent[1].removal.Change).Contexts)
		f.requireRemoved(t, c1.SessionID, 2)
	})
	t.Run("row_2", func(t *testing.T) {
		f.bind(t, c2a)
		requireAnswer(t, "the first DELETE", f.remove(t, "v1", c2a.SessionID), http.StatusNoContent, "")
		f.rig.register(t, c2b, []string{"OTHER", "TEST"})
		f.rig.follow(t, c2b, f.topics()[0])
		require.Empty(t, f.rig.legacyTopics(t, c2a.SessionID))

		requireAnswer(t, "the repeated DELETE after a new native follow", f.remove(t, "v1", c2a.SessionID), http.StatusNoContent, "")
		sent := f.rig.recorder.sentFor(c2a.SessionID)
		require.Len(t, sent, 2)
		require.NotEqual(t, sent[0].removal.Change, sent[1].removal.Change)
		require.Equal(t, uint64(1), f.rig.recorder.result(t, sent[1].removal.Change).Contexts)
		require.False(t, f.rig.holds(t, c2b, f.topics()[0]))
		f.requireRemoved(t, c2a.SessionID, 2)
	})
	t.Run("row_3", func(t *testing.T) {
		f.bind(t, c3)
		requireAnswer(t, "the first DELETE", f.remove(t, "v1", c3.SessionID), http.StatusNoContent, "")
		f.rig.heartbeat(t, c3.SessionID, f.topics()...)
		f.rig.lapse(t, c3.SessionID, f.topics()...)

		requireAnswer(t, "the repeated DELETE after a lapsed follow", f.remove(t, "v1", c3.SessionID), http.StatusNotFound, apicode.SubscriberNotFound.Name())
		sent := f.rig.recorder.sentFor(c3.SessionID)
		require.Len(t, sent, 2)
		require.Zero(t, f.rig.recorder.result(t, sent[1].removal.Change).Contexts)
		removed := f.requireRemoved(t, c3.SessionID, 2)
		require.Subset(t, removed.Topics, f.topics())
	})
}

func (r servingRun) case32(t *testing.T) {
	t.Run("row_1_3_4", func(t *testing.T) {
		r.beside(t)
		f := newServingFrame(t, servingOptions{build: shippedCatchup})
		const colon = "legion-daemon:INFRA"
		requireAnswer(t, "a session id catch-up refuses not_native",
			dispatchRequest(t, f.handler, http.MethodDelete, "/api/v1/issues/"+f.key+"/subscribers/"+url.PathEscape(colon), nil, "alice"),
			http.StatusNotFound, apicode.SubscriberNotFound.Name())
		change := f.rig.recorder.requireOneChange(t, colon)
		require.True(t, slices.ContainsFunc(f.rig.recorder.returned(), func(answer recordedAnswer) bool {
			if answer.change != change || answer.noResponders {
				return false
			}
			decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupDispatchUnfollowAnswer](answer.body)
			return err == nil && decoded.Refusal != nil && decoded.Refusal.Code == listenerwire.CatchupRefusalNotNative
		}))
		f.requireRemoved(t, colon, 1)

		tooLong := strings.Repeat("s", native.NativeSessionIDMaxBytes+1)
		before := len(f.rig.recorder.sent())
		requested := f.count(t, "subscription.remove_requested")
		for _, row := range []struct{ segment, code string }{
			{tooLong, "INVALID_SESSION_ID"}, {"ses%01bad", "INVALID_SESSION_ID"}, {"ses%FFbad", "INVALID_UTF8"},
		} {
			for _, version := range []string{"v1", "v2"} {
				response := dispatchRequest(t, f.handler, http.MethodDelete, "/api/"+version+"/issues/"+f.key+"/subscribers/"+row.segment, nil, "alice")
				requireAnswer(t, version+" "+row.segment, response, http.StatusBadRequest, row.code)
			}
		}
		require.Equal(t, requested, f.count(t, "subscription.remove_requested"))
		require.Len(t, f.rig.recorder.sent(), before)

		off := newServingFrameOn(t, f.rig, false)
		for _, version := range []string{"v1", "v2"} {
			requireAnswer(t, "1,906-byte id with the step off",
				dispatchRequest(t, off.handler, http.MethodDelete, "/api/"+version+"/issues/"+off.key+"/subscribers/"+tooLong, nil, "alice"),
				http.StatusNotFound, apicode.SubscriberNotFound.Name())
		}
		require.Len(t, f.rig.recorder.sent(), before)
	})
	t.Run("row_2", func(t *testing.T) {
		r.beside(t)
		longest := "ses_" + strings.Repeat("s", native.NativeSessionIDMaxBytes-len("ses_"))
		at := servingContext(t, longest, "TEST")
		f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
		f.rig.register(t, at, []string{"TEST"}, f.topics()[0])
		requireAnswer(t, "a session id of NativeSessionIDMaxBytes", f.remove(t, "v1", longest), http.StatusNoContent, "")
		require.False(t, f.rig.holds(t, at, f.topics()[0]))
		f.requireRemoved(t, longest, 1)
	})
	t.Run("row_5", func(t *testing.T) {
		r.beside(t)
		r.case32EmptySegment(t)
	})
}

func (r servingRun) case36(t *testing.T) {
	t.Run("row_1", func(t *testing.T) {
		r.beside(t)
		at := servingContext(t, "ses_case_36_1", "TEST")
		f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
		f.bind(t, at)
		f.rig.stopCatchup(t)
		requireUnavailableAnswer(t, "first keyed DELETE", f.keyedRemoval(t, at.SessionID, "k1"), "no_responders")
		again := f.keyedRemoval(t, at.SessionID, "k1")
		requireUnavailableAnswer(t, "repeat while catch-up is stopped", again, "no_responders")
		require.True(t, replayed(again))
		f.requirePending(t, at.SessionID)

		f.rig.startCatchup(t)
		done := f.keyedRemoval(t, at.SessionID, "k1")
		requireAnswer(t, "repeat once catch-up answers", done, http.StatusNoContent, "")
		require.True(t, replayed(done))
		require.False(t, f.rig.holds(t, at, f.topics()[0]))
		f.requireRemoved(t, at.SessionID, 1)
	})
	t.Run("row_2", func(t *testing.T) {
		r.beside(t)
		const session = "ses_case_36_2"
		f := newServingFrame(t, servingOptions{build: noCatchup})
		badRequestResponder(t, f.rig)
		f.rig.heartbeat(t, session, f.topics()...)
		requireAnswer(t, "first refused keyed DELETE", f.keyedRemoval(t, session, "k2"), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
		f.requireRefusedEvent(t, "bad_request")
		again := f.keyedRemoval(t, session, "k2")
		requireAnswer(t, "repeat after bad_request refusal", again, http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
		require.True(t, replayed(again))
		require.Len(t, f.rig.recorder.sentFor(session), 1)
	})
	t.Run("row_3", func(t *testing.T) {
		r.beside(t)
		const session = "ses_case_36_3"
		f := newServingFrame(t, servingOptions{build: noCatchup, stepOff: true})
		f.rig.heartbeat(t, session, f.topics()...)
		f.rig.follows.refusing(true)
		refused := f.keyedRemoval(t, session, "k3")
		requireAnswer(t, "step-off refused keyed DELETE", refused, http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
		require.Contains(t, refused.Body.String(), "POST /v1/interests/unsubscribe returned 503")
		require.Equal(t, 1, f.rig.follows.asked())
		requireAnswer(t, "step-off repeat after 502", f.keyedRemoval(t, session, "k3"), http.StatusConflict, apicode.KeyCommitted.Name())
	})
	t.Run("row_4", func(t *testing.T) {
		r.beside(t)
		at := servingContext(t, "ses_case_36_4", "TEST")
		on := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
		on.bind(t, at)
		requireAnswer(t, "step-on 204 keyed DELETE", on.keyedRemoval(t, at.SessionID, "k4on"), http.StatusNoContent, "")
		requireAnswer(t, "step-on repeat after 204", on.keyedRemoval(t, at.SessionID, "k4on"), http.StatusNoContent, "")
		on.requireRemoved(t, at.SessionID, 1)

		off := newServingFrame(t, servingOptions{build: noCatchup, stepOff: true})
		off.rig.heartbeat(t, "ses_case_36_4_off", off.topics()...)
		requireAnswer(t, "step-off 204 keyed DELETE", off.keyedRemoval(t, "ses_case_36_4_off", "k4off"), http.StatusNoContent, "")
		requireAnswer(t, "step-off repeat after 204", off.keyedRemoval(t, "ses_case_36_4_off", "k4off"), http.StatusNoContent, "")
		off.requireRemoved(t, "ses_case_36_4_off", 1)
	})
}

func (r servingRun) case38(t *testing.T) {
	at := servingContext(t, "ses_case_38", "TEST")
	f := newServingFrame(t, servingOptions{build: nativeCatchup, sessions: []testnats.SessionContext{at}})
	f.bind(t, at)
	person := personalTokenHolding(t, f.database, model.ScopePerson)
	path := "/api/v1/issues/" + f.key + "/subscribers/" + at.SessionID
	requireAnswer(t, "the person-scoped DELETE naming the session",
		agentRequest(t, f.handler, http.MethodDelete, path, namingSession(at.SessionID, nil), person),
		http.StatusNoContent, "")
	require.False(t, f.rig.holds(t, at, f.topics()[0]))
	removed := f.requireRemoved(t, at.SessionID, 1)
	require.Equal(t, &removalAsker{Kind: "person", ID: "alice"}, removed.Asker)
	require.Equal(t, "user", removed.By.Kind)
	require.Equal(t, "alice", removed.By.ID)
	require.NotNil(t, removed.By.Act)
	require.Equal(t, at.SessionID, removed.By.Act.Session)
	sent := f.rig.recorder.sentFor(at.SessionID)
	require.Len(t, sent, 1)
	require.Equal(t, listenerwire.CatchupAskerPerson, sent[0].removal.Asker.Kind)
	require.Equal(t, "alice", sent[0].removal.Asker.ID)
}
