package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe/mailtest"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	nativeProject   = "ACME"
	nativeAuthority = `{"scope":"named","read_only":false,"approve_only":false,"projects":["` + nativeProject + `"],"binding_generation":1,"on_behalf_of":"service:probe"}`
)

func brokerBeside(t *testing.T, broker *ciphertokentest.TradeBroker, session string, trades func(w http.ResponseWriter, traded map[string]any)) (address string) {
	t.Helper()
	forward := broker.Server.Config.Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "unreadable form", http.StatusBadRequest)
			return
		}
		recorded := httptest.NewRecorder()
		switch {
		case r.URL.Path == ciphertoken.IntrospectPath:
			forward.ServeHTTP(recorded, r)
			var answer ciphertoken.Introspection
			if err := json.Unmarshal(recorded.Body.Bytes(), &answer); err != nil {
				t.Errorf("the broker's introspection %s: %v", recorded.Body, err)
			}
			if answer.Active {
				answer.ProjectScope, answer.Projects, answer.Authority = ciphertoken.ProjectScopeNamed, []string{nativeProject}, json.RawMessage(nativeAuthority)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(answer)
		case r.PostForm.Get(oauthwire.FormSession) == session:
			if got := r.PostForm.Get("envoy_paths"); got != probe.MailPathNative {
				t.Errorf("the trade of %s names the paths %q, want %s alone", session, got, probe.MailPathNative)
			}
			forward.ServeHTTP(recorded, r)
			var traded map[string]any
			if err := json.Unmarshal(recorded.Body.Bytes(), &traded); err != nil {
				t.Errorf("the broker's answer %s: %v", recorded.Body, err)
			}
			w.Header().Set("Content-Type", "application/json")
			trades(w, traded)
		default:
			forward.ServeHTTP(w, r)
		}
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
	conn := hub.admin(t)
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

func admitsNative(broker *ciphertokentest.TradeBroker) natscallout.Deps {
	return natscallout.Deps{
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			answer, err := broker.Introspect(ctx, token)
			if answer.Active {
				answer.Authority = json.RawMessage(nativeAuthority)
			}
			return answer, err
		},
		Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			return sessionpath.Admission{Path: sessionpath.Native, Link: strings.Repeat("a", 64)}, nil, nil
		},
		NativeGrant: mailGrant,
		Lists: func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
			return strings.Repeat("b", 64), nil, nil
		},
	}
}

func namesNative(w http.ResponseWriter, traded map[string]any) {
	traded["envoy_path"], traded["authority"] = probe.MailPathNative, json.RawMessage(nativeAuthority)
	_ = json.NewEncoder(w).Encode(traded)
}

// The login's rights are this test's own (mailGrant), not those that the auth service gives a session of the
// native path: its own calls, their answers and its own live subject.
func TestTheProbeHoldsASessionOnTheNativePath(t *testing.T) {
	t.Parallel()
	s := startStack(t, "native")
	service := s.service
	p := startProbe(t, s.probeOn(t, probeBinary(t, true)))
	start := p.clock(t).Now
	change := func(state string, n int) probeLine {
		t.Helper()
		return testwait.Until(t, "the probe's session to change", func() (probeLine, bool) {
			p.requireRunning(t)
			found := p.matching(func(l probeLine) bool { return l.Event == "native" && l.Session == s.session && l.Result == state })
			if len(found) < n {
				return probeLine{}, false
			}
			return found[n-1], true
		})
	}

	p.awaitSession(t)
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
	for n := 1; n <= 7; n++ {
		at := start.Add(time.Duration(n) * probe.DefaultInterval)
		if line := p.await(t, "its send", sent(n)); line.Result != probe.ResultAccepted || line.SentAt == nil || !line.SentAt.Equal(at) {
			t.Fatalf("send %d is %+v, want it accepted at %s whether the heartbeat is answered or not", n, line, at)
		}
		p.await(t, "its receipt", received(n))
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
			p.setClock(t, now)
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
			s := startStackWithoutReadService(t, row.slug, namesNative)
			second := startBrokerHub(t, "probe-"+row.slug, s.admits())
			service := startReadService(t, second, s.session, nativeContext(t, s.session))
			servers := ""
			if row.own {
				servers = second.natsURL
			}
			options := s.probeOn(t, probeBinary(t, true))
			options.env = append(options.env, probe.NativeNATSURLsSetting+"="+servers)
			p := startProbe(t, options)
			start := p.clock(t).Now
			missing := 0.0
			if !row.own {
				p.step(t, start.Add(10*time.Second))
				missing = unix(start)
			}
			p.await(t, "what became of the first heartbeat", func(l probeLine) bool { return l.Event == "native" && l.Result == row.state })
			p.step(t, start.Add(probe.DefaultInterval))
			if line := p.await(t, "its send", sent(1)); line.Result != probe.ResultAccepted {
				t.Errorf("the first send is %+v, want it accepted", line)
			}
			body := p.scrape(t)
			require(t, body, probe.NativeMissingSinceMetric, missing)
			require(t, body, heartbeats(row.result), 1)
			if heard := len(service.heard); heard > 0 != row.own {
				t.Errorf("the read service on the second server heard %d heartbeats", heard)
			}
		})
	}
}

func TestARefusedSignInOfTheSessionEndsNothingElse(t *testing.T) {
	t.Parallel()
	s := startStackWithoutReadService(t, "refused", func(w http.ResponseWriter, _ map[string]any) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_target", "error_description": "this machine holds no such session"})
	})
	p := startProbe(t, s.probeOn(t, probeBinary(t, true)))
	start := p.clock(t).Now
	refused := p.await(t, "that the broker refuses the session", func(l probeLine) bool { return l.Event == "native" })
	if refused.Session != s.session || refused.Result != probe.NativeRefused || refused.Code != "invalid_target" || refused.Since == nil || !refused.Since.Equal(start) {
		t.Fatalf("the probe says %+v, want %s refused with invalid_target since its start at %s", refused, s.session, start)
	}
	p.step(t, start.Add(probe.DefaultInterval))
	if line := p.await(t, "its send", sent(1)); line.Result != probe.ResultAccepted {
		t.Errorf("the first send is %+v, want it accepted", line)
	}
	body := p.scrape(t)
	require(t, body, probe.NativeMissingSinceMetric, unix(start))
	require(t, body, series(probe.OldestUnreceivedMetric), unix(start.Add(probe.DefaultInterval)))
	p.Terminate(t)
	p.WaitExit(t, "SIGTERM")
	if code := p.Cmd.ProcessState.ExitCode(); code != exitStopped {
		t.Fatalf("the probe exited %d at SIGTERM, want %d", code, exitStopped)
	}
	if lines := p.matching(func(l probeLine) bool { return l.Event == "native" }); len(lines) != 1 {
		t.Fatalf("the probe wrote %d lines of the session it was refused, want one: %+v", len(lines), lines)
	}
}
