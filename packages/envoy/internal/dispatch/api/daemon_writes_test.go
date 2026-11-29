// daemon_writes_test.go holds the daemon's gate (refuseNonDaemon) to every route whose
// declaration states it (routeDecl.DaemonWrites): a person's call is refused with the route's
// code, ahead of its handler, and the Legion daemon's passes the gate.
package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestADaemonRouteRefusesAPersonAheadOfItsHandler: each route of the table whose declaration
// states DaemonWrites, read from the table so a route that states it later is held here too, is
// built into the chain register mounts it behind (routeHandler) with its handler replaced by a
// stand-in, so only the gate can refuse. The table holds such a route at each version that serves
// it, and the walk holds both: a /api/v1 route file's, and a /api/v2 row's, whose gate sits inside
// its decoder. That decoder judges a JSON body's form alone - a JSON content type, one value of
// the row's type within its bound - and leaves a member the body lacks to the handler, so it takes
// every body the walk sends and the gate is what answers the call. Its person's calls - a browser
// sign-in, a personal token holding person that names its own session or the daemon's, a personal
// token holding no scope that names the daemon's session, a broker token acting for its person,
// and a broker token holding person that proves the daemon's session - are each answered 403 with
// the code the declaration's gate names (daemonWrite.code), naming the daemon's session, and the
// stand-in does not run; the daemon's calls run it once. The personal token holding no scope is
// refused for the owner it names alone, and the broker token proving the daemon's session for
// holding person alone (isIssueDaemon). Each of those calls of a person to a path naming no issue
// (NOPE-404), or no project for a route under /projects/{key}, is answered 404 ISSUE_NOT_FOUND or
// PROJECT_NOT_FOUND by the gate itself, and the stand-in does not run: the gate keeps no record of
// a missing object from anyone, and no issue made after its read takes the write it refused.
// That holds with DISPATCH_LEGION_STATUS_SCOPE off, where the daemon writes with the shared token
// naming its session or with its own broker token, and on, where it writes with its own broker
// token, which holds legion-status and proves its session.
func TestADaemonRouteRefusesAPersonAheadOfItsHandler(t *testing.T) {
	t.Parallel()
	for _, setting := range []struct {
		name string
		on   bool
	}{{"with DISPATCH_LEGION_STATUS_SCOPE off", false}, {"with DISPATCH_LEGION_STATUS_SCOPE on", true}} {
		t.Run(setting.name, func(t *testing.T) {
			t.Parallel()
			rig := newBrokerTokenRigOn(t, testServerOptions{legionStatusScope: setting.on})
			if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
				"key": brokerTestProject, "name": "Broker",
			}); created.Code != http.StatusCreated {
				t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
			}
			created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": brokerTestProject, "title": "A run of steps", "force": true,
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create an issue as a person: status=%d body=%s", created.Code, created.Body.String())
			}
			issue := decodeBody[model.Issue](t, created).Key

			caller := newBrokerCaller(t)
			personScoped := liveNamedToken(caller.jkt)
			personScoped.ProjectScope, personScoped.Projects = ciphertoken.ProjectScopePerson, nil
			rig.broker.Says("a-person-scoped-token", personScoped)
			personScopedDaemon := personScoped
			personScopedDaemon.Session = legionDaemonSessionPrefix + brokerTestProject
			rig.broker.Says("a-person-scoped-token-of-the-daemons-session", personScopedDaemon)
			rig.broker.Says("the-daemon-token", liveDaemonToken(caller.jkt))
			personal := personalTokenHolding(t, rig.database, model.ScopePerson)
			scopeless := personalTokenHolding(t, rig.database)

			// credential is one caller of the walk: its name, and the request it sends a path.
			type credential struct {
				name string
				send func(t *testing.T, method, path string) *http.Request
			}
			persons := []credential{
				{"a browser sign-in", func(t *testing.T, method, path string) *http.Request {
					return withPerson(brokerRequest(t, method, path, map[string]any{}, "", ""), brokerTestPerson)
				}},
				{"a personal token holding person, naming its own session", func(t *testing.T, method, path string) *http.Request {
					return brokerRequest(t, method, path, map[string]any{"actor": sessionActor()}, "Bearer "+personal, "")
				}},
				// A person's own token names a session of its holder's choosing, so it may name the
				// daemon's: the gate must refuse it all the same, since the token proves no daemon (the
				// tester's red test at f9b85ba7: such a write of a step record answered 200 and stored it).
				{"a personal token holding person, naming the daemon's session", func(t *testing.T, method, path string) *http.Request {
					return brokerRequest(t, method, path, map[string]any{"actor": daemonSessionOf(brokerTestProject)}, "Bearer "+personal, "")
				}},
				// A token holding no scope still names its owner, so the gate refuses it for acting
				// for a person, not for the person scope it does not hold.
				{"a personal token holding no scope, naming the daemon's session", func(t *testing.T, method, path string) *http.Request {
					return brokerRequest(t, method, path, map[string]any{"actor": daemonSessionOf(brokerTestProject)}, "Bearer "+scopeless, "")
				}},
				{"a broker token acting for its person", func(t *testing.T, method, path string) *http.Request {
					return caller.presenting(t, method, path, "a-person-scoped-token", map[string]any{})
				}},
				// It proves the session the daemon's own broker token proves, so the gate refuses it for
				// the person scope it holds alone.
				{"a broker token holding person, proving the daemon's session", func(t *testing.T, method, path string) *http.Request {
					return caller.presenting(t, method, path, "a-person-scoped-token-of-the-daemons-session", map[string]any{})
				}},
			}
			daemons := []credential{
				{"the daemon's own broker token", func(t *testing.T, method, path string) *http.Request {
					return caller.presenting(t, method, path, "the-daemon-token", map[string]any{})
				}},
			}
			if !setting.on {
				daemons = append(daemons, credential{"the shared token naming the daemon's session", func(t *testing.T, method, path string) *http.Request {
					return brokerRequest(t, method, path, map[string]any{"actor": daemonSessionOf(brokerTestProject)}, "Bearer agent-token", "")
				}})
			}

			walked := map[apiVersion]int{}
			for _, route := range rig.served.routes() {
				if route.DaemonWrites == nil {
					continue
				}
				walked[route.Version]++
				name := route.Method + " " + route.Pattern
				key, missing, notFound := issue, "NOPE-404", apicode.IssueNotFound
				if strings.HasPrefix(strings.TrimPrefix(route.Pattern, versionPrefix(route.Version)), "/projects/{key}") {
					key, missing, notFound = brokerTestProject, "NOPE", apicode.ProjectNotFound
				}
				path := strings.NewReplacer("{key}", key, "{id}", uuid.NewString()).Replace(route.Pattern)
				if strings.Contains(path, "{") {
					t.Fatalf("%s: the walk fills {key} and {id} alone, and %s holds another wildcard: fill it here", name, path)
				}
				nowhere := strings.NewReplacer("{key}", missing, "{id}", uuid.NewString()).Replace(route.Pattern)
				ran := 0
				route.Handler = func(w http.ResponseWriter, _ *http.Request) {
					ran++
					w.WriteHeader(http.StatusNoContent)
				}
				// On a mux of its own, as register mounts it, so the path's values reach the gate.
				mux := http.NewServeMux()
				mux.HandleFunc(name, rig.served.routeHandler(route))
				serve := func(request *http.Request) *httptest.ResponseRecorder {
					response := httptest.NewRecorder()
					mux.ServeHTTP(response, request)
					return response
				}
				daemon := legionDaemonSessionOf(key)
				t.Run(name, func(t *testing.T) {
					for _, person := range persons {
						before := ran
						response := serve(person.send(t, route.Method, path))
						if response.Code != http.StatusForbidden || ran != before {
							t.Errorf("%s: status=%d body=%s with its handler run %d times, want 403 %s and no run",
								person.name, response.Code, response.Body.String(), ran-before, route.DaemonWrites.code())
							continue
						}
						code, text := refusalOf(t, response)
						if code != route.DaemonWrites.code() {
							t.Errorf("%s: refused %s (%s), want %s", person.name, code, text, route.DaemonWrites.code())
						}
						if !strings.Contains(text, daemon) {
							t.Errorf("%s: the refusal %q does not name the session %s, which writes %s", person.name, text, daemon, path)
						}
					}
					for _, writer := range daemons {
						before := ran
						if response := serve(writer.send(t, route.Method, path)); response.Code != http.StatusNoContent || ran != before+1 {
							t.Errorf("%s: status=%d body=%s with its handler run %d times, want the gate to pass it to the handler once",
								writer.name, response.Code, response.Body.String(), ran-before)
						}
					}
					// A path naming no issue, or no project, holds no record the gate keeps: the gate
					// answers it 404 itself, as the handler would, and the handler does not run, so no
					// object made after the gate's read takes a write the gate refused.
					for _, person := range persons {
						before := ran
						response := serve(person.send(t, route.Method, nowhere))
						if response.Code != http.StatusNotFound || ran != before {
							t.Errorf("%s at %s, which names nothing: status=%d body=%s with its handler run %d times, want 404 %s and no run",
								person.name, nowhere, response.Code, response.Body.String(), ran-before, notFound.Name())
							continue
						}
						if code, text := refusalOf(t, response); code != notFound.Name() {
							t.Errorf("%s at %s: refused %s (%s), want %s", person.name, nowhere, code, text, notFound.Name())
						}
					}
				})
			}
			for _, version := range []apiVersion{apiV1, apiV2} {
				if walked[version] == 0 {
					t.Fatalf("no route %s serves states DaemonWrites, so the walk held no gate there", versionPrefix(version))
				}
			}
		})
	}
}

// code is the code of the 403 the route's gate answers every caller that is not the daemon: the
// code the route's handler answered such a caller with before the gate took the check over from
// it, so a caller reads the refusal it read before.
func (write daemonWrite) code() string {
	if write.Check == daemonRoleHolderPublisher {
		return apicode.RoleHolderForbidden.V1Name()
	}
	return codeStepWriter
}
