package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/jackc/pgx/v5"
)

func TestTheStateReadsOverClaimsOfOpenAndLingeringTreesOnly(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	ctx := context.Background()
	now := time.Now().UTC()
	r.src.now = func() time.Time { return now }
	r.showClaimsAsOf(t, now)
	_, err := r.claims.Pool().Exec(ctx, `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until) values
 ('LEGION-99001', 'LEGION-99001', 'LEGION', 'open', 'implementing', 0, 'in_progress', '99001', 0, null),
 ('LEGION-99005', 'LEGION-99001', 'LEGION', 'closed child', 'done', 0, 'done', '99005', 0, null),
 ('LEGION-99002', 'LEGION-99002', 'LEGION', 'lingering', 'done', 0, 'done', '99002', 0, $1),
 ('LEGION-99003', 'LEGION-99003', 'LEGION', 'ended', 'done', 0, 'done', '99003', 0, $2),
 ('LEGION-99004', 'LEGION-99004', 'LEGION', 'boundary', 'done', 0, 'done', '99004', 0, $3)`, now.Add(time.Hour), now.Add(-time.Second), now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.claims.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, failure, failure_cause, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
 ('shown-open', 'legion', 'LEGION-99001', 'LEGION-99005', 'tester', 0, '', '', 'queued', 'the recorded failure', 'died', 0, 0, 0, 0),
 ('shown-lingering', 'legion', 'LEGION-99002', 'LEGION-99002', 'tester', 0, '', '', 'queued', '', '', 0, 0, 0, 0),
 ('shown-ended', 'legion', 'LEGION-99003', 'LEGION-99003', 'tester', 0, '', '', 'queued', '', '', 0, 0, 0, 0),
 ('shown-boundary', 'legion', 'LEGION-99004', 'LEGION-99004', 'tester', 0, '', '', 'queued', '', '', 0, 0, 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	var over int
	if err := r.claims.Pool().QueryRow(ctx, `select count(*) from claims where token like 'shown-%' and over`).Scan(&over); err != nil || over != 4 {
		t.Fatalf("%d of the four claims are over (%v), want each: the fixture stands for over claims", over, err)
	}
	for _, tc := range []struct {
		name          string
		read          func(context.Context, pgx.Tx) (api.State, []supervise.Claim, error)
		answersClaims bool
	}{
		{name: "state", read: r.src.State, answersClaims: true},
		{name: "observed", read: func(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
			observed, err := r.src.ObservedState(ctx, tx)
			return observed, nil, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var claims []supervise.Claim
			var view api.State
			err := store.TransactWith(ctx, r.claims.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				view, claims, err = tc.read(ctx, tx)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.answersClaims {
				got := make(map[claim.Token]supervise.Claim, len(claims))
				for _, c := range claims {
					got[c.Token] = c
				}
				for _, token := range []claim.Token{"shown-open", "shown-lingering"} {
					if _, ok := got[token]; !ok {
						t.Errorf("missing %s", token)
					}
				}
				if got["shown-open"].Failure != "the recorded failure" {
					t.Errorf("open tree's failure = %q", got["shown-open"].Failure)
				}
				for _, token := range []claim.Token{"shown-ended", "shown-boundary"} {
					if _, ok := got[token]; ok {
						t.Errorf("included %s after its linger ended", token)
					}
				}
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
			for _, issue := range []string{"LEGION-99003", "LEGION-99004"} {
				if _, ok := view.Issues[issue].Workers[claim.RoleTester]; ok {
					t.Errorf("%s view includes its ended tree's over tester", issue)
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
	for _, token := range []claim.Token{"shown-open", "shown-lingering"} {
		if !slices.Contains(all, token) {
			t.Errorf("operator list omitted %s", token)
		}
	}
	for _, token := range []claim.Token{"shown-ended", "shown-boundary"} {
		if slices.Contains(all, token) {
			t.Errorf("operator list included %s", token)
		}
	}
}

func TestEveryStateReadShowsClaimsAsOfTheLastPublication(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-99021"
	r := newObservedRig(t)
	ctx := t.Context()
	lingerUntil := observedAt.Add(time.Hour)
	if _, err := r.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until)
		values ($1, $1, 'LEGION', 'lingering', 'done', 1, 'done', '99021', 0, $2)`, issue, lingerUntil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.claims.PutClaim(ctx, observedClaim(t, issue, issue, claim.RoleTester, supervise.StateQueued)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		now, asOf time.Time
		shown     bool
	}{
		{"the clock is past the linger and the publication is not", lingerUntil.Add(time.Hour), lingerUntil.Add(-time.Microsecond), true},
		{"the publication is at the linger's end and the clock went back", observedAt, lingerUntil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.src.now = func() time.Time { return tc.now }
			r.showClaimsAsOf(t, tc.asOf)
			r.readOnly(t, func(ctx context.Context, tx pgx.Tx) {
				for _, read := range []struct {
					name string
					read func() (api.State, error)
				}{
					{"State", func() (api.State, error) {
						state, _, err := r.src.State(ctx, tx)
						return state, err
					}},
					{"ObservedState", func() (api.State, error) { return r.src.ObservedState(ctx, tx) }},
					{"Record", func() (api.State, error) { return r.src.Record(ctx, tx, issue) }},
				} {
					state, err := read.read()
					if err != nil {
						t.Fatalf("%s: %v", read.name, err)
					}
					if _, shown := state.Issues[issue].Workers[claim.RoleTester]; shown != tc.shown {
						t.Errorf("%s shows the tester of the lingering issue: %t, want %t", read.name, shown, tc.shown)
					}
				}
			})
		})
	}
}
