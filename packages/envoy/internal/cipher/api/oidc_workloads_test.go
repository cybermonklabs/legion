package api_test

import (
	"crypto/ecdsa"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

func oidcColumn(t *testing.T, r *ciphertest.Rig, query string, args ...any) []string {
	t.Helper()
	rows, err := r.Store.Pool.Query(testwait.Context(t), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTheRegistrationRouteRegistersAnOIDCWorkloadsInstanceForItsListedRegistrar(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	instance := uuid.NewString()
	status, body := r.RegisterOIDCInstance(t, ciphertest.DaemonAccount, r.MintOIDCToken(t, ciphertest.OIDCSpace, instance), "workload-g1", ciphertest.NewSigningKey(t))
	if registration := decode[wirePodSession](t, body); status != http.StatusOK || registration.PodUID != instance || registration.Session != "workload-g1" {
		t.Fatalf("registering an instance of %s as its listed registrar = %d %s, want 200 naming instance %s and session workload-g1", ciphertest.OIDCAccount, status, body, instance)
	}
	if rows := oidcColumn(t, r, `select pod_uid from oauth_pod_sessions where session = 'workload-g1'`); !slices.Equal(rows, []string{instance}) {
		t.Fatalf("oauth_pod_sessions holds %v for workload-g1, want the instance %s in the pod uid's place", rows, instance)
	}
	evidence := oidcColumn(t, r, `select coalesce(verified_account, 'NULL') || ' ' || coalesce(verified_issuer, 'NULL') from pod_session_registrars where session_name = 'workload-g1'`)
	if want := []string{ciphertest.OIDCAccount + " " + r.OIDCIssuerURL(t)}; !slices.Equal(evidence, want) {
		t.Fatalf("the registration recorded %v, want the verified account and the URL of its issuer %v", evidence, want)
	}
	pod := uuid.NewString()
	if status, body := r.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + r.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)},
		map[string]any{"pod_token": r.MintAccountPodToken(t, ciphertest.ExchangeRolesAccount, pod, time.Hour), "session": "roles-g1"}); status != http.StatusOK {
		t.Fatalf("a Kubernetes pod's registration beside an OIDC issuer = %d %s, want 200: a token of no OIDC issuer is still a pod's", status, body)
	}
}

func TestTheRegistrationRouteRefusesWhatAnOIDCWorkloadsRuleRefuses(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	for _, c := range []struct {
		name, registrar, space, instance, session string
		status                                    int
		code                                      string
	}{
		{name: "a registrar the setting lists for another account", registrar: ciphertest.DelegationDaemonAccount, space: ciphertest.OIDCSpace, instance: uuid.NewString(), session: "workload-g2",
			status: http.StatusForbidden, code: "POD_REGISTRAR_NOT_LISTED"},
		{name: "a token with no instance", registrar: ciphertest.DaemonAccount, space: ciphertest.OIDCSpace, session: "workload-g3",
			status: http.StatusBadRequest, code: "POD_NOT_BOUND"},
		{name: "an account no entry maps", registrar: ciphertest.DaemonAccount, space: ciphertest.OIDCUnlistedSpace, instance: uuid.NewString(), session: "workload-g4",
			status: http.StatusForbidden, code: "POD_ACCOUNT_NOT_LISTED"},
		{name: "a daemon's session name", registrar: ciphertest.DaemonAccount, space: ciphertest.OIDCSpace, instance: uuid.NewString(), session: oauthwire.LegionDaemonSessionPrefix + ciphertest.ExchangeProject,
			status: http.StatusBadRequest, code: "SESSION_INVALID"},
		{name: "a person pod's session name", registrar: ciphertest.DaemonAccount, space: ciphertest.OIDCSpace, instance: uuid.NewString(), session: "pod/workload",
			status: http.StatusBadRequest, code: "SESSION_INVALID"},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, body := r.RegisterOIDCInstance(t, c.registrar, r.MintOIDCToken(t, c.space, c.instance), c.session, ciphertest.NewSigningKey(t))
			if refusal := decode[wireError](t, body); status != c.status || refusal.Code != c.code {
				t.Fatalf("registering %s = %d %s, want %d %s", c.name, status, body, c.status, c.code)
			}
			if rows := oidcColumn(t, r, `select pod_uid from oauth_pod_sessions where session = $1`, c.session); len(rows) != 0 {
				t.Fatalf("the refused registration wrote %v", rows)
			}
		})
	}
}

// The two instances are of one account, so the claim on each session name, which belongs to the
// account, admits either; only the registration of each instance for its own session tells them
// apart.
func TestAnOIDCWorkloadsExchangeGetsOnlyTheSessionRegisteredForItsInstance(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	first, second := uuid.NewString(), uuid.NewString()
	firstKey, secondKey := ciphertest.NewSigningKey(t), ciphertest.NewSigningKey(t)
	firstToken, secondToken := r.MintOIDCToken(t, ciphertest.OIDCSpace, first), r.MintOIDCToken(t, ciphertest.OIDCSpace, second)
	if status, body := r.RegisterOIDCInstance(t, ciphertest.DaemonAccount, firstToken, "workload-a", firstKey); status != http.StatusOK {
		t.Fatalf("registering the first instance for workload-a = %d %s, want 200", status, body)
	}
	if status, body := r.RegisterOIDCInstance(t, ciphertest.DaemonAccount, secondToken, "workload-b", secondKey); status != http.StatusOK {
		t.Fatalf("registering the second instance for workload-b = %d %s, want 200", status, body)
	}
	own := ciphertest.TokenForm(t, r.URL, firstKey, ciphertest.OIDCExchangeForm(firstToken, "workload-a"))
	if own.Status != http.StatusOK || own.AccessToken == "" {
		t.Fatalf("the first instance's exchange for its own session = %d %s, want 200 and a token", own.Status, own.Body)
	}
	if answer := ciphertest.TokenForm(t, r.URL, secondKey, ciphertest.OIDCExchangeForm(secondToken, "workload-b")); answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("the second instance's exchange for its own session = %d %s, want 200 and a token", answer.Status, answer.Body)
	}
	for name, key := range map[string]*ecdsa.PrivateKey{"with its own key": firstKey, "with the other instance's key": secondKey} {
		answer := ciphertest.TokenForm(t, r.URL, key, ciphertest.OIDCExchangeForm(firstToken, "workload-b"))
		refusal := decode[map[string]any](t, answer.Body)
		description, _ := refusal["error_description"].(string)
		if answer.Status != http.StatusBadRequest || refusal["error"] != "invalid_grant" || !strings.HasPrefix(description, oauthwire.PodSessionNotRegistered+":") {
			t.Fatalf("the first instance's exchange for the second's session %s = %d %s, want 400 invalid_grant %s", name, answer.Status, answer.Body, oauthwire.PodSessionNotRegistered)
		}
	}
	introspected := decode[map[string]any](t, r.RawIntrospect(t, own.AccessToken))
	if introspected["active"] != true || introspected["instance"] != first || introspected["session"] != "workload-a" || introspected["person"] != ciphertest.ExchangePerson ||
		!slices.Equal(stringsOf(introspected["projects"]), []string{ciphertest.ExchangeProject}) {
		t.Fatalf("the first instance's token introspects as %v, want active, instance %s, session workload-a, person %s and project %s",
			introspected, first, ciphertest.ExchangePerson, ciphertest.ExchangeProject)
	}
}

// The workload's token names the workload and no session, so only the key the session proves
// tells two sessions of one instance apart: a registration naming no key is refused, while a
// Kubernetes pod's registration still may name none (TestTheRegistrationRouteRegistersAnOIDCWorkloadsInstanceForItsListedRegistrar).
func TestAnOIDCWorkloadsRegistrationMustNameItsSessionsKey(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	status, body := r.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + r.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)},
		map[string]any{"pod_token": r.MintOIDCToken(t, ciphertest.OIDCSpace, uuid.NewString()), "session": "workload-k", "generation": 1})
	if refusal := decode[wireError](t, body); status != http.StatusBadRequest || refusal.Code != "THUMBPRINT_REQUIRED" {
		t.Fatalf("an OIDC workload's registration with no thumbprint = %d %s, want 400 THUMBPRINT_REQUIRED", status, body)
	}
	if rows := oidcColumn(t, r, `select pod_uid from oauth_pod_sessions where session = 'workload-k'`); len(rows) != 0 {
		t.Fatalf("the refused registration wrote %v", rows)
	}
}

// A move registers the session for the new instance; the registration releases the old
// instance's row and revokes the token it was issued in the same transaction, so the old instance
// is refused before the new one trades.
func TestAnOIDCWorkloadsMoveRefusesTheInstanceItLeft(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	old, moved := uuid.NewString(), uuid.NewString()
	oldKey, movedKey := ciphertest.NewSigningKey(t), ciphertest.NewSigningKey(t)
	oldToken, movedToken := r.MintOIDCToken(t, ciphertest.OIDCSpace, old), r.MintOIDCToken(t, ciphertest.OIDCSpace, moved)
	if status, body := r.RegisterOIDCInstance(t, ciphertest.DaemonAccount, oldToken, "workload-m", oldKey); status != http.StatusOK {
		t.Fatalf("registering the old instance for workload-m = %d %s, want 200", status, body)
	}
	before := ciphertest.TokenForm(t, r.URL, oldKey, ciphertest.OIDCExchangeForm(oldToken, "workload-m"))
	if before.Status != http.StatusOK || before.AccessToken == "" {
		t.Fatalf("the old instance's exchange before the move = %d %s, want 200 and a token", before.Status, before.Body)
	}
	if status, body := r.RegisterOIDCInstance(t, ciphertest.DaemonAccount, movedToken, "workload-m", movedKey); status != http.StatusOK {
		t.Fatalf("registering the new instance for workload-m = %d %s, want 200", status, body)
	}
	if introspected := decode[map[string]any](t, r.RawIntrospect(t, before.AccessToken)); introspected["active"] != false {
		t.Fatalf("the old instance's token after the move introspects as %v, want inactive", introspected)
	}
	after := ciphertest.TokenForm(t, r.URL, oldKey, ciphertest.OIDCExchangeForm(oldToken, "workload-m"))
	if refusal := decode[map[string]any](t, after.Body); after.Status != http.StatusBadRequest || refusal["error"] != "invalid_grant" {
		t.Fatalf("the old instance's exchange after the move = %d %s, want 400 invalid_grant", after.Status, after.Body)
	}
	answer := ciphertest.TokenForm(t, r.URL, movedKey, ciphertest.OIDCExchangeForm(movedToken, "workload-m"))
	if answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("the new instance's exchange after the move = %d %s, want 200 and a token", answer.Status, answer.Body)
	}
	if introspected := decode[map[string]any](t, r.RawIntrospect(t, answer.AccessToken)); introspected["active"] != true || introspected["instance"] != moved {
		t.Fatalf("the new instance's token introspects as %v, want active with instance %s", introspected, moved)
	}
	if live := oidcColumn(t, r, `select pod_uid from oauth_pod_sessions where session = 'workload-m' and released_at is null`); !slices.Equal(live, []string{moved}) {
		t.Fatalf("workload-m's live registrations are %v, want the new instance %s alone", live, moved)
	}
}

// A Kubernetes pod's registration keeps today's rule: a second pod registered for a session, as a
// relaunch is, leaves the first pod's registration in place.
func TestAPodsRegistrationReleasesNoOtherPod(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	first, second := uuid.NewString(), uuid.NewString()
	for _, pod := range []string{first, second} {
		if status, body := r.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
			map[string]string{"Authorization": "Bearer " + r.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)},
			map[string]any{"pod_token": r.MintAccountPodToken(t, ciphertest.ExchangeRolesAccount, pod, time.Hour), "session": "roles-m"}); status != http.StatusOK {
			t.Fatalf("registering pod %s for roles-m = %d %s, want 200", pod, status, body)
		}
	}
	live := oidcColumn(t, r, `select pod_uid from oauth_pod_sessions where session = 'roles-m' and released_at is null order by pod_uid`)
	want := []string{first, second}
	slices.Sort(want)
	if !slices.Equal(live, want) {
		t.Fatalf("roles-m's live registrations are %v, want both pods %v", live, want)
	}
}

func stringsOf(value any) []string {
	list, _ := value.([]any)
	out := make([]string, 0, len(list))
	for _, one := range list {
		text, _ := one.(string)
		out = append(out, text)
	}
	return out
}

// If this test fails because it is brittle, delete it.
func TestADaemonDelegatesForAnOIDCWorkloadItRegistered(t *testing.T) {
	t.Parallel()
	f := ciphertest.NewDelegationRig(t, ciphertest.WithOIDCIssuer())
	started := time.Now()
	subject := ciphertest.DelegationSubject{
		Session: "acme-workload", Account: ciphertest.OIDCDelegationAccount, PodUID: uuid.NewString(), Registrar: ciphertest.DelegationDaemonAccount,
		Project: ciphertest.DelegationProject, Person: ciphertest.DelegationPerson, Key: ciphertest.NewSigningKey(t),
	}
	token := f.Broker.MintOIDCToken(t, ciphertest.OIDCDelegationSpace, subject.PodUID)
	if status, body := f.Broker.RegisterOIDCInstance(t, subject.Registrar, token, subject.Session, subject.Key); status != http.StatusOK {
		t.Fatalf("registering %s for %s = %d %s, want 200", subject.Session, subject.Account, status, body)
	}
	response := f.Trade(t, subject.Session)
	requireDaemonDelegationToken(t, response)
	assertDaemonDelegationIdentity(t, f, subject, response, started)
	if actor := decode[map[string]any](t, f.Broker.RawIntrospect(t, f.Daemon.AccessToken)); actor["instance"] != nil {
		t.Fatalf("a Kubernetes pod's token introspects with instance %v, want none: only an OIDC workload's token carries one", actor["instance"])
	}
}

// watchedDirectory is a group reader (record.Directory) that records each question asked of it
// while it is watching, the window a test opens around the calls it is about.
type watchedDirectory struct {
	mu       sync.Mutex
	watching bool
	asked    []string
}

func (d *watchedDirectory) note(question string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.watching {
		d.asked = append(d.asked, question)
	}
}

func (d *watchedDirectory) watch(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.watching = on
}

func (d *watchedDirectory) questions() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.asked)
}

func (d *watchedDirectory) Membership(group, login string) (listed, fresh bool) {
	d.note(fmt.Sprintf("Membership(%s, %s)", group, login))
	return false, false
}

func (d *watchedDirectory) GroupsOf(login string) []string {
	d.note("GroupsOf(" + login + ")")
	return nil
}

func (d *watchedDirectory) GroupsListing(login string) []string {
	d.note("GroupsListing(" + login + ")")
	return nil
}

func (d *watchedDirectory) Want(groups []string) {
	d.note(fmt.Sprintf("Want(%v)", groups))
}

// A workload's account and instance come from its verified token alone: the broker's group
// reader, Google Workspace's Directory in production, is asked nothing while an OIDC workload is
// registered and trades its token.
func TestAnOIDCWorkloadsRegistrationAndExchangeAskTheDirectoryNothing(t *testing.T) {
	t.Parallel()
	directory := &watchedDirectory{}
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer(), ciphertest.WithDirectory(directory))
	instance, key := uuid.NewString(), ciphertest.NewSigningKey(t)
	token := r.MintOIDCToken(t, ciphertest.OIDCSpace, instance)
	directory.watch(true)
	status, body := r.RegisterOIDCInstance(t, ciphertest.DaemonAccount, token, "workload-directory", key)
	answer := ciphertest.TokenForm(t, r.URL, key, ciphertest.OIDCExchangeForm(token, "workload-directory"))
	directory.watch(false)
	if status != http.StatusOK {
		t.Fatalf("registering the workload = %d %s, want 200", status, body)
	}
	if answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("the workload's exchange = %d %s, want 200 and a token", answer.Status, answer.Body)
	}
	if asked := directory.questions(); len(asked) != 0 {
		t.Fatalf("the OIDC workload's registration and exchange asked the Directory %v, want nothing", asked)
	}
}
