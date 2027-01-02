package main

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	outsideMember          = "outsider@outside.example"
	insideMember           = "ines@example.com"
	unaskedMember          = "uma@example.com"
	restrictedMemberDenial = "restricted-member"
	uncheckableCode        = "MEMBER_KIND_UNCHECKABLE"
	uncheckableWords       = "whether Dispatch calls " + unaskedMember + " a restricted member cannot be read: the broker could not ask Dispatch"
	uncheckableLine        = "broker: whether Dispatch calls a person a restricted member cannot be read, so "
	restrictedPublicURL    = "http://broker-restricted.test"
)

func TestARestrictedMembersMachineLoginEnrollsNothing(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.DatabaseURL(t)
	cluster := oidctest.New(t)
	uiToken := accountToken(t, cluster, cluster.PublishKey(t, "cluster-key"), apiAccount)
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{
		outsideMember: projectaccess.MemberRestricted,
		insideMember:  projectaccess.MemberFull,
		unaskedMember: projectaccess.MemberFull,
	})
	env := restrictedMemberEnv(t, databaseURL, cluster)
	binary, giveUp := brokerGivingUp(t)
	unchecked := startBroker(t, brokerOptions{Binary: binary, Env: append(slices.Clone(env), giveUp)})
	unchecked.AwaitRecord(t, "project access check", map[string]any{"state": "off"})
	before := restrictedMemberClient(t, unchecked.Addr, uiToken)

	type heldBefore struct {
		machineKey, sessionKey *ecdsa.PrivateKey
		credential, enrollment string
		grant                  string
	}
	enrolledBefore := func(person, host, why string) heldBefore {
		t.Helper()
		var h heldBefore
		h.machineKey, h.credential = machineLogin(t, before, person, host)
		h.enrollment, h.sessionKey = before.EnrollSession(t, h.machineKey, h.credential, host+"-1")
		h.grant = before.RequestAgentSecret(t, h.sessionKey, h.enrollment, why, sharedSecret)
		return h
	}
	outsider := enrolledBefore(outsideMember, "outsider-desktop", "an outside member's agent")
	insider := enrolledBefore(insideMember, "ines-laptop", "the control")
	unasked := enrolledBefore(unaskedMember, "uma-devbox", "before Dispatch goes down")

	checkedEnv := append(slices.Clone(env), projectAccessSettings(t, dispatch)...)
	checkedEnv = append(checkedEnv, "BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL=50ms", emptyProfilesAt(t, 1), giveUp)
	checked := startBroker(t, brokerOptions{Binary: binary, Env: checkedEnv})
	checked.AwaitRecord(t, "project access check", map[string]any{"state": "on"})
	after := restrictedMemberClient(t, checked.Addr, uiToken)

	t.Run("a full member's machine login enrolls and is released the shared agent-tier secret", func(t *testing.T) {
		key, credential := machineLogin(t, after, insideMember, "ines-devbox")
		enrollment, sessionKey := after.EnrollSession(t, key, credential, "ines-devbox-1")
		grant := after.RequestAgentSecret(t, sessionKey, enrollment, "the control", sharedSecret)
		if got := after.GrantValues(t, sessionKey, enrollment, grant)[sharedSecret]; got != sharedSecretValue {
			t.Fatalf("%s's session was released %s = %q, want %q", insideMember, sharedSecret, got, sharedSecretValue)
		}
	})

	t.Run("a restricted member's machine login enrolls nothing", func(t *testing.T) {
		key, credential := machineLogin(t, after, outsideMember, "outsider-laptop")
		sessionKey := ciphertest.NewSigningKey(t)
		status, body := enrollSessionKey(t, after, key, credential, "outsider-laptop-1", sessionKey)
		if code, _ := brokerRefusal(body); status == http.StatusForbidden && code == "RESTRICTED_MEMBER_ENROLLS_NOTHING" {
			return
		}
		var enrolled struct {
			EnrollmentID string `json:"enrollment_id"`
		}
		if status == http.StatusCreated && json.Unmarshal(body, &enrolled) == nil && enrolled.EnrollmentID != "" {
			answer := after.AskForAgentSecret(t, sessionKey, enrolled.EnrollmentID, "an outside member's agent", sharedSecret)
			if answer.State == "granted" && answer.GrantID != nil {
				values := after.GrantValues(t, sessionKey, enrolled.EnrollmentID, *answer.GrantID)
				t.Fatalf("%s's machine login enrolled a session (%d %s) and it was released %s = %q without anyone's approval; want 403 RESTRICTED_MEMBER_ENROLLS_NOTHING",
					outsideMember, status, strings.TrimSpace(string(body)), sharedSecret, values[sharedSecret])
			}
		}
		t.Fatalf("%s's enrollment = %d %s, want 403 RESTRICTED_MEMBER_ENROLLS_NOTHING", outsideMember, status, strings.TrimSpace(string(body)))
	})

	t.Run("a session enrolled before the broker asked is released nothing", func(t *testing.T) {
		status, body := after.Session(t, outsider.sessionKey, outsider.enrollment, http.MethodPost, "/v1/grants/"+outsider.grant+"/values", nil)
		if code, _ := brokerRefusal(body); status != http.StatusForbidden || code != "GRANT_NOT_LIVE" {
			t.Fatalf("the release of %s's grant %s = %d %s, want 403 GRANT_NOT_LIVE", outsideMember, outsider.grant, status, strings.TrimSpace(string(body)))
		}
		answer := after.AskForAgentSecret(t, outsider.sessionKey, outsider.enrollment, "an outside member's agent, again", sharedSecret)
		if detail := requestDetail(t, answer); answer.Status != http.StatusOK || answer.State != "denied" || answer.GrantID != nil ||
			!strings.Contains(detail, sharedSecret+": "+restrictedMemberDenial) {
			t.Fatalf("%s's session's next ask for %s = %d %s, want 200 denied naming %s: %s", outsideMember, sharedSecret, answer.Status, answer.Body, sharedSecret, restrictedMemberDenial)
		}

		if got := after.GrantValues(t, insider.sessionKey, insider.enrollment, insider.grant)[sharedSecret]; got != sharedSecretValue {
			t.Fatalf("%s's session was released %s = %q by the broker that asks, want %q", insideMember, sharedSecret, got, sharedSecretValue)
		}
	})

	t.Run("while Dispatch cannot be asked nothing is enrolled, decided or released", func(t *testing.T) {
		key, credential, enrollment, sessionKey, grant := unasked.machineKey, unasked.credential, unasked.enrollment, unasked.sessionKey, unasked.grant
		dispatch.SetDown(true)
		t.Cleanup(func() { dispatch.SetDown(false) })
		uncheckable := func(what string, status int, body []byte) {
			t.Helper()
			if code, words := brokerRefusal(body); status != http.StatusServiceUnavailable || code != uncheckableCode || words != uncheckableWords {
				t.Fatalf("%s while Dispatch is down = %d %s, want 503 %s %q", what, status, strings.TrimSpace(string(body)), uncheckableCode, uncheckableWords)
			}
		}

		status, body := enrollSessionKey(t, after, key, credential, "uma-devbox-2", ciphertest.NewSigningKey(t))
		uncheckable(unaskedMember+"'s enrollment", status, body)
		asked := after.AskForAgentSecret(t, sessionKey, enrollment, "while Dispatch is down", sharedSecret)
		uncheckable(unaskedMember+"'s ask for "+sharedSecret, asked.Status, []byte(asked.Body))
		status, body = after.Session(t, sessionKey, enrollment, http.MethodPost, "/v1/grants/"+grant+"/values", nil)
		uncheckable("the release of "+unaskedMember+"'s grant", status, body)
		if strings.Contains(string(body), sharedSecretValue) {
			t.Fatalf("the refused release carried the secret's value: %s", body)
		}
		personID := brokerLogPersonID(t, binary, databaseURL, unaskedMember)
		fields := map[string]any{"person": personID, "member_kind": "unknown", "reason": uncheckableCode}
		for _, what := range []string{"the enrollment", "the secret request", "the release"} {
			line := checked.AwaitRecord(t, uncheckableLine+what+" is refused", nil)
			raw, err := json.Marshal(line)
			if err != nil || !carries(line, fields) || strings.Contains(strings.ToLower(string(raw)), unaskedMember) {
				t.Fatalf("the %s diagnostic = %s (%v), want fields %v and no address", what, raw, err, fields)
			}
		}

		dispatch.SetDown(false)
		testwait.Until(t, "the release of "+unaskedMember+"'s grant to stop being refused 503 once Dispatch answers", func() (int, bool) {
			status, _ := after.Session(t, sessionKey, enrollment, http.MethodPost, "/v1/grants/"+grant+"/values", nil)
			return status, status != http.StatusServiceUnavailable
		})
		if got := after.GrantValues(t, sessionKey, enrollment, grant)[sharedSecret]; got != sharedSecretValue {
			t.Fatalf("%s's session was released %s = %q once Dispatch answered, want %q", unaskedMember, sharedSecret, got, sharedSecretValue)
		}
		if status, body := enrollSessionKey(t, after, key, credential, "uma-devbox-2", ciphertest.NewSigningKey(t)); status != http.StatusCreated {
			t.Fatalf("%s's enrollment once Dispatch answered = %d %s, want 201", unaskedMember, status, strings.TrimSpace(string(body)))
		}
	})
}

func restrictedMemberEnv(t *testing.T, databaseURL string, cluster *oidctest.Issuer) []string {
	t.Helper()
	secretsFile := filepath.Join(t.TempDir(), "memory-secrets.json")
	content := `{"secrets": [` + fakeSecret(testSecretsPrefix+"shared-secret", policy.OwnerShared, sharedSecretValue) + `]}`
	if err := os.WriteFile(secretsFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=" + restrictedPublicURL,
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secretsFile,
		"BROKER_K8S_OIDC_ISSUER=" + cluster.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_API_ACCOUNTS=dispatch=" + apiAccount,
	}
}

func restrictedMemberClient(t *testing.T, addr, uiToken string) *ciphertest.Client {
	t.Helper()
	client := ciphertest.NewClient(t, restrictedPublicURL, addr)
	client.UIToken = uiToken
	client.DPoP = cipherclient.NewDPoPTransport
	return client
}

func projectAccessSettings(t *testing.T, server *projectaccesstest.Server) []string {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "dispatch-access-token")
	if err := os.WriteFile(tokenFile, []byte(server.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"BROKER_PROJECT_ACCESS_URL=" + server.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE=" + tokenFile}
}

func machineLogin(t *testing.T, client *ciphertest.Client, person, host string) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	login := client.DeviceLogin(t, key, person, host)
	return key, client.ApproveMachineLogin(t, person, login.UserCode)
}

func enrollSessionKey(t *testing.T, client *ciphertest.Client, machineKey *ecdsa.PrivateKey, credential, runtimeID string, sessionKey *ecdsa.PrivateKey) (int, []byte) {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return client.Launcher(t, machineKey, credential, http.MethodPost, "/v1/enrollments",
		map[string]any{"kind": "session", "runtime_id": runtimeID, "thumbprint": thumbprint})
}

func requestDetail(t *testing.T, answer ciphertest.AgentSecretAnswer) string {
	t.Helper()
	var created struct {
		Detail *string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(answer.Body), &created); err != nil || created.Detail == nil {
		return ""
	}
	return *created.Detail
}
