package oauth_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestEachProjectsDaemonIsABrokerIdentityOfItsOwn holds R1's daemon on the real broker
// (ciphertest's rig), which runs PRIV's daemon and PUBA's as their deployment's rows give them
// (ciphertest.WithProjectDaemon): PRIV's daemon logs in with its own account as
// legion-priv-daemon, the enroller pair to legion-daemon beside it, and keeps every ability its
// login has today: it enrols a public pod, which reads a secret of legion-daemon as on main, and
// registers its pods. Its own private pod, bound to legion-priv-daemon, reads no secret of
// legion-daemon, since no code grants that service legion-daemon's secrets. PUBA's daemon enrols
// neither of PRIV's private pods and registers neither, and one account listed as two projects'
// daemon is refused at load.
func TestEachProjectsDaemonIsABrokerIdentityOfItsOwn(t *testing.T) {
	t.Parallel()
	const priv, puba, secret, value = "PRIV", "PUBA", "DAEMON_TOKEN", "daemon-token-v1"
	rig := ciphertest.NewRig(t, ciphertest.WithProjectDaemon(priv), ciphertest.WithProjectDaemon(puba))
	rig.Secrets.Put(policytest.Secret(secret, "legion-daemon", policy.TierAgent, value))
	if status, body := rig.Reread(t, secret); status != http.StatusOK {
		t.Fatalf("reread %s = %d %s, want 200", secret, status, body)
	}
	client := ciphertest.NewClient(t, rig.URL, strings.TrimPrefix(rig.URL, "http://"))
	privLogin, privKey := rig.TokenLogin(t, ciphertest.ProjectDaemonAccount(priv), "pod-uid-priv-daemon", ciphertest.ProjectDaemonService(priv))
	pubaLogin, pubaKey := rig.TokenLogin(t, ciphertest.ProjectDaemonAccount(puba), "pod-uid-puba-daemon", ciphertest.ProjectDaemonService(puba))
	enrolled := func(t *testing.T, what string, status int, body []byte) string {
		t.Helper()
		var answer struct {
			EnrollmentID string `json:"enrollment_id"`
		}
		if status != http.StatusCreated || json.Unmarshal(body, &answer) != nil || answer.EnrollmentID == "" {
			t.Fatalf("%s = %d %s, want 201 with an enrollment", what, status, body)
		}
		return answer.EnrollmentID
	}

	t.Run("publicPodReadsLegionDaemonsSecret", func(t *testing.T) {
		status, body, podKey := rig.EnrolPod(t, privKey, privLogin, ciphertest.WorkerAccount, "pod-uid-priv-public")
		enrollment := enrolled(t, "PRIV's daemon enrols a public pod", status, body)
		grant := client.RequestAgentSecret(t, podKey, enrollment, "a public pod of PRIV's daemon", secret)
		if got := client.GrantValues(t, podKey, enrollment, grant); got[secret] != value {
			t.Fatalf("the public pod's grant released %v, want %s's value: the pod asks as legion-daemon, as on main", got, secret)
		}
	})

	t.Run("privatePodReadsNoSecretOfLegionDaemon", func(t *testing.T) {
		status, body, podKey := rig.EnrolPod(t, privKey, privLogin, ciphertest.PrivatePodAccount(priv), "pod-uid-priv-private")
		enrollment := enrolled(t, "PRIV's daemon enrols its private pod", status, body)
		if answer := client.AskForAgentSecret(t, podKey, enrollment, "a private pod of PRIV", secret); answer.Status != http.StatusOK || answer.State != "denied" || answer.GrantID != nil {
			t.Fatalf("PRIV's private pod asked for %s and was answered %d %s, want 200 denied without a grant: its service is %s, which holds no secret of legion-daemon",
				secret, answer.Status, answer.Body, ciphertest.ProjectDaemonService(priv))
		}
	})

	t.Run("anotherDaemonEnrolsNoPrivatePod", func(t *testing.T) {
		for _, account := range []string{ciphertest.PrivatePodAccount(priv), ciphertest.PrivateSessionsAccount(priv)} {
			if status, body, _ := rig.EnrolPod(t, pubaKey, pubaLogin, account, "pod-uid-puba-enrols-"+strings.ReplaceAll(account, ":", "-")); status != http.StatusForbidden || !strings.Contains(string(body), "POD_NOT_LAUNCHED") {
				t.Errorf("PUBA's daemon enrolled a pod of %s = %d %s, want 403 POD_NOT_LAUNCHED: that account is bound to PRIV's daemon alone", account, status, body)
			}
		}
	})

	t.Run("registersItsPods", func(t *testing.T) {
		register := func(registrar, account, pod, session string) (int, []byte) {
			t.Helper()
			return rig.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
				map[string]string{"Authorization": "Bearer " + rig.MintAccountToken(t, registrar, 20*time.Minute)},
				map[string]any{"pod_token": rig.MintAccountPodToken(t, account, pod, 20*time.Minute), "session": session})
		}
		for _, row := range []struct{ account, pod, session string }{
			{ciphertest.ExchangeRolesAccount, "pod-uid-priv-roles", "priv-roles"},
			{ciphertest.PrivatePodAccount(priv), "pod-uid-priv-worker", "priv-worker"},
		} {
			if status, body := register(ciphertest.ProjectDaemonAccount(priv), row.account, row.pod, row.session); status != http.StatusCreated && status != http.StatusOK {
				t.Errorf("PRIV's daemon registers a pod of %s = %d %s, want it registered", row.account, status, body)
			}
		}
		if status, body := register(ciphertest.ProjectDaemonAccount(puba), ciphertest.PrivatePodAccount(priv), "pod-uid-puba-registers", "puba-registers-priv"); status != http.StatusForbidden || !strings.Contains(string(body), "POD_REGISTRAR_NOT_LISTED") {
			t.Errorf("PUBA's daemon registers a pod of PRIV's private account = %d %s, want 403 POD_REGISTRAR_NOT_LISTED", status, body)
		}
	})

	t.Run("oneAccountIsNoTwoProjectsDaemon", func(t *testing.T) {
		daemon := ciphertest.ProjectDaemonAccount(priv)
		e := map[string]string{
			"BROKER_K8S_OIDC_ISSUER":       "https://cluster.example",
			"BROKER_K8S_OIDC_AUDIENCE":     "dispatch-broker",
			"BROKER_EXCHANGE_K8S_AUDIENCE": "dispatch-exchange",
			"BROKER_EXCHANGE_ACCOUNTS": daemon + "=" + priv + "=" + rig.Operator + "=" + oauthwire.LegionDaemonSessionPrefix + priv + " " +
				daemon + "=" + puba + "=" + rig.Operator + "=" + oauthwire.LegionDaemonSessionPrefix + puba,
		}
		if _, err := kubernetes.LoadConfig(func(name string) string { return e[name] }); err == nil || !strings.Contains(err.Error(), daemon) {
			t.Fatalf("LoadConfig with %s listed as PRIV's daemon and PUBA's = %v, want a refusal naming the account", daemon, err)
		}
	})
}
