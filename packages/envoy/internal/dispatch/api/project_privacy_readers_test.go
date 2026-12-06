package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// Apply the same pre-dispatch boundary as routes.New after each restart.
func (r *privacyRouteRig) holdReadersOutside() {
	r.t.Helper()
	held := WithPrivacyReaders(r.server.deps, r.handler)
	r.current.Store(&held)
}

// The service-only exchange entry fixes this session, without naming a person or project.
const privacyReaderBrokerSession = "private-watch-service-control"

func requireServiceOnlyBrokerToken(t *testing.T, r *privacyRouteRig, token, subject string) {
	t.Helper()
	read := r.broker.Introspect(t, token)
	if !read.Active || read.Session == "" || read.ProjectScope != ciphertoken.ProjectScopeNamed ||
		read.Service != subject || read.Person != "" || len(read.Projects) != 0 {
		t.Fatalf("real broker introspection = %+v, want a live named service %s with no person or project", read, subject)
	}
}

// This ordinary route proves Dispatch accepted the broker credential independently of the
// reader permission: a mapped projected token would receive PRIVACY_READER_ROUTE here.
func requireBrokerTokenIsItsService(t *testing.T, r *privacyRouteRig, client *http.Client, token, subject string) {
	t.Helper()
	status, raw := r.dpop(client, token, http.MethodGet, "/api/v2/me")
	var me struct {
		Service *string `json:"service"`
		Person  *string `json:"person"`
	}
	if err := json.Unmarshal(raw, &me); err != nil || status != http.StatusOK || me.Service == nil || *me.Service != subject || me.Person != nil {
		t.Fatalf("GET /api/v2/me with a broker token = %d %s, want 200 naming service %s and no person", status, raw, subject)
	}
}

// A jti keeps the shared bearer distinct from the same subject's ordinary projected token.
func mintSharedBearer(t *testing.T, r *privacyRouteRig) string {
	t.Helper()
	claims := r.issuer.Claims(privacyReaderSubject, serviceTokenAudience)
	claims["jti"] = "dispatch-shared-bearer"
	return r.issuer.Mint(t, r.issuer.signing, claims)
}

// dpop sends method path to r's Dispatch with token under the DPoP scheme, through client, the real
// broker exchange's client bound to the token's key, and answers the status and the body.
func (r *privacyRouteRig) dpop(client *http.Client, token, method, path string) (int, []byte) {
	r.t.Helper()
	request, err := http.NewRequestWithContext(r.t.Context(), method, r.http.URL+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "DPoP "+token)
	response, err := client.Do(request)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return response.StatusCode, body
}

func requireStatusCode(t *testing.T, status int, raw []byte, wantStatus int, wantCode string) {
	t.Helper()
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &refusal)
	if status != wantStatus || (wantCode != "" && refusal.Code != wantCode) {
		t.Fatalf("answered %d %s, want %d %s", status, raw, wantStatus, wantCode)
	}
}

// refusedReaders requires DISPATCH_PRIVACY_READERS=setting to refuse startup, naming the setting
// and naming.
func refusedReaders(t *testing.T, setting, naming string) {
	t.Helper()
	readers, err := ParsePrivacyReaders(setting)
	if err == nil || readers != nil || !strings.Contains(err.Error(), "DISPATCH_PRIVACY_READERS") || !strings.Contains(err.Error(), naming) {
		t.Errorf("DISPATCH_PRIVACY_READERS=%q: %v, %v; want a refusal naming %q", setting, readers, err, naming)
	}
}

// TestAPrivateSessionWatchReadsOnlyItsProjectsPrivacy serves Dispatch on PostgreSQL over real HTTP,
// with the real broker's tokens and the fixture issuer's signed projected tokens, and one
// DISPATCH_PRIVACY_READERS entry binding the private watch's subject to PRIV. The project goes
// public, closing, private and back to public through the real routes and transitions, and each
// subtest runs in the state it names, in that order.
func TestAPrivateSessionWatchReadsOnlyItsProjectsPrivacy(t *testing.T) {
	t.Parallel()
	const otherDaemonProject = "OTHERD"
	const formerA, currentB, joining = "example/former-a", "example/current-b", "example/joining"
	r := newPrivacyRouteRig(t, func(c *privacyRigConfig) {
		c.daemon = true
		c.brokerOptions = append(c.brokerOptions, ciphertest.WithProjectDaemon(otherDaemonProject),
			ciphertest.WithServiceExchangeAccount(privacyReaderSubject, privacyReaderBrokerSession))
	})
	key := r.key
	r.defaultRepository(formerA)
	r.expect(http.MethodPost, "/api/v2/issues", "alice", map[string]any{"project": key, "title": "Work the private watch saves"}, http.StatusCreated, "")
	for _, project := range []string{"PUBX", "PRVX", otherDaemonProject} {
		createSuggestionProject(t, r.handler, project)
	}
	if _, err := r.database.Pool.Exec(t.Context(), `update projects set visibility='private' where key='PRVX'`); err != nil {
		t.Fatal(err)
	}
	otherDaemonToken, otherDaemonClient, _ := r.exchange(ciphertest.ProjectDaemonAccount(otherDaemonProject), "other-daemon")
	serviceToken, serviceClient, _ := r.exchange(privacyReaderSubject, "private-watch-broker")
	requireServiceOnlyBrokerToken(t, r, serviceToken, privacyReaderSubject)
	claims := func(subject string) map[string]any { return r.issuer.Claims(subject, serviceTokenAudience) }
	mint := func(t *testing.T, signed map[string]any) string { return r.issuer.Mint(t, r.issuer.signing, signed) }
	// Both controls carry the mapped subject: a real NoK broker token, and a valid JWT configured
	// as the shared bearer. Neither credential kind is a projected reader.
	sharedBearer := mintSharedBearer(t, r)
	r.options.privacyReaders = map[string]string{privacyReaderSubject: key}
	r.options.agentToken = sharedBearer
	faults := &statementFaults{}
	r.faulted(faults)
	r.holdReadersOutside()
	r.tokens["reader"] = mint(t, claims(privacyReaderSubject))
	r.tokens["agent-token"] = sharedBearer
	r.tokens["unlisted"] = mint(t, claims("system:serviceaccount:legion-priv-sessions:other-watch"))
	versions := []string{"v1", "v2"}
	privacyPath := func(version, project string) string { return "/api/" + version + "/projects/" + project + "/privacy" }
	poisoned := []string{projectPrivacyQuery, admittedRepositoriesQuery, access.VisibleProjectsSQL()}
	// readerAnswer reads PRIV's privacy at version as the reader and as alice, its owner: one
	// answer, in state, with the admitted list and the joins while closing or private alone.
	readerAnswer := func(t *testing.T, version, state string) (projectPrivacy, map[string]json.RawMessage) {
		t.Helper()
		s := r.on(t)
		raw := s.expect(http.MethodGet, privacyPath(version, key), "reader", nil, http.StatusOK, "")
		var got, want projectPrivacy
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(s.expect(http.MethodGet, privacyPath(version, key), "alice", nil, http.StatusOK, ""), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: the reader read %+v, the owner %+v", version, got, want)
		}
		_, admitted := fields["admitted_repositories"]
		_, joins := fields["repository_joins"]
		if closed := state != "public"; got.State != state || admitted != closed || joins != closed {
			t.Fatalf("%s: the reader read %s, want state %s", version, raw, state)
		}
		return got, fields
	}

	// Public.
	t.Run("ownPublicV1", func(t *testing.T) { readerAnswer(t, "v1", "public") })
	t.Run("ownPublicV2", func(t *testing.T) { readerAnswer(t, "v2", "public") })
	t.Run("ownR13WhilePublic", func(t *testing.T) {
		s := r.on(t)
		if got, want := s.admitted(key, "reader"), s.repositories(key).Repositories; !slices.Equal(got, want) || !slices.Equal(got, []string{formerA}) {
			t.Fatalf("the reader's public R13 = %q, R7 = %q, want %q", got, want, []string{formerA})
		}
	})
	t.Run("otherPublicProjectRefused", func(t *testing.T) {
		s := r.on(t)
		for _, version := range versions {
			if raw := s.expect(http.MethodGet, privacyPath(version, "PUBX"), "reader", nil, http.StatusNotFound, "PROJECT_NOT_FOUND"); bytes.Contains(raw, []byte(`"state"`)) {
				t.Fatalf("%s: the refusal carries the project's answer: %s", version, raw)
			}
			// The generic viewer of public projects answers it to a subject no entry lists.
			s.expect(http.MethodGet, privacyPath(version, "PUBX"), "unlisted", nil, http.StatusOK, "")
		}
	})
	t.Run("otherPrivateProjectRefused", func(t *testing.T) {
		s := r.on(t)
		for _, version := range versions {
			if raw := s.expect(http.MethodGet, privacyPath(version, "PRVX"), "reader", nil, http.StatusNotFound, "PROJECT_NOT_FOUND"); bytes.Contains(raw, []byte(`"state"`)) {
				t.Fatalf("%s: the refusal carries the project's answer: %s", version, raw)
			}
		}
	})
	t.Run("otherKeyRefusedBeforeProjectRead", func(t *testing.T) {
		s := r.on(t)
		defer faults.disarm()
		faults.arm(faultEveryRead, poisoned...)
		for _, project := range []string{"PUBX", "PRVX", "MISSING"} {
			for _, version := range versions {
				s.expect(http.MethodGet, privacyPath(version, project), "reader", nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
			}
		}
		if reached := faults.times(); reached != 0 {
			t.Fatalf("%d project reads before the refusal of another key, want none", reached)
		}
		// The poisoned pool is live: the reader's own key is read, and the read fails whole.
		status, raw := s.request(http.MethodGet, privacyPath("v2", key), "reader", nil)
		requireStatusCode(t, status, raw, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
		if faults.times() == 0 {
			t.Fatal("the own key's read did not reach the poisoned pool")
		}
	})
	for name, foreign := range map[string]string{"foreignPublicR13RefusedBeforeRead": "PUBX", "foreignPrivateR13RefusedBeforeRead": "PRVX"} {
		t.Run(name, func(t *testing.T) {
			s := r.on(t)
			defer faults.disarm()
			faults.arm(faultEveryRead, poisoned...)
			s.expect(http.MethodGet, admittedRepositoriesPath(foreign), "reader", nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
			if reached := faults.times(); reached != 0 {
				t.Fatalf("%s: %d project reads before the refusal, want none", foreign, reached)
			}
			status, raw := s.request(http.MethodGet, admittedRepositoriesPath(key), "reader", nil)
			requireUnreadAnswer(t, status, raw)
			if faults.times() == 0 {
				t.Fatal("the own key's read did not reach the poisoned pool")
			}
		})
	}
	t.Run("projectMutationRefused", func(t *testing.T) {
		s := r.on(t)
		before := s.repositories(key).Repositories
		for _, write := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPut, "/api/v1/projects/" + key + "/default-repository", map[string]string{"repo": "example/reader-write"}},
			{http.MethodPost, "/api/v2/issues", map[string]any{"project": key, "title": "Written by a privacy reader"}},
			{http.MethodPatch, "/api/v2/projects/" + key, map[string]any{"name": "Renamed by a privacy reader"}},
			{http.MethodPut, "/api/v2/projects/" + key + "/access/persons/bob", map[string]any{}},
			{http.MethodDelete, "/api/v2/projects/" + key + "/access/persons/alice", nil},
		} {
			s.expect(write.method, write.path, "reader", write.body, http.StatusForbidden, "PRIVACY_READER_ROUTE")
		}
		if after := s.repositories(key).Repositories; !slices.Equal(before, after) {
			t.Fatalf("a refused write changed the project: %q => %q", before, after)
		}
	})
	t.Run("otherReadsRefusedWithoutGenericFallback", func(t *testing.T) {
		s := r.on(t)
		for _, path := range []string{"/api/v2", "/api/v1", "/api/v2/projects", "/api/v1/projects", "/api/v2/issues?project=PUBX", "/api/v2/no-such-route", "/ws/live"} {
			s.expect(http.MethodGet, path, "reader", nil, http.StatusForbidden, "PRIVACY_READER_ROUTE")
		}
		s.expect(http.MethodGet, "/api/v2/projects", "unlisted", nil, http.StatusOK, "")
	})
	t.Run("otherAccessAndRepositoryRoutesRefused", func(t *testing.T) {
		s := r.on(t)
		for _, request := range []struct {
			method, path string
			body         any
		}{
			{http.MethodGet, "/api/v1/access/projects/" + key + "/repositories", nil},
			{http.MethodGet, "/api/v2/access-answers/" + key + "/repositories", nil},
			{http.MethodGet, "/api/v2/access-answers/" + key + "/admitted-repositories", nil},
			{http.MethodGet, "/api/v1/access/projects/" + key, nil},
			{http.MethodGet, "/api/v2/access-answers/" + key, nil},
			{http.MethodGet, "/api/v2/access/person?person=alice", nil},
			{http.MethodGet, "/api/v2/repositories/example/former-a/app-installation", nil},
			{http.MethodPost, "/api/v2/projects/" + key + "/privacy/repository-joins", map[string]string{"repository": "example/reader-join"}},
			{http.MethodPut, "/api/v2/projects/" + key + "/privacy/repository-joins/confirmations/ci-exchange",
				map[string]any{"repository": "example/reader-join", "requested_at": "2026-01-01T00:00:00.000000000Z", "count": 0}},
		} {
			s.expect(request.method, request.path, "reader", request.body, http.StatusForbidden, "PRIVACY_READER_ROUTE")
		}
	})
	t.Run("headAndWriteMethodsRefused", func(t *testing.T) {
		s := r.on(t)
		for _, path := range []string{privacyPath("v1", key), privacyPath("v2", key), admittedRepositoriesPath(key)} {
			// A GET route serves HEAD; the reader's entry grants the GET alone.
			s.expect(http.MethodHead, path, "reader", nil, http.StatusForbidden, "")
			for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
				s.expect(method, path, "reader", map[string]any{}, http.StatusForbidden, "PRIVACY_READER_ROUTE")
			}
			s.expect(http.MethodGet, path, "reader", nil, http.StatusOK, "")
		}
	})
	for name, change := range map[string]func(map[string]any){
		"wrongIssuerRefused":   func(signed map[string]any) { signed["iss"] = "https://oidc.example.invalid/other" },
		"wrongAudienceRefused": func(signed map[string]any) { signed["aud"] = []string{"envoy"} },
		"expiredTokenRefused": func(signed map[string]any) {
			signed["iat"] = time.Now().Add(-2 * time.Hour).Unix()
			signed["exp"] = time.Now().Add(-time.Hour).Unix()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := r.on(t)
			signed := claims(privacyReaderSubject)
			change(signed)
			token := mint(t, signed)
			for _, path := range []string{privacyPath("v1", key), privacyPath("v2", key), admittedRepositoriesPath(key)} {
				s.expect(http.MethodGet, path, token, nil, http.StatusUnauthorized, "OIDC_TOKEN_INVALID")
			}
		})
	}
	t.Run("wildcardEntryRefusesStart", func(t *testing.T) {
		for _, setting := range []string{
			privacyReaderSubject + "=*", "system:serviceaccount:legion-priv-sessions:*=PRIV", "system:serviceaccount:*:agent-session-watch=PRIV",
			"*=PRIV", privacyReaderSubject + "=PRIV system:serviceaccount:*:*=PUBX",
		} {
			refusedReaders(t, setting, "wildcard")
		}
	})
	t.Run("malformedEntryRefusesStart", func(t *testing.T) {
		for _, setting := range []string{
			privacyReaderSubject, privacyReaderSubject + "=", privacyReaderSubject + "=priv", privacyReaderSubject + "=P",
			privacyReaderSubject + "=PRIV=PRIV", "agent-session-watch=PRIV", "=PRIV",
			"system:serviceaccount:legion-priv-sessions:agent-session-watch:extra=PRIV",
			"system:serviceaccount:Legion-Priv-Sessions:agent-session-watch=PRIV",
			privacyReaderSubject + "=PRIV,system:serviceaccount:legion-pubx-sessions:agent-session-watch=PUBX",
		} {
			refusedReaders(t, setting, "is not <subject>=<KEY>")
		}
		readers, err := ParsePrivacyReaders("\n " + privacyReaderSubject + "=PRIV\tsystem:serviceaccount:legion-pubx-sessions:agent-session-watch=PUBX ")
		if err != nil || len(readers) != 2 || readers[privacyReaderSubject] != "PRIV" || readers["system:serviceaccount:legion-pubx-sessions:agent-session-watch"] != "PUBX" {
			t.Fatalf("two well-formed entries = %v, %v", readers, err)
		}
	})
	t.Run("duplicateSubjectRefusesStart", func(t *testing.T) {
		for _, setting := range []string{privacyReaderSubject + "=PRIV " + privacyReaderSubject + "=PRIV", privacyReaderSubject + "=PRIV\n" + privacyReaderSubject + "=PUBX"} {
			refusedReaders(t, setting, "twice")
		}
	})
	t.Run("defaultAccountRefusesStart", func(t *testing.T) {
		for _, setting := range []string{"system:serviceaccount:legion-priv-sessions:default=PRIV", privacyReaderSubject + "=PRIV system:serviceaccount:legion-pubx-sessions:default=PUBX"} {
			refusedReaders(t, setting, "default service account")
		}
	})

	// Closing, with an open join and the shared watch's confirmation.
	since := r.close()
	join := r.join(joining)
	r.confirm("session-watch", since)
	t.Run("ownClosingV1", func(t *testing.T) { readerAnswer(t, "v1", "closing") })
	t.Run("ownClosingV2", func(t *testing.T) { readerAnswer(t, "v2", "closing") })
	t.Run("transitionTimesAndConfirmationsAreCurrent", func(t *testing.T) {
		for _, version := range versions {
			got, _ := readerAnswer(t, version, "closing")
			if got.ClosingSince == nil || !got.ClosingSince.Equal(since) || got.PublicSince != nil {
				t.Fatalf("%s: the reader read closing_since %v, public_since %v; want %v and none", version, got.ClosingSince, got.PublicSince, since)
			}
			if !slices.ContainsFunc(got.Confirmations, func(c closingConfirmation) bool { return c.Stopper == "session-watch" && c.ClosingSince.Equal(since) }) {
				t.Fatalf("%s: the reader read the confirmations %+v, want the shared watch's of %v", version, got.Confirmations, since)
			}
		}
	})
	t.Run("admittedListExcludesOpenJoins", func(t *testing.T) {
		s := r.on(t)
		got, _ := readerAnswer(t, "v2", "closing")
		if names := access.RepositoryNames(*got.AdmittedRepositories); !slices.Equal(names, []string{formerA}) {
			t.Fatalf("the reader's admitted repositories = %q, want %q alone", names, []string{formerA})
		}
		if !slices.ContainsFunc(*got.RepositoryJoins, func(open access.RepositoryJoin) bool {
			return open.Repository == join.Repository && open.State == "pending"
		}) {
			t.Fatalf("the reader's joins %+v lack the open join of %s", *got.RepositoryJoins, join.Repository)
		}
		if listed := s.admitted(key, "reader"); !slices.Equal(listed, []string{formerA}) {
			t.Fatalf("the reader's R13 = %q, want %q alone", listed, []string{formerA})
		}
	})
	t.Run("ownR13WhileClosing", func(t *testing.T) {
		s := r.on(t)
		if got, want := s.admitted(key, "reader"), s.admitted(key, "access"); !slices.Equal(got, want) || !slices.Equal(got, []string{formerA}) {
			t.Fatalf("the reader's closing R13 = %q, an access account's %q", got, want)
		}
	})
	t.Run("closingConfirmationRefused", func(t *testing.T) {
		s := r.on(t)
		before := s.privacy("alice").Confirmations
		for _, stopper := range []string{"session-watch", "store-fence", "scheduler", "daemon"} {
			for _, version := range versions {
				s.expect(http.MethodPut, "/api/"+version+"/projects/"+key+"/privacy/confirmations/"+stopper, "reader", s.proof(stopper, since), http.StatusForbidden, "PRIVACY_READER_ROUTE")
			}
		}
		if after := s.privacy("alice").Confirmations; !reflect.DeepEqual(before, after) {
			t.Fatalf("a refused confirmation changed the record: %+v => %+v", before, after)
		}
	})

	// Private.
	r.confirmExcept(since)
	r.ageFloor()
	r.completeCode("")
	t.Run("ownPrivateV1", func(t *testing.T) { readerAnswer(t, "v1", "private") })
	t.Run("ownPrivateV2", func(t *testing.T) { readerAnswer(t, "v2", "private") })
	t.Run("ownR13WhilePrivate", func(t *testing.T) {
		s := r.on(t)
		if got, want := s.admitted(key, "reader"), s.admitted(key, "access"); !slices.Equal(got, want) || !slices.Equal(got, []string{formerA}) {
			t.Fatalf("the reader's private R13 = %q, an access account's %q", got, want)
		}
	})
	t.Run("unlistedSubjectCannotReadPrivateK", func(t *testing.T) {
		s := r.on(t)
		for _, version := range versions {
			if raw := s.expect(http.MethodGet, privacyPath(version, key), "unlisted", nil, http.StatusNotFound, "PROJECT_NOT_FOUND"); bytes.Contains(raw, []byte(formerA)) || bytes.Contains(raw, []byte(`"state"`)) {
				t.Fatalf("%s: the refusal carries the private project's answer: %s", version, raw)
			}
		}
		s.expect(http.MethodGet, admittedRepositoriesPath(key), "unlisted", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
	})
	t.Run("exactSubjectNotNamespacePrefixOrCase", func(t *testing.T) {
		s := r.on(t)
		for _, subject := range []string{
			"system:serviceaccount:legion-priv-sessions:agent-session-wat", privacyReaderSubject + "-2",
			"system:serviceaccount:legion-priv-sessions:Agent-Session-Watch", "system:serviceaccount:LEGION-PRIV-SESSIONS:agent-session-watch",
			"system:serviceaccount:legion-priv-sessions", "system:serviceaccount:legion-priv:agent-session-watch",
		} {
			token := mint(t, claims(subject))
			for _, version := range versions {
				s.expect(http.MethodGet, privacyPath(version, key), token, nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
			}
			s.expect(http.MethodGet, admittedRepositoriesPath(key), token, nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
			// Nor is it held to a reader's routes: it reads as the generic caller it is.
			s.expect(http.MethodGet, privacyPath("v2", "PUBX"), token, nil, http.StatusOK, "")
		}
	})
	t.Run("brokerTokenWithoutKDoesNotGetReaderPermission", func(t *testing.T) {
		s := r.on(t)
		requireBrokerTokenIsItsService(t, s, serviceClient, serviceToken, privacyReaderSubject)
		for _, version := range versions {
			status, raw := s.dpop(serviceClient, serviceToken, http.MethodGet, privacyPath(version, key))
			requireStatusCode(t, status, raw, http.StatusNotFound, "PROJECT_NOT_FOUND")
		}
		status, raw := s.dpop(serviceClient, serviceToken, http.MethodGet, admittedRepositoriesPath(key))
		requireStatusCode(t, status, raw, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		// An independently scoped daemon remains confined to the private keys its token lists.
		for _, version := range versions {
			status, raw = s.dpop(otherDaemonClient, otherDaemonToken, http.MethodGet, privacyPath(version, key))
			requireStatusCode(t, status, raw, http.StatusNotFound, "PROJECT_NOT_FOUND")
		}
		status, raw = s.dpop(otherDaemonClient, otherDaemonToken, http.MethodGet, privacyPath("v2", otherDaemonProject))
		requireStatusCode(t, status, raw, http.StatusOK, "")
		s.expect(http.MethodGet, privacyPath("v2", key), "reader", nil, http.StatusOK, "")
	})
	t.Run("brokerTokenListingKDoesNotGainR13Permission", func(t *testing.T) {
		s := r.on(t)
		s.expect(http.MethodGet, admittedRepositoriesPath(key), "daemon", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		// The daemon's own reads are unchanged: a broker token is no privacy reader.
		s.expect(http.MethodGet, privacyPath("v2", key), "daemon", nil, http.StatusOK, "")
		s.expect(http.MethodGet, privacyPath("v2", "PUBX"), "daemon", nil, http.StatusOK, "")
	})
	t.Run("sharedBearerDoesNotGetReaderPermission", func(t *testing.T) {
		s := r.on(t)
		for _, version := range versions {
			s.expect(http.MethodGet, privacyPath(version, key), "agent-token", nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
		}
		s.expect(http.MethodGet, admittedRepositoriesPath(key), "agent-token", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		s.expect(http.MethodGet, privacyPath("v2", "PUBX"), "agent-token", nil, http.StatusOK, "")
	})
	t.Run("unsetSettingAddsNoPermission", func(t *testing.T) {
		for _, setting := range []string{"", " \n\t "} {
			if readers, err := ParsePrivacyReaders(setting); err != nil || readers != nil {
				t.Fatalf("DISPATCH_PRIVACY_READERS=%q = %v, %v; want no reader", setting, readers, err)
			}
		}
		// A second server on the same database, as a deployment that sets no entry serves it.
		options := r.options
		options.privacyReaders, options.system = nil, nil
		handler, _, _, _ := newRegisteredTestServer(t, options)
		reader := r.tokens["reader"]
		for _, version := range versions {
			requireAccessTokenStatus(t, agentRequest(t, handler, http.MethodGet, privacyPath(version, key), nil, reader), http.StatusNotFound, "PROJECT_NOT_FOUND")
			requireAccessTokenStatus(t, agentRequest(t, handler, http.MethodGet, privacyPath(version, "PUBX"), nil, reader), http.StatusOK, "")
		}
		requireAccessTokenStatus(t, agentRequest(t, handler, http.MethodGet, admittedRepositoriesPath(key), nil, reader), http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		requireAccessTokenStatus(t, agentRequest(t, handler, http.MethodGet, "/api/v2/projects", nil, reader), http.StatusOK, "")
		requireAccessTokenStatus(t, agentRequest(t, handler, http.MethodHead, privacyPath("v2", "PUBX"), nil, reader), http.StatusOK, "")
	})
	t.Run("otherCallersUnchanged", func(t *testing.T) {
		s := r.on(t)
		s.admitted(key, "access")
		s.repositories(key)
		for _, who := range []string{"alice", "session-watch", "store-fence", "daemon"} {
			s.expect(http.MethodGet, privacyPath("v2", key), who, nil, http.StatusOK, "")
		}
		s.expect(http.MethodGet, privacyPath("v2", key), "bob", nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
		s.admitted(key, "session-watch")
		s.expect(http.MethodGet, admittedRepositoriesPath(key), "store-fence", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
		for _, who := range []string{"alice", "agent-token", "unlisted", "daemon"} {
			s.expect(http.MethodGet, "/api/v2/projects", who, nil, http.StatusOK, "")
		}
	})

	// Returned to public.
	r.public()
	returned := r.privacy("alice")
	if returned.PublicSince == nil {
		t.Fatal("the return named no public_since")
	}
	t.Run("returnConfirmationRefused", func(t *testing.T) {
		s := r.on(t)
		for _, stopper := range []string{"daemon", "store-fence"} {
			for _, version := range versions {
				s.expect(http.MethodPut, "/api/"+version+"/projects/"+key+"/privacy/return-confirmations/"+stopper, "reader",
					map[string]any{"public_since": returned.PublicSince}, http.StatusForbidden, "PRIVACY_READER_ROUTE")
			}
		}
		if got := s.privacy("alice").ReturnConfirmations; len(got) != 0 {
			t.Fatalf("a refused return confirmation was recorded: %+v", got)
		}
	})
	for _, stopper := range []string{"daemon", "store-fence"} {
		r.expect(http.MethodPut, "/api/v2/projects/"+key+"/privacy/return-confirmations/"+stopper, stopper, map[string]any{"public_since": returned.PublicSince}, http.StatusOK, "")
	}
	t.Run("ownReturnToPublicV1", func(t *testing.T) {
		got, _ := readerAnswer(t, "v1", "public")
		if got.PublicSince == nil || !got.PublicSince.Equal(*returned.PublicSince) || got.ClosingSince != nil || len(got.ReturnConfirmations) != 2 {
			t.Fatalf("the reader's returned answer %+v, want public_since %v and both return confirmations", got, *returned.PublicSince)
		}
	})
	t.Run("ownReturnToPublicV2", func(t *testing.T) {
		got, _ := readerAnswer(t, "v2", "public")
		if got.PublicSince == nil || !got.PublicSince.Equal(*returned.PublicSince) || got.ClosingSince != nil || len(got.ReturnConfirmations) != 2 {
			t.Fatalf("the reader's returned answer %+v, want public_since %v and both return confirmations", got, *returned.PublicSince)
		}
	})
	t.Run("returnPublicAnswerOmitsAdmittedList", func(t *testing.T) {
		for _, version := range versions {
			if _, fields := readerAnswer(t, version, "public"); fields["admitted_repositories"] != nil || fields["repository_joins"] != nil {
				t.Fatalf("%s: the returned public answer lists %s and %s", version, fields["admitted_repositories"], fields["repository_joins"])
			}
		}
	})
	// The project's work now resolves to B alone, and a fresh server reads the database anew.
	r.defaultRepository(currentB)
	r.restart()
	r.holdReadersOutside()
	t.Run("freshR13AfterPublicReturn", func(t *testing.T) {
		s := r.on(t)
		got := s.admitted(key, "reader")
		if want := s.repositories(key).Repositories; !slices.Equal(got, want) || !slices.Equal(got, []string{currentB}) || slices.Contains(got, formerA) {
			t.Fatalf("R13 after the return and a restart = %q, R7 = %q, want %q and not %s", got, want, []string{currentB}, formerA)
		}
	})
}

func TestPrivacyReaderSettingsUseExactNonDefaultSubjects(t *testing.T) {
	t.Parallel()
	const second = "system:serviceaccount:default:another-watch"
	readers, err := ParsePrivacyReaders(" \n" + privacyReaderSubject + "=PRIV\t" + second + "=PRIV\n")
	if err != nil || !reflect.DeepEqual(readers, map[string]string{privacyReaderSubject: "PRIV", second: "PRIV"}) {
		t.Fatalf("different dedicated accounts, including one in namespace default: %v, %v", readers, err)
	}
	for _, setting := range []string{"", " \t\n"} {
		if readers, err := ParsePrivacyReaders(setting); err != nil || readers != nil {
			t.Errorf("unset %q: %v, %v", setting, readers, err)
		}
	}
	for _, setting := range []string{
		privacyReaderSubject, privacyReaderSubject + "=", privacyReaderSubject + "=priv",
		privacyReaderSubject + "=PRIV=PUBX", privacyReaderSubject + "=*",
		"system:serviceaccount:*:watch=PRIV", "system:serviceaccount:ns:default=PRIV",
		privacyReaderSubject + "=PRIV " + privacyReaderSubject + "=PRIV",
		privacyReaderSubject + "=PRIV " + privacyReaderSubject + "=PUBX",
		"system:serviceaccount:ns:watch:extra=PRIV", "watch=PRIV",
	} {
		readers, err := ParsePrivacyReaders(setting)
		if err == nil || readers != nil || !strings.Contains(err.Error(), "DISPATCH_PRIVACY_READERS") {
			t.Errorf("accepted %q: %v, %v", setting, readers, err)
		}
	}
	// Without a configured verifier a JWT-shaped bearer is not a projected credential.
	ran := false
	handler := WithPrivacyReaders(Deps{PrivacyReaders: readers}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran = true }))
	request := httptest.NewRequest(http.MethodGet, "/api/v2/projects", nil)
	issuer := newServiceTokenIssuer(t)
	request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, issuer.signing, issuer.Claims(privacyReaderSubject, serviceTokenAudience)))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if !ran {
		t.Fatal("the setting without an OIDC verifier added a permission or refusal")
	}
}

// Walk the same route rows and handler chains as the read-only census, then the real register
// mounts recorded by recordingMux. Expectations name the three paths independently of the gate.
func TestEveryDispatchAPIMountEnforcesThePrivacyReaderBoundary(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	_, _, deps, served := newRegisteredTestServer(t, testServerOptions{
		testHooks: true, oidc: issuer.verifier(t), privacyReaders: map[string]string{privacyReaderSubject: "TEST"},
	})
	mux := newRecordingMux()
	recorded := register(mux, t.Context(), deps)
	t.Cleanup(func() { waitBackgroundOf(t, recorded) })
	handler := WithPrivacyReaders(deps, mux)
	token := issuer.Mint(t, issuer.signing, issuer.Claims(privacyReaderSubject, serviceTokenAudience))
	own := map[string]bool{
		"/api/v1/projects/TEST/privacy": true, "/api/v2/projects/TEST/privacy": true,
		"/api/v1/access/projects/TEST/admitted-repositories": true,
	}
	foreign := map[string]bool{
		"/api/v1/projects/OTHER/privacy": true, "/api/v2/projects/OTHER/privacy": true,
		"/api/v1/access/projects/OTHER/admitted-repositories": true,
	}
	probe := func(method, path string) *http.Request {
		r := httptest.NewRequest(method, testServerURL+path, strings.NewReader(`{}`))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	check := func(label, method, path string, response *httptest.ResponseRecorder, allowedStatus int) {
		t.Helper()
		status, code := http.StatusForbidden, "PRIVACY_READER_ROUTE"
		if method == http.MethodGet && own[path] {
			status, code = allowedStatus, ""
			if allowedStatus == http.StatusNotFound {
				code = "PROJECT_NOT_FOUND"
			}
		} else if method == http.MethodGet && foreign[path] {
			status, code = http.StatusNotFound, "PROJECT_NOT_FOUND"
		}
		refusal := gateRefusalOf(response)
		if response.Code != status || (code != "" && refusal.Code != code) {
			t.Errorf("%s: %s %s = %d %s, want %d %s", label, method, path, response.Code, response.Body.String(), status, code)
		}
	}
	table := readOnlyTable()
	mounted := map[string]bool{}
	for _, pattern := range mux.mounted() {
		mounted[pattern] = true
	}
	declared := 0
	for _, declaration := range routeRegistry {
		if !mounted[declaration.Method+" "+declaration.Pattern] {
			t.Errorf("declared route is not mounted: %s %s", declaration.Method, declaration.Pattern)
		}
		declared++
	}
	walked, allowed := 0, 0
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		if !mounted[name] {
			t.Errorf("the table's row is not mounted: %s", name)
		}
		path := readOnlyProbePath(route.Pattern)
		for _, method := range []string{route.Method, http.MethodHead, "PROBE"} {
			ran := 0
			row := route
			row.Handler = func(w http.ResponseWriter, r *http.Request) {
				ran++
				if authorization, ok := privacyAuthorization(r); !ok || authorization.key != "TEST" {
					t.Error("the allowed chain lost its verified, pinned key")
				}
				w.WriteHeader(http.StatusNoContent)
			}
			response := httptest.NewRecorder()
			WithPrivacyReaders(deps, served.routeHandler(row)).ServeHTTP(response, probe(method, path))
			check("row chain", method, path, response, http.StatusNoContent)
			wantRan := 0
			if method == http.MethodGet && own[path] {
				wantRan = 1
			}
			if ran != wantRan {
				t.Errorf("%s %s ran its handler %d times, want %d", method, path, ran, wantRan)
			}
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, probe(method, path))
			// No TEST project exists. An allowed read reaches its real serializer and returns 404,
			// while every other row must have the boundary's 403, not another permission's error.
			check("mounted server", method, path, response, http.StatusNotFound)
		}
		if route.Method == http.MethodGet && own[path] {
			allowed++
		}
		walked++
	}
	for path := range foreign {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, probe(http.MethodGet, path))
		check("foreign key", http.MethodGet, path, response, http.StatusOK)
	}
	for _, path := range []string{
		"/api/v1/unknown-reader-route", "/api/v2/unknown-reader-route", "/ws/live",
		"/ws/doc/00000000-0000-0000-0000-000000000001", "/auth/whoami", "/unknown-reader-path",
		"/api/v1/projects/TEST/privacy/", "/api/v2/projects/TEST//privacy", "/api/v2/projects/TEST/../TEST/privacy",
		"/api/v2/projects/TEST%2fprivacy", "/api/v1/access/projects/TEST%2Fextra/admitted-repositories",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, "PROBE"} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, probe(method, path))
			check("auxiliary or unknown", method, path, response, http.StatusOK)
		}
	}
	want := len(served.routeIndex) + len(served.routeIndexV2)
	if declared == 0 || walked == 0 || walked != want || allowed != 3 {
		t.Fatalf("declared=%d, walked=%d, mounted table=%d, allowed=%d; want every row and exactly three GETs", declared, walked, want, allowed)
	}
	t.Logf("walked %d rows, %d legacy declarations, HEAD, unknown methods/paths and auxiliary mounts; exactly three own-key GETs", walked, declared)
}

func TestPrivacyReaderBoundaryDoesNotFreezeOrdinaryCredentialExpiry(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now().UTC().Truncate(time.Second))
	issuer := oidctest.NewOn(t, clk)
	key := issuer.PublishKey(t, "expiry-key")
	verifier, err := oidc.NewOn(t.Context(), issuer.URL(), serviceTokenAudience, clk)
	if err != nil {
		t.Fatal(err)
	}
	const ordinary = "system:serviceaccount:public-sessions:unlisted-watch"
	s := &server{deps: Deps{OIDC: verifier, PrivacyReaders: map[string]string{privacyReaderSubject: "PRIV"}}}
	var carried *http.Request
	handler := s.withPrivacyReaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		carried = r
		actor, _, err := s.optionalActor(r)
		if err != nil || actor.Service == nil || *actor.Service != ordinary {
			t.Fatalf("ordinary caller at admission: %+v, %v", actor, err)
		}
		if _, reader := privacyAuthorization(r); reader {
			t.Fatal("an unlisted projected caller became a reader")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, testServerURL+"/ws/live", nil)
	request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, key, issuer.Claims(ordinary, serviceTokenAudience)))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || carried == nil {
		t.Fatalf("socket admission seam = %d %s", response.Code, response.Body.String())
	}
	if err := s.callerStillResolves(carried); err != nil {
		t.Fatalf("live ordinary credential before expiry: %v", err)
	}
	clk.Advance(2 * time.Hour)
	err = s.callerStillResolves(carried)
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.code != apicode.OIDCTokenInvalid {
		t.Fatalf("the existing heartbeat reused its admission cache after expiry: %v", err)
	}
}

func TestPrivacyReaderBoundaryPreservesIndependentBrokerPermissions(t *testing.T) {
	t.Parallel()
	const other = "OTHERD"
	r := newPrivacyRouteRig(t, func(c *privacyRigConfig) {
		c.daemon = true
		c.brokerOptions = append(c.brokerOptions, ciphertest.WithProjectDaemon(other),
			ciphertest.WithServiceExchangeAccount(privacyReaderSubject, privacyReaderBrokerSession))
	})
	createSuggestionProject(t, r.handler, other)
	token, client, _ := r.exchange(privacyReaderSubject, "independent-reader-control")
	requireServiceOnlyBrokerToken(t, r, token, privacyReaderSubject)
	sharedBearer := mintSharedBearer(t, r)
	r.options.privacyReaders = map[string]string{privacyReaderSubject: r.key}
	r.options.agentToken = sharedBearer
	r.restart()
	r.holdReadersOutside()
	since := r.close()
	r.confirmExcept(since)
	r.ageFloor()
	r.completeCode("")
	path := "/api/v2/projects/" + r.key + "/privacy"
	requireBrokerTokenIsItsService(t, r, client, token, privacyReaderSubject)
	status, raw := r.dpop(client, token, http.MethodGet, path)
	requireStatusCode(t, status, raw, http.StatusNotFound, "PROJECT_NOT_FOUND")
	status, raw = r.dpop(client, token, http.MethodGet, "/api/v2/projects/"+other+"/privacy")
	requireStatusCode(t, status, raw, http.StatusOK, "")
	status, raw = r.dpop(r.daemonClient, r.daemonToken, http.MethodGet, path)
	requireStatusCode(t, status, raw, http.StatusOK, "")
	status, raw = r.dpop(r.daemonClient, r.daemonToken, http.MethodGet, "/api/v2/projects")
	requireStatusCode(t, status, raw, http.StatusOK, "")
	status, raw = r.dpop(client, token, http.MethodGet, admittedRepositoriesPath(r.key))
	requireStatusCode(t, status, raw, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED")
	r.tokens["same-service-projected"] = r.issuer.Mint(t, r.issuer.signing, r.issuer.Claims(privacyReaderSubject, serviceTokenAudience))
	r.expect(http.MethodGet, path, "same-service-projected", nil, http.StatusOK, "")
	// The deployment's shared bearer has precedence even though it is a valid mapped JWT.
	r.expect(http.MethodGet, path, sharedBearer, nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
	// Another directly verified, unlisted subject shares the scope-less credential, not the
	// first request's reader authorization.
	unlisted := r.issuer.Mint(t, r.issuer.signing, r.issuer.Claims("system:serviceaccount:public-sessions:ordinary-watch", serviceTokenAudience))
	r.expect(http.MethodGet, path, unlisted, nil, http.StatusNotFound, "PROJECT_NOT_FOUND")
	r.expect(http.MethodGet, "/api/v2/projects/"+other+"/privacy", unlisted, nil, http.StatusOK, "")
}
