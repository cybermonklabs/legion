package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

type ordinaryResumeProbe struct {
	OrdinaryGradeReads
	calls [][3]string
}

func (p *ordinaryResumeProbe) ResumeOrdinaryGradeObservation(_ context.Context, admission, observation, previous string) (ordinarygrade.ForwardContinuation, error) {
	p.calls = append(p.calls, [3]string{admission, observation, previous})
	if admission != "fixture-admission" || observation != "fixture-current" || previous != "fixture-closed" {
		return ordinarygrade.ForwardContinuation{}, ordinarygrade.ErrForwardDenied
	}
	at := time.Date(2026, 1, 1, 1, 0, 1, 125000000, time.FixedZone("fixture", 3600))
	return ordinarygrade.ForwardContinuation{RepositoryID: 42, Ref: "refs/heads/runs/fixture/progress", Position: 41,
		FromPosition: 39, From: ordinarygrade.ForwardPush{ID: "156", Type: "push", At: at.Add(-time.Second),
			Before: strings.Repeat("d", 40), After: strings.Repeat("e", 40)},
		Push: ordinarygrade.ForwardPush{ID: "170", Type: "push", At: at,
			Before: strings.Repeat("a", 40), After: strings.Repeat("b", 40)},
		Tip: strings.Repeat("c", 40), Cutoff: at.Add(time.Minute)}, nil
}

func TestOrdinaryGradeDiscoveryResumesOnlyForTheAuthorizedWriter(t *testing.T) {
	t.Parallel()
	probe := new(ordinaryResumeProbe)
	const issuer = "https://example.test/broker"
	writer := requests.SessionPrincipal{Kind: "pod", Service: "grade-writer", Issuer: issuer, Subject: "fixture-writer"}
	s := server{deps: Deps{OrdinaryGrades: &OrdinaryGrades{Reads: probe, Continuations: probe, Writer: OrdinaryGradeWriter{
		Service: writer.Service, Issuer: issuer, Subject: writer.Subject,
	}}}}
	out := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, ordinaryInstallRoute+
		"?admission=fixture-admission&observation=fixture-current&previous=fixture-closed", nil)
	s.ordinaryGradeInstalls(out, request, writer)
	if out.Code != http.StatusOK {
		t.Fatalf("authorized resume = %d %s", out.Code, out.Body.String())
	}
	var body, want any
	if err := json.Unmarshal(out.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	const wire = `{
		"admission_id":"fixture-admission",
		"read_id":"fixture-current",
		"previous_read_id":"fixture-closed",
		"continuation":{
			"from":{
				"repository_id":42,"ref":"refs/heads/runs/fixture/progress",
				"before":"dddddddddddddddddddddddddddddddddddddddd",
				"after":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
				"activity_type":"push","activity_id":"156","timestamp":"2026-01-01T00:00:00.125Z","position":39
			},
			"boundary":{
				"repository_id":42,"ref":"refs/heads/runs/fixture/progress",
				"before":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				"after":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				"activity_type":"push","activity_id":"170","timestamp":"2026-01-01T00:00:01.125Z","position":41
			},
			"tip":"cccccccccccccccccccccccccccccccccccccccc","cutoff":"2026-01-01T00:01:01.125Z"
		}
	}`
	if err := json.Unmarshal([]byte(wire), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("resume wire response = %s, want %s", out.Body, wire)
	}
	wrong := writer
	wrong.Subject = "fixture-auditor"
	for _, tc := range []struct {
		name      string
		query     string
		principal requests.SessionPrincipal
		status    int
		calls     int
	}{
		{"wrong workload", request.URL.RawQuery, wrong, http.StatusForbidden, 1},
		{"wrong saved observation", "admission=fixture-admission&observation=fixture-current&previous=other", writer, http.StatusForbidden, 2},
		{"client-supplied position", request.URL.RawQuery + "&position=41", writer, http.StatusBadRequest, 2},
		{"duplicate old ticket", request.URL.RawQuery + "&previous=other", writer, http.StatusBadRequest, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := httptest.NewRecorder()
			s.ordinaryGradeInstalls(out, httptest.NewRequest(http.MethodGet, ordinaryInstallRoute+"?"+tc.query, nil), tc.principal)
			if out.Code != tc.status || len(probe.calls) != tc.calls {
				t.Fatalf("status %d, backend calls %v; want %d, %d calls", out.Code, probe.calls, tc.status, tc.calls)
			}
		})
	}
}

// ordinaryGradeBackendProbe stands for every backend the ordinary grade routes reach, GitHub and
// the broker's store behind them: it records each call and answers it with err, and a forward
// with forward.
type ordinaryGradeBackendProbe struct {
	mu      sync.Mutex
	calls   []string
	err     error
	forward ordinarygrade.ForwardResponse
}

func newOrdinaryGradeBackendProbe() *ordinaryGradeBackendProbe {
	return &ordinaryGradeBackendProbe{forward: ordinarygrade.ForwardResponse{Status: http.StatusOK, Body: []byte("{}")}}
}

func (p *ordinaryGradeBackendProbe) call(name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, name)
	return p.err
}

func (p *ordinaryGradeBackendProbe) called() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

func (p *ordinaryGradeBackendProbe) Installs(context.Context) (OrdinaryGradeRoster, error) {
	return OrdinaryGradeRoster{Rows: []OrdinaryGradeRow{}}, p.call("roster")
}

func (p *ordinaryGradeBackendProbe) Runs(context.Context, string, string, time.Time, time.Time) ([]ordinarygrade.ForwardRunHint, error) {
	return []ordinarygrade.ForwardRunHint{}, p.call("runs")
}

func (p *ordinaryGradeBackendProbe) Forward(context.Context, string, string, string) (ordinarygrade.ForwardResponse, error) {
	if err := p.call("forward"); err != nil {
		return ordinarygrade.ForwardResponse{}, err
	}
	return p.forward, nil
}

func (p *ordinaryGradeBackendProbe) ResumeOrdinaryGradeObservation(context.Context, string, string, string) (ordinarygrade.ForwardContinuation, error) {
	return ordinarygrade.ForwardContinuation{}, p.call("resume")
}

func (p *ordinaryGradeBackendProbe) AcknowledgeImport(context.Context, string, string, ordinarygrade.GradeImportReceipt) error {
	return p.call("import")
}

func (p *ordinaryGradeBackendProbe) RetireInstall(context.Context, string) error {
	return p.call("retire")
}

// ConfiguredInstaller takes a session that acts for a person as a configured installer.
func (p *ordinaryGradeBackendProbe) ConfiguredInstaller(actor ordinarygrade.InstallActor) bool {
	return actor.Operator != ""
}

func (p *ordinaryGradeBackendProbe) RequestRetirement(context.Context, string, string, string) (store.OrdinaryGradeRetireRequest, error) {
	return store.OrdinaryGradeRetireRequest{}, p.call("retire request")
}

func (p *ordinaryGradeBackendProbe) ReadInstallEvent(context.Context, ordinarygrade.InstallRequest) (ordinarygrade.InstallEvent, error) {
	return ordinarygrade.InstallEvent{}, p.call("install event")
}

func (p *ordinaryGradeBackendProbe) ReadInstallCaller(context.Context, ordinarygrade.InstallRequest) (ordinarygrade.InstallCaller, error) {
	return ordinarygrade.InstallCaller{}, p.call("install caller")
}

func (p *ordinaryGradeBackendProbe) ReadInstallRun(context.Context, ordinarygrade.InstallRequest) (ordinarygrade.InstallRun, error) {
	return ordinarygrade.InstallRun{}, p.call("install run")
}

func (p *ordinaryGradeBackendProbe) ClaimOrdinaryGradeInstall(context.Context, ordinarygrade.InstallClaim) (ordinarygrade.InstallAdmission, error) {
	return ordinarygrade.InstallAdmission{}, p.call("claim")
}

// ordinaryGradeProbeServer is a server whose ordinary grade service is p for each backend, and
// the configured writer's session.
func ordinaryGradeProbeServer(p *ordinaryGradeBackendProbe) (*server, requests.SessionPrincipal) {
	writer := requests.SessionPrincipal{Kind: "pod", Service: "grade-writer", Issuer: "https://issuer.example",
		Subject: "system:serviceaccount:example:grade-writer", Session: "writer-session"}
	engine := &ordinarygrade.InstallEngine{Policy: ordinarygrade.InstallPolicy{
		Allows:               func(ordinarygrade.InstallActor, ordinarygrade.InstallRequest) bool { return true },
		GitHubInstallationID: 123, ProtectedWorkflow: "example/protected/.github/workflows/grade.yml",
		ProtectedWorkflowRef: "refs/tags/reviewed",
	}, GitHub: p, Store: p}
	return &server{deps: Deps{OrdinaryGrades: &OrdinaryGrades{Installer: engine, Reads: p, Continuations: p, Imports: p,
		Retirements: p, RetireRequests: p, Writer: OrdinaryGradeWriter{Service: writer.Service, Issuer: writer.Issuer, Subject: writer.Subject}}}}, writer
}

type ordinaryGradeTestRoute struct {
	name, method, target, body string
	serve                      func(*server, http.ResponseWriter, *http.Request, requests.SessionPrincipal)
}

const ordinaryGradeTestObservation = ordinaryInstallRoute + "/fixture-admission/observations/fixture-current"

// ordinaryGradeWriterRoutes is one well-formed request of each route that only the configured
// writer may call.
func ordinaryGradeWriterRoutes() []ordinaryGradeTestRoute {
	receipt := `{"pending_grade":{"run_id":90,"job_id":71,"producer_attempt":1,"push":"` + strings.Repeat("a", 40) +
		`","completed_at":"2026-01-01T00:00:10Z"},"journal_sequence":1,"journal_generation":1,"journal_digest":"` +
		strings.Repeat("d", 64) + `"}`
	return []ordinaryGradeTestRoute{
		{"roster", http.MethodGet, ordinaryInstallRoute, "", (*server).ordinaryGradeInstalls},
		{"resume", http.MethodGet, ordinaryInstallRoute + "?admission=fixture-admission&observation=fixture-current&previous=fixture-closed", "",
			(*server).ordinaryGradeInstalls},
		{"runs", http.MethodGet, ordinaryGradeTestObservation + "/runs?start=2026-01-01T00:00:00Z&end=2026-01-01T01:00:00Z", "",
			(*server).ordinaryGradeRuns},
		{"forward", http.MethodGet, ordinaryGradeTestObservation + "/github/repos/example/grades/actions/runs/90", "",
			(*server).ordinaryGradeGitHub},
		{"import", http.MethodPost, ordinaryGradeTestObservation + "/import", receipt, (*server).acknowledgeOrdinaryGradeImport},
		{"retire", http.MethodPost, ordinaryInstallRoute + "/fixture-admission/retire", "", (*server).retireOrdinaryGradeInstall},
	}
}

func (route ordinaryGradeTestRoute) request() *http.Request {
	r := httptest.NewRequest(route.method, route.target, strings.NewReader(route.body))
	r.SetPathValue("admission", "fixture-admission")
	r.SetPathValue("observation", "fixture-current")
	return r
}

func (route ordinaryGradeTestRoute) do(s *server, who requests.SessionPrincipal) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	route.serve(s, w, route.request(), who)
	return w
}

// A session that holds the writer's service and subject under another issuer is not the writer:
// each of the writer's routes refuses it 403 before it reads GitHub or the store. The writer's own
// call of the same route reaches the backend, so the refusal is the issuer's alone.
func TestOrdinaryGradeWriterRoutesRefuseTheWritersAccountUnderAnotherIssuer(t *testing.T) {
	t.Parallel()
	for _, route := range ordinaryGradeWriterRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			probe := newOrdinaryGradeBackendProbe()
			s, writer := ordinaryGradeProbeServer(probe)
			other := writer
			other.Issuer = "https://other-issuer.example"
			w := route.do(s, other)
			var body struct{ Code string }
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if w.Code != http.StatusForbidden || body.Code != "install_unverified" || len(probe.called()) != 0 {
				t.Fatalf("the writer's account under another issuer: %d %s, backend calls %v; want 403 install_unverified and none",
					w.Code, w.Body, probe.called())
			}
			if w := route.do(s, writer); w.Code >= http.StatusBadRequest || len(probe.called()) == 0 {
				t.Fatalf("the writer itself: %d %s, backend calls %v; want an answer from the backend", w.Code, w.Body, probe.called())
			}
		})
	}
}

// ordinaryGradeFailure is one "broker: <operation> failed" line at ERROR: its message, which names
// the operation, and the error it carries.
type ordinaryGradeFailure struct {
	message string
	cause   error
}

// ordinaryGradeFailureLines are the records that are a "broker: <operation> failed" line at ERROR,
// the line every 503 writes with the cause its answer leaves out, each with its message and error.
func ordinaryGradeFailureLines(records []slog.Record) []ordinaryGradeFailure {
	var failures []ordinaryGradeFailure
	for _, record := range records {
		if record.Level < slog.LevelError || !strings.HasPrefix(record.Message, "broker: ") || !strings.HasSuffix(record.Message, " failed") {
			continue
		}
		var cause error
		record.Attrs(func(a slog.Attr) bool {
			if a.Key == "error" {
				cause, _ = a.Value.Any().(error)
			}
			return true
		})
		failures = append(failures, ordinaryGradeFailure{message: record.Message, cause: cause})
	}
	return failures
}

// Each 503 of the ordinary grade routes writes one "broker: <operation> failed" line at ERROR with
// its cause, which the answer leaves out, as the operate guide promises for every 503: a backend
// that failed, and a broker with no ordinary grade service. The line names the route's own
// operation, and the answer keeps its code and words.
func TestOrdinaryGradeUnavailableAnswersLogTheirCause(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	cause := errors.New("synthetic outage 5f1c")
	const unavailable = "ordinary grade evidence is unavailable"
	install, err := json.Marshal(ordinaryGradeTestInstallClaim(time.Now().Add(-time.Minute)).Install.InstallRequest)
	if err != nil {
		t.Fatal(err)
	}
	_, writer := ordinaryGradeProbeServer(newOrdinaryGradeBackendProbe())
	installer := requests.SessionPrincipal{Kind: "pod", Issuer: "https://issuer.example",
		Subject: "system:serviceaccount:example:installer", Session: "installer-session"}
	person := requests.SessionPrincipal{Kind: "session", Person: "operator@example.com", Session: "person-session"}
	retireRequest := `{"run_uuid":"` + strings.Repeat("0", 32) + `","push":"` + strings.Repeat("a", 40) + `"}`
	routes := append([]ordinaryGradeTestRoute{{"admit", http.MethodPost, ordinaryInstallRoute, string(install), (*server).admitOrdinaryGrade}},
		ordinaryGradeWriterRoutes()...)
	routes = append(routes, ordinaryGradeTestRoute{"retire request", http.MethodPost, ordinaryInstallRoute + "/retire-request", retireRequest,
		(*server).requestOrdinaryGradeRetirement})
	// The line each route's 503 writes, which names the route's own operation.
	messages := map[string]string{
		"admit":          "broker: admit an ordinary grade installation failed",
		"roster":         "broker: list the ordinary grade installations failed",
		"resume":         "broker: resume an ordinary grade observation failed",
		"runs":           "broker: read an ordinary grade observation's runs failed",
		"forward":        "broker: forward an ordinary grade read to GitHub failed",
		"import":         "broker: record an ordinary grade import failed",
		"retire":         "broker: retire an ordinary grade installation failed",
		"retire request": "broker: store an ordinary grade retire request failed",
	}
	type row struct {
		name              string
		route             ordinaryGradeTestRoute
		who               requests.SessionPrincipal
		service           func(*server)
		err               error
		code, description string
		message           string
	}
	var rows []row
	for _, route := range routes {
		message, named := messages[route.name]
		if !named {
			t.Fatalf("the route %s has no line to expect", route.name)
		}
		who := writer
		switch route.name {
		case "admit":
			who = installer
		case "retire request":
			who = person
		}
		code, description := "install_unverified", unavailable
		if route.name == "roster" {
			code, description = "population_unknown", "the broker could not read its ordinary grade admissions"
		}
		rows = append(rows,
			row{name: route.name + " whose backend failed", route: route, who: who, err: cause, code: code, description: description, message: message},
			row{name: route.name + " on a broker with no ordinary grades", route: route, who: who,
				service: func(s *server) { s.deps.OrdinaryGrades = nil }, code: "install_unverified", description: unavailable, message: message})
	}
	rows = append(rows,
		row{name: "roster whose evidence is unknown", route: routes[1], who: writer, err: errors.Join(ordinarygrade.ErrForwardUnknown, cause),
			code: "install_unverified", description: unavailable, message: "broker: list the ordinary grade installations failed"},
		row{name: "resume on a broker with no continuations", route: routes[2], who: writer,
			service: func(s *server) { s.deps.OrdinaryGrades.Continuations = nil }, code: "install_unverified", description: unavailable,
			message: "broker: resume an ordinary grade observation failed"})
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			probe := newOrdinaryGradeBackendProbe()
			probe.err = r.err
			s, _ := ordinaryGradeProbeServer(probe)
			if r.service != nil {
				r.service(s)
			}
			seen := len(capture.Records())
			w := r.route.do(s, r.who)
			var body struct{ Code, Error string }
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusServiceUnavailable ||
				body.Code != r.code || body.Error != r.description {
				t.Fatalf("answer %d %s; want 503 %s %q", w.Code, w.Body, r.code, r.description)
			}
			failures := ordinaryGradeFailureLines(capture.Records()[seen:])
			if len(failures) != 1 || failures[0].cause == nil {
				t.Fatalf("the 503 wrote %d \"broker: <operation> failed\" lines at ERROR, %+v; want one with its cause", len(failures), failures)
			}
			if failures[0].message != r.message {
				t.Fatalf("the 503's line is %q; want %q", failures[0].message, r.message)
			}
			if r.err != nil && !errors.Is(failures[0].cause, cause) {
				t.Fatalf("the 503's line names the cause %v; want the backend's %v", failures[0].cause, cause)
			}
		})
	}
}
