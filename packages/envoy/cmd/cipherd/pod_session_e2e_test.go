package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson/podpersontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const (
	grantSessionX     = "019a0000-0000-7000-8000-0000000000aa"
	grantSessionY     = "019a0000-0000-7000-8000-0000000000bb"
	grantGrace        = "grace@example.com"
	grantPodNamespace = "engineering"
	grantSessionTTL   = "1h"
	grantReason       = "Read the fixture secret in the same agent session"
)

type podSessionRequest struct {
	RequestID  string `json:"request_id"`
	State      string `json:"state"`
	GrantID    string `json:"grant_id"`
	RecordID   string `json:"record_id"`
	Approver   string `json:"approver"`
	ApproveURL string `json:"approve_url"`
}

type podSessionRig struct {
	base, cli, databaseURL string
	issuer                 *oidctest.Issuer
	key                    *oidctest.Key
	cluster                *podpersontest.Cluster
	created                time.Time
	valueBytes             int
	valueHash              [32]byte
}

func TestPersonPodSessionGrant(t *testing.T) {
	t.Parallel()
	binary, cli := buildBroker(t), buildAgentSecrets(t)

	t.Run("Restart", func(t *testing.T) {
		r := startPodSessionRig(t, binary, cli)
		a := r.enroll(t, "pod-a", "uid-a", "ada", "sandbox-s", grantSessionX)
		approved := r.approve(t, a)
		r.read(t, a, approved.GrantID)

		r.cluster.DeletePod(grantPodNamespace, a.name)
		b := r.enroll(t, "pod-b", "uid-b", "ada", "sandbox-s", grantSessionX)
		if b.enrollmentID == a.enrollmentID {
			t.Fatal("pod-b reused pod-a's enrollment; want a fresh enrollment")
		}
		r.requireReuse(t, b, approved)
	})

	t.Run("WrongSession", func(t *testing.T) {
		r := startPodSessionRig(t, binary, cli)
		a := r.enroll(t, "pod-a", "uid-a", "ada", "sandbox-s", grantSessionX)
		approved := r.approve(t, a)
		c := r.enroll(t, "pod-c", "uid-c", "ada", "sandbox-t", grantSessionY)
		pending, _ := r.pending(t, c, ciphertest.NewBrowser(t, r.base, http.DefaultTransport, r.issuer))
		if pending.RecordID == approved.RecordID || pending.RequestID == approved.RequestID {
			t.Fatalf("pod-c should open its own approval card, separate from grant %s", approved.GrantID)
		}
		t.Logf("pod-c: new card %s offers approval; session X grant_id: %s", pending.RecordID, approved.GrantID)
		r.requireCounts(t, 2, 1, 1)
	})

	t.Run("BoxMove", func(t *testing.T) {
		r := startPodSessionRig(t, binary, cli)
		const host = "ada-devbox"
		boxKey := proofKey(t)
		live := newLiveBroker(strings.TrimPrefix(r.base, "http://"), boxKey)
		status, answer := live.exchange(t, signInForm(
			mintPersonToken(t, r.issuer, r.key, personPodPerson, deviceAudience, true, ciphertest.SignInDomain),
			mintMachineToken(t, r.issuer, r.key, requesterBoxAccount, machineAudience, true, "", ""), grantSessionX))
		credentialID, _ := answer[oauthwire.ExtraCredentialID].(string)
		if status != http.StatusOK || uuid.Validate(credentialID) != nil {
			t.Fatalf("POST /v1/oauth/token to sign Ada in on her dev box: HTTP %d, want 200 with a launcher credential ID", status)
		}
		box := enrolCLISession(t, r.cli, r.base, launcher{key: boxKey, credentialID: credentialID}, personPodPerson, host, grantSessionX)
		box.name = host
		t.Logf("%s: session %s, enrollment_id: %s", host, grantSessionX, box.enrollmentID)
		approved := r.approve(t, box)
		r.read(t, box, approved.GrantID)

		d := r.enroll(t, "pod-d", "uid-d", "ada", "sandbox-d", grantSessionX)
		r.requireReuse(t, d, approved)
	})

	t.Run("AnotherPerson", func(t *testing.T) {
		r := startPodSessionRig(t, binary, cli)
		a := r.enroll(t, "pod-a", "uid-a", "ada", "sandbox-s", grantSessionX)
		approved := r.approve(t, a)
		control := r.enroll(t, "grace-control", "uid-gc", "grace", "sandbox-grace-control", grantSessionY)
		if out := r.run(t, control, "self"); out.exit != 0 || cliField(t, out.stdout, "operator") != grantGrace {
			t.Fatalf("agent-secrets self (grace-control): exit %d, want a session acting for grace", out.exit)
		}
		_, refused := r.enrollPod(t, "grace-pod", "uid-g", "grace", "sandbox-grace", grantSessionX)
		if refused.exit != 1 || refused.stdout != "" || !strings.Contains(refused.stderr, "HTTP 403 SESSION_HELD") {
			t.Fatalf("agent-secrets enroll --pod (grace-pod): exit %d, want 1 with HTTP 403 SESSION_HELD and no enrollment\n%s", refused.exit, refused.stderr)
		}
		t.Logf("grace-pod: exit %d, HTTP 403 SESSION_HELD; no enrollment or grant", refused.exit)
		r.requireReuse(t, a, approved)
	})
}

func startPodSessionRig(t *testing.T, binary, cli string) *podSessionRig {
	t.Helper()
	databaseURL := storetest.URL(t)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "pod-session-key")
	ciphertest.SignIn(issuer, issuer.PublishKey(t, "signin-key"))
	google := startFakeGoogle(t)
	cluster := podpersontest.New()
	created := time.Now().UTC().Truncate(time.Second)
	value := uuid.NewString()
	secrets := requesterStore{
		path: filepath.Join(t.TempDir(), "memory-secrets.json"),
		rows: []memory.Secret{requesterRow(podPersonHumanSecret, personPodPerson, policy.TierHuman, value,
			map[string]string{policy.TagMaxGrant: grantSessionTTL})},
	}
	secrets.write(t)
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+requesterMintedToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if req.URL.Path != "/admin/directory/v1/groups/"+podPersonEngineering+"/members" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]string{
			{"email": personPodPerson, "type": "USER"}, {"email": grantGrace, "type": "USER"},
		}})
	}))
	t.Cleanup(directory.Close)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append([]string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secrets.path,
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_K8S_OIDC_ISSUER=" + podPersonCluster + "=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_GOOGLE_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_GOOGLE_OIDC_AUDIENCE=" + machineAudience,
		"BROKER_SIGNIN_DEVICE_AUDIENCE=" + deviceAudience,
		"BROKER_VM_SERVICES=" + requesterBoxService + "=" + requesterBoxAccount,
		"BROKER_PERSON_ROSTER_GROUPS=" + grantPodNamespace + "=" + podPersonEngineering,
		"BROKER_PERSON_POD_ISSUER=" + podPersonCluster,
		"BROKER_PERSON_POD_API=" + cluster.Serve(t, requesterMintedToken),
		"BROKER_PERSON_POD_ACCOUNT=" + podPersonClusterReader,
		"BROKER_PERSON_POD_ATTESTED_AFTER=" + grantPodNamespace + "=" + created.Add(-time.Hour).Format(time.RFC3339),
		"BROKER_PERSON_DOMAIN=example.com",
		"BROKER_DIRECTORY_ACCOUNT=" + podPersonGroupReader,
		"BROKER_DIRECTORY_URL=" + directory.URL,
		"BROKER_SIGNIN_ISSUER=" + issuer.URL(),
		"BROKER_SIGNIN_CLIENT_ID=" + ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN=" + ciphertest.SignInDomain,
	}, google.env()...)})
	requireHealthy(t, broker.Addr)
	return &podSessionRig{
		base: "http://" + broker.Addr, cli: cli, databaseURL: databaseURL,
		issuer: issuer, key: key, cluster: cluster, created: created,
		valueBytes: len(value), valueHash: sha256.Sum256([]byte(value)),
	}
}

func (r *podSessionRig) run(t *testing.T, session requesterSession, args ...string) ranAtStart {
	t.Helper()
	return runAtStart(t, "agent-secrets "+args[0]+" ("+session.name+")", r.cli, agentSecretsEnv(r.base, session.keyDir), args...)
}

func (r *podSessionRig) enrollPod(t *testing.T, name, uid, owner, sandbox, session string) (requesterSession, ranAtStart) {
	t.Helper()
	claims := r.issuer.Claims(podPersonAccount, enrolmentAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"name": name, "uid": uid}}
	token := r.issuer.Mint(t, r.key, claims)
	r.cluster.AddPod(token, podPersonAccount, grantPodNamespace, name, uid, podpersontest.Owned(owner), enrolmentAudience)
	r.cluster.ControlledBy(grantPodNamespace, name, sandbox, sandbox+"-uid", r.created)
	r.cluster.RecordSession(grantPodNamespace, sandbox, session)
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	writeWhole(t, tokenFile, token)
	pod := requesterSession{name: name, runtimeID: uid, person: owner + "@example.com", keyDir: filepath.Join(dir, "keys")}
	out := r.run(t, pod, "enroll", "--pod", "--pod-token-file", tokenFile, "--out", pod.keyDir)
	pod.enrollmentID = strings.TrimSpace(out.stdout)
	return pod, out
}

func (r *podSessionRig) enroll(t *testing.T, name, uid, owner, sandbox, session string) requesterSession {
	t.Helper()
	pod, out := r.enrollPod(t, name, uid, owner, sandbox, session)
	if out.exit != 0 || uuid.Validate(pod.enrollmentID) != nil {
		t.Fatalf("agent-secrets enroll --pod (%s): exit %d; want an enrollment ID\n%s", name, out.exit, out.stderr)
	}
	t.Logf("%s: uid %s, Sandbox %s, recorded session %s, enrollment_id: %s", name, uid, sandbox, session, pod.enrollmentID)
	return pod
}

func (r *podSessionRig) request(t *testing.T, session requesterSession) (podSessionRequest, int) {
	t.Helper()
	out := r.run(t, session, "request", "--json", "--ttl", grantSessionTTL, "--reason", grantReason, podPersonHumanSecret)
	var req podSessionRequest
	if err := json.Unmarshal([]byte(out.stdout), &req); err != nil || uuid.Validate(req.RequestID) != nil {
		t.Fatalf("agent-secrets request --json (%s): exit %d, want a request id in the response\n%s", session.name, out.exit, out.stderr)
	}
	t.Logf("%s request --ttl %s: exit %d, state: %s, request_id: %s, grant_id: %s, record_id: %s",
		session.name, grantSessionTTL, out.exit, req.State, req.RequestID, req.GrantID, req.RecordID)
	return req, out.exit
}

func (r *podSessionRig) pending(t *testing.T, session requesterSession, browser *ciphertest.Browser) (podSessionRequest, url.Values) {
	t.Helper()
	req, code := r.request(t, session)
	record, err := hex.DecodeString(req.RecordID)
	if code != cliExitPending || req.State != "pending" || req.GrantID != "" || err != nil || len(record) != sha256.Size {
		t.Fatalf("agent-secrets request (%s): want state pending, no grant, and an approval record", session.name)
	}
	if req.Approver != personPodPerson || req.ApproveURL != r.base+"/approve/"+req.RecordID {
		t.Fatalf("agent-secrets request (%s): approver %q, approve_url %q; want Ada and the link to this card at %s", session.name, req.Approver, req.ApproveURL, r.base)
	}
	browser.SignIn(t, req.RecordID, ciphertest.Person(personPodPerson))
	form := ciphertest.DecisionForm(t, browser.Page(t, req.RecordID).Body, req.RecordID)
	if form == nil {
		t.Fatalf("Ada's approval page for %s offers no decision", req.RecordID)
	}
	return req, form
}

func (r *podSessionRig) approve(t *testing.T, session requesterSession) podSessionRequest {
	t.Helper()
	browser := ciphertest.NewBrowser(t, r.base, http.DefaultTransport, r.issuer)
	req, form := r.pending(t, session, browser)
	res := browser.FromPage(t, "/approve", ciphertest.Decision(form, "approve"))
	if want := "/approve/" + req.RecordID + "?decided=" + req.RecordID; res.Status != http.StatusSeeOther || res.Header.Get("Location") != want {
		t.Fatalf("Ada's POST /approve for %s: HTTP %d, want 303 redirect to the decided card", req.RecordID, res.Status)
	}
	out := r.run(t, session, "status", req.RequestID)
	if out.exit != 0 || cliField(t, out.stdout, "state") != "granted" || cliField(t, out.stdout, "decided_by") != personPodPerson {
		t.Fatalf("agent-secrets status (%s): exit %d, want a grant approved by Ada\n%s", session.name, out.exit, out.stderr)
	}
	req.GrantID = cliField(t, out.stdout, "grant_id")
	if uuid.Validate(req.GrantID) != nil {
		t.Fatal("agent-secrets status showed no valid grant ID")
	}
	t.Logf("%s after Ada's approval (HTTP %d): state: granted, request_id: %s, grant_id: %s",
		session.name, res.Status, req.RequestID, req.GrantID)
	return req
}

func (r *podSessionRig) read(t *testing.T, session requesterSession, grantID string) {
	t.Helper()
	out := r.run(t, session, podPersonHumanSecret, "--ttl", grantSessionTTL, "--wait", "0s", "--reason", grantReason,
		"--", "sh", "-c", `printf %s "$ADA_HUMAN_TOKEN" | sha256sum`)
	if out.exit != 0 || strings.TrimSpace(out.stdout) != fmt.Sprintf("%x  -", r.valueHash) {
		t.Fatalf("agent-secrets %s --ttl %s --wait 0s -- <digest command> (%s): exit %d, want a matching SHA-256 digest", podPersonHumanSecret, grantSessionTTL, session.name, out.exit)
	}
	t.Logf("%s use: exit %d, grant_id: %s, value: SHA-256 matched (%d bytes)", session.name, out.exit, grantID, r.valueBytes)
}

func (r *podSessionRig) requireReuse(t *testing.T, session requesterSession, approved podSessionRequest) {
	t.Helper()
	again, code := r.request(t, session)
	if code != 0 || again.State != "granted" || again.GrantID != approved.GrantID || again.RequestID != approved.RequestID || again.ApproveURL != "" {
		t.Fatalf("%s: want immediate reuse of request %s grant %s with no approval link, got exit %d, state %s",
			session.name, approved.RequestID, approved.GrantID, code, again.State)
	}
	r.read(t, session, again.GrantID)
	r.requireCounts(t, 1, 1, 0)
}

func (r *podSessionRig) requireCounts(t *testing.T, wantRequests, wantGrants, wantPending int) {
	t.Helper()
	db := connectToBroker(t, r.databaseURL)
	var requests, grants, pending int
	if err := db.QueryRow(t.Context(), `select (select count(*) from requests),
		(select count(*) from grants), (select count(*) from requests where state = 'pending')`).
		Scan(&requests, &grants, &pending); err != nil {
		t.Fatalf("count requests, grants and pending approvals: %v", err)
	}
	t.Logf("PostgreSQL: requests=%d grants=%d pending=%d", requests, grants, pending)
	if requests != wantRequests || grants != wantGrants || pending != wantPending {
		t.Fatalf("want PostgreSQL requests=%d grants=%d pending=%d", wantRequests, wantGrants, wantPending)
	}
}
