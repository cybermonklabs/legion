package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	pullRequestsProject  = "LEGION"
	pullRequestsCaller   = "192.0.2.1:41000"
	pullRequestsOperator = "pull-requests-operator-bearer"
)

var pullRequestsNow = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

type pullRequestsState struct{}

func (pullRequestsState) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	state, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: record.NewStore(), Project: pullRequestsProject, Now: pullRequestsNow})
	return state, nil, err
}

func (p pullRequestsState) Record(ctx context.Context, tx pgx.Tx, _ string) (api.State, error) {
	state, _, err := p.State(ctx, tx)
	return state, err
}

func (pullRequestsState) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, error) {
	return projection.Observe(ctx, projection.ObservedInputs{Tx: tx, Store: record.NewStore(), Project: pullRequestsProject, Now: pullRequestsNow})
}

func (pullRequestsState) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

func stateServedAt(t *testing.T, handler http.Handler, target string, contract int) []byte {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer "+pullRequestsOperator)
	request.RemoteAddr = pullRequestsCaller
	request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s stating %d = %d, want 200; body %s", target, contract, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}
