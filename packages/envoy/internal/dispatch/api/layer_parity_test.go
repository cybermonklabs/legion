package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type layerVerdict struct {
	passed  bool
	refusal handlerRefusal
}

func servedRoute(t *testing.T, served *server, name string) apiRoute {
	t.Helper()
	for _, route := range served.routes() {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the table mounts no %s", name)
	return apiRoute{}
}

func versionedRequest(route apiRoute, r *http.Request) *http.Request {
	var versioned *http.Request
	withAPIVersion(route.Version, func(_ http.ResponseWriter, r *http.Request) { versioned = r })(httptest.NewRecorder(), r)
	return versioned
}

func gateVerdict(t *testing.T, gate func(http.HandlerFunc) http.HandlerFunc, r *http.Request) layerVerdict {
	t.Helper()
	passed := false
	response := httptest.NewRecorder()
	gate(func(http.ResponseWriter, *http.Request) { passed = true })(response, r)
	if passed {
		return layerVerdict{passed: true}
	}
	var body errorBody
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("the gate answered %d %s, which is no refusal: %v", response.Code, response.Body.String(), err)
	}
	return layerVerdict{refusal: handlerRefusal{status: response.Code, code: body.Code, message: body.Error}}
}

func judgeVerdict(t *testing.T, served *server, r *http.Request, judged layerJudgement, err error) layerVerdict {
	t.Helper()
	if err != nil {
		t.Fatalf("the judge failed: %v", err)
	}
	if judged.refusal == nil {
		return layerVerdict{passed: true}
	}
	return layerVerdict{refusal: served.handlerRefusalOf(r, judged.refusal)}
}

func TestTheLimitedTokenJudgeRefusesAServiceCallerAsItsGate(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{TestHooksEnabled: true}}
	judgeService, publisherService := oauthwire.DispatchJudge, "legion-full-suite-publisher"
	dispatchJudge := model.Actor{Kind: "session", ID: "judge", Service: &judgeService,
		Credential: &model.Credential{ReadOnly: true, ProjectScope: ciphertoken.ProjectScopeNone}}
	writingPublisher := model.Actor{Kind: "session", ID: "publisher", Service: &publisherService, Credential: &model.Credential{}}
	readingPublisher := model.Actor{Kind: "session", ID: "publisher", Service: &publisherService, Credential: &model.Credential{ReadOnly: true}}
	publisherNamedAccount := model.Actor{Service: &publisherService,
		Credential: &model.Credential{ServiceAccount: true, ServiceAccountIssuer: "https://issuer.example"}}
	unauthorized := layerVerdict{refusal: handlerRefusal{status: http.StatusUnauthorized, code: apicode.Unauthorized.Name(), message: "invalid bearer token"}}
	publisherRefused := layerVerdict{refusal: handlerRefusal{status: http.StatusForbidden, code: apicode.ReadOnlyToken.Name(), message: legionPublisherReadRefusal}}
	for _, row := range []struct {
		name, route, path string
		actor             model.Actor
		broker            bool
		want              layerVerdict
	}{
		{"the Dispatch judge's read-only credential on a write", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1", dispatchJudge, true, unauthorized},
		{"the Legion publisher's writing credential on a write", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1", writingPublisher, true, publisherRefused},
		{"the Legion publisher's read-only credential on a read other than its staging records", "GET /api/v2/issues/{key}", "/api/v2/issues/D-1", readingPublisher, true, publisherRefused},
		{"a service-account token whose subject is the Legion publisher's name, which the gate does not resolve", "PATCH /api/v2/issues/{key}", "/api/v2/issues/D-1",
			publisherNamedAccount, false, layerVerdict{passed: true}},
	} {
		route := servedRoute(t, served, row.route)
		request := httptest.NewRequest(route.Method, row.path, nil)
		if row.broker {
			request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: row.actor}))
		}
		request = versionedRequest(route, request)
		gate := gateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc { return served.refuseLimitedToken(route, next) }, request)
		judged, err := served.judgeLimitedToken(context.Background(), nil, ruleCaller{actor: row.actor, credential: row.actor.Credential, broker: row.broker},
			&ruleStep{route: &route, path: stepPath{"key": "D-1"}}, nil)
		judge := judgeVerdict(t, served, request, judged, err)
		if gate != row.want || judge != row.want {
			t.Errorf("%s: the gate answers %+v and its judge %+v, want both %+v", row.name, gate, judge, row.want)
		}
	}
}

func TestTheProjectSettingsJudgeRefusesARestrictedMemberAsItsGate(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{TestHooksEnabled: true}}
	route := servedRoute(t, served, "PATCH /api/v2/projects/{key}")
	if !routeHoldsProjectSettings(&route) {
		t.Fatalf("%s %s is not held as a project setting", route.Method, route.Pattern)
	}
	restricted := model.Viewer{Person: "limited@example.com", Restricted: true}
	request := httptest.NewRequest(route.Method, "/api/v2/projects/D", nil)
	request = versionedRequest(route, request.WithContext(withHeldViewer(request.Context(), restricted)))
	gate := gateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc { return served.holdProjectSettingsLayer(route, next) }, request)
	judged, err := served.judgeProjectSettings(context.Background(), nil, ruleCaller{viewer: restricted}, &ruleStep{route: &route, path: stepPath{"key": "D"}}, nil)
	judge := judgeVerdict(t, served, request, judged, err)
	want := layerVerdict{refusal: handlerRefusal{status: http.StatusForbidden, code: apicode.RestrictedMember.Name(), message: projectSettingsRefusal}}
	if gate != want || judge != want {
		t.Errorf("a restricted member's project setting: the gate answers %+v and its judge %+v, want both %+v", gate, judge, want)
	}
}

type sightRowReads struct{ statements []string }

func (reads *sightRowReads) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	reads.statements = append(reads.statements, sql)
	return seenSightRow{}
}

func (*sightRowReads) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("a sight row is read by one row")
}

func (*sightRowReads) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return unreadTargetBatch{}
}

type seenSightRow struct{}

func (seenSightRow) Scan(dest ...any) error {
	*dest[0].(*bool) = true
	return nil
}

func TestEverySightRowKindReadsItsOwnStatement(t *testing.T) {
	t.Parallel()
	var read []string
	for of, row := range sightStatements {
		reads := &sightRowReads{}
		found, sees, err := readSightRow(context.Background(), reads, of, stepPath{row.value: "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e"}, model.Viewer{})
		if err != nil || !found || !sees || len(reads.statements) != 1 {
			t.Errorf("the %s row: read %v, found %t, sees %t, error %v; want one statement read, found and seen", row.noun, reads.statements, found, sees, err)
			continue
		}
		if slices.Contains(read, reads.statements[0]) {
			t.Errorf("the %s row reads the statement another kind reads: %s", row.noun, reads.statements[0])
		}
		read = append(read, reads.statements[0])
	}
}
