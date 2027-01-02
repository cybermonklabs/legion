package api_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/reasoncheck"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
)

// reasonHoldsCredential is the code the API answers a new request whose reason the credential
// detector flags.
const reasonHoldsCredential = "REASON_HOLDS_CREDENTIAL"

// plantedReason is a reason that holds a made-up credential, and the pieces of that credential: a
// text that holds none of them holds no part of it a reader could tell.
type plantedReason struct {
	name, reason string
	pieces       []string
}

// plantedReasons are the reasons the rows below plant a credential in: a classic GitHub token, a
// form credentialform names, and a password assigned in a connection string, which no form names
// and the detector alone finds. cleanAsk is like the first without the token, and correctedAsk is
// the second's correction.
func plantedReasons(t *testing.T) []plantedReason {
	t.Helper()
	token := credentialformtest.Named(t, "a classic GitHub token").Text
	shapes := credentialstest.Shapes()
	i := slices.IndexFunc(shapes, func(s credentialstest.Shape) bool { return s.Name == "a password assigned in a connection string" })
	if i < 0 {
		t.Fatal("credentialstest holds no password assigned in a connection string")
	}
	return []plantedReason{
		{name: "a classic GitHub token", reason: "rotate the GitHub token " + token + " for staging", pieces: runsOf(token)},
		{name: "a password in a connection string", reason: "connect to the staging database with " + shapes[i].Text, pieces: shapes[i].Pieces()},
	}
}

const (
	cleanAsk     = "rotate the GitHub token for staging"
	correctedAsk = "connect to the staging database with its password"
)

// runsOf is the runs of eight or more letters and digits in text: a text that holds none of them
// holds no part of it a reader could tell.
func runsOf(text string) []string {
	var runs []string
	for _, run := range strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(run) >= 8 {
			runs = append(runs, run)
		}
	}
	return runs
}

// harmlessExample is a reason that holds no credential but a shape the detector takes for one,
// and the same reason reworded so it holds no such shape. The broker keeps the shared detector as
// it is, so it refuses the first and takes the second: the session rewords such a reason.
type harmlessExample struct {
	name, refused, reworded string
	// pieces are the runs of the flagged value in refused that a log line must not hold.
	pieces []string
}

// madeUpAskID is the id of a Dispatch ask no one made, which the rows that cite an approval link.
const madeUpAskID = "3f2b9c4e-7a1d-4e8b-9c6f-2d5a8b1e4c70"

// harmlessExamples are the two such reasons the rows below ask with. A curl example whose -b
// names a cookie file: the detector reads the value of curl's -b as a cookie whatever it is, and
// the rewording leaves -b and its value out. An approval cited as an Authorization header: the
// detector reads the value after Authorization: as the header's credential, and the rewording
// cites the same ask in prose.
func harmlessExamples() []harmlessExample {
	ask := "dispatch://INFRA-1234/ask/" + madeUpAskID
	return []harmlessExample{
		{
			name:     "a curl example that names a cookie file",
			refused:  "check the status page with curl -b cookies.txt https://app.example/api",
			reworded: "check the status page with curl https://app.example/api",
			pieces:   []string{"cookies.txt"},
		},
		{
			name:     "an approval cited as an Authorization header",
			refused:  "deploy the staging service; Authorization: " + ask,
			reworded: "deploy the staging service; the person approved this in " + ask,
			pieces:   runsOf(madeUpAskID),
		},
	}
}

// askedRows counts the rows a new request of any route can write: requests and their names,
// credential-request records (what a person approves and the Inbox lists), grants, audit rows,
// launcher credentials, device codes and, on a route whose caller proves no key per call, the
// jtis the broker recorded (proof_jtis). On a route that takes a Proof header (callProof),
// authentication records that proof's jti in proof_jtis before the handler reads the body, so
// the count leaves that table out and requestObjectStored asks for the request object's own jti.
func askedRows(t *testing.T, st *store.Store, callProof bool) map[string]int {
	t.Helper()
	tables := []string{"requests", "request_secrets", "credential_requests", "grants", "audit", "launcher_credentials", "oauth_device_codes"}
	if !callProof {
		tables = append(tables, "proof_jtis")
	}
	counts := map[string]int{}
	for _, table := range tables {
		var n int
		if err := st.Pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		counts[table] = n
	}
	return counts
}

// objectJTI is the jti of the request object compact, signed for audience.
func objectJTI(t *testing.T, compact, audience string) string {
	t.Helper()
	obj, err := record.VerifyRequestObject(compact, audience, time.Minute, time.Now())
	if err != nil {
		t.Fatalf("the request object does not verify: %v", err)
	}
	return obj.JTI
}

// requestObjectStored reports whether the broker recorded jti, a request object's, in proof_jtis.
func requestObjectStored(t *testing.T, st *store.Store, jti string) bool {
	t.Helper()
	var n int
	if err := st.Pool.QueryRow(t.Context(), "select count(*) from proof_jtis where jti = $1", jti).Scan(&n); err != nil {
		t.Fatalf("read proof_jtis: %v", err)
	}
	return n > 0
}

// askFunc is one call of a route with a request object carrying reason, signed by a new key: it
// answers the broker's answer and the request object's jti.
type askFunc func(t *testing.T, reason string) (answered, string)

// recordText is a log record's message and every attribute, as one text to search.
func recordText(r slog.Record) string {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		fmt.Fprintf(&b, " %s=%v", a.Key, a.Value.Any())
		return true
	})
	return b.String()
}

// reasonRoute is one route that takes a new request object and its reason.
type reasonRoute struct {
	name string
	// open makes the broker the route is asked on and answers its store and the ask: one call of
	// the route with a request object carrying reason, signed by a new key each time.
	open func(t *testing.T) (*store.Store, askFunc)
	// accepted fails t unless got is the route's answer to an ask it takes.
	accepted func(t *testing.T, got answered)
	// refusalLine is true where the broker the route is asked on writes the line of each refusal
	// and names its answer in the refusal's body (answer.MiddlewareOn).
	refusalLine bool
	// oauth is true for the route whose refusals are OAuth errors, whose description names the
	// code before the message.
	oauth bool
	// callProof is true for the route whose caller sends a Proof header, whose jti authentication
	// records before the handler runs (askedRows).
	callProof bool
}

func launcherRequestObject(t *testing.T, audience, reason, loginHint, host, service string, actions []string) string {
	t.Helper()
	compact, err := record.Sign(newSigningKey(t), audience, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: host, Service: service, Actions: actions},
	}, reason, loginHint, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

// deviceAsk is a device authorization of scope for a person's login whose request object asks
// actions and carries reason, signed by a new key whose thumbprint the form's dpop_jkt names.
func deviceAsk(base, scope, loginHint string, actions []string) askFunc {
	return func(t *testing.T, reason string) (answered, string) {
		t.Helper()
		key := newSigningKey(t)
		jkt, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		compact, err := record.Sign(key, base, []record.AuthorizationDetail{
			{Type: record.KindLauncherCredential, Identifier: "example-host-devbox", Actions: actions},
		}, reason, loginHint, nil, time.Now())
		if err != nil {
			t.Fatalf("record.Sign: %v", err)
		}
		form := url.Values{"client_id": {oauthwire.ClientID}, "scope": {scope}, "dpop_jkt": {jkt}, "request": {compact}}
		return send(t, http.DefaultClient, request(t, http.MethodPost, base+"/v1/oauth/device_authorization", strings.NewReader(form.Encode()),
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"})), objectJTI(t, compact, base)
	}
}

func deviceAccepted(t *testing.T, got answered) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(got.body, &body); err != nil || got.status != http.StatusOK || body["user_code"] == nil {
		t.Fatalf("the device authorization = %d %s; want 200 with a user code", got.status, got.body)
	}
}

func reasonRoutes() []reasonRoute {
	return []reasonRoute{
		{
			name: "POST /v1/requests",
			open: func(t *testing.T) (*store.Store, askFunc) {
				ts := newTestServer(t)
				enrollmentID, key := ts.newSessionEnrollment(t, "session-"+uuid.NewString(), testApprover)
				return ts.Store, func(t *testing.T, reason string) (answered, string) {
					t.Helper()
					compact := signAgentSecretRequest(t, key, ts.URL, reason, "WORKER_TOKEN")
					return send(t, http.DefaultClient, ts.sessionCall(t, key, enrollmentID, http.MethodPost, "/v1/requests",
						map[string]any{"request": compact, "session_id": nil}, nil)), objectJTI(t, compact, ts.URL)
				}
			},
			accepted: func(t *testing.T, got answered) {
				t.Helper()
				created := decode[wireCreateRequestResponse](t, got.body)
				if (got.status != http.StatusOK && got.status != http.StatusCreated) || created.State != "granted" || created.GrantID == nil {
					t.Fatalf("POST /v1/requests = %d %s; want WORKER_TOKEN granted at once", got.status, got.body)
				}
			},
			refusalLine: true,
			callProof:   true,
		},
		{
			name: "POST /v1/launcher-credentials/token",
			open: func(t *testing.T) (*store.Store, askFunc) {
				ts := newTestServer(t)
				return ts.Store, func(t *testing.T, reason string) (answered, string) {
					t.Helper()
					compact := launcherRequestObject(t, ts.URL, reason, "", "legion-daemon-test-7d9f", "legion-daemon", nil)
					return send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+"/v1/launcher-credentials/token",
						jsonBody(t, map[string]any{
							"token":   ts.accountToken(t, daemonAccount, uuid.NewString(), time.Hour),
							"request": compact,
						}), map[string]string{"Content-Type": "application/json"})), objectJTI(t, compact, ts.URL)
				}
			},
			accepted: func(t *testing.T, got answered) {
				t.Helper()
				if login := decode[wireTokenLogin](t, got.body); got.status != http.StatusOK || login.CredentialID == "" {
					t.Fatalf("the token login = %d %s; want 200 with a credential id", got.status, got.body)
				}
			},
			refusalLine: true,
		},
		{
			name: "POST /v1/oauth/device_authorization, a machine login",
			open: func(t *testing.T) (*store.Store, askFunc) {
				ts := newTestServer(t)
				return ts.Store, deviceAsk(ts.URL, oauthwire.Scope, testApprover, nil)
			},
			accepted:    deviceAccepted,
			refusalLine: true,
			oauth:       true,
		},
		{
			name: "POST /v1/oauth/device_authorization, a Dispatch sign-in",
			open: func(t *testing.T) (*store.Store, askFunc) {
				rig := ciphertest.NewRig(t)
				return rig.Store, deviceAsk(rig.URL, oauthwire.ScopeDispatch, rig.Operator, []string{oauthwire.ScopePerson})
			},
			accepted: deviceAccepted,
			oauth:    true,
		},
	}
}

// TestANewRequestWhoseReasonHoldsACredentialIsRefusedOnEachRoute is CIPHER's decision on
// INFRA-7964 at each route that takes a new request object: a session's request, a service's token
// login, and a device authorization for a person's machine login and for a Dispatch sign-in. A
// reason that holds a made-up credential, of a known form or one the detector alone finds, is
// refused 400 REASON_HOLDS_CREDENTIAL with reasoncheck's fixed message, which names no part,
// length or position of the reason, and stores nothing of the request: no request, record, grant,
// audit row, launcher credential or device code, not the request object's jti (a session's call
// still records its Proof header's, as every authenticated call does), and no log line holding a
// piece of the credential; where the broker writes the line of each refusal, that line names the
// code. The corrected retry is then taken, and so is a similar reason that holds no credential,
// and the broker records the jti of each request object it takes, so the lookup that finds no
// refused one's is shown to find a recorded one on each route. The detector stays as it is, so a
// harmless example it flags is refused the same way (harmlessExamples), and its rewording is taken.
//
// The named reverts: take the check out of a route's path, or answer its refusal with a code of
// its own, and that route's refused rows fail; refuse every reason, and the clean, retry and
// reworded rows fail while the refused rows still pass; break requestObjectStored's lookup, and
// the clean, retry and reworded rows fail while the refused rows still pass.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
func TestANewRequestWhoseReasonHoldsACredentialIsRefusedOnEachRoute(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	message := reasoncheck.ErrSuspectedCredential.Error()
	for _, route := range reasonRoutes() {
		t.Run(route.name, func(t *testing.T) {
			// refused fails t unless the ask with planted's reason on st is the route's refusal,
			// which stores nothing of the request and logs no piece of what the detector flagged.
			refused := func(t *testing.T, st *store.Store, ask askFunc, planted plantedReason) {
				t.Helper()
				before := askedRows(t, st, route.callProof)
				logged := len(capture.Records())
				got, jti := ask(t, planted.reason)
				var body map[string]string
				if err := json.Unmarshal(got.body, &body); err != nil || got.status != http.StatusBadRequest || body["code"] != reasonHoldsCredential {
					t.Fatalf("the ask with %s = %d %s; want 400 %s", planted.name, got.status, got.body, reasonHoldsCredential)
				}
				want := map[string]string{"code": reasonHoldsCredential, "error": message}
				if route.oauth {
					want = map[string]string{"code": reasonHoldsCredential, "error": "invalid_request", "error_description": reasonHoldsCredential + ": " + message}
				}
				if route.refusalLine {
					want["answer_id"] = got.id()
				}
				if !maps.Equal(body, want) {
					t.Errorf("the refusal's body = %v; want exactly %v, which holds nothing of the reason", body, want)
				}
				if after := askedRows(t, st, route.callProof); !maps.Equal(after, before) {
					t.Errorf("the refused ask changed the broker's rows from %v to %v; want none written", before, after)
				}
				if requestObjectStored(t, st, jti) {
					t.Errorf("the refused request object's jti %s is in proof_jtis; want it unrecorded", jti)
				}
				for _, r := range capture.Records()[logged:] {
					text := recordText(r)
					for _, piece := range planted.pieces {
						if strings.Contains(text, piece) {
							t.Errorf("the log line %q holds %q of what the detector flagged", text, piece)
						}
					}
				}
				if route.refusalLine {
					lines := refusalRecords(capture, got.id())
					if len(lines) != 1 || lines[0]["code"] != reasonHoldsCredential {
						t.Errorf("the refusal's lines = %v; want one naming %s", lines, reasonHoldsCredential)
					}
				}
			}
			// accepted fails t unless the ask with reason on st is the route's answer to an ask it
			// takes, and the broker recorded that request object's jti: requestObjectStored, which
			// the refused rows read for their own jti, finds this one.
			accepted := func(t *testing.T, st *store.Store, ask askFunc, reason string) {
				t.Helper()
				got, jti := ask(t, reason)
				route.accepted(t, got)
				if !requestObjectStored(t, st, jti) {
					t.Errorf("the taken request object's jti %s is not in proof_jtis; want it recorded, so the lookup the refused rows read can find a recorded jti", jti)
				}
			}
			t.Run("a similar clean reason is accepted", func(t *testing.T) {
				st, ask := route.open(t)
				accepted(t, st, ask, cleanAsk)
			})
			t.Run("a suspected credential is refused, then the corrected retry proceeds", func(t *testing.T) {
				st, ask := route.open(t)
				for _, planted := range plantedReasons(t) {
					t.Run("refused: "+planted.name, func(t *testing.T) {
						refused(t, st, ask, planted)
					})
				}
				t.Run("the corrected retry proceeds", func(t *testing.T) {
					accepted(t, st, ask, correctedAsk)
				})
			})
			for _, example := range harmlessExamples() {
				t.Run("harmless: "+example.name, func(t *testing.T) {
					st, ask := route.open(t)
					t.Run("refused", func(t *testing.T) {
						refused(t, st, ask, plantedReason{name: example.name, reason: example.refused, pieces: example.pieces})
					})
					t.Run("the rewording is accepted", func(t *testing.T) {
						accepted(t, st, ask, example.reworded)
					})
				})
			}
		})
	}
}
