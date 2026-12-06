package api

// GET /api/v1/merge-window/rules answers, for each repository named to the merge window, the
// rules observation the window's reconcile and evaluator record (merge_window_rules_observations)
// and its judgement at the server's clock, the one a merge_after write is held to. The tests need
// DISPATCH_TEST_DATABASE_URL, as every test of this package that opens a store.

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// windowRulesRow is one repository's row of merge_window_rules_observations, as the reconcile's
// rules half and the evaluator's writer half write it.
type windowRulesRow struct {
	repo, trunk, unread, writerRevision string
	known, required                     bool
	integration, writerApp              int64
	observedAt, writerSeenAt            *time.Time
}

// seedWindowRules writes rows, and for each repository of branches its default branch as the
// window's last complete read recorded it.
func seedWindowRules(t *testing.T, database *store.Store, branches map[string]string, rows ...windowRulesRow) {
	t.Helper()
	ctx := t.Context()
	for repo, branch := range branches {
		if _, err := database.Pool.Exec(ctx, `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, $2, 'base', '{}', now())
			on conflict (repo) do update set default_branch = excluded.default_branch`, repo, branch); err != nil {
			t.Fatalf("record the default branch of %s: %v", repo, err)
		}
	}
	for _, row := range rows {
		if _, err := database.Pool.Exec(ctx, `
			insert into merge_window_rules_observations (repo, trunk, known, unread, required_check, integration_id, observed_at,
				writer_app_id, writer_revision, writer_seen_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			on conflict (repo) do update set trunk = excluded.trunk, known = excluded.known, unread = excluded.unread,
				required_check = excluded.required_check, integration_id = excluded.integration_id, observed_at = excluded.observed_at,
				writer_app_id = excluded.writer_app_id, writer_revision = excluded.writer_revision, writer_seen_at = excluded.writer_seen_at`,
			row.repo, row.trunk, row.known, row.unread, row.required, row.integration, row.observedAt,
			row.writerApp, row.writerRevision, row.writerSeenAt); err != nil {
			t.Fatalf("record the rules observation of %s: %v", row.repo, err)
		}
	}
}

// enforcedRules is the row of a window that enforces merge order on repo at now: its trunk's rules
// require merge-window bound to the writer's App, read and written within the minute.
func enforcedRules(repo string, now time.Time) windowRulesRow {
	read := now.Add(-time.Minute)
	return windowRulesRow{repo: repo, trunk: mergeOrderTrunk, known: true, required: true, integration: mergeOrderWriterApp, observedAt: &read,
		writerApp: mergeOrderWriterApp, writerRevision: "0123456789abcdef0123456789abcdef01234567", writerSeenAt: &read}
}

// newWindowRulesServer is a server whose DISPATCH_MERGE_WINDOW_REPOS names repos and whose merge
// window rules source and trunk source are the reconcile's own (delivery.WindowRulesSource) over
// its database, as cmd/dispatch wires them.
func newWindowRulesServer(t *testing.T, repos ...string) (http.Handler, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	source := delivery.NewWindowRulesSource(database.Pool, nil)
	handler, _, _ := newTestServer(t, testServerOptions{store: database, mergeWindowRepos: repos, mergeWindowRules: source, mergeWindowTrunks: source})
	return handler, database
}

// The route answers each repository named to the window, sorted, with its stored row and the
// coverage a merge_after write of it is judged by now: acme/widgets enforced; acme/gadgets read
// unread, whose observation keeps its failure; acme/nothing, no row at all, unread; and
// acme/moved, whose default branch moved since its rules were read, wrong_trunk. A row of a
// repository the window does not name (acme/other) is not answered. A caller that is not signed in
// is refused, as on every merge-window read, and a window that names no repository answers none.
func TestRulesObservationRoute(t *testing.T) {
	t.Parallel()
	handler, database := newWindowRulesServer(t, "acme/widgets", "acme/gadgets", "acme/nothing", "acme/moved")
	now := time.Now()
	failed := now.Add(-2 * time.Minute)
	seedWindowRules(t, database, map[string]string{"acme/widgets": "main", "acme/gadgets": "main", "acme/moved": "trunk", "acme/other": "main"},
		enforcedRules("acme/widgets", now),
		windowRulesRow{repo: "acme/gadgets", trunk: mergeOrderTrunk, unread: "branch rules of main: GitHub answered 404", observedAt: &failed},
		enforcedRules("acme/moved", now),
		enforcedRules("acme/other", now))

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/merge-window/rules", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/merge-window/rules: status=%d body=%s", response.Code, response.Body.String())
	}
	answer := decodeBody[mergeWindowRulesAnswer](t, response)
	var repos []string
	for _, repository := range answer.Repositories {
		repos = append(repos, repository.Repo)
	}
	if want := []string{"acme/gadgets", "acme/moved", "acme/nothing", "acme/widgets"}; !slices.Equal(repos, want) {
		t.Fatalf("the route answered the repositories %v, want %v", repos, want)
	}
	gadgets, moved, nothing, widgets := answer.Repositories[0], answer.Repositories[1], answer.Repositories[2], answer.Repositories[3]
	if widgets.Coverage != (mergeWindowCoverage{Enforced: true}) || widgets.WindowTrunk != mergeOrderTrunk || widgets.Observation == nil {
		t.Fatalf("acme/widgets answered %+v, want its row, enforced, at %s", widgets, mergeOrderTrunk)
	}
	if o := widgets.Observation; !o.Known || !o.RequiredCheck || o.IntegrationID != mergeOrderWriterApp || o.WriterAppID != mergeOrderWriterApp ||
		o.Trunk != mergeOrderTrunk || o.ObservedAt == nil || o.WriterSeenAt == nil || o.WriterRevision == "" {
		t.Fatalf("acme/widgets' row answered %+v", o)
	}
	if gadgets.Coverage != (mergeWindowCoverage{Reason: mergewindow.CoverageUnread}) || gadgets.Observation == nil ||
		gadgets.Observation.Known || gadgets.Observation.Unread != "branch rules of main: GitHub answered 404" {
		t.Fatalf("acme/gadgets answered %+v (%+v), want its unread row, unread", gadgets, gadgets.Observation)
	}
	if nothing.Coverage != (mergeWindowCoverage{Reason: mergewindow.CoverageUnread}) || nothing.Observation != nil || nothing.WindowTrunk != "" {
		t.Fatalf("acme/nothing answered %+v, want no row, unread", nothing)
	}
	if moved.Coverage != (mergeWindowCoverage{Reason: mergewindow.CoverageWrongTrunk}) || moved.WindowTrunk != "refs/heads/trunk" {
		t.Fatalf("acme/moved answered %+v, want wrong_trunk against refs/heads/trunk", moved)
	}

	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/merge-window/rules", nil, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("a caller not signed in: status=%d body=%s, want 401", response.Code, response.Body.String())
	}
	off, _ := newWindowRulesServer(t)
	response = dispatchRequest(t, off, http.MethodGet, "/api/v1/merge-window/rules", nil, "alice")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"repositories":[]`) {
		t.Fatalf("a window that names no repository: status=%d body=%s, want no repository", response.Code, response.Body.String())
	}
}
