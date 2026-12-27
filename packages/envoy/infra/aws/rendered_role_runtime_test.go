//go:build aws_scenario

package aws_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	roleServiceName       = rendering.RoleServiceContainerName
	scenarioSessionIssuer = "http://session-issuer:8080"
	scenarioBrokerPublic  = "https://secrets.example.internal"
	scenarioProject       = "SETUP"
	scenarioSessionID     = "ses-aws-sender"
	scenarioHolderID      = "ses-aws-holder"
	scenarioFaultProxy    = "nats-fault-proxy"
	scenarioSessionSocket = "/tmp/issuer.sock"
)

type roleReadyAnswer struct {
	Ready      bool   `json:"ready"`
	Generation uint64 `json:"generation"`
}

func (r *scenarioRig) serviceAuthorityAddress(t *testing.T) string {
	t.Helper()
	return rendering.AuthorityServiceAddress(scenarioPGHost)
}

func (r *scenarioRig) mappedEndpoint(t *testing.T, c testcontainers.Container, port string) string {
	t.Helper()
	host, err := c.Host(r.ctx)
	require.NoError(t, err)
	mapped, err := c.MappedPort(r.ctx, nat.Port(port))
	require.NoError(t, err)
	return fmt.Sprintf("%s:%s", host, mapped.Port())
}

func (r *scenarioRig) hubClientURL(t *testing.T) string {
	t.Helper()
	return "nats://" + r.mappedEndpoint(t, r.hub, "4222/tcp")
}

func (r *scenarioRig) brokerHTTPURL(t *testing.T) string {
	t.Helper()
	return "http://" + r.mappedEndpoint(t, r.brokerTask.running[brokerName], strconv.Itoa(rendering.BrokerPort)+"/tcp")
}

func (r *scenarioRig) listenerHTTPURL(t *testing.T, task *ecsTask) string {
	t.Helper()
	return "http://" + r.mappedEndpoint(t, task.running[rendering.ListenerContainerName], strconv.Itoa(rendering.ListenerPort)+"/tcp")
}

func (r *scenarioRig) startSessionIssuer(t *testing.T) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	r.sessionIssuerKey = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	r.sessionIssuer = r.start(t, "session-issuer", testcontainers.ContainerRequest{
		Image:          r.envoyImage,
		ConfigModifier: func(c *container.Config) { c.User = "0" },
		Entrypoint:     []string{"/usr/local/bin/envoy-identity"},
		Cmd: []string{
			"issuer",
			"--key", "/tmp/issuer-key.pem",
			"--url", scenarioSessionIssuer,
			"--listen", ":8080",
			"--lifetime", "1h",
			"--socket", scenarioSessionSocket,
			"--broker", "http://broker:" + strconv.Itoa(rendering.BrokerPort),
			"--registrar", "system:serviceaccount:envoy:identity",
			"--registrar-audience", "envoy-broker",
			"--sessions", "system:serviceaccount:envoy:sessions",
			"--registration-audience", "envoy-pod-registration",
			"--exchange-audience", "envoy-exchange",
			"--token", "envoy-broker=system:serviceaccount:envoy:proof-inspector=/tmp/introspection-token",
		},
		NetworkAliases: map[string][]string{r.network: {"session-issuer"}},
		Files: []testcontainers.ContainerFile{
			{Reader: bytes.NewReader(r.sessionIssuerKey), ContainerFilePath: "/tmp/issuer-key.pem", FileMode: 0o600},
		},
		WaitingFor:         wait.ForLog("serves its key set").WithStartupTimeout(time.Minute),
		HostConfigModifier: limited(0.5, 256<<20),
	})
}

func (r *scenarioRig) roleServiceDefinitions(t *testing.T, authorityAddress string) []ecsContainer {
	t.Helper()
	containers := ecsContainers(t, rendered(t, "role-service-containers",
		"--image", r.envoyImage,
		"--nats-url", scenarioHubURL,
		"--nats-audience", scenarioAudience,
		"--authority-address", authorityAddress,
		"--region", scenarioRegion,
		"--log-group", "/ecs/example-roles", "--project-access-mode", "named-only"))
	require.Len(t, containers, 2, "the role service's task is the runtime and its token writer")
	require.Equal(t, roleServiceName, containers[0].Name)
	require.Equal(t, writerName, containers[1].Name)
	require.Equal(t, map[string]string{"ENVOY_ROLE_PROJECT_ACCESS_MODE": "named-only"}, projectAccessEnvironment(containers[0].env()))
	return containers
}

func (r *scenarioRig) roleServiceTask(t *testing.T, lifetime, authorityAddress string) *ecsTask {
	t.Helper()
	containers := r.roleServiceDefinitions(t, authorityAddress)
	env := r.taskEnv(roleRuntimeArn)
	env["PGPASSWORD"] = r.users[rendering.AuthorityServiceUser]
	return r.newTask("role-service", []ecsContainer{containers[0], withLifetime(containers[1], lifetime)}, env, nil,
		map[string]string{roleServiceName: "role-service"})
}

func (r *scenarioRig) roleServiceHTTP(t *testing.T, task *ecsTask, path string) (int, string) {
	t.Helper()
	c := task.running[roleServiceName]
	r.requireRunning(t, c, task.family+"/"+roleServiceName)
	code, out := execIn(t, c, nil, "curl", "-sS", "-w", "\n%{http_code}", "http://127.0.0.1:"+strconv.Itoa(rendering.RoleServicePort)+path)
	if code != 0 {
		return 0, out
	}
	trimmed := strings.TrimRight(out, "\r\n")
	idx := strings.LastIndex(trimmed, "\n")
	if idx < 0 {
		status, err := strconv.Atoi(trimmed)
		if err != nil {
			return 0, out
		}
		return status, ""
	}
	status, err := strconv.Atoi(trimmed[idx+1:])
	if err != nil {
		return 0, out
	}
	return status, trimmed[:idx]
}

func (r *scenarioRig) awaitRoleServiceReady(t *testing.T, task *ecsTask, bound time.Duration) roleReadyAnswer {
	t.Helper()
	return within(t, bound, task.family+" /readyz returning 200 ready", func() (roleReadyAnswer, bool) {
		status, body := r.roleServiceHTTP(t, task, "/readyz")
		if status != http.StatusOK {
			return roleReadyAnswer{}, false
		}
		var answer roleReadyAnswer
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			return roleReadyAnswer{}, false
		}
		return answer, answer.Ready && answer.Generation > 0
	})
}

func (r *scenarioRig) requireRoleServiceNotReady(t *testing.T, task *ecsTask, bound time.Duration) {
	t.Helper()
	within(t, bound, task.family+" /healthz returning 200 while /readyz returns 503", func() (string, bool) {
		hStatus, hBody := r.roleServiceHTTP(t, task, "/healthz")
		rStatus, rBody := r.roleServiceHTTP(t, task, "/readyz")
		return fmt.Sprintf("healthz=%d(%s) readyz=%d(%s)", hStatus, hBody, rStatus, rBody),
			hStatus == http.StatusOK && rStatus == http.StatusServiceUnavailable
	})
	status, body := r.roleServiceHTTP(t, task, "/readyz")
	require.Equal(t, http.StatusServiceUnavailable, status, body)
	var answer roleReadyAnswer
	require.NoError(t, json.Unmarshal([]byte(body), &answer), body)
	require.False(t, answer.Ready)
}

func (r *scenarioRig) introspectSession(t *testing.T, sessionID, token string, expected native.CanonicalScope) native.CanonicalScope {
	t.Helper()
	code, bearer := execIn(t, r.sessionIssuer, nil, "cat", "/tmp/introspection-token")
	require.Zero(t, code, "read the proof inspector's own API token")
	req, err := http.NewRequestWithContext(r.ctx, http.MethodPost,
		r.brokerHTTPURL(t)+ciphertoken.IntrospectPath, strings.NewReader(url.Values{"token": {token}}.Encode()))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearer))
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "introspect the real broker session token")
	var answer ciphertoken.Introspection
	require.NoError(t, json.Unmarshal(body, &answer))
	caller, err := ciphertoken.SessionCaller(answer)
	require.NoError(t, err, "the real broker token must identify a native session")
	require.Equal(t, sessionID, caller.Session)
	require.GreaterOrEqual(t, answer.BindingGeneration, int64(0))
	scope := native.CanonicalScope{
		Scope: caller.ProjectScope, ReadOnly: caller.ReadOnly, ApproveOnly: caller.ApproveOnly,
		Projects: slices.Clone(caller.Projects), Owner: answer.Owner, BindingGeneration: uint64(answer.BindingGeneration),
	}
	require.Equal(t, expected, scope, "the broker must mint exactly the session authority exercised by SEND")
	return scope
}

type awsProofSession struct {
	rig         *scenarioRig
	sessionID   string
	key         *ecdsa.PrivateKey
	accessToken string
	scope       native.CanonicalScope
	contextID   string
	conn        *nats.Conn
	issuedAt    int64
	receiptMu   sync.Mutex
	receipts    map[string]uint64
}

type awsDeliveredFrame struct {
	Envelope contracts.Envelope
	Sequence uint64
}

func (s *awsProofSession) watchDelivery(t *testing.T) (<-chan awsDeliveredFrame, func()) {
	t.Helper()
	frames := make(chan awsDeliveredFrame, 64)
	sub, err := s.conn.Subscribe(bus.DeliverSubject(s.sessionID), func(msg *nats.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			if err := msg.Respond([]byte(bus.RelayReplyDone)); err != nil {
				t.Errorf("holder %s answering connection probe: %v", s.sessionID, err)
			}
			return
		}
		var frame awsDeliveredFrame
		if err := json.Unmarshal(msg.Data, &frame.Envelope); err != nil {
			t.Errorf("holder %s decoding delivered frame: %v", s.sessionID, err)
			return
		}
		sequence, err := strconv.ParseUint(msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		if err != nil {
			t.Errorf("holder %s received no valid stream sequence: %v", s.sessionID, err)
			return
		}
		frame.Sequence = sequence
		for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
			if err := msg.Respond([]byte(word)); err != nil {
				t.Errorf("holder %s replying %s: %v", s.sessionID, word, err)
				return
			}
		}
		s.receiptMu.Lock()
		if s.receipts == nil {
			s.receipts = map[string]uint64{}
		}
		s.receipts[frame.Envelope.EventID] = frame.Sequence
		s.receiptMu.Unlock()
		select {
		case frames <- frame:
		default:
			t.Errorf("holder %s received more frames than the proof can retain", s.sessionID)
		}
	})
	require.NoError(t, err, "holder subscribing to the listener's durable-consumer relay")
	require.NoError(t, s.conn.FlushTimeout(5*time.Second))
	return frames, func() { require.NoError(t, sub.Unsubscribe()) }
}

func (s *awsProofSession) awaitDelivery(t *testing.T, frames <-chan awsDeliveredFrame, publicationID string) awsDeliveredFrame {
	t.Helper()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case frame := <-frames:
			if frame.Envelope.EventID == publicationID {
				return frame
			}
		case <-timer.C:
			t.Fatalf("holder %s did not receive publication %s from the listener's durable consumer", s.sessionID, publicationID)
		}
	}
}

func (r *scenarioRig) newProofSession(t *testing.T, sessionID string) *awsProofSession {
	t.Helper()
	return r.newProofSessionOn(t, sessionID, r.sessionIssuer, native.CanonicalScope{Scope: "named", Projects: []string{scenarioProject}})
}

func (r *scenarioRig) newProofSessionOn(t *testing.T, sessionID string, issuer testcontainers.Container, expected native.CanonicalScope) *awsProofSession {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	jwk := jose.JSONWebKey{Key: key.Public()}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	require.NoError(t, err)
	jkt := base64.RawURLEncoding.EncodeToString(sum)

	reqBody, err := json.Marshal(map[string]string{"session": sessionID, "thumbprint": jkt})
	require.NoError(t, err)
	code, out := execIn(t, issuer, nil, "curl", "-fsS",
		"--unix-socket", scenarioSessionSocket,
		"-H", "Content-Type: application/json",
		"-d", string(reqBody),
		"http://envoy-identity/v1/session-token")
	require.Zero(t, code, "mint and register session %s through issuer socket", sessionID)
	var issued struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &issued), "decode issuer session token response")
	require.NotEmpty(t, issued.Token)

	accessToken := r.exchangeSessionToken(t, key, sessionID, issued.Token)
	scope := r.introspectSession(t, sessionID, accessToken, expected)
	contextID, err := native.ContextID(sessionID, scope.Scope, scope.ReadOnly, scope.Projects, scope.Owner, scope.BindingGeneration)
	require.NoError(t, err)

	s := &awsProofSession{
		rig: r, sessionID: sessionID, key: key, accessToken: accessToken, scope: scope, contextID: contextID,
		issuedAt: time.Now().UnixMilli(),
	}
	s.reconnect(t)
	t.Cleanup(func() {
		if s.conn != nil {
			s.conn.Close()
		}
	})
	return s
}

func (r *scenarioRig) exchangeSessionToken(t *testing.T, key *ecdsa.PrivateKey, sessionID, podToken string) string {
	t.Helper()
	form := url.Values{
		"grant_type":         {cipherclient.GrantTypeTokenExchange},
		"subject_token":      {podToken},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
		"session":            {sessionID},
	}
	endpoint := r.brokerHTTPURL(t) + cipherclient.TokenPath
	proofURL := scenarioBrokerPublic + cipherclient.TokenPath
	var nonce string
	for range 2 {
		proof, err := dpopproof.Sign(key, http.MethodPost, proofURL, nonce, "")
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(r.ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("DPoP", proof)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.NoError(t, readErr)
		if resp.StatusCode == http.StatusBadRequest {
			var errResp struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &errResp) == nil && errResp.Error == "use_dpop_nonce" && resp.Header.Get("DPoP-Nonce") != "" {
				nonce = resp.Header.Get("DPoP-Nonce")
				continue
			}
		}
		require.Equal(t, http.StatusOK, resp.StatusCode, "exchange session token for %s", sessionID)
		var tokenResp struct {
			AccessToken string `json:"access_token"`
		}
		require.NoError(t, json.Unmarshal(body, &tokenResp), "decode broker access token response")
		require.NotEmpty(t, tokenResp.AccessToken)
		return tokenResp.AccessToken
	}
	t.Fatalf("broker token exchange for %s did not succeed after DPoP nonce retry", sessionID)
	return ""
}

func (s *awsProofSession) reconnect(t *testing.T) {
	t.Helper()
	if s.conn != nil {
		s.conn.Close()
	}
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(s.key, s.accessToken, string(nonce))
		return []byte(proof), err
	}
	conn, err := nats.Connect(s.rig.hubClientURL(t),
		nats.UserJWT(func() (string, error) { return "-", nil }, sign),
		nats.Token(s.accessToken),
		nats.NoReconnect(),
		nats.ReconnectBufSize(-1),
		nats.Timeout(10*time.Second),
	)
	require.NoError(t, err, "connect session %s through callout", s.sessionID)
	s.conn = conn
}

func (s *awsProofSession) sendRoleRaw(ctx context.Context, role, pubID, summary string) (native.RoleSendAnswer, error) {
	subject, err := native.RoleSendSubject("session", s.sessionID, s.contextID)
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	prefix, err := native.RoleServiceReplyPrefix("session", s.sessionID, s.contextID)
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	claimKey := contracts.RoleClaimKey(scenarioProject, role)
	envelope, err := json.Marshal(contracts.Envelope{
		EventID:        pubID,
		Source:         "agent",
		SourceEventID:  pubID,
		SourceSession:  s.sessionID,
		Topic:          contracts.RoleTopicPrefix + claimKey,
		DedupeKey:      pubID,
		IssuedAt:       s.issuedAt,
		PayloadSummary: summary,
		TraceID:        "trace-" + pubID,
	})
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	payload, err := native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: pubID,
		Role:          role,
		Project:       scenarioProject,
		Envelope:      envelope,
		DeliveryMode:  "ordinary",
		Authority:     native.RoleRequestAuthority{Scope: &s.scope},
	})
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	inbox := prefix + "." + nuid.Next()
	sub, err := s.conn.SubscribeSync(inbox)
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := s.conn.FlushTimeout(5 * time.Second); err != nil {
		return native.RoleSendAnswer{}, err
	}
	if err := s.conn.PublishMsg(&nats.Msg{Subject: subject, Reply: inbox, Data: payload}); err != nil {
		return native.RoleSendAnswer{}, err
	}
	msg, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	if status := msg.Header.Get("Nats-Service-Error-Code"); status != "" {
		return native.RoleSendAnswer{}, fmt.Errorf("role service error %s: %s", status, msg.Header.Get("Nats-Service-Error"))
	}
	return native.DecodeRoleSendAnswer(msg.Data)
}

func (s *awsProofSession) sendRole(t *testing.T, role, pubID, summary string) native.RoleSendAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(s.rig.ctx, 30*time.Second)
	defer cancel()
	answer, err := s.sendRoleRaw(ctx, role, pubID, summary)
	require.NoError(t, err, "session %s role send %s to %s", s.sessionID, pubID, role)
	return answer
}

func (r *scenarioRig) registerAndClaimRole(t *testing.T, listener *ecsTask, holderSession, process, role string) {
	t.Helper()
	base := r.listenerHTTPURL(t, listener)
	call := func(path string, body any) {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(r.ctx, http.MethodPost, base+path, bytes.NewReader(raw))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+r.listenerToken)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		out, readErr := io.ReadAll(resp.Body)
		require.NoError(t, readErr)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusOK, resp.StatusCode, "POST %s: %s", path, string(out))
	}
	call("/v1/interests/subscribe", map[string]any{
		"session_id":         holderSession,
		"topics":             []string{},
		"dir":                "/tmp",
		"client_instance_id": process,
		"delivery":           map[string]any{"consumer": true, "epoch": "aws-proof"},
	})
	call("/v1/roles/set", map[string]any{
		"session_id":         holderSession,
		"role":               contracts.RoleClaimKey(scenarioProject, role),
		"client_instance_id": process,
	})
}

type staticTokenReader struct{ token string }

func (s staticTokenReader) Read() (string, error) { return s.token, nil }

func (r *scenarioRig) openRoleStorage(t *testing.T, token string) (*jsstore.Bucket, *jsstore.Mailbox, func()) {
	return r.openRoleStorageStream(t, token, bus.Stream)
}

func (r *scenarioRig) openRoleStorageStream(t *testing.T, token, stream string) (*jsstore.Bucket, *jsstore.Mailbox, func()) {
	t.Helper()
	opt, _ := natscred.RoleStorage(staticTokenReader{token: token})
	conn, err := nats.Connect(r.hubClientURL(t),
		opt,
		nats.CustomInboxPrefix(natsgrant.RoleStorageInbox),
		nats.NoReconnect(),
		nats.ReconnectBufSize(-1),
		nats.Timeout(10*time.Second),
	)
	require.NoError(t, err, "connect role-service-storage inspector through callout")
	attempt, cancel := context.WithCancel(r.ctx)
	bucket, err := jsstore.NewBucket(attempt, conn, rolelease.LeaseBucket)
	if err != nil {
		cancel()
		conn.Close()
		require.NoError(t, err)
	}
	notifications, err := jsstore.NewMailbox(attempt, conn, stream)
	if err != nil {
		cancel()
		conn.Close()
		require.NoError(t, err)
	}
	return bucket, notifications, func() {
		cancel()
		conn.Close()
	}
}

func (r *scenarioRig) readAdmission(t *testing.T, token string, generation uint64, sessionID, pubID string) (string, rolelease.SendRecord) {
	t.Helper()
	bucket, _, closeStorage := r.openRoleStorage(t, token)
	defer closeStorage()
	hash := rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: sessionID, Session: sessionID}, pubID)
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: generation, IDHash: hash})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(r.ctx, 15*time.Second)
	defer cancel()
	entry, err := bucket.Get(ctx, key)
	require.NoError(t, err, "read durable admission %s", key)
	require.False(t, entry.Deleted, "admission %s was deleted", key)
	record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
	require.NoError(t, err, "decode durable admission %s", key)
	require.NotNil(t, record.Send, "admission %s holds no SEND arm", key)
	return key, *record.Send
}

func (r *scenarioRig) matchingCopies(t *testing.T, token, subject, pubID string) []rolelease.MailboxCopy {
	t.Helper()
	return r.matchingCopiesIn(t, token, bus.Stream, subject, pubID)
}

func (r *scenarioRig) matchingCopiesIn(t *testing.T, token, stream, subject, pubID string) []rolelease.MailboxCopy {
	t.Helper()
	_, notifications, closeStorage := r.openRoleStorageStream(t, token, stream)
	defer closeStorage()
	ctx, cancel := context.WithTimeout(r.ctx, 15*time.Second)
	defer cancel()
	var matched []rolelease.MailboxCopy
	var after uint64
	for {
		copies, err := notifications.Copies(ctx, subject, after, 64)
		require.NoError(t, err, "scan %s in %s", subject, stream)
		if len(copies) == 0 {
			return matched
		}
		for _, c := range copies {
			after = c.Sequence
			var env contracts.Envelope
			if c.PublicationID == pubID || json.Unmarshal(c.Body, &env) == nil && (env.EventID == pubID || env.DedupeKey == pubID) {
				matched = append(matched, c)
			}
		}
	}
}

func (r *scenarioRig) requireNeverAdmittedAsRoleService(t *testing.T, task *ecsTask, c ecsContainer, volumes map[string]string, what string) {
	t.Helper()
	control := r.startContainer(t, task, c, volumes)
	defer r.terminate(t, control)
	ip := r.ip(t, control)
	within(t, 30*time.Second, what+" reaching an attributable authentication refusal", func() (string, bool) {
		for _, connection := range r.connections(t) {
			if connection.IP == ip {
				require.False(t, strings.HasPrefix(connection.AuthorizedUser, "role-service-"),
					"%s was admitted as %s", what, connection.AuthorizedUser)
			}
		}
		log := logsOf(control)
		lower := strings.ToLower(log)
		refused := strings.Contains(lower, "authorization violation") || strings.Contains(lower, "authentication") ||
			strings.Contains(lower, "authorization error")
		return "the runtime must log its refused NATS connection", refused
	})
	code, out := execIn(t, control, nil, "curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}",
		"http://127.0.0.1:"+strconv.Itoa(rendering.RoleServicePort)+"/readyz")
	require.Zero(t, code)
	require.Equal(t, "503", strings.TrimSpace(out), what+" became ready with the wrong principal")
}

func (r *scenarioRig) currentAuthorityToken(t *testing.T) string {
	t.Helper()
	token := r.superuserSQL(t, rendering.AuthorityDatabase, "SELECT token::text FROM role_generation_current")
	require.NotEmpty(t, token)
	return token
}

func (r *scenarioRig) restoreAuthorityAndPlantNewerKey(t *testing.T, storageToken, olderToken string, plantedGen uint64) {
	t.Helper()
	bucket, _, closeStorage := r.openRoleStorage(t, storageToken)
	defer closeStorage()
	batch, err := rolelease.StartForward(plantedGen, time.Now().UTC(), nil)
	require.NoError(t, err)
	require.NotNil(t, batch)
	ctx, cancel := context.WithTimeout(r.ctx, 15*time.Second)
	defer cancel()
	_, err = bucket.Apply(ctx, *batch)
	require.NoError(t, err, "plant newer generation key fwd.%d", plantedGen)
	r.superuserSQL(t, rendering.AuthorityDatabase, "UPDATE role_generation_current SET token = '"+olderToken+"'::uuid")
}

const completionProxySource = `package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
)

func main() {
	listen := flag.String("listen", ":4222", "")
	upstream := flag.String("upstream", "nats:4222", "")
	control := flag.String("control", ":4223", "")
	prefix := flag.String("withhold-prefix", "envoy.roles.v1.complete.listener.", "")
	flag.Parse()

	var armed atomic.Bool
	armed.Store(true)
	var held atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/held", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%d\n", held.Load())
	})
	go func() { _ = http.ListenAndServe(*control, mux) }()

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		panic(err)
	}
	fmt.Println("completion-proxy: listening")
	for {
		client, err := ln.Accept()
		if err != nil {
			continue
		}
		go handle(client, *upstream, *prefix, &armed, &held)
	}
}

func handle(client net.Conn, upstream, prefix string, armed *atomic.Bool, held *atomic.Int64) {
	defer client.Close()
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(string(line))
		if len(fields) >= 3 && (fields[0] == "PUB" || fields[0] == "HPUB") {
			total, parseErr := strconv.Atoi(fields[len(fields)-1])
			if parseErr != nil || total < 0 {
				return
			}
			payload := make([]byte, total+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
			if armed.Load() && strings.HasPrefix(fields[1], prefix) {
				held.Add(1)
				continue
			}
			if _, err := server.Write(line); err != nil {
				return
			}
			if _, err := server.Write(payload); err != nil {
				return
			}
			continue
		}
		if _, err := server.Write(line); err != nil {
			return
		}
	}
}
`

func completionProxyBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "completion-proxy")
	require.NoError(t, os.WriteFile(src, []byte(completionProxySource), 0o600))
	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "build proof-local completion proxy: %s", out)
	return bin
}

func (r *scenarioRig) startCompletionProxy(t *testing.T) testcontainers.Container {
	t.Helper()
	return r.start(t, scenarioFaultProxy, testcontainers.ContainerRequest{
		Image:          r.envoyImage,
		Entrypoint:     []string{"/proxy/completion-proxy"},
		Cmd:            []string{"--listen", ":4222", "--upstream", "nats:4222", "--control", ":4223"},
		NetworkAliases: map[string][]string{r.network: {scenarioFaultProxy}},
		Files: []testcontainers.ContainerFile{
			{HostFilePath: completionProxyBinary(t), ContainerFilePath: "/proxy/completion-proxy", FileMode: 0o755},
		},
		WaitingFor:         wait.ForLog("completion-proxy: listening").WithStartupTimeout(time.Minute),
		HostConfigModifier: limited(0.5, 256<<20),
	})
}

func (r *scenarioRig) completionProxyHeld(t *testing.T, proxy testcontainers.Container) int {
	t.Helper()
	code, out := execIn(t, proxy, nil, "curl", "-fsS", "http://127.0.0.1:4223/held")
	if code != 0 {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0
	}
	return n
}

func (r *scenarioRig) listenerTaskWithNatsURL(t *testing.T, lifetime, overrideNatsURL string) *ecsTask {
	t.Helper()
	task := r.listenerTask(t, lifetime)
	if overrideNatsURL != "" {
		for i := range task.containers {
			if task.containers[i].Name != rendering.ListenerContainerName {
				continue
			}
			env := slices.Clone(task.containers[i].Environment)
			for j := range env {
				if env[j].Name == "NATS_URLS" {
					env[j].Value = overrideNatsURL
				}
			}
			task.containers[i].Environment = env
		}
	}
	return task
}
