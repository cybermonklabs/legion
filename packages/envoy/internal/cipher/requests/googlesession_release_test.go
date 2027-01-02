package requests

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Controls: use the request's session label, accept a VM with no signed actor,
// or treat a person's sign-in as the fleet for all other secret types.
func TestGoogleSessionCreateAndRelease(t *testing.T) {
	for _, row := range []struct{ kind, runtime, subject string }{
		{"session", "dev-box-acme-dev", "ada:Enrolled-42"},
		{"pod", "legion-acme-dev-worker", "example-service:Enrolled-42"},
	} {
		t.Run(row.kind, func(t *testing.T) {
			m, _, _, _ := newFixture(t)
			const (
				plainName  = "PLAIN_SERVICE_ONLY"
				name       = "GOOGLE_TEST_SESSION"
				version    = "projects/acme/locations/global/keyRings/sessions/cryptoKeys/oidc/cryptoKeyVersions/1"
				account    = "fleet@acme-dev.iam.gserviceaccount.com"
				podAccount = "system:serviceaccount:legion:legion-acme-dev-worker"
			)
			registry := registryOf(t, nil, []google.GoogleEntry{{Account: account, Service: fixtureService, CloudProject: "acme-dev", Instance: "example-box"}})
			m.Subjects, m.Exchange = registry, registry.Policy()
			m.ServicesByAccount[podAccount] = fixtureService
			var enrollmentID string
			var requester *ecdsa.PrivateKey
			if row.kind == "session" {
				enrollmentID, requester = insertEnrollment(t, m.Store, "session", "caller-runtime", new("ADA@Example.com"), new(fixtureService), nil)
				if _, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set subject=$2, host=$3
					where id = (select launcher_credential_id from enrollments where id=$1)`, enrollmentID,
					google.PersonSubject("ada@example.com", account, "key"), "acme-dev/us-central1-a/example-box"); err != nil {
					t.Fatal(err)
				}
			} else {
				enrollmentID, requester = newServiceEnrollment(t, m.Store, fixtureService, podAccount, "verified-pod-uid")
			}
			if _, err := m.Store.Pool.Exec(t.Context(), `update enrollments set session_id='Enrolled-42' where id=$1`, enrollmentID); err != nil {
				t.Fatal(err)
			}
			value := strings.Replace(policytest.TypeValue("google-session"), `"fleet":["dev-box-acme-dev"]`, `"example-service":["dev-box-acme-dev","legion-acme-dev-worker"]`, 1)
			secret := policytest.TypeSecret(name, policy.OwnerShared, policy.TierAgent, "google-session", value)
			secret.Tags[policy.TagRequesters] = fixtureService
			plain := policytest.Secret(plainName, policy.OwnerShared, policy.TierAgent, "fixture-plain")
			plain.Tags[policy.TagRequesters] = fixtureService
			retag(t, m, secret, plain)
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			kms := kmssigntest.Start(t)
			kms.AddVersion(version, key)
			minter := secrets.GoogleSession{Signers: kms.Client(), PersonDomain: "example.com", KeyVersions: map[string]string{name: version}}
			checks := 0
			m.Minters = map[string]TypeMinter{"google-session": {
				Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					if req.Check {
						checks++
					}
					return minter.Mint(ctx, req)
				},
				Metadata: minter.Metadata,
			}}
			principal := fixturePrincipal(t, m, enrollmentID)
			if row.kind == "session" {
				legacy, err := m.Create(t.Context(), principal, signRequestFor(t, m, requester, 300, plainName), "Caller-Supplied")
				if err != nil || legacy.State != "denied" {
					t.Fatalf("existing secret gives state %s and error %v, want denied for the person's session", legacy.State, err)
				}
				unprovedID, unprovedKey := insertEnrollment(t, m.Store, "session", "unproved-vm", new("ada@example.com"), new(fixtureService), nil)
				if _, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set host='acme-dev/us-central1-a/example-box'
					where id = (select launcher_credential_id from enrollments where id=$1)`, unprovedID); err != nil {
					t.Fatal(err)
				}
				unproved, err := m.Create(t.Context(), fixturePrincipal(t, m, unprovedID), signRequestFor(t, m, unprovedKey, 300, name), "Caller-Supplied")
				if err != nil || unproved.State != "denied" || unproved.GrantID != nil || checks != 0 || len(kms.Asked()) != 0 {
					t.Fatalf("Create without verified VM actor returned state %s and error %v, with %d checks and %d signatures", unproved.State, err, checks, len(kms.Asked()))
				}
				otherID, otherKey := insertEnrollment(t, m.Store, "session", "other-service-vm", new("ada@example.com"), new("other-service"), nil)
				if _, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set subject=$2, host=$3
					where id = (select launcher_credential_id from enrollments where id=$1)`, otherID,
					google.PersonSubject("ada@example.com", account, "other-key"), "acme-dev/us-central1-a/example-box"); err != nil {
					t.Fatal(err)
				}
				other, err := m.Create(t.Context(), fixturePrincipal(t, m, otherID), signRequestFor(t, m, otherKey, 300, name), "Caller-Supplied")
				if err != nil || other.State != "denied" || other.GrantID != nil || checks != 0 || len(kms.Asked()) != 0 {
					t.Fatalf("Create under a service the VM's account is not listed for returned state %s and error %v, with %d checks and %d signatures", other.State, err, checks, len(kms.Asked()))
				}
			}
			minter.KeyVersions[name] = strings.TrimSuffix(version, "1") + "2"
			mismatched, err := m.Create(t.Context(), principal, signRequestFor(t, m, requester, 300, name), "Caller-Supplied")
			if class := secrets.MintErrorClass(err); class != "binding" || mismatched.GrantID != nil || checks != 1 || len(kms.Asked()) != 0 {
				t.Fatalf("Create with wrong key version returned class %s and grant %t, with %d checks and %d signatures", class, mismatched.GrantID != nil, checks, len(kms.Asked()))
			}
			minter.KeyVersions[name] = version
			request, err := m.Create(t.Context(), principal, signRequestFor(t, m, requester, 300, name), "Caller-Supplied")
			if err != nil || request.GrantID == nil || request.State != "granted" {
				t.Fatalf("Create returned state %s and error %v, want granted", request.State, err)
			}
			if calls := len(kms.Asked()); checks != 2 || calls != 0 {
				t.Fatalf("the two Create calls made %d checks and %d signatures, want two checks and zero signatures", checks, calls)
			}
			release, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			if err != nil {
				t.Fatal(err)
			}
			parts := strings.Split(release.Values[name], ".")
			if len(parts) != 3 || len(kms.Asked()) != 1 {
				t.Fatal("release did not return one signed assertion")
			}
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			var claims struct {
				Subject string `json:"sub"`
				Account string `json:"account"`
				Expiry  int64  `json:"exp"`
			}
			if err != nil || json.Unmarshal(payload, &claims) != nil {
				t.Fatal("invalid assertion claims")
			}
			if release.Expires == nil || claims.Subject != row.subject || claims.Account != row.runtime || claims.Expiry != release.Expires.Unix() {
				t.Fatalf("claims = %+v, grant ends %v, want subject %s, account %s and grant expiry", claims, release.Expires, row.subject, row.runtime)
			}
			secret.Value = strings.Replace(value, `["dev-box-acme-dev","legion-acme-dev-worker"]`, `["dev-box-other-dev"]`, 1)
			retag(t, m, secret)
			refused, err := m.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			if class := secrets.MintErrorClass(err); class != "refused" || refused.Values != nil || len(kms.Asked()) != 1 {
				t.Fatalf("release after the policy changes projects returned class %s and values %t, with %d total signatures", class, refused.Values != nil, len(kms.Asked()))
			}
			if row.kind == "session" {
				const approvalName = "GOOGLE_APPROVAL"
				waiting := policytest.TypeSecret(approvalName, otherPerson, policy.TierAgent, policy.TypeGoogleSession, value)
				waiting.Tags[policy.TagRequesters] = fixtureService
				retag(t, m, waiting)
				minter.KeyVersions[approvalName] = version
				pending, err := m.Create(t.Context(), principal, signRequestFor(t, m, requester, 300, approvalName), "Caller-Supplied")
				if err != nil || pending.RecordID == nil || pending.State != "pending" {
					t.Fatalf("Create with another owner returned state %s and error %v, want pending", pending.State, err)
				}
				approved, err := m.ApplyDecision(t.Context(), *pending.RecordID, true, otherPerson)
				if err != nil || approved.GrantID == "" {
					t.Fatalf("the owner's approval returned grant %q with error %v, want the verified VM's grant", approved.GrantID, err)
				}
			}
		})
	}
}

// A session can keep its name and its grants when it moves from a VM into its person's pod, but the pod
// proves no service. Controls: sign for the runtime that the grant was made on, and the pod gets an
// assertion; admit the pod by the VM's service, and the first row's grant stays live.
func TestAGoogleSessionGrantThatMovesToItsPersonsPodSignsNothingThere(t *testing.T) {
	t.Parallel()
	const (
		name       = "GOOGLE_TEST_SESSION"
		account    = "fleet@acme-dev.iam.gserviceaccount.com"
		roster     = "engineering@example.com"
		centralURL = "https://central.issuer.example"
		session    = "019a0000-0000-7000-8000-0000000000aa"
	)
	for _, row := range []struct {
		name, requesters string
		want             error
		ended            bool
	}{
		{"the list names the service alone", fixtureService, errRequesterNotListed, true},
		{"the list names the person too", fixtureOperator + " " + fixtureService, secrets.ErrMintRefused, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			m, _, _ := newPersonPodFixture(t)
			m.Issuers = []oidc.NamedIssuer{{Name: "central", URL: centralURL}}
			directory := groupstest.New()
			directory.Set(roster, fixtureOperator)
			m.Persons.Persons = &podperson.Persons{
				Issuer: "central", Rosters: map[string]string{"engineering": roster}, Domain: "example.com", Groups: directory,
			}
			registry := registryOf(t, nil, []google.GoogleEntry{{Account: account, Service: fixtureService}})
			m.Subjects, m.Exchange = registry, registry.Policy()

			secret := policytest.TypeSecret(name, policy.OwnerShared, policy.TierAgent, policy.TypeGoogleSession,
				strings.Replace(policytest.TypeValue(policy.TypeGoogleSession), `"fleet"`, `"`+fixtureService+`"`, 1))
			secret.Tags[policy.TagRequesters] = row.requesters
			retag(t, m, secret)
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				t.Fatal(err)
			}
			kms := kmssigntest.Start(t)
			kms.AddVersion(policytest.FixtureGoogleSessionKeyVersion, key)
			minter := secrets.GoogleSession{
				Signers: kms.Client(), PersonDomain: "example.com",
				KeyVersions: map[string]string{name: policytest.FixtureGoogleSessionKeyVersion},
			}
			m.Minters = map[string]TypeMinter{policy.TypeGoogleSession: {Mint: minter.Mint, Metadata: minter.Metadata}}

			vm, vmKey := insertEnrollment(t, m.Store, "session", "vm-runtime", new(fixtureOperator), new(fixtureService), nil)
			if _, err := m.Store.Pool.Exec(ctx, `update launcher_credentials set subject=$2, host='acme-dev/us-central1-a/example-box'
				where id = (select launcher_credential_id from enrollments where id=$1)`, vm, google.PersonSubject(fixtureOperator, account, "key")); err != nil {
				t.Fatal(err)
			}
			personsPod := personPod{person: fixtureOperator, service: podperson.LoginService, account: "system:serviceaccount:engineering:agent-session"}
			pod, _ := personsPod.enrollAs(t, m.Store, "verified-pod-uid", centralURL)
			for _, id := range []string{vm, pod} {
				if _, err := m.Store.Pool.Exec(ctx, `update enrollments set session_id=$2, carry_principal=$3 where id=$1`,
					id, session, exchange.PersonPrincipal(fixtureOperator)); err != nil {
					t.Fatal(err)
				}
			}

			request, err := m.Create(ctx, fixturePrincipal(t, m, vm), signRequestFor(t, m, vmKey, 300, name), "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create on the VM returned state %s and error %v, want granted", request.State, err)
			}
			if released, err := m.Values(ctx, *request.GrantID, vm, ReleaseCall{}); err != nil || released.Values[name] == "" || len(kms.Asked()) != 1 {
				t.Fatalf("release on the VM returned error %v, with %d signatures, want one signed assertion", err, len(kms.Asked()))
			}

			moveSession(t, m, vm, pod)
			released, err := m.Values(ctx, *request.GrantID, pod, ReleaseCall{})
			if !errors.Is(err, row.want) || released.Values != nil || len(kms.Asked()) != 1 {
				t.Fatalf("release in the person's pod returned error %v and values %t, with %d total signatures, want %v and the VM's one signature",
					err, released.Values != nil, len(kms.Asked()), row.want)
			}
			var ended bool
			if err := m.Store.Pool.QueryRow(ctx, `select revoked_at is not null from grants where id=$1`, *request.GrantID).Scan(&ended); err != nil {
				t.Fatal(err)
			}
			if ended != row.ended {
				t.Fatalf("the grant ended = %t, want %t", ended, row.ended)
			}
		})
	}
}

// otherCloud claims every subject for the account that Google's provider lists, and proves no
// Google Cloud project.
type otherCloud struct {
	identity.LauncherProvider
	account string
}

func (otherCloud) Kind() identity.Kind              { return "other-cloud" }
func (otherCloud) TokenTypes() []identity.TokenType { return nil }
func (otherCloud) Listings() []exchange.Listing     { return nil }
func (o otherCloud) ReadSubject(string) (identity.Subject, bool) {
	return identity.Subject{Kind: identity.SubjectMachine, Account: identity.Account{Kind: "other-cloud", Address: o.account}, Principal: google.Principal(o.account)}, true
}

// The session row of TestGoogleSessionCreateAndRelease proves a grant is denied; this names what
// denied it. Every row's account is listed for the fixture service, so an empty answer rests on
// the row's own difference. Controls: drop `listing.Service == *e.Service`, and the unlisted
// service is answered; take the project from RuntimeID, and the caller chooses it; read the host
// without the subject, and a VM's session is answered for another VM's project; drop the nil
// check, and a broker with no registry panics.
func TestGoogleSessionRuntimeIsTheVMThatItsCredentialProves(t *testing.T) {
	t.Parallel()
	const (
		account   = "fleet@acme-dev.iam.gserviceaccount.com"
		acmeHost  = "acme-dev/us-central1-a/example-box"
		otherHost = "other-dev/us-central1-a/example-box"
	)
	registry := registryOf(t, nil, []google.GoogleEntry{{Account: account, Service: fixtureService}})
	withoutGoogle, err := identity.NewRegistry(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	withOther, err := identity.NewRegistry([]identity.Provider{otherCloud{account: account}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	signIn := google.PersonSubject("ada@example.com", account, "key")
	machineIn := func(project string) string {
		return google.MachineSubject(google.Identity{Account: account, Compute: google.ComputeEngine{Project: project, Zone: "us-central1-a", Instance: "example-box", InstanceID: "1"}}, "key")
	}
	for _, row := range []struct {
		name                            string
		subjects                        identity.Subjects
		subject, host, runtime, service string
		wantService, wantAccount        string
	}{
		{"a person signed in on the VM", registry, signIn, acmeHost, "", fixtureService, fixtureService, "dev-box-acme-dev"},
		{"the VM's own session", registry, machineIn("acme-dev"), acmeHost, "", fixtureService, fixtureService, "dev-box-acme-dev"},
		{"a caller that names another VM as its runtime", registry, signIn, acmeHost, otherHost, fixtureService, fixtureService, "dev-box-acme-dev"},
		{"a VM of another project", registry, signIn, otherHost, acmeHost, fixtureService, fixtureService, "dev-box-other-dev"},
		{"another VM's host beside a VM's subject", registry, machineIn("other-dev"), acmeHost, "", fixtureService, "", ""},
		{"a service its account is not listed for", registry, signIn, acmeHost, "", "other-service", "", ""},
		{"a credential that proved no VM", registry, signIn, account, "", fixtureService, "", ""},
		{"a subject of another provider", withOther, signIn, acmeHost, "", fixtureService, "", ""},
		{"a broker with no Google provider", withoutGoogle, signIn, acmeHost, "", fixtureService, "", ""},
		{"a broker with no registry", nil, signIn, acmeHost, "", fixtureService, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := &Machine{Subjects: row.subjects, Exchange: registry.Policy()}
			e := enrollmentRow{Kind: "session", Subject: &row.subject, Service: &row.service, Host: &row.host, RuntimeID: row.runtime}
			if service, account := m.googleSessionRuntime(nil, e); service != row.wantService || account != row.wantAccount {
				t.Fatalf("googleSessionRuntime = %q, %q; want %q, %q", service, account, row.wantService, row.wantAccount)
			}
		})
	}
}

func TestGoogleSessionVersionConfirmationUsesTheCapturedMachineBinding(t *testing.T) {
	t.Parallel()
	const name = "GOOGLE_VM_SESSION"
	const account = "fleet@acme-dev.iam.gserviceaccount.com"
	m, _, _, _ := newFixture(t)
	registry := registryOf(t, nil, []google.GoogleEntry{{Account: account, Service: fixtureService}})
	m.Subjects, m.Exchange = registry, registry.Policy()
	enrollmentID, _ := insertEnrollment(t, m.Store, "session", "verified-vm", new(fixtureOperator), new(fixtureService), nil)
	if _, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set subject=$2, host='acme-dev/us-central1-a/example-box'
		where id = (select launcher_credential_id from enrollments where id=$1)`, enrollmentID, google.PersonSubject(fixtureOperator, account, "key")); err != nil {
		t.Fatal(err)
	}

	local := fixtureStore(m)
	value := strings.Replace(policytest.TypeValue(policy.TypeGoogleSession), `"fleet"`, `"`+fixtureService+`"`, 1)
	secret := policytest.TypeSecret(name, policy.OwnerShared, policy.TierAgent, policy.TypeGoogleSession, value)
	secret.Tags[policy.TagRequesters] = fixtureService
	local.Put(secret)
	file := policytest.ProfilesFile()
	loader := fenceLoader(t, local, policytest.NextGeneration(t, m.Policy, file))
	loader.Attribution.Machines = map[string]string{account: fixtureService}
	rebind(t, m, loader)
	captured := m.live()
	if allowed, err := m.MayConfirmSecretVersion(t.Context(), enrollmentID, captured, []string{name}); err != nil || !allowed {
		t.Fatalf("confirm under the original binding = %t, %v; want allowed", allowed, err)
	}

	loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, file), fixtureService)
	loader.Attribution.Machines = map[string]string{}
	rebind(t, m, loader)
	active := m.live()
	if got, want := active.Head.ProfileGeneration, captured.Head.ProfileGeneration+1; got != want {
		t.Fatalf("the new policy serves generation %d; want %d", got, want)
	}
	if allowed, err := m.MayConfirmSecretVersion(t.Context(), enrollmentID, active, []string{name}); err != nil || allowed {
		t.Fatalf("confirm after the binding was removed = %t, %v; want denied", allowed, err)
	}
	if allowed, err := m.MayConfirmSecretVersion(t.Context(), enrollmentID, captured, []string{name}); err != nil || !allowed {
		t.Fatalf("confirm under the policy captured before the switch = %t, %v; want allowed", allowed, err)
	}
}

// A pod's slug is its service account's name, which whoever creates the account chooses. Control:
// drop the prefix check, and a pod asserts the account of a VM's project.
func TestAPodNamedLikeAVMProvesNoGoogleSessionRuntime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, wantService, wantAccount string }{
		{"legion-acme-dev-worker", fixtureService, "legion-acme-dev-worker"},
		{"dev-box-acme-dev", "", ""},
	} {
		subject, service := "system:serviceaccount:legion:"+row.name, fixtureService
		m := &Machine{ServicesByAccount: map[string]string{subject: fixtureService}}
		if service, account := m.googleSessionRuntime(nil, enrollmentRow{Kind: "pod", Subject: &subject, Service: &service}); service != row.wantService || account != row.wantAccount {
			t.Errorf("%s: googleSessionRuntime = %q, %q; want %q, %q", row.name, service, account, row.wantService, row.wantAccount)
		}
	}
}

// TestTheAuditNamesTheServiceThatAdmittedAGoogleSession: a google-session secret's list admits a
// person by the service of the VM they are signed in on. The request.created row, its grant-log
// line and the route's event name that service beside the person, and apart from `service`, since
// the person acts for none. A request for no google-session secret names no such service, whatever
// its session's runtime proves. Controls: record it for every request, and the ordinary rows name
// it; record it as `service`, and the person's rows claim one; leave it out of the line or of the
// route's read, and the two disagree.
// If this test fails because it is brittle, delete it.
func TestTheAuditNamesTheServiceThatAdmittedAGoogleSession(t *testing.T) {
	t.Parallel()
	const (
		session, ordinary = "GOOGLE_TEST_SESSION", "PLAIN_SHARED"
		person            = "ada@example.com"
		account           = "fleet@acme-dev.iam.gserviceaccount.com"
		podAccount        = "system:serviceaccount:legion:legion-acme-dev-worker"
	)
	m, _, _, _ := newFixture(t)
	capture := captureRecords(m)
	registry := registryOf(t, nil, []google.GoogleEntry{{Account: account, Service: fixtureService}})
	m.Subjects, m.Exchange = registry, registry.Policy()
	m.ServicesByAccount[podAccount] = fixtureService
	listed := policytest.TypeSecret(session, policy.OwnerShared, policy.TierAgent, policy.TypeGoogleSession, policytest.TypeValue(policy.TypeGoogleSession))
	listed.Tags[policy.TagRequesters] = fixtureService
	retag(t, m, listed, policytest.Secret(ordinary, policy.OwnerShared, policy.TierAgent, "v"))
	m.Minters = map[string]TypeMinter{policy.TypeGoogleSession: {
		Mint: secrets.GoogleSession{KeyVersions: map[string]string{session: policytest.FixtureGoogleSessionKeyVersion}}.Mint,
	}}
	onVM, onVMKey := insertEnrollment(t, m.Store, "session", "caller-runtime", new(person), new(fixtureService), nil)
	if _, err := m.Store.Pool.Exec(t.Context(), `update launcher_credentials set subject=$2, host='acme-dev/us-central1-a/example-box'
		where id = (select launcher_credential_id from enrollments where id=$1)`, onVM, google.PersonSubject(person, account, "key")); err != nil {
		t.Fatal(err)
	}
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, podAccount, "verified-pod-uid")
	since := time.Now().Add(-time.Hour)
	for _, row := range []struct {
		name, enrollment         string
		key                      *ecdsa.PrivateKey
		names                    []string
		person, service, runtime any
	}{
		{"a person on the service's VM, an ordinary secret alone", onVM, onVMKey, []string{ordinary}, person, nil, nil},
		{"that person, a google-session secret", onVM, onVMKey, []string{session}, person, nil, fixtureService},
		{"that person, both", onVM, onVMKey, []string{ordinary, session}, person, nil, fixtureService},
		{"the service's pod, an ordinary secret alone", pod, podKey, []string{ordinary}, nil, fixtureService, nil},
		{"the service's pod, a google-session secret", pod, podKey, []string{session}, nil, fixtureService, fixtureService},
	} {
		request, err := m.Create(t.Context(), fixturePrincipal(t, m, row.enrollment), signRequestFor(t, m, row.key, 300, row.names...), "")
		if err != nil || request.State != "granted" {
			t.Fatalf("%s: Create = %+v, %v; want granted", row.name, request, err)
		}
		line := lineFor(t, loggedLines(t, capture, store.GrantLogMessage), "request.created", request.ID)
		event := eventFor(t, readGrantLog(t, m, since), "request.created", request.ID)
		var stored map[string]any
		if err := json.Unmarshal(event.Raw, &stored); err != nil {
			t.Fatalf("%s: decode the audit row's detail: %v", row.name, err)
		}
		route := routeLine(t, &logtest.Recorder{}, event)
		for _, said := range []struct {
			where  string
			fields map[string]any
		}{{"the audit row", stored}, {"the line", line.attrs}, {"the route's event", route.attrs}} {
			if said.fields["person"] != row.person || said.fields["service"] != row.service || said.fields["google_session_service"] != row.runtime {
				t.Errorf("%s: %s names person %v, service %v and google_session_service %v; want %v, %v and %v", row.name, said.where,
					said.fields["person"], said.fields["service"], said.fields["google_session_service"], row.person, row.service, row.runtime)
			}
		}
	}
}
