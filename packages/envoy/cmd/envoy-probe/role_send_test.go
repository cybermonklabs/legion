package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/cmd/envoy-probe/probe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/server"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

const (
	roleSendProject     = "INFRA"
	roleSendMachine     = "example-hub"
	roleServiceAccount  = "system:serviceaccount:example-ns:example-role-service"
	passListenerAccount = "system:serviceaccount:example-ns:example-listener"
	podIdentity         = "the-identity-token-of-this-pod"
	behindTheSession    = "person@example.com"
)

func soon(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type roleSendRig struct {
	hub    *testnatscallout.Hub
	admin  *nats.Conn
	trades *ciphertokentest.TradeBroker
	broker string
	dir    string
	keys   map[string]string
}

type authorityOf func(*native.TokenAnswer) (stated bool)

func startRoleSendRig(t *testing.T, states authorityOf) *roleSendRig {
	t.Helper()
	r := &roleSendRig{trades: ciphertokentest.NewTradeBroker(t, clock.Real()), dir: t.TempDir(), keys: map[string]string{}}
	r.hub = testnatscallout.Start(t, "role-service/-/*="+roleServiceAccount+" listener/"+roleSendMachine+"/*="+passListenerAccount, readServiceToken,
		func(_ testing.TB, deps *natscallout.Deps) { deps.Introspect = r.introspect })
	r.admin = r.hub.Admin(t)
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		answer := httptest.NewRecorder()
		r.trades.Server.Config.Handler.ServeHTTP(answer, request)
		var body map[string]any
		if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
			t.Errorf("the broker's answer: %v", err)
		}
		token, _ := body["access_token"].(string)
		introspected, err := r.introspect(request.Context(), token)
		if err != nil {
			t.Errorf("the introspection of the session's token: %v", err)
		}
		authority, err := native.DecodeTokenAnswer(introspected.Authority)
		if err != nil {
			t.Errorf("the authority of the session's token: %v", err)
		}
		if !strings.Contains(authority.OnBehalfOf, behindTheSession) {
			t.Errorf("the session's token is held on behalf of %q, want somebody whose name the command must not print", authority.OnBehalfOf)
		}
		if states(&authority) {
			body[oauthwire.ExtraAuthority] = authority
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(broker.Close)
	r.broker = broker.URL
	return r
}

func asGranted(*native.TokenAnswer) bool { return true }

func (r *roleSendRig) introspect(ctx context.Context, token string) (oauthwire.Introspection, error) {
	answer, err := r.trades.Introspect(ctx, token)
	if err != nil || !answer.Active {
		return answer, err
	}
	answer.Authority, err = oauthwire.Authority(oauthwire.Claims{Person: answer.Person, ProjectScope: answer.ProjectScope, Projects: answer.Projects}, strings.Fields(answer.Scope))
	return answer, err
}

func (r *roleSendRig) write(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (r *roleSendRig) serviceTokenFile(t *testing.T, account string) string {
	t.Helper()
	claims, err := json.Marshal(map[string]any{"sub": account, "iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(30 * time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.RawURLEncoding.EncodeToString
	return r.write(t, "token-"+id.New(), encoded([]byte(`{"alg":"none"}`))+"."+encoded(claims)+".unsigned")
}

func readServiceToken(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", false, time.Time{}, time.Time{}, errors.New("no service token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false, time.Time{}, time.Time{}, err
	}
	var claims struct {
		Sub      string
		Iat, Exp int64
	}
	err = json.Unmarshal(payload, &claims)
	return claims.Sub, false, time.Unix(claims.Iat, 0), time.Unix(claims.Exp, 0), err
}

func (r *roleSendRig) startRoleService(t *testing.T) (stop func()) {
	t.Helper()
	credential, _ := natscred.RoleService(natscred.ServiceFile(r.serviceTokenFile(t, roleServiceAccount), natscred.ServiceTokenFileEnvVar))
	conn, err := nats.Connect(r.hub.URL(), credential, nats.CustomInboxPrefix(natsgrant.RoleServiceInbox), nats.NoReconnect())
	if err != nil {
		t.Fatalf("connect as the role service: %v", err)
	}
	t.Cleanup(conn.Close)
	if _, err := conn.RequestWithContext(soon(t), natsgrant.LoginSubject, nil); err != nil {
		t.Fatalf("ask about the role service's login: %v", err)
	}
	logger := slog.New(slog.DiscardHandler)
	sends := server.NewSends(metrics.New())
	endpoint, err := server.Serve(conn, server.NewPass(conn, logger, sends), nil, sends, logger)
	if err != nil {
		t.Fatalf("serve role sends: %v", err)
	}
	if err := conn.FlushWithContext(soon(t)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := endpoint.Stop(soon(t)); err != nil {
			t.Fatalf("stop the role service: %v", err)
		}
		conn.Close()
	}
}

func (r *roleSendRig) startListener(t *testing.T) *stack {
	t.Helper()
	if err := bustest.Provision(r.admin, 1); err != nil {
		t.Fatalf("make the listener's buckets: %v", err)
	}
	s := &stack{natsURL: r.hub.URL(), token: id.New(), client: newProbeHTTPClient(t)}
	s.listener = listenertest.Start(t, listenertest.Options{
		NATSURL: s.natsURL, MachineID: roleSendMachine, Token: s.token, Unprovisioned: true,
		Env: []string{natscred.ServiceTokenFileEnvVar + "=" + r.serviceTokenFile(t, passListenerAccount)},
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", s.listener.Output.String())
		}
	})
	s.listener.WaitForOutput(t, `"msg":"role pass subscribed"`)
	return s
}

func (r *roleSendRig) hold(t *testing.T, s *stack, session, role string) *listenertest.StandIn {
	t.Helper()
	holder := listenertest.StartStandIn(t, r.admin, session, listenertest.Done)
	if status := s.call(t, http.MethodPost, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: session, Topics: []string{}, SelfSubscribed: true, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
	}, nil); status != http.StatusOK {
		t.Fatalf("register %s: %d", session, status)
	}
	if status := s.call(t, http.MethodPost, "/v1/roles/set", listenerwire.RoleSetRequest{SessionID: session, Role: roleSendProject + "." + role}, nil); status != http.StatusOK {
		t.Fatalf("claim %s for %s: %d", role, session, status)
	}
	return holder
}

func (r *roleSendRig) environment(t *testing.T, session string) []string {
	t.Helper()
	if r.keys[session] == "" {
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		dir, err := os.MkdirTemp(r.dir, "key-")
		if err != nil {
			t.Fatal(err)
		}
		text := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded})
		if err := os.WriteFile(filepath.Join(dir, cipherclient.RoleKeyFile), text, 0o600); err != nil {
			t.Fatal(err)
		}
		r.keys[session] = dir
	}
	return []string{
		probe.NATSURLsSetting + "=" + r.hub.URL(),
		cipherclient.BrokerURLVar + "=" + r.broker,
		cipherclient.IdentityVar + "=" + cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar + "=" + r.write(t, "pod-identity", podIdentity),
		cipherclient.KeyDirVar + "=" + r.keys[session],
		cipherclient.SessionVar + "=" + session,
	}
}

type roleSendAnswer struct {
	PublicationID *string `json:"publication_id"`
	Outcome       *string `json:"outcome"`
	Reason        *string `json:"reason"`
	EventID       *string `json:"event_id"`
	Holder        string  `json:"holder"`
}

type roleSent struct {
	code                           int
	stdout, stderr                 string
	id, outcome, reason, event, to string
}

func (r *roleSendRig) read(t *testing.T, code int, stdout, stderr string) roleSent {
	t.Helper()
	sent := roleSent{code: code, stdout: stdout, stderr: stderr}
	secrets := []string{podIdentity, "PRIVATE KEY", behindTheSession}
	for _, dir := range r.keys {
		key, err := os.ReadFile(filepath.Join(dir, cipherclient.RoleKeyFile))
		if err != nil {
			t.Fatal(err)
		}
		secrets = append(secrets, strings.Split(string(key), "\n")[1])
	}
	for n := range 32 {
		token := "tok-" + string(rune('0'+n%10))
		if answer, _ := r.trades.Introspect(t.Context(), token); answer.Active {
			secrets = append(secrets, token)
		}
	}
	for _, secret := range secrets {
		if strings.Contains(stdout+stderr, secret) {
			t.Errorf("the command printed %q:\n%s%s", secret, stdout, stderr)
		}
	}
	if stdout == "" {
		return sent
	}
	var answer roleSendAnswer
	if err := json.Unmarshal([]byte(stdout), &answer); err != nil || strings.Count(stdout, "\n") != 1 ||
		answer.PublicationID == nil || answer.Outcome == nil || answer.Reason == nil || answer.EventID == nil {
		t.Fatalf("standard output is %q, %v, want one JSON object with publication_id, outcome, reason and event_id", stdout, err)
	}
	sent.id, sent.outcome, sent.reason, sent.event, sent.to = *answer.PublicationID, *answer.Outcome, *answer.Reason, *answer.EventID, answer.Holder
	if sent.id == "" || !strings.Contains(stderr, sent.id) {
		t.Errorf("the send's id is %q, and standard error does not name it:\n%s", sent.id, stderr)
	}
	return sent
}

func (r *roleSendRig) send(t *testing.T, session string, args ...string) roleSent {
	t.Helper()
	command := exec.CommandContext(soon(t), probeBinary(t, false), append([]string{"role-send", "--project", roleSendProject}, args...)...)
	command.Env = r.environment(t, session)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	var exited *exec.ExitError
	if err := command.Run(); err != nil && !errors.As(err, &exited) {
		t.Fatalf("run the command: %v", err)
	}
	t.Logf("$ envoy-probe %s\n%s%sexit %d", strings.Join(command.Args[1:], " "), stderr.String(), stdout.String(), command.ProcessState.ExitCode())
	return r.read(t, command.ProcessState.ExitCode(), stdout.String(), stderr.String())
}

func (r *roleSendRig) stored(t *testing.T, publicationID string) []contracts.Envelope {
	t.Helper()
	js, err := r.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := testnats.StoredMessages(js, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	var items []contracts.Envelope
	for _, message := range messages {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil && item.DedupeKey == publicationID {
			items = append(items, item)
		}
	}
	return items
}

func TestRoleSendPrintsWhatTheRoleServiceAnswers(t *testing.T) {
	t.Parallel()
	r := startRoleSendRig(t, asGranted)
	stopRoleService := r.startRoleService(t)
	s := r.startListener(t)

	t.Run("delivered", func(t *testing.T) {
		holder := r.hold(t, s, "ses_holder", "held")
		sent := r.send(t, "ses_sender", "--role", "held")
		if sent.code != 0 || sent.outcome != "delivered" || sent.reason != "" || sent.to != "ses_holder" {
			t.Fatalf("the command answered %+v, want exit 0 and delivered to ses_holder", sent)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(holder.Next(t).Msg.Data, &item); err != nil {
			t.Fatal(err)
		}
		if item.EventID != sent.event || item.SourceSession != "ses_sender" || item.Topic != "notifications.role.INFRA.held" ||
			item.DedupeKey != contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: sent.id}, "ses_holder") || !strings.Contains(item.PayloadSummary, "test send") {
			t.Errorf("the holder was sent %+v, want event %s of ses_sender saying that it is a test send", item, sent.event)
		}
	})
	t.Run("stored once however often it is repeated", func(t *testing.T) {
		first := r.send(t, "ses_sender", "--role", "vacant", "--text", "keep this")
		if first.code != 0 || first.outcome != "stored" || first.reason != "" || first.event == "" || first.to != "" {
			t.Fatalf("the command answered %+v, want exit 0 and stored", first)
		}
		again := r.send(t, "ses_sender", "--role", "vacant", "--text", "keep this", "--id", first.id)
		if again.code != 0 || again.outcome != "stored" || again.id != first.id || again.event != first.event {
			t.Errorf("the repeat answered %+v, want what the first send answered, %+v", again, first)
		}
		reused := r.send(t, "ses_sender", "--role", "vacant", "--text", "keep that", "--id", first.id)
		if reused.code != 3 || reused.outcome != "refused" || reused.reason != "key_taken" || reused.event != "" {
			t.Errorf("the same session's other text under that id answered %+v, want exit 3 and refused with key_taken", reused)
		}
		items := r.stored(t, first.id)
		if len(items) != 1 || items[0].EventID != first.event || items[0].PayloadSummary != "keep this" {
			t.Errorf("the stream holds %+v, want the first send's message alone", items)
		}
		other := r.send(t, "ses_other", "--role", "vacant", "--id", first.id)
		if other.code != 3 || other.outcome != "refused" || other.reason != "key_taken" || other.event != "" {
			t.Errorf("another session's send under that id answered %+v, want exit 3 and refused with key_taken", other)
		}
	})
	t.Run("no listener", func(t *testing.T) {
		s.listener.Terminate(t)
		s.listener.WaitExit(t, "SIGTERM")
		sent := r.send(t, "ses_sender", "--role", "vacant")
		if sent.code != 3 || sent.outcome != "unavailable" || sent.reason != "" || sent.event != "" {
			t.Errorf("the command answered %+v, want exit 3 and unavailable", sent)
		}
		if items := r.stored(t, sent.id); len(items) != 0 {
			t.Errorf("the stream holds %+v, want nothing", items)
		}
	})
	t.Run("no role service", func(t *testing.T) {
		stopRoleService()
		sent := r.send(t, "ses_sender", "--role", "vacant")
		if sent.code != 4 || sent.outcome != "" || sent.event != "" || !strings.Contains(sent.stderr, "no role service") {
			t.Errorf("the command answered %+v, want exit 4 and that there is no role service", sent)
		}
	})
}

func TestRoleSendWaitsLongerThanTheRoleServiceDoes(t *testing.T) {
	t.Parallel()
	r := startRoleSendRig(t, asGranted)
	taken := make(chan *nats.Msg, 1)
	if _, err := r.admin.ChanQueueSubscribe(native.RoleServicePrefix+native.RoleSendVerb+".>", native.RoleServiceName, taken); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.FlushWithContext(soon(t)); err != nil {
		t.Fatal(err)
	}
	environment := r.environment(t, "ses_sender")
	lookup := func(name string) (string, bool) {
		for _, setting := range environment {
			if set, value, _ := strings.Cut(setting, "="); set == name {
				return value, true
			}
		}
		return "", false
	}
	start := time.Now()
	fake := clocktest.New(start)
	var stdout bytes.Buffer
	var stderr logtest.Buffer
	ended := make(chan int, 1)
	go func() {
		ended <- roleSend(fake, []string{"--project", roleSendProject, "--role", "vacant", "--id", "publish.example-1"}, lookup, &stdout, &stderr)
	}()
	select {
	case <-taken:
	case code := <-ended:
		t.Fatalf("the command ended with %d before its send came to the role service:\n%s%s", code, stderr.String(), stdout.String())
	case <-soon(t).Done():
		t.Fatal("no send came to the role service")
	}
	armed := fake.AwaitArmed(t, "the command's wait", 1)
	if len(armed) != 1 || !armed[0].After(start.Add(native.RolePassWait)) {
		t.Fatalf("the command waits until %v, want longer than the role service's own %s", armed, native.RolePassWait)
	}
	fake.Set(armed[0])
	var code int
	select {
	case code = <-ended:
	case <-soon(t).Done():
		t.Fatal("the command did not end with its wait")
	}
	sent := r.read(t, code, stdout.String(), stderr.String())
	if sent.code != 4 || sent.id != "publish.example-1" || sent.outcome != "" {
		t.Errorf("the command answered %+v, want exit 4 and the id alone", sent)
	}
	if !strings.Contains(sent.stderr, "may be stored") || !strings.Contains(sent.stderr, "same --id") {
		t.Errorf("the command says %q, want that the message may be stored and that the same --id repeats it", sent.stderr)
	}
}

func TestRoleSendWithoutARightToSendSendsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		states authorityOf
		says   string
	}{
		{"an auth service of an earlier release", func(*native.TokenAnswer) bool { return false }, "upgrade the auth service"},
		{"an authority that the hub does not grant", func(scope *native.TokenAnswer) bool { scope.BindingGeneration++; return true }, "the hub does not let session ses_sender"},
		{"an authority of somebody else", func(scope *native.TokenAnswer) bool { scope.OnBehalfOf = "person:other@example.com"; return true }, "the hub does not let session ses_sender"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := startRoleSendRig(t, row.states)
			r.startRoleService(t)
			sent := r.send(t, "ses_sender", "--role", "vacant")
			if sent.code != 2 || !strings.Contains(sent.stderr, row.says) || sent.outcome != "" {
				t.Errorf("the command answered %+v, want exit 2 saying %q", sent, row.says)
			}
		})
	}
}

func TestRoleSendTakesNoOtherAnswerForAStoredMessage(t *testing.T) {
	t.Parallel()
	maybeStored, err := native.EncodeRoleSendAnswer(native.RoleSendAnswer{
		PublicationID: "publish.example-1", Outcome: native.RoleSendOutcomeUnavailable, Reason: native.RoleUnavailableMaybeStored, RetryAfterMS: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	ended, err := native.EncodeRoleSendAnswer(native.RoleSendAnswer{PublicationID: "publish.example-1", Outcome: native.RoleSendOutcomeEnded, Reason: native.RoleEndedExpired})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name            string
		reply           nats.Msg
		outcome, reason string
		says            string
	}{
		{"a message that may be stored", nats.Msg{Data: maybeStored}, "unavailable", "maybe_stored", "with the same --id after 1s"},
		{"a message that has ended", nats.Msg{Data: ended}, "ended", native.RoleEndedExpired, ""},
		{"an error of the service", nats.Msg{Header: nats.Header{micro.ErrorCodeHeader: {"400"}, micro.ErrorHeader: {"the envelope is broken"}}}, "error", "400 the envelope is broken", ""},
		{"an answer of no known form", nats.Msg{Data: []byte(`{"outcome":"stored"}`)}, "error", "role send answer", "with the same --id"},
	} {
		t.Run(row.name, func(t *testing.T) {
			result, code, why := readRoleSendAnswer(&row.reply)
			if code != 3 || result.Outcome != row.outcome || !strings.Contains(result.Reason, row.reason) || !strings.Contains(why, row.says) {
				t.Errorf("the answer reads as %+v, exit %d, saying %q; want %s with the reason %q, exit 3, saying %q", result, code, why, row.outcome, row.reason, row.says)
			}
		})
	}
}

func TestRoleSendRefusesWhatItCannotSend(t *testing.T) {
	t.Parallel()
	whole := []string{"--project", "INFRA", "--role", "reviewer"}
	signedOut := map[string]string{probe.NATSURLsSetting: "nats://127.0.0.1:1"}
	for _, row := range []struct {
		name string
		args []string
		env  map[string]string
		says string
	}{
		{"no role", []string{"--project", "INFRA"}, signedOut, "--role"},
		{"no project", []string{"--role", "reviewer"}, signedOut, "--project"},
		{"a role with its project in it", []string{"--project", "INFRA", "--role", "INFRA.reviewer"}, signedOut, "--role"},
		{"a Legion role of another project", []string{"--project", "OTHER", "--role", "legion-infra-infra-1-reviewer"}, signedOut, "works for project INFRA"},
		{"an unknown flag", append(slices.Clone(whole), "--token", "x"), signedOut, "-token"},
		{"a word too many", append(slices.Clone(whole), "now"), signedOut, `"now"`},
		{"an empty text", append(slices.Clone(whole), "--text", ""), signedOut, "--text"},
		{"an empty id", append(slices.Clone(whole), "--id", ""), signedOut, "--id is empty"},
		{"no hub", whole, map[string]string{}, probe.NATSURLsSetting},
		{"no identity", whole, signedOut, cipherclient.IdentityVar},
		{"no session", whole, map[string]string{
			probe.NATSURLsSetting: "nats://127.0.0.1:1", cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: "/absent",
		}, cipherclient.SessionVar},
		{"help", []string{"--help"}, map[string]string{}, "Exit codes:"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lookup := func(name string) (string, bool) { value, set := row.env[name]; return value, set }
			var stdout, stderr bytes.Buffer
			code := roleSend(clock.Real(), row.args, lookup, &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), row.says) {
				t.Errorf("exit %d, standard output %q, standard error %q, want exit 2 and only an error naming %s", code, stdout.String(), stderr.String(), row.says)
			}
		})
	}
}

func TestTheProbeStartsWithNoArgumentAlone(t *testing.T) {
	t.Parallel()
	nothing := func(string) (string, bool) { return "", false }
	for _, row := range []struct {
		name string
		args []string
		says string
	}{
		{"no argument", nil, probe.ListenerURLSetting + " is required"},
		{"a mistyped command", []string{"role-sned"}, `"role-sned"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(row.args, nothing, func(string) string { return "" }, &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), row.says) {
				t.Errorf("exit %d, standard output %q, standard error %q, want exit 2 saying %s", code, stdout.String(), stderr.String(), row.says)
			}
		})
	}
}
