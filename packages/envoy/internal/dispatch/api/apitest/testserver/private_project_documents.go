//go:build testhooks

package testserver

import (
	"cmp"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type DocumentPlace struct {
	Project, Issue, IssueSlug, Document, DocumentSlug, Number string
}

var MissingPlace = DocumentPlace{Project: apitest.MissingProject, Issue: apitest.MissingIssue, IssueSlug: "spec", Document: apitest.MissingDocument, DocumentSlug: "handbook-md"}

func (place DocumentPlace) Path(pattern string) string {
	key, slug := place.Project, place.DocumentSlug
	if strings.Contains(pattern, "/issues/{key}") {
		key, slug = place.Issue, place.IssueSlug
	}
	number := cmp.Or(place.Number, "1")
	return strings.NewReplacer("{id}", place.Document, "{key}", key, "{slug}", slug, "{block_id}", "b1",
		"{number}", number, "{session_id}", "s1", "{point}", "x", "{kind}", "document").Replace(pattern)
}

func (place DocumentPlace) As(private, base DocumentPlace, extra string) *strings.Replacer {
	pairs := []string{place.Document, private.Document, apitest.MissingDocument, base.Document, strings.ToUpper(apitest.MissingDocument), strings.ToUpper(base.Document),
		apitest.MissingIssue, private.Issue, apitest.MissingProject, private.Project}
	if from, to, ok := strings.Cut(extra, "="); ok {
		pairs = append([]string{from, to}, pairs...)
	}
	return strings.NewReplacer(pairs...)
}

func (place DocumentPlace) Address() string {
	return "dispatch://" + place.Project + "/artifact/" + place.DocumentSlug
}

func (place DocumentPlace) MissingAs(comment string) *strings.Replacer {
	return strings.NewReplacer(apitest.MissingDocument, place.Document, apitest.MissingComment, comment, apitest.MissingIssue, place.Issue,
		apitest.MissingProject, place.Project)
}

type PrivateDocumentRig struct {
	*PrivateProjectRig
	Private, Public DocumentPlace
}

func NewPrivateDocumentRig(t *testing.T, serving TestServerOptions, options ...func(*ciphertoken.Options)) *PrivateDocumentRig {
	t.Helper()
	rig := &PrivateDocumentRig{PrivateProjectRig: NewPrivateProjectRig(t, serving, options...)}
	rig.Public = rig.Place(t, apitest.BrokerTestProject)
	rig.Private = rig.Place(t, apitest.PrivateTestProject)
	SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	rig.MakePrivate(t)
	return rig
}

func (rig *PrivateDocumentRig) Place(t *testing.T, project string) DocumentPlace {
	t.Helper()
	key := rig.Issue(t, project, "The documents of "+project, map[string]any{"spec": "# Spec\n\nThe spec of " + project + ".\n"})
	issue := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+key, nil, apitest.BrokerTestPerson)
	apitest.RequireTaken(t, "read "+key, issue, http.StatusOK)
	spec := apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
		"/api/v1/artifacts/"+apitest.DecodeBody[struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, issue).PrimaryArtifactID, nil, apitest.BrokerTestPerson)
	apitest.RequireTaken(t, "read "+key+"'s spec", spec, http.StatusOK)
	document := CreateProjectDocument(t, rig.Handler, project, "handbook.md", "# Handbook\n\nThe handbook of "+project+".\n\n:::ask{#"+
		apitest.HandbookQuestion+" urgency=\"med\" multiple=\"false\"}\nIs the handbook of "+project+" current?\n\n- Yes: It is.\n- No: It is not.\n:::\n")
	return DocumentPlace{Project: project, Issue: key, IssueSlug: apitest.DecodeBody[struct {
		Slug string `json:"slug"`
	}](t, spec).Slug, Document: document.ID, DocumentSlug: document.Slug}
}

// gate holds each such route on that row (sightPath), or the document check does (withinSeenDocument).
func DocumentPathOf(route core.ApiRouteForTest) core.ProjectPathForTest {
	switch of := api.DocumentRowOfForTest(route); {
	case of == core.ProjectPathArtifactForTest:
		return of
	case access.HoldsSegmentsForTest(route.Pattern, "/issues/{key}/artifacts"):
		return core.ProjectPathIssueForTest
	case access.HoldsSegmentsForTest(route.Pattern, "/projects/{key}/artifacts"):
		return core.ProjectPathProjectForTest
	default:
		return of
	}
}

func NamesADocument(route core.ApiRouteForTest) bool {
	return route.IDs != nil && route.IDs.Kind == "artifact" || strings.Contains(route.Pattern, "/artifacts/{id}") ||
		strings.Contains(route.Pattern, "/issues/{key}/artifacts") || strings.Contains(route.Pattern, "/projects/{key}/artifacts") ||
		strings.Contains(route.Pattern, "/marks/{kind}/{id}")
}

func TargetWildcard(route core.ApiRouteForTest) string {
	if of := DocumentPathOf(route); of == core.ProjectPathIssueForTest || of == core.ProjectPathProjectForTest {
		return "key"
	}
	return "id"
}

// RestrictedCallers is a restricted member whom the scoped token's project names and no other project does.
func (rig *PrivateDocumentRig) RestrictedCallers(t *testing.T) []apitest.DocumentCaller {
	t.Helper()
	SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	token := apitest.MintPersonalToken(t, rig.Handler, apitest.AccessRestricted, "the restricted member's token", nil).Token
	return []apitest.DocumentCaller{
		{Name: "by a restricted member at a browser", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.AccessRestricted) }},
		{Name: "by a restricted member's personal token", Present: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }},
	}
}

// AddressCallers is each kind of caller that a comparison of two addresses sends: those of DeniedCallers,
// CredentialCallers and RestrictedCallers, and the owner.
func (rig *PrivateDocumentRig) AddressCallers(t *testing.T) []apitest.DocumentCaller {
	t.Helper()
	return append(slices.Concat(rig.DeniedCallers(t), rig.CredentialCallers(t), rig.RestrictedCallers(t)),
		apitest.DocumentCaller{Name: "by the owner's session token that names the private project", Present: rig.Presenting(t, apitest.NamingToken)},
		apitest.DocumentCaller{Name: "by the owner at a browser", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.BrokerTestPerson) }})
}

func (rig *PrivateDocumentRig) DeniedCallers(t *testing.T) []apitest.DocumentCaller {
	t.Helper()
	token := apitest.MintPersonalToken(t, rig.Handler, apitest.UnlistedPerson, "the unlisted person's token", nil).Token
	return []apitest.DocumentCaller{
		{Name: "at a browser", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.UnlistedPerson) }},
		{Name: "by a personal token", Present: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }},
		{Name: "with no credential", Present: func(*http.Request) {}, Anonymous: true},
	}
}

// id, as a target that resolves to nothing, 403 PROJECT_SCOPE (withinProjectScope); the document
func (rig *PrivateDocumentRig) CredentialCallers(t *testing.T) []apitest.DocumentCaller {
	t.Helper()
	const personScoped = "the unlisted person's person-scoped token"
	held := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	held.Person = apitest.UnlistedPerson
	rig.Broker.Says(personScoped, held)
	broker := func(token string) func(*http.Request) { return rig.Presenting(t, token) }
	shared := func(r *http.Request) { r.Header.Set("Authorization", "Bearer agent-token") }
	refusing := func(code apicode.Code, routes ...string) map[string]apicode.Code {
		refuses := map[string]apicode.Code{}
		for _, route := range routes {
			refuses[route] = code
		}
		return refuses
	}
	removals := []string{"DELETE /api/v1/artifacts/{id}", "DELETE /api/v2/artifacts/{id}", "DELETE /api/v2/documents/{id}"}
	restores := []string{"POST /api/v1/artifacts/{id}/restores", "POST /api/v2/artifacts/{id}/restores"}
	namingNoWriter := refusing(apicode.ActorKind, restores...)
	maps.Copy(namingNoWriter, refusing(apicode.OAuthScopeRequired, removals...))
	const anotherSession = "a-session-the-token-did-not-prove"
	return []apitest.DocumentCaller{
		{Name: "by an agent's broker token that names another project", Present: broker(apitest.ScopedToken), Refuses: refusing(apicode.OAuthScopeRequired, removals...)},
		{Name: "by the unlisted person's broker token that names the private project", Present: broker(rig.NamingTokenOf(apitest.UnlistedPerson)),
			Refuses: refusing(apicode.OAuthScopeRequired, removals...), WritesByIDAlone: true},
		{Name: "by the deployment's shared session token naming its session", Present: shared,
			Body: `{"actor":{"kind":"session","id":"abcdef0123456789"}}`, Refuses: refusing(apicode.OAuthScopeRequired, removals...)},
		{Name: "by the deployment's shared session token naming no writer", Present: shared, Refuses: namingNoWriter},
		{Name: "by the person-scoped broker token, its session parameter naming another session", Present: broker(personScoped),
			Session: anotherSession, Refuses: refusing(apicode.ActorSessionMismatch, removals...)},
		{Name: "by the person-scoped broker token, its actor naming another session", Present: broker(personScoped),
			Body: `{"actor":{"kind":"session","id":"` + anotherSession + `"}}`, Refuses: refusing(apicode.ActorSessionMismatch, restores...)},
	}
}

func (rig *PrivateDocumentRig) Answer(caller apitest.DocumentCaller, method, target, body, key string) *httptest.ResponseRecorder {
	return rig.answerOn(rig.Handler, caller, method, target, body, key)
}

func (rig *PrivateDocumentRig) answerOn(handler http.Handler, caller apitest.DocumentCaller, method, target, body, key string) *httptest.ResponseRecorder {
	if body == "" && method != http.MethodGet {
		body = caller.Body
	}
	if caller.Session != "" {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		target += separator + "session=" + url.QueryEscape(caller.Session)
	}
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	caller.Present(request)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
