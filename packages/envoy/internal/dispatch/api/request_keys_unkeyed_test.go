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

// lookupRig is one write route behind the keyed layer whose handler resolves its caller and
// stores only once it has one, as a route's handler does, served by an identity whose next
// lookups fail while told to (flakyIdentity).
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
//     under the key made it a second time. The layer now answers the refusal itself.
//   - the declared body was past the route's limit (ContentLength): the layer answers the route's
//     413 itself.
//   - a body that declared no length ran past the limit as it was spooled (body.size): the same.
//   - every write row of the table the keyed layer keys (keyedMethod), each a row of the walk:
//     whether its chain held a handler back from a failed lookup was up to the layer that looked
//     first. A row that names OAuth scopes was held back by its scope gate (gateRouteScopes),
//     which resolves the caller ahead of the keyed layer and refuses one it cannot; every other
//     row ran its handler and left the refusal to it, and a handler that never looks up its
//     caller would have written with no key. The layer's own refusal now holds every row back,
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
	// read-only walk builds them (read_only_token_test.go): a keyed write whose caller lookup fails
	// runs no handler, whichever layer of the row looks first, and its resend under the key, once
	// the lookup works, runs it once. Each row's control is the fallback the layer took before: the
	// write handed on with no key, which a row that names OAuth scopes holds back at its scope gate
	// (gateRouteScopes), a row whose class reads the caller's viewer holds back at the sight gate,
	// which refuses a caller whose lookup fails before it reads anything of the path
	// (requestViewer; a row whose path names a document is among these), and every other row runs,
	// a bearer-only row among them, whose gate leaves a browser to the route's own refusal of one.
	// The walk's chain is one it builds, so each row is
	// also sent through the server's own mux with a malformed key, which only the keyed layer
	// answers (400 KEY_INVALID, before any handler runs): a row register mounted without that layer
	// fails here. That every write the server mounts is a row of this table is the routes package's
	// TestAKeyedWriteNeverRunsUnkeyed.
	//
	// A raise of the Legion fence (routeRow.RaisesFence) checks its caller before the keyed layer
	// and refuses every caller but the daemon of the project its path names 403 FENCE_WRITER
	// (refuseFenceRaiseByAnother), so a person's probe never reaches the keyed layer there. A raise
	// row's probe is the raise of TEST's fence to 1 by TEST's own daemon instead, on a broker token
	// (fenceDaemonToken) whose lookup fails while the stub broker answers it with a body no
	// introspection decodes (ciphertoken.ErrBrokerUnreachable, 503 BROKER_UNAVAILABLE), as a
	// person's fails while the identity lookup does (flakyIdentity). The verifier caches only an
	// answer that says a token is live, so each failed lookup before the first live one asks the
	// broker again. The raise's caller check resolves the caller ahead of the keyed layer and
	// answers a failed lookup itself, so its control is held as a scoped row's is: no run, and the
	// lookup's 503.
	t.Run("the caller lookup fails on a write route of the server", func(t *testing.T) {
		rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
		handler, served := rig.handler, rig.served
		// TEST-1, open, is the issue every probe path names, so the issue upload's check of its
		// issue (refuseUploadToAClosedIssue) lets the probe through to the keyed layer; TEST is
		// the project they name, so the project check lets TEST's daemon through to the raise.
		createArtifactIssue(t, handler)
		flaky := &flakyIdentity{inner: served.deps.Identity}
		served.deps.Identity = flaky
		daemon := newBrokerCaller(t)
		daemonAnswer, err := json.Marshal(fenceDaemonToken(daemon.jkt, "TEST"))
		if err != nil {
			t.Fatal(err)
		}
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
		walked, handedOn, heldByDocumentCheck, raised := 0, 0, 0, 0
		for row, route := range readOnlyTable() {
			if !keyedMethod(route) {
				continue
			}
			name := route.Method + " " + route.Pattern
			walked++
			var ran atomic.Int32
			route.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}
			// On a mux of its own, as register mounts it, so the path's values reach every layer.
			alone := http.NewServeMux()
			alone.HandleFunc(name, served.routeHandler(route))
			// The row's probe path, a mark's {kind} the arm its probe body names: a union keyed by
			// a mark's kind reads the kind from the path (unionProbe).
			path := routeProbePath(route.Pattern)
			if _, member, arm, union := unionProbe(route, nil); union && member == "kind" {
				path = strings.ReplaceAll(path, "{kind}", arm)
			}
			var daemonToken string
			if route.RaisesFence {
				raised++
				daemonToken = fmt.Sprintf("the-unkeyed-walk-daemon-token-%d", row)
				rig.broker.SaysRaw(daemonToken, string(daemonAnswer))
			}
			// probe is the row's probe under key, none when key is empty: alice's, and on a raise
			// row TEST's daemon's, with an epoch the raise's body check passes (refuseFenceInput).
			probe := func(t *testing.T, key string) *http.Request {
				t.Helper()
				var request *http.Request
				if route.RaisesFence {
					request = daemon.presenting(t, route.Method, path, daemonToken, json.RawMessage(`{"epoch":1}`))
				} else {
					request = httptest.NewRequest(route.Method, path, strings.NewReader(routeProbeBody(route)))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("X-Dispatch-User", "alice")
				}
				if key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				return request
			}
			// send sends the row's probe under key, none when key is empty, with every caller
			// lookup failing while failing is set: the identity's, and the broker's answer for the
			// daemon's token.
			send := func(t *testing.T, key string, failing bool) *httptest.ResponseRecorder {
				t.Helper()
				request := probe(t, key)
				if failing {
					flaky.failures.Store(1 << 30)
					defer flaky.failures.Store(0)
					if route.RaisesFence {
						rig.broker.SaysRaw(daemonToken, "an answer no introspection decodes")
						defer rig.broker.SaysRaw(daemonToken, string(daemonAnswer))
					}
				}
				response := httptest.NewRecorder()
				alone.ServeHTTP(response, request)
				return response
			}
			t.Run(name, func(t *testing.T) {
				t.Run("control", func(t *testing.T) {
					want := int32(1)
					switch {
					case len(route.OAuthScopes) > 0 || route.RaisesFence:
						want = 0
					case route.Sight != sightOwn && route.Sight != sightDeployment && route.Auth != authBearer:
						want = 0
						heldByTheGate++
					default:
						handedOn++
					}
					before := ran.Load()
					response := send(t, "", true)
					if ran.Load()-before != want {
						t.Fatalf("handed on with no key: handler runs=%d status=%d body=%s, want %d", ran.Load()-before, response.Code, response.Body.String(), want)
					}
					if !route.RaisesFence {
						return
					}
					if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != apicode.BrokerUnavailable.Name() {
						t.Fatalf("handed on with no key: status=%d body=%s, want the lookup's 503 %s from the raise's caller check",
							response.Code, response.Body.String(), apicode.BrokerUnavailable.Name())
					}
				})

				key := fmt.Sprintf("row-%d", row)
				before := ran.Load()
				if refused := send(t, key, true); ran.Load() != before || refused.Code != http.StatusServiceUnavailable {
					t.Fatalf("lookup failed: handler runs=%d status=%d body=%s, want the lookup's 503 and no run",
						ran.Load()-before, refused.Code, refused.Body.String())
				}
				if response := send(t, key, false); ran.Load() != before+1 {
					t.Fatalf("resend: handler runs=%d status=%d body=%s, want one", ran.Load()-before, response.Code, response.Body.String())
				}

				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, probe(t, "not a key"))
				if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), contracts.IdempotencyKeyInvalid) {
					t.Fatalf("through the server's own mux: status=%d body=%s, want the keyed layer's 400 %s",
						answer.Code, answer.Body.String(), contracts.IdempotencyKeyInvalid)
				}
			})
		}
		// The count is held to the keyed rows the registered server mounts (its own table), so a
		// walk that skipped a row, or walked none, fails; and the walk sent each keyed raise row as
		// the daemon.
		mounted, raises := 0, 0
		for _, route := range served.routes() {
			if keyedMethod(route) {
				mounted++
				if route.RaisesFence {
					raises++
				}
			}
		}
		if walked == 0 || walked != mounted || handedOn == 0 {
			t.Fatalf("walked %d write rows (%d handed on with no key), want every one of the %d the server mounts and some handed on", walked, handedOn, mounted)
		}
		if raises == 0 || raised != raises {
			t.Fatalf("walked %d keyed raise rows of the Legion fence as the daemon, want every one of the %d the server mounts, and one at least", raised, raises)
		}
		t.Logf("walked %d keyed write rows of the table (test hooks in): %d ran a write handed on with no key, %d were held by their document check, %d by the raise's caller check, %d by their scope gate",
			walked, handedOn, heldByDocumentCheck, raised, walked-handedOn-heldByDocumentCheck-raised)
	})
}
