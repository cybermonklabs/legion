package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheStateReadsOverClaimsOfOpenTreesAndOfClosedTreesStillCleaningUpOnly(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	ctx := context.Background()
	now := time.Now().UTC()
	r.src.now = func() time.Time { return now }
	_, err := r.claims.Pool().Exec(ctx, `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
 ('LEGION-99001', 'LEGION-99001', 'LEGION', 'open', 'implementing', 0, 'in_progress', '99001', 0),
 ('LEGION-99005', 'LEGION-99001', 'LEGION', 'closed child', 'done', 0, 'done', '99005', 0),
 ('LEGION-99002', 'LEGION-99002', 'LEGION', 'closing', 'done', 0, 'done', '99002', 0),
 ('LEGION-99003', 'LEGION-99003', 'LEGION', 'cleaned up', 'done', 0, 'done', '99003', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.claims.Pool().Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at) values
 ('legion', 'LEGION-99002', 1, 'workflow', false, null),
 ('legion', 'LEGION-99003', 1, 'workflow', true, $1)`, now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.claims.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, failure, failure_cause, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('shown-open', 'legion', 'LEGION-99001', 'LEGION-99005', 'tester', 0, '', '', 'queued', 'the recorded failure', 'died', 0, 0, 0, 0),
 ('shown-closing', 'legion', 'LEGION-99002', 'LEGION-99002', 'tester', 0, '', '', 'queued', '', '', 0, 0, 0, 0),
 ('shown-cleaned', 'legion', 'LEGION-99003', 'LEGION-99003', 'tester', 0, '', '', 'queued', '', '', 0, 0, 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	var over int
	if err := r.claims.Pool().QueryRow(ctx, `select count(*) from claims where token like 'shown-%' and over`).Scan(&over); err != nil || over != 3 {
		t.Fatalf("%d of the three claims are over (%v), want each: the fixture stands for over claims", over, err)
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
			for _, token := range []claim.Token{"shown-open", "shown-closing"} {
				if _, ok := got[token]; !ok {
					t.Errorf("missing %s", token)
				}
			}
			if got["shown-open"].Failure != "the recorded failure" {
				t.Errorf("open tree's failure = %q", got["shown-open"].Failure)
			}
			if _, ok := got["shown-cleaned"]; ok {
				t.Errorf("included shown-cleaned after its tree's cleanup confirmed")
			}
			for _, issue := range []string{"LEGION-99005", "LEGION-99002"} {
				worker, ok := view.Issues[issue].Workers[claim.RoleTester]
				if !ok || worker.Claim.State != string(api.ClaimWordOf(supervise.StateQueued)) {
					t.Errorf("%s view omits its over tester: %+v", issue, worker)
				}
			}
			open := view.Issues["LEGION-99005"].Workers[claim.RoleTester].Claim.Failure
			if open == nil || open.Detail != "the recorded failure" {
				t.Errorf("open tree's projected failure = %+v", open)
			}
			if _, ok := view.Issues["LEGION-99003"].Workers[claim.RoleTester]; ok {
				t.Errorf("LEGION-99003 view includes the over tester of its cleaned-up tree")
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
	for _, token := range []claim.Token{"shown-open", "shown-closing"} {
		if !slices.Contains(all, token) {
			t.Errorf("operator list omitted %s", token)
		}
	}
	if slices.Contains(all, "shown-cleaned") {
		t.Errorf("operator list included shown-cleaned")
	}
}
