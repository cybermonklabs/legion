package catchup_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

type legionDaemon struct {
	t              *testing.T
	conn           *natsgo.Conn
	token, replies string
	heard          chan *natsgo.Msg
}

func daemonOn(t *testing.T, conn *natsgo.Conn, token string) *legionDaemon {
	t.Helper()
	d := &legionDaemon{t: t, conn: conn, token: token, heard: make(chan *natsgo.Msg, 16)}
	var err error
	d.replies, err = native.DaemonSessionReplyPrefix(token)
	require.NoError(t, err)
	_, err = conn.ChanSubscribe(d.replies+".>", d.heard)
	require.NoError(t, err)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	return d
}

func (d *legionDaemon) sends(verb, reply string, body []byte) {
	d.t.Helper()
	subject, err := native.DaemonSessionSubject(verb, d.token)
	require.NoError(d.t, err)
	require.NoError(d.t, d.conn.PublishMsg(&natsgo.Msg{Subject: subject, Reply: reply, Data: body}))
}

func (d *legionDaemon) hears(id string) []byte {
	d.t.Helper()
	msg := testwait.Receive(d.t, "the answer to the daemon's request "+id, d.heard)
	require.Equal(d.t, d.replies+"."+id, msg.Subject)
	return msg.Data
}

func (d *legionDaemon) reads(session string) native.SessionCallAnswer[native.DaemonSessionState] {
	d.t.Helper()
	id := benchID()
	body, err := native.EncodeDaemonSessionReadRequest(native.DaemonSessionReadRequest{RequestID: id, Session: session})
	require.NoError(d.t, err)
	d.sends(native.DaemonSessionReadVerb, d.replies+"."+id, body)
	answer, err := native.DecodeDaemonSessionReadAnswer(d.hears(id))
	require.NoError(d.t, err)
	require.Equal(d.t, id, answer.RequestID)
	return answer
}

func (d *legionDaemon) finds(session string) map[string]native.DaemonSessionEntry {
	d.t.Helper()
	answer := d.reads(session)
	require.Nil(d.t, answer.Refusal)
	require.Equal(d.t, native.DaemonSessionHere, answer.Result.Status)
	found := map[string]native.DaemonSessionEntry{}
	for _, entry := range answer.Result.Entries {
		found[entry.ClientInstanceID] = entry
	}
	require.Len(d.t, answer.Result.Entries, len(found))
	return found
}

func (d *legionDaemon) asksToStop(session string, entry native.DaemonSessionEntry, ended time.Time) native.SessionCallAnswer[native.DaemonSessionStop] {
	d.t.Helper()
	id := benchID()
	body, err := native.EncodeDaemonSessionStopRequest(native.DaemonSessionStopRequest{
		RequestID: id, Session: session, ClientInstanceID: entry.ClientInstanceID, Revision: entry.Revision, EndedAt: ended,
	})
	require.NoError(d.t, err)
	d.sends(native.DaemonSessionStopVerb, d.replies+"."+id, body)
	answer, err := native.DecodeDaemonSessionStopAnswer(d.hears(id))
	require.NoError(d.t, err)
	require.Equal(d.t, id, answer.RequestID)
	return answer
}

func (d *legionDaemon) stops(session string, entry native.DaemonSessionEntry, ended time.Time) native.DaemonSessionStop {
	d.t.Helper()
	answer := d.asksToStop(session, entry, ended)
	require.Nil(d.t, answer.Refusal)
	return *answer.Result
}

func TestADaemonIsAnsweredAtItsOwnAddressAlone(t *testing.T) {
	t.Parallel()
	fake := &fakeCalls{daemon: func(project, session string) (bool, error) {
		if project != "ACME" {
			return false, fmt.Errorf("the daemon of %s called", project)
		}
		if session == "ses_fault" {
			return false, errors.New("a fault")
		}
		return false, nil
	}}
	b := startBench(t, benchWith{calls: fake})
	d := daemonOn(t, b.conn, "acme")
	elsewhere := make(chan *natsgo.Msg, 16)
	for _, subject := range []string{"_INBOX_envoy.daemon.peer.>", "_INBOX_envoy.session.>", "_INBOX_envoy.daemon.acme.roles.>"} {
		_, err := b.conn.ChanSubscribe(subject, elsewhere)
		require.NoError(t, err)
	}
	outcome := func(verb, what string) string {
		return fmt.Sprintf("envoy_catchup_calls_total{call=%q,outcome=%q}", verb, what)
	}

	for _, named := range []string{"", "_INBOX_envoy.daemon.peer.catchup.x", "_INBOX_envoy.session.ses_a.c.catchup.x", "_INBOX_envoy.daemon.acme.roles.x"} {
		id := benchID()
		d.sends(native.DaemonSessionReadVerb, named, fmt.Appendf(nil, `{"request_id":%q,"session":"ses_a"}`, id))
		answer, err := native.DecodeDaemonSessionReadAnswer(d.hears(id))
		require.NoError(t, err)
		require.Equal(t, &native.DaemonSessionState{Status: native.DaemonSessionNotHere}, answer.Result, "the request names %q", named)
	}
	require.Empty(t, elsewhere)
	b.awaitMetric(t, outcome(native.DaemonSessionReadVerb, native.DaemonSessionNotHere), 4)
	require.Equal(t, native.DaemonSessionStop{Status: native.DaemonSessionNotHere}, d.stops("ses_a", native.DaemonSessionEntry{ClientInstanceID: "a1", Revision: 1}, time.Now()))

	asked := fake.asked.Load()
	for _, verb := range []string{native.DaemonSessionReadVerb, native.DaemonSessionStopVerb} {
		d.sends(verb, d.replies+".x", []byte(`{"session":"ses_a"}`))
		b.awaitMetric(t, outcome(verb, "no_request_id"), 1)
		id := benchID()
		d.sends(verb, d.replies+"."+id, fmt.Appendf(nil, `{"request_id":%q}`, id))
		require.Contains(t, string(d.hears(id)), `"code":"bad_request"`)
		b.awaitMetric(t, outcome(verb, "bad_request"), 1)
	}
	require.Equal(t, asked, fake.asked.Load(), "a call that cannot be read was carried out")

	refusals := map[string]*native.SessionCallRefusal{
		native.DaemonSessionReadVerb: d.reads("ses_fault").Refusal,
		native.DaemonSessionStopVerb: d.asksToStop("ses_fault", native.DaemonSessionEntry{ClientInstanceID: "a1", Revision: 1}, time.Now()).Refusal,
	}
	for verb, refusal := range refusals {
		require.NotNil(t, refusal, verb)
		require.Equal(t, native.SessionCallRefusalUnavailable, refusal.Code)
		require.NotZero(t, refusal.RetryAfterMs)
		b.awaitMetric(t, outcome(verb, native.SessionCallRefusalUnavailable), 1)
	}
}

func TestADaemonsStopEndsTheOneProcessAsItWasRead(t *testing.T) {
	t.Parallel()
	for name, twoSets := range map[string]bool{"one set of servers": false, "two sets of servers": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := startBench(t, benchWith{twoSets: twoSets, calls: &fakeCalls{daemon: func(string, string) (bool, error) { return true, nil }}})
			d := daemonOn(t, b.js.Conn(), "acme")
			writes := func(instance string) native.DaemonSessionEntry {
				t.Helper()
				revision, err := presence.Write(testnats.Context(t), b.js.Conn(), benchSession, native.Presence{SessionID: benchSession, ClientInstanceID: instance, Host: "devbox"})
				require.NoError(t, err)
				found := d.finds(benchSession)[instance]
				require.Equal(t, revision, found.Revision)
				return found
			}
			require.Empty(t, d.finds(benchSession))

			older, peer, unnamed := writes("a1"), writes("b1"), writes("")
			newer := writes("a1")
			held := map[string]native.DaemonSessionEntry{"a1": newer, "b1": peer, "": unnamed}
			stored, err := presence.ReadSession(testnats.Context(t), b.js, benchSession)
			require.NoError(t, err)
			for _, entry := range stored.Entries {
				require.Equal(t, entry.StoredAt.UnixMilli(), held[entry.ClientInstanceID].StoredAt.UnixMilli())
			}

			ended := newer.StoredAt.Add(time.Millisecond)
			kept := func(reason string) native.DaemonSessionStop {
				return native.DaemonSessionStop{Status: native.DaemonStopKept, Reason: reason}
			}
			require.Equal(t, kept(native.DaemonStopNewerWrite), d.stops(benchSession, older, ended), "a heartbeat came after the read")
			require.Equal(t, kept(native.DaemonStopRegisteredAfter), d.stops(benchSession, newer, newer.StoredAt.Add(-time.Millisecond)), "the process wrote after the reported end")
			require.Equal(t, kept(native.DaemonStopOtherInstance), d.stops(benchSession, native.DaemonSessionEntry{ClientInstanceID: "c1", Revision: newer.Revision}, ended))
			require.Equal(t, held, d.finds(benchSession), "a stop that kept the process removed one")

			stopped := native.DaemonSessionStop{Status: native.DaemonStopStopped}
			require.Equal(t, stopped, d.stops(benchSession, newer, ended))
			delete(held, "a1")
			require.Equal(t, held, d.finds(benchSession))
			replacement := writes("a1")
			require.Equal(t, native.DaemonStopKept, d.stops(benchSession, newer, ended).Status, "a replacement ended with the process before it")
			require.Equal(t, replacement, d.finds(benchSession)["a1"])

			for _, entry := range []native.DaemonSessionEntry{replacement, peer, unnamed} {
				require.Equal(t, stopped, d.stops(benchSession, entry, replacement.StoredAt.Add(time.Millisecond)))
			}
			require.Empty(t, d.finds(benchSession))
			require.Equal(t, native.DaemonSessionStop{Status: native.DaemonStopAbsent}, d.stops(benchSession, peer, ended))
		})
	}
}

func TestSessionsAreServedWhereTheHubLetsNoDaemonCallIn(t *testing.T) {
	t.Parallel()
	earlier := natsgrant.CatchupAnswer()
	earlier.Subscribe = slices.DeleteFunc(slices.Clone(earlier.Subscribe), func(subject string) bool {
		return strings.Contains(subject, ".daemon.")
	})
	require.Len(t, earlier.Subscribe, len(natsgrant.CatchupAnswer().Subscribe)-2)
	for name, with := range map[string]struct {
		benchWith
		loses bool
	}{
		"no-login-on-the-logs-servers":          {benchWith: benchWith{twoSets: true, logRefuses: true}},
		"the-login-on-the-logs-servers-is-lost": {benchWith: benchWith{twoSets: true}, loses: true},
		"no-right-to-the-calls":                 {benchWith: benchWith{grant: &earlier}},
		"no-right-to-the-calls-two-sets":        {benchWith: benchWith{twoSets: true, grant: &earlier}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			with.calls = &fakeCalls{list: func(calls.Caller, native.SessionListRequest, func() error) (native.SessionListResult, error) {
				return listEnded, nil
			}}
			b := startBench(t, with.benchWith)
			if with.loses {
				b.service.DaemonsLogin().Close()
			}
			subject, err := native.DaemonSessionSubject(native.DaemonSessionReadVerb, "acme")
			require.NoError(t, err)
			testwait.Until(t, "the log's servers to know that nobody answers a daemon", func() (error, bool) {
				_, err := b.js.Conn().Request(subject, nil, time.Second)
				return err, errors.Is(err, natsgo.ErrNoResponders)
			})
			require.Equal(t, native.HeartbeatPresenceStands, b.beat(t, "c1", nil).Presence)
			require.Equal(t, &listEnded, b.list(t, endsItsList, stating(t, native.RoleRequestAuthority{Scope: &benchScope})).Result)
			status, body := b.get("/readyz")
			require.Equal(t, http.StatusOK, status, body)
			require.NoError(t, b.stop())
		})
	}
}
