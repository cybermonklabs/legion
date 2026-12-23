package api

import (
	"bytes"
	"encoding/json"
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
}
