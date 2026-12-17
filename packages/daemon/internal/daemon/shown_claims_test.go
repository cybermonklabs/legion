package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The state, its observed view and the operator's list read retired claims of open trees only: a
// root that left the workflow, parked or closed, shows its tree's retired claims no longer.
func TestTheStateReadsRetiredClaimsOfOpenTreesOnly(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	ctx := context.Background()
	_, err := r.claims.Pool().Exec(ctx, `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
 ('LEGION-99001', 'LEGION-99001', 'LEGION', 'open', 'implementing', 0, 'in_progress', '99001', 0),
 ('LEGION-99002', 'LEGION-99002', 'LEGION', 'parked', 'done', 0, 'backlog', '99002', 0),
 ('LEGION-99003', 'LEGION-99003', 'LEGION', 'ended', 'done', 0, 'done', '99003', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.claims.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, failure, failure_cause, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('shown-open', 'legion', 'LEGION-99001', 'LEGION-99001', 'tester', 0, '', '', 'retired', 'the recorded failure', 'died', 0, 0, 0, 0),
 ('shown-parked', 'legion', 'LEGION-99002', 'LEGION-99002', 'tester', 0, '', '', 'retired', '', '', 0, 0, 0, 0),
 ('shown-ended', 'legion', 'LEGION-99003', 'LEGION-99003', 'tester', 0, '', '', 'retired', '', '', 0, 0, 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(context.Context, pgx.Tx) (api.State, []supervise.Claim, error){"state": r.src.State, "observed": r.src.ObservedState} {
		t.Run(name, func(t *testing.T) {
			var claims []supervise.Claim
			var view api.State
			err := store.TransactWith(ctx, r.claims.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				view, claims, err = read(ctx, tx)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			got := make(map[claim.Token]supervise.Claim, len(claims))
			for _, c := range claims {
				got[c.Token] = c
			}
			if _, ok := got["shown-open"]; !ok {
				t.Error("missing shown-open")
			}
			if got["shown-open"].Failure != "the recorded failure" {
				t.Errorf("open tree's failure = %q", got["shown-open"].Failure)
			}
			for _, token := range []claim.Token{"shown-parked", "shown-ended"} {
				if _, ok := got[token]; ok {
					t.Errorf("included %s, whose tree left the workflow", token)
				}
			}
			if worker, ok := view.Issues["LEGION-99001"].Workers[claim.RoleTester]; !ok || worker.Claim.State != "retired" {
				t.Errorf("LEGION-99001 view omits its retired tester: %+v", worker)
			}
			open := view.Issues["LEGION-99001"].Workers[claim.RoleTester].Claim.Failure
			if open == nil || open.Detail != "the recorded failure" {
				t.Errorf("open tree's projected failure = %+v", open)
			}
			for _, issue := range []string{"LEGION-99002", "LEGION-99003"} {
				if _, ok := view.Issues[issue].Workers[claim.RoleTester]; ok {
					t.Errorf("%s view includes the retired tester of a tree that left the workflow", issue)
				}
			}
		})
	}
	sup := newSupervisor(ctx, r.claims, "legion", "LEGION", t.TempDir(), quietLogger())
	t.Cleanup(sup.stop)
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Project: "legion", DispatchProject: "LEGION", Supervisor: sup, OperatorToken: "test-operator", Log: quietLogger(),
	}).Handler
	readList := func(query string) api.OperatorClaims {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/legion/v1/operator/claims"+query, nil)
		req.Header.Set("Authorization", "Bearer test-operator")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("list %q: status %d: %s", query, rec.Code, rec.Body)
		}
		var out api.OperatorClaims
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	var paged []claim.Token
	for query := "?limit=1"; ; {
		page := readList(query)
		for _, c := range page.Claims {
			paged = append(paged, c.Token)
		}
		if page.Next == "" {
			break
		}
		query = "?limit=1&after=" + page.Next
	}
	whole := readList("")
	var all []claim.Token
	for _, c := range whole.Claims {
		all = append(all, c.Token)
	}
	if !slices.Equal(all, paged) {
		t.Errorf("paged list differs from unfiltered list: %v != %v", paged, all)
	}
	if !slices.Contains(all, "shown-open") {
		t.Error("operator list omitted shown-open")
	}
	for _, token := range []claim.Token{"shown-parked", "shown-ended"} {
		if slices.Contains(all, token) {
			t.Errorf("operator list included %s", token)
		}
	}
}
