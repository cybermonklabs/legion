//go:build aws_scenario

package aws_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	publicDispatchAudience  = "envoy-dispatch"
	publicDispatchHost      = "dispatch-frontdoor"
	publicTailnetHost       = "dispatch.proxy-only.invalid"
	publicTailnetSecret     = "arn:aws:secretsmanager:us-west-2:000000000000:secret:example/role-client"
	publicDispatchTokenFile = "/run/envoy-dispatch-token/token"
	publicDispatchWriter    = "dispatch-token-writer"
	publicRole              = "public-proof-role"
)

func (r *scenarioRig) publicDispatchTask(t *testing.T) *ecsTask {
	t.Helper()
	definitions := ecsContainers(t, rendered(t, "dispatch-containers", "--name", dispatchName, "--image", r.envoyImage,
		"--public-url", "https://"+publicDispatchHost, "--nats-url", scenarioHubURL,
		"--envoy-url", "http://listener:"+strconv.Itoa(rendering.ListenerPort), "--files-bucket", "example-dispatch-files",
		"--region", scenarioRegion, "--log-group", "/ecs/dispatch",
		"--credentials-secret-arn", scenarioSecretsArn+"database", "--signing-key-secret-arn", scenarioSecretsArn+"signing-key",
		"--agent-token-secret-arn", scenarioSecretsArn+"agent-token", "--envoy-api-token-secret-arn", scenarioSecretsArn+"envoy-token",
		"--nats-audience", scenarioAudience, "--oidc-issuer", "aws="+scenarioIssuer,
		"--oidc-audience", publicDispatchAudience, "--oidc-sts-issuer", "aws", "--project-visibility-reader", roleRuntimeArn+"=aws"))
	for i := range definitions {
		if definitions[i].Name == writerName {
			definitions[i] = withLifetime(definitions[i], scenarioLifetime)
		}
	}
	return r.newTask("public-dispatch", definitions, r.taskEnv(dispatchRoleArn), r.dispatchSecrets, map[string]string{dispatchName: "dispatch"})
}

func (r *scenarioRig) proofBinary(t *testing.T) string {
	t.Helper()
	if r.fixtureBinary == "" {
		r.fixtureBinary = fakeSTSBinary(t)
	}
	return r.fixtureBinary
}

func (r *scenarioRig) publicIssuer(t *testing.T) testcontainers.Container {
	t.Helper()
	return r.start(t, "public-session-issuer", testcontainers.ContainerRequest{
		Image:          r.envoyImage,
		ConfigModifier: func(c *container.Config) { c.User = "0" },
		Entrypoint:     []string{"/usr/local/bin/envoy-identity"},
		Cmd: []string{"issuer", "--key", "/tmp/issuer-key.pem", "--url", scenarioSessionIssuer, "--listen", ":8080",
			"--lifetime", "1h", "--socket", scenarioSessionSocket, "--broker", "http://broker:" + strconv.Itoa(rendering.BrokerPort),
			"--registrar", "system:serviceaccount:envoy:identity", "--registrar-audience", "envoy-broker",
			"--sessions", "system:serviceaccount:envoy:public-sessions", "--registration-audience", "envoy-pod-registration", "--exchange-audience", "envoy-exchange"},
		Files:      []testcontainers.ContainerFile{{Reader: bytes.NewReader(r.sessionIssuerKey), ContainerFilePath: "/tmp/issuer-key.pem", FileMode: 0o600}},
		WaitingFor: wait.ForLog("serves its key set").WithStartupTimeout(time.Minute),
	})
}

func (r *scenarioRig) frontdoor(t *testing.T, host string) testcontainers.Container {
	t.Helper()
	cert, key := r.issue(t, host)
	req := testcontainers.ContainerRequest{
		Image: r.envoyImage, Entrypoint: []string{"/proof/fakests"},
		ConfigModifier: func(c *container.Config) { c.User = "0" },
		Cmd:            []string{"proof-frontdoor", "--listen", ":443", "--upstream", "http://dispatch:" + strconv.Itoa(rendering.DispatchPort), "--cert", "/proof/cert.pem", "--key", "/proof/key.pem"},
		NetworkAliases: map[string][]string{r.network: {host}},
		Files: []testcontainers.ContainerFile{
			{HostFilePath: r.proofBinary(t), ContainerFilePath: "/proof/fakests", FileMode: 0o755},
			{Reader: strings.NewReader(cert), ContainerFilePath: "/proof/cert.pem", FileMode: 0o644},
			{Reader: strings.NewReader(key), ContainerFilePath: "/proof/key.pem", FileMode: 0o644},
		},
		WaitingFor: wait.ForLog("proof-frontdoor: ready").WithStartupTimeout(time.Minute),
	}
	if host == publicTailnetHost {
		req.NetworkAliases = nil
	}
	return r.start(t, "dispatch-tls-"+host, req)
}

func (r *scenarioRig) publicRoleTask(t *testing.T, lifetime string, tailnet bool, namespace testcontainers.Container) *ecsTask {
	t.Helper()
	args := []string{"role-service-containers", "--image", r.envoyImage, "--nats-url", "nats://public-nats-observer:4222", "--nats-audience", scenarioAudience,
		"--authority-address", r.serviceAuthorityAddress(t), "--region", scenarioRegion, "--log-group", "/ecs/public-roles",
		"--project-access-url", "https://" + publicDispatchHost, "--project-access-audience", publicDispatchAudience}
	if tailnet {
		args[len(args)-3] = "https://" + publicTailnetHost
		args = append(args, "--project-access-tailnet-image", "example.registry/tailscale@sha256:"+strings.Repeat("0", 64),
			"--project-access-tailnet-client-secret-arn", publicTailnetSecret, "--project-access-tailnet-tag", "tag:role-client", "--project-access-tailnet-hostname", "role-client")
	} else {
		args = append(args, "--project-access-security-group-id", "sg-dispatch")
	}
	definitions := ecsContainers(t, rendered(t, args...))
	wantAccess := map[string]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL":        "https://" + publicDispatchHost,
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": publicDispatchTokenFile,
	}
	if tailnet {
		wantAccess["ENVOY_ROLE_PROJECT_ACCESS_URL"] = "https://" + publicTailnetHost
		wantAccess["ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL"] = "socks5h://127.0.0.1:1055"
	}
	for i := range definitions {
		if definitions[i].Name == roleServiceName {
			require.Equal(t, wantAccess, projectAccessEnvironment(definitions[i].env()))
		}
		if definitions[i].Name == writerName || definitions[i].Name == publicDispatchWriter {
			definitions[i] = withLifetime(definitions[i], lifetime)
		}
	}
	env := r.taskEnv(roleRuntimeArn)
	env["PGPASSWORD"] = r.users[rendering.AuthorityServiceUser]
	task := r.newTask("public-role-service", definitions, env, map[string]string{publicTailnetSecret: "fixture-oauth-secret"}, nil)
	task.networkNamespace = namespace
	return task
}

func (r *scenarioRig) dispatchToken(t *testing.T, task *ecsTask) string {
	t.Helper()
	code, out := execIn(t, task.running[publicDispatchWriter], nil, "cat", publicDispatchTokenFile)
	require.Zero(t, code, out)
	return strings.TrimSpace(out)
}

func (r *scenarioRig) visibility(t *testing.T, token, path string) (int, http.Header, map[string]any) {
	t.Helper()
	code, out := execIn(t, r.dispatch.running[dispatchName], nil, "curl", "-sS", "--max-time", "15", "-D", "-", "-H", "Authorization: Bearer "+token,
		"http://127.0.0.1:"+strconv.Itoa(rendering.DispatchPort)+path)
	require.Zero(t, code, out)
	head, body, ok := strings.Cut(out, "\r\n\r\n")
	require.True(t, ok, out)
	lines := strings.Split(head, "\r\n")
	fields := strings.Fields(lines[0])
	require.GreaterOrEqual(t, len(fields), 2)
	status, err := strconv.Atoi(fields[1])
	require.NoError(t, err)
	headers := http.Header{}
	for _, line := range lines[1:] {
		name, value, ok := strings.Cut(line, ":")
		if ok {
			headers.Add(name, strings.TrimSpace(value))
		}
	}
	answer := map[string]any{}
	if strings.TrimSpace(body) != "" {
		require.NoError(t, json.Unmarshal([]byte(body), &answer), body)
	}
	return status, headers, answer
}

func (r *scenarioRig) requireVisibility(t *testing.T, visibility string) map[string]any {
	t.Helper()
	status, headers, answer := r.visibility(t, r.dispatchToken(t, r.roleService), "/api/v2/projects/"+scenarioProject+"/public-visibility")
	require.Equal(t, http.StatusOK, status, "%v", answer)
	require.Equal(t, "no-store", headers.Get("Cache-Control"))
	require.Empty(t, headers.Get("ETag"))
	require.Equal(t, map[string]any{"project": scenarioProject, "visibility": visibility}, answer)
	return answer
}

func (s *awsProofSession) readRole(t *testing.T, role string) (string, string) {
	t.Helper()
	subject, err := native.RoleReadSubject("session", s.sessionID, s.contextID)
	require.NoError(t, err)
	prefix, err := native.RoleServiceReplyPrefix("session", s.sessionID, s.contextID)
	require.NoError(t, err)
	body, err := native.EncodeRoleLeaseReadRequest(native.RoleLeaseReadRequest{Role: role, Project: scenarioProject})
	require.NoError(t, err)
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &s.scope})
	require.NoError(t, err)
	inbox := prefix + "." + nuid.Next()
	sub, err := s.conn.SubscribeSync(inbox)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	require.NoError(t, s.conn.FlushTimeout(5*time.Second))
	require.NoError(t, s.conn.PublishMsg(&nats.Msg{Subject: subject, Reply: inbox, Data: body, Header: nats.Header{native.HeaderRoleAuthority: []string{string(authority)}}}))
	ctx, cancel := context.WithTimeout(s.rig.ctx, 15*time.Second)
	defer cancel()
	answer, err := sub.NextMsgWithContext(ctx)
	require.NoError(t, err)
	return answer.Header.Get("Nats-Service-Error-Code"), string(answer.Data)
}

func (r *scenarioRig) noPublicEffects(t *testing.T, sender *awsProofSession, holder *awsProofSession, generation uint64, pub string, admission bool) {
	t.Helper()
	token := r.token(t, r.roleService)
	if admission {
		key, record := r.readAdmission(t, token, generation, sender.sessionID, pub)
		require.Equal(t, pub, record.PublicationID)
		require.Equal(t, &rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: sender.sessionID, Session: sender.sessionID}, record.Caller)
		require.Equal(t, rolelease.SendRefused, record.State)
		require.NotNil(t, record.Answer)
		require.Equal(t, rolelease.ReasonForbiddenCaller, record.Answer.Reason)
		require.Nil(t, record.Action)
		require.Nil(t, record.Copy)
		require.Empty(t, record.Message)
		t.Logf("publication %s durable refusal key %s answer %+v", pub, key, record.Answer)
	} else {
		bucket, _, closeStorage := r.openRoleStorage(t, token)
		hash := rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: sender.sessionID, Session: sender.sessionID}, pub)
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: generation, IDHash: hash})
		require.NoError(t, err)
		absent, err := bucket.Absent(r.ctx, key)
		closeStorage()
		require.NoError(t, err)
		require.True(t, absent, "unavailable authority must create no admission %s", key)
	}
	for _, subject := range []string{contracts.LegacyAgentSubject(holder.sessionID), bus.KeptRoleSubject(contracts.RoleClaimKey(scenarioProject, publicRole))} {
		require.Empty(t, r.matchingCopies(t, token, subject, pub), "refused/unavailable publication has no physical copy on %s", subject)
	}
	mailbox, err := native.RoleMailboxSubject(scenarioProject, publicRole)
	require.NoError(t, err)
	require.Empty(t, r.matchingCopiesIn(t, token, native.MailboxStream, mailbox, pub), "refused/unavailable publication has no canonical mailbox copy")
	holder.receiptMu.Lock()
	_, received := holder.receipts[pub]
	holder.receiptMu.Unlock()
	require.False(t, received, "refused/unavailable publication has no holder receipt")
	for _, request := range r.publicExecutorRequests(t) {
		require.NotEqual(t, pub, request.PublicationID, "refused/unavailable publication emits no executor request")
	}
}

func (r *scenarioRig) publicDelivery(t *testing.T, sender, holder *awsProofSession, frames <-chan awsDeliveredFrame, phase string) {
	t.Helper()
	pub := "aws-public-" + phase + "-" + randomHex(t, 6)
	answer := sender.sendRole(t, publicRole, pub, "public delivery "+phase)
	require.Equal(t, "delivered", answer.Outcome)
	require.NotNil(t, answer.Holder)
	require.Equal(t, holder.sessionID, answer.Holder.Session)
	delivered := holder.awaitDelivery(t, frames, pub)
	require.Equal(t, answer.Sequence, delivered.Sequence)
	require.Equal(t, "public delivery "+phase, delivered.Envelope.PayloadSummary)
	generation := r.awaitRoleServiceReady(t, r.roleService, time.Minute).Generation
	key, record := r.readAdmission(t, r.token(t, r.roleService), generation, sender.sessionID, pub)
	require.Equal(t, rolelease.PathAction, record.Path)
	require.Equal(t, rolelease.SendStored, record.State)
	require.NotNil(t, record.Action)
	require.Equal(t, rolelease.ActionForward, record.Action.Kind)
	require.Equal(t, contracts.LegacyAgentSubject(holder.sessionID), record.Action.Target)
	require.NotNil(t, record.Copy)
	require.Equal(t, answer.Sequence, record.Copy.Sequence)
	require.False(t, record.AnsweredAt.IsZero())
	copies := r.matchingCopies(t, r.token(t, r.roleService), record.Action.Target, pub)
	require.Len(t, copies, 1)
	require.Equal(t, answer.Sequence, copies[0].Sequence)
	replay := sender.sendRole(t, publicRole, pub, "public delivery "+phase)
	require.Equal(t, answer, replay, "same-id public retry preserves its first answer")
	require.Len(t, r.matchingCopies(t, r.token(t, r.roleService), record.Action.Target, pub), 1)
	matched := false
	for _, request := range r.publicExecutorRequests(t) {
		if request.PublicationID == pub {
			require.NotNil(t, request.Holder)
			require.Equal(t, holder.sessionID, request.Holder.Session)
			matched = true
		}
	}
	require.True(t, matched, "successful public send traverses the actual executor request")
	t.Logf("Dispatch image %s publication %s durable admission %s executor action %s copy/holder receipt sequence %d", r.envoyImage, pub, key, record.Action.MessageID, delivered.Sequence)
}

func (r *scenarioRig) mintProofSTS(t *testing.T, input map[string]any) string {
	t.Helper()
	body, err := json.Marshal(input)
	require.NoError(t, err)
	code, out := execIn(t, r.sts, nil, "curl", "-fsS", "--cacert", "/fakests/ca.pem", "-H", "Content-Type: application/json", "-d", string(body), scenarioIssuer+"/proof/token")
	require.Zero(t, code, out)
	var answer struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &answer))
	require.NotEmpty(t, answer.Token)
	return answer.Token
}

func (r *scenarioRig) stsAvailability(t *testing.T, discoveryDown, jwksDown bool) {
	t.Helper()
	body, err := json.Marshal(map[string]bool{"discoveryDown": discoveryDown, "jwksDown": jwksDown})
	require.NoError(t, err)
	code, out := execIn(t, r.sts, nil, "curl", "-fsS", "--cacert", "/fakests/ca.pem", "-H", "Content-Type: application/json", "-d", string(body), scenarioIssuer+"/proof/availability")
	require.Zero(t, code, out)
}

func (r *scenarioRig) tailnetNamespace(t *testing.T) testcontainers.Container {
	t.Helper()
	return r.start(t, "role-task-network", testcontainers.ContainerRequest{Image: r.envoyImage, Entrypoint: []string{"/proof/fakests"}, Cmd: []string{"proof-idle"},
		Files:      []testcontainers.ContainerFile{{HostFilePath: r.proofBinary(t), ContainerFilePath: "/proof/fakests", FileMode: 0o755}},
		WaitingFor: wait.ForLog("proof-idle: ready").WithStartupTimeout(time.Minute)})
}

func (r *scenarioRig) setFrontdoorCertificate(t *testing.T, frontdoor testcontainers.Container, hostname string) {
	t.Helper()
	cert, key := r.issue(t, hostname)
	require.NoError(t, frontdoor.CopyToContainer(r.ctx, []byte(cert), "/proof/cert.pem", 0o644))
	require.NoError(t, frontdoor.CopyToContainer(r.ctx, []byte(key), "/proof/key.pem", 0o644))
}

func (r *scenarioRig) publicAuthorityCases(t *testing.T) {
	r.run(t, "broker-first", func(t *testing.T) {
		TestRoleServiceProvisioningWaitsForSteadyBrokerAndHub(t)
		TestRoleServiceRefusesAHubThatDoesNotWaitForSteadyState(t)
	})
	r.run(t, "same-release-mismatch", TestRoleServiceSameReleaseMismatchFromActualBroker)
	r.publicNats = r.start(t, "public-nats-observer", testcontainers.ContainerRequest{
		Image: r.envoyImage, Entrypoint: []string{"/proof/fakests"}, Cmd: []string{"proof-nats"},
		NetworkAliases: map[string][]string{r.network: {"public-nats-observer"}},
		Files:          []testcontainers.ContainerFile{{HostFilePath: r.proofBinary(t), ContainerFilePath: "/proof/fakests", FileMode: 0o755}},
		WaitingFor:     wait.ForLog("proof-nats: ready").WithStartupTimeout(time.Minute),
	})
	publicSender := r.newProofSessionOn(t, "ses-aws-public", r.publicIssuer(t), native.CanonicalScope{Scope: "public"})
	r.run(t, "named-only-public-unavailable", func(t *testing.T) {
		pub := "aws-named-only-public-" + randomHex(t, 6)
		answer := publicSender.sendRole(t, publicRole, pub, "public scope without classification dependency")
		require.Equal(t, "unavailable", answer.Outcome)
		bucket, _, closeStorage := r.openRoleStorage(t, r.token(t, r.roleService))
		defer closeStorage()
		hash := rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: publicSender.sessionID, Session: publicSender.sessionID}, pub)
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: r.awaitRoleServiceReady(t, r.roleService, time.Minute).Generation, IDHash: hash})
		require.NoError(t, err)
		absent, err := bucket.Absent(r.ctx, key)
		require.NoError(t, err)
		require.True(t, absent)
		code, body := publicSender.readRole(t, publicRole)
		require.Equal(t, "503", code, body)
		require.Empty(t, body)
	})
	r.stopTask(t, r.roleService)
	r.stopTask(t, r.dispatch)
	r.dispatch = r.runTask(t, r.publicDispatchTask(t))
	r.awaitHealthy(t, r.dispatch, dispatchName, 3*time.Minute)
	r.superuserSQL(t, "dispatch", "INSERT INTO projects (key,name,default_assignee,visibility) VALUES ('"+scenarioProject+"','AWS public proof','proof@example.com','public') ON CONFLICT (key) DO UPDATE SET visibility='public'")
	frontdoor := r.frontdoor(t, publicDispatchHost)
	r.roleService = r.runTask(t, r.publicRoleTask(t, scenarioLifetime, false, nil))
	r.awaitRoleServiceReady(t, r.roleService, 3*time.Minute)
	firstPublicNats, firstPublicDispatch := r.token(t, r.roleService), r.dispatchToken(t, r.roleService)
	firstPublicConnections := map[string]uint64{}
	for _, entry := range []string{"role-service-rpc/" + roleRuntimeArn, "role-service-storage/" + roleRuntimeArn} {
		firstPublicConnections[entry] = r.awaitAdmitted(t, r.roleService, roleServiceName, entry, time.Time{}, time.Minute).CID
	}
	sender := publicSender
	holder := r.newProofSession(t, "ses-aws-public-holder")
	frames, stopFrames := holder.watchDelivery(t)
	defer stopFrames()
	r.registerAndClaimRole(t, r.listener, holder.sessionID, "proc-aws-public-holder", publicRole)

	r.run(t, "public-authority", func(t *testing.T) {
		require.Equal(t, "public", sender.scope.Scope)
		require.Empty(t, sender.scope.Projects, "public sender must hold no named project grant")
		r.requireVisibility(t, "public")
		r.publicDelivery(t, sender, holder, frames, "https")
		readCode, readBody := sender.readRole(t, publicRole)
		require.Empty(t, readCode, readBody)
		_, err := native.DecodeRoleLeaseRead([]byte(readBody))
		require.NoError(t, err)
	})

	r.run(t, "public-privacy", func(t *testing.T) {
		var nonpublic map[string]any
		var readRefusal string
		for _, state := range []string{"preparing", "cancelled", "private", "absent"} {
			switch state {
			case "preparing":
				r.superuserSQL(t, "dispatch", "INSERT INTO project_privacy_preparations(project_key,revision,state,asked_by,asked_at) VALUES ('"+scenarioProject+"',1,'preparing','proof',now())")
			case "cancelled":
				r.superuserSQL(t, "dispatch", "UPDATE project_privacy_preparations SET state='cancelled' WHERE project_key='"+scenarioProject+"'")
			case "private":
				r.superuserSQL(t, "dispatch", "UPDATE projects SET visibility='private' WHERE key='"+scenarioProject+"'")
			case "absent":
				r.superuserSQL(t, "dispatch", "DELETE FROM projects WHERE key='"+scenarioProject+"'")
			}
			if state == "cancelled" {
				r.requireVisibility(t, "public")
				r.publicDelivery(t, sender, holder, frames, "cancelled")
				continue
			}
			answer := r.requireVisibility(t, "private")
			if nonpublic == nil {
				nonpublic = answer
			} else {
				require.Equal(t, nonpublic, answer)
			}
			pub := "aws-public-" + state + "-" + randomHex(t, 6)
			sent := sender.sendRole(t, publicRole, pub, "refused "+state)
			require.Equal(t, "refused", sent.Outcome)
			require.Equal(t, "forbidden_caller", sent.Reason)
			generation := r.awaitRoleServiceReady(t, r.roleService, time.Minute).Generation
			r.noPublicEffects(t, sender, holder, generation, pub, true)
			code, body := sender.readRole(t, publicRole)
			require.Equal(t, "403", code, body)
			require.Empty(t, body)
			if readRefusal == "" {
				readRefusal = code
			} else {
				require.Equal(t, readRefusal, code)
			}
		}
		r.superuserSQL(t, "dispatch", "INSERT INTO projects(key,name,default_assignee,visibility) VALUES ('"+scenarioProject+"','AWS public proof','proof@example.com','public')")
	})

	r.run(t, "public-authority-outage", func(t *testing.T) {
		r.requireVisibility(t, "public")
		r.publicDelivery(t, sender, holder, frames, "before-outage")
		generation := r.awaitRoleServiceReady(t, r.roleService, time.Minute).Generation
		dispatch := r.dispatch.running[dispatchName]
		require.NoError(t, dispatch.Stop(r.ctx, nil))
		defer func() { require.NoError(t, dispatch.Start(r.ctx)) }()
		pub := "aws-public-outage-" + randomHex(t, 6)
		answer := sender.sendRole(t, publicRole, pub, "stopped actual Dispatch")
		require.Equal(t, "unavailable", answer.Outcome)
		r.noPublicEffects(t, sender, holder, generation, pub, false)
		code, body := sender.readRole(t, publicRole)
		require.Equal(t, "503", code, body)
		require.Empty(t, body)
		r.requireRunning(t, r.roleService.running[roleServiceName], "role service during Dispatch outage")
		r.requireRunning(t, r.listener.running[rendering.ListenerContainerName], "listener during Dispatch outage")
		r.requireRunning(t, r.brokerTask.running[brokerName], "callout during Dispatch outage")
		r.requireRunning(t, r.sts, "issuer during Dispatch outage")
		r.requireRunning(t, r.hub, "hub during Dispatch outage")
		r.requireRunning(t, r.pg, "generation authority during Dispatch outage")
	})

	r.run(t, "public-authority-restart", func(t *testing.T) {
		r.awaitHealthy(t, r.dispatch, dispatchName, 3*time.Minute)
		r.publicDelivery(t, sender, holder, frames, "after-dispatch-restart")
		pub := "aws-unreadable-authority-" + randomHex(t, 6)
		r.superuserSQL(t, "dispatch", "REVOKE SELECT ON project_privacy_preparations FROM dispatch")
		defer r.superuserSQL(t, "dispatch", "GRANT SELECT ON project_privacy_preparations TO dispatch")
		answer := sender.sendRole(t, publicRole, pub, "authority database query unreadable")
		require.Equal(t, "unavailable", answer.Outcome)
		code, body := sender.readRole(t, publicRole)
		require.Equal(t, "503", code, body)
		require.Empty(t, body)
		r.noPublicEffects(t, sender, holder, r.awaitRoleServiceReady(t, r.roleService, time.Minute).Generation, pub, false)
		r.superuserSQL(t, "dispatch", "GRANT SELECT ON project_privacy_preparations TO dispatch")
		r.publicDelivery(t, sender, holder, frames, "after-unreadable-authority")
	})

	r.run(t, "public-principal", func(t *testing.T) {
		base := map[string]any{"subject": "independent-sts-subject", "principal": roleRuntimeArn, "audience": publicDispatchAudience}
		allowed := r.mintProofSTS(t, base)
		status, _, answer := r.visibility(t, allowed, "/api/v2/projects/"+scenarioProject+"/public-visibility")
		require.Equal(t, http.StatusOK, status, "%v", answer)
		status, _, answer = r.visibility(t, "", "/api/v2/projects/"+scenarioProject+"/public-visibility")
		require.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, status, "absent credential: %v", answer)
		for _, row := range []struct {
			name    string
			changes map[string]any
		}{
			{"missing-role", map[string]any{"subject": roleRuntimeArn, "principal": nil}},
			{"malformed-role", map[string]any{"subject": roleRuntimeArn, "principal": map[string]any{"role": roleRuntimeArn}}},
			{"different-role", map[string]any{"subject": roleRuntimeArn, "principal": listenerRoleArn}},
			{"wrong-audience", map[string]any{"audience": scenarioAudience}},
			{"wrong-issuer", map[string]any{"issuer": "https://wrong-issuer.invalid"}},
			{"expired", map[string]any{"expired": true}},
			{"invalid-signature", map[string]any{"badSignature": true}},
		} {
			input := maps.Clone(base)
			maps.Copy(input, row.changes)
			status, _, answer := r.visibility(t, r.mintProofSTS(t, input), "/api/v2/projects/"+scenarioProject+"/public-visibility")
			require.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, status, "%s: %v", row.name, answer)
		}
		for _, path := range []string{"/api/v2/projects/" + scenarioProject + "/public-visibility?person=someone", "/api/v2/projects/" + scenarioProject + "/membership", "/api/v1/projects/" + scenarioProject + "/membership", "/api/v2/projects/" + scenarioProject, "/api/v2/projects/" + scenarioProject + "/privacy-state"} {
			status, _, answer := r.visibility(t, allowed, path)
			require.NotEqual(t, http.StatusOK, status, "%s: %v", path, answer)
		}
		for _, path := range []string{
			"/api/v2/projects/" + scenarioProject + "/public-visibility",
			"/api/v2/projects/" + scenarioProject + "/privacy-acks/archive",
			"/api/v2/projects/" + scenarioProject + "/membership",
		} {
			code, out := execIn(t, r.dispatch.running[dispatchName], nil, "curl", "-sS", "--max-time", "15", "-X", "POST",
				"-H", "Authorization: Bearer "+allowed, "-H", "Content-Type: application/json", "-d", `{"revision":1,"held":"held"}`,
				"-o", "/tmp/proof-unrelated-answer", "-w", "%{http_code}", "http://127.0.0.1:"+strconv.Itoa(rendering.DispatchPort)+path)
			require.Zero(t, code, out)
			require.Contains(t, []string{"400", "401", "403", "404", "405"}, strings.TrimSpace(out), "restricted principal must not write %s", path)
		}
		r.stsAvailability(t, false, true)
		defer r.stsAvailability(t, false, false)
		unknown := maps.Clone(base)
		unknown["unknownKey"] = true
		status, _, answer = r.visibility(t, r.mintProofSTS(t, unknown), "/api/v2/projects/"+scenarioProject+"/public-visibility")
		require.NotEqual(t, http.StatusOK, status, "required JWKS read failure: %v", answer)
		require.Contains(t, logsOf(r.sts), "proof-issuer-read jwks unavailable=true")
	})

	r.run(t, "public-discovery-unavailable", func(t *testing.T) {
		r.stsAvailability(t, true, false)
		defer r.stsAvailability(t, false, false)
		control := r.dispatch.container(t, dispatchName)
		control.DependsOn = nil
		fresh := r.startContainer(t, r.dispatch, control, r.dispatch.volumes)
		defer r.terminate(t, fresh)
		within(t, 3*time.Minute, "fresh Dispatch listener serving without issuer discovery", func() (string, bool) {
			code, health := execIn(t, fresh, nil, "curl", "-sS", "--max-time", "5", "http://127.0.0.1:"+strconv.Itoa(rendering.DispatchPort)+"/healthz")
			return health, code == 0
		})
		valid := r.mintProofSTS(t, map[string]any{"subject": "fresh-discovery-proof", "principal": roleRuntimeArn, "audience": publicDispatchAudience})
		code, out := execIn(t, fresh, nil, "curl", "-sS", "--max-time", "30", "-o", "/tmp/proof-answer", "-w", "%{http_code}",
			"-H", "Authorization: Bearer "+valid, "http://127.0.0.1:"+strconv.Itoa(rendering.DispatchPort)+"/api/v2/projects/"+scenarioProject+"/public-visibility")
		require.Zero(t, code, out)
		require.NotEqual(t, "200", strings.TrimSpace(out), "fresh Dispatch must grant no authority while its discovery read fails")
		require.Contains(t, logsOf(r.sts), "proof-issuer-read discovery unavailable=true")
	})

	r.run(t, "public-renewal", func(t *testing.T) {
		firstNats, firstDispatch := firstPublicNats, firstPublicDispatch
		first := map[string]string{writerName: firstNats, publicDispatchWriter: firstDispatch}
		lastExpiry := time.Time{}
		for _, token := range first {
			claims := tokenClaims(t, token)
			issued, ends := claimTime(t, claims, "iat"), claimTime(t, claims, "exp")
			require.Equal(t, time.Minute, ends.Sub(issued))
			if ends.After(lastExpiry) {
				lastExpiry = ends
			}
		}
		runtimeID := r.roleService.running[roleServiceName].GetContainerID()
		within(t, time.Until(lastExpiry)+2*time.Minute, "both public role credentials replaced after their first expiry", func() (time.Time, bool) {
			if time.Now().Before(lastExpiry) {
				return time.Now(), false
			}
			return time.Now(), r.token(t, r.roleService) != firstNats && r.dispatchToken(t, r.roleService) != firstDispatch
		})
		for entry, firstCID := range firstPublicConnections {
			within(t, 2*time.Minute, "renewed callout connection for "+entry, func() (uint64, bool) {
				for _, connection := range r.connections(t) {
					if connection.IP == r.ip(t, r.publicNats) && connection.AuthorizedUser == entry && connection.CID != firstCID {
						return connection.CID, true
					}
				}
				return firstCID, false
			})
		}
		require.Equal(t, runtimeID, r.roleService.running[roleServiceName].GetContainerID())
		for audience, token := range map[string]string{
			scenarioAudience:       r.token(t, r.roleService),
			publicDispatchAudience: r.dispatchToken(t, r.roleService),
		} {
			claims := tokenClaims(t, token)
			require.Equal(t, audience, claims["aud"])
			require.True(t, claimTime(t, claims, "exp").After(lastExpiry))
		}
		r.publicDelivery(t, sender, holder, frames, "renewed")
		status, _, answer := r.visibility(t, firstDispatch, "/api/v2/projects/"+scenarioProject+"/public-visibility")
		require.NotEqual(t, http.StatusOK, status, "expired initial Dispatch token: %v", answer)
		for _, call := range r.stsCalls(t) {
			require.Len(t, call.Audience, 1, "every recorded STS call names one receiver audience: %+v", call)
			require.Contains(t, []string{scenarioAudience, publicDispatchAudience}, call.Audience[0])
		}
		counts := map[string]int{}
		for _, call := range r.stsCalls(t) {
			if call.Role == roleRuntimeArn && call.Seconds == 60 && call.Refused == "" && len(call.Audience) == 1 {
				counts[call.Audience[0]]++
			}
		}
		require.GreaterOrEqual(t, counts[scenarioAudience], 2)
		require.GreaterOrEqual(t, counts[publicDispatchAudience], 2)
	})

	r.run(t, "public-https-wrong-host", func(t *testing.T) {
		r.publicDelivery(t, sender, holder, frames, "before-wrong-host")
		r.setFrontdoorCertificate(t, frontdoor, "wrong-host.invalid")
		defer r.setFrontdoorCertificate(t, frontdoor, publicDispatchHost)
		pub := "aws-wrong-host-" + randomHex(t, 6)
		answer := sender.sendRole(t, publicRole, pub, "wrong host certificate")
		require.Equal(t, "unavailable", answer.Outcome)
		r.noPublicEffects(t, sender, holder, r.awaitRoleServiceReady(t, r.roleService, time.Minute).Generation, pub, false)
	})

	r.run(t, "public-tailnet", func(t *testing.T) {
		r.stopTask(t, r.roleService)
		tailFront := r.frontdoor(t, publicTailnetHost)
		namespace := r.tailnetNamespace(t)
		definitions := r.publicRoleTask(t, scenarioLifetime, true, namespace)
		for i := range definitions.containers {
			c := &definitions.containers[i]
			if c.Name != "project-access-tailnet" {
				continue
			}
			c.Image = r.envoyImage
			c.EntryPoint = []string{"/proof/fakests"}
			c.Command = []string{"proof-proxy", "--listen", "127.0.0.1:1055", "--host", publicTailnetHost, "--upstream", r.ip(t, tailFront) + ":443"}
			c.HealthCheck = nil
		}
		definitions.files = map[string][]testcontainers.ContainerFile{"project-access-tailnet": {{HostFilePath: r.proofBinary(t), ContainerFilePath: "/proof/fakests", FileMode: 0o755}}}
		r.roleService = r.runTask(t, definitions)
		r.awaitRoleServiceReady(t, r.roleService, 3*time.Minute)
		code, out := execIn(t, r.roleService.running[roleServiceName], nil, "getent", "hosts", publicTailnetHost)
		require.NotZero(t, code, "tailnet name must resolve only through proxy: %s", out)
		within(t, time.Minute, "task-local SOCKS proxy serving", func() (string, bool) {
			text := logsOf(r.roleService.running["project-access-tailnet"])
			return text, strings.Contains(text, "proof-proxy: ready")
		})
		dnsToken := r.dispatchToken(t, r.roleService)
		dnsCode, dnsOut := execIn(t, r.roleService.running[roleServiceName], nil, "curl", "-fsS", "--noproxy", "*", "--max-time", "10",
			"-H", "Authorization: Bearer "+dnsToken, "https://"+publicTailnetHost+"/api/v2/projects/"+scenarioProject+"/public-visibility")
		require.NotZero(t, dnsCode, "direct hostname lookup must fail before SOCKS resolves it: %s", dnsOut)
		r.publicDelivery(t, sender, holder, frames, "tailnet-proxy-dns")
		require.Contains(t, logsOf(r.roleService.running["project-access-tailnet"]), "CONNECT "+publicTailnetHost+":443")
		code, execOutput, err := r.roleService.running[roleServiceName].Exec(r.ctx,
			[]string{"/bin/sh", "-c", "printf '%s %s\\n' '" + r.ip(t, tailFront) + "' '" + publicTailnetHost + "' >> /etc/hosts"},
			tcexec.WithUser("0"), tcexec.Multiplexed())
		require.NoError(t, err)
		execBytes, err := io.ReadAll(execOutput)
		require.NoError(t, err)
		require.Zero(t, code, string(execBytes))
		direct := []string{"curl", "-fsS", "--noproxy", "*", "--max-time", "15", "-H", "Authorization: Bearer " + r.dispatchToken(t, r.roleService), "https://" + publicTailnetHost + "/api/v2/projects/" + scenarioProject + "/public-visibility"}
		code, out = execIn(t, r.roleService.running[roleServiceName], nil, direct...)
		require.Zero(t, code, "direct bypass control must work before proxy stop: %s", out)
		proxy := r.roleService.running["project-access-tailnet"]
		require.NoError(t, proxy.Stop(r.ctx, nil))
		pub := "aws-stopped-proxy-" + randomHex(t, 6)
		answer := sender.sendRole(t, publicRole, pub, "stopped proxy with working direct route")
		require.Equal(t, "unavailable", answer.Outcome)
		r.noPublicEffects(t, sender, holder, r.awaitRoleServiceReady(t, r.roleService, time.Minute).Generation, pub, false)
		code, out = execIn(t, r.roleService.running[roleServiceName], nil, direct...)
		require.Zero(t, code, "direct route must remain working while proxy stopped: %s", out)
		require.NoError(t, proxy.Start(r.ctx))
		r.publicDelivery(t, sender, holder, frames, "tailnet-proxy-restarted")
		r.setFrontdoorCertificate(t, tailFront, "wrong-tailnet-host.invalid")
		pub = "aws-tailnet-wrong-cert-" + randomHex(t, 6)
		answer = sender.sendRole(t, publicRole, pub, "tailnet original hostname certificate validation")
		require.Equal(t, "unavailable", answer.Outcome)
		r.noPublicEffects(t, sender, holder, r.awaitRoleServiceReady(t, r.roleService, time.Minute).Generation, pub, false)
	})
}
