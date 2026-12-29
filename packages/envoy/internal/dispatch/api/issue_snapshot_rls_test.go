package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func snapshotRequestStore(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	pool, err := store.OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("open request pool: %v", err)
	}
	return database.RequestStore(pool)
}

func assertSnapshotSettings(t *testing.T, ctx context.Context, tx pgx.Tx, sees, person, session, project string, open bool) {
	t.Helper()
	var role, gotSees, gotPerson, gotSession, gotProject string
	var gotOpen bool
	if err := tx.QueryRow(ctx, `select current_user,
		current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_person'),
		current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project'),
		current_setting('dispatch.viewer_open')::boolean`).Scan(&role, &gotSees, &gotPerson, &gotSession, &gotProject, &gotOpen); err != nil {
		t.Fatalf("read snapshot role and settings: %v", err)
	}
	if role != store.RequestRole || gotSees != sees || gotPerson != person || gotSession != session || gotProject != project || gotOpen != open {
		t.Fatalf("snapshot role/settings = %q %q %q %q %q %t, want %q %q %q %q %q %t", role, gotSees, gotPerson, gotSession, gotProject, gotOpen, store.RequestRole, sees, person, session, project, open)
	}
}

func snapshotIssueKeys(t *testing.T, ctx context.Context, tx pgx.Tx, keys ...string) []string {
	t.Helper()
	rows, err := tx.Query(ctx, `select key from issues where key=any($1) order by key`, keys)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func TestSnapshotRefreshInstallsFreshRLSViewer(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
	seedSnapshotReader(t, rig.database)
	visible := rig.issue(t, brokerTestProject, "still public", nil)
	revoked := rig.issue(t, privateTestProject, "revoked", nil)
	served := &server{deps: rig.deps}
	served.deps.Store = snapshotRequestStore(t, rig.database)
	served.deps.System = rig.database
	caller := model.Actor{
		Kind: "session", ID: "snapshot-listed-session", Owner: new(snapshotReader), Project: new(privateTestProject),
		Credential: &model.Credential{Session: "snapshot-listed-session", Projects: []string{privateTestProject}},
	}
	ctx := withRequestViewer(served.requestContext(t.Context()), caller)
	gate, err := served.requestViewer(ctx)
	if err != nil || !slices.Contains(gate.Sees, privateTestProject) {
		t.Fatalf("gate did not see the project: %+v, %v", gate, err)
	}
	holdListedProject(ctx, gate, privateTestProject)
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	before := hook.reads.Load()
	tx, err := served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	readCtx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = snapshotViewerOf(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if got := snapshotIssueKeys(t, readCtx, tx, visible, revoked); !slices.Equal(got, []string{visible}) {
		t.Fatalf("unfiltered snapshot read = %v, want only %s", got, visible)
	}
	if slices.Contains(viewer.Sees, privateTestProject) {
		t.Fatalf("snapshot kept revoked project: %+v", viewer)
	}
	carried := viewerFrom(readCtx)
	if slices.Contains(carried.Sees, privateTestProject) {
		t.Fatalf("snapshot carried listed write hold: %+v", carried)
	}
	assertSnapshotSettings(t, readCtx, tx, brokerTestProject, snapshotReader, "snapshot-listed-session", privateTestProject, true)
	if reads := hook.reads.Load() - before; reads != 1 {
		t.Fatalf("one snapshot and repeated explicit safeguards resolved %d times, want once", reads)
	}
	listedCtx := withRequestViewer(served.requestContext(t.Context()), caller)
	raw, err := served.requestViewer(listedCtx)
	if err != nil {
		t.Fatal(err)
	}
	holdListedProject(listedCtx, raw, privateTestProject)
	if held := viewerFrom(listedCtx); !slices.Contains(held.Sees, privateTestProject) {
		t.Fatal("fixture did not install the admitted write-only hold")
	}
	for _, read := range []struct {
		name string
		ctx  context.Context
		want []string
	}{
		{"an ordinary read beside the hold", listedCtx, []string{visible}},
		{"a decision read of the admitted write", withAdmittedReads(listedCtx), []string{visible, revoked}},
		{"a decision read with no write admitted", withAdmittedReads(withRequestViewer(served.requestContext(t.Context()), caller)), []string{visible}},
	} {
		rows, err := served.deps.Store.Pool.Query(read.ctx, `select key from issues where key=any($1) order by key`, []string{visible, revoked})
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if slices.Sort(read.want); err != nil || !slices.Equal(got, read.want) {
			t.Fatalf("%s = %v (%v), want %v", read.name, got, err, read.want)
		}
	}
	writeTx, err := served.deps.Store.Pool.Begin(listedCtx)
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshotIssueKeys(t, listedCtx, writeTx, visible, revoked); len(got) != 2 {
		t.Fatalf("admitted read-committed write lost its listed hold: %v", got)
	}
	if err := writeTx.Rollback(listedCtx); err != nil {
		t.Fatal(err)
	}
	readTx, err := served.deps.Store.Pool.BeginTx(withAdmittedReads(listedCtx), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer readTx.Rollback(context.WithoutCancel(listedCtx))
	if got := snapshotIssueKeys(t, listedCtx, readTx, visible, revoked); !slices.Equal(got, []string{visible}) {
		t.Fatalf("repeatable-read carried an admitted write hold: %v", got)
	}
	assertSnapshotSettings(t, listedCtx, readTx, brokerTestProject, snapshotReader, "snapshot-listed-session", privateTestProject, true)
}

func TestEveryRequestRepeatableReadSnapshotRefreshesItsViewer(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
	seedSnapshotReader(t, rig.database)
	visible := rig.issue(t, brokerTestProject, "public boundary control", nil)
	revoked := rig.issue(t, privateTestProject, "hidden boundary row", nil)
	served := &server{deps: rig.deps}
	served.deps.Store = snapshotRequestStore(t, rig.database)
	served.deps.System = rig.database
	ctx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor(snapshotReader))
	before := hook.reads.Load()
	for range 3 {
		if _, err := served.requestViewer(ctx); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := served.deps.Store.Pool.QueryRow(ctx, `select count(*) from issues where key=any($1)`, []string{visible, revoked}).Scan(&count); err != nil || count != 2 {
			t.Fatalf("ordinary read = %d, %v", count, err)
		}
	}
	if got := hook.reads.Load() - before; got != 1 {
		t.Fatalf("ordinary work resolved %d times, want once", got)
	}
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	for range 2 {
		tx, err := served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		got := snapshotIssueKeys(t, ctx, tx, visible, revoked)
		if !slices.Equal(got, []string{visible}) {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			t.Fatalf("unlisted caller without explicit refresh read %v, want only %s", got, visible)
		}
		assertSnapshotSettings(t, ctx, tx, brokerTestProject, snapshotReader, "", "", true)
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := hook.reads.Load() - before; got != 3 {
		t.Fatalf("one ordinary resolution plus two snapshots resolved %d times, want 3", got)
	}
}

func TestIssueTreeSnapshotExcludesRevokedAccess(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
	seedSnapshotReader(t, rig.database)
	root := rig.issue(t, brokerTestProject, "public root", nil)
	visible := rig.issue(t, brokerTestProject, "public child", map[string]any{"parent": root})
	revoked := rig.issue(t, privateTestProject, "revoked child", map[string]any{"parent": root})
	awaitBackgroundWrites(t, rig.served)
	hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
	hook.armed.Store(true)
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+root+"/tree?kind=issue", nil, snapshotReader))
	if response.Code != http.StatusOK || !hook.ran.Load() {
		t.Fatalf("tree status=%d body=%s; revocation ran=%t", response.Code, response.Body.String(), hook.ran.Load())
	}
	if body := response.Body.String(); strings.Contains(body, revoked) || strings.Contains(body, "revoked child") || !strings.Contains(body, visible) {
		t.Fatalf("tree did not keep only its public child: %s", body)
	}
}
