package api_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

// oidcWorkload is an instance of ciphertest.OIDCAccount: its uid, its token and the key its
// session proves.
type oidcWorkload struct {
	uid, token string
	key        *ecdsa.PrivateKey
}

func newOIDCWorkload(t *testing.T, r *ciphertest.Rig) oidcWorkload {
	t.Helper()
	uid := uuid.NewString()
	return oidcWorkload{uid: uid, token: r.MintOIDCToken(t, ciphertest.OIDCSpace, uid), key: ciphertest.NewSigningKey(t)}
}

// registerWorkloadAt registers w for session at generation as ciphertest.DaemonAccount, bound to
// w's key.
func registerWorkloadAt(t *testing.T, r *ciphertest.Rig, w oidcWorkload, session string, generation int) (int, []byte) {
	t.Helper()
	return r.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + r.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)},
		map[string]any{"pod_token": w.token, "session": session, "thumbprint": thumbprintOf(t, w.key), "generation": generation})
}

// registerRolesPodAt registers the ciphertest.ExchangeRolesAccount pod pod for session at
// generation as ciphertest.DaemonAccount, bound to key, or to no key where key is nil.
func registerRolesPodAt(t *testing.T, r *ciphertest.Rig, pod, session string, key *ecdsa.PrivateKey, generation int) (int, []byte) {
	t.Helper()
	body := map[string]any{"pod_token": r.MintAccountPodToken(t, ciphertest.ExchangeRolesAccount, pod, time.Hour), "session": session, "generation": generation}
	if key != nil {
		body["thumbprint"] = thumbprintOf(t, key)
	}
	return r.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + r.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)}, body)
}

func workloadTrade(t *testing.T, r *ciphertest.Rig, w oidcWorkload, session string) ciphertest.TokenResponse {
	t.Helper()
	return ciphertest.TokenForm(t, r.URL, w.key, ciphertest.OIDCExchangeForm(w.token, session))
}

func rolesPodTrade(t *testing.T, r *ciphertest.Rig, pod, session string, key *ecdsa.PrivateKey) ciphertest.TokenResponse {
	t.Helper()
	return ciphertest.TokenForm(t, r.URL, key, ciphertest.PodExchangeForm(r.MintSubjectToken(t, ciphertest.ExchangeRolesAccount, pod), session))
}

func tokenActive(t *testing.T, r *ciphertest.Rig, token string) bool {
	t.Helper()
	return decode[map[string]any](t, r.RawIntrospect(t, token))["active"] == true
}

func requireToken(t *testing.T, what string, answer ciphertest.TokenResponse) {
	t.Helper()
	if answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("%s = %d %s, want 200 and a token", what, answer.Status, answer.Body)
	}
}

func requireRefusedGrant(t *testing.T, what string, answer ciphertest.TokenResponse) {
	t.Helper()
	if refusal := decode[map[string]any](t, answer.Body); answer.Status != http.StatusBadRequest || refusal["error"] != "invalid_grant" || answer.AccessToken != "" {
		t.Fatalf("%s = %d %s, want 400 invalid_grant and no token", what, answer.Status, answer.Body)
	}
}

// requireEndedByTheMove fails t unless every access token of session that rests on the
// registration of instance, a pod's uid or a workload's, is inactive and has a row of
// ended_rights of cause session_moved, the row the copies that cut NATS connections read.
func requireEndedByTheMove(t *testing.T, r *ciphertest.Rig, session, instance string) {
	t.Helper()
	requests := oidcColumn(t, r, `select distinct request_id from oauth_access_tokens
		where request #>> '{session,extra,session}' = $1 and (request #>> '{session,extra,session_registration}')::jsonb ->> 1 = $2
		order by 1`, session, instance)
	if len(requests) == 0 {
		t.Fatalf("no access token of %s rests on the registration of %s, so this check sees no token to end", session, instance)
	}
	if live := oidcColumn(t, r, `select request_id from oauth_access_tokens where active and request_id = any($1)`, requests); len(live) != 0 {
		t.Fatalf("the tokens of %s's requests %v are active after the move, want every token of %s inactive", instance, live, session)
	}
	rights := storetest.EndedRights(t, r.Store.Pool)
	for _, request := range requests {
		if want := "token " + request + " session_moved"; !slices.Contains(rights, want) {
			t.Fatalf("ended_rights holds %v, want %q: without it no copy cuts the connections of the token the move ended", rights, want)
		}
	}
}

// lockWaiters is the number of the Rig database's backends that wait for a lock of a statement on
// a session's registrations or on its name's binding, the two a trade and a move take.
func lockWaiters(t *testing.T, r *ciphertest.Rig) int {
	t.Helper()
	var waiting int
	if err := r.Store.Pool.QueryRow(testwait.Context(t), `select count(*) from pg_stat_activity
		where datname = current_database() and wait_event_type = 'Lock'
			and (query like '%oauth_pod_sessions%' or query like '%oauth_session_bindings%')`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	return waiting
}

// A move ends the prior assignment, its connections and grants included, before the replacement
// can act (spec v134, Identity and sign-in): every token of the instance the session left ends,
// and each has the row that cuts its connections at the hub, however the old instance's trade,
// its late registration or its release falls beside the move.
func TestAMoveEndsEveryRightOfTheInstanceItLeft(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	register := func(t *testing.T, w oidcWorkload, session string, generation int) {
		t.Helper()
		if status, body := registerWorkloadAt(t, r, w, session, generation); status != http.StatusOK {
			t.Fatalf("registering %s for %s at generation %d = %d %s, want 200", w.uid, session, generation, status, body)
		}
	}
	t.Run("the old instance's trade is open at the move", func(t *testing.T) {
		const session = "moved-open"
		old, moved := newOIDCWorkload(t, r), newOIDCWorkload(t, r)
		register(t, old, session, 1)
		requireToken(t, "the old instance's first trade", workloadTrade(t, r, old, session))
		ctx := testwait.Context(t)
		tx, err := r.Store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `select 1 from oauth_session_bindings where session = $1 for update`, session); err != nil {
			t.Fatal(err)
		}
		type answered struct {
			trade  ciphertest.TokenResponse
			status int
			err    error
		}
		open, move := make(chan answered, 1), make(chan answered, 1)
		go func() {
			trade, err := ciphertest.PostTokenForm(ctx, r.URL, old.key, ciphertest.OIDCExchangeForm(old.token, session))
			open <- answered{trade: trade, err: err}
		}()
		for lockWaiters(t, r) == 0 {
			select {
			case early := <-open:
				t.Fatalf("the old instance's trade answered %d %s, %v while the test held the session name, want it to wait", early.trade.Status, early.trade.Body, early.err)
			case <-time.After(10 * time.Millisecond):
			}
		}
		body, err := json.Marshal(map[string]any{"pod_token": moved.token, "session": session, "thumbprint": thumbprintOf(t, moved.key), "generation": 2})
		if err != nil {
			t.Fatal(err)
		}
		header := http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer " + r.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)}}
		go func() {
			status, err := sendOn(ctx, http.DefaultClient, http.MethodPost, r.URL+"/v1/oauth/exchange/pod-sessions", header, string(body))
			move <- answered{status: status, err: err}
		}()
		var registered *answered
		for registered == nil && lockWaiters(t, r) < 2 {
			select {
			case answer := <-move:
				registered = &answer
			case <-time.After(10 * time.Millisecond):
			}
		}
		if err := tx.Commit(context.WithoutCancel(ctx)); err != nil {
			t.Fatal(err)
		}
		traded := <-open
		if registered == nil {
			answer := <-move
			registered = &answer
		}
		if traded.err != nil || registered.err != nil {
			t.Fatalf("the open trade: %v; the move: %v", traded.err, registered.err)
		}
		if registered.status != http.StatusOK {
			t.Fatalf("the move registered while the old instance's trade was open = %d, want 200", registered.status)
		}
		if traded.trade.Status == http.StatusOK && tokenActive(t, r, traded.trade.AccessToken) {
			t.Fatal("the token of the old instance's trade that was open at the move is active after the move, want the move to wait for that trade and end its token")
		}
		requireEndedByTheMove(t, r, session, old.uid)
		requireToken(t, "the new instance's trade", workloadTrade(t, r, moved, session))
	})
	t.Run("a late registration of the old instance at a lower generation", func(t *testing.T) {
		const session = "moved-late"
		old, moved := newOIDCWorkload(t, r), newOIDCWorkload(t, r)
		register(t, old, session, 1)
		requireToken(t, "the old instance's trade before the move", workloadTrade(t, r, old, session))
		register(t, moved, session, 2)
		status, body := registerWorkloadAt(t, r, old, session, 1)
		if status != http.StatusConflict || decode[wireError](t, body).Code != "GENERATION_SUPERSEDED" {
			t.Fatalf("the old instance's late registration at generation 1, after the move at 2 = %d %s, want 409 GENERATION_SUPERSEDED", status, body)
		}
		requireRefusedGrant(t, "the old instance's trade after its late registration", workloadTrade(t, r, old, session))
		answer := workloadTrade(t, r, moved, session)
		requireToken(t, "the new instance's trade after the old one's late registration", answer)
		if !tokenActive(t, r, answer.AccessToken) {
			t.Fatal("the new instance's token is inactive after the old one's late registration, want it active")
		}
		if live := oidcColumn(t, r, `select pod_uid from oauth_pod_sessions where session = $1 and released_at is null`, session); !slices.Equal(live, []string{moved.uid}) {
			t.Fatalf("%s's live registrations are %v, want the new instance %s alone", session, live, moved.uid)
		}
	})
	t.Run("the registrar released the old instance before the move", func(t *testing.T) {
		const session = "moved-released"
		old, moved := newOIDCWorkload(t, r), newOIDCWorkload(t, r)
		register(t, old, session, 1)
		requireToken(t, "the old instance's trade before the release", workloadTrade(t, r, old, session))
		if status, body := r.Req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions/release",
			map[string]string{"Authorization": "Bearer " + r.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)},
			map[string]any{"sessions": []string{session}}); status != http.StatusOK {
			t.Fatalf("releasing %s = %d %s, want 200", session, status, body)
		}
		register(t, moved, session, 2)
		requireEndedByTheMove(t, r, session, old.uid)
	})
	t.Run("the old instance's token has connections at the hub", func(t *testing.T) {
		const session = "moved-cut"
		old, moved := newOIDCWorkload(t, r), newOIDCWorkload(t, r)
		register(t, old, session, 1)
		requireToken(t, "the old instance's trade before the move", workloadTrade(t, r, old, session))
		register(t, moved, session, 2)
		requireEndedByTheMove(t, r, session, old.uid)
	})
}

// The owner registers a moved session's existing name for the new workload under the same checks
// (spec v134, Identity and sign-in): the name keeps its registrar, and a session moves between a
// Kubernetes pod and an OIDC workload of the same person and project in either direction. The
// trade of the workload it moved to takes the name, and the one it left is refused and its
// tokens end.
func TestASessionMovesBetweenAPodAndAnOIDCWorkloadBothWays(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	const session = "moved-between-kinds"
	pod, podKey := uuid.NewString(), ciphertest.NewSigningKey(t)
	workload := newOIDCWorkload(t, r)
	if status, body := registerRolesPodAt(t, r, pod, session, nil, 1); status != http.StatusOK {
		t.Fatalf("registering the pod = %d %s, want 200", status, body)
	}
	podToken := rolesPodTrade(t, r, pod, session, podKey)
	requireToken(t, "the pod's trade", podToken)

	if status, body := registerWorkloadAt(t, r, workload, session, 2); status != http.StatusOK {
		t.Fatalf("registering the session for the workload = %d %s, want 200", status, body)
	}
	workloadToken := workloadTrade(t, r, workload, session)
	requireToken(t, "the workload's trade after the move from the pod", workloadToken)
	requireRefusedGrant(t, "the pod's trade after the move to the workload", rolesPodTrade(t, r, pod, session, podKey))
	requireEndedByTheMove(t, r, session, pod)

	if status, body := registerRolesPodAt(t, r, pod, session, nil, 3); status != http.StatusOK {
		t.Fatalf("registering the session for the pod again = %d %s, want 200", status, body)
	}
	requireToken(t, "the pod's trade after the move back", rolesPodTrade(t, r, pod, session, podKey))
	requireRefusedGrant(t, "the workload's trade after the move back to the pod", workloadTrade(t, r, workload, session))
	requireEndedByTheMove(t, r, session, workload.uid)
}

// Every registration of a session takes the name's row first, so a move and a renewal of the
// instance it leaves, and a release beside them, take turns and never deadlock: none answers 500.
func TestMovesAndRenewalsOfOneSessionAtOnceAnswerNoServerError(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	const session, rounds, calls = "moved-often", 100, 5
	a, b := newOIDCWorkload(t, r), newOIDCWorkload(t, r)
	if status, body := registerWorkloadAt(t, r, a, session, 0); status != http.StatusOK {
		t.Fatalf("registering the first instance = %d %s, want 200", status, body)
	}
	type call struct {
		path, body string
		header     http.Header
	}
	plan := make([]call, 0, rounds*calls)
	for range rounds {
		for i := range calls {
			c := call{path: "/v1/oauth/exchange/pod-sessions", header: http.Header{"Content-Type": {"application/json"},
				"Authorization": {"Bearer " + r.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour)}}}
			var body any = map[string]any{"sessions": []string{session}}
			switch {
			case i == calls-1:
				c.path += "/release"
			case i%2 == 0:
				body = map[string]any{"pod_token": a.token, "session": session, "thumbprint": thumbprintOf(t, a.key), "generation": 0}
			default:
				body = map[string]any{"pod_token": b.token, "session": session, "thumbprint": thumbprintOf(t, b.key), "generation": 0}
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			c.body = string(raw)
			plan = append(plan, c)
		}
	}
	ctx := testwait.Context(t)
	var mu sync.Mutex
	answers := map[int]int{}
	var failed []error
	for round := range rounds {
		var wg sync.WaitGroup
		for _, c := range plan[round*calls : (round+1)*calls] {
			wg.Go(func() {
				status, err := sendOn(ctx, http.DefaultClient, http.MethodPost, r.URL+c.path, c.header, c.body)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failed = append(failed, err)
					return
				}
				answers[status]++
			})
		}
		wg.Wait()
	}
	if len(failed) != 0 {
		t.Fatalf("%d calls got no answer, the first: %v", len(failed), failed[0])
	}
	if answers[http.StatusInternalServerError] != 0 || answers[http.StatusOK] == 0 {
		t.Fatalf("%d registrations and releases of one session, %d at a time, were answered %v: want no 500 and some 200", rounds*calls, calls, answers)
	}
}

// operate.md says an instance is 1 to 256 printable bytes with no white space: a claim that holds
// white space or a NUL names no instance, so the route refuses its registration 400
// POD_NOT_BOUND and the exchange refuses its trade.
func TestAnInstanceClaimWithWhiteSpaceOrANULNamesNoInstance(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	for _, c := range []struct{ name, instance, session string }{
		{"a space", "a b", "instance-space"},
		{"a newline", "a\nb", "instance-newline"},
		{"a NUL", "a\x00b", "instance-nul"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := oidcWorkload{uid: c.instance, token: r.MintOIDCToken(t, ciphertest.OIDCSpace, c.instance), key: ciphertest.NewSigningKey(t)}
			status, body := registerWorkloadAt(t, r, w, c.session, 1)
			if status != http.StatusBadRequest || decode[wireError](t, body).Code != "POD_NOT_BOUND" {
				t.Fatalf("registering an instance with %s = %d %s, want 400 POD_NOT_BOUND", c.name, status, body)
			}
			if rows := oidcColumn(t, r, `select pod_uid from oauth_pod_sessions where session = $1`, c.session); len(rows) != 0 {
				t.Fatalf("the refused registration wrote %q", rows)
			}
			answer := workloadTrade(t, r, w, c.session)
			if refusal := decode[map[string]any](t, answer.Body); answer.Status != http.StatusBadRequest || refusal["error"] != "invalid_request" || answer.AccessToken != "" {
				t.Fatalf("the trade of an instance with %s = %d %s, want 400 invalid_request and no token", c.name, answer.Status, answer.Body)
			}
		})
	}
}

// The exchange takes a registration only for a token of the account and the issuer it recorded,
// and an OIDC workload's trade only on a registration bound to a key: an instance claim is its
// issuer's to sign, so a workload whose instance names a pod's uid gets nothing of that pod's
// registration, and a pod whose uid a workload's registration names gets nothing of that.
func TestAnExchangeTakesOnlyARegistrationOfItsOwnAccount(t *testing.T) {
	t.Parallel()
	r := ciphertest.NewRig(t, ciphertest.WithOIDCIssuer())
	t.Run("a workload whose instance names a pod registered with no key", func(t *testing.T) {
		const session = "account-pod-keyless"
		pod := uuid.NewString()
		if status, body := registerRolesPodAt(t, r, pod, session, nil, 1); status != http.StatusOK {
			t.Fatalf("registering the pod = %d %s, want 200", status, body)
		}
		w := oidcWorkload{uid: pod, token: r.MintOIDCToken(t, ciphertest.OIDCSpace, pod), key: ciphertest.NewSigningKey(t)}
		answer := workloadTrade(t, r, w, session)
		requireRefusedGrant(t, "the workload's trade on the pod's registration", answer)
		if description, _ := decode[map[string]any](t, answer.Body)["error_description"].(string); !strings.HasPrefix(description, oauthwire.PodSessionNotRegistered+":") {
			t.Fatalf("the workload's trade on the pod's registration = %s, want %s", answer.Body, oauthwire.PodSessionNotRegistered)
		}
	})
	t.Run("a workload whose instance names a pod registered with the workload's key", func(t *testing.T) {
		const session = "account-pod-keyed"
		w := newOIDCWorkload(t, r)
		if status, body := registerRolesPodAt(t, r, w.uid, session, w.key, 1); status != http.StatusOK {
			t.Fatalf("registering the pod = %d %s, want 200", status, body)
		}
		requireRefusedGrant(t, "the workload's trade on the pod's registration", workloadTrade(t, r, w, session))
	})
	t.Run("a pod whose uid names a workload's registration", func(t *testing.T) {
		const session = "account-workload"
		w := newOIDCWorkload(t, r)
		if status, body := registerWorkloadAt(t, r, w, session, 1); status != http.StatusOK {
			t.Fatalf("registering the workload = %d %s, want 200", status, body)
		}
		requireRefusedGrant(t, "the pod's trade on the workload's registration", rolesPodTrade(t, r, w.uid, session, w.key))
	})
}
