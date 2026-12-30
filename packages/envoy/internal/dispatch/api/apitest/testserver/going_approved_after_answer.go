//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w CommandWitness) SetVisibility(t *testing.T, project, visibility, by string) {
	t.Helper()
	apitest.AccessWrite(t, w.Db, "make "+project+" "+visibility, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(w.Server).Events, project, visibility, model.Actor{Kind: "user", ID: by})
		return err
	})
}

func (w CommandWitness) EndOf(t *testing.T, path string) string {
	t.Helper()
	return testwait.Until(t, "the run to end", func() (string, bool) {
		res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		run := apitest.DecodeBody[struct {
			State  string `json:"state"`
			Reason string `json:"stop_reason"`
		}](t, res)
		return strings.TrimSpace(run.State + " " + run.Reason), run.State == "done" || run.State == "failed" || run.State == "stopped"
	})
}

func (w CommandWitness) ExpireLease(t *testing.T, run string) {
	t.Helper()
	if _, err := w.Db.Pool.Exec(t.Context(), `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
		t.Fatal(err)
	}
}

func (w CommandWitness) GrowSavedReads(t *testing.T, run string) {
	t.Helper()
	var held int
	if err := w.Db.Pool.QueryRow(t.Context(), `
		with read as (
			select body || jsonb_build_object('result', (body->>'result') || repeat(' ', 512 * 1024)) as body, note
			from going_run_steps where run_id = $1::uuid and kind = 'tool' order by step desc limit 1
		), grown as (
			insert into going_run_steps (run_id, step, kind, body, note, created_at)
			select $1::uuid, (select max(step) from going_run_steps where run_id = $1::uuid) + n, 'tool', read.body, read.note, now()
			from read, generate_series(1, 5) n returning octet_length(body::text) as size
		)
		select coalesce(sum(size), 0) from grown`, run).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held <= 2<<20 {
		t.Fatalf("the run holds %d bytes of saved reads, want more than 2 MiB", held)
	}
}
