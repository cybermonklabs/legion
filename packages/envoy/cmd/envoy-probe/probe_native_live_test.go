package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe/mailtest"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const nativeAuthority = `{"scope":"named","read_only":false,"approve_only":false,"projects":["ACME"],"binding_generation":1,"on_behalf_of":"service:probe"}`

func brokerBeside(t *testing.T, broker *ciphertokentest.TradeBroker, session string, answer func(w http.ResponseWriter, traded map[string]any)) (address string) {
	t.Helper()
	target, err := url.Parse(broker.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, err := httputil.DumpRequest(r, true)
		_, form, _ := strings.Cut(string(request), "\r\n\r\n")
		asked, unread := url.ParseQuery(form)
		if err != nil || unread != nil || asked.Get("session") != session {
			forward.ServeHTTP(w, r)
			return
		}
		if got := asked.Get("envoy_paths"); got != "legacy native" {
			t.Errorf("the trade of %s names the paths %q, want legacy native", session, got)
		}
		recorded := httptest.NewRecorder()
		forward.ServeHTTP(recorded, r)
		var traded map[string]any
		if err := json.Unmarshal(recorded.Body.Bytes(), &traded); err != nil {
			t.Errorf("the broker's answer %s: %v", recorded.Body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		answer(w, traded)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

type readService struct {
	*mailtest.Service
	silent atomic.Bool
	heard  chan native.HeartbeatRequest
}

var sessionCalls = []string{native.HeartbeatVerb, native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRefuse}

func startReadService(t *testing.T, hub brokerHub, session, context string) *readService {
	t.Helper()
	replies, err := native.SessionServiceReplyPrefix(session, context)
	if err != nil {
		t.Fatal(err)
	}
	live, err := native.SessionLiveSubject(session, context)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testnats.ConnectSeed(t, hub.natsURL, hub.adminSeed)
	if err != nil {
		t.Fatalf("connect the read service's stand-in: %v", err)
	}
	t.Cleanup(conn.Close)
	s := &readService{Service: mailtest.New(t, session), heard: make(chan native.HeartbeatRequest, 64)}
	if _, err := conn.Subscribe("notifications.agent."+session, func(m *nats.Msg) {
		header, body := s.Stores(string(m.Data), context)
		if err := conn.PublishMsg(&nats.Msg{Subject: live, Header: header, Data: body}); err != nil {
			t.Errorf("give %s its mail: %v", session, err)
		}
	}); err != nil {
		t.Fatalf("subscribe the messages to %s: %v", session, err)
	}
	answers := func(m *nats.Msg) {
		if answer, known := s.Answers(m.Subject, m.Header, m.Data); known {
			var call struct {
				RequestID string `json:"request_id"`
			}
			err := json.Unmarshal(answer, &call)
			if err == nil {
				err = conn.Publish(replies+"."+call.RequestID, answer)
			}
			if err != nil {
				t.Errorf("answer %s: %v", m.Subject, err)
			}
			return
		}
		request, err := native.DecodeHeartbeatRequest(m.Data, session)
		if err != nil {
			t.Errorf("the read service got %s: %v", m.Data, err)
			return
		}
		silent := s.silent.Load()
		s.heard <- request
		if silent {
			return
		}
		answer := native.HeartbeatAnswer{RequestID: request.RequestID, Presence: native.HeartbeatPresenceStands, Mail: s.Mail()}
		if request.End != "" {
			answer.Presence, answer.Mail = native.HeartbeatPresenceEnded, nil
		}
		raw, err := native.EncodeHeartbeatAnswer(answer)
		if err == nil {
			err = conn.Publish(replies+"."+request.RequestID, raw)
		}
		if err != nil {
			t.Errorf("answer the heartbeat: %v", err)
		}
	}
	for _, verb := range sessionCalls {
		subject, err := native.SessionServiceSubject(verb, session, context)
		if err == nil {
			_, err = conn.Subscribe(subject, answers)
		}
		if err != nil {
			t.Fatalf("subscribe the calls %s of %s: %v", verb, session, err)
		}
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the read service's stand-in: %v", err)
	}
	return s
}

func mailGrant(session, context string) (natsgrant.Permissions, error) {
	var calls []string
	for _, verb := range sessionCalls {
		call, err := native.SessionServiceSubject(verb, session, context)
		if err != nil {
			return natsgrant.Permissions{}, err
		}
		calls = append(calls, call)
	}
	live, err := native.SessionLiveSubject(session, context)
	if err != nil {
		return natsgrant.Permissions{}, err
	}
	replies, err := native.SessionReplyPrefix(session, context)
	if err != nil {
		return natsgrant.Permissions{}, err
	}
	return natsgrant.Permissions{
		Publish:   calls,
		Subscribe: []string{live, replies + "." + native.RoleReplyToken + ".>", replies + "." + native.CatchupReplyToken + ".>"},
	}, nil
}

func nativeContext(t *testing.T, session string) string {
	t.Helper()
	var authority native.TokenAnswer
	if err := json.Unmarshal([]byte(nativeAuthority), &authority); err != nil {
		t.Fatal(err)
	}
	contextID, err := authority.ContextID(session)
	if err != nil {
		t.Fatal(err)
	}
	return contextID
}

func admitsNative(broker *ciphertokentest.TradeBroker, nativeSession string) natscallout.Deps {
	return admitsOn(broker, nativeSession, func() sessionpath.Path { return sessionpath.Native })
}

func admitsOn(broker *ciphertokentest.TradeBroker, nativeSession string, path func() sessionpath.Path) natscallout.Deps {
	return natscallout.Deps{
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			answer, err := broker.Introspect(ctx, token)
			if answer.Session == nativeSession {
				answer.Authority = json.RawMessage(nativeAuthority)
			}
			return answer, err
		},
		Paths: func(_ context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			admission := sessionpath.Admission{Path: sessionpath.Legacy, Link: strings.Repeat("a", 64)}
			if login.Session == nativeSession {
				admission.Path = path()
			}
			return admission, nil, nil
		},
		NativeGrant: mailGrant,
		Lists: func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
			return strings.Repeat("b", 64), nil, nil
		},
	}
}

func namesNative(w http.ResponseWriter, traded map[string]any) {
	traded["envoy_path"], traded["authority"] = "native", json.RawMessage(nativeAuthority)
	_ = json.NewEncoder(w).Encode(traded)
}

// The built probe holds its third session on the native path at a hub that admits each session by the
// auth service: its trade asks for the path, and a stand-in for the read service answers its heartbeat
// there. The login's rights are this test's own (mailGrant), not those that the auth service gives
// a session of the native path: its own heartbeat, its own answers and its own live subject. A read
// service that falls silent shows in the gauge from the send of the first heartbeat with no answer. A
// message of each of today's paths that the probe sends after it has said so still arrives. A read
// service that answers again takes the gauge back to 0. At SIGTERM the probe says goodbye as the
// process it is and exits 0.
func TestTheProbeHoldsASessionOnTheNativePath(t *testing.T) {
	t.Parallel()
	const session, sender, nativeSession = "ses_probe_native", "ses_probe_native_sender", "ses_probe_native_third"
	contextID := nativeContext(t, nativeSession)
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	s := startBrokerStack(t, "probe-native", broker, admitsNative(broker, nativeSession))
	service := startReadService(t, s.brokerHub, nativeSession, contextID)
	p := startProbe(t, probeOptions{
		binary: probeBinary(t, true), listenerURL: s.listener.URL, natsURL: s.natsURL, session: session, sender: sender, role: "probe-native", observed: true,
		env: append(tradesWith(t, brokerBeside(t, broker, nativeSession, namesNative)), probe.NativeSessionSetting+"="+nativeSession),
	})
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	start := p.clock(t).Now
	change := func(state string, n int) probeLine {
		t.Helper()
		return testwait.Until(t, "the probe's session on the native path to change", func() (probeLine, bool) {
			p.requireRunning(t)
			found := p.matching(func(l probeLine) bool { return l.Event == "native" && l.Session == nativeSession && l.Result == state })
			if len(found) < n {
				return probeLine{}, false
			}
			return found[n-1], true
		})
	}
	heartbeats := func(result string) string { return probe.NativeHeartbeatsMetric + `{result="` + result + `"}` }

	change(probe.NativeStands, 1)
	first := testwait.Receive(t, "the first heartbeat", service.heard)
	if first.Presence == nil || first.Presence.Plugin != "envoy-probe" || first.Presence.ClientInstanceID == "" {
		t.Fatalf("the read service heard %+v, want the presence of the probe's process", first)
	}
	body := p.scrape(t)
	require(t, body, probe.NativeMissingSinceMetric, 0)
	require(t, body, heartbeats(probe.NativeStands), 1)

	service.silent.Store(true)
	silentFrom := start.Add(90 * time.Second)
	p.step(t, silentFrom)
	testwait.Receive(t, "the heartbeat that gets no answer", service.heard)
	p.step(t, silentFrom.Add(10*time.Second))
	if lost := change(probe.NativeLost, 1); lost.Code != "unanswered" || lost.Since == nil || !lost.Since.Equal(silentFrom) {
		t.Fatalf("the probe says %+v of the heartbeat with no answer, want it lost since %s", lost, silentFrom)
	}
	body = p.scrape(t)
	require(t, body, probe.NativeMissingSinceMetric, unix(silentFrom))
	require(t, body, heartbeats(probe.NativeUnanswered), 1)
	now := silentFrom.Add(probe.DefaultInterval)
	p.step(t, now)
	for _, path := range []string{probe.PathDirect, probe.PathRole} {
		for n := 1; n <= 7; n++ {
			at := start.Add(time.Duration(n) * probe.DefaultInterval)
			if line := p.await(t, "its send "+path, sent(path, n)); line.Result != probe.ResultAccepted || line.SentAt == nil || !line.SentAt.Equal(at) {
				t.Fatalf("send %d of %s is %+v, want it accepted at %s beside the session on the native path", n, path, line, at)
			}
			p.await(t, "the receipt of "+path, received(path, n))
		}
	}
	require(t, p.scrape(t), probe.NativeMissingSinceMetric, unix(silentFrom))

	secondsUntil := func(what string, holds func() bool) {
		t.Helper()
		testwait.Until(t, what, func() (time.Time, bool) {
			p.requireRunning(t)
			if holds() {
				return now, true
			}
			now = now.Add(time.Second)
			if status, raw := p.controlCall(t, http.MethodPost, "/test/clock", map[string]time.Time{"set": now}); status != http.StatusOK {
				t.Fatalf("set the probe's clock to %s: %d %s", now, status, raw)
			}
			return now, false
		})
	}
	secondsUntil("a second heartbeat that gets no answer", func() bool { return len(service.heard) > 0 })
	service.silent.Store(false)
	secondsUntil("the session to stand again", func() bool {
		return len(p.matching(func(l probeLine) bool { return l.Event == "native" && l.Result == probe.NativeStands })) == 2
	})
	body = p.scrape(t)
	require(t, body, probe.NativeMissingSinceMetric, 0)
	require(t, body, heartbeats(probe.NativeStands), 2)

	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
	if code := p.Cmd.ProcessState.ExitCode(); code != exitStopped {
		t.Fatalf("the probe exited %d at SIGTERM, want %d", code, exitStopped)
	}
	last := testwait.Receive(t, "the goodbye", service.heard)
	for last.End == "" {
		last = testwait.Receive(t, "the goodbye", service.heard)
	}
	if last.End != first.Presence.ClientInstanceID {
		t.Fatalf("after SIGTERM the read service heard %+v, want the goodbye of the process %s", last, first.Presence.ClientInstanceID)
	}
	if output := p.Output.String(); strings.Contains(output, "tok-") {
		t.Fatalf("the probe wrote a token:\n%s", output)
	}
}

func TestTheNativeSessionDialsTheServersOfItsOwnSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, slug, result, state string
		own                       bool
	}{
		{"set", "own", probe.NativeStands, probe.NativeStands, true},
		{"empty", "one", probe.NativeUnanswered, probe.NativeLost, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			session := "ses_probe_" + row.slug
			nativeSession := session + "_third"
			contextID := nativeContext(t, nativeSession)
			broker := ciphertokentest.NewTradeBroker(t, clock.Real())
			admits := admitsNative(broker, nativeSession)
			first := startBrokerStack(t, "probe-"+row.slug, broker, admits)
			second := startBrokerHub(t, "probe-"+row.slug, admits)
			service := startReadService(t, second, nativeSession, contextID)
			servers := ""
			if row.own {
				servers = second.natsURL
			}
			p := startProbe(t, probeOptions{
				binary: probeBinary(t, true), listenerURL: first.listener.URL, natsURL: first.natsURL, session: session, sender: session + "_sender", role: "probe-" + row.slug, observed: true,
				env: append(tradesWith(t, brokerBeside(t, broker, nativeSession, namesNative)), probe.NativeSessionSetting+"="+nativeSession, probe.NativeNATSURLsSetting+"="+servers),
			})
			p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
			start := p.clock(t).Now
			missing := 0.0
			if !row.own {
				p.step(t, start.Add(10*time.Second))
				missing = unix(start)
			}
			p.await(t, "what became of the first heartbeat", func(l probeLine) bool { return l.Event == "native" && l.Result == row.state })
			p.step(t, start.Add(probe.DefaultInterval))
			for _, path := range []string{probe.PathDirect, probe.PathRole} {
				p.await(t, "the receipt of "+path, received(path, 1))
			}
			body := p.scrape(t)
			require(t, body, probe.NativeMissingSinceMetric, missing)
			require(t, body, probe.NativeHeartbeatsMetric+`{result="`+row.result+`"}`, 1)
			if heard := len(service.heard); heard > 0 != row.own {
				t.Errorf("the read service on the second server heard %d heartbeats", heard)
			}
		})
	}
}

// The third session starts on the old path, where the listener takes its registration and brings its first
// message. Its second message is under way when the broker moves it to the native path: the probe holds the
// copy that the listener brought, and the one that the native path brings is the receipt. The message is
// received once, and its time alone stands among the native path's. Then the broker moves the session back
// while its third message is open. The probe finishes that message once its last native connection has closed,
// so the read service gets no receipt for it. The listener goes on from its own place and brings the message
// again, and the probe receives it once. The listener brings the fourth message.
func TestTheThirdSessionMovesToTheNativePathAndBackWhileMessagesAreUnderWay(t *testing.T) {
	t.Parallel()
	const session, sender, nativeSession = "ses_probe_moves", "ses_probe_moves_sender", "ses_probe_moves_third"
	const topic = "notifications.team.envoy-probe." + nativeSession
	const stopWaitsForAnswers = 10 * time.Second
	contextID := nativeContext(t, nativeSession)
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	var moved, wentNative atomic.Bool
	path := func() sessionpath.Path {
		if moved.Load() {
			return sessionpath.Native
		}
		return sessionpath.Legacy
	}
	var back sync.Map
	signsInAgain, letIn := make(chan struct{}, 1), make(chan struct{})
	admits := admitsOn(broker, nativeSession, path)
	introspect := admits.Introspect
	admits.Introspect = func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		if _, isBack := back.Load(token); isBack {
			select {
			case signsInAgain <- struct{}{}:
			default:
			}
			select {
			case <-letIn:
			case <-ctx.Done():
			}
		}
		return introspect(ctx, token)
	}
	s := startBrokerStack(t, "probe-moves", broker, admits)
	service := startReadService(t, s.brokerHub, nativeSession, contextID)
	answer := func(w http.ResponseWriter, traded map[string]any) {
		now := path()
		traded["envoy_path"], traded["authority"], traded["expires_in"] = now, json.RawMessage(nativeAuthority), 4
		if now == sessionpath.Native {
			wentNative.Store(true)
		} else if wentNative.Load() {
			back.Store(traded["access_token"], true)
		}
		_ = json.NewEncoder(w).Encode(traded)
	}
	p := startProbe(t, probeOptions{
		binary: probeBinary(t, true), listenerURL: s.listener.URL, natsURL: s.natsURL, session: session, sender: sender, role: "probe-moves", observed: true,
		env: append(tradesWith(t, brokerBeside(t, broker, nativeSession, answer)), probe.NativeSessionSetting+"="+nativeSession),
	})
	topics := func(path string, n int, results ...string) {
		t.Helper()
		got := testwait.Until(t, "the topics of the third session on the path "+path, func() ([]string, bool) {
			p.requireRunning(t)
			var got []string
			all := p.matching(func(l probeLine) bool { return l.Event == "topics" })
			for _, l := range all[min(n, len(all)):] {
				if l.Session != nativeSession || l.Topic != topic || l.MailPath != path {
					t.Fatalf("the probe says %+v of the third session's topics, want its topic on the path %s", l, path)
				}
				got = append(got, l.Result)
			}
			return got, len(got) >= len(results)
		})
		if !slices.Equal(got, results) {
			t.Fatalf("on the path %s the third session's topics are %q, want %q", path, got, results)
		}
	}
	arrives := func(n int, path string, times float64) {
		t.Helper()
		if l := p.await(t, "the third session's receipt", received(probe.PathNativeSession, n)); l.MailPath != path {
			t.Fatalf("message %d of the third session came over the path %s, want %s: %+v", n, l.MailPath, path, l)
		}
		body := p.scrape(t)
		require(t, body, series(probe.SendToReceiptMetric+"_count", probe.PathNativeSession), times)
		require(t, body, series(probe.OverdueTotalMetric, probe.PathNativeSession), 0)
	}
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	start := p.clock(t).Now
	topics(probe.MailPathLegacy, 0, probe.TopicMissing, probe.TopicFollowed)
	p.step(t, start.Add(probe.DefaultInterval))
	arrives(1, probe.MailPathLegacy, 0)

	p.controlDo(t, "/test/holds", map[string][]string{"paths": {probe.PathNativeSession}})
	p.step(t, start.Add(2*probe.DefaultInterval))
	p.await(t, "that it holds the second message", held(probe.PathNativeSession, 2))
	service.Moves(topic)
	moved.Store(true)
	topics(probe.MailPathNative, 2, probe.TopicFollowed)
	testwait.Until(t, "the native path to bring both messages", func() (int, bool) {
		p.requireRunning(t)
		first := p.matching(func(l probeLine) bool { return l.Event == "duplicate" && l.MailPath == probe.MailPathNative })
		return len(first), len(first) == 1
	})
	p.controlDo(t, "/test/holds/release", map[string][]string{"paths": {probe.PathNativeSession}})
	arrives(2, probe.MailPathNative, 1)

	p.controlDo(t, "/test/holds", map[string][]string{"paths": {probe.PathNativeSession}})
	p.step(t, start.Add(3*probe.DefaultInterval))
	p.await(t, "that it holds the third message", held(probe.PathNativeSession, 3))
	moved.Store(false)
	p.step(t, start.Add(3*probe.DefaultInterval+stopWaitsForAnswers))
	testwait.Receive(t, "the third session's sign-in on the old path, after its last native connection", signsInAgain)
	p.controlDo(t, "/test/holds/release", map[string][]string{"paths": {probe.PathNativeSession}})
	close(letIn)
	arrives(3, probe.MailPathNative, 2)
	topics(probe.MailPathLegacy, 3, probe.TopicFollowed)
	testwait.Until(t, "the listener to bring the third message again", func() ([]probeLine, bool) {
		p.requireRunning(t)
		again := p.matching(func(l probeLine) bool {
			return (l.Event == "duplicate" || l.Event == "receipt") && l.MailPath == probe.MailPathLegacy && strings.HasSuffix(l.ID, "-"+probe.PathNativeSession+"-3")
		})
		return again, len(again) > 0
	})
	if got := service.Handled(); got != 2 {
		t.Errorf("the read service has the messages confirmed up to %d, want 2: the third was still open when the last native connection ended", got)
	}
	p.step(t, start.Add(4*probe.DefaultInterval))
	arrives(4, probe.MailPathLegacy, 2)
	if got := service.Topics(); !slices.Equal(got, []string{topic}) {
		t.Errorf("after the move back the read service has the topics %q, want them as they were", got)
	}
	for n := 1; n <= 4; n++ {
		if got := p.matching(received(probe.PathNativeSession, n)); len(got) != 1 {
			t.Errorf("message %d of the third session has %d receipts, want one: %+v", n, len(got), got)
		}
	}
}

// A broker that refuses the third session alone costs the probe nothing else: it starts, both of
// today's messages arrive, and it exits 0 at SIGTERM. The refusal shows on its standard output and in
// the gauge from the probe's start.
func TestARefusedNativeSignInLeavesTodaysProbeAsItIs(t *testing.T) {
	t.Parallel()
	const session, sender, nativeSession = "ses_probe_refused", "ses_probe_refused_sender", "ses_probe_refused_third"
	broker := ciphertokentest.NewTradeBroker(t, clock.Real())
	s := startBrokerStack(t, "probe-refused", broker, natscallout.Deps{Introspect: broker.Introspect})
	p := startProbe(t, probeOptions{
		binary: probeBinary(t, true), listenerURL: s.listener.URL, natsURL: s.natsURL, session: session, sender: sender, role: "probe-refused", observed: true,
		env: append(tradesWith(t, brokerBeside(t, broker, nativeSession, func(w http.ResponseWriter, _ map[string]any) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_target", "error_description": "this machine holds no such session"})
		})), probe.NativeSessionSetting+"="+nativeSession),
	})
	start := p.clock(t).Now
	refused := p.await(t, "that the broker refuses the third session", func(l probeLine) bool { return l.Event == "native" })
	if refused.Session != nativeSession || refused.Result != probe.NativeRefused || refused.Code != "invalid_target" || refused.Since == nil || !refused.Since.Equal(start) {
		t.Fatalf("the probe says %+v, want %s refused with invalid_target since its start at %s", refused, nativeSession, start)
	}
	p.await(t, "that it is ready", func(l probeLine) bool { return l.Event == "ready" })
	p.step(t, start.Add(probe.DefaultInterval))
	for _, path := range []string{probe.PathDirect, probe.PathRole} {
		p.await(t, "the receipt of "+path, received(path, 1))
	}
	require(t, p.scrape(t), probe.NativeMissingSinceMetric, unix(start))
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
	if code := p.Cmd.ProcessState.ExitCode(); code != exitStopped {
		t.Fatalf("the probe exited %d at SIGTERM, want %d", code, exitStopped)
	}
	if lines := p.matching(func(l probeLine) bool { return l.Event == "native" }); len(lines) != 1 {
		t.Fatalf("the probe wrote %d lines of the session it was refused, want one: %+v", len(lines), lines)
	}
}
