package activityoverview_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/activityoverview"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const overviewReader = "overview-reader@example.test"

func mountOverview(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	keys := auth.SingleSigningKey("overview-test")
	person := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, keys, nil)}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() {
		if err := documents.Shutdown(testwait.Context(t)); err != nil {
			t.Errorf("shut down documents: %v", err)
		}
	})
	deps, err := api.NewDeps(api.DepsInput{Store: database, Identity: person, Docs: documents, Events: broker})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	t.Cleanup(api.Register(mux, t.Context(), deps).Wait)
	return mux
}

func overviewRequest(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	request.Header.Set(identity.UserHeader, overviewReader)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func readOverview(t *testing.T, handler http.Handler, query string) activityoverview.Overview {
	t.Helper()
	response := overviewRequest(t, handler, http.MethodGet, "/api/v2/overview?project=ROUTE"+query, "")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/overview = %d, want 200: %s", response.Code, response.Body.String())
	}
	var answer activityoverview.Overview
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode Overview: %v", err)
	}
	return answer
}

func seedOverviewRoute(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("seed Overview route: %v", err)
	}
}

func startOverviewWorker(t *testing.T, database *store.Store) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		activityoverview.Run(ctx, &activityoverview.Tables{Pool: database.Pool}, nil)
	}()
	stop := func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func fillOverview(t *testing.T, database *store.Store) {
	t.Helper()
	tables := &activityoverview.Tables{Pool: database.Pool}
	before, err := tables.LastPass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer startOverviewWorker(t, database)()
	testwait.Until(t, "the Overview worker to publish a new pass", func() (activityoverview.Source, bool) {
		pass, err := tables.LastPass(t.Context())
		if err != nil {
			t.Fatalf("read Overview pass: %v", err)
		}
		return pass, !pass.Missing && !pass.Pending && pass.Observed.After(before.Observed)
	})
}

func TestOverviewReadsDraftAndUnreadPullFacts(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values ('ROUTE', 'Overview route', $1)`, overviewReader)
	seedOverviewRoute(t, database, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ROUTE-1', 'ROUTE', 1, 'Populated open pulls', 'open', '{"kind":"user","id":"seed"}'::jsonb, 'a')`)
	seedOverviewRoute(t, database, `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at, checked_at)
		values ('acme/widgets', 11, 'head-11', 'open', 'ROUTE-1', now(), now()),
		       ('acme/widgets', 12, 'head-12', 'open', 'ROUTE-1', now(), now()),
		       ('acme/widgets', 13, 'head-13', 'open', 'ROUTE-1', now(), now()),
		       ('acme/widgets', 14, 'head-14', 'open', 'ROUTE-1', now(), now()),
		       ('acme/widgets', 15, 'head-15', 'open', 'ROUTE-1', now(), now());
		insert into pull_request_window_facts (repo, number, head_sha, draft, unread)
		values ('acme/widgets', 11, 'head-11', true, '{}'),
		       ('acme/widgets', 12, 'head-12', null, '{}'),
		       ('acme/widgets', 13, 'old-head-13', true, '{}'),
		       ('acme/widgets', 14, 'head-14', false, '{}'),
		       ('acme/widgets', 15, 'head-15', true, '{state}');
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks)
		values ('acme/widgets', 11, 'old-head-11', '{}', '{old-ci}'),
		       ('acme/widgets', 14, 'head-14', '{}', '{ci}');`)
	fillOverview(t, database)
	answer := readOverview(t, mountOverview(t, database), "")
	if answer.NotMerged == nil || answer.NotMerged.Total != 5 {
		t.Fatalf("Not merged = %+v, want five populated pull requests (claims %+v)", answer.NotMerged, answer.Claims.OpenPulls)
	}
	want := map[int]activityoverview.NotMergedReason{
		11: "draft", 12: "reason_not_known", 13: "reason_not_known", 14: "failing_check", 15: "reason_not_known",
	}
	for _, group := range answer.NotMerged.Groups {
		for _, row := range group.Rows {
			if row.Reason != want[row.Number] || row.Reason != group.Reason {
				t.Errorf("pull #%d has reason %q in group %q, want %q", row.Number, row.Reason, group.Reason, want[row.Number])
			}
			delete(want, row.Number)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing pulls: %v", want)
	}
}

func TestOverviewShowsPullTitlesOnlyForVisibleIssues(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values
			('ROUTE', 'Visible project', $1), ('VAULT', 'Private project', 'vault-owner')`, overviewReader)
	seedOverviewRoute(t, database, `
		update projects set visibility = 'private', owner = 'vault-owner' where key = 'VAULT';
		insert into issues (key, project_key, number, title, status, created_by, rank) values
			('ROUTE-1', 'ROUTE', 1, 'Visible issue', 'open', '{"kind":"user","id":"seed"}', 'a'),
			('VAULT-1', 'VAULT', 1, 'Private issue', 'open', '{"kind":"user","id":"seed"}', 'a');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, event_at, checked_at, merged_at)
		values ('acme/widgets', 61, 'head-61', 'merged', 'ROUTE-1', 'Public merged title', now(), now(), now()),
		       ('acme/widgets', 62, 'head-62', 'open', 'ROUTE-1', 'Public open title', now(), now(), null),
		       ('acme/widgets', 63, 'head-63', 'open', 'ROUTE-1', '', now(), now(), null),
		       ('acme/widgets', 64, 'head-64', 'merged', 'VAULT-1', 'Private merged title', now(), now(), now()),
		       ('acme/widgets', 65, 'head-65', 'open', 'VAULT-1', 'Private open title', now(), now(), null);
		insert into pull_request_window_facts (repo, number, head_sha, draft)
		values ('acme/widgets', 62, 'head-62', false), ('acme/widgets', 63, 'head-63', false),
		       ('acme/widgets', 65, 'head-65', false);`)
	fillOverview(t, database)
	handler := mountOverview(t, database)
	answer := readOverview(t, handler, "")
	if answer.Rows == nil || len(*answer.Rows) != 1 || len((*answer.Rows)[0].Pulls) != 1 {
		t.Fatalf("rows = %v, want the visible issue and its one merged pull", answer.Rows)
	}
	merged := (*answer.Rows)[0].Pulls[0]
	if merged.Number != 61 || merged.Title == nil || *merged.Title != "Public merged title" {
		t.Errorf("merged pull = %+v, want #61 with its stored title", merged)
	}
	if answer.NotMerged == nil || answer.NotMerged.Total != 2 {
		t.Fatalf("open pulls = %v, want two visible pulls", answer.NotMerged)
	}
	open := make(map[int]*string)
	for _, group := range answer.NotMerged.Groups {
		for _, pull := range group.Rows {
			open[pull.Number] = pull.Title
		}
	}
	if title := open[62]; title == nil || *title != "Public open title" {
		t.Errorf("open pull #62 title = %v, want its stored title", title)
	}
	if title, exists := open[63]; !exists || title != nil {
		t.Errorf("untitled pull #63 = %v (%v), want a visible pull with no title", title, exists)
	}
	hidden := overviewRequest(t, handler, http.MethodGet, "/api/v2/overview?project=VAULT", "")
	if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), "Private merged title") ||
		strings.Contains(hidden.Body.String(), "Private open title") {
		t.Errorf("private project answered %d %s, want 404 without pull titles", hidden.Code, hidden.Body.String())
	}
}

type overviewPassTrace struct {
	storetest.StatementGate
	committed chan struct{}
}

func (trace *overviewPassTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, query pgx.TraceQueryEndData) {
	if query.CommandTag.String() == "COMMIT" {
		select {
		case trace.committed <- struct{}{}:
		default:
		}
	}
}

func appendOverviewClose(t *testing.T, database *store.Store, issue string) (pgx.Tx, model.Event) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(testwait.Context(t)) })
	if _, err := tx.Exec(t.Context(), `update issues set status = 'done' where key = $1`, issue); err != nil {
		t.Fatal(err)
	}
	appended, err := events.NewBroker().Append(t.Context(), tx, model.Event{
		IssueKey: &issue,
		Type:     "issue.closed",
		Actor:    model.Actor{Kind: "user", ID: overviewReader},
		Payload:  map[string]any{"status": "done", "changed": []string{"status"}},
	})
	if err != nil {
		t.Fatalf("append close event for %s: %v", issue, err)
	}
	return tx, appended
}

func TestOverviewCatchesLateIssueCommitWithConcurrentWorkers(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values ('ROUTE', 'Overview route', $1)`, overviewReader)
	seedOverviewRoute(t, database, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ROUTE-1', 'ROUTE', 1, 'Older transaction', 'open', '{"kind":"user","id":"seed"}'::jsonb, 'a'),
		       ('ROUTE-2', 'ROUTE', 2, 'Newer transaction', 'open', '{"kind":"user","id":"seed"}'::jsonb, 'b')`)
	fillOverview(t, database)
	older, oldEvent := appendOverviewClose(t, database, "ROUTE-1")
	newer, newEvent := appendOverviewClose(t, database, "ROUTE-2")
	if oldEvent.ID >= newEvent.ID || !oldEvent.CreatedAt.Before(newEvent.CreatedAt) {
		t.Fatalf("the older transaction did not draw the earlier id and timestamp: %+v, %+v", oldEvent, newEvent)
	}
	if err := newer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	first, second := &overviewPassTrace{committed: make(chan struct{}, 1)}, &overviewPassTrace{committed: make(chan struct{}, 1)}
	firstPublishing, secondReading := make(chan uint32, 1), make(chan uint32, 1)
	release := make(chan struct{})
	first.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "insert into activity_overview_pass")
	}, func(ctx context.Context, conn *pgx.Conn) {
		firstPublishing <- conn.PgConn().PID()
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	second.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "insert into activity_overview_cursor")
	}, func(_ context.Context, conn *pgx.Conn) {
		secondReading <- conn.PgConn().PID()
	})
	stopFirst := startOverviewWorker(t, storetest.TracedStore(t, database, first))
	firstPID := testwait.Receive(t, "the first worker reaching publication while the older issue transaction remains open", firstPublishing)
	stopSecond := startOverviewWorker(t, storetest.TracedStore(t, database, second))
	secondPID := testwait.Receive(t, "the second worker reaching the cursor before the first worker commits", secondReading)
	testwait.UntilBeforeAnswer(t, "the second worker to wait on the first worker's cursor lock", "the second worker's commit", second.committed, func() (bool, bool) {
		var waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select $1 = any(pg_blocking_pids($2))
			and exists (select from pg_stat_activity where pid = $2 and query like '%from activity_overview_cursor%')`,
			firstPID, secondPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	close(release)
	testwait.Receive(t, "the first worker committing", first.committed)
	testwait.Receive(t, "the second worker committing", second.committed)
	stopFirst()
	stopSecond()

	if err := older.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Logf("event %d at %s committed after event %d at %s and both workers' passes",
		oldEvent.ID, oldEvent.CreatedAt, newEvent.ID, newEvent.CreatedAt)
	fillOverview(t, database)
	answer := readOverview(t, mountOverview(t, database), "")
	if answer.OpenWork == nil || answer.OpenWork.Open != 0 {
		t.Fatalf("Open work after both events committed = %+v, want zero open issues", answer.OpenWork)
	}
	t.Logf("Open work after both issue transactions committed: %d open, %d blocked", answer.OpenWork.Open, answer.OpenWork.Blocked)
}

func TestOverviewReportsRealCompletionsAndReopens(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values ('ROUTE', 'Overview route', $1)`, overviewReader)
	seedOverviewRoute(t, database, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ROUTE-1', 'ROUTE', 1, 'Done without a merge', 'in_progress', '{"kind":"user","id":"seed"}'::jsonb, 'a'),
		       ('ROUTE-2', 'ROUTE', 2, 'Merged and reopened', 'in_progress', '{"kind":"user","id":"seed"}'::jsonb, 'b')`)
	handler := mountOverview(t, database)
	for _, change := range []struct{ key, body string }{
		{"ROUTE-1", `{"status":"done"}`},
		{"ROUTE-2", `{"status":"done"}`},
		{"ROUTE-2", `{"status":"in_progress"}`},
	} {
		response := overviewRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+change.key, change.body)
		if response.Code != http.StatusOK {
			t.Fatalf("PATCH %s %s = %d: %s", change.key, change.body, response.Code, response.Body.String())
		}
	}
	var statuses []string
	err := database.Pool.QueryRow(t.Context(), `
		select array_agg(issue_key || ':' || type || ':' || (payload->>'status') order by issue_key, seq)
		from events where issue_key in ('ROUTE-1', 'ROUTE-2') and (payload->'changed') ? 'status'`).Scan(&statuses)
	wantStatuses := []string{"ROUTE-1:issue.closed:done", "ROUTE-2:issue.closed:done", "ROUTE-2:issue.updated:in_progress"}
	if err != nil || !slices.Equal(statuses, wantStatuses) {
		t.Fatalf("the real issue writer stored %v (%v), want %v", statuses, err, wantStatuses)
	}
	t.Logf("the issue writer stored %v", statuses)
	seedOverviewRoute(t, database, `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, attribution_source, event_at, checked_at, merged_at)
		values ('acme/widgets', 21, 'merged-head', 'merged', 'ROUTE-2', 'title_body', now(), now(), now())`)
	fillOverview(t, database)
	answer := readOverview(t, handler, "")
	if answer.Done == nil || answer.Done.Finished != 1 || answer.Done.Merged != 1 {
		t.Fatalf("Done = %+v, want one completed issue and one merge (completion claim %+v)", answer.Done, answer.Claims.Finished)
	}
	if answer.DoneByIssue == nil || len(*answer.DoneByIssue) != 1 || (*answer.DoneByIssue)[0].Key != "ROUTE-1" {
		t.Fatalf("Done by issue = %v, want only ROUTE-1", answer.DoneByIssue)
	}
	if answer.Rows == nil || answer.RowsTotal == nil || *answer.RowsTotal != 2 || len(*answer.Rows) != 2 {
		t.Fatalf("issue rows = %v, want the done-only and merge-only issue", answer.Rows)
	}
	for _, row := range *answer.Rows {
		switch row.Key {
		case "ROUTE-1":
			if row.Done == nil || !*row.Done || row.Merges == nil || *row.Merges != 0 {
				t.Errorf("done-only issue = %+v, want done with no merges", row)
			}
		case "ROUTE-2":
			if row.Done == nil || *row.Done || row.Merges == nil || *row.Merges != 1 {
				t.Errorf("reopened issue = %+v, want one merge and done=false", row)
			}
			if row.Title == nil || *row.Title != "Merged and reopened" {
				t.Errorf("reopened issue title = %v, want the title from its issue row", row.Title)
			}
		default:
			t.Errorf("unexpected Overview row %s", row.Key)
		}
	}
}

func TestOverviewKeepsDependentFiguresUnknownUntilItsPopulationIsKnown(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values ('ROUTE', 'Overview route', $1)`, overviewReader)
	seedOverviewRoute(t, database, `
		insert into issues (key, project_key, number, title, status, created_by, rank, priority)
		select 'ROUTE-' || n, 'ROUTE', n, 'Open issue ' || n, 'in_progress',
		       '{"kind":"user","id":"seed"}'::jsonb, lpad(n::text, 6, '0'), 1
		from generate_series(1, 501) n;
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at, checked_at)
		values ('acme/widgets', 31, 'head-31', 'open', 'ROUTE-1', now(), now());
		insert into pull_request_window_facts (repo, number, head_sha, draft)
		values ('acme/widgets', 31, 'head-31', true);`)
	var earlier time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	handler := mountOverview(t, database)
	t.Run("before the first pass", func(t *testing.T) {
		assertUnknownPopulation(t, readOverview(t, handler, ""))
	})
	first := &overviewPassTrace{committed: make(chan struct{}, 1)}
	stop := startOverviewWorker(t, storetest.TracedStore(t, database, first))
	testwait.Receive(t, "the first batch to commit", first.committed)
	stop()
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from activity_overview_issue`).Scan(&rows); err != nil || rows != 500 {
		t.Fatalf("first pass published %d issues (%v), want 500 of 501", rows, err)
	}
	t.Run("while the population is loading", func(t *testing.T) {
		assertUnknownPopulation(t, readOverview(t, handler, ""))
	})
	fillOverview(t, database)
	t.Run("after the population is known", func(t *testing.T) {
		answer := readOverview(t, handler, "")
		if answer.OpenWork == nil || answer.OpenWork.Open != 501 || answer.NotMerged == nil || answer.NotMerged.Total != 1 {
			t.Errorf("Open work = %+v, Not merged = %+v, want 501 open issues and one open pull", answer.OpenWork, answer.NotMerged)
		}
		if answer.ShouldMove == nil || answer.ShouldMove.Count != 0 || answer.ShouldMove.Unclaimed != 501 {
			t.Errorf("Should move = %+v, want zero unmoved among 501 unclaimed since the default checkpoint", answer.ShouldMove)
		}
	})
	t.Run("at an earlier cut", func(t *testing.T) {
		assertUnknownPopulation(t, readOverview(t, handler, "&to="+url.QueryEscape(earlier.Format(time.RFC3339Nano))))
	})
	t.Run("after a failed pass", func(t *testing.T) {
		seedOverviewRoute(t, database, `alter table activity_overview_issue add constraint reject_close check (state <> 'done')`)
		late, _ := appendOverviewClose(t, database, "ROUTE-1")
		if err := late.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer startOverviewWorker(t, database)()
		tables := activityoverview.Tables{Pool: database.Pool}
		testwait.Until(t, "the failed worker to mark its last pass", func() (activityoverview.Source, bool) {
			pass, err := tables.LastPass(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return pass, pass.Behind
		})
		answer := readOverview(t, handler, "")
		if counts := answer.Claims.Counts; counts.Detail == nil || counts.Through == nil ||
			!strings.Contains(*counts.Detail, "is out of date (last updated "+counts.Through.UTC().Format("2 Jan 15:04")+" UTC)") {
			t.Errorf("issue freshness = %+v, want a stale-data warning with its last update time", counts)
		}
		for label, claim := range overviewDependentClaims(answer) {
			if claim.State == activityoverview.Complete || claim.Detail == nil || !strings.Contains(*claim.Detail, "latest refresh failed") {
				t.Errorf("%s = %+v, want the failed pass reflected in the claim", label, claim)
			}
		}
	})
}

func TestOverviewShouldMoveCanReadAnEmptyPopulation(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values ('ROUTE', 'Overview route', $1)`, overviewReader)
	fillOverview(t, database)
	answer := readOverview(t, mountOverview(t, database), "")
	if answer.ShouldMove == nil || *answer.ShouldMove != (activityoverview.ShouldMove{}) || answer.Claims.ShouldMove.State == activityoverview.Unknown {
		t.Fatalf("Should move = %+v (claim %+v), want an answered zero for a fully read empty project", answer.ShouldMove, answer.Claims.ShouldMove)
	}
}

func assertUnknownPopulation(t *testing.T, answer activityoverview.Overview) {
	t.Helper()
	for label, claim := range overviewDependentClaims(answer) {
		if claim.State != activityoverview.Unknown || claim.Detail == nil || claim.Through != nil {
			t.Errorf("%s = %+v, want unknown with a reason and no read-through time", label, claim)
		}
	}
	if answer.OpenWork != nil || answer.Done != nil || answer.ShouldMove != nil || answer.NotMerged != nil ||
		answer.Rows != nil || answer.RowsTotal != nil || answer.DoneByIssue != nil {
		t.Errorf("unavailable population yielded figures or lists: %+v", answer)
	}
}

func overviewDependentClaims(answer activityoverview.Overview) map[string]activityoverview.Coverage {
	return map[string]activityoverview.Coverage{
		"open work": answer.Claims.Counts, "completed": answer.Claims.Finished, "merged": answer.Claims.Merged,
		"open pulls": answer.Claims.OpenPulls, "should move": answer.Claims.ShouldMove,
	}
}

func TestOverviewKeepsBlockersAndReasonsForCanonicalPulls(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values ('ROUTE', 'Overview route', $1)`, overviewReader)
	seedOverviewRoute(t, database, `
		insert into issues (key, project_key, number, title, status, created_by, rank, repo)
		values ('ROUTE-1', 'ROUTE', 1, 'The unblocked issue', 'open', '{"kind":"user","id":"seed"}'::jsonb, 'a', 'acme/widgets'),
		       ('ROUTE-2', 'ROUTE', 2, 'The blocked issue', 'open', '{"kind":"user","id":"seed"}'::jsonb, 'b', 'acme/docs'),
		       ('ROUTE-3', 'ROUTE', 3, 'An open prerequisite', 'open', '{"kind":"user","id":"seed"}'::jsonb, 'c', 'acme/docs');
		insert into issue_links (issue_key, kind, target_key) values ('ROUTE-2', 'blocked_by', 'ROUTE-3');
		insert into issue_external_links (issue_key, url, kind)
		values ('ROUTE-2', 'https://github.com/ACME/Widgets/pull/41', 'url');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at, checked_at)
		values ('acme/widgets', 41, 'head-41', 'open', 'ROUTE-1', now(), now()),
		       ('Acme/Widgets', 42, 'head-42', 'open', 'ROUTE-1', now(), now());
		insert into pull_request_window_facts (repo, number, head_sha, draft)
		values ('acme/widgets', 41, 'head-41', true), ('acme/widgets', 42, 'head-42', true);`)

	attributor := delivery.NewAttributor()
	for _, key := range []string{"ROUTE-1", "ROUTE-2"} {
		heads, err := attributor.HeadsAttributedTo(t.Context(), database.Pool, key, delivery.HeadAnswers{}, nil, nil)
		if err != nil || !slices.ContainsFunc(heads, func(head delivery.AttributedHead) bool {
			return head.Open && head.Number == 41
		}) {
			t.Fatalf("the attribution reader returned %v (%v) for %s, want the shared open pull #41", heads, err, key)
		}
	}

	fillOverview(t, database)
	handler := mountOverview(t, database)
	answer := readOverview(t, handler, "")
	if answer.NotMerged == nil || answer.NotMerged.Total != 2 {
		t.Fatalf("Not merged = %+v, want two canonical pulls", answer.NotMerged)
	}
	got := make(map[int]activityoverview.OpenPull)
	for _, group := range answer.NotMerged.Groups {
		for _, row := range group.Rows {
			if _, duplicate := got[row.Number]; duplicate {
				t.Errorf("pull #%d appears more than once", row.Number)
			}
			got[row.Number] = row
		}
	}
	if shared := got[41]; shared.Reason != "waits_for_issue" || shared.Hold == nil || !strings.Contains(*shared.Hold, "ROUTE-2") {
		t.Errorf("shared pull #41 = %+v, want ROUTE-2's blocker before the draft reason", shared)
	}
	if mixed := got[42]; mixed.Reason != "draft" || mixed.Repository != "acme/widgets" {
		t.Errorf("mixed-case pull #42 = %+v, want the draft reason under acme/widgets", mixed)
	}

	if malformed := overviewRequest(t, handler, http.MethodGet, "/api/v2/overview?project=ROUTE&to=not-a-time", ""); malformed.Code != http.StatusBadRequest {
		t.Errorf("GET Overview with a malformed cut = %d, want 400: %s", malformed.Code, malformed.Body.String())
	}
}

func TestOverviewReadsReviewsInTheCanonicalRepository(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values ('ROUTE', 'Overview route', $1)`, overviewReader)
	seedOverviewRoute(t, database, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ROUTE-1', 'ROUTE', 1, 'Pull requests under review', 'open', '{"kind":"user","id":"seed"}'::jsonb, 'a');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at, checked_at)
		values ('Acme/Widgets', 51, 'head-51', 'open', 'ROUTE-1', now(), now()),
		       ('Acme/Widgets', 52, 'head-52', 'open', 'ROUTE-1', now(), now()),
		       ('Acme/Widgets', 53, 'head-53', 'open', 'ROUTE-1', now(), now());
		insert into pull_request_window_facts (repo, number, head_sha, draft)
		values ('acme/widgets', 51, 'head-51', false), ('acme/widgets', 52, 'head-52', false),
		       ('acme/widgets', 53, 'head-53', false);
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ('acme/widgets', 51, 'reviewer-who-requested-changes', 51, 'CHANGES_REQUESTED', 'head-51', now(), true),
		       ('acme/widgets', 52, 'reviewer-who-approved', 52, 'APPROVED', 'head-52', now(), true);
		insert into pull_request_closes (repo, number, issue_key, rule, status, entered_at, dropped_at)
		values ('Acme/Widgets', 53, 'ROUTE-1', 'done', 'done', now(), now());`)
	fillOverview(t, database)
	answer := readOverview(t, mountOverview(t, database), "")
	if answer.NotMerged == nil || answer.NotMerged.Total != 3 {
		t.Fatalf("Not merged = %+v, want three open pulls", answer.NotMerged)
	}
	want := map[int]activityoverview.NotMergedReason{51: "changes_requested", 52: "approved", 53: "out_of_queue"}
	for _, group := range answer.NotMerged.Groups {
		for _, pull := range group.Rows {
			if pull.Repository != "acme/widgets" || pull.Reason != want[pull.Number] {
				t.Errorf("pull %d has repository %q and reason %q, want acme/widgets and %q",
					pull.Number, pull.Repository, pull.Reason, want[pull.Number])
			}
			if pull.Number == 51 && (pull.Hold == nil || *pull.Hold != "reviewer-who-requested-changes") {
				t.Errorf("pull 51 hold is %v, want the reviewer who requested changes", pull.Hold)
			}
			delete(want, pull.Number)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing pulls: %v", want)
	}
}

func TestOverviewCurrentReadUsesThePassVisibleInItsSnapshot(t *testing.T) {
	database := storetest.Open(t)
	seedOverviewRoute(t, database, `
		insert into projects (key, name, default_assignee) values ('ROUTE', 'Overview route', $1)`, overviewReader)
	gate := storetest.NewStatementGate()
	handler := mountOverview(t, storetest.TracedStore(t, database, gate))
	before := time.Now().UTC()
	var published time.Time
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(strings.ToLower(query.SQL), "begin isolation level repeatable read read only deferrable")
	}, func(ctx context.Context, _ *pgx.Conn) {
		seedOverviewRoute(t, database, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('ROUTE-1', 'ROUTE', 1, 'Created before the snapshot', 'open', '{"kind":"user","id":"seed"}'::jsonb, 'a');
			insert into pull_request_heads (repo, number, head_sha, state, issue_key, attribution_source, event_at, checked_at, merged_at)
			values ('acme/widgets', 54, 'head-54', 'merged', 'ROUTE-1', 'title_body', now(), now(), now());`)
		fillOverview(t, database)
		tables := activityoverview.Tables{Pool: database.Pool}
		pass, err := tables.LastPass(ctx)
		if err != nil || pass.Missing || !pass.Observed.After(before) {
			t.Fatalf("the pass inside the request's snapshot gate = %+v, %v", pass, err)
		}
		published = pass.Observed
	})
	answer := readOverview(t, handler, "")
	if published.IsZero() {
		t.Fatal("the overview request did not reach the snapshot gate")
	}
	if answer.OpenWork == nil || answer.OpenWork.Open != 1 || answer.Done == nil || answer.Done.Merged != 1 {
		t.Errorf("current read got Open work %+v and Done %+v, want the new issue and merge before its snapshot", answer.OpenWork, answer.Done)
	}
	if answer.AsOf.Before(published) || answer.AsOf.Sub(answer.Checkpoint) != 24*time.Hour {
		t.Errorf("current cut %s and checkpoint %s, want a cut at or above pass %s with a 24-hour window",
			answer.AsOf, answer.Checkpoint, published)
	}
	historical := readOverview(t, handler, "&to="+url.QueryEscape(before.Format(time.RFC3339Nano)))
	assertUnknownPopulation(t, historical)
}
