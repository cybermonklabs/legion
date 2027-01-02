package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/reasoncheck"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/credentialform/credentialformtest"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
)

// The reasons the rows below ask with beside the ones that hold a credential: cleanReason is like
// the first of suspectedCredentials without the credential, and correctedReason is the last one's
// correction, which the session sends after the refusal.
const (
	cleanReason     = "rotate the GitHub token for staging"
	correctedReason = "connect to the staging database with its password"
)

// plantedCredential is a reason that holds a made-up credential, and the pieces of the credential
// (credentialstest.Shape.Pieces): a row that holds none of them holds no part of it.
type plantedCredential struct {
	name, reason string
	pieces       []string
}

// suspectedCredentials are the reasons the rows plant a credential in: one of a form credentialform
// names, a classic GitHub token, and one no form names that only the detector finds, a password
// assigned in a connection string.
func suspectedCredentials(t *testing.T) []plantedCredential {
	t.Helper()
	token := credentialformtest.Named(t, "a classic GitHub token").Text
	i := slices.IndexFunc(credentialstest.Shapes(), func(s credentialstest.Shape) bool {
		return s.Name == "a password assigned in a connection string"
	})
	if i < 0 {
		t.Fatal("credentialstest holds no password assigned in a connection string")
	}
	dsn := credentialstest.Shapes()[i]
	var tokenPieces []string
	for _, run := range strings.FieldsFunc(token, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(run) >= 8 {
			tokenPieces = append(tokenPieces, run)
		}
	}
	return []plantedCredential{
		{name: "a classic GitHub token", reason: "rotate the GitHub token " + token + " for staging", pieces: tokenPieces},
		{name: "a password in a connection string", reason: "connect to the staging database with " + dsn.Text, pieces: dsn.Pieces()},
	}
}

// signReasoned signs an agent_secret request object over names with reason, whose grant lasts
// lifetime seconds, or the default where lifetime is nil.
func signReasoned(t *testing.T, m *Machine, key *ecdsa.PrivateKey, reason string, lifetime *int, names ...string) string {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: n, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(key, m.Audience, details, reason, "", lifetime, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

// writtenPastTheCheck writes compact's request as a broker from before the reason check stored
// it: the object verified as Create verifies it, then Create past its rules for a new object
// (createChecked), so its rows are those Create writes and its reason is never checked.
func writtenPastTheCheck(t *testing.T, m *Machine, enrollmentID, compact string) Request {
	t.Helper()
	obj, err := record.VerifyRequestObject(compact, m.Audience, m.Skew, time.Now())
	if err != nil {
		t.Fatalf("VerifyRequestObject: %v", err)
	}
	names := make([]string, len(obj.Details))
	for i, d := range obj.Details {
		names[i] = d.Identifier
	}
	enr, err := m.enrollment(t.Context(), enrollmentID)
	if err != nil {
		t.Fatalf("read the enrollment: %v", err)
	}
	req, err := m.createChecked(t.Context(), m.principalOf(enr), enr, "", obj, names, nil, "")
	if err != nil {
		t.Fatalf("createChecked(%v): %v", names, err)
	}
	return req
}

// brokerRows counts the rows an ask can write: requests and their names, credential-request
// records (what a person approves and the Inbox lists), grants, audit rows and the jtis of the
// request objects the broker took.
func brokerRows(t *testing.T, m *Machine) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, table := range []string{"requests", "request_secrets", "credential_requests", "grants", "audit", "proof_jtis"} {
		var n int
		if err := m.Store.Pool.QueryRow(context.Background(), "select count(*) from "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		counts[table] = n
	}
	return counts
}

// rowsHolding counts the requests and audit rows whose reason or detail holds one of pieces.
func rowsHolding(t *testing.T, m *Machine, pieces []string) int {
	t.Helper()
	var n int
	if err := m.Store.Pool.QueryRow(context.Background(), `select
		(select count(*) from requests r, unnest($1::text[]) p where strpos(r.reason, p) > 0) +
		(select count(*) from audit a, unnest($1::text[]) p where strpos(a.detail::text, p) > 0)`, pieces).Scan(&n); err != nil {
		t.Fatalf("read the rows that hold the credential: %v", err)
	}
	return n
}

// reasonFixture is a machine a path asks on, its session and key, and grant, the live grant of
// that session a reuse hands back or a successor replaces ("" where the path needs none).
type reasonFixture struct {
	m     *Machine
	enr   string
	key   *ecdsa.PrivateKey
	grant string
}

// reasonPath is one way a session makes a request.
type reasonPath struct {
	name string
	// fixture makes the machine the path asks on and what the path needs before it is asked,
	// written past the check (writtenPastTheCheck), so no ask of the rows writes it.
	fixture func(t *testing.T) reasonFixture
	// ask asks on the path with reason.
	ask func(t *testing.T, f reasonFixture, reason string) (Request, error)
	// accepted fails t unless req is the path's answer to an ask it takes.
	accepted func(t *testing.T, f reasonFixture, req Request)
}

// liveGrant is newFixture with a live grant of AUTO_TOKEN that lasts lifetime (the default where
// nil), written past the check, created a minute ago so a successor of it ends later.
func liveGrant(t *testing.T, lifetime *int) reasonFixture {
	t.Helper()
	m, enr, key, _ := newFixture(t)
	live := writtenPastTheCheck(t, m, enr, signReasoned(t, m, key, "read the ledger", lifetime, "AUTO_TOKEN"))
	if live.GrantID == nil {
		t.Fatalf("the live grant written past the check = %+v; want a grant", live)
	}
	age(t, m, *live.GrantID, time.Minute)
	return reasonFixture{m: m, enr: enr, key: key, grant: *live.GrantID}
}

func plainFixture(t *testing.T) reasonFixture {
	t.Helper()
	m, enr, key, _ := newFixture(t)
	return reasonFixture{m: m, enr: enr, key: key}
}

func granted(t *testing.T, _ reasonFixture, req Request) {
	t.Helper()
	if req.State != "granted" || req.GrantID == nil {
		t.Fatalf("the ask = %+v; want granted at once", req)
	}
}

// reasonPaths are every way a session makes a request (POST /v1/requests and its body's
// fresh_grant, replaces and github_app fields), each through Machine's own method.
func reasonPaths() []reasonPath {
	return []reasonPath{
		{
			name:    "Create, a name a person approves",
			fixture: plainFixture,
			ask: func(t *testing.T, f reasonFixture, reason string) (Request, error) {
				return f.m.Create(t.Context(), fixturePrincipal(t, f.m, f.enr), signReasoned(t, f.m, f.key, reason, nil, "DEEL_API_KEY"), "")
			},
			accepted: func(t *testing.T, f reasonFixture, req Request) {
				t.Helper()
				if req.State != "pending" || req.RecordID == nil || req.Coalesced {
					t.Fatalf("the ask = %+v; want a pending request of its own", req)
				}
				if listed := pendingRecords(t, f.m, fixtureOperator); !slices.Contains(listed, *req.RecordID) {
					t.Fatalf("PendingForApprover(%s) = %v; want the request's record %s", fixtureOperator, listed, *req.RecordID)
				}
			},
		},
		{
			name:    "Create, a name the policy grants at once",
			fixture: plainFixture,
			ask: func(t *testing.T, f reasonFixture, reason string) (Request, error) {
				return f.m.Create(t.Context(), fixturePrincipal(t, f.m, f.enr), signReasoned(t, f.m, f.key, reason, nil, "AUTO_TOKEN"), "")
			},
			accepted: granted,
		},
		{
			name:    "CreateFresh, a fresh grant",
			fixture: plainFixture,
			ask: func(t *testing.T, f reasonFixture, reason string) (Request, error) {
				return f.m.CreateFresh(t.Context(), fixturePrincipal(t, f.m, f.enr), signReasoned(t, f.m, f.key, reason, nil, "AUTO_TOKEN"), "")
			},
			accepted: func(t *testing.T, f reasonFixture, req Request) {
				t.Helper()
				granted(t, f, req)
				if !req.FreshGrant {
					t.Fatalf("the ask = %+v; want a fresh grant", req)
				}
			},
		},
		{
			name:    "Create, a live grant answers it",
			fixture: func(t *testing.T) reasonFixture { return liveGrant(t, nil) },
			ask: func(t *testing.T, f reasonFixture, reason string) (Request, error) {
				return f.m.Create(t.Context(), fixturePrincipal(t, f.m, f.enr), signReasoned(t, f.m, f.key, reason, nil, "AUTO_TOKEN"), "")
			},
			accepted: func(t *testing.T, f reasonFixture, req Request) {
				t.Helper()
				if req.GrantID == nil || *req.GrantID != f.grant {
					t.Fatalf("the ask = %+v; want the live grant %s back", req, f.grant)
				}
			},
		},
		{
			name:    "CreateReplacing, a successor request",
			fixture: func(t *testing.T) reasonFixture { return liveGrant(t, new(oneHour)) },
			ask: func(t *testing.T, f reasonFixture, reason string) (Request, error) {
				return f.m.CreateReplacing(t.Context(), fixturePrincipal(t, f.m, f.enr), signReasoned(t, f.m, f.key, reason, new(oneHour), "AUTO_TOKEN"), "", f.grant)
			},
			accepted: func(t *testing.T, f reasonFixture, req Request) {
				t.Helper()
				granted(t, f, req)
				if *req.GrantID == f.grant {
					t.Fatalf("the successor = %+v; want a grant other than the one it replaces, %s", req, f.grant)
				}
			},
		},
		{
			name: "CreateNarrowed, a github_app field",
			fixture: func(t *testing.T) reasonFixture {
				t.Helper()
				m, enr, key := targetFixture(t, policy.TierAgent, "")
				m.GitHubAppFieldSecrets = []string{"APP_KEY"}
				return reasonFixture{m: m, enr: enr, key: key}
			},
			ask: func(t *testing.T, f reasonFixture, reason string) (Request, error) {
				return f.m.CreateNarrowed(t.Context(), fixturePrincipal(t, f.m, f.enr), signReasoned(t, f.m, f.key, reason, new(oneDay), "APP_KEY"), "",
					GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, "")
			},
			accepted: granted,
		},
	}
}

// TestARequestWhoseReasonHoldsACredentialIsRefusedAndWritesNothing is CIPHER's decision on
// INFRA-7964, for each way a session makes a request. A reason that holds a made-up credential,
// of a known form or one only the detector finds, is refused with reasoncheck's fixed message,
// which holds no part of the reason, and the refusal writes nothing: no request, no record a person
// approves or the Inbox lists, no grant, no audit row, no jti, no row holding any piece of the
// credential, and no log line; a reuse hands back no live grant. The session's corrected retry then
// takes the path's normal course, and a similar reason that holds no credential is taken as well.
//
// The named reverts: take the check out of Create, or run it after the first write, and the rows
// that plant a credential fail; refuse every reason, and the clean and retry rows fail while the
// rows that plant a credential still pass.
func TestARequestWhoseReasonHoldsACredentialIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	for _, path := range reasonPaths() {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			t.Run("a similar clean reason is accepted", func(t *testing.T) {
				t.Parallel()
				f := path.fixture(t)
				req, err := path.ask(t, f, cleanReason)
				if err != nil {
					t.Fatalf("the ask with %q = %+v, %v; want it taken", cleanReason, req, err)
				}
				path.accepted(t, f, req)
			})
			t.Run("a suspected credential is refused, then the corrected retry proceeds", func(t *testing.T) {
				t.Parallel()
				f := path.fixture(t)
				for _, credential := range suspectedCredentials(t) {
					t.Run("refused: "+credential.name, func(t *testing.T) {
						before := brokerRows(t, f.m)
						capture := captureRecords(f.m)
						req, err := path.ask(t, f, credential.reason)
						if !errors.Is(err, reasoncheck.ErrSuspectedCredential) || err.Error() != reasoncheck.ErrSuspectedCredential.Error() {
							t.Fatalf("the ask with %s = %+v, %v; want exactly %q", credential.name, req, err, reasoncheck.ErrSuspectedCredential)
						}
						if req.ID != "" || req.GrantID != nil || req.RecordID != nil {
							t.Errorf("the refused ask answered %+v; want no request, grant or record", req)
						}
						if after := brokerRows(t, f.m); !maps.Equal(after, before) {
							t.Errorf("the refused ask changed the broker's rows from %v to %v; want none written", before, after)
						}
						if n := rowsHolding(t, f.m, credential.pieces); n != 0 {
							t.Errorf("%d requests or audit rows hold a piece of the credential; want none", n)
						}
						if records := capture.Records(); len(records) != 0 {
							t.Errorf("the refused ask logged %d lines, the first %q; want none", len(records), records[0].Message)
						}
					})
				}
				t.Run("the corrected retry proceeds", func(t *testing.T) {
					req, err := path.ask(t, f, correctedReason)
					if err != nil {
						t.Fatalf("the retry with %q = %+v, %v; want it taken", correctedReason, req, err)
					}
					path.accepted(t, f, req)
				})
			})
		})
	}
}

// TestARequestStoredBeforeTheReasonCheckKeepsItsRows: the check is for a new request alone. A
// pending request a broker from before the check stored with a reason that holds a credential
// keeps its request row, its record and its request.created audit row as they are when a new
// request with that reason is refused, its record reads its reason as stored, and its approver
// decides it as before.
func TestARequestStoredBeforeTheReasonCheckKeepsItsRows(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	credential := suspectedCredentials(t)[0]
	stored := writtenPastTheCheck(t, m, enr, signReasoned(t, m, key, credential.reason, nil, "DEEL_API_KEY"))
	if stored.State != "pending" || stored.RecordID == nil {
		t.Fatalf("the request written past the check = %+v; want pending with a record", stored)
	}
	rows := func() string {
		t.Helper()
		var got string
		if err := m.Store.Pool.QueryRow(t.Context(), `select r.reason || r.state || c.body || a.detail::text
			from requests r join credential_requests c on c.id = $2 join audit a on a.request_id = r.id and a.kind = 'request.created'
			where r.id = $1`, stored.ID, *stored.RecordID).Scan(&got); err != nil {
			t.Fatalf("read the stored request's rows: %v", err)
		}
		return got
	}
	before := rows()

	if _, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signReasoned(t, m, key, credential.reason, nil, "DEEL_API_KEY"), ""); !errors.Is(err, reasoncheck.ErrSuspectedCredential) {
		t.Fatalf("a new request with the stored request's reason = %v; want ErrSuspectedCredential", err)
	}
	if after := rows(); after != before {
		t.Errorf("the stored request's rows changed from %q to %q; want them unchanged", before, after)
	}
	detail, err := m.ReadRecord(t.Context(), *stored.RecordID)
	if err != nil || detail.Reason != credential.reason {
		t.Errorf("ReadRecord(%s) = reason %q, %v; want the reason as stored", *stored.RecordID, detail.Reason, err)
	}
	decided, err := m.ApplyDecision(t.Context(), *stored.RecordID, true, approver)
	if err != nil || decided.GrantID == "" {
		t.Fatalf("approve the stored request = %+v, %v; want its grant", decided, err)
	}
}
