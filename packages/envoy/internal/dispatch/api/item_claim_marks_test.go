package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func itemClaimMarksLeft(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_item_claim_marks`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func itemClaimHeldHead(t *testing.T, database *store.Store, repo string, number int) (pgx.Tx, func()) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = tx.Rollback(context.Background())
		}
	}
	t.Cleanup(release)
	if _, err := tx.Exec(t.Context(), `select from pull_request_heads where repo = $1 and number = $2 for no key update`, repo, number); err != nil {
		t.Fatal(err)
	}
	return tx, release
}

func TestItemClaimMarksPublicRequestCommitsBeforeHeldHeadIsReleased(t *testing.T) {
	t.Parallel()
	x := newLinkWindow(t, nil)
	var repo string
	if err := x.h.Store.Pool.QueryRow(t.Context(), `select repo from pull_request_heads where number = 401 limit 1`).Scan(&repo); err != nil {
		t.Fatal(err)
	}
	_, release := itemClaimHeldHead(t, x.h.Store, repo, 401)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRecorder()
		x.handler.ServeHTTP(r, linkRequest(t, x.low, 401))
		answered <- r
	}()
	response := testwait.Receive(t, "the all-public committed link while its head stays held", answered)
	if response.Code != http.StatusOK {
		t.Fatalf("committed public link: %d %s", response.Code, response.Body.String())
	}
	if count := itemClaimMarksLeft(t, x.h.Store); count == 0 {
		t.Fatal("the committed link left no mark for its held head")
	}
	release()
	if err := x.h.Store.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestItemClaimMarksPrivateCommittedSuccessIsBoundedAndDrainsAfterRelease(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	visible := f.project(t, "MARKOPEN")
	hidden := f.project(t, "MARKHIDE")
	seedExec(t, f.database, "make the hidden project private", `update projects set visibility = 'private' where key = 'MARKHIDE'`)
	const repo = "acme/mark-bound"
	seedExec(t, f.database, "store a linked head with unread words", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
		values ($1, 91, 'marked-head', 'work', 'main', 'open', $2, 'external_link')`, repo, visible)
	f.settleClaims(t)
	requestPool := storetest.Request(t, f.database).Pool
	outsider := store.WithViewer(t.Context(), store.Viewer{Person: accessFull, Sees: []string{"MARKOPEN"}, Open: true})
	read := func() int {
		t.Helper()
		var count int
		if err := requestPool.QueryRow(outsider, `select count(*) from pull_request_heads where repo = $1 and number = 91`, repo).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count := read(); count != 0 {
		t.Fatalf("unread linked head was visible before the private link: %d", count)
	}
	_, release := itemClaimHeldHead(t, f.database, repo, 91)
	began := time.Now()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- f.send(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{
			"external_links": []map[string]string{{"url": "https://github.com/" + repo + "/pull/91"}},
		}, accessOwner)
	}()
	testwait.Until(t, "the private link's committed repair mark", func() (int, bool) {
		n := itemClaimMarksLeft(t, f.database)
		return n, n > 0
	})
	if count := read(); count != 0 {
		t.Fatalf("the deferred private link exposed previously hidden content: %d", count)
	}
	response := testwait.Receive(t, "committed success at the two-second settlement bound", answered)
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("committed response took %s, want the two-second bound plus request work", took)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("the committed write returned %d %s, want success", response.Code, response.Body.String())
	}
	if count := itemClaimMarksLeft(t, f.database); count == 0 {
		t.Fatal("a held head's repair disappeared at the request bound")
	}
	workerCtx, stop := context.WithCancel(t.Context())
	defer stop()
	wake := make(chan struct{}, 1)
	finished := make(chan struct{})
	go func() { RunItemClaimMarks(workerCtx, f.database, wake); close(finished) }()
	release()
	testwait.Until(t, "the immediate worker to settle after release", func() (int, bool) {
		n := itemClaimMarksLeft(t, f.database)
		return n, n == 0
	})
	if count := read(); count != 0 {
		t.Fatalf("settled private claim was visible to an outsider: %d", count)
	}
	stop()
	testwait.Receive(t, "the repair worker to stop", finished)
}

func TestItemClaimMarksWorkerDrainsACrashedWritersMarksAtBoot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedExec(t, database, "leave a committed crashed writer's mark", `insert into pull_request_item_claim_marks
		(repo, number, head_sha, head_ref, read_via) values ('acme/crashed', 7, 'crashed-head', 'crashed-branch', 'acme/source')`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan struct{})
	go func() { RunItemClaimMarks(ctx, database, make(chan struct{})); close(finished) }()
	testwait.Until(t, "boot drain without another notification or fill pass", func() (int, bool) {
		n := itemClaimMarksLeft(t, database)
		return n, n == 0
	})
	var retained bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pull_request_item_heads
		where repo = 'acme/crashed' and number = 7 and head_sha = 'crashed-head' and head_ref = 'crashed-branch' and read_via = 'acme/source')`).Scan(&retained); err != nil || !retained {
		t.Fatalf("crashed writer's retained provenance=%t error=%v", retained, err)
	}
	cancel()
	testwait.Receive(t, "the repair worker to stop", finished)
}

func TestItemClaimMarksUnsetPublicHeadRemainsReadableToAFullMember(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended('pull-request-link-read:acme/unset#8', 0))`); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "an older writer inserts a contended unclaimed head", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state) values ('acme/unset', 8, 'unset-head', 'work', 'main', 'open')`)
	var unset bool
	if err := database.Pool.QueryRow(t.Context(), `select item_claims_unread is null from pull_request_heads where repo = 'acme/unset' and number = 8`).Scan(&unset); err != nil || !unset {
		t.Fatalf("contended raw head has unset claims=%t error=%v", unset, err)
	}
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "full@example.com", Open: true})
	var count int
	if err := requests.Pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = 'acme/unset' and number = 8`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("all-public full member reads %d unset heads error=%v, want one as on main", count, err)
	}
}

func TestItemClaimMarksRequestHelperExposesNoOtherWritersOrMaintenance(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedExec(t, database, "another writer's pending item", `insert into pull_request_item_claim_marks (repo, number) values ('acme/closed', 1)`)
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "reader@example.com", Open: true})
	var writer *string
	if err := requests.Pool.QueryRow(ctx, `select public.request_pull_request_item_claim_marks()`).Scan(&writer); err != nil || writer != nil {
		t.Fatalf("request helper exposed another transaction: %v error=%v", writer, err)
	}
	for _, sql := range []string{
		`insert into pull_request_item_claim_marks (repo,number) values ('acme/closed',2)`,
		`select public.settle_pull_request_item_claim_marks('acme/closed',1)`,
		`select public.maintain_pull_request_item_claims('[{"repo":"acme/closed","number":1}]'::jsonb)`,
	} {
		if _, err := requests.Pool.Exec(ctx, sql); err == nil {
			t.Errorf("request directly used private maintenance: %s", sql)
		}
	}
}
