package upkeep_test

import (
	"maps"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store/kepttriggers"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const ownMarks = `select count(*) from search_upkeep_marks where source = any($1)`

type itemID struct{ kind, id string }
type itemState struct{ hash, project string }

func TestTheKeptTriggersDroppedBetweenTwoWritesLoseNothing(t *testing.T) {
	f := openCoverageFixture(t, false)
	f.api(t)
	database := storetest.SecondProcess(t, f.Store)
	second := &fixture{Store: database, reading: testwait.ReadingContext(t)}
	second.registerAPI(t)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	first := f.create(t, "Written before the drop", "The previous stored specification.")
	other := second.create(t, "Written by another caller", "A second specification.")
	f.title(t, first.Key, "Edited before the drop")

	drop := begin(t, f, pgx.ReadCommitted)
	exec(t, drop, kepttriggers.DropSQL)
	during := second.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+other.Key, map[string]any{"title": "Edited across the drop"})
	storetest.WaitForLockWaiters(t, drop, 1)
	must(t, drop.Commit(t.Context()))
	answered(t, testwait.Receive(t, "the in-flight API write to commit after the drop", during), http.StatusOK)
	f.title(t, first.Key, "Edited after the drop")
	f.upload(t, other.Key, "spec.md", "Version written after the drop.")
	drain(t, w, f)
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)
	requireCoverageRoutes(t, f, "")
	requireNoMarkLeft(t, f)
}

func requireItemState(t *testing.T, f *fixture, windows map[itemID]itemState) {
	t.Helper()
	ctx := t.Context()
	tx, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	must(t, err)
	defer tx.Rollback(ctx)
	want := make(map[itemID]itemState, len(windows))
	maps.Copy(want, windows)
	rows, err := tx.Query(ctx, `select key, issue_embedding_text(title, issue_embedding_spec(key)), project_key from issues`)
	must(t, err)
	for rows.Next() {
		var key, body, project string
		must(t, rows.Scan(&key, &body, &project))
		want[itemID{"issue", key}] = itemState{hash(body), project}
	}
	must(t, rows.Err())
	rows, err = tx.Query(ctx, `select coalesce(e.kind,q.kind), coalesce(e.id,q.id),
		coalesce(q.content_hash, e.embedded_hash, ''), coalesce(q.project_key, e.project_key, ''),
		coalesce(q.text_snapshot, e.text_snapshot, '')
		from embeddings e full join embedding_queue q using (kind,id)`)
	must(t, err)
	got := map[itemID]itemState{}
	for rows.Next() {
		var k itemID
		var v itemState
		var body string
		must(t, rows.Scan(&k.kind, &k.id, &v.hash, &v.project, &body))
		if v.hash != "" && v.hash != hash(body) {
			t.Errorf("%+v holds a hash that does not describe its text", k)
		}
		got[k] = v
	}
	must(t, rows.Err())
	keys := map[itemID]bool{}
	for k := range got {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	for k := range keys {
		g, inGot := got[k]
		w, inWant := want[k]
		if inGot != inWant || g != w {
			t.Errorf("%s %s holds or waits for %q in project %q (present %t); the source wants %q in project %q (present %t)",
				k.kind, k.id, g.hash, g.project, inGot, w.hash, w.project, inWant)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}
