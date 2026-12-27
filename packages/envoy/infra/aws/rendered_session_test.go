//go:build aws_scenario

package aws_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	scenarioSessionIssuer = "http://session-issuer:8080"
	scenarioSessionSocket = "/tmp/issuer.sock"
	scenarioProject       = "SETUP"
	sessionAccount        = "system:serviceaccount:envoy:sessions"
	identityAccount       = "system:serviceaccount:envoy:identity"
	dispatchAccount       = "system:serviceaccount:envoy:dispatch"
	listenerAudience      = "envoy-listener"
	dispatchListenerToken = "/tmp/dispatch-listener-token"
)

func sessionIssuerSettings() map[string]string {
	return map[string]string{
		"BROKER_K8S_OIDC_ISSUER":           scenarioSessionIssuer,
		"BROKER_K8S_OIDC_AUDIENCE":         "envoy-broker",
		"BROKER_API_ACCOUNTS":              "listener=system:serviceaccount:envoy:listener",
		"BROKER_SERVICE_LOGINS":            "envoy-identity=" + identityAccount,
		"BROKER_POD_REGISTRARS":            identityAccount + "=" + sessionAccount,
		"BROKER_POD_REGISTRATION_AUDIENCE": "envoy-pod-registration",
		"BROKER_EXCHANGE_K8S_AUDIENCE":     "envoy-exchange",
		"BROKER_EXCHANGE_JOB_ACCOUNTS":     sessionAccount + "=" + scenarioProject,
		"BROKER_ACCESS_TOKEN_SECONDS":      "3600",
	}
}

func dispatchRouteSettings() map[string]string {
	return map[string]string{
		"ENVOY_OIDC_ISSUER": scenarioSessionIssuer, "ENVOY_OIDC_AUDIENCE": listenerAudience,
		"ENVOY_OIDC_ACCOUNTS": dispatchAccount, "ENVOY_DISPATCH_PRINCIPAL": dispatchAccount,
	}
}

func (r *scenarioRig) startSessionIssuer(t *testing.T) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	r.issuer = r.start(t, "session-issuer", testcontainers.ContainerRequest{
		Image:          r.envoyImage,
		ConfigModifier: func(c *container.Config) { c.User = "0" },
		Entrypoint:     []string{"/usr/local/bin/envoy-identity"},
		Cmd: []string{
			"issuer", "--key", "/tmp/issuer-key.pem", "--url", scenarioSessionIssuer, "--listen", ":8080", "--lifetime", "1h",
			"--socket", scenarioSessionSocket, "--broker", "http://broker:" + strconv.Itoa(rendering.BrokerPort),
			"--registrar", identityAccount, "--registrar-audience", "envoy-broker", "--sessions", sessionAccount,
			"--registration-audience", "envoy-pod-registration", "--exchange-audience", "envoy-exchange",
			"--readable-token", listenerAudience + "=" + dispatchAccount + "=" + dispatchListenerToken,
		},
		NetworkAliases: map[string][]string{r.network: {"session-issuer"}},
		Files: []testcontainers.ContainerFile{
			{Reader: strings.NewReader(pemOf("PRIVATE KEY", der)), ContainerFilePath: "/tmp/issuer-key.pem", FileMode: 0o600},
		},
		WaitingFor:         wait.ForLog("serves its key set").WithStartupTimeout(time.Minute),
		HostConfigModifier: limited(0.5, 256<<20),
	})
}

func (r *scenarioRig) hubAddress(t *testing.T) string {
	t.Helper()
	return "nats://" + r.address(t, r.hub, rendering.NatsClientPort)
}

type roleCaller struct {
	rig                       *scenarioRig
	kind, identity, contextID string
	scope                     native.CanonicalScope
	options                   func(t *testing.T) []nats.Option
}

type roleSession struct{ roleCaller }

func (r *scenarioRig) newSession(t *testing.T, id string) *roleSession {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	jwk := jose.JSONWebKey{Key: key.Public()}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	body, err := json.Marshal(map[string]string{"session": id, "thumbprint": base64.RawURLEncoding.EncodeToString(sum)})
	require.NoError(t, err)
	code, out := execIn(t, r.issuer, nil, "curl", "-sS", "--fail-with-body", "--unix-socket", scenarioSessionSocket,
		"-H", "Content-Type: application/json", "-d", string(body), "http://envoy-identity/v1/session-token")
	require.Zero(t, code, "the session issuer's token for %s: %s", id, out)
	var issued struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &issued))
	token := r.exchange(t, key, id, issued.Token)
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(key, token, string(nonce))
		return []byte(proof), err
	}
	s := &roleSession{roleCaller{
		rig: r, kind: native.RoleCallerSession, identity: id, scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{scenarioProject}},
		options: func(*testing.T) []nats.Option {
			return []nats.Option{nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token)}
		},
	}}
	s.contextID, err = native.ContextID(id, s.scope.Scope, s.scope.ReadOnly, s.scope.Projects, s.scope.Owner, s.scope.BindingGeneration)
	require.NoError(t, err)
	return s
}

func (r *scenarioRig) dispatchCaller() *roleCaller {
	return &roleCaller{
		rig: r, kind: native.RoleCallerDispatch, identity: scenarioMachine, scope: native.CanonicalScope{Scope: native.RoleScopeAll},
		options: func(t *testing.T) []nats.Option { return r.serviceOptions(t, r.dispatch) },
	}
}

func (r *scenarioRig) exchange(t *testing.T, key *ecdsa.PrivateKey, session, identityToken string) string {
	t.Helper()
	form := url.Values{
		"grant_type": {cipherclient.GrantTypeTokenExchange}, "subject_token": {identityToken},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes}, "session": {session},
	}
	endpoint := "http://" + r.address(t, r.broker.running[brokerName], rendering.BrokerPort) + cipherclient.TokenPath
	nonce := ""
	for range 2 {
		proof, err := dpopproof.Sign(key, http.MethodPost, scenarioBrokerURL+cipherclient.TokenPath, nonce, "")
		require.NoError(t, err)
		status, header, body := post(t, endpoint, "application/x-www-form-urlencoded", form.Encode(), http.Header{"DPoP": {proof}})
		if nonce = header.Get("DPoP-Nonce"); status == http.StatusBadRequest && strings.Contains(body, "use_dpop_nonce") && nonce != "" {
			continue
		}
		require.Equal(t, http.StatusOK, status, "the auth service's access token for %s: %s", session, body)
		var issued struct {
			AccessToken string `json:"access_token"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &issued))
		return issued.AccessToken
	}
	t.Fatalf("the auth service asked %s for a second nonce", session)
	return ""
}

func post(t *testing.T, address, contentType, body string, header http.Header) (int, http.Header, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, address, strings.NewReader(body))
	require.NoError(t, err)
	if header != nil {
		request.Header = header.Clone()
	}
	request.Header.Set("Content-Type", contentType)
	response, err := testbridge.Client.Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, response.Header, string(text)
}

func (r *scenarioRig) connect(t *testing.T, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(r.hubAddress(t), append([]nats.Option{nats.NoReconnect(), nats.Timeout(10 * time.Second), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {})}, options...)...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

type heldToken string

func (h heldToken) Read() (string, error) { return string(h), nil }

func (r *scenarioRig) serviceOptions(t *testing.T, task *ecsTask) []nats.Option {
	t.Helper()
	option, _ := natscred.Service(heldToken(r.token(t, task)))
	return []nats.Option{option}
}

func roleServiceOptions(token string) []nats.Option {
	option, _ := natscred.RoleService(heldToken(token))
	return []nats.Option{option, nats.CustomInboxPrefix(natsgrant.RoleServiceInbox)}
}

func (r *scenarioRig) admits(t *testing.T, options ...nats.Option) bool {
	t.Helper()
	conn, err := nats.Connect(r.hubAddress(t), append(options, nats.NoReconnect(), nats.Timeout(10*time.Second))...)
	if err == nil {
		conn.Close()
		return true
	}
	require.ErrorIs(t, err, nats.ErrAuthorization)
	return false
}

func (r *scenarioRig) bucketsUser(t *testing.T) []nats.Option {
	t.Helper()
	pair, err := nkeys.FromSeed([]byte(r.seeds[bucketsSeedArn]))
	require.NoError(t, err)
	return []nats.Option{nats.Nkey(r.keys[bucketsSeedArn], pair.Sign), nats.CustomInboxPrefix(buckets.InboxPrefix)}
}

func (r *scenarioRig) stored(t *testing.T, subjects ...string) int {
	t.Helper()
	conn := r.connect(t, r.bucketsUser(t)...)
	defer conn.Close()
	js, err := conn.JetStream()
	require.NoError(t, err)
	var held uint64
	for _, subject := range subjects {
		info, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
		require.NoError(t, err)
		held += info.State.Subjects[subject]
	}
	return int(held)
}

func (r *scenarioRig) copies(t *testing.T, m roleMessage, holders ...string) int {
	t.Helper()
	subjects := []string{bus.KeptRoleSubject(m.claimKey())}
	for _, holder := range holders {
		subjects = append(subjects, contracts.LegacyAgentSubject(holder))
	}
	return r.stored(t, subjects...)
}

type roleMessage struct {
	project, role string
	envelope      contracts.Envelope
}

func (r *scenarioRig) message(t *testing.T, role string) roleMessage {
	t.Helper()
	return r.messageTo(t, scenarioProject, role)
}

func (r *scenarioRig) messageTo(t *testing.T, project, role string) roleMessage {
	t.Helper()
	name := role + "-" + randomHex(t, 6)
	return roleMessage{project: project, role: role, envelope: contracts.Envelope{
		EventID: id.New(), Source: "agent", Topic: contracts.RoleTopicPrefix + contracts.RoleClaimKey(project, role),
		DedupeKey: bus.PublishDedupePrefix + name, IssuedAt: time.Now().UnixMilli(), PayloadSummary: "text of " + name, TraceID: id.New(),
	}}
}

func (m roleMessage) itself() roleMessage { return m }

func (m roleMessage) comment() roleMessage {
	m.envelope.Source = "dispatch"
	m.envelope.SourceEventID = bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: uuid.NewString()})
	return m
}

func (m roleMessage) event() roleMessage {
	m.envelope.Source, m.envelope.SourceEventID = "dispatch", "4711"
	m.envelope.DedupeKey = "dispatch.event." + strings.TrimPrefix(m.envelope.DedupeKey, bus.PublishDedupePrefix)
	return m
}

func (m roleMessage) text() string { return m.envelope.PayloadSummary }

func (m roleMessage) claimKey() string { return contracts.RoleClaimKey(m.project, m.role) }

func (c *roleCaller) request(t *testing.T, m roleMessage) native.RoleSendRequest {
	t.Helper()
	if c.kind == native.RoleCallerSession {
		m.envelope.SourceSession = c.identity
	}
	envelope, err := json.Marshal(m.envelope)
	require.NoError(t, err)
	return native.RoleSendRequest{
		PublicationID: m.envelope.DedupeKey, Role: m.role, Project: m.project, Projects: []string{m.project}, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &c.scope},
	}
}

func (c *roleCaller) send(t *testing.T, m roleMessage) native.RoleSendAnswer {
	t.Helper()
	conn := c.rig.connect(t, c.options(t)...)
	defer conn.Close()
	subject, err := native.RoleSendSubject(c.kind, c.identity, c.contextID)
	require.NoError(t, err)
	prefix, err := native.RoleServiceReplyPrefix(c.kind, c.identity, c.contextID)
	require.NoError(t, err)
	body, err := native.EncodeRoleSendRequest(c.request(t, m))
	require.NoError(t, err)
	reply := prefix + "." + nuid.Next()
	replies, err := conn.SubscribeSync(reply)
	require.NoError(t, err)
	require.NoError(t, conn.PublishRequest(subject, reply, body))
	answer, err := replies.NextMsg(native.RolePassWait + 5*time.Second)
	require.NoError(t, err, "the role service's answer to %s", m.envelope.DedupeKey)
	require.Empty(t, answer.Header.Get("Nats-Service-Error"), "the role service's answer to %s", m.envelope.DedupeKey)
	decoded, err := native.DecodeRoleSendAnswer(answer.Data)
	require.NoError(t, err)
	require.Equal(t, m.envelope.DedupeKey, decoded.PublicationID)
	return decoded
}

func (r *scenarioRig) keepAsDispatch(t *testing.T, dispatch *roleCaller, m roleMessage) string {
	t.Helper()
	conn := r.connect(t, dispatch.options(t)...)
	defer conn.Close()
	js, err := conn.JetStream()
	require.NoError(t, err)
	body, err := json.Marshal(m.envelope)
	require.NoError(t, err)
	kept := nats.NewMsg(bus.KeptRoleSubject(m.claimKey()))
	kept.Header.Set(nats.MsgIdHdr, bus.KeptAttemptMsgID(m.envelope.DedupeKey, m.claimKey(), 1))
	kept.Data = body
	_, err = js.PublishMsg(kept)
	require.NoError(t, err)
	return m.envelope.EventID
}

func (r *scenarioRig) listenerURL(t *testing.T, path string) string {
	t.Helper()
	return "http://" + r.address(t, r.listener.running[rendering.ListenerContainerName], rendering.ListenerPort) + path
}

func (r *scenarioRig) listenerCall(t *testing.T, path, token string, body any) (int, string) {
	t.Helper()
	text, err := json.Marshal(body)
	require.NoError(t, err)
	status, _, answer := post(t, r.listenerURL(t, path), "application/json", string(text),
		http.Header{"Authorization": {"Bearer " + token}, listenerwire.ReadsHeader: {listenerwire.ReadsKeyTaken}})
	return status, answer
}

func (r *scenarioRig) publish(t *testing.T, caller *roleCaller, m roleMessage) string {
	t.Helper()
	request, token := listenerwire.PublishRequest{Topic: m.envelope.Topic}, r.listenerToken
	request.Source, request.Message = m.envelope.Source, m.text()
	request.IdempotencyKey = strings.TrimPrefix(m.envelope.DedupeKey, bus.PublishDedupePrefix)
	if caller.kind == native.RoleCallerDispatch {
		comment, ok := bus.ParseDispatchPostEventID(m.envelope.SourceEventID)
		require.True(t, ok, m.envelope.SourceEventID)
		code, out := execIn(t, r.issuer, nil, "cat", dispatchListenerToken)
		require.Zero(t, code, out)
		request.DispatchPost, token = &comment, strings.TrimSpace(out)
	} else {
		request.SourceSession = caller.identity
	}
	status, answer := r.listenerCall(t, "/v1/messages/publish", token, request)
	require.Equal(t, http.StatusAccepted, status, answer)
	var published listenerwire.PublishResponse
	require.NoError(t, json.Unmarshal([]byte(answer), &published), answer)
	return published.EventID
}

func (r *scenarioRig) deliverWebhook(t *testing.T, number int) (subject string, status int) {
	t.Helper()
	const owner, repository = "example", "setup"
	body := fmt.Sprintf(`{"action":"opened","repository":{"name":%q,"full_name":%q,"owner":{"login":%q}},"sender":{"login":%q,"type":"User"},`+
		`"issue":{"number":%d,"title":"a setup's issue","html_url":"https://github.com/%s/%s/issues/%d","user":{"login":%q}}}`,
		repository, owner+"/"+repository, owner, owner, number, owner, repository, number, owner)
	mac := hmac.New(sha256.New, []byte(r.webhookSecret))
	mac.Write([]byte(body))
	status, _, _ = post(t, r.listenerURL(t, "/webhook/github"), "application/json", body, http.Header{
		"X-Github-Event": {"issues"}, "X-Github-Delivery": {uuid.NewString()}, "X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))},
	})
	return contracts.GithubSubject(owner, repository, fmt.Sprintf("issue.%d", number)), status
}

type roleHolder struct {
	session *roleSession
	process string
	texts   chan string
}

func (r *scenarioRig) newHolder(t *testing.T, id string) *roleHolder {
	t.Helper()
	h := &roleHolder{session: r.newSession(t, id), process: "process-" + id, texts: make(chan string, 64)}
	conn := r.connect(t, h.session.options(t)...)
	_, err := conn.Subscribe(bus.DeliverSubject(id), func(frame *nats.Msg) {
		if frame.Header.Get(bus.ConnectionProbeHeader) == "1" {
			_ = frame.Respond([]byte(bus.RelayReplyDone))
			return
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(frame.Data, &envelope); err != nil {
			t.Errorf("%s got a frame it cannot read: %v", id, err)
			return
		}
		h.texts <- envelope.PayloadSummary
		_ = frame.Respond([]byte(bus.RelayReplyReceived))
		_ = frame.Respond([]byte(bus.RelayReplyDone))
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	status, answer := r.listenerCall(t, "/v1/interests/subscribe", r.listenerToken, map[string]any{
		"session_id": id, "topics": []string{}, "dir": "/tmp", "client_instance_id": h.process,
		"delivery": map[string]any{"consumer": true, "epoch": "aws-scenario"},
	})
	require.Equal(t, http.StatusOK, status, answer)
	return h
}

func (h *roleHolder) claim(t *testing.T, role string) {
	t.Helper()
	status, answer := h.session.rig.listenerCall(t, "/v1/roles/set", h.session.rig.listenerToken, map[string]any{
		"session_id": h.session.identity, "role": contracts.RoleClaimKey(scenarioProject, role), "client_instance_id": h.process,
	})
	require.Equal(t, http.StatusOK, status, answer)
}

func (h *roleHolder) until(t *testing.T, last string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var got []string
	for {
		select {
		case text := <-h.texts:
			if got = append(got, text); text == last {
				return got
			}
		case <-ctx.Done():
			t.Fatalf("%s did not get %q; it got %q", h.session.identity, last, got)
		}
	}
}

func (h *roleHolder) requireOnce(t *testing.T, sender *roleSession, role string, texts ...string) {
	t.Helper()
	last := h.session.rig.message(t, role)
	require.Equal(t, native.RoleSendOutcomeDelivered, sender.send(t, last).Outcome)
	got := h.until(t, last.text())
	slices.Sort(got)
	want := append(slices.Clone(texts), last.text())
	slices.Sort(want)
	require.Equal(t, want, got)
}

func (r *scenarioRig) refuses(t *testing.T, options []nats.Option, act func(*nats.Conn) error) bool {
	t.Helper()
	conn := r.connect(t, options...)
	defer conn.Close()
	require.NoError(t, act(conn))
	require.NoError(t, conn.Flush())
	err := conn.LastError()
	if err != nil {
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
	}
	return err != nil
}
