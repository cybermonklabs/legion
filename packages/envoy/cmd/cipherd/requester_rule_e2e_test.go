package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	jason  = "jason@example.com"
	aditya = "aditya@example.com"
	sami   = "sami@example.com"

	requesterGCloudSami = "GCLOUD_DEMO"
	requesterAzureAdmin = "AZURE_ADMIN"
	requesterDevAditya  = "DEV_PERSON"
	requesterOpenSecret = "TEAM_WIKI_TOKEN"

	requesterGCloudValue = "gcloud-sami-value"
	requesterAzureValue  = "azure-admin-value"
	requesterOpenValue   = "team-wiki-value"

	requesterMaxGrant = "1h"
	requesterTTL      = "1h"

	requesterDaemonService = "legion-daemon"
	requesterDaemonAccount = "system:serviceaccount:example:example-daemon"

	requesterBoxService = "shared-box"
	requesterBoxAccount = "example-sharedbox@example-project.iam.gserviceaccount.com"

	requesterServiceAccount = "dev-aditya@example-project.iam.gserviceaccount.com"
	requesterMintedToken    = "ya29" + ".fake-dev-aditya-access-token"
	requesterBrokerOwnToken = "fake-broker-own-google-token"

	googleIAMHost = "iamcredentials.googleapis.com"

	requesterJasonBox      = "jason-devbox"
	requesterJasonSession  = "jason-devbox-1"
	requesterAdityaBox     = "shared-box-7"
	requesterAdityaSession = "aditya-shared-box-1"

	requesterGCPAdmin        = "GCP_ADMIN"
	requesterAdminTrue       = policy.AdminTrue
	requesterGCPAdminAccount = "workspace-admin@example-project.iam.gserviceaccount.com"
	requesterGCPAdminToken   = "ya29" + ".fake-gcp-admin-access-token"

	requesterDirectoryScope = "admin.directory.group"
	requesterGroupsScope    = "apps.groups.settings"
	requesterScopePrefix    = "https://www.googleapis.com/auth/"

	requesterUnboundSecret  = "GCP_UNBOUND"
	requesterUnboundAccount = "unbound-reports@example-project.iam.gserviceaccount.com"

	requesterDaemonLoginAccount = "system:serviceaccount:example:example-daemon-login"
	requesterDaemonPod          = "legion-daemon-pod-1"

	cliExitPending = 75
	cliExitDenied  = 77
)

func TestRequesterRuleEndToEnd(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)

	issuer := oidctest.New(t)
	clusterKey := issuer.PublishKey(t, "cluster-key")
	googleKey := issuer.PublishKey(t, "google-key")
	ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))

	google := startFakeGoogle(t)
	fakeStore := newRequesterStore(t)
	cli := buildAgentSecrets(t)

	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		giveUp,
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + fakeStore.path,
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_GOOGLE_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE=" + machineAudience,
		"BROKER_SIGNIN_DEVICE_AUDIENCE=" + deviceAudience,
		"BROKER_SIGNIN_ISSUER=" + issuer.URL(),
		"BROKER_SIGNIN_CLIENT_ID=" + ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN=" + ciphertest.SignInDomain,
		"BROKER_SERVICES=" + requesterDaemonService + "=" + requesterDaemonAccount,
		"BROKER_SERVICE_LOGINS=" + requesterDaemonService + "=" + requesterDaemonLoginAccount,
		"BROKER_VM_SERVICES=" + requesterBoxService + "=" + requesterBoxAccount,
		"BROKER_SERVICE_ACCOUNT_SECRETS=" + requesterDevAditya + "=" + requesterServiceAccount +
			" " + requesterGCPAdmin + "=" + requesterGCPAdminAccount,
		"BROKER_API_ACCOUNTS=" + dispatchCaller + "=" + apiAccount + " " + reviewCaller + "=" + reviewAccount,
	}, google.env()...)})
	base := "http://" + broker.Addr
	requireHealthy(t, broker.Addr)
	if strings.Contains(broker.Boot, "agent secret policy refused") {
		t.Fatalf("the broker refused one of this run's secrets at boot; every one of them must be served:\n%s", broker.Boot)
	}

	ctx := testwait.Context(t)
	db := connectToBroker(t, databaseURL)
	reviewedAt := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	if _, err := db.Exec(ctx, fmt.Sprintf(`alter table audit alter column at set default '%s'::timestamptz`, reviewedAt.Format(time.RFC3339))); err != nil {
		t.Fatalf("date this run's audit rows in a closed period: %v", err)
	}

	dispatchToken := accountToken(t, issuer, clusterKey, apiAccount)
	reviewToken := accountToken(t, issuer, clusterKey, reviewAccount)
	plain := newPlainBroker(broker.Addr)

	t.Log("--- jason's session: his own machine login on his own box, then a session enrolled under it")
	jasonLogin := machineLoginFor(t, plain, base, jason, requesterJasonBox, dispatchToken)
	jasonSession := enrolCLISession(t, cli, base, jasonLogin, jason, requesterJasonBox, requesterJasonSession)

	t.Log("--- aditya's session: his sign-in on a shared box, then a session enrolled under it")
	adityaBoxKey := proofKey(t)
	adityaLogin := signInOnSharedBox(t, newLiveBroker(broker.Addr, adityaBoxKey), adityaBoxKey, issuer, googleKey, aditya, requesterAdityaSession)
	adityaSession := enrolCLISession(t, cli, base, adityaLogin, aditya, requesterAdityaBox, requesterAdityaSession)

	t.Log("--- the daemon's pod: the service's own token login, then a pod it enrols for a key the real client made")
	pods := podBroker{t: t, base: base, issuer: issuer, key: clusterKey, audience: enrolmentAudience}
	daemonPod := enrolCLIPod(t, cli, pods, pods.logIn(requesterDaemonService, requesterDaemonLoginAccount),
		requesterDaemonService, requesterDaemonAccount, requesterDaemonPod)

	refused := map[string]string{}

	for _, row := range []struct {
		name    string
		session requesterSession
		secret  string
		proves  string
	}{
		{
			name:    "jason's session is refused DEV_PERSON, which lists aditya alone",
			session: jasonSession, secret: requesterDevAditya,
			proves: "a secret whose requesters name one person is refused to every other session before owner and tier are read",
		},
		{
			name:    "jason's session is refused GCLOUD_DEMO, which lists the daemon and sami",
			session: jasonSession, secret: requesterGCloudSami,
			proves: "a list of a service and one person admits neither jason's person nor his session's service, which is none",
		},
		{
			name:    "aditya's session is refused AZURE_ADMIN, which lists jason, the daemon and sami",
			session: adityaSession, secret: requesterAzureAdmin,
			proves: "being on one secret's list is not being on another's",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := row.session.run(t, cli, base, row.secret, "--ttl", requesterTTL, "--", "sh", "-c", "echo ran")
			if code != cliExitDenied {
				t.Fatalf("agent-secrets %s as %s exited %d, want %d (denied): %s\nstdout: %s\nstderr: %s",
					row.secret, row.session.person, code, cliExitDenied, row.proves, stdout, stderr)
			}
			if strings.Contains(stdout, "ran") {
				t.Fatalf("agent-secrets %s as %s ran its command; a denied request must run nothing:\nstdout: %s", row.secret, row.session.person, stdout)
			}
			for _, want := range []string{row.secret, policy.ReasonRequesterNotListed} {
				if !strings.Contains(stderr, want) {
					t.Fatalf("the client's own output does not carry %q:\nstderr: %s\nit must say which secret refused %s and that the rule was the requesters tag",
						want, stderr, row.session.person)
				}
			}
			id := requestIDFromDenial(t, stderr)
			refused[row.secret+" as "+row.session.person] = id
			t.Logf("%s was refused %s as request %s", row.session.person, row.secret, id)
		})
	}

	t.Run("aditya's session is granted DEV_PERSON and reads the token the fake IAM endpoint minted", func(t *testing.T) {
		code, stdout, stderr := adityaSession.run(t, cli, base, requesterDevAditya, "--ttl", requesterTTL,
			"--", "sh", "-c", `printf %s "$`+requesterDevAditya+`"`)
		if code != 0 || stdout != requesterMintedToken {
			t.Fatalf("agent-secrets %s as %s exited %d with stdout %q, want 0 and the minted token %q: the one person the list names is served at once\nstderr: %s",
				requesterDevAditya, aditya, code, stdout, requesterMintedToken, stderr)
		}
		if got := google.connects(); !slices.Contains(got, googleIAMHost+":443") {
			t.Fatalf("the broker's mint reached %v, want a call to %s:443: the release must go to the IAM Service Account Credentials API", got, googleIAMHost)
		}
		want := "/v1/projects/-/serviceAccounts/" + requesterServiceAccount + ":generateAccessToken"
		if got := google.mints(); !slices.Contains(got, want) {
			t.Fatalf("the IAM endpoint was asked for %v, want %s: the mint impersonates the account the stored value names", got, want)
		}
	})

	t.Run("a pod of legion-daemon is granted GCP_ADMIN by its owner and reads a token of exactly its scopes", func(t *testing.T) {
		code, stdout, stderr := daemonPod.run(t, cli, base, "request", requesterGCPAdmin, "--ttl", requesterTTL,
			"--reason", "the daemon pod needs its owner's admin grant")
		if code != cliExitPending {
			t.Fatalf("agent-secrets request %s as a pod of %s exited %d, want %d (pending): the list names the pod's service, and an admin secret is human tier, so it is the owner's to approve and never an automatic grant\nstdout: %s\nstderr: %s",
				requesterGCPAdmin, requesterDaemonService, code, cliExitPending, stdout, stderr)
		}
		if state := cliField(t, stdout, "state"); state != "pending" {
			t.Fatalf("agent-secrets request %s printed state %q, want pending:\n%s", requesterGCPAdmin, state, stdout)
		}
		if strings.Contains(stdout, policy.ReasonRequesterNotListed) {
			t.Fatalf("the pod was answered %s for a secret whose requesters name %s:\n%s", policy.ReasonRequesterNotListed, requesterDaemonService, stdout)
		}
		if !strings.Contains(stdout, "waiting for "+jason+" to approve it") {
			t.Fatalf("agent-secrets request %s does not name %s, who owns it, as the approver:\n%s", requesterGCPAdmin, jason, stdout)
		}
		recordID := path.Base(approveURLFrom(t, stdout))

		browser := ciphertest.NewBrowser(t, base, http.DefaultTransport, issuer)
		browser.SignIn(t, recordID, ciphertest.Person(jason))
		form := ciphertest.DecisionForm(t, browser.Page(t, recordID).Body, recordID)
		if form == nil {
			t.Fatalf("jason's page for %s offers no decision; it is his to approve", recordID)
		}
		res := browser.FromPage(t, "/approve", ciphertest.Decision(form, "approve"))
		if want := "/approve/" + recordID + "?decided=" + recordID; res.Status != http.StatusSeeOther || res.Header.Get("Location") != want {
			t.Fatalf("jason's Approve = %d to %q, want 303 to %s:\n%s", res.Status, res.Header.Get("Location"), want, res.Body)
		}

		code, stdout, stderr = daemonPod.run(t, cli, base, requesterGCPAdmin, "--ttl", requesterTTL,
			"--", "sh", "-c", `printf %s "$`+requesterGCPAdmin+`"`)
		if code != 0 || stdout != requesterGCPAdminToken {
			t.Fatalf("agent-secrets %s as a pod of %s exited %d with stdout %q, want 0 and the minted token %q: the pod reads the token of the account the deployment bound to the secret\nstderr: %s",
				requesterGCPAdmin, requesterDaemonService, code, stdout, requesterGCPAdminToken, stderr)
		}

		wantPath := "/v1/projects/-/serviceAccounts/" + requesterGCPAdminAccount + ":generateAccessToken"
		var minted []mintRequest
		for _, call := range google.mintRequests() {
			if call.path == wantPath {
				minted = append(minted, call)
			}
		}
		if len(minted) != 1 {
			t.Fatalf("the IAM endpoint answered %d mints at %s, want exactly one: the release impersonates the one account BROKER_SERVICE_ACCOUNT_SECRETS binds to %s, and it was asked for %v",
				len(minted), wantPath, requesterGCPAdmin, google.mints())
		}
		wantScopes := []string{requesterScopePrefix + requesterDirectoryScope, requesterScopePrefix + requesterGroupsScope}
		if !slices.Equal(minted[0].scopes, wantScopes) {
			t.Fatalf("the mint of %s asked Google for scopes %v, want exactly %v: an administrator's token carries the secret's own Workspace scopes and nothing wider",
				requesterGCPAdmin, minted[0].scopes, wantScopes)
		}
	})

	t.Run("a google-service-account secret the deployment binds to no account is refused at the mint", func(t *testing.T) {
		before := len(google.mints())
		code, stdout, stderr := adityaSession.run(t, cli, base, requesterUnboundSecret, "--ttl", requesterTTL,
			"--", "sh", "-c", "echo ran")
		if code != 1 || strings.Contains(stdout, "ran") {
			t.Fatalf("agent-secrets %s as %s, who owns it at agent tier, exited %d with stdout %q, want 1 and nothing run: the grant is his, and the release is what fails\nstderr: %s",
				requesterUnboundSecret, aditya, code, stdout, stderr)
		}
		for _, want := range []string{requesterUnboundSecret, secrets.ErrMintNotBound.Error(), "MINT_FAILED"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("the client's own output does not carry %q:\nstderr: %s\nthe session must read which secret released nothing and that its binding is why", want, stderr)
			}
		}
		record := broker.AwaitRecord(t, requests.MintFailedMessage, map[string]any{"name": requesterUnboundSecret})
		if record["class"] != "binding" {
			t.Fatalf("the broker's %q line for %s carries class %v, want binding: %v", requests.MintFailedMessage, requesterUnboundSecret, record["class"], record)
		}
		for _, got := range google.mints() {
			if strings.Contains(got, requesterUnboundAccount) {
				t.Fatalf("the IAM endpoint was asked for %s: a secret the deployment binds to no account must reach Google not at all", got)
			}
		}
		if after := len(google.mints()); after != before {
			t.Fatalf("the IAM endpoint answered %d mints while %s was released, want none", after-before, requesterUnboundSecret)
		}
	})

	var openRecordID string
	t.Run("a secret with no requesters is still an approval request to its owner", func(t *testing.T) {
		code, stdout, stderr := jasonSession.run(t, cli, base, "request", requesterOpenSecret,
			"--reason", "checking a secret with no requesters still waits for its owner")
		if code != cliExitPending {
			t.Fatalf("agent-secrets request %s as %s exited %d, want %d (pending): a secret with no requesters reaches its owner as it always has\nstdout: %s\nstderr: %s",
				requesterOpenSecret, jason, code, cliExitPending, stdout, stderr)
		}
		if state := cliField(t, stdout, "state"); state != "pending" {
			t.Fatalf("agent-secrets request %s printed state %q, want pending:\n%s", requesterOpenSecret, state, stdout)
		}
		if strings.Contains(stdout, policy.ReasonRequesterNotListed) {
			t.Fatalf("a secret with no requesters was answered %s:\n%s", policy.ReasonRequesterNotListed, stdout)
		}
		approve := approveURLFrom(t, stdout)
		if !strings.Contains(stdout, "waiting for "+sami+" to approve it") {
			t.Fatalf("agent-secrets request %s does not name %s as the approver:\n%s", requesterOpenSecret, sami, stdout)
		}
		if !strings.HasPrefix(approve, base+"/approve/") {
			t.Fatalf("the approve URL is %q, want a page of the broker at %s", approve, base)
		}
		openRecordID = path.Base(approve)
		t.Logf("%s waits on %s at %s", requesterOpenSecret, sami, approve)
	})

	t.Run("approving a pending request the list no longer allows records a policy denial", func(t *testing.T) {
		code, stdout, stderr := jasonSession.run(t, cli, base, "request", requesterAzureAdmin, "--ttl", requesterTTL,
			"--reason", "checking an approval after the list drops the requester")
		if code != cliExitPending {
			t.Fatalf("agent-secrets request %s as %s exited %d, want %d (pending): the list still names jason, and the secret is sami's to approve\nstdout: %s\nstderr: %s",
				requesterAzureAdmin, jason, code, cliExitPending, stdout, stderr)
		}
		requestID := cliField(t, stdout, "request_id")
		recordID := path.Base(approveURLFrom(t, stdout))

		fakeStore.retag(t, requesterAzureAdmin, policy.TagRequesters, requesterDaemonService+" "+sami)
		fakeStore.reread(t, broker, databaseURL, requesterAzureAdmin)

		browser := ciphertest.NewBrowser(t, base, http.DefaultTransport, issuer)
		browser.SignIn(t, recordID, ciphertest.Person(sami))
		form := ciphertest.DecisionForm(t, browser.Page(t, recordID).Body, recordID)
		if form == nil {
			t.Fatalf("sami's page for %s offers no decision; it is hers to approve", recordID)
		}
		res := browser.FromPage(t, "/approve", ciphertest.Decision(form, "approve"))
		if want := "/approve/" + recordID + "?decided=" + recordID; res.Status != http.StatusSeeOther || res.Header.Get("Location") != want {
			t.Fatalf("sami's Approve = %d to %q, want 303 to %s:\n%s", res.Status, res.Header.Get("Location"), want, res.Body)
		}
		answer := ciphertest.PageText(t, browser.Get(t, res.Header.Get("Location")).Body)
		t.Logf("the page after sami's Approve reads: %s", answer)
		for _, want := range []string{requesterAzureAdmin, policy.ReasonRequesterNotListed} {
			if !strings.Contains(answer, want) {
				t.Fatalf("the page's answer does not carry %q:\n%s\nit must say which secret refused the approval and why", want, answer)
			}
		}

		var state, decidedBy, detail string
		if err := db.QueryRow(ctx, `select state, coalesce(decided_by,''), coalesce(decision_detail,'') from requests where id = $1`,
			requestID).Scan(&state, &decidedBy, &detail); err != nil {
			t.Fatalf("read request %s: %v", requestID, err)
		}
		if state != "denied" || decidedBy != requests.PolicyDeniedActor || detail != requesterAzureAdmin+": "+policy.ReasonRequesterNotListed {
			t.Fatalf("request %s = state %q decided_by %q detail %q, want denied by %s with %q: the policy and not sami made that answer",
				requestID, state, decidedBy, detail, requests.PolicyDeniedActor, requesterAzureAdmin+": "+policy.ReasonRequesterNotListed)
		}
		var grants int
		if err := db.QueryRow(ctx, `select count(*) from grants where request_id = $1`, requestID).Scan(&grants); err != nil {
			t.Fatalf("count the grants of request %s: %v", requestID, err)
		}
		if grants != 0 {
			t.Fatalf("request %s holds %d grants, want none: an approval the policy denied releases nothing", requestID, grants)
		}

		code, stdout, stderr = jasonSession.run(t, cli, base, "status", requestID)
		if code != 0 {
			t.Fatalf("agent-secrets status %s exited %d:\nstdout: %s\nstderr: %s", requestID, code, stdout, stderr)
		}
		for _, want := range []struct{ field, value string }{
			{"state", "denied"},
			{"decided_by", requests.PolicyDeniedActor},
			{"detail", requesterAzureAdmin + ": " + policy.ReasonRequesterNotListed},
		} {
			if got := cliField(t, stdout, want.field); got != want.value {
				t.Fatalf("agent-secrets status %s printed %s %q, want %q:\n%s", requestID, want.field, got, want.value, stdout)
			}
		}
		if openRecordID == recordID {
			t.Fatalf("the two pending records are one (%s); each row must have a record of its own", recordID)
		}
	})

	t.Run("the access review reads every refusal in the grant log, with its session and its person", func(t *testing.T) {
		params := url.Values{
			"since": {reviewedAt.Add(-time.Hour).Format(time.RFC3339)},
			"until": {reviewedAt.Add(time.Hour).Format(time.RFC3339)},
		}
		status, answer := plain.send(t, plain.plain, brokerCall{
			method: http.MethodGet, path: grantLogRoute + "?" + params.Encode(),
			bearer: reviewToken, shown: "(as <access-review-token>)",
		})
		if status != http.StatusOK {
			t.Fatalf("GET %s as %s = %d %s, want 200", grantLogRoute, reviewCaller, status, answer)
		}
		var page struct {
			Events []store.GrantLogEvent `json:"events"`
		}
		if err := json.Unmarshal(answer, &page); err != nil {
			t.Fatalf("decode the grant log: %v", err)
		}

		for _, want := range []struct {
			secret  string
			session requesterSession
		}{
			{requesterDevAditya, jasonSession},
			{requesterGCloudSami, jasonSession},
			{requesterAzureAdmin, adityaSession},
		} {
			requestID := refused[want.secret+" as "+want.session.person]
			if requestID == "" {
				t.Fatalf("no refusal of %s as %s was recorded above, so there is nothing to look for", want.secret, want.session.person)
			}
			var found []store.GrantLogEvent
			for _, ev := range page.Events {
				if ev.Kind == "request.created" && ev.RequestID == requestID {
					found = append(found, ev)
				}
			}
			if len(found) != 1 {
				t.Fatalf("the grant log holds %d request.created events for request %s (%s as %s), want exactly one: every refusal is in the review",
					len(found), requestID, want.secret, want.session.person)
			}
			ev := found[0]
			if ev.State != "denied" || !strings.Contains(ev.Detail, policy.ReasonRequesterNotListed) {
				t.Errorf("the grant log's %s refusal = state %q detail %q, want denied carrying %q",
					want.secret, ev.State, ev.Detail, policy.ReasonRequesterNotListed)
			}
			if ev.Person != want.session.person {
				t.Errorf("the grant log's %s refusal names person %q, want %q: the review reads who was refused",
					want.secret, ev.Person, want.session.person)
			}
			if ev.Session.Kind != "session" || ev.Session.SessionID != want.session.name || ev.Session.RuntimeID != want.session.runtimeID {
				t.Errorf("the grant log's %s refusal names session %+v, want the session enrollment %s on %s: the review reads which session was refused",
					want.secret, ev.Session, want.session.name, want.session.runtimeID)
			}
			if ev.EnrollmentID != want.session.enrollmentID {
				t.Errorf("the grant log's %s refusal names enrollment %q, want %q", want.secret, ev.EnrollmentID, want.session.enrollmentID)
			}
			secretRows := []store.GrantLogSecret{{Name: want.secret, Decision: policy.Deny}}
			if !slices.Equal(ev.Secrets, secretRows) {
				t.Errorf("the grant log's %s refusal lists secrets %+v, want %+v", want.secret, ev.Secrets, secretRows)
			}
		}
	})
}

type requesterSession struct {
	keyDir       string
	enrollmentID string
	name         string
	runtimeID    string
	person       string
	service      string
}

func (s requesterSession) actor() string {
	if s.person != "" {
		return s.person
	}
	return "a pod of " + s.service
}

func (s requesterSession) run(t *testing.T, cli, brokerURL string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	ran := runAtStart(t, "agent-secrets "+strings.Join(args, " ")+" as "+s.actor(), cli, agentSecretsEnv(brokerURL, s.keyDir), args...)
	t.Logf("$ agent-secrets %s (as %s on %s)\n< exit %d\n< stdout: %s\n< stderr: %s",
		strings.Join(args, " "), s.actor(), s.name, ran.exit, ran.stdout, ran.stderr)
	return ran.exit, ran.stdout, ran.stderr
}

func enrolCLISession(t *testing.T, cli, base string, by launcher, person, runtimeID, sessionName string) requesterSession {
	t.Helper()
	keyDir := filepath.Join(t.TempDir(), runtimeID)
	keygen := exec.Command(cli, "keygen", "--out", keyDir)
	keygen.Env = agentSecretsEnv(base, keyDir)
	thumbprint, err := keygen.Output()
	if err != nil {
		t.Fatalf("agent-secrets keygen --out %s: %v", keyDir, err)
	}
	b := podBroker{t: t, base: base}
	signed, err := proof.SignLauncher(by.key, by.credentialID, http.MethodPost, base+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, answer := b.post("/v1/enrollments", map[string]string{"Proof": signed}, map[string]any{
		"kind": "session", "runtime_id": runtimeID, "operator": person,
		"thumbprint": strings.TrimSpace(string(thumbprint)), "session_id": sessionName,
	})
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	b.decode(answer, &enrolled)
	if status != http.StatusCreated || enrolled.EnrollmentID == "" {
		t.Fatalf("enrol %s's session %s = %d %s, want 201 with an enrollment_id", person, sessionName, status, answer)
	}
	writeWhole(t, filepath.Join(keyDir, "enrollment"), enrolled.EnrollmentID+"\n")
	return requesterSession{keyDir: keyDir, enrollmentID: enrolled.EnrollmentID, name: sessionName, runtimeID: runtimeID, person: person}
}

func enrolCLIPod(t *testing.T, cli string, pods podBroker, by launcher, service, account, podUID string) requesterSession {
	t.Helper()
	keyDir := filepath.Join(t.TempDir(), podUID)
	keygen := exec.Command(cli, "keygen", "--out", keyDir)
	keygen.Env = agentSecretsEnv(pods.base, keyDir)
	thumbprint, err := keygen.Output()
	if err != nil {
		t.Fatalf("agent-secrets keygen --out %s: %v", keyDir, err)
	}
	enrollmentID := enrollKey(pods, by, podUID, strings.TrimSpace(string(thumbprint)),
		mintPodToken(t, pods.issuer, pods.key, account, pods.audience, podUID))
	writeWhole(t, filepath.Join(keyDir, "enrollment"), enrollmentID+"\n")
	return requesterSession{keyDir: keyDir, enrollmentID: enrollmentID, name: podUID, runtimeID: podUID, service: service}
}

func machineLoginFor(t *testing.T, live *liveBroker, base, person, host, dispatchToken string) launcher {
	t.Helper()
	key := proofKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	request, err := record.Sign(key, base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: host},
	}, "", person, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {oauthwire.Scope},
		"dpop_jkt": {thumbprint}, "request": {request},
	}
	status, answer := live.send(t, live.plain, brokerCall{
		method: http.MethodPost, path: "/v1/oauth/device_authorization",
		contentType: formContentType, body: form.Encode(), shown: shownForm(form),
	})
	var started struct {
		UserCode string `json:"user_code"`
	}
	if err := json.Unmarshal(answer, &started); err != nil || status != http.StatusOK || started.UserCode == "" {
		t.Fatalf("%s's device authorization on %s = %d %s, want 200 with a user code", person, host, status, answer)
	}

	body, err := json.Marshal(map[string]string{"code": started.UserCode})
	if err != nil {
		t.Fatal(err)
	}
	status, looked := live.callAs(t, http.MethodPost, "/v1/machine-logins/lookup", dispatchToken, "application/json", string(body))
	recordID, _ := looked["record_id"].(string)
	if status != http.StatusOK || recordID == "" {
		t.Fatalf("Dispatch's lookup of %s's login code = %d %v, want 200 with a record_id", person, status, looked)
	}

	decision, err := json.Marshal(map[string]string{"approver": person, "code": started.UserCode})
	if err != nil {
		t.Fatal(err)
	}
	status, approved := live.callAs(t, http.MethodPost, "/v1/credential-requests/"+recordID+"/approve", dispatchToken, "application/json", string(decision))
	credentialID, _ := approved["credential_id"].(string)
	if status != http.StatusOK || approved["state"] != "approved" || credentialID == "" {
		t.Fatalf("%s's approval of their own machine login = %d %v, want 200 approved with a credential_id", person, status, approved)
	}
	return launcher{key: key, credentialID: credentialID}
}

func signInOnSharedBox(t *testing.T, live *liveBroker, boxKey *ecdsa.PrivateKey, issuer *oidctest.Issuer, key *oidctest.Key, person, session string) launcher {
	t.Helper()
	status, body := live.exchange(t, signInForm(
		mintPersonToken(t, issuer, key, person, deviceAudience, true, ciphertest.SignInDomain),
		mintMachineToken(t, issuer, key, requesterBoxAccount, machineAudience, true, "", ""), session))
	credentialID, _ := body[oauthwire.ExtraCredentialID].(string)
	if status != http.StatusOK || credentialID == "" {
		t.Fatalf("%s's sign-in on %s = %d %v, want 200 with the launcher credential the sign-in holds", person, requesterBoxAccount, status, body)
	}
	return launcher{key: boxKey, credentialID: credentialID}
}

func cliField(t *testing.T, out, name string) string {
	t.Helper()
	for line := range strings.SplitSeq(out, "\n") {
		if value, ok := strings.CutPrefix(line, name+": "); ok {
			return strings.TrimSpace(value)
		}
	}
	t.Fatalf("agent-secrets printed no %q line:\n%s", name, out)
	return ""
}

var approveURLPattern = regexp.MustCompile(`approve it on the secrets broker: (\S+)`)

func approveURLFrom(t *testing.T, out string) string {
	t.Helper()
	match := approveURLPattern.FindStringSubmatch(out)
	if match == nil {
		t.Fatalf("agent-secrets named no approval page for the pending request:\n%s", out)
	}
	return match[1]
}

var denialPattern = regexp.MustCompile(`agent-secrets: request (\S+) to .* was denied`)

func requestIDFromDenial(t *testing.T, stderr string) string {
	t.Helper()
	match := denialPattern.FindStringSubmatch(stderr)
	if match == nil {
		t.Fatalf("the client printed no denial line to read a request id from:\n%s", stderr)
	}
	return match[1]
}

type requesterStore struct {
	path string
	rows []memory.Secret
}

func newRequesterStore(t *testing.T) *requesterStore {
	t.Helper()
	s := &requesterStore{path: filepath.Join(t.TempDir(), "memory-secrets.json"), rows: []memory.Secret{
		requesterRow(requesterGCloudSami, sami, policy.TierHuman, requesterGCloudValue, map[string]string{
			policy.TagRequesters: requesterDaemonService + " " + sami,
			policy.TagMaxGrant:   requesterMaxGrant,
		}),
		requesterRow(requesterAzureAdmin, sami, policy.TierHuman, requesterAzureValue, map[string]string{
			policy.TagRequesters: jason + " " + requesterDaemonService + " " + sami,
			policy.TagMaxGrant:   requesterMaxGrant,
		}),
		requesterRow(requesterDevAditya, aditya, policy.TierAgent, `{"service_account":"`+requesterServiceAccount+`"}`, map[string]string{
			policy.TagType:       policy.TypeGoogleServiceAccount,
			policy.TagRequesters: aditya,
			policy.TagMaxGrant:   requesterMaxGrant,
		}),
		requesterRow(requesterGCPAdmin, jason, policy.TierHuman, `{"service_account":"`+requesterGCPAdminAccount+`"}`, map[string]string{
			policy.TagType:       policy.TypeGoogleServiceAccount,
			policy.TagRequesters: jason + " " + requesterDaemonService,
			policy.TagMaxGrant:   requesterMaxGrant,
			policy.TagAdmin:      requesterAdminTrue,
			policy.TagScopes:     requesterDirectoryScope + " " + requesterGroupsScope,
		}),
		requesterRow(requesterUnboundSecret, aditya, policy.TierAgent, `{"service_account":"`+requesterUnboundAccount+`"}`, map[string]string{
			policy.TagType:       policy.TypeGoogleServiceAccount,
			policy.TagRequesters: aditya,
			policy.TagMaxGrant:   requesterMaxGrant,
		}),
		requesterRow(requesterOpenSecret, sami, policy.TierHuman, requesterOpenValue, nil),
	}}
	s.write(t)
	return s
}

func requesterStoreName(name string) string {
	slug, err := policy.NameToSlug(name)
	if err != nil {
		panic(fmt.Sprintf("requester_rule_e2e_test: %q: %v", name, err))
	}
	return testSecretsPrefix + slug
}

func requesterRow(name, owner, tier, value string, extra map[string]string) memory.Secret {
	row := memory.Secret{
		Name:  requesterStoreName(name),
		Tags:  map[string]string{policy.TagOwner: owner, policy.TagTier: tier},
		Value: value,
	}
	for tag, setting := range extra {
		row.Tags[tag] = setting
	}
	return row
}

func (s *requesterStore) write(t *testing.T) {
	t.Helper()
	content, err := json.MarshalIndent(map[string]any{"secrets": s.rows}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s *requesterStore) retag(t *testing.T, name, tag, value string) {
	t.Helper()
	stored := requesterStoreName(name)
	for i := range s.rows {
		if s.rows[i].Name != stored {
			continue
		}
		s.rows[i].Tags[tag] = value
		s.write(t)
		return
	}
	t.Fatalf("the memory store holds no secret served as %s", name)
}

func (s *requesterStore) reread(t *testing.T, broker *brokerProcess, databaseURL, name string) {
	t.Helper()
	if status, _, answer := broker.sessionReread(t, databaseURL, name); status != http.StatusOK || answer["served"] != true {
		t.Fatalf("a session's reread of %s = status %d, %v; want it served under its new tags", name, status, answer)
	}
}

type fakeGoogle struct {
	credentialsFile string
	caFile          string
	proxyURL        string

	mu      sync.Mutex
	connect []string
	minted  []mintRequest
}

type mintRequest struct {
	path   string
	scopes []string
}

func (g *fakeGoogle) env() []string {
	return []string{
		"GOOGLE_APPLICATION_CREDENTIALS=" + g.credentialsFile,
		"HTTPS_PROXY=" + g.proxyURL,
		"https_proxy=" + g.proxyURL,
		"NO_PROXY=",
		"no_proxy=",
		"SSL_CERT_FILE=" + g.caFile,
	}
}

func (g *fakeGoogle) connects() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.connect)
}

func (g *fakeGoogle) mints() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	paths := make([]string, 0, len(g.minted))
	for _, call := range g.minted {
		paths = append(paths, call.path)
	}
	return paths
}

func (g *fakeGoogle) mintRequests() []mintRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.minted)
}

func startFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()
	g := &fakeGoogle{}

	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			t.Errorf("the broker's own-credential endpoint was asked %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": requesterBrokerOwnToken, "token_type": "Bearer", "expires_in": 3600,
		})
	}))
	t.Cleanup(own.Close)

	g.credentialsFile = filepath.Join(t.TempDir(), "application_default_credentials.json")
	const adcClientPhrase, adcRenewPhrase = "example-broker-secret", "example-broker-refresh-token"
	credentials, err := json.Marshal(map[string]string{
		"type":          "authorized_user",
		"client_id":     "example-broker.apps.googleusercontent.example",
		"client_secret": adcClientPhrase,
		"refresh_token": adcRenewPhrase,
		"token_uri":     own.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.credentialsFile, credentials, 0o600); err != nil {
		t.Fatal(err)
	}

	caPEM, leaf := fakeGoogleCertificate(t, googleIAMHost)
	g.caFile = filepath.Join(t.TempDir(), "iam-ca.pem")
	if err := os.WriteFile(g.caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	iam := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Scope []string `json:"scope"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Errorf("the IAM endpoint could not read the mint's body at %s: %v", r.URL.Path, err)
		}
		g.mu.Lock()
		g.minted = append(g.minted, mintRequest{path: r.URL.Path, scopes: asked.Scope})
		g.mu.Unlock()
		if got := r.Header.Get("Authorization"); got != "Bearer "+requesterBrokerOwnToken {
			t.Errorf("the IAM endpoint was called with Authorization %q, want the broker's own Google token", got)
			http.Error(w, `{"error":{"message":"unauthenticated"}}`, http.StatusUnauthorized)
			return
		}
		minted := requesterMintedToken
		if strings.Contains(r.URL.Path, requesterGCPAdminAccount) {
			minted = requesterGCPAdminToken
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": minted, "expireTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	}))
	iam.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	iam.StartTLS()
	t.Cleanup(iam.Close)

	g.proxyURL = "http://" + startConnectProxy(t, g, iam.Listener.Addr().String())
	return g
}

func startConnectProxy(t *testing.T, g *fakeGoogle, upstream string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the mint's proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go proxyOneTunnel(g, client, upstream)
		}
	}()
	return listener.Addr().String()
}

func proxyOneTunnel(g *fakeGoogle, client net.Conn, upstream string) {
	defer client.Close()
	buffered := bufio.NewReader(client)
	request, err := http.ReadRequest(buffered)
	if err != nil || request.Method != http.MethodConnect {
		return
	}
	g.mu.Lock()
	g.connect = append(g.connect, request.Host)
	g.mu.Unlock()
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer server.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(server, buffered)
		if half, ok := server.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, server)
}

func fakeGoogleCertificate(t *testing.T, host string) (caPEM []byte, leaf tls.Certificate) {
	t.Helper()
	authorityKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	authority := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "agent-secrets test certificate authority"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, authority, authority, &authorityKey.PublicKey, authorityKey)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := x509.ParseCertificate(authorityDER)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, server, parent, &serverKey.PublicKey, authorityKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authorityDER}),
		tls.Certificate{Certificate: [][]byte{serverDER}, PrivateKey: serverKey}
}
