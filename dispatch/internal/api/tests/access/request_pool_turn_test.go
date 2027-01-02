//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

type openedAs struct{ role, project string }

// TestAWriteThatWaitsForItsTurnAsksAsItsCaller opens a transaction in each way that gives a write its turn, in a request on
// the request pool and in one beside it. On the request pool the transaction has the request role and the project that the
// caller's token writes to, from its opening on. Beside it, it has the tables' owner.
func TestAWriteThatWaitsForItsTurnAsksAsItsCaller(t *testing.T) {
	t.Parallel()
	var roles storetest.RequestRoles
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, func() *storetest.RequestRoles { return &roles }, storetest.Request, api.RegisterForTest),
	})
	served, project := rig.Served, store.ProjectOwner(apitest.BrokerTestProject)
	openers := map[string]func(context.Context, func(context.Context, pgx.Tx) error) (pgx.Tx, error){
		"in its turn": served.BeginInTurn,
		"in its turn, under a bound": func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			bounded, _ := core.WithTransactionBound(ctx)
			return served.BeginInTurn(bounded, opening)
		},
		"in its turn, after a load": func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			return served.BeginInTurnLoading(ctx, store.TurnLoad{Owner: project, Key: "a document", Load: func(context.Context) error { return nil }}, opening)
		},
		"in its turn, at an isolation level": func(ctx context.Context, opening func(context.Context, pgx.Tx) error) (pgx.Tx, error) {
			return served.BeginInTurnAt(ctx, pgx.ReadCommitted, opening)
		},
	}
	open := func(ctx context.Context, name string) (opening, after openedAs) {
		ask := func(ctx context.Context, tx pgx.Tx) (as openedAs, err error) {
			err = tx.QueryRow(ctx, `select current_user::text, coalesce(current_setting('dispatch.viewer_project', true), '')`).Scan(&as.role, &as.project)
			return as, err
		}
		tx, err := openers[name](ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
			if err := store.LockOwner(ctx, tx, project); err != nil {
				return err
			}
			opening, err = ask(ctx, tx)
			return err
		})
		if err != nil {
			t.Errorf("open a transaction %s: %v", name, err)
			return opening, after
		}
		defer tx.Rollback(ctx)
		if after, err = ask(ctx, tx); err != nil {
			t.Errorf("ask the transaction opened %s: %v", name, err)
		}
		return opening, after
	}
	require := func(where string, want openedAs) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			for name := range openers {
				if opening, after := open(r.Context(), name); opening != want || after != want {
					t.Errorf("%s, a write opened %s works as %+v in its opening and as %+v after it, want %+v", where, name, opening, after, want)
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}
	request := func() *http.Request {
		return testserver.WithAdmittedCaller(t, served, rig.Caller.Presenting(t, http.MethodGet, "/api/v2/projects", apitest.ScopedToken, nil))
	}
	for where, handler := range map[string]http.Handler{
		"on the request pool": served.OnRequestPool(require("on the request pool", openedAs{store.RequestRole, apitest.BrokerTestProject})),
		"beside it":           require("beside it", openedAs{role: storetest.Login(t, rig.Database)}),
	} {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request())
		apitest.WantStatus(t, "open transactions "+where, answer, http.StatusNoContent)
	}
}
