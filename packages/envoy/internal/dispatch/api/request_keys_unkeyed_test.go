package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// flakyIdentity fails its next `failures` lookups with a 503, as an identity read that met a
// database restart does, then answers as inner does. The 503 is the identity layer's own
// (SIGNIN_UNAVAILABLE), since a refusal names a code of apicode's list.
type flakyIdentity struct {
	inner    identity.Identity
	failures atomic.Int32
}

func (f *flakyIdentity) Login(r *http.Request) (string, error) {
	if f.failures.Add(-1) >= 0 {
		return "", errorf(apicode.SigninUnavailable, "the identity lookup failed for a moment")
	}
	return f.inner.Login(r)
}

// writeRequest is a write of body to thing as login, under key when key is not empty, its length
// declared or, with undeclared, left for the server to find as it reads.
func writeRequest(t *testing.T, thing string, body []byte, login, key string, undeclared bool) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/test/"+thing+"/writes", bytes.NewReader(body))
	if undeclared {
		request.ContentLength = -1
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

// lookupRig is one write route behind the caller gate and the keyed layer, served by an identity
// whose next lookups fail while told to (flakyIdentity). Its handler stores only once
// optionalActor answers it a caller, which behind the gate is the caller the gate carries
// (resolvedCallerKey): it stands for the handler of the census's first path, which ran with no
// key and resolved its caller itself.
type lookupRig struct {
	*keyedRig
	flaky  *flakyIdentity
	stored atomic.Int32
}

func newLookupRig(t *testing.T) *lookupRig {
	t.Helper()
	rig := &lookupRig{}
	rig.keyedRig = newKeyedRig(t, rig.write)
	rig.flaky = &flakyIdentity{inner: rig.server.deps.Identity}
	rig.server.deps.Identity = rig.flaky
	return rig
}

func (rig *lookupRig) write(_ int32, w http.ResponseWriter, r *http.Request) {
	if _, _, err := rig.server.optionalActor(r); err != nil {
		rig.server.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, map[string]int32{"stored": rig.stored.Add(1)})
}

// Once a write carries an Idempotency-Key, no path of the keyed layer runs its handler without the
// key. The census of the paths that ran a handler with a key present and unused, each closed and
// each a row below:
//
//   - the caller lookup failed (optionalActor's error): the handler ran with no key, and one that
//     resolved the caller again with a lookup that now succeeded made the write, so its resend
//     under the key made it a second time. The route's caller gate answers that refusal before the
//     keyed layer (gateCallerRule), and the layer reads the caller the gate admitted
//     (admittedCaller).
//   - the declared body was past the route's limit (ContentLength): the layer answers the route's
//     413 itself.
//   - a body that declared no length ran past the limit as it was spooled (body.size): the same.
//   - every write row of the table the keyed layer keys (keyedMethod), each a row of the walk:
//     whether its chain held a handler back from a failed lookup was up to the layer that looked
//     first. The caller gate is that layer on every row: none is public (callerNone), so each
//     row's gate resolves the caller outside the keyed layer and refuses one it cannot resolve,
//     whatever its handler does.
//
// A write with no key runs unkeyed by design and is no path of this census. Each row's control is
// a subtest of its own, so a row that fails still runs it.
func TestAKeyedWriteNeverRunsUnkeyed(t *testing.T) {
	t.Parallel()
	t.Run("the caller lookup fails for a passing reason", func(t *testing.T) {
		t.Run("control", func(t *testing.T) {
			// The fallback the layer took before: its lookup fails, and the handler, run with no
			// key, resolves the caller again and stores the write.
			rig := newLookupRig(t)
			body, err := json.Marshal(map[string]any{"n": 2})
			if err != nil {
				t.Fatal(err)
			}
			request := writeRequest(t, "b", body, "alice", "", false)
			rig.flaky.failures.Store(1)
			if _, _, err := rig.server.optionalActor(request); err == nil {
				t.Fatal("the layer's lookup should have failed")
			}
			response := httptest.NewRecorder()
			rig.write(0, response, request)
			if response.Code != http.StatusCreated || rig.stored.Load() != 1 {
				t.Fatalf("status=%d stored=%d, want the unkeyed run to store", response.Code, rig.stored.Load())
			}
		})

		rig := newLookupRig(t)
		rig.flaky.failures.Store(1)
		first := rig.send(t, "a", map[string]any{"n": 1}, "alice", "lookup-1")
		if first.Code != http.StatusServiceUnavailable || rig.stored.Load() != 0 {
			t.Fatalf("first: status=%d stored=%d body=%s, want 503 and nothing stored", first.Code, rig.stored.Load(), first.Body.String())
		}
		resend := rig.send(t, "a", map[string]any{"n": 1}, "alice", "lookup-1")
		if resend.Code != http.StatusCreated || replayed(resend) || rig.stored.Load() != 1 {
			t.Fatalf("resend: status=%d replayed=%v stored=%d body=%s, want 201 run once", resend.Code, replayed(resend), rig.stored.Load(), resend.Body.String())
		}
		again := rig.send(t, "a", map[string]any{"n": 1}, "alice", "lookup-1")
		if again.Code != http.StatusCreated || !replayed(again) || rig.stored.Load() != 1 {
			t.Fatalf("again: status=%d replayed=%v stored=%d, want the stored answer replayed", again.Code, replayed(again), rig.stored.Load())
		}
	})

	for _, undeclared := range []bool{false, true} {
		name := "the declared body is past the route's limit"
		if undeclared {
			name = "a body that declared no length runs past the route's limit"
		}
		t.Run(name, func(t *testing.T) {
			body, err := json.Marshal(strings.Repeat("x", int(maxJSONRequestBytes)+1))
			if err != nil {
				t.Fatal(err)
			}
			t.Run("control", func(t *testing.T) {
				// The same write with no key runs its handler, as the layer used to run it.
				rig := newKeyedRig(t, answerRun)
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, writeRequest(t, "a", body, "alice", "", undeclared))
				if rig.runs.Load() != 1 {
					t.Fatalf("handler runs=%d status=%d, want the unkeyed write to run", rig.runs.Load(), response.Code)
				}
			})

			rig := newKeyedRig(t, answerRun)
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, writeRequest(t, "a", body, "alice", "big-1", undeclared))
			if response.Code != http.StatusRequestEntityTooLarge || rig.runs.Load() != 0 {
				t.Fatalf("keyed: status=%d handler runs=%d body=%s, want 413 and no run", response.Code, rig.runs.Load(), response.Body.String())
			}
		})
	}

	// Every write row of the table the keyed layer keys (keyedMethod: every POST and PATCH, and
	// the PUT and DELETE of a /api/v2 route the rules of /api/v2 bind, not of the INFRA-979 tree
	// or a test hook), each through the chain register mounts it behind
	// (routeHandler), with its handler replaced by a recorder that resolves no caller, as the
	// read-only walk builds them (read_only_token_test.go): a write whose caller lookup fails runs
	// no handler, under a key or with none, and its resend under the key, once the lookup works,
	// runs it once. The lookup that fails is the sign-in's (flakyIdentity), so every row is sent as
	// alice at a browser, whom the rig names an administrator for the members' change, and a row
	// whose caller rule refuses a person at a browser (callerBearer, callerLegionDaemon,
	// callerRoleHolderDaemon, callerResultsToken, callerProjectDaemon), or a
	// sign-in of an identity no command-bar run's grant names, as the wrapped one is
	// (callerPersonalCredential, goingGrantOf), is walked under callerSignedIn in the walk's own
	// chain: this walk holds the keyed layer, and TestRoutesTableAuthCellsMatchHandlers holds each
	// row's rule. Each row's control is the same write sent with no key once the lookup works, which
	// runs the handler, so the runs a failed lookup holds back are the caller gate's refusal and not
	// a refusal of the probe. The walk's chain is one it builds, so each row is also sent through the
	// server's own mux with a malformed key, which only the keyed layer answers (400 KEY_INVALID,
	// before any handler runs), as a caller the row's own rule admits: alice at a browser, the shared
	// token on a bearer's row, the shared token naming the daemon of TEST-1's project on a Legion
	// daemon's row, a CI job's results token on the results write, the own broker token of TEST's
	// Legion daemon on its outage, and alice's personal token on a command-bar run's create. A row
	// register mounted without that layer fails here. That every write the server mounts is a row
	// of this table is the routes package's TestAKeyedWriteNeverRunsUnkeyed.
	t.Run("the caller lookup fails on a write route of the server", func(t *testing.T) {
		rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true, admins: []string{"alice"}})
		handler, served := rig.handler, rig.served
		// The results write admits a CI job's results token alone, and a project's outage its Legion
		// daemon's own token alone, each of which the stub broker answers.
		const resultsToken, daemonToken = "results-token", "daemon-token"
		results, daemon := newBrokerCaller(t), newBrokerCaller(t)
		rig.broker.Says(resultsToken, resultsOnlyToken(results.jkt, resultsTokenProject))
		rig.broker.Says(daemonToken, liveDaemonTokenOf(daemon.jkt, "TEST"))
		personal := personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
		// TEST-1, open, is the issue every probe path names, so the issue upload's check of its
		// issue (refuseUploadToAClosedIssue) lets the probe through to the keyed layer.
		createArtifactIssue(t, handler)
		flaky := &flakyIdentity{inner: served.deps.Identity}
		served.deps.Identity = flaky
		t.Run("control", func(t *testing.T) {
			// A write row mounted with its handler bare, as register would mount one it forgot to
			// wrap, answers the malformed key with its handler's own answer, not the keyed layer's.
			bare := http.NewServeMux()
			bare.HandleFunc("POST /api/v1/issues/{key}/comments", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/TEST-1/comments", strings.NewReader(`{}`))
			request.Header.Set(contracts.IdempotencyKeyHeader, "not a key")
			answer := httptest.NewRecorder()
			bare.ServeHTTP(answer, request)
			if answer.Code == http.StatusBadRequest || strings.Contains(answer.Body.String(), contracts.IdempotencyKeyInvalid) {
				t.Fatalf("a bare mount answered status=%d body=%s, the keyed layer's refusal", answer.Code, answer.Body.String())
			}
		})
		// mountedProbe is the row's probe through the server's own mux, as a caller the row's own
		// rule admits.
		mountedProbe := func(t *testing.T, route apiRoute, path string) *http.Request {
			t.Helper()
			switch route.Caller.Kind {
			case callerResultsToken:
				return results.presenting(t, route.Method, path, resultsToken, json.RawMessage(routeProbeBody(route)))
			case callerProjectDaemon:
				return daemon.presenting(t, route.Method, path, daemonToken, json.RawMessage(routeProbeBody(route)))
			}
			body, header, value := routeProbeBody(route), "X-Dispatch-User", "alice"
			switch route.Caller.Kind {
			case callerBearer:
				header, value = "Authorization", "Bearer agent-token"
			case callerPersonalCredential:
				header, value = "Authorization", "Bearer "+personal
			case callerLegionDaemon, callerRoleHolderDaemon:
				// The daemon of the project of TEST-1, the issue routeProbePath puts in every
				// /issues/{key}.
				body, header, value = routeProbeBodyAs(route, legionDaemonSessionOf("TEST-1")), "Authorization", "Bearer agent-token"
			}
			request := httptest.NewRequest(route.Method, path, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set(header, value)
			return request
		}
		walked := 0
		for row, route := range readOnlyTable() {
			if !keyedMethod(route) {
				continue
			}
			name := route.Method + " " + route.Pattern
			walked++
			var ran atomic.Int32
			walking := route
			walking.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}
			switch route.Caller.Kind {
			case callerBearer, callerLegionDaemon, callerRoleHolderDaemon, callerResultsToken, callerProjectDaemon, callerPersonalCredential:
				walking.Caller = callerRule{Kind: callerSignedIn}
			}
			// On a mux of its own, as register mounts it, so the path's values reach every layer.
			alone := http.NewServeMux()
			alone.HandleFunc(name, served.routeHandler(walking))
			// The row's probe path, a mark's {kind} the arm its probe body names: a union keyed by
			// a mark's kind reads the kind from the path (unionProbe).
			path := routeProbePath(route.Pattern)
			if _, member, arm, union := unionProbe(route, nil); union && member == "kind" {
				path = strings.ReplaceAll(path, "{kind}", arm)
			}
			// send sends the row's probe under key, none when key is empty, with every caller
			// lookup failing while failing is set.
			send := func(key string, failing bool) *httptest.ResponseRecorder {
				request := httptest.NewRequest(route.Method, path, strings.NewReader(routeProbeBody(route)))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "alice")
				if key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				if failing {
					flaky.failures.Store(1 << 30)
					defer flaky.failures.Store(0)
				}
				response := httptest.NewRecorder()
				alone.ServeHTTP(response, request)
				return response
			}
			t.Run(name, func(t *testing.T) {
				t.Run("control", func(t *testing.T) {
					before := ran.Load()
					if response := send("", false); ran.Load()-before != 1 {
						t.Fatalf("handed on with no key once the lookup works: handler runs=%d status=%d body=%s, want 1", ran.Load()-before, response.Code, response.Body.String())
					}
				})

				before := ran.Load()
				if refused := send("", true); ran.Load() != before || refused.Code != http.StatusServiceUnavailable {
					t.Fatalf("lookup failed with no key: handler runs=%d status=%d body=%s, want the lookup's 503 and no run",
						ran.Load()-before, refused.Code, refused.Body.String())
				}

				key := fmt.Sprintf("row-%d", row)
				if refused := send(key, true); ran.Load() != before || refused.Code != http.StatusServiceUnavailable {
					t.Fatalf("lookup failed: handler runs=%d status=%d body=%s, want the lookup's 503 and no run",
						ran.Load()-before, refused.Code, refused.Body.String())
				}
				if response := send(key, false); ran.Load() != before+1 {
					t.Fatalf("resend: handler runs=%d status=%d body=%s, want one", ran.Load()-before, response.Code, response.Body.String())
				}

				mounted := mountedProbe(t, route, path)
				mounted.Header.Set(contracts.IdempotencyKeyHeader, "not a key")
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, mounted)
				if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), contracts.IdempotencyKeyInvalid) {
					t.Fatalf("through the server's own mux: status=%d body=%s, want the keyed layer's 400 %s",
						answer.Code, answer.Body.String(), contracts.IdempotencyKeyInvalid)
				}
			})
		}
		// The count is held to the keyed rows the registered server mounts (its own table), so a
		// walk that skipped a row, or walked none, fails.
		mounted := 0
		for _, route := range served.routes() {
			if keyedMethod(route) {
				mounted++
			}
		}
		if walked == 0 || walked != mounted {
			t.Fatalf("walked %d write rows, want every one of the %d the server mounts", walked, mounted)
		}
		t.Logf("walked %d keyed write rows of the table (test hooks in)", walked)
	})
}
