package ciphertest

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// PrivatePlacementNamespaces is the BROKER_PRIVATE_PLACEMENT_NAMESPACES a Rig given a project's
// daemon runs with (WithProjectDaemon): each project's private placement is legion-<key> and
// legion-<key>-sessions, as the deployment sets it.
const PrivatePlacementNamespaces = "legion-{key} legion-{key}-sessions"

// ProjectDaemonService is the service project's Legion daemon logs in as, legion-<key>-daemon:
// each project's daemon a broker identity of its own, never one two projects' daemons share.
func ProjectDaemonService(project string) string {
	return "legion-" + strings.ToLower(project) + "-daemon"
}

// ProjectDaemonAccount is the ServiceAccount project's Legion daemon logs in with, and the one its
// BROKER_EXCHANGE_ACCOUNTS entry lists: the entry names the project and fixes
// legion-daemon:<project>, which is how the broker knows the account is that project's daemon.
func ProjectDaemonAccount(project string) string {
	return oauthwire.AccountSubjectPrefix + "legion-system:" + ProjectDaemonService(project)
}

// PrivatePodAccount is the ServiceAccount of project's private pods, in the first namespace of its
// private placement, legion-<key>.
func PrivatePodAccount(project string) string {
	return oauthwire.AccountSubjectPrefix + "legion-" + strings.ToLower(project) + ":legion-worker"
}

// PrivateSessionsAccount is the ServiceAccount of project's private session pods, in the second
// namespace of its private placement, legion-<key>-sessions.
func PrivateSessionsAccount(project string) string {
	return oauthwire.AccountSubjectPrefix + "legion-" + strings.ToLower(project) + "-sessions:legion-session"
}

// WithProjectDaemon gives the broker project's own Legion daemon as the deployment's rows give one
// (each daemon a broker identity of its own): ProjectDaemonAccount logs in as ProjectDaemonService
// (BROKER_SERVICE_LOGINS) with the enroller pair <that service>=legion-daemon
// (BROKER_SERVICE_ENROLLERS), so it enrols the public pods WorkerAccount runs, which ask as
// legion-daemon; its BROKER_EXCHANGE_ACCOUNTS entry names project and Operator and fixes
// legion-daemon:<project>; BROKER_SERVICES binds PrivatePodAccount and PrivateSessionsAccount to
// its service, and BROKER_EXCHANGE_ACCOUNTS lists each for project and Operator with no fixed
// session; and BROKER_POD_REGISTRARS pairs the daemon's account with each of them and with
// ExchangeRolesAccount. The broker then reads BROKER_PRIVATE_PLACEMENT_NAMESPACES as
// PrivatePlacementNamespaces, and its policy registers legion-daemon and each daemon's service as
// owners a secret may name. Give the option once for each project; project must not be
// ExchangeProject, whose daemon session DaemonExchangeAccount's entry already fixes.
func WithProjectDaemon(project string) Option {
	return func(c *rigConfig) { c.projectDaemons = append(c.projectDaemons, project) }
}

// projectDaemonEntries are the BROKER_EXCHANGE_ACCOUNTS entries WithProjectDaemon adds for project,
// each naming person: the daemon's own, which fixes legion-daemon:<project>, and its private
// placement's two accounts', which fix no session, so the daemon registers each of their pods.
func projectDaemonEntries(project, person string) []string {
	return []string{
		ProjectDaemonAccount(project) + "=" + project + "=" + person + "=" + oauthwire.LegionDaemonSessionPrefix + project,
		PrivatePodAccount(project) + "=" + project + "=" + person,
		PrivateSessionsAccount(project) + "=" + project + "=" + person,
	}
}

// TokenLogin logs the pod podUID of account in as service over POST /v1/launcher-credentials/token,
// with the pod's own projected token and a request object that a new key signs for a
// launcher_credential detail naming service, as a daemon's launcher does. It answers the login's
// credential and its key, and fails t unless the broker answered 200 with a credential.
func (r *Rig) TokenLogin(t *testing.T, account, podUID, service string) (credentialID string, key *ecdsa.PrivateKey) {
	t.Helper()
	key = NewSigningKey(t)
	request, err := record.Sign(key, r.URL, []record.AuthorizationDetail{
		{Type: "launcher_credential", Identifier: service + "-" + podUID, Service: service},
	}, "", "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the token login's request object: %v", err)
	}
	status, body := r.Req(t, http.MethodPost, "/v1/launcher-credentials/token", nil, map[string]any{
		"token": r.MintAccountPodToken(t, account, podUID, 20*time.Minute), "request": request,
	})
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &login) != nil || login.CredentialID == "" {
		t.Fatalf("token login of %s's pod %s as %s = %d %s; want 200 with a credential", account, podUID, service, status, body)
	}
	return login.CredentialID, key
}

// EnrolPod asks POST /v1/enrollments to enrol the pod podUID of account under the login
// credentialID, whose key signs the launcher proof, with the pod's own projected token and the
// thumbprint of a new key, which it answers beside the broker's status and body: a test reads the
// enrollment id from a 201 and the refusal's code from any other answer.
func (r *Rig) EnrolPod(t *testing.T, loginKey *ecdsa.PrivateKey, credentialID, account, podUID string) (status int, body []byte, podKey *ecdsa.PrivateKey) {
	t.Helper()
	podKey = NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&podKey.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	p, err := proof.SignLauncher(loginKey, credentialID, http.MethodPost, r.URL+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	status, body = r.Req(t, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": p}, map[string]any{
		"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprint,
		"pod_token": r.MintAccountPodToken(t, account, podUID, 20*time.Minute),
	})
	return status, body, podKey
}
