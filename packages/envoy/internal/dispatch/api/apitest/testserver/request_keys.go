//go:build testhooks

package testserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type KeyedRig struct {
	Handler  http.Handler
	Database *store.Store
	Server   *api.ServerForTest
	Runs     atomic.Int32
}

func NewKeyedRig(t *testing.T, answer func(run int32, w http.ResponseWriter, r *http.Request)) *KeyedRig {
	t.Helper()
	return NewKeyedRigAt(t, apitest.KeyedRigPattern, answer)
}

func NewKeyedRigAt(t *testing.T, pattern string, answer func(run int32, w http.ResponseWriter, r *http.Request)) *KeyedRig {
	t.Helper()
	return NewKeyedRigWith(t, TestServerOptions{}, pattern, answer)
}

func NewKeyedRigWith(t *testing.T, options TestServerOptions, pattern string, answer func(run int32, w http.ResponseWriter, r *http.Request)) *KeyedRig {
	t.Helper()
	_, database, _, served := NewRegisteredTestServer(t, options)
	rig := &KeyedRig{Database: database, Server: served}
	mux := http.NewServeMux()
	route := api.V1RouteForTest(served, KeyedRigRoute(pattern))
	mux.HandleFunc(http.MethodPost+" "+pattern, api.RouteContextForTest(api.ServerGateCallerScopesForTest(served, route, api.ServerKeyedWritesForTest(served,
		route,
		api.ServerWriteAttemptsForTest(served, http.MethodPost, pattern, api.SendAgain, nil, func(w http.ResponseWriter, r *http.Request) { answer(rig.Runs.Add(1), w, r) }),
	))))
	rig.Handler = mux
	return rig
}

func (rig *KeyedRig) V2Writes(write http.HandlerFunc) http.Handler {
	route := api.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/test/{thing}/writes", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Versions: core.OnlyV2ForTest,
	})[0]
	gated := api.ServerGateCallerScopesForTest(rig.Server, route, api.ServerKeyedWritesForTest(rig.Server, route, write))
	mux := http.NewServeMux()
	mux.HandleFunc(route.Method+" "+route.Pattern,
		api.RouteContextForTest(api.WithAPIVersionForTest(core.ApiV2ForTest, api.ServerAddInvocationStepsToRefusalsForTest(rig.Server, route, gated))))
	return mux
}

func KeyedRigRoute(pattern string) core.RouteDeclForTest {
	route := core.RouteDeclForTest{Method: http.MethodPost, Pattern: pattern, Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}}
	if declared, held := core.DeclaredRouteForTest(http.MethodPost + " " + pattern); held {
		route.BodyLimit, route.Reread = declared.BodyLimit, declared.Reread
		route.AnswerHoldsSecret, route.RefusesClosedOwner = declared.AnswerHoldsSecret, declared.RefusesClosedOwner
	}
	return route
}

func (rig *KeyedRig) Send(t *testing.T, thing string, body any, login, key string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/test/"+thing+"/writes", body, login, key)
}

func (rig *KeyedRig) Rows(t *testing.T) int {
	t.Helper()
	return apitest.CountRequestKeys(t, rig.Database)
}

func AnswerRun(run int32, w http.ResponseWriter, _ *http.Request) {
	core.WriteJSON(w, http.StatusCreated, map[string]int32{"run": run})
}

func RefusalOf(t *testing.T, response *httptest.ResponseRecorder) (code, text string) {
	t.Helper()
	refusal := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	return refusal.Code, refusal.Error
}

func NewWritingRigWith(t *testing.T, options TestServerOptions, answer func(run int32, w http.ResponseWriter, r *http.Request, write apitest.RigWrite)) *KeyedRig {
	t.Helper()
	var database *store.Store
	rig := NewKeyedRigWith(t, options, apitest.KeyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		answer(run, w, r, func(ctx context.Context, held func()) error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `insert into keyed_rig_writes (run) values ($1)`, run); err != nil {
				return err
			}
			if held != nil {
				held()
			}
			return tx.Commit(ctx)
		})
	})
	database = rig.Database
	if _, err := database.Pool.Exec(context.Background(), `create table keyed_rig_writes (run integer not null)`); err != nil {
		t.Fatalf("create the rig's table: %v", err)
	}
	return rig
}

func (rig *KeyedRig) Writes(t *testing.T) []int32 {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `select run from keyed_rig_writes order by run`)
	if err != nil {
		t.Fatalf("read the rig's writes: %v", err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the rig's writes: %v", err)
	}
	return runs
}

func UnionProbe(route core.ApiRouteForTest, extra map[string]any) (body, member, arm string, union bool) {
	switch route.Body.Kind {
	case core.BodyStateUnionForTest:
		member = "state"
	case core.BodyKindUnionForTest:
		member = "kind"
	default:
		return "", "", "", false
	}
	gated := map[string]bool{}
	for _, rule := range route.Authorities {
		if rule.Where.In == core.PartBodyForTest && rule.Where.Name == member {
			gated[rule.Value] = true
		}
	}
	arms := slices.Sorted(maps.Keys(route.Body.Arms))
	arm = arms[0]
	for _, name := range arms {
		if !gated[name] {
			arm = name
			break
		}
	}
	members := map[string]any{}
	written, err := json.Marshal(route.Body.Arms[arm])
	if err == nil {
		err = json.Unmarshal(written, &members)
	}
	if err != nil {
		panic(fmt.Sprintf("%s %s: the arm %s writes no JSON object: %v", route.Method, route.Pattern, arm, err))
	}
	members[member] = arm
	for name, value := range extra {
		members[name] = value
	}
	encoded, err := json.Marshal(members)
	if err != nil {
		panic(fmt.Sprintf("%s %s: encode the arm %s: %v", route.Method, route.Pattern, arm, err))
	}
	return string(encoded), member, arm, true
}

func RequestDigestOf(t *testing.T, request *http.Request, pattern string) string {
	t.Helper()
	digest := sha256.New()
	limit := core.JsonBodyLimitForTest.Bytes
	if declaration, declared := core.DeclaredRouteForTest(request.Method + " " + pattern); declared {
		limit = core.RouteDeclBodyLimitForTest(declaration).Bytes
	}
	api.WriteRequestFieldsForTest(digest, request, request.Method, pattern, core.PatternWildcards(pattern))
	body, err := api.ReadKeyedBodyForTest(request.Body, digest, request.Header.Get("Content-Type"), limit)
	defer core.KeyedBodyCloseForTest(body)
	if err != nil {
		t.Fatalf("read the request's body: %v", err)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func HoldRequestKey(t *testing.T, database *store.Store, held apitest.HeldKey) {
	t.Helper()
	var recovery []byte
	if held.Recovery != nil {
		encoded, err := json.Marshal(held.Recovery)
		if err != nil {
			t.Fatal(err)
		}
		recovery = encoded
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, response, recovery)
		values ($1, $2, $3, $4, $5,
		        case when $7::int is null then now() - make_interval(secs => $6) end,
		        $7, case when $7::int is null then null else ''::bytea end, $8)
	`, held.Login, held.Key, RequestDigestOf(t, held.Request, held.Pattern), held.Request.Method, held.Request.URL.Path,
		held.LeasedAgo.Seconds(), held.Status, recovery); err != nil {
		t.Fatalf("hold the key %s: %v", held.Key, err)
	}
}
