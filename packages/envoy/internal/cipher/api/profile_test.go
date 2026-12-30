package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const gitHubAppFieldRemoved = "github_app was removed: name a profile and narrow it with --target ACCOUNT[/REPOSITORY]"

type profileServer struct {
	*testServer
	key          *ecdsa.PrivateKey
	enrollmentID string

	mu     sync.Mutex
	minted []secrets.MintRequest
	mint   func(secrets.MintRequest) (secrets.Minted, error)
}

func newProfileServer(t *testing.T, mint func(secrets.MintRequest) (secrets.Minted, error)) *profileServer {
	t.Helper()
	return newProfileServerOf(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY"), policytest.AppProfile("HUMAN_APP_KEY")), mint, appSources(), "APP_KEY", "HUMAN_APP_KEY")
}

func appSources() []memory.Secret {
	return []memory.Secret{
		policytest.TypeSecret("APP_KEY", testApprover, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.TypeSecret("HUMAN_APP_KEY", testApprover, policy.TierHuman, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
	}
}

func newProfileServerOf(t *testing.T, file string, mint func(secrets.MintRequest) (secrets.Minted, error), sources []memory.Secret, reread ...string) *profileServer {
	t.Helper()
	return newProfileServerAdjusted(t, file, mint, sources, func(*api.Deps) {}, reread...)
}

func newProfileServerAdjusted(t *testing.T, file string, mint func(secrets.MintRequest) (secrets.Minted, error), sources []memory.Secret, adjust func(*api.Deps), reread ...string) *profileServer {
	t.Helper()
	s := &profileServer{mint: mint}
	s.testServer = newProfiledTestServer(t, file, func(d *api.Deps) {
		adjust(d)
		d.Machine.Minters = map[string]requests.TypeMinter{
			policy.TypeGitHubApp: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
				s.mu.Lock()
				s.minted = append(s.minted, req)
				mint := s.mint
				s.mu.Unlock()
				return mint(req)
			}},
		}
	})
	for _, source := range sources {
		s.Secrets.Put(source)
	}
	for _, name := range reread {
		if status, body := s.sessionReread(t, name); status != http.StatusOK {
			t.Fatalf("reread %s = %d %s", name, status, body)
		}
	}
	s.enrollmentID, s.key = s.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	return s
}

func (s *profileServer) setMint(mint func(secrets.MintRequest) (secrets.Minted, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mint = mint
}

func refusing(err error) func(secrets.MintRequest) (secrets.Minted, error) {
	return func(secrets.MintRequest) (secrets.Minted, error) { return secrets.Minted{}, err }
}

func (s *profileServer) take() []secrets.MintRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	minted := s.minted
	s.minted = nil
	return minted
}

func (s *profileServer) request(t *testing.T, name string, body map[string]any) (int, []byte) {
	t.Helper()
	if _, set := body["request"]; !set {
		body["request"] = signAgentSecretRequest(t, s.key, s.URL, "read the App key", name)
	}
	return s.session(t, s.key, s.enrollmentID, http.MethodPost, "/v1/requests", body)
}

// roleSession is a broker serving the role profiles of a profiles file, from the sources it was
// given, to one Legion pod whose role step its enrolling daemon sets. Its GitHub App minter
// records each call, each of which is a GitHub request; its github-installations minter reads
// the stored tokens and asks GitHub nothing.
type roleSession struct {
	*testServer
	machine        *requests.Machine
	local          *memory.Store
	app            *gitHubAppFieldServer
	id, daemon     string
	key, daemonKey *ecdsa.PrivateKey
}

const roleInstallations = "ROLE_INSTALLATIONS"

func roleProfile(name, source, role, contents, maxGrant string) string {
	return fmt.Sprintf(`{"name":%q,"source":%q,"tier":"agent","requesters":["legion-daemon"],"sessionPrincipal":{"role":%q},"github":{"accounts":["acme"],"permissions":{"contents":%q,"metadata":"read"},"value":"installations"},"proxy":{"hosts":["api.github.com","uploads.github.com"],"headers":["Authorization"]},"maxGrant":%q}`, name, source, role, contents, maxGrant)
}

func roleSource(name, secretType string) memory.Secret {
	return policytest.TypeSecret(name, policy.OwnerShared, policy.TierAgent, secretType, policytest.TypeValue(secretType))
}

func newRoleSession(t *testing.T, profiles string, sources ...memory.Secret) *roleSession {
	t.Helper()
	r := &roleSession{}
	r.testServer = newTestServerWith(t, func(d *api.Deps) {
		r.machine = d.Machine
		r.local = d.Machine.Secrets.(*memory.Store)
		for _, source := range sources {
			r.local.Put(source)
		}
		cur := policytest.Roll(t, d.Machine.Policy, r.local, d.Machine.Store, profiles, "legion-daemon")
		d.Policy, d.Machine.Policy, d.MachineLogin.Policy = cur, cur, cur
		d.Machine.ServicesByAccount = map[string]string{workerAccount: "legion-daemon"}
		d.Machine.GitHubAppFieldRequesters = []string{"legion-daemon"}
		d.Machine.GitHubAppFieldSecrets = []string{"APP_KEY"}
		r.app = configureGitHubSessionTestAirlock(d)
	})
	r.daemon, r.daemonKey = r.mintServiceLauncherCredential(t)
	podUID := uuid.NewString()
	r.key = newSigningKey(t)
	status, body := r.launcher(t, r.daemonKey, r.daemon, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": podUID, "slot": "tester-g1", "thumbprint": thumbprintOf(t, r.key),
		"pod_token": r.podToken(t, workerAccount, podUID), "claim": "legion-example-example-1-tester",
	})
	if status != http.StatusCreated {
		t.Fatalf("enroll pod = %d %s, want 201", status, body)
	}
	r.id = decode[wireEnrolled](t, body).EnrollmentID
	return r
}

func (r *roleSession) update(t *testing.T, step, previous, role string, active bool) {
	t.Helper()
	body := map[string]any{"step": step, "previous_step": previous, "role": role, "active": active}
	if active {
		body["app_id"] = 123456
	}
	if status, got := r.launcher(t, r.daemonKey, r.daemon, http.MethodPut, "/v1/enrollments/"+r.id+"/github-role-step", body); status != http.StatusNoContent {
		t.Fatalf("update GitHub role step = %d %s, want 204", status, got)
	}
}

func (r *roleSession) request(t *testing.T, name string) (int, []byte) {
	t.Helper()
	return r.session(t, r.key, r.id, http.MethodPost, "/v1/requests", map[string]any{
		"request": signAgentSecretRequest(t, r.key, r.URL, "open the GitHub session socket", name),
	})
}

func (r *roleSession) refuse(t *testing.T, name, code string) {
	t.Helper()
	if status, body := r.request(t, name); status != http.StatusForbidden || decode[wireError](t, body).Code != code {
		t.Fatalf("request %s = %d %s, want 403 %s", name, status, body, code)
	}
}

// appCalls is how many tokens the GitHub App minter minted and how many metadata reads it
// answered: GitHub's POST /app/installations/{id}/access_tokens and GET /app/installations.
func (r *roleSession) appCalls() (minted, read int) {
	r.app.mu.Lock()
	defer r.app.mu.Unlock()
	return len(r.app.minted), len(r.app.read)
}

// earlierGrant writes a live grant of the role profile name under step, and the placeholder its
// release would have written, as a broker that served a role profile of any source wrote them,
// and answers the grant and that placeholder, its proxy password.
func (r *roleSession) earlierGrant(t *testing.T, name, step string) (grantID, password string) {
	t.Helper()
	set := r.machine.Policy.Get()
	served := set.Secrets[name]
	if served.Profile == nil || served.Profile.SessionPrincipal == nil {
		t.Fatalf("the policy serves %s as %+v (refused: %+v), want a role profile", name, served, set.Refused)
	}
	kind, err := json.Marshal(map[string]any{"hosts": []string{"api.github.com", "uploads.github.com"}, "headers": []string{"Authorization"}, "sessionBound": true})
	if err != nil {
		t.Fatal(err)
	}
	if password, err = placeholder.Mint(placeholder.Prefix); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.Pool.QueryRow(t.Context(), `with request as (
			insert into requests (id, enrollment_id, reason, state, rules_version, lifetime_seconds, decided_at, github_role_step)
			values (gen_random_uuid(), $1::uuid, 'Use GitHub through the session socket', 'granted', $2, 300, now(), $3) returning id
		), secret as (
			insert into request_secrets (request_id, name, decision, source, airlock_digest, airlock_kind)
			select id, $4, $5, $6, $7, $8::jsonb from request
		), granted as (
			insert into grants (id, request_id, enrollment_id, expires_at)
			select gen_random_uuid(), id, $1::uuid, now() + interval '5 minutes' from request returning id
		), held as (
			insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
			select $9, $10, id, $4, $11, now() + interval '5 minutes' from granted
		)
		select id from granted`,
		r.id, set.Version, step, name, policy.Automatic, served.Source, served.ProfileDigest, string(kind),
		placeholder.Hash(password), password, requests.GitHubSlot("acme")).Scan(&grantID); err != nil {
		t.Fatalf("write the earlier grant of %s: %v", name, err)
	}
	return grantID, password
}

func TestGitHubSessionRequiresTheDaemonRecordedApp(t *testing.T) {
	t.Parallel()
	const profile = "WIDGETS_REVIEW_SESSION"
	for _, tc := range []struct {
		name       string
		sourceApp  int64
		stepApp    int64
		wantServed bool
	}{
		{name: "no App on either side"},
		{name: "older daemon", sourceApp: 123456},
		{name: "older source", stepApp: 123456},
		{name: "implement App for a review step", sourceApp: 123457, stepApp: 123456},
		{name: "review App for a review step", sourceApp: 123456, stepApp: 123456, wantServed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := roleInstallationsOf(tc.sourceApp)
			r := newRoleSession(t, policytest.ProfilesFile(roleProfile(profile, roleInstallations, "reviewer", "read", "5m")), source)
			var storedCalls atomic.Int64
			stored := r.machine.Minters[policy.TypeGitHubInstallations]
			r.machine.Minters[policy.TypeGitHubInstallations] = requests.TypeMinter{
				Mint: func(ctx context.Context, req secrets.MintRequest) (secrets.Minted, error) {
					storedCalls.Add(1)
					return stored.Mint(ctx, req)
				},
				Metadata: func(ctx context.Context, req secrets.MintRequest) (secrets.Metadata, error) {
					storedCalls.Add(1)
					return stored.Metadata(ctx, req)
				},
			}
			body := map[string]any{"step": "review", "role": "reviewer", "active": true}
			if tc.stepApp != 0 {
				body["app_id"] = tc.stepApp
			}
			path := "/v1/enrollments/" + r.id + "/github-role-step"
			if status, reply := r.launcher(t, r.daemonKey, r.daemon, http.MethodPut, path, body); status != http.StatusNoContent {
				t.Fatalf("record the review step = %d %s, want 204", status, reply)
			}
			if !tc.wantServed {
				r.refuse(t, "GITHUB_SESSION", "GITHUB_SESSION_PROFILE_ABSENT")
				if calls := storedCalls.Load(); calls != 0 {
					t.Errorf("refusing the session touched the stored token minter %d times, want none", calls)
				}
				if rows := r.column(t, "select id::text from requests where enrollment_id=$1", r.id); len(rows) != 0 {
					t.Errorf("refusing the session wrote %d requests, want none", len(rows))
				}
			} else {
				status, reply := r.request(t, "GITHUB_SESSION")
				if status != http.StatusCreated && status != http.StatusOK {
					t.Fatalf("request with matching Apps = %d %s, want a grant", status, reply)
				}
				created := decode[wireCreateRequestResponse](t, reply)
				if created.GrantID == nil || created.State != "granted" {
					t.Fatalf("request with matching Apps = %s, want a grant", reply)
				}
				password := releasedGitHubSessionPlaceholder(t, r.testServer, r.machine, r.key, r.id, *created.GrantID, profile)
				rotated := roleInstallationsOf(123456)
				rotated.Value = strings.Replace(rotated.Value, "fixture-token-acme", "rotated-token-acme", 1)
				r.local.Put(rotated)
				if err := r.machine.Policy.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if values, _, err := r.machine.AirlockValues(t.Context(), *created.GrantID); err != nil || values[profile].Slots[requests.GitHubSlot("acme")] != "rotated-token-acme" {
					t.Fatalf("same-App rotation = %d values, %v; want the new token", len(values), err)
				}
				replacement := roleInstallationsOf(123457)
				r.local.Put(replacement)
				before := storedCalls.Load()
				r.refuse(t, "GITHUB_SESSION", "GITHUB_SESSION_PROFILE_ABSENT")
				if values, _, err := r.machine.AirlockValues(t.Context(), *created.GrantID); !errors.Is(err, requests.ErrGrantNotLive) {
					t.Errorf("use after the store changed Apps = %d values, %v; want GRANT_NOT_LIVE", len(values), err)
				}
				if calls := storedCalls.Load() - before; calls != 0 {
					t.Errorf("the App change touched the stored token minter %d times, want none", calls)
				}
				if err := r.machine.Policy.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := r.machine.AirlockConnection(t.Context(), password); !errors.Is(err, requests.ErrGrantNotLive) {
					t.Errorf("proxy connection after the new App was loaded = %v, want GRANT_NOT_LIVE", err)
				}
				r.refuse(t, "GITHUB_SESSION", "GITHUB_SESSION_PROFILE_ABSENT")
				r.local.Put(rotated)
				if err := r.machine.Policy.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := r.Store.Pool.Exec(t.Context(), `update github_role_steps set step='legacy-successor' where enrollment_id=$1`, r.id); err != nil {
					t.Fatalf("replace the step using the earlier broker's columns: %v", err)
				}
				r.refuse(t, "GITHUB_SESSION", "GITHUB_SESSION_PROFILE_ABSENT")
			}
			if minted, read := r.appCalls(); minted != 0 || read != 0 {
				t.Errorf("asked the GitHub App minter for %d tokens and %d metadata reads, want none", minted, read)
			}
		})
	}
}

func roleInstallationsOf(appID int64) memory.Secret {
	source := roleSource(roleInstallations, policy.TypeGitHubInstallations)
	if appID != 0 {
		source.Value = fmt.Sprintf(`{"app_id":%d,%s`, appID, strings.TrimPrefix(source.Value, "{"))
	}
	return source
}

func TestGitHubSessionPicksOnlyTheDaemonRecordedRole(t *testing.T) {
	t.Parallel()
	tester := "WIDGETS_TEST_SESSION"
	reviewer := "WIDGETS_REVIEW_SESSION"
	r := newRoleSession(t, policytest.ProfilesFile(roleProfile(tester, roleInstallations, "tester", "read", "5m500ms"), roleProfile(reviewer, roleInstallations, "reviewer", "write", "24h")),
		roleInstallationsOf(123456))
	grant := func(profile string, lifetime time.Duration) string {
		t.Helper()
		status, body := r.request(t, "GITHUB_SESSION")
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("request the GitHub session = %d %s, want grant", status, body)
		}
		created := decode[wireCreateRequestResponse](t, body)
		if created.GrantID == nil || created.State != "granted" {
			t.Fatalf("role session request = %s, want granted", body)
		}
		if got := r.column(t, "select name from request_secrets where request_id=$1", created.RequestID); !reflect.DeepEqual(got, []string{profile}) {
			t.Fatalf("selected profiles = %q, want [%s]", got, profile)
		}
		var grantedAt, expiresAt time.Time
		if err := r.Store.Pool.QueryRow(t.Context(), `select created_at, expires_at from grants where id=$1`, *created.GrantID).
			Scan(&grantedAt, &expiresAt); err != nil {
			t.Fatalf("read the %s grant's expiry: %v", profile, err)
		}
		if got := expiresAt.Sub(grantedAt); got != lifetime {
			t.Fatalf("role profile %s grant lifetime = %v, want %v", profile, got, lifetime)
		}
		return *created.GrantID
	}
	open := func(grantID, name string) string {
		t.Helper()
		return releasedGitHubSessionPlaceholder(t, r.testServer, r.machine, r.key, r.id, grantID, name)
	}
	requireClosed := func(password string) {
		t.Helper()
		if conn, err := r.machine.AirlockConnection(t.Context(), password); !errors.Is(err, requests.ErrGrantNotLive) {
			t.Fatalf("previous GitHub session opened Airlock: %+v, %v; want GRANT_NOT_LIVE", conn, err)
		}
	}
	r.refuse(t, "GITHUB_SESSION", "GITHUB_ROLE_STEP_REQUIRED")
	r.update(t, "N", "", "tester", true)
	r.refuse(t, reviewer, "GITHUB_ROLE_STEP_REQUIRED")
	r.refuse(t, tester, "GITHUB_ROLE_STEP_REQUIRED")
	signed, err := record.Sign(r.key, r.URL, []record.AuthorizationDetail{{
		Type: record.KindAgentSecret, Identifier: "GITHUB_SESSION", Actions: []string{"inject"},
		Locations: []string{"https://github.com/acme/widgets"},
	}}, "open a targeted GitHub session", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, body := r.session(t, r.key, r.id, http.MethodPost, "/v1/requests", map[string]any{"request": signed}); status != http.StatusForbidden {
		t.Fatalf("targeted session = %d %s, want refusal", status, body)
	}
	old := grant(tester, 5*time.Minute)
	if reused := grant(tester, 5*time.Minute); reused != old {
		t.Fatalf("the current step did not reuse its grant: %s, want %s", reused, old)
	}
	tooLong := 301
	signed, err = record.Sign(r.key, r.URL, []record.AuthorizationDetail{{
		Type: record.KindAgentSecret, Identifier: "GITHUB_SESSION", Actions: []string{"inject"},
	}}, "explicitly ask for a longer GitHub session", "", &tooLong, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if status, body := r.session(t, r.key, r.id, http.MethodPost, "/v1/requests", map[string]any{"request": signed}); status != http.StatusBadRequest ||
		decode[wireError](t, body).Code != "GRANT_REQUIRES_LIFETIME" {
		t.Fatalf("explicit 301-second request = %d %s, want 400 GRANT_REQUIRES_LIFETIME", status, body)
	}
	password := open(old, tester)
	values, _, err := r.machine.AirlockValues(t.Context(), old)
	if err != nil || values[tester].Slots[requests.GitHubSlot("acme")] != "fixture-token-acme" {
		t.Fatalf("the first call of the role grant = %+v, %v; want the token stored for acme", values, err)
	}
	if grants, err := r.machine.ProxyGrantsOfEnrollment(t.Context(), r.id, "", []string{tester}); err != nil ||
		len(grants) != 1 || grants[0].GrantID != old {
		t.Fatalf("live grant not discoverable through another Airlock connection: %v, %v", grants, err)
	}
	r.update(t, "N+1", "N", "reviewer", true)
	requireClosed(password)
	if grants, err := r.machine.ProxyGrantsOfEnrollment(t.Context(), r.id, "", []string{tester}); err != nil || len(grants) != 0 {
		t.Fatalf("ended grant discovered through another Airlock connection: %v, %v", grants, err)
	}
	if status, body := r.session(t, r.key, r.id, http.MethodPost, "/v1/grants/"+old+"/values", nil); status != http.StatusForbidden || decode[wireError](t, body).Code != "GRANT_NOT_LIVE" {
		t.Fatalf("release the previous role's grant = %d %s, want 403 GRANT_NOT_LIVE", status, body)
	}
	grant(reviewer, 12*time.Hour)
	r.update(t, "N+1", "", "", false)
	r.refuse(t, "GITHUB_SESSION", "GITHUB_ROLE_STEP_REQUIRED")
	r.update(t, "N+2", "N+1", "tester", true)
	currentGrant := grant(tester, 5*time.Minute)
	if currentGrant == old {
		t.Fatal("returning to a role reused its earlier grant")
	}
	currentPassword := open(currentGrant, tester)
	if minted, read := r.appCalls(); minted+read != 0 {
		t.Fatalf("the role sessions asked the GitHub App minter for %d tokens and %d metadata reads, want none", minted, read)
	}
	r.local.Delete(policytest.ID(roleInstallations))
	if err := r.machine.Policy.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireClosed(currentPassword)
	if status, body := r.session(t, r.key, r.id, http.MethodPost, "/v1/grants/"+currentGrant+"/values", nil); status != http.StatusForbidden {
		t.Fatalf("release after its source vanished = %d %s, want refusal", status, body)
	}
	r.refuse(t, "GITHUB_SESSION", "GITHUB_SESSION_PROFILE_ABSENT")
	path := "/v1/enrollments/" + r.id + "/github-role-step"
	if status, body := r.launcher(t, r.daemonKey, r.daemon, http.MethodGet, path, nil); status != http.StatusOK {
		t.Fatalf("read the live enrollment's role = %d %s, want 200", status, body)
	}
	if _, err := r.Store.Pool.Exec(t.Context(), `update enrollments set lease_expires_at = now() - interval '1 hour' where id=$1`, r.id); err != nil {
		t.Fatal(err)
	}
	if status, body := r.launcher(t, r.daemonKey, r.daemon, http.MethodGet, path, nil); status != http.StatusGone ||
		decode[wireError](t, body).Code != "GITHUB_ROLE_ENROLLMENT_ENDED" {
		t.Fatalf("read the ended enrollment's role = %d %s, want 410 GITHUB_ROLE_ENROLLMENT_ENDED", status, body)
	}
}

// TestAnAppKeyRoleProfileIsAbsentAndAsksGitHubNothing: a role profile of a GitHub App key is
// refused GITHUB_SESSION_PROFILE_ABSENT, and a grant of it an earlier broker made is live at no
// release, Airlock connection or first call, so neither asks the App minter anything.
func TestAnAppKeyRoleProfileIsAbsentAndAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	const tester = "WIDGETS_TEST_SESSION"
	r := newRoleSession(t, policytest.ProfilesFile(roleProfile(tester, "APP_KEY", "tester", "read", "5m")),
		roleSource("APP_KEY", policy.TypeGitHubApp))
	r.update(t, "N", "", "tester", true)
	if status, body := r.request(t, "GITHUB_SESSION"); status != http.StatusForbidden || decode[wireError](t, body).Code != "GITHUB_SESSION_PROFILE_ABSENT" {
		t.Errorf("request the App key role's session = %d %s, want 403 GITHUB_SESSION_PROFILE_ABSENT", status, body)
	}
	grantID, password := r.earlierGrant(t, tester, "N")
	if status, body := r.session(t, r.key, r.id, http.MethodPost, "/v1/grants/"+grantID+"/values", nil); status != http.StatusForbidden || decode[wireError](t, body).Code != "GRANT_NOT_LIVE" {
		t.Errorf("release the earlier App key role grant = %d %s, want 403 GRANT_NOT_LIVE", status, body)
	}
	if conn, err := r.machine.AirlockConnection(t.Context(), password); !errors.Is(err, requests.ErrGrantNotLive) {
		t.Errorf("the earlier App key role grant opened Airlock: %+v, %v; want GRANT_NOT_LIVE", conn, err)
	}
	if grants, err := r.machine.ProxyGrantsOfEnrollment(t.Context(), r.id, "", []string{tester}); err != nil || len(grants) != 0 {
		t.Errorf("the earlier App key role grant was found through another Airlock connection: %v, %v", grants, err)
	}
	if values, _, err := r.machine.AirlockValues(t.Context(), grantID); !errors.Is(err, requests.ErrGrantNotLive) {
		t.Errorf("the earlier App key role grant's first call = %d values, %v; want GRANT_NOT_LIVE", len(values), err)
	}
	if minted, read := r.appCalls(); minted+read != 0 {
		t.Errorf("the App key role asked the GitHub App minter for %d tokens and %d metadata reads, want none", minted, read)
	}
	if status, body := r.session(t, r.key, r.id, http.MethodPost, "/v1/requests", map[string]any{
		"request":    signAgentSecretRequest(t, r.key, r.URL, "choose the legacy App profile", "APP_KEY"),
		"github_app": map[string]any{"owner": "acme", "repositories": []string{"widgets"}},
	}); status != http.StatusForbidden && status != http.StatusBadRequest {
		t.Errorf("legacy source selected a role profile = %d %s; want refusal", status, body)
	}
}

func TestGitHubSessionPolicyRefusesMalformedOrAmbiguousRole(t *testing.T) {
	t.Parallel()
	profile := func(name, principal string) string {
		return fmt.Sprintf(`{"name":%q,"source":"APP_KEY","tier":"agent","sessionPrincipal":%s,"github":{"accounts":["acme"],"permissions":{"metadata":"read"},"value":"installations"},%s}`, name, principal, proxyBlock)
	}
	for _, row := range []struct {
		name     string
		profiles []string
		want     string
	}{
		{"valid", []string{profile("ONE", `{"role":"tester"}`)}, ""},
		{"bad role", []string{profile("ONE", `{"role":"tester "}`)}, "sessionPrincipal"},
		{"missing role", []string{profile("ONE", `{}`)}, "sessionPrincipal.role"},
		{"unknown principal field", []string{profile("ONE", `{"role":"tester","hostOperator":"bob@example.com"}`)}, `unknown field "hostOperator"`},
		{"duplicate role", []string{profile("ONE", `{"role":"tester"}`), profile("TWO", `{"role":"tester"}`)}, "sessionPrincipal"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := policy.ParseProfiles([]byte(policytest.KindsFile(row.profiles...)))
			if row.want == "" && err != nil {
				t.Fatalf("valid policy refused: %v", err)
			}
			if row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)) {
				t.Fatalf("malformed policy accepted or wrongly refused: %v", err)
			}
		})
	}
}

func configureGitHubSessionTestAirlock(d *api.Deps) *gitHubAppFieldServer {
	d.Machine.AirlockProxyURL, d.Machine.ProxyRoots = testProxyURL, func() string { return testCACertificate }
	app := &gitHubAppFieldServer{}
	installations := secrets.GitHubInstallations{}
	d.Machine.Minters = map[string]requests.TypeMinter{
		policy.TypeGitHubApp:           {Mint: app.mint, Metadata: app.metadata},
		policy.TypeGitHubInstallations: {Mint: installations.Mint, Metadata: installations.Metadata},
	}
	return app
}

func releasedGitHubSessionPlaceholder(t *testing.T, s *testServer, machine *requests.Machine, key *ecdsa.PrivateKey, id, grantID, name string) string {
	t.Helper()
	status, raw := s.session(t, key, id, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("release current session = %d %s, want 200", status, raw)
	}
	got := decode[wireAirlockValues](t, raw)
	if len(got.Values) != 0 || got.Airlock == nil || got.Airlock.ProxyPassword == "" || len(got.Airlock.Names[name].Slots) == 0 {
		t.Fatalf("release = %s, want only Airlock placeholders of %s", raw, name)
	}
	conn, err := machine.AirlockConnection(t.Context(), got.Airlock.ProxyPassword)
	if err != nil || conn.GrantID != grantID || len(conn.Names[name].Slots) == 0 {
		t.Fatalf("current GitHub session Airlock admission = %+v, %v; want grant %s of %s", conn, err, grantID, name)
	}
	return got.Airlock.ProxyPassword
}

func (s *profileServer) grant(t *testing.T) string {
	t.Helper()
	created := s.requestAs(t, s.key, s.enrollmentID, "APP_KEY")
	if created.GrantID == nil {
		t.Fatalf("POST /v1/requests for APP_KEY = %+v, want an automatic grant", created)
	}
	return *created.GrantID
}

func (s *profileServer) values(t *testing.T, grantID string, body any) (int, []byte) {
	t.Helper()
	return s.session(t, s.key, s.enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", body)
}

func (s *profileServer) pendingRows(t *testing.T) (requestRows, records int) {
	t.Helper()
	if err := s.Store.Pool.QueryRow(context.Background(),
		`select (select count(*) from requests), (select count(*) from credential_requests)`).Scan(&requestRows, &records); err != nil {
		t.Fatalf("count the request rows: %v", err)
	}
	return requestRows, records
}

func minting(secrets.MintRequest) (secrets.Minted, error) {
	return secrets.Minted{Value: "token"}, nil
}

// If this test fails because it is brittle, delete it.
func TestTheGitHubAppFieldIsRefusedWithItsOwnCode(t *testing.T) {
	t.Parallel()
	s := newProfileServerAdjusted(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY"), policytest.AppProfile("HUMAN_APP_KEY")), minting, appSources(),
		func(d *api.Deps) { d.Machine.GitHubAppFieldOff = true }, "APP_KEY", "HUMAN_APP_KEY")
	grantID := s.grant(t)
	s.take()

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"a narrowing", map[string]any{"github_app": map[string]any{"owner": "ada", "read_only": true}}},
		{"null", map[string]any{"github_app": nil}},
		{"a value of no narrowing's shape", map[string]any{"github_app": "ada"}},
	} {
		t.Run("POST /v1/requests, "+tc.name, func(t *testing.T) {
			status, body := s.request(t, "HUMAN_APP_KEY", tc.body)
			reply := decode[wireError](t, body)
			if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || reply.Error != gitHubAppFieldRemoved {
				t.Fatalf("POST /v1/requests = %d %s, want 400 GITHUB_APP_FIELD_REMOVED: %s", status, body, gitHubAppFieldRemoved)
			}
			if rows, records := s.pendingRows(t); rows != 1 || records != 0 {
				t.Fatalf("the refused body left %d request rows and %d records; want the one grant's request and no record", rows, records)
			}
		})
		t.Run("POST /v1/grants/{id}/values, "+tc.name, func(t *testing.T) {
			delete(tc.body, "request")
			status, body := s.values(t, grantID, tc.body)
			reply := decode[wireError](t, body)
			if status != http.StatusBadRequest || reply.Code != "GITHUB_APP_FIELD_REMOVED" || reply.Error != gitHubAppFieldRemoved || strings.Contains(string(body), `"values"`) {
				t.Fatalf("POST values = %d %s, want 400 GITHUB_APP_FIELD_REMOVED and no value", status, body)
			}
		})
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the minter ran %d times for bodies carrying github_app, want none", len(minted))
	}

	for _, body := range []map[string]any{
		{"github_app": map[string]any{"owner": "ada"}, "narrowing": true},
		{"narrowing": true},
	} {
		status, answer := s.request(t, "HUMAN_APP_KEY", body)
		if reply := decode[wireError](t, answer); status != http.StatusBadRequest || reply.Code != "INVALID_REQUEST" || !strings.Contains(reply.Error, "narrowing") {
			t.Fatalf("POST /v1/requests with %v = %d %s; want 400 INVALID_REQUEST naming the field the route does not take", body, status, answer)
		}
		delete(body, "request")
		status, answer = s.values(t, grantID, body)
		if reply := decode[wireError](t, answer); status != http.StatusBadRequest || reply.Code != "INVALID_RELEASE" || !strings.Contains(reply.Error, "narrowing") || strings.Contains(string(answer), `"values"`) {
			t.Fatalf("POST values with %v = %d %s; want 400 INVALID_RELEASE naming the field the route does not take, and no value", body, status, answer)
		}
	}
	if rows, records := s.pendingRows(t); rows != 1 || records != 0 {
		t.Fatalf("the refused bodies left %d request rows and %d records; want the one grant's request and no record", rows, records)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the minter ran %d times for refused bodies, want none", len(minted))
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestAProfileMintRefusalIs422ProfileMintRefused(t *testing.T) {
	logged := policytest.CaptureLog(t)
	s := newProfileServer(t, minting)
	grantID := s.grant(t)
	s.take()

	s.setMint(refusing(fmt.Errorf("%w: GitHub answered HTTP 422 to the profile's token for ada: likely a repository it names (missing) that the installation does not reach", secrets.ErrMintNarrowingRefused)))
	status, body := s.values(t, grantID, nil)
	reply := decode[wireError](t, body)
	if status != http.StatusUnprocessableEntity || reply.Code != "PROFILE_MINT_REFUSED" || !strings.Contains(reply.Error, "missing") || strings.Contains(string(body), `"values"`) {
		t.Fatalf("POST values = %d %s, want 422 PROFILE_MINT_REFUSED naming the repository and no value", status, body)
	}
	s.take()

	for _, tc := range []struct {
		name     string
		refusal  error
		mentions string
	}{
		{"an empty cut", fmt.Errorf("%w: github app 123456: its installation on ada holds none of administration: write", secrets.ErrMintEmptyCut), "administration: write"},
		{"an account with no installation", fmt.Errorf("%w: github app 123456 has no installation on ada", secrets.ErrMintNoInstallation), "has no installation on ada"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.setMint(refusing(tc.refusal))
			status, body := s.request(t, "HUMAN_APP_KEY", map[string]any{})
			reply := decode[wireError](t, body)
			if status != http.StatusUnprocessableEntity || reply.Code != "PROFILE_MINT_REFUSED" || !strings.Contains(reply.Error, tc.mentions) || !strings.Contains(reply.Error, "HUMAN_APP_KEY") {
				t.Fatalf("POST /v1/requests = %d %s, want 422 PROFILE_MINT_REFUSED naming HUMAN_APP_KEY and %q", status, body, tc.mentions)
			}
			if minted := s.take(); len(minted) != 1 || !minted[0].Check || minted[0].Name != "HUMAN_APP_KEY" {
				t.Fatalf("the minter was asked %d times; want the one check mint of HUMAN_APP_KEY", len(minted))
			}
			if rows, records := s.pendingRows(t); rows != 1 || records != 0 {
				t.Fatalf("the refused request left %d request rows and %d records; want only the grant's request and no record", rows, records)
			}
		})
	}
	if strings.Contains(logged.String(), requests.MintFailedMessage) {
		t.Fatalf("a refused scope was logged as a mint failure: %s", logged.String())
	}
	recorded := 0
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "WARN "+answer.RefusalMessage) && strings.Contains(line, "code=PROFILE_MINT_REFUSED") {
			recorded++
		}
	}
	if recorded != 3 {
		t.Fatalf("logged %d %q records of PROFILE_MINT_REFUSED, want 3: %s", recorded, answer.RefusalMessage, logged.String())
	}
}

func TestTheValuesAnswerNamesWhatTheCutLeftOut(t *testing.T) {
	t.Parallel()
	s := newProfileServer(t, minting)
	grantID := s.grant(t)

	s.setMint(func(secrets.MintRequest) (secrets.Minted, error) {
		return secrets.Minted{Value: "token", LeftOut: map[string][]string{"ada": {"contents:write", "members"}}}, nil
	})
	status, body := s.values(t, grantID, nil)
	if status != http.StatusOK {
		t.Fatalf("POST values = %d %s, want 200", status, body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var got map[string]map[string][]string
	if err := json.Unmarshal(raw["github_left_out"], &got); err != nil {
		t.Fatalf("github_left_out %s: %v", raw["github_left_out"], err)
	}
	if want := map[string]map[string][]string{"APP_KEY": {"ada": {"contents:write", "members"}}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("github_left_out = %v, want %v", got, want)
	}
	if _, set := raw["github_app"]; set {
		t.Fatalf("the values answer holds github_app: %s", body)
	}

	s.setMint(minting)
	status, body = s.values(t, grantID, nil)
	raw = nil
	if err := json.Unmarshal(body, &raw); status != http.StatusOK || err != nil {
		t.Fatalf("POST values = %d %s (%v), want 200", status, body, err)
	}
	for _, key := range []string{"github_left_out", "github_app"} {
		if _, set := raw[key]; set {
			t.Fatalf("a release whose cut left nothing out holds %s: %s", key, body)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAReleaseForAnAccountTheAppHasNoInstallationOnIsAMintFailure(t *testing.T) {
	t.Parallel()
	s := newProfileServer(t, minting)
	grantID := s.grant(t)
	s.setMint(refusing(fmt.Errorf("%w: github app 123456 has no installation on ada", secrets.ErrMintNoInstallation)))
	status, body := s.values(t, grantID, nil)
	reply := decode[wireError](t, body)
	if status != http.StatusBadGateway || reply.Code != "MINT_FAILED" || !strings.Contains(reply.Error, "has no installation on ada") || strings.Contains(string(body), `"values"`) {
		t.Fatalf("POST values = %d %s, want 502 MINT_FAILED naming the account with no installation and no value", status, body)
	}
}
