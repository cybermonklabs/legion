package api_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestAMintFailureEchoingTheRefreshTokenReachesNeitherTheSessionNorTheLog(t *testing.T) {
	const canary = "refresh-token-canary-77d2"
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil || request.ParseForm() != nil {
					return
				}
				_, _ = conn.Write([]byte("HTTP/1.1 " + request.PostForm.Get("refresh_token") + " OK\r\nContent-Length: 0\r\n\r\n"))
			}()
		}
	}()
	logged := policytest.CaptureLog(t)
	retry := &secrets.Retry{Sleep: func(context.Context, time.Duration) error { return nil }}
	ts := newTestServerWith(t, func(d *api.Deps) {
		login := secrets.GoogleLogin{TokenURL: "http://" + listener.Addr().String(), Retry: retry}
		d.Machine.Minters = map[string]requests.TypeMinter{
			policy.TypeGoogleLogin: {Mint: login.Mint, Metadata: login.Metadata},
		}
	})
	value := `{"type":"authorized_user","client_id":"client-id","client_secret":"` + "client-secret" + `","refresh_token":"` + canary + `"}`
	ts.Secrets.Put(policytest.TypeSecret("ECHOED_LOGIN", testApprover, policy.TierAgent, policy.TypeGoogleLogin, value))
	if status, body := ts.sessionReread(t, "ECHOED_LOGIN"); status != http.StatusOK {
		t.Fatalf("reread ECHOED_LOGIN = %d %s", status, body)
	}
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "read login", "ECHOED_LOGIN"), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %s, want an automatic grant", body)
	}
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	if status != http.StatusBadGateway || decode[wireError](t, body).Code != "MINT_FAILED" {
		t.Fatalf("POST values = %d %s, want 502 MINT_FAILED", status, body)
	}
	if strings.Contains(string(body), canary) {
		t.Fatal("the session's MINT_FAILED answer quotes the refresh token")
	}
	if !strings.Contains(logged.String(), requests.MintFailedMessage) {
		t.Fatalf("no %q line was logged", requests.MintFailedMessage)
	}
	if strings.Contains(logged.String(), canary) {
		t.Fatal("the broker's log quotes the refresh token")
	}
}

type kmsGrant struct {
	*testServer
	caller
	name, version, grantID string
}

var kmsGrants = map[string]func(*testing.T, secrets.KMSSigners) kmsGrant{
	policy.TypeGitHubAppKMS:  grantGitHubAppKMS,
	policy.TypeGoogleSession: grantGoogleSession,
}

func (ts *testServer) kmsGranted(t *testing.T, c caller, name, version string) kmsGrant {
	t.Helper()
	status, created, body := ts.createFor(t, c.key, c.id, "read the bucket", 300, name)
	if status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests for %s = %d %s, want an automatic grant", name, status, body)
	}
	return kmsGrant{testServer: ts, caller: c, name: name, version: version, grantID: *created.GrantID}
}

func grantGitHubAppKMS(t *testing.T, signers secrets.KMSSigners) kmsGrant {
	t.Helper()
	const name = "APP_KEYED"
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /app":
			_, _ = io.WriteString(w, `{"id":123456,"slug":"widgets-app"}`)
		case "GET /app/installations":
			_, _ = io.WriteString(w, `[{"id":7,"account":{"login":"acme"},"permissions":{"metadata":"read"}}]`)
		case "POST /app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_fixture","expires_at":%q,"permissions":{"metadata":"read"}}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	app := secrets.GitHubApp{Base: github.URL, KMS: &secrets.KMS{Signers: signers}, KMSKeyVersions: map[string]string{name: policytest.FixtureKMSKeyVersion}}
	ts := newTestServerWith(t, func(d *api.Deps) {
		local := d.Machine.Secrets.(*memory.Store)
		local.Put(policytest.TypeSecret(name, policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)))
		current := policytest.Roll(t, d.Machine.Policy, local, d.Machine.Store,
			policytest.ProfilesFile(`{"name": "`+name+`", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`))
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = current, current, current
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGitHubAppKMS: {Mint: app.MintKMS, Metadata: app.MetadataKMS}}
	})
	id, key := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	return ts.kmsGranted(t, caller{id, key}, name, policytest.FixtureKMSKeyVersion)
}

func grantGoogleSession(t *testing.T, signers secrets.KMSSigners) kmsGrant {
	t.Helper()
	const (
		slug    = "legion-acme-dev-worker"
		account = "system:serviceaccount:legion:" + slug
		version = policytest.FixtureGoogleSessionKeyVersion
	)
	minter := secrets.GoogleSession{Signers: signers, KeyVersions: map[string]string{testSession: version}}
	ts := newTestServerWith(t, func(d *api.Deps) {
		value := strings.Replace(policytest.TypeValue(policy.TypeGoogleSession),
			`"fleet":["dev-box-acme-dev"]`, `"`+approverService+`":["`+slug+`"]`, 1)
		secret := policytest.TypeSecret(testSession, policy.OwnerShared, policy.TierAgent, policy.TypeGoogleSession, value)
		secret.Tags[policy.TagRequesters] = approverService
		local := d.Machine.Secrets.(*memory.Store)
		local.Put(secret)
		current := policytest.Roll(t, d.Machine.Policy, local, d.Machine.Store, policytest.ProfilesFile(), approverService)
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = current, current, current
		d.Machine.ServicesByAccount = map[string]string{account: approverService}
		d.Machine.Minters = map[string]requests.TypeMinter{policy.TypeGoogleSession: {Mint: minter.Mint, Metadata: minter.Metadata}}
	})
	id, key := ts.newServicePod(t)
	if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set subject=$2, session_id='Enrolled-42' where id=$1`, id, account); err != nil {
		t.Fatal(err)
	}
	return ts.kmsGranted(t, caller{id, key}, testSession, version)
}

// TestAFailedKMSReleaseQuotesNeitherCloudKMSNorItsLibrary: a release that Cloud KMS does not sign
// is 502 MINT_FAILED with the bound key version and, where there is one, a status code, and one
// line for the operator, whose error field names that version too. A deadline is named by whichever
// of the call and its context ends first, and kmssigntest.OtherVersion answers with the bound
// version's name and a "0" after it. The warning of a public key that could not be read is another
// line, and is not read here. Controls: quote Cloud KMS's refusal, and "refused" is answered the
// fake's text; quote the key name that Cloud KMS answered with, and "another key version" is
// answered it; wrap the library's error, and "no client" is answered the file's path. Quote all
// three in the line's error alone, and the same rows fail on the line; log no error, and every
// failed release's line misses the version.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each row captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAFailedKMSReleaseQuotesNeitherCloudKMSNorItsLibrary(t *testing.T) {
	const path = "/absent/credentials-canary-3f1e.json"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for secretType, grant := range kmsGrants {
		for _, row := range []struct {
			name    string
			refusal codes.Code
			fault   kmssigntest.Fault
			timeout time.Duration
			absent  bool
			signed  bool
			codes   []string
		}{
			{name: "signed", signed: true},
			{name: "refused", refusal: codes.PermissionDenied, codes: []string{codes.PermissionDenied.String()}},
			{name: "late", fault: kmssigntest.Hang, timeout: 300 * time.Millisecond, codes: []string{codes.DeadlineExceeded.String(), context.DeadlineExceeded.Error()}},
			{name: "another key version", fault: kmssigntest.OtherVersion},
			{name: "no client", absent: true, codes: []string{codes.Unknown.String()}},
		} {
			t.Run(secretType+", "+row.name, func(t *testing.T) {
				// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
				capture := &logtest.Recorder{}
				logtest.SetDefault(t, capture)
				kms := kmssigntest.Start(t)
				kms.Refuse(row.refusal)
				kms.SetFault(row.fault)
				client := kms.Client()
				if row.absent {
					client = kmssigntest.UnmakeableClient(path)
				}
				if row.timeout > 0 {
					client.Timeout = row.timeout
				}
				g := grant(t, client)
				kms.AddVersion(g.version, key)
				status, body := g.session(t, g.key, g.id, http.MethodPost, "/v1/grants/"+g.grantID+"/values", nil)
				if row.signed {
					answer := decode[struct {
						Values map[string]string `json:"values"`
					}](t, body)
					if status != http.StatusOK || answer.Values[g.name] == "" {
						t.Fatalf("POST values = %d %s, want 200 with %s's value", status, body, g.name)
					}
					return
				}
				refused := decode[wireError](t, body)
				if status != http.StatusBadGateway || refused.Code != "MINT_FAILED" || !strings.Contains(refused.Error, g.version) {
					t.Errorf("POST values = %d %s, want 502 MINT_FAILED naming %s", status, body, g.version)
				}
				if len(row.codes) > 0 && !slices.ContainsFunc(row.codes, func(code string) bool { return strings.Contains(refused.Error, code) }) {
					t.Errorf("POST values = %s, want one of the codes %q", body, row.codes)
				}
				if lines := errorLines(capture, "read grant values", requests.MintFailedMessage); !slices.Equal(lines, []string{requests.MintFailedMessage}) {
					t.Fatalf("the failed release logged %q, want the one %q line", lines, requests.MintFailedMessage)
				}
				line := loggedAs(capture, requests.MintFailedMessage)[0]
				if said := fmt.Sprint(line["error"]); !strings.Contains(said, g.version) {
					t.Errorf("the failed release's line has the error %q, want one naming %s", said, g.version)
				}
				for _, foreign := range []string{kmssigntest.RefusalText, g.version + "0", path} {
					if strings.Contains(string(body), foreign) {
						t.Errorf("POST values = %s, want no %q, which is not the broker's own text", body, foreign)
					}
					if logged := fmt.Sprint(line); strings.Contains(logged, foreign) {
						t.Errorf("the failed release logged %s, want no %q, which is not the broker's own text", logged, foreign)
					}
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each row captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAReleaseWhoseCallerLeavesWhileCloudKMSSignsIsNoFailure(t *testing.T) {
	for secretType, grant := range kmsGrants {
		t.Run(secretType, func(t *testing.T) {
			// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			kms := kmssigntest.Start(t)
			g := grant(t, kms.Client())
			arrived, letGo := kms.Hold(g.version)
			defer letGo()
			release := g.startRelease(t, g.key, g.id, g.grantID)
			testwait.Receive(t, "the release to reach Cloud KMS", arrived)
			release.gaveUp(t, "POST /v1/grants/{id}/values of "+g.name)
			if n := g.endedCounted(t, "session", releaseCancelled); n != 1 {
				t.Errorf("broker_answers_total{%s} = %d, want 1: the release its caller ended", releaseCancelled, n)
			}
			if lines := errorLines(capture, "read grant values", requests.MintFailedMessage); len(lines) != 0 {
				t.Errorf("the release its caller ended logged %q, want no failure line", lines)
			}
		})
	}
}
