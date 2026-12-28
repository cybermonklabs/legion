package requests

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fixtureOperator is the person whose machine the fixture's session runs on.
const testAudience = "broker"

const (
	// fixtureOperator is the person whose machine the fixture's session runs on.
	fixtureOperator = "sami@example.com"
	// otherPerson owns ALICE_KEY.
	otherPerson = "alice@example.com"
	// fixtureService is the one registered service, which owns SERVICE_KEY, and fixtureSubject the
	// service account its pods run as.
	fixtureService = "example-service"
	fixtureSubject = "system:serviceaccount:example:example-sa"
)

// fixturePrincipal resolves fixture enrollment data at the authentication boundary of a direct
// machine call. It reads even an ended enrollment so the machine's live checks remain exercised.
func fixturePrincipal(t testing.TB, m *Machine, enrollmentID string) SessionPrincipal {
	t.Helper()
	var e enrollmentRow
	if err := m.Store.Pool.QueryRow(context.Background(), `select e.id, e.kind, e.operator, c.service, e.subject, coalesce(e.session_id,''), e.projects, e.issuer
		from enrollments e left join launcher_credentials c on c.id = e.launcher_credential_id where e.id=$1`, enrollmentID).
		Scan(&e.ID, &e.Kind, &e.Operator, &e.Service, &e.Subject, &e.SessionID, &e.Projects, &e.Issuer); err != nil {
		t.Fatalf("read fixture principal: %v", err)
	}
	return m.principalOf(m.live(), e)
}

// fixtureSecrets are the fixture's namespace secrets: DEEL_API_KEY, the operator's and human-tier,
// needs the operator's approval whoever asks; ALICE_KEY, another person's agent-tier secret, needs
// alice's approval for the operator's session; AUTO_TOKEN, the operator's agent-tier secret, is
// automatic for the operator's session; SHARED_KEY, shared and human-tier, needs anyone's approval;
// SERVICE_KEY, the registered service's, goes at once to the pods its launcher enrolled running as
// fixtureSubject (newServiceEnrollment) and is denied to every other session.
func fixtureSecrets() []memory.Secret {
	return []memory.Secret{
		policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1"),
		policytest.Secret("ALICE_KEY", otherPerson, policy.TierAgent, "alice-v1"),
		policytest.Secret("AUTO_TOKEN", fixtureOperator, policy.TierAgent, "auto-v1"),
		policytest.Secret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, "shared-v1"),
		policytest.Secret("SERVICE_KEY", fixtureService, policy.TierAgent, "service-v1"),
	}
}

// fixtureStore is the memory.Store m's policy and values come from.
func fixtureStore(m *Machine) *memory.Store {
	return m.Secrets.(*memory.Store)
}

// retag puts changed into the fixture's store, replacing each secret of the same name, and reloads
// the policy, as the broker's next refresh does after someone edits a secret in Secrets Manager.
func retag(t *testing.T, m *Machine, changed ...memory.Secret) {
	t.Helper()
	for _, s := range changed {
		fixtureStore(m).Put(s)
	}
	if err := m.Policy.Refresh(context.Background()); err != nil {
		t.Fatalf("policy refresh: %v", err)
	}
}

// configure moves m to the next profile generation: file over the secrets m's store holds, under
// the configuration m's policy has with change made to it. A setting a broker reads off the
// captured set changes with a generation and in no other way. It answers the generation's loader,
// for a test that puts another replica on it (behind).
func configure(t *testing.T, m *Machine, file string, change func(*policy.Configuration)) policy.Loader {
	t.Helper()
	loader := policytest.Loader(fixtureStore(m))
	loader.Configuration = *m.Policy.Get().Configuration()
	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, file), loader.Configuration.RegisteredServices...)
	change(&loader.Configuration)
	rebind(t, m, loader)
	return loader
}

// allowField is configure of file with names as BROKER_GITHUB_APP_FIELD_SECRETS.
func allowField(t *testing.T, m *Machine, file string, names ...string) policy.Loader {
	t.Helper()
	return configure(t, m, file, func(c *policy.Configuration) { c.GitHubAppFieldSecrets = names })
}

// replayer builds a Machine.Replay backed directly by the proof_jtis table, mirroring
// enroll.Service.Replay (which this fixture cannot use — see newEnrollment).
func replayer(st *store.Store) func(context.Context, string, time.Time) (bool, error) {
	return func(ctx context.Context, jti string, expires time.Time) (bool, error) {
		_, err := st.Pool.Exec(ctx, `insert into proof_jtis (jti, expires_at) values ($1,$2)`, jti, expires)
		if store.IsUniqueViolation(err) {
			return false, nil
		}
		return err == nil, err
	}
}

// newEnrollment inserts a live enrollment directly, rather than through enroll.Service.Create:
// that service still writes the enrollments.approver_kind/approver_issue columns migration 0005
// already dropped, so it cannot be used to build fixtures on this schema yet. Its launcher
// credential is a person's (operator) or no one's, and names no service. Returns the enrollment id
// and the requester's own signing key, whose RFC 7638 thumbprint the row carries (and Create
// checks a request object's iss against).
func newEnrollment(t testing.TB, st *store.Store, kind, runtimeID string, operator, subject *string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	return insertEnrollment(t, st, kind, runtimeID, operator, nil, subject)
}

// newServiceEnrollment is newEnrollment for a pod a service's launcher enrolled, running as the
// service account subject: its launcher credential names service and no operator, the shape the
// Legion daemon's machine login mints.
func newServiceEnrollment(t *testing.T, st *store.Store, service, subject, runtimeID string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	return insertEnrollment(t, st, "pod", runtimeID, nil, &service, &subject)
}

// insertEnrollment inserts a launcher credential naming operator and service, and a live
// enrollment under it.
func insertEnrollment(t testing.TB, st *store.Store, kind, runtimeID string, operator, service, subject *string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate enrollment key: %v", err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	credentialID := uuid.New()
	id := uuid.NewString()
	if _, err := st.Pool.Exec(ctx, `with launcher as (
		insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,$3,'devbox-test',$4,'{}'::jsonb, now() + interval '30 days')
		returning id
	)
	insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, launcher_credential_id, lease_expires_at)
	select $5,$6,$7,$2,$8,$9,id, now() + interval '1 hour' from launcher`,
		credentialID, operator, service, uuid.NewString(), id, kind, runtimeID, thumbprint, subject); err != nil {
		t.Fatalf("insert enrollment and launcher credential: %v", err)
	}
	return id, key
}

// newFixture opens a store on a fresh schema, loads the policy of fixtureSecrets with
// fixtureService registered, its pods running as fixtureSubject, and enrolls one live box session
// the operator runs. Returns the Machine, that enrollment's id, its own signing key (for
// record.Sign), and the login DEEL_API_KEY's records name as approver (its owner, the operator).
func newFixture(t testing.TB) (m *Machine, enrollmentID string, requesterKey *ecdsa.PrivateKey, approver string) {
	t.Helper()
	return newAppFixture(t)
}

// newAppFixture is newFixture whose deployment serves each of apps, a github-app secret the test
// stores, through a profile of its own name (policytest.AppProfile), as the broker serves every
// uppercase App it releases: one no profile names is refused (policy.ReasonGitHubAppByName). With
// no apps the deployment has no profiles file.
func newAppFixture(t testing.TB, apps ...string) (m *Machine, enrollmentID string, requesterKey *ecdsa.PrivateKey, approver string) {
	t.Helper()
	st := storetest.Open(t)
	local := memory.New(fixtureSecrets()...)
	enrollmentID, requesterKey = newEnrollment(t, st, "session", "box-a-"+t.Name(), new(fixtureOperator), nil)

	m = &Machine{
		Store:             st,
		Persons:           &enroll.Service{},
		Policy:            appCurrent(t, local, st, apps...),
		Secrets:           local,
		PendingTTL:        12 * time.Hour,
		Audience:          testAudience,
		Skew:              time.Minute,
		Replay:            replayer(st),
		ServicesByAccount: map[string]string{fixtureSubject: fixtureService},
		Subjects:          identities(t),
	}
	m.Chain = NewChainVerifier(st, testAudience, time.Minute, m.Policy)
	return m, enrollmentID, requesterKey, fixtureOperator
}

// appCurrent is the live policy of local with fixtureService registered and, for each of apps, a
// profile of that github-app secret's own name; with none, a deployment with no profiles file.
func appCurrent(t testing.TB, local *memory.Store, st *store.Store, apps ...string) *policy.Current {
	t.Helper()
	if len(apps) == 0 {
		return policytest.BoundCurrent(t, local, st, fixtureService)
	}
	profiles := make([]string, len(apps))
	for i, app := range apps {
		profiles[i] = policytest.AppProfile(app)
	}
	return policytest.BoundProfiled(t, local, st, policytest.ProfilesFile(profiles...), fixtureService)
}

// signRequest signs an agent_secret request object over names, ready for Machine.Create.
func signRequest(t testing.TB, m *Machine, key *ecdsa.PrivateKey, reason string, names ...string) string {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: "agent_secret", Identifier: n, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(key, m.Audience, details, reason, "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

// If this test fails because it is brittle, delete it.
func TestCreatePendingWritesTheRecordAndApproveMintsTheGrant(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	compact, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{{Type: "agent_secret", Identifier: "DEEL_API_KEY", Actions: []string{"inject"}}}, "why", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), compact, "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("%+v %v", req, err)
	}
	var body string
	if err := m.Store.Pool.QueryRow(ctx, `select body from credential_requests where id=$1`, *req.RecordID).Scan(&body); err != nil {
		t.Fatalf("read record body: %v", err)
	}
	parsed, err := record.ParseBody(body)
	if err != nil || parsed.Approver != fixtureOperator || parsed.ID() != *req.RecordID {
		t.Fatalf("record body %q: %+v %v", body, parsed, err)
	}
	dec, err := m.ApplyDecision(ctx, *req.RecordID, true, approver)
	if err != nil || dec.GrantID == "" {
		t.Fatal(err)
	}
	if _, err := m.ApplyDecision(ctx, *req.RecordID, false, approver); !errors.Is(err, ErrTerminal) {
		t.Fatalf("late deny: %v", err)
	}
}

// TestOnlyTheRecordsApproverDecides pins the decision rule: any login but the record's approver
// is refused on both approve and deny with record.ErrNotApprover and leaves the request pending,
// the approver decides whatever casing Dispatch sends, and the approved event records the
// canonical deciding login the chain later re-checks.
func TestOnlyTheRecordsApproverDecides(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "why", "DEEL_API_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("%+v %v", req, err)
	}
	for _, approve := range []bool{true, false} {
		if _, err := m.ApplyDecision(ctx, *req.RecordID, approve, "mallory"); !errors.Is(err, record.ErrNotApprover) {
			t.Fatalf("ApplyDecision(approve=%v, mallory) = %v, want record.ErrNotApprover", approve, err)
		}
	}
	if got, err := m.Get(ctx, req.ID); err != nil || got.State != "pending" {
		t.Fatalf("Get after refused decisions = %+v, %v, want still pending", got, err)
	}

	dec, err := m.ApplyDecision(ctx, *req.RecordID, true, " Sami@Example.com ")
	if err != nil || dec.State != "granted" {
		t.Fatalf("ApplyDecision(the approver in another casing) = %+v, %v, want granted", dec, err)
	}
	var login string
	if err := m.Store.Pool.QueryRow(ctx, `select login from credential_request_events where record_id=$1 and event='approved'`, *req.RecordID).Scan(&login); err != nil {
		t.Fatalf("read approved event: %v", err)
	}
	if login != approver {
		t.Fatalf("approved event login = %q, want %q", login, approver)
	}
}

func TestValuesRefusesAGrantWhoseRowWasForged(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "why", "DEEL_API_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("%+v %v", req, err)
	}
	grantID := uuid.NewString()
	if _, err := m.Store.Pool.Exec(ctx, `insert into grants (id, request_id, enrollment_id, approver, expires_at) values ($1,$2,$3,'sami@example.com', now() + interval '1 hour')`,
		grantID, req.ID, enr); err != nil {
		t.Fatalf("insert forged grant: %v", err)
	}
	if _, err := m.Values(ctx, grantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantChainInvalid) {
		t.Fatalf("Values(forged grant) = %v, want ErrGrantChainInvalid", err)
	}
}

// TestValuesRefusesAChainTheBrokerDidNotWrite pins what "every release re-verifies the whole
// chain" means for a chain that holds no approval signature: a grant releases only while its
// record is an agent_secret record, reproduces its own content-addressed id, embeds a request
// object its requester really signed, and carries exactly one terminal decision, an approval by
// the record's approver. Each subtest writes the kind of row only a writer other than the broker
// could — past the append-only trigger and the one-decision unique index where it must — and the
// grant that released before the write releases nothing after it. Nor does reuse hand it back: a
// new request for the same name opens a fresh pending request rather than returning the grant
// whose chain no longer verifies.
func TestValuesRefusesAChainTheBrokerDidNotWrite(t *testing.T) {
	t.Parallel()
	for name, tamper := range map[string]func(t testing.TB, st *store.Store, recordID string){
		"a tampered body": storetest.Exec(
			`alter table credential_requests disable trigger credential_requests_no_update`,
			`update credential_requests set body = replace(body, 'lifetime_seconds: -', 'lifetime_seconds: 43200')
				where id=$1 and body like '%lifetime_seconds: -%'`,
		),
		"an approval by another login": storetest.Exec(
			`update credential_request_events set login='mallory' where record_id=$1 and event='approved'`,
		),
		"a second terminal event": storetest.Exec(
			`drop index credential_request_decision`,
			`insert into credential_request_events (record_id, event, login, actor) values ($1, 'denied', 'sami@example.com', 'human:sami@example.com')`,
		),
		"a request object whose signature was altered": func(t testing.TB, st *store.Store, recordID string) {
			forged := storetest.ForgeRequestSignature(t, st, recordID)
			tag, err := st.Pool.Exec(context.Background(), `update requests set record_id=$2 where record_id=$1`, recordID, forged)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("point the request at the forged record: %d rows, %v", tag.RowsAffected(), err)
			}
		},
		"a record of the other kind": func(t testing.TB, st *store.Store, recordID string) {
			copyID := storetest.CopyAsOtherKind(t, st, recordID)
			tag, err := st.Pool.Exec(context.Background(), `update requests set record_id=$2 where record_id=$1`, recordID, copyID)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("point the request at the other kind's record: %d rows, %v", tag.RowsAffected(), err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, enr, key, approver := newFixture(t)
			sessionDefaultFixture(t, m)
			ctx := context.Background()
			req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "why", "DEEL_API_KEY"), "")
			if err != nil || req.RecordID == nil {
				t.Fatalf("%+v %v", req, err)
			}
			dec, err := m.ApplyDecision(ctx, *req.RecordID, true, approver)
			if err != nil || dec.GrantID == "" {
				t.Fatalf("ApplyDecision: %+v %v", dec, err)
			}
			if _, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil {
				t.Fatalf("Values before the write: %v", err)
			}

			tamper(t, m.Store, *req.RecordID)

			if _, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantChainInvalid) {
				t.Fatalf("Values after %s = %v, want ErrGrantChainInvalid", name, err)
			}
			again, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "why, again", "DEEL_API_KEY"), "")
			if err != nil {
				t.Fatalf("Create after %s: %v", name, err)
			}
			if again.ID == req.ID || again.State != "pending" || again.GrantID != nil {
				t.Fatalf("Create after %s = %+v, want a fresh pending request, not request %s's grant %s", name, again, req.ID, dec.GrantID)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateRefusesLoginHintAndForeignThumbprint(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()

	withHint, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{{Type: "agent_secret", Identifier: "DEEL_API_KEY", Actions: []string{"inject"}}}, "why", fixtureOperator, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign(login_hint): %v", err)
	}
	if _, err := m.Create(ctx, fixturePrincipal(t, m, enr), withHint, ""); !errors.Is(err, record.ErrRequestInvalid) {
		t.Fatalf("Create(login_hint) = %v, want ErrRequestInvalid", err)
	}

	foreignKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate foreign key: %v", err)
	}
	foreign := signRequest(t, m, foreignKey, "why", "DEEL_API_KEY")
	if _, err := m.Create(ctx, fixturePrincipal(t, m, enr), foreign, ""); !errors.Is(err, record.ErrRequestInvalid) {
		t.Fatalf("Create(foreign thumbprint) = %v, want ErrRequestInvalid", err)
	}
}

// TestCreateRefusesAnInvalidSessionID pins the bound on the request's own session_id override: an
// unsigned claim any enrolled process may send, capped and shape-checked before it is ever stored.
// If this test fails because it is brittle, delete it.
func TestCreateRefusesAnInvalidSessionID(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	for name, sessionID := range map[string]string{
		"too long":               strings.Repeat("a", maxSessionIDLength+1),
		"whitespace":             "sess with space",
		"control character":      "sess\twith\ttab",
		"right-to-left override": "sess\u202ewith-override",
		"zero-width space":       "sess\u200bwith-zwsp",
		"wildcard":               "sess-*",
		"person-pod prefix":      "pod/sess",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), sessionID); !errors.Is(err, ErrSessionIDInvalid) {
				t.Fatalf("Create(session_id=%q) = %v, want ErrSessionIDInvalid", sessionID, err)
			}
		})
	}
	if _, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), strings.Repeat("a", maxSessionIDLength)); err != nil {
		t.Fatalf("Create(session_id at the exact limit) = %v, want no error", err)
	}
}

// A cancel and a revoke must match IDs stored under the old rule, even if a new request could
// not write them. The earlier rule allowed wildcard and format characters, the pod/ prefix,
// and printable IDs longer than 200 bytes where the rune count stayed within the cap.
// A different caller's session must still be refused.
func TestACancelAndARevokeStillMatchALegacySavedSessionID(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	saveAs := func(t *testing.T, requestID, sessionID string) {
		t.Helper()
		if _, err := m.Store.Pool.Exec(ctx, `update requests set session_id = $1 where id = $2`, sessionID, requestID); err != nil {
			t.Fatal(err)
		}
	}
	other := "another-session"
	for _, legacy := range []string{"legacy*", "pod/legacy", strings.Repeat("é", 110), "legacy\u200b"} {
		t.Run(legacy, func(t *testing.T) {
			pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
			if err != nil || pending.State != "pending" {
				t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want pending", pending, err)
			}
			saveAs(t, pending.ID, legacy)
			if err := m.Cancel(ctx, pending.ID, enr, &other); !errors.Is(err, ErrNotYours) {
				t.Fatalf("Cancel naming %q of a request saved as %q = %v, want ErrNotYours", other, legacy, err)
			}
			if err := m.Cancel(ctx, pending.ID, enr, &legacy); err != nil {
				t.Fatalf("Cancel naming the saved %q = %v, want it cancelled", legacy, err)
			}
			granted, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "read the ledger", "AUTO_TOKEN"), "")
			if err != nil || granted.GrantID == nil {
				t.Fatalf("Create(AUTO_TOKEN) = %+v, %v; want granted", granted, err)
			}
			saveAs(t, granted.ID, legacy)
			if err := m.RevokeGrant(ctx, *granted.GrantID, enr, &other); !errors.Is(err, ErrNotYours) {
				t.Fatalf("RevokeGrant naming %q of a grant saved as %q = %v, want ErrNotYours", other, legacy, err)
			}
			if err := m.RevokeGrant(ctx, *granted.GrantID, enr, &legacy); err != nil {
				t.Fatalf("RevokeGrant naming the saved %q = %v, want it revoked", legacy, err)
			}
		})
	}
}

func TestAutomaticAndDeniedEvaluationsWriteNoRecordRow(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()

	auto, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
	if err != nil || auto.State != "granted" || auto.RecordID != nil || auto.GrantID == nil {
		t.Fatalf("Create(automatic) = %+v, %v, want granted with a grant and no record", auto, err)
	}
	denied, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "SERVICE_KEY"), "")
	if err != nil || denied.State != "denied" || denied.RecordID != nil {
		t.Fatalf("Create(denied) = %+v, %v, want denied with no record", denied, err)
	}
	var count int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from credential_requests`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("credential_requests rows = %d, %v, want 0", count, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestDenyOpensNoRecord(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY", "SERVICE_KEY"), "")
	if err != nil || req.State != "denied" || req.RecordID != nil {
		t.Fatalf("Create = %+v, %v, want denied with no record (any denied name refuses the whole request)", req, err)
	}
}

// TestAServicesSecretGoesToItsOwnPodsAlone pins who a registered service's secret reaches: a pod
// enrolled under the service's launcher credential and running as the service account the service
// is registered with gets SERVICE_KEY at once, with a grant and no record, and its value is
// released; once another secret's tags move the policy, the grant still releases it and the same
// request reuses it, since the session is still the service's. A machine login's service name is
// the machine's own claim, which anyone signed in to Dispatch may approve, so the service account is what
// proves the service: a pod under the service's login running as another account, a pod running
// as the service's account under a login for a service the broker does not register, the
// operator's own machine session, and a pod no service's launcher enrolled are each denied it with no
// record. Nobody approved the service pod's grant and its session acts for no person, so it
// belongs to no person and is on nobody's grant list.
func TestAServicesSecretGoesToItsOwnPodsAlone(t *testing.T) {
	t.Parallel()
	m, _, _, operator := newFixture(t)
	ctx := context.Background()
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())

	granted, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequest(t, m, podKey, "need it", "SERVICE_KEY"), "")
	if err != nil || granted.State != "granted" || granted.GrantID == nil || granted.RecordID != nil {
		t.Fatalf("Create(the service's pod) = %+v, %v; want granted at once, with a grant and no record", granted, err)
	}
	if release, err := m.Values(ctx, *granted.GrantID, pod, ReleaseCall{}); err != nil || release.Values["SERVICE_KEY"] != "service-v1" {
		t.Fatalf("Values(the service's pod) = %v, %v; want SERVICE_KEY released", release.Values, err)
	}
	retag(t, m, policytest.Secret("SHARED_TOKEN", policy.OwnerShared, policy.TierAgent, "shared-token-v1"))
	if release, err := m.Values(ctx, *granted.GrantID, pod, ReleaseCall{}); err != nil || release.Values["SERVICE_KEY"] != "service-v1" {
		t.Fatalf("Values(the service's pod) after the policy moved = %v, %v; want SERVICE_KEY still released", release.Values, err)
	}
	if again, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequest(t, m, podKey, "need it again", "SERVICE_KEY"), ""); err != nil || again.ID != granted.ID {
		t.Fatalf("Create(the service's pod) again after the policy moved = %+v, %v; want request %s reused", again, err, granted.ID)
	}

	impostor, impostorKey := newServiceEnrollment(t, m.Store, fixtureService, "system:serviceaccount:example:other-sa", "impostor-pod-"+t.Name())
	unlisted, unlistedKey := newServiceEnrollment(t, m.Store, "unlisted-service", fixtureSubject, "unlisted-pod-"+t.Name())
	host, hostKey := newEnrollment(t, m.Store, "session", "host-"+t.Name(), new(operator), nil)
	plainPod, plainPodKey := newEnrollment(t, m.Store, "pod", "plain-pod-"+t.Name(), nil, new(fixtureSubject))
	for who, r := range map[string]struct {
		enrollment string
		key        *ecdsa.PrivateKey
	}{
		"a pod under the service's login running as another account":       {impostor, impostorKey},
		"a pod running as the service's account under an unlisted service": {unlisted, unlistedKey},
		"the operator's machine session":                                   {host, hostKey},
		"a pod no service's launcher enrolled":                             {plainPod, plainPodKey},
	} {
		denied, err := m.Create(ctx, fixturePrincipal(t, m, r.enrollment), signRequest(t, m, r.key, "need it", "SERVICE_KEY"), "")
		if err != nil || denied.State != "denied" || denied.GrantID != nil || denied.RecordID != nil {
			t.Errorf("Create(%s) = %+v, %v; want denied with no grant and no record", who, denied, err)
		}
	}

	var records int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from credential_requests`).Scan(&records); err != nil || records != 0 {
		t.Fatalf("credential_requests rows = %d, %v; want none", records, err)
	}
	for _, person := range []string{operator, otherPerson} {
		grants, err := m.GrantsForApprover(ctx, person)
		if err != nil || len(grants) != 0 {
			t.Errorf("GrantsForApprover(%s) = %+v, %v; want no grant, including the service pod's automatic grant %s", person, grants, err, *granted.GrantID)
		}
	}
	if grants, err := m.GrantsForApprover(ctx, record.AnyoneApprover); err != nil || len(grants) != 0 {
		t.Errorf("GrantsForApprover(%s) = %+v, %v; want nothing: it is no signed-in person", record.AnyoneApprover, grants, err)
	}
}

// TestCreateRefusesAnUnknownSecretNameWithNoRecordWritten pins the shared broker contract's
// "identifier must name a rule's secret (else 400 UNKNOWN_SECRET at record time)": a request
// naming a secret no
// policy serves at all aborts the whole Create call with policy.ErrUnknownSecret rather than
// folding silently into an ordinary "deny" decision, and writes no request row at all.
func TestCreateRefusesAnUnknownSecretNameWithNoRecordWritten(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	_, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "NOT_A_REAL_SECRET"), "")
	if !errors.Is(err, policy.ErrUnknownSecret) {
		t.Fatalf("Create(unknown secret) error = %v, want policy.ErrUnknownSecret", err)
	}
	var count int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from requests where enrollment_id=$1`, enr).Scan(&count); err != nil || count != 0 {
		t.Fatalf("requests rows for enrollment = %d, %v, want 0 (an unknown secret name aborts the whole Create call)", count, err)
	}
}

// TestCreateRefusesASecretPendingItsFirstValueUntilTheValueLands pins what a request meets while
// `agent-secrets secret create` waits for the person to type the value of a secret it has made but
// not filled (policy.ReasonPendingValue): the name is refused policy.ErrPendingValue (400
// PENDING_VALUE), a refusal of its own that says the secret exists and waits for its first value,
// never UNKNOWN_SECRET, which an agent takes as final; with no request, no record and no judge
// call, so no approver is asked to approve a secret that holds nothing. Once the value lands, the
// same name is served: the next request goes to its owner for approval, as any human-tier
// secret's does, and is never handed to the model judge, since no rules entry gives the key a
// judge; the grant that approval mints releases the value.
// If this test fails because it is brittle, delete it.
func TestCreateRefusesASecretPendingItsFirstValueUntilTheValueLands(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	var judged []PendingRequest
	m.Judge = func(p PendingRequest) { judged = append(judged, p) }
	created := time.Now()
	waiting := policytest.Secret("TYPED_KEY", fixtureOperator, policy.TierHuman, "")
	waiting.Tags[secretstore.CreateLabel] = "0123456789abcdef0123456789abcdef"
	waiting.CreatedAt = &created
	fixtureStore(m).Put(waiting)

	_, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "TYPED_KEY"), "")
	if !errors.Is(err, policy.ErrPendingValue) || errors.Is(err, policy.ErrUnknownSecret) || !strings.Contains(err.Error(), "TYPED_KEY") {
		t.Fatalf("Create(TYPED_KEY) while it waits for its value = %v; want policy.ErrPendingValue naming TYPED_KEY, not ErrUnknownSecret", err)
	}
	if pending, waits := m.Policy.Get().Pending[policytest.ID("TYPED_KEY")]; !waits {
		t.Fatalf("the policy holds TYPED_KEY as %+v; want it waiting for its value (pending-value), the reason the request was refused", pending)
	}
	var requests, records int
	if err := m.Store.Pool.QueryRow(ctx, `select (select count(*) from requests where enrollment_id=$1), (select count(*) from credential_requests)`, enr).Scan(&requests, &records); err != nil || requests != 0 || records != 0 || len(judged) != 0 {
		t.Fatalf("after the refusal: %d requests, %d records, %d judge calls, %v; want none of each, no approver asked", requests, records, len(judged), err)
	}

	filled := policytest.Secret("TYPED_KEY", fixtureOperator, policy.TierHuman, "typed-v1")
	filled.CreatedAt = &created
	fixtureStore(m).Put(filled)
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "TYPED_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil || req.Approver == nil || *req.Approver != approver || len(judged) != 0 {
		t.Fatalf("Create(TYPED_KEY) once its value landed = %+v, %v, %d judge calls; want pending on %s's approval, never handed to the judge", req, err, len(judged), approver)
	}
	decision, err := m.ApplyDecision(ctx, *req.RecordID, true, approver)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("approve: %+v, %v; want a grant", decision, err)
	}
	release, err := m.Values(ctx, decision.GrantID, enr, ReleaseCall{})
	if err != nil || release.Values["TYPED_KEY"] != "typed-v1" {
		t.Fatalf("Values = %+v, %v; want TYPED_KEY released as typed-v1", release.Values, err)
	}
}

// TestMissRereadsAreBoundedPerEnrollment pins the miss path's bound: a session inventing names
// costs at most its enrollment's burst of DescribeSecret calls, and a miss past it is refused
// without one.
// If this test fails because it is brittle, delete it.
func TestMissRereadsAreBoundedPerEnrollment(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	m.MissRereads = &ratelimit.Limit{Every: time.Hour, Burst: 2}
	count := &secretstoretest.Counting{Store: fixtureStore(m)}
	loader := policytest.Loader(count, fixtureService)
	loader = policytest.Bind(loader, m.Store)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m.Policy = cur
	for i := range 3 {
		if _, err := m.Create(context.Background(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "miss", fmt.Sprintf("NO_SUCH_KEY_%d", i)), ""); !errors.Is(err, policy.ErrUnknownSecret) {
			t.Fatalf("miss %d: %v", i, err)
		}
	}
	if got := count.Describes.Load(); got != 2 {
		t.Fatalf("Describe calls = %d, want 2 (the burst); the third miss must skip the reread", got)
	}
}

// optionsDescriber is Store with the ReadOptions of each Describe recorded.
type optionsDescriber struct {
	secretstore.Store
	mu   sync.Mutex
	seen []secretstore.ReadOptions
}

func (d *optionsDescriber) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	d.mu.Lock()
	d.seen = append(d.seen, opts)
	d.mu.Unlock()
	return d.Store.Describe(ctx, id, opts)
}

// TestAMissRereadLetsTheStoreAnswerItsLastList pins that the miss path rereads a name the
// live policy does not serve through policy.Current.RefreshUnserved: its Describe carries
// FromLastList, so a store that keeps to a request budget answers it from its last List rather
// than spend a request on each session's ask (onepassword.Store.Describe), and a name created
// since the last reload is still served from a store that asks its service.
// If this test fails because it is brittle, delete it.
func TestAMissRereadLetsTheStoreAnswerItsLastList(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	described := &optionsDescriber{Store: fixtureStore(m)}
	cur, err := policy.NewCurrent(t.Context(), policytest.Bind(policytest.Loader(described, fixtureService), m.Store), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m.Policy = cur
	fixtureStore(m).Put(policytest.Secret("BRAND_NEW_KEY", fixtureOperator, policy.TierAgent, "v1"))
	req, err := m.Create(context.Background(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "BRAND_NEW_KEY"), "")
	if err != nil || req.State != "granted" || req.GrantID == nil {
		t.Fatalf("Create(BRAND_NEW_KEY) = %+v, %v; want granted through the miss path's reread", req, err)
	}
	described.mu.Lock()
	defer described.mu.Unlock()
	if len(described.seen) != 1 || !described.seen[0].FromLastList {
		t.Fatalf("the miss path asked Describe with %+v; want one Describe with FromLastList", described.seen)
	}
}

// TestANameNoSecretCanCarrySpendsNoMissReread pins that a requested name no secret can carry -
// free text, one past Secrets Manager's name limit, or a dotted name that breaks the rules of one,
// by a label that holds an underscore or by its 201 characters - is refused before it costs the
// enrollment a miss-path token: after a request naming only such names, a secret created since
// the last reload is still served by the enrollment's one reread. The refusal is the unknown
// secret's own, and no refusal the profiles file gives a name, each of which is an unknown secret
// too.
// If this test fails because it is brittle, delete it.
func TestANameNoSecretCanCarrySpendsNoMissReread(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	m.MissRereads = &ratelimit.Limit{Every: time.Hour, Burst: 1}
	ctx := context.Background()
	tooLong := "A" + strings.Repeat("B", 512-len(policytest.Prefix))
	dottedTooLong := "github.alice." + strings.Repeat("a", 188)
	_, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "free text", "not a secret name", tooLong, "github.leg_ion", dottedTooLong), "")
	if !errors.Is(err, policy.ErrUnknownSecret) || errors.Is(err, policy.ErrProfileRefused) || errors.Is(err, policy.ErrServedOnlyAsProfiles) {
		t.Fatalf("Create(names no secret can carry) = %v, want policy.ErrUnknownSecret and no refusal of the profiles file's", err)
	}
	fixtureStore(m).Put(policytest.Secret("BRAND_NEW_KEY", fixtureOperator, policy.TierAgent, "v1"))
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "BRAND_NEW_KEY"), "")
	if err != nil || req.State != "granted" {
		t.Fatalf("Create(BRAND_NEW_KEY) after the invalid names = %+v, %v; want granted through the reread they must not have spent", req, err)
	}
}

// TestARereadItsCallerAbandonedLogsNoLoadFailure pins that a miss-path reread cut short by its own
// request's end is that request's failure, not Secrets Manager's: the broker logs no
// LoadFailedMessage, the line that reports a failed reread of the store, and answers the request
// with its context's error, writing no request and so no grant.
func TestARereadItsCallerAbandonedLogsNoLoadFailure(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	loader := policytest.Loader(abandoningDescriber{Store: fixtureStore(m), cancel: cancel}, fixtureService)
	loader = policytest.Bind(loader, m.Store)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m.Policy = cur
	fixtureStore(m).Put(policytest.Secret("BRAND_NEW_KEY", fixtureOperator, policy.TierAgent, "v1"))
	capture := captureRecords(m)
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "BRAND_NEW_KEY"), "")
	if !errors.Is(err, context.Canceled) || req.GrantID != nil {
		t.Fatalf("Create whose request ended during the reread = %+v, %v; want context.Canceled and no grant", req, err)
	}
	if failures := loggedLines(t, capture, policy.LoadFailedMessage); len(failures) != 0 {
		t.Fatalf("an abandoned reread logged LoadFailedMessage:\n%s", loggedText(capture))
	}
	var written int
	if err := m.Store.Pool.QueryRow(context.Background(), `select count(*) from requests where enrollment_id=$1`, enr).Scan(&written); err != nil || written != 0 {
		t.Fatalf("requests rows for the enrollment = %d, %v; want 0", written, err)
	}
}

// abandoningDescriber is a client that goes away while the reread's Describe is in flight: it
// ends the request's context and fails as a store's client does once its context has ended.
type abandoningDescriber struct {
	secretstore.Store
	cancel context.CancelFunc
}

func (d abandoningDescriber) Describe(ctx context.Context, id string, _ secretstore.ReadOptions) (secretstore.Listing, error) {
	d.cancel()
	return secretstore.Listing{}, fmt.Errorf("describe %s: %w", id, ctx.Err())
}

// TestAnOrdinaryRereadFailureLogsOneLoadFailure pins the other half of that rule: a reread
// Secrets Manager itself fails, while the request is still live, logs LoadFailedMessage once,
// naming the requested secret, and the name stays unknown with no request written.
func TestAnOrdinaryRereadFailureLogsOneLoadFailure(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	loader := policytest.Loader(secretstoretest.Failing{Store: fixtureStore(m), DescribeErr: errors.New("throttled")}, fixtureService)
	loader = policytest.Bind(loader, m.Store)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m.Policy = cur
	fixtureStore(m).Put(policytest.Secret("BRAND_NEW_KEY", fixtureOperator, policy.TierAgent, "v1"))
	capture := captureRecords(m)
	if _, err := m.Create(context.Background(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "BRAND_NEW_KEY"), ""); !errors.Is(err, policy.ErrUnknownSecret) {
		t.Fatalf("Create whose reread Secrets Manager failed = %v; want policy.ErrUnknownSecret", err)
	}
	if failures := loggedLines(t, capture, policy.LoadFailedMessage); len(failures) != 1 || failures[0].attrs["name"] != "BRAND_NEW_KEY" {
		t.Fatalf("LoadFailedMessage lines = %v; want exactly one naming BRAND_NEW_KEY\n%s", failures, loggedText(capture))
	}
	var written int
	if err := m.Store.Pool.QueryRow(context.Background(), `select count(*) from requests where enrollment_id=$1`, enr).Scan(&written); err != nil || written != 0 {
		t.Fatalf("requests rows for the enrollment = %d, %v; want 0", written, err)
	}
}

func TestCoalescesIdenticalPendingAndReturnsTheFirstRecordID(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	first, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "first", "DEEL_API_KEY"), "")
	if err != nil || first.RecordID == nil {
		t.Fatalf("Create(first) = %+v, %v", first, err)
	}
	second, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "second", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(second): %v", err)
	}
	if !second.Coalesced || second.ID != first.ID || second.RecordID == nil || *second.RecordID != *first.RecordID {
		t.Fatalf("second = %+v, want coalesced onto request %s / record %s", second, first.ID, *first.RecordID)
	}
	var count int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from credential_requests`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("credential_requests rows = %d, %v, want 1 (a coalesced request never gets its own record)", count, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestExpirePendingWritesTheExpiredEventAndFlipsTheRequest(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("%+v %v", req, err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `update requests set pending_expires_at = now() - interval '1 hour' where id=$1`, req.ID); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	n, err := m.ExpirePending(ctx, time.Now())
	if err != nil || n != 1 {
		t.Fatalf("ExpirePending = %d, %v, want 1", n, err)
	}
	got, err := m.Get(ctx, req.ID)
	if err != nil || got.State != "expired" {
		t.Fatalf("Get = %+v, %v, want expired", got, err)
	}
	var event, actor string
	if err := m.Store.Pool.QueryRow(ctx, `select event, actor from credential_request_events where record_id=$1`, *req.RecordID).Scan(&event, &actor); err != nil {
		t.Fatalf("read event: %v", err)
	}
	if event != "expired" || actor != "broker" {
		t.Fatalf("event=%q actor=%q, want expired/broker", event, actor)
	}
}

// TestApplyDecisionRefusesARecordPastItsExpiry pins that a record past its expiry is decided no
// more, before the sweeper has expired it as well as after: approve and deny both answer
// ErrExpired, whose message says the record expired rather than that it was decided, and neither
// writes a decision or a grant — including after the sweep has actually run, which writes exactly
// the one 'expired' event and nothing a later decision adds to.
func TestApplyDecisionRefusesARecordPastItsExpiry(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	m.PendingTTL = -time.Minute
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("Create = %+v, %v", req, err)
	}
	for _, approve := range []bool{true, false} {
		dec, err := m.ApplyDecision(ctx, *req.RecordID, approve, approver)
		if !errors.Is(err, ErrExpired) {
			t.Fatalf("ApplyDecision(approve=%v) before the sweep = %+v, %v, want ErrExpired", approve, dec, err)
		}
	}
	if _, err := m.ExpirePending(ctx, time.Now()); err != nil {
		t.Fatalf("ExpirePending: %v", err)
	}
	for _, approve := range []bool{true, false} {
		dec, err := m.ApplyDecision(ctx, *req.RecordID, approve, approver)
		if !errors.Is(err, ErrExpired) {
			t.Fatalf("ApplyDecision(approve=%v) after the sweep = %+v, %v, want ErrExpired", approve, dec, err)
		}
	}
	var events, grants int
	if err := m.Store.Pool.QueryRow(ctx, `select (select count(*) from credential_request_events where record_id=$1),
		(select count(*) from grants where request_id=$2)`, *req.RecordID, req.ID).Scan(&events, &grants); err != nil || events != 1 || grants != 0 {
		t.Fatalf("after the refused decisions: %d events, %d grants, %v; want 1 event (the sweep's own), 0 grants", events, grants, err)
	}
}

func TestExpirePendingAuditsEveryExpiredRequest(t *testing.T) {
	t.Parallel()
	m, enrA, keyA, _ := newFixture(t)
	ctx := context.Background()
	enrB, keyB := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)

	reqA, err := m.Create(ctx, fixturePrincipal(t, m, enrA), signRequest(t, m, keyA, "need it", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(A): %v", err)
	}
	reqB, err := m.Create(ctx, fixturePrincipal(t, m, enrB), signRequest(t, m, keyB, "need it too", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(B): %v", err)
	}
	for _, id := range []string{reqA.ID, reqB.ID} {
		if _, err := m.Store.Pool.Exec(ctx, `update requests set pending_expires_at = now() - interval '1 hour' where id=$1`, id); err != nil {
			t.Fatalf("backdate %s: %v", id, err)
		}
	}
	n, err := m.ExpirePending(ctx, time.Now())
	if err != nil || n != 2 {
		t.Fatalf("ExpirePending = %d, %v, want 2", n, err)
	}
	for _, id := range []string{reqA.ID, reqB.ID} {
		got, err := m.Get(ctx, id)
		if err != nil || got.State != "expired" {
			t.Fatalf("Get(%s) = %+v, %v, want expired", id, got, err)
		}
		var auditCount int
		if err := m.Store.Pool.QueryRow(ctx, `select count(*) from audit where kind='request.expired' and request_id=$1`, id).Scan(&auditCount); err != nil {
			t.Fatalf("count audit(%s): %v", id, err)
		}
		if auditCount != 1 {
			t.Fatalf("audit rows for %s = %d, want exactly 1", id, auditCount)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestOtherEnrollmentCannotUseGrant(t *testing.T) {
	t.Parallel()
	m, enrA, keyA, _ := newFixture(t)
	ctx := context.Background()
	enrB, _ := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)

	granted, err := m.Create(ctx, fixturePrincipal(t, m, enrA), signRequest(t, m, keyA, "need it", "AUTO_TOKEN"), "")
	if err != nil {
		t.Fatalf("Create(automatic): %v", err)
	}
	pending, err := m.Create(ctx, fixturePrincipal(t, m, enrA), signRequest(t, m, keyA, "need it", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(pending): %v", err)
	}
	if _, err := m.Values(ctx, *granted.GrantID, enrB, ReleaseCall{}); !errors.Is(err, ErrNotYours) {
		t.Fatalf("Values(other enrollment) = %v, want ErrNotYours", err)
	}
	if err := m.Cancel(ctx, pending.ID, enrB, nil); !errors.Is(err, ErrNotYours) {
		t.Fatalf("Cancel(other enrollment) = %v, want ErrNotYours", err)
	}
	if err := m.RevokeGrant(ctx, *granted.GrantID, enrB, nil); !errors.Is(err, ErrNotYours) {
		t.Fatalf("RevokeGrant(other enrollment) = %v, want ErrNotYours", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestRevokeStopsValues(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
	if err != nil || req.GrantID == nil {
		t.Fatalf("Create = %+v, %v", req, err)
	}
	if err := m.RevokeGrant(ctx, *req.GrantID, enr, nil); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	if _, err := m.Values(ctx, *req.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values(after revoke) = %v, want ErrGrantNotLive", err)
	}
}

func TestMachineSessionID(t *testing.T) {
	t.Parallel()
	m, enrA, keyA, _ := newFixture(t)
	ctx := context.Background()
	enrB, keyB := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)

	compact, err := record.Sign(keyA, m.Audience, []record.AuthorizationDetail{{Type: "agent_secret", Identifier: "AUTO_TOKEN", Actions: []string{"inject"}}}, "need it", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	withSession, err := m.Create(ctx, fixturePrincipal(t, m, enrA), compact, "session-abc")
	if err != nil {
		t.Fatalf("Create(withSession): %v", err)
	}
	if got, err := m.SessionID(ctx, withSession.ID); err != nil || got != "session-abc" {
		t.Fatalf("SessionID(withSession) = %q, %v, want %q, nil", got, err, "session-abc")
	}

	noSession, err := m.Create(ctx, fixturePrincipal(t, m, enrB), signRequest(t, m, keyB, "need it", "AUTO_TOKEN"), "")
	if err != nil {
		t.Fatalf("Create(noSession): %v", err)
	}
	if got, err := m.SessionID(ctx, noSession.ID); err != nil || got != "" {
		t.Fatalf("SessionID(noSession) = %q, %v, want empty, nil", got, err)
	}
	if got, err := m.SessionID(ctx, uuid.NewString()); err != nil || got != "" {
		t.Fatalf("SessionID(nonexistent) = %q, %v, want empty, nil", got, err)
	}
}

func TestCreateReusesLiveGrantForIdenticalNameSetWithoutNewRecord(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("Create: %+v %v", req, err)
	}
	dec, err := m.ApplyDecision(ctx, *req.RecordID, true, approver)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision: %+v %v", dec, err)
	}

	reused, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it again", "DEEL_API_KEY"), "")
	if err != nil {
		t.Fatalf("Create(again): %v", err)
	}
	if reused.ID != req.ID || reused.GrantID == nil || *reused.GrantID != dec.GrantID {
		t.Fatalf("reused = %+v, want the same request %q and grant %q", reused, req.ID, dec.GrantID)
	}
	var recordCount int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from credential_requests`).Scan(&recordCount); err != nil || recordCount != 1 {
		t.Fatalf("credential_requests rows = %d, %v, want 1 (reuse never writes a new record)", recordCount, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateDoesNotReuseLiveGrantForADifferentNameSet(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	first, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
	if err != nil || first.RecordID == nil {
		t.Fatalf("Create: %+v %v", first, err)
	}
	if _, err := m.ApplyDecision(ctx, *first.RecordID, true, approver); err != nil {
		t.Fatalf("ApplyDecision: %v", err)
	}

	second, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need more", "DEEL_API_KEY", "AUTO_TOKEN"), "")
	if err != nil {
		t.Fatalf("Create(superset): %v", err)
	}
	if second.ID == first.ID {
		t.Fatalf("Create(superset) reused the first request, want a fresh one")
	}
}

func TestCreateDoesNotReuseAnExpiredOrRevokedGrant(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	granted, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
	if err != nil || granted.GrantID == nil {
		t.Fatalf("Create = %+v, %v, want a grant id", granted, err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `update grants set expires_at = now() - interval '1 hour' where id=$1`, *granted.GrantID); err != nil {
		t.Fatalf("backdate grant: %v", err)
	}

	fresh, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it again", "AUTO_TOKEN"), "")
	if err != nil {
		t.Fatalf("Create(after expiry): %v", err)
	}
	if fresh.ID == granted.ID || fresh.GrantID == nil || *fresh.GrantID == *granted.GrantID {
		t.Fatalf("fresh = %+v, want a brand-new request+grant, not the expired one %+v", fresh, granted)
	}

	if err := m.RevokeGrant(ctx, *fresh.GrantID, enr, nil); err != nil {
		t.Fatalf("RevokeGrant: %v", err)
	}
	again, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it a third time", "AUTO_TOKEN"), "")
	if err != nil {
		t.Fatalf("Create(after revoke): %v", err)
	}
	if again.ID == fresh.ID || again.GrantID == nil || *again.GrantID == *fresh.GrantID {
		t.Fatalf("again = %+v, want a brand-new request+grant, not the revoked one %+v", again, fresh)
	}
}

// TestValuesHoldsNoPooledConnectionWhileReadingSecrets pins that Values reads a grant's names into
// memory before fetching the first value, so no cursor (and its pooled connection) stays open
// across a Secrets Manager read.
func TestValuesHoldsNoPooledConnectionWhileReadingSecrets(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
	if err != nil || req.GrantID == nil {
		t.Fatalf("Create = %+v, %v, want an automatic grant", req, err)
	}
	reader := gatedReader{Reader: m.Secrets, entered: make(chan struct{}, 1), gate: make(chan struct{})}
	m.Secrets = reader
	done := make(chan error, 1)
	go func() {
		_, err := m.Values(ctx, *req.GrantID, enr, ReleaseCall{})
		done <- err
	}()
	testwait.Receive(t, "the secret read to start", reader.entered)
	acquired := m.Store.Pool.Stat().AcquiredConns()
	close(reader.gate)
	if err := testwait.Receive(t, "Values to return once the secret read is let go", done); err != nil {
		t.Fatalf("Values: %v", err)
	}
	if acquired != 0 {
		t.Fatalf("%d pooled connections checked out during the secret read, want 0", acquired)
	}
}

// gatedReader is a secretstore.Reader that announces each Read on entered and answers from the Store
// it wraps only once gate is closed.
type gatedReader struct {
	secretstore.Reader
	entered chan struct{}
	gate    chan struct{}
}

func (g gatedReader) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	g.entered <- struct{}{}
	<-g.gate
	return g.Reader.Read(ctx, source, secretstore.ReadOptions{})
}

// TestRevokeByApproverIsLimitedToTheApproverOrOperator pins that a human may end only a grant they
// approved or one whose enrollment they operate: any other login is refused and the grant stays
// live. ALICE_KEY's approver (alice, its owner) is not its enrollment's operator, so each half of
// the rule is exercised on its own.
// If this test fails because it is brittle, delete it.
func TestRevokeByApproverIsLimitedToTheApproverOrOperator(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()

	automatic, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
	if err != nil || automatic.GrantID == nil {
		t.Fatalf("Create(automatic) = %+v, %v", automatic, err)
	}
	if err := m.RevokeByApprover(ctx, *automatic.GrantID, "mallory", "human:mallory"); !errors.Is(err, ErrNotApprover) {
		t.Fatalf("RevokeByApprover(mallory, not the operator) = %v, want ErrNotApprover", err)
	}
	if _, err := m.Values(ctx, *automatic.GrantID, enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values after a refused revoke = %v, want the grant still live", err)
	}
	if err := m.RevokeByApprover(ctx, *automatic.GrantID, operator, record.HumanActor(operator)); err != nil {
		t.Fatalf("RevokeByApprover(the operator) = %v", err)
	}

	pending, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "ALICE_KEY"), "")
	if err != nil || pending.RecordID == nil {
		t.Fatalf("Create(pending) = %+v, %v", pending, err)
	}
	dec, err := m.ApplyDecision(ctx, *pending.RecordID, true, otherPerson)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(alice): %+v %v", dec, err)
	}
	if err := m.RevokeByApprover(ctx, dec.GrantID, "mallory", "human:mallory"); !errors.Is(err, ErrNotApprover) {
		t.Fatalf("RevokeByApprover(a login that is neither approver nor operator) = %v, want ErrNotApprover", err)
	}
	if _, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{}); err != nil {
		t.Fatalf("Values after a refused revoke = %v, want the grant still live", err)
	}
	if err := m.RevokeByApprover(ctx, dec.GrantID, "Alice@Example.com", record.HumanActor(otherPerson)); err != nil {
		t.Fatalf("RevokeByApprover(the approver) = %v", err)
	}
	var actor string
	if err := m.Store.Pool.QueryRow(ctx, `select actor from audit where kind='grant.revoked' and grant_id=$1`, dec.GrantID).Scan(&actor); err != nil || actor != record.HumanActor(otherPerson) {
		t.Fatalf("grant.revoked actor = %q, %v, want human:%s", actor, err, otherPerson)
	}
}

// TestApprovalAfterTheEnrollmentLapsedDenies pins that an approval landing after the requesting
// session's lease lapsed denies the request as withdrawn instead of granting to a dead session.
// The fixture's enrollment names no session, so no end of its box could leave it dormant and
// there is nothing to carry the approval to; a lapsed row that would go dormant takes the grant
// instead (TestAnApprovalOnALapsedRowTheSweepHasNotEndedGrantsAndTheSweepThenCarriesIt).
// If this test fails because it is brittle, delete it.
func TestApprovalAfterTheEnrollmentLapsedDenies(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("Create: %+v %v", req, err)
	}
	if _, err := m.Store.Pool.Exec(ctx, `update enrollments set lease_expires_at = now() - interval '1 minute' where id=$1`, enr); err != nil {
		t.Fatalf("lapse lease: %v", err)
	}
	dec, err := m.ApplyDecision(ctx, *req.RecordID, true, approver)
	if err != nil {
		t.Fatalf("ApplyDecision: %v", err)
	}
	if dec.State != "denied" || dec.GrantID != "" {
		t.Fatalf("dec = %+v, want denied with no grant because the enrollment is no longer live", dec)
	}
	got, err := m.Get(ctx, req.ID)
	if err != nil || got.State != "denied" || got.Detail == nil || *got.Detail != "the requesting enrollment is no longer live" {
		t.Fatalf("Get = %+v, %v", got, err)
	}
}

// TestTightenedPolicyStopsLiveGrants pins that a live automatic grant is re-checked against tags
// edited after it was decided: once the policy denies the requester, wants an approval the
// automatic grant never had, or no longer serves the secret at all, values are refused and the
// grant is no longer handed back by reuse.
// If this test fails because it is brittle, delete it.
func TestTightenedPolicyStopsLiveGrants(t *testing.T) {
	t.Parallel()
	autoToken := func(owner, tier string) memory.Secret {
		return policytest.Secret("AUTO_TOKEN", owner, tier, "auto-v1")
	}
	for name, tighten := range map[string]func(t *testing.T, m *Machine){
		"tier raised to human": func(t *testing.T, m *Machine) {
			retag(t, m, autoToken(fixtureOperator, policy.TierHuman))
		},
		"owner changed to another person": func(t *testing.T, m *Machine) {
			retag(t, m, autoToken(otherPerson, policy.TierAgent))
		},
		"owner changed to a service": func(t *testing.T, m *Machine) {
			retag(t, m, autoToken(fixtureService, policy.TierAgent))
		},
		"owner tag removed": func(t *testing.T, m *Machine) {
			untagged := autoToken(fixtureOperator, policy.TierAgent)
			delete(untagged.Tags, policy.TagOwner)
			retag(t, m, untagged)
		},
		"moved to another key": func(t *testing.T, m *Machine) {
			moved := autoToken(fixtureOperator, policy.TierAgent)
			moved.OffKey = true
			retag(t, m, moved)
		},
		"deleted": func(t *testing.T, m *Machine) {
			fixtureStore(m).Delete(policytest.ID("AUTO_TOKEN"))
			retag(t, m)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			ctx := context.Background()
			granted, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
			if err != nil || granted.GrantID == nil {
				t.Fatalf("Create = %+v, %v, want an automatic grant", granted, err)
			}
			tighten(t, m)
			if _, err := m.Values(ctx, *granted.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
				t.Fatalf("Values under the tightened policy = %v, want ErrGrantNotLive", err)
			}
			again, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it again", "AUTO_TOKEN"), "")
			if err == nil && again.ID == granted.ID {
				t.Fatalf("Create(again) reused the grant the tightened policy no longer allows")
			}
		})
	}
}

// TestUnchangedPermissionSurvivesAPolicyChange pins the other side: a tag edit that still lets the
// requester have the secret at once keeps its grant usable and reusable, whether the edit is to
// another secret or to this one.
func TestUnchangedPermissionSurvivesAPolicyChange(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]memory.Secret{
		"another secret retiered": policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierAgent, "deel-v1"),
		"this secret now shared":  policytest.Secret("AUTO_TOKEN", policy.OwnerShared, policy.TierAgent, "auto-v1"),
	} {
		t.Run(name, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			ctx := context.Background()
			granted, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
			if err != nil || granted.GrantID == nil {
				t.Fatalf("Create = %+v, %v", granted, err)
			}
			before := m.Policy.Get().Version
			retag(t, m, edit)
			if m.Policy.Get().Version == before {
				t.Fatalf("the edit left the policy version %s unchanged, so it re-checks nothing", before)
			}
			if _, err := m.Values(ctx, *granted.GrantID, enr, ReleaseCall{}); err != nil {
				t.Fatalf("Values = %v, want the grant still usable", err)
			}
			if again, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "again", "AUTO_TOKEN"), ""); err != nil || again.ID != granted.ID {
				t.Fatalf("Create(again) = %+v, %v, want the live grant reused", again, err)
			}
		})
	}
}

// TestValuesNamesASecretDeletedBeforeTheNextRefresh pins that a granted secret deleted from Secrets
// Manager before the policy's next refresh is refused as ErrSecretNotInStore naming the secret, not
// an opaque failure: deleted at once, or scheduled for deletion with a recovery window (the
// console's and the CLI's default), whose value Secrets Manager refuses to read as an invalid
// request rather than a missing secret.
// If this test fails because it is brittle, delete it.
func TestValuesNamesASecretDeletedBeforeTheNextRefresh(t *testing.T) {
	t.Parallel()
	for shape, remove := range map[string]func(*memory.Store){
		"deleted at once": func(store *memory.Store) { store.Delete(policytest.ID("AUTO_TOKEN")) },
		"scheduled for deletion": func(store *memory.Store) {
			for _, s := range fixtureSecrets() {
				if s.Name == policytest.ID("AUTO_TOKEN") {
					s.DeletedAt = new(time.Now().Add(7 * 24 * time.Hour))
					store.Put(s)
				}
			}
		},
	} {
		t.Run(shape, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			ctx := context.Background()
			granted, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
			if err != nil || granted.GrantID == nil {
				t.Fatalf("Create = %+v, %v", granted, err)
			}
			remove(fixtureStore(m))
			if _, err := m.Values(ctx, *granted.GrantID, enr, ReleaseCall{}); !errors.Is(err, ErrSecretNotInStore) || !strings.Contains(err.Error(), "AUTO_TOKEN") {
				t.Fatalf("Values = %v, want ErrSecretNotInStore naming AUTO_TOKEN", err)
			}
		})
	}
}

// TestRevokingARevokedGrantWritesNoSecondAuditRow pins that a repeated revoke succeeds without
// recording a revocation that never happened: one grant.revoked row, naming the first revoker.
func TestRevokingARevokedGrantWritesNoSecondAuditRow(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
	if err != nil || req.GrantID == nil {
		t.Fatalf("Create = %+v, %v", req, err)
	}
	if err := m.RevokeGrant(ctx, *req.GrantID, enr, nil); err != nil {
		t.Fatalf("RevokeGrant (first): %v", err)
	}
	if err := m.RevokeGrant(ctx, *req.GrantID, enr, nil); err != nil {
		t.Fatalf("RevokeGrant (again) = %v, want success", err)
	}
	var rows int
	var actor, revokedBy string
	if err := m.Store.Pool.QueryRow(ctx, `select count(*), min(a.actor), min(g.revoked_by) from audit a join grants g on g.id=a.grant_id where a.kind='grant.revoked' and a.grant_id=$1`, *req.GrantID).Scan(&rows, &actor, &revokedBy); err != nil {
		t.Fatalf("read audit: %v", err)
	}
	want := "session:" + enr
	if rows != 1 || actor != want || revokedBy != want {
		t.Fatalf("grant.revoked rows=%d actor=%s revoked_by=%s, want one row naming %s", rows, actor, revokedBy, want)
	}
}

// TestEveryRequesterIsDecidedByOwnerAndTier drives the policy's whole table through Create: the
// owner's own session, another person's session, a pod, and a pod the service's launcher enrolled
// running as fixtureSubject each ask for a person's agent-tier and human-tier secret, a shared
// agent-tier and human-tier secret, and a service's secret. A request that needs approval writes a
// record naming the
// approver and reaches that approver's pending list: another person's session or a pod asking for
// a person's agent-tier secret is an approval request to its owner. A shared human-tier secret's
// record names anyone and reaches the pending list of the person responsible for the session that
// asked, its operator, or of everyone for a pod whose claim names no issue (responsible_test.go
// pins who that person is). The service's pod is a pod
// with no operator to every secret but the service's own, which it alone gets at once.
// If this test fails because it is brittle, delete it.
func TestEveryRequesterIsDecidedByOwnerAndTier(t *testing.T) {
	t.Parallel()
	const otherOperator = "bob@example.com"
	type outcome struct{ state, approver string }
	granted, denied := outcome{state: "granted"}, outcome{state: "denied"}
	approval := func(approver string) outcome { return outcome{state: "pending", approver: approver} }
	table := map[string]map[string]outcome{
		"owner's session": {
			"AUTO_TOKEN": granted, "DEEL_API_KEY": approval(fixtureOperator),
			"SHARED_TOKEN": granted, "SHARED_KEY": approval(record.AnyoneApprover), "SERVICE_KEY": denied,
		},
		"another person's session": {
			"AUTO_TOKEN": approval(fixtureOperator), "DEEL_API_KEY": approval(fixtureOperator),
			"SHARED_TOKEN": granted, "SHARED_KEY": approval(record.AnyoneApprover), "SERVICE_KEY": denied,
		},
		"pod": {
			"AUTO_TOKEN": approval(fixtureOperator), "DEEL_API_KEY": approval(fixtureOperator),
			"SHARED_TOKEN": granted, "SHARED_KEY": approval(record.AnyoneApprover), "SERVICE_KEY": denied,
		},
		"the service's pod": {
			"AUTO_TOKEN": approval(fixtureOperator), "DEEL_API_KEY": approval(fixtureOperator),
			"SHARED_TOKEN": granted, "SHARED_KEY": approval(record.AnyoneApprover), "SERVICE_KEY": granted,
		},
	}
	m, ownerEnr, ownerKey, _ := newFixture(t)
	retag(t, m, policytest.Secret("SHARED_TOKEN", policy.OwnerShared, policy.TierAgent, "shared-token-v1"))
	ctx := context.Background()
	otherEnr, otherKey := newEnrollment(t, m.Store, "session", "box-other-"+t.Name(), new(otherOperator), nil)
	podEnr, podKey := newEnrollment(t, m.Store, "pod", "pod-"+t.Name(), nil, new("system:serviceaccount:legion:worker"))
	servicePodEnr, servicePodKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "service-pod-"+t.Name())
	requesters := map[string]struct {
		enrollment string
		key        *ecdsa.PrivateKey
	}{
		"owner's session":          {ownerEnr, ownerKey},
		"another person's session": {otherEnr, otherKey},
		"pod":                      {podEnr, podKey},
		"the service's pod":        {servicePodEnr, servicePodKey},
	}
	for who, row := range table {
		for name, want := range row {
			r := requesters[who]
			req, err := m.Create(ctx, fixturePrincipal(t, m, r.enrollment), signRequest(t, m, r.key, "need it", name), "")
			if err != nil || req.State != want.state {
				t.Errorf("%s asking for %s = %+v, %v; want %s", who, name, req, err, want.state)
				continue
			}
			if want.state != "pending" {
				continue
			}
			var approver string
			if err := m.Store.Pool.QueryRow(ctx, `select approver from credential_requests where id=$1`, *req.RecordID).Scan(&approver); err != nil || approver != want.approver {
				t.Errorf("%s asking for %s: record approver %q, %v; want %q", who, name, approver, err, want.approver)
			}
			listedFor := want.approver
			if listedFor == record.AnyoneApprover {
				listedFor = map[string]string{
					"owner's session": fixtureOperator, "another person's session": otherOperator,
					"pod": "carol@example.com", "the service's pod": "carol@example.com",
				}[who]
			}
			pending, err := m.PendingForApprover(ctx, listedFor, PendingStates{})
			if err != nil || !slices.ContainsFunc(pending, func(p PendingSummary) bool { return p.RecordID == *req.RecordID }) {
				t.Errorf("%s asking for %s: %s's pending list %+v, %v; want the record listed", who, name, listedFor, pending, err)
			}
		}
	}
}

// TestAnyoneDecidesASharedHumanTierRequest pins the approver record.AnyoneApprover: a request for a
// shared human-tier secret reaches the pending list of its session's operator alone, yet any
// person's login decides it and is recorded as the decider, the sentinel itself, in any casing,
// and a login of white space alone decide nothing, approve or deny, and the grant releases its
// value because its chain verifies under that approver. An empty login is not among them: a
// decision is made under an approval-page session (ApplyPageDecision), and browser_sessions
// refuses a session with none.
func TestAnyoneDecidesASharedHumanTierRequest(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, fixturePrincipal(t, m, enr), signRequest(t, m, key, "need the shared one", "SHARED_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create = %+v, %v, want pending with a record", req, err)
	}
	if pending, err := m.PendingForApprover(ctx, fixtureOperator, PendingStates{}); err != nil || len(pending) != 1 || pending[0].RecordID != *req.RecordID {
		t.Fatalf("PendingForApprover(%s) = %+v, %v, want the shared record its session asked for", fixtureOperator, pending, err)
	}
	for _, person := range []string{"bob@example.com", "carol@example.com"} {
		if pending, err := m.PendingForApprover(ctx, person, PendingStates{}); err != nil || len(pending) != 0 {
			t.Fatalf("PendingForApprover(%s) = %+v, %v, want nothing: the record is its session's operator's to be asked", person, pending, err)
		}
	}
	for _, approve := range []bool{true, false} {
		for _, login := range []string{record.AnyoneApprover, " ANYONE ", "  ", "\t"} {
			if _, err := m.ApplyDecision(ctx, *req.RecordID, approve, login); !errors.Is(err, record.ErrNotApprover) {
				t.Fatalf("ApplyDecision(approve=%v, %q) = %v, want record.ErrNotApprover", approve, login, err)
			}
		}
	}
	dec, err := m.ApplyDecision(ctx, *req.RecordID, true, "Bob@Example.com")
	if err != nil || dec.State != "granted" || dec.GrantID == "" {
		t.Fatalf("ApplyDecision(bob) = %+v, %v, want granted", dec, err)
	}
	var login string
	if err := m.Store.Pool.QueryRow(ctx, `select login from credential_request_events where record_id=$1 and event='approved'`, *req.RecordID).Scan(&login); err != nil || login != "bob@example.com" {
		t.Fatalf("approved event login = %q, %v, want bob@example.com", login, err)
	}
	release, err := m.Values(ctx, dec.GrantID, enr, ReleaseCall{})
	if err != nil || release.Values["SHARED_KEY"] != "shared-v1" {
		t.Fatalf("Values = %v, %v, want SHARED_KEY released", release.Values, err)
	}
	grants, err := m.GrantsForApprover(ctx, "bob@example.com")
	if err != nil || len(grants) != 1 || grants[0].GrantID != dec.GrantID || grants[0].Approver != "bob@example.com" {
		t.Fatalf("GrantsForApprover(bob) = %+v, %v, want the grant bob approved", grants, err)
	}
	if pending, err := m.PendingForApprover(ctx, fixtureOperator, PendingStates{}); err != nil || len(pending) != 0 {
		t.Fatalf("PendingForApprover(%s) after bob decided = %+v, %v, want nothing", fixtureOperator, pending, err)
	}
}

// TestAServiceGrantStopsWhenItsServiceAccountChanges pins that a grant of a service's secret is
// re-checked on every use, not only once the policy's version moves: the registered service
// accounts are not in the version, so once BROKER_SERVICES names another account for the service
// and no longer the pod's, the pod's grant releases nothing and its next request is denied rather
// than reusing the grant.
// If this test fails because it is brittle, delete it.
func TestAServiceGrantStopsWhenItsServiceAccountChanges(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	ctx := context.Background()
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())
	granted, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequest(t, m, podKey, "need it", "SERVICE_KEY"), "")
	if err != nil || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("Create(the service's pod) = %+v, %v; want granted", granted, err)
	}
	m.ServicesByAccount = map[string]string{"system:serviceaccount:example:other-sa": fixtureService}
	if release, err := m.Values(ctx, *granted.GrantID, pod, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("Values after the service's account changed = %v, %v; want ErrGrantNotLive", release.Values, err)
	}
	again, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequest(t, m, podKey, "need it again", "SERVICE_KEY"), "")
	if err != nil || again.ID == granted.ID || again.State != "denied" || again.GrantID != nil {
		t.Fatalf("Create after the service's account changed = %+v, %v; want a new request, denied, not request %s reused", again, err, granted.ID)
	}
}

// TestAPodBoundToOneServiceAndLoggedInAsAnotherGetsNoServiceSecrets pins what the pair
// config.Load now accepts reaches when the two settings name different services:
// BROKER_SERVICES binds the pod's account to one service and BROKER_SERVICE_LOGINS logs that
// same account in as another. The account proves the service or nothing, and here it proves
// another one, so the enrollment has no service at all and is denied its login's service's
// secret, which the same pair with one service name is granted. The old refusal of an account
// in both lists rejected this combination too; nothing of either service is reachable through
// it, which is why no refusal replaces it.
func TestAPodBoundToOneServiceAndLoggedInAsAnotherGetsNoServiceSecrets(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	ctx := context.Background()
	m.ServicesByAccount = map[string]string{fixtureSubject: "other-service"}
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-cross-"+t.Name())
	crossed, err := m.Create(ctx, fixturePrincipal(t, m, pod), signRequest(t, m, podKey, "need it", "SERVICE_KEY"), "")
	if err != nil || crossed.State != "denied" || crossed.GrantID != nil {
		t.Fatalf("Create(a pod whose account is bound to another service) = %+v, %v; want denied with no grant", crossed, err)
	}

	m.ServicesByAccount = map[string]string{fixtureSubject: fixtureService}
	same, sameKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-same-"+t.Name())
	granted, err := m.Create(ctx, fixturePrincipal(t, m, same), signRequest(t, m, sameKey, "need it", "SERVICE_KEY"), "")
	if err != nil || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("Create(a pod of the account bound to the service it logs in as) = %+v, %v; want granted", granted, err)
	}
}

// TestAGrantFrozenOnAnotherSourceIsNotLive pins that a grant whose frozen source is not the one the
// policy now serves the name from - the broker moved between stores, or the secret was replaced -
// is not live, so its release and its reuse both refuse it and the session asks again, rather than
// reading a source the policy no longer decides about.
// If this test fails because it is brittle, delete it.
func TestAGrantFrozenOnAnotherSourceIsNotLive(t *testing.T) {
	t.Parallel()
	store := memory.New(policytest.Secret("DEEL_API_KEY", policy.OwnerShared, policy.TierAgent, "v"))
	set := policytest.Current(t, store).Get()
	granted := requestedSecret{name: "DEEL_API_KEY", source: set.Secrets["DEEL_API_KEY"].Source, decision: policy.Automatic}
	requester := policy.Requester{Operator: "ada@example.com"}
	if err := stillAllowed(set, sourceRule{}, granted, "", nil, requester); err != nil {
		t.Fatalf("stillAllowed on the live source = %v, want nil", err)
	}
	granted.source = "projects/000000000000/secrets/agent-secrets-deel-api-key"
	if err := stillAllowed(set, sourceRule{}, granted, "", nil, requester); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("stillAllowed on a source the policy no longer serves = %v, want ErrGrantNotLive", err)
	}
}

// leftOutLine is ProfilePermissionLeftOutMessage's text, written out rather than read from the
// constant: it is a text the operate page documents and scripts/github-profile-check.sh reads,
// so a change to the constant has to fail here, and it begins "broker:" as every other line of
// the broker does.
const leftOutLine = "broker: a profile's permission was left out, since the installation does not hold it"

// TestTheReleaseNamesEachPermissionTheCutLeftOut: a github-app profile's release mints with the
// profile's own scope — its accounts, its permissions and its value form, as the served profile
// holds them — and names, for each account, every entry of the profile's permissions the cut to
// what the installation holds left out (Release.GitHubLeftOut), and writes one WARN line for each
// entry (leftOutLine) with the profile's name, the account and the entry.
// If this test fails because it is brittle, delete it.
func TestTheReleaseNamesEachPermissionTheCutLeftOut(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newAppFixture(t, "APP_KEY")
	capture := captureRecords(machine)
	retag(t, machine, requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	var scopes []secrets.GitHubScope
	machine.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			if req.GitHub == nil {
				return secrets.Minted{}, fmt.Errorf("%w: no scope", secrets.ErrMintRefused)
			}
			scopes = append(scopes, *req.GitHub)
			return secrets.Minted{Value: "token", Accounts: []string{"ada"}, LeftOut: map[string][]string{"ada": {"contents:write", "members"}}}, nil
		}},
	}
	request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), signRequest(t, machine, key, "read", "APP_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want a grant", request, err)
	}
	release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
	if err != nil || release.Values["APP_KEY"] != "token" {
		t.Fatalf("Values = %v, %v; want APP_KEY's token", release.Values, err)
	}
	if want := map[string]map[string][]string{"APP_KEY": {"ada": {"contents:write", "members"}}}; !reflect.DeepEqual(release.GitHubLeftOut, want) {
		t.Fatalf("the release's left-out entries = %v, want %v", release.GitHubLeftOut, want)
	}
	want := []secrets.GitHubScope{{Accounts: []string{"acme", "ada"}, Permissions: map[string]string{"metadata": "read"}, Value: githubname.ValueInstallations}}
	if !reflect.DeepEqual(scopes, want) {
		t.Fatalf("the minter's scopes = %+v, want the profile's own, %+v", scopes, want)
	}
	lines := linesOf(capture, leftOutLine)
	if len(lines) != 2 {
		t.Fatalf("logged %d %q lines, want one for each entry: %s", len(lines), leftOutLine, loggedText(capture))
	}
	for i, entry := range []string{"contents:write", "members"} {
		if line := lines[i]; line["level"] != "WARN" || line["name"] != "APP_KEY" || line["account"] != "ada" || line["permission"] != entry {
			t.Fatalf("line %d = %v; want a WARN %q naming APP_KEY, ada and %s", i, line, leftOutLine, entry)
		}
	}
}

// TestAScopeTheMinterRefusesIsNotAMintFailure: a minter's refusal of the profile's scope itself
// (secrets.ErrMintNarrowingRefused: an empty cut, or GitHub's 422 to a profile's token) reaches
// the caller as that refusal and not as ErrMintFailed, the class whose ERROR line tells the
// operator to fix the App.
func TestAScopeTheMinterRefusesIsNotAMintFailure(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newAppFixture(t, "APP_KEY")
	retag(t, machine, requestTypeSecret("APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	machine.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{}, fmt.Errorf("%w: GitHub answered HTTP 422", secrets.ErrMintNarrowingRefused)
		}},
	}
	request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), signRequest(t, machine, key, "read", "APP_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v; want a grant", request, err)
	}
	release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
	if !errors.Is(err, secrets.ErrMintNarrowingRefused) || errors.Is(err, ErrMintFailed) || release.Values != nil {
		t.Fatalf("Values = %v, %v; want ErrMintNarrowingRefused, not ErrMintFailed, and no value", release.Values, err)
	}
}

// TestAGoogleProfileUnderAnotherNameMintsUnderItsSourcesBinding: the deployment binds each
// google-service-account secret by its stored name (BROKER_SERVICE_ACCOUNT_SECRETS), so a release
// of a profile of it under a name of its own mints, through the real minter, under the binding the
// deployment wrote for the source.
func TestAGoogleProfileUnderAnotherNameMintsUnderItsSourcesBinding(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newFixture(t)
	source := policytest.TypeSecret("GCP_FLEET", fixtureOperator, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	source.Tags[policy.TagScopes] = "bigquery cloud-platform"
	fixtureStore(machine).Put(source)
	const account = "robot-1@acme-deployment.iam.gserviceaccount.com"
	configure(t, machine, policytest.ProfilesFile(`{"name": "GCP_FLEET_BIGQUERY", "source": "GCP_FLEET", "google": {"scopes": ["bigquery"]}}`),
		func(c *policy.Configuration) { c.ServiceAccounts = map[string]string{"GCP_FLEET": account} })
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects/-/serviceAccounts/"+account+":generateAccessToken" {
			t.Errorf("the minter asked IAM for %s, want the bound account's token", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"accessToken": "impersonated-not-a-secret"})
	}))
	t.Cleanup(iam.Close)
	minter := &secrets.GoogleServiceAccount{
		BaseURL: iam.URL, HTTP: iam.Client(), Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "broker-own-not-a-secret"}),
	}
	machine.Minters = map[string]TypeMinter{policy.TypeGoogleServiceAccount: {Mint: minter.Mint, Metadata: minter.Metadata}}
	hour := 3600
	compact, err := record.Sign(key, machine.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "GCP_FLEET_BIGQUERY", Actions: []string{"inject"}}}, "query", "", &hour, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), compact, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(GCP_FLEET_BIGQUERY) = %+v, %v; want a grant", request, err)
	}
	release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
	if err != nil || release.Values["GCP_FLEET_BIGQUERY"] != "impersonated-not-a-secret" {
		t.Fatalf("Values = %v, %v; want GCP_FLEET_BIGQUERY's token, minted under GCP_FLEET's binding", release.Values, err)
	}
}

// TestAReleaseHandsItsMinterTheAccountOfEachOfItsTwoNames: BROKER_SERVICE_ACCOUNT_SECRETS can bind a
// profile's own name and its stored secret to different accounts, and the google-service-account
// minter holds a release to both, so mintRequest puts each on the request from the policy the
// release was decided under. A next generation that binds the profile's name to another account is
// what the grant's next release hands over.
//
// Control: leave NameAccount, or BoundAccount, out of mintRequest.
func TestAReleaseHandsItsMinterTheAccountOfEachOfItsTwoNames(t *testing.T) {
	t.Parallel()
	const (
		stored = "robot-1@acme-deployment.iam.gserviceaccount.com"
		named  = "robot-2@acme-deployment.iam.gserviceaccount.com"
		moved  = "robot-3@acme-deployment.iam.gserviceaccount.com"
	)
	machine, enrollmentID, key, _ := newFixture(t)
	source := policytest.TypeSecret("GCP_FLEET", fixtureOperator, policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount))
	source.Tags[policy.TagScopes] = "bigquery cloud-platform"
	fixtureStore(machine).Put(source)
	file := policytest.ProfilesFile(`{"name": "GCP_FLEET_BIGQUERY", "source": "GCP_FLEET", "google": {"scopes": ["bigquery"]}}`)
	bind := func(name string) {
		configure(t, machine, file, func(c *policy.Configuration) {
			c.ServiceAccounts = map[string]string{"GCP_FLEET": stored, "GCP_FLEET_BIGQUERY": name}
		})
	}
	bind(named)
	var asked []secrets.MintRequest
	machine.Minters = map[string]TypeMinter{policy.TypeGoogleServiceAccount: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
		asked = append(asked, req)
		return secrets.Minted{Value: "minted"}, nil
	}}}
	hour := 3600
	compact, err := record.Sign(key, machine.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "GCP_FLEET_BIGQUERY", Actions: []string{"inject"}}}, "query", "", &hour, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), compact, "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create(GCP_FLEET_BIGQUERY) = %+v, %v; want a grant", request, err)
	}
	for _, want := range []string{named, moved} {
		if want == moved {
			bind(moved)
		}
		asked = nil
		if release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{}); err != nil || release.Values["GCP_FLEET_BIGQUERY"] != "minted" {
			t.Fatalf("Values = %v, %v; want the minter's value", release.Values, err)
		}
		if len(asked) != 1 || asked[0].BoundAccount != stored || asked[0].NameAccount != want {
			t.Fatalf("the minter was asked %+v; want one request, bound to %s by its stored secret and to %s by its own name", asked, stored, want)
		}
	}
}

func TestCreateReusesAGrantOnlyForItsRequestingSession(t *testing.T) {
	t.Parallel()
	m, enrollment, key, approver := newFixture(t)
	ask := func(session string) Request {
		t.Helper()
		r, err := m.Create(t.Context(), fixturePrincipal(t, m, enrollment), signRequest(t, m, key, "read the invoice", "DEEL_API_KEY"), session)
		if err != nil {
			t.Fatalf("%s: create = %v", session, err)
		}
		return r
	}
	a := ask("session-a")
	if a.State != "pending" || a.RecordID == nil {
		t.Fatalf("session A got %+v, want a pending request with a record", a)
	}
	grant, err := m.ApplyDecision(t.Context(), *a.RecordID, true, approver)
	if err != nil || grant.GrantID == "" {
		t.Fatalf("approve session A's request: %+v %v", grant, err)
	}
	if again := ask("session-a"); again.ID != a.ID || again.GrantID == nil || *again.GrantID != grant.GrantID {
		t.Fatalf("session A got %+v, want grant %s for its first request", again, grant.GrantID)
	}
	if b := ask("session-b"); b.ID == a.ID || b.State != "pending" || b.GrantID != nil || b.RecordID == nil || *b.RecordID == *a.RecordID {
		t.Fatalf("session B got request %s in state %q, want a separate pending request with its own approval card", b.ID, b.State)
	}
}
