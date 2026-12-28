package api

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/poolguard"
)

const mainIssueComponentsLateral = `
	left join lateral (
		with recursive chain as (
			select i.key as key, i.parent_key, 0 as depth
			union
			select p.key, p.parent_key, c.depth + 1
			from issues p join chain c on p.key = c.parent_key
			where c.depth < 32
		), owner as (
			select c.key, ic.mode, ic.reason
			from chain c join issue_components ic on ic.issue_key = c.key
			order by c.depth limit 1
		)
		select o.key as owner_key, o.mode, o.reason,
		       coalesce((select array_agg(m.component_id order by m.component_id)
		                 from issue_component_members m
		                 join components x on x.project_key = m.project_key and x.id = m.component_id
		                 where m.issue_key = o.key), '{}'::text[]) as ids,
		       coalesce((select array_agg(m.component_id order by m.component_id)
		                 from issue_component_members m
		                 where m.issue_key = o.key
		                   and not exists (select 1 from components x where x.project_key = m.project_key and x.id = m.component_id)), '{}'::text[]) as unknown
		from owner o
	) comp on true`

const mainIssueRepoLateral = `
	left join lateral (
		with recursive chain as (
			select i.parent_key, i.repo, 0 as depth
			union all
			select p.parent_key, p.repo, c.depth + 1
			from issues p join chain c on p.key = c.parent_key
			where c.repo is null and c.depth < 32
		)
		select
			coalesce(
				(select c.repo from chain c where c.repo is not null order by c.depth limit 1),
				(select d.default_repo from projects d where d.key = i.project_key)
			) as resolved,
			exists (
				select 1 from chain c
				where c.depth = 32 and c.repo is null and c.parent_key is not null
			) as too_deep
	) repo on true`

const mainIssueProgressLateral = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key
	) progress on true`

const mainIssueStatusCase = `case i.status
		when 'triage' then 1
		when 'icebox' then 2
		when 'backlog' then 3
		when 'todo' then 4
		when 'in_progress' then 5
		when 'testing' then 6
		when 'needs_review' then 7
		when 'retro' then 8
		when 'done' then 9
		end`

const mainIssueSummaryHead = `
	select i.key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
	       coalesce((select array_agg(l.target_key order by l.target_key) from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'), '{}'),
	       i.assignee, i.route, i.updated_at, i.last_seq,
	       coalesce((select r.revision from delivery_rank_issue_revisions r where r.issue_key = i.key), 0),
	       i.created_by, i.created_at,
	       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and a.is_primary), ''),
	       i.claimed_by, i.claimed_at,
	       count(a.id) filter (where i.closed_at is null),
	       i.tasks_done, i.tasks_total, progress.children_done, progress.children_total,
	       comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown,
	       i.repo, repo.resolved, repo.too_deep, to_char(i.due_date, 'YYYY-MM-DD'), i.closed_at
	from issues i`

const mainIssueSummaryTail = `
	left join asks a on a.issue_key = i.key and a.state = 'open'
	` + mainIssueProgressLateral + `
	` + mainIssueComponentsLateral + `
	` + mainIssueRepoLateral + `
	where ($1 = '' or i.project_key = $1)
	  and ($2 = '' or i.status = $2)
	  and ($3 = '' or i.parent_key = $3)
	  and ($4::timestamptz is null or i.updated_at >= $4)
	  and ($5::text[] = '{}' or (select array_agg(lower(label)) from unnest(i.labels) as label) @> $5)
	  and (not $6::boolean or i.closed_at is null)
	  and ((cardinality($7::smallint[]) = 0 and not $8::boolean)
	       or i.priority = any($7::smallint[])
	       or ($8::boolean and i.priority is null))
	group by i.key, progress.children_done, progress.children_total, comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown, repo.resolved, repo.too_deep
	order by ` + mainIssueStatusCase + `, i.rank asc, i.created_at asc, i.key asc
`

const (
	mainListIssuesQuery       = mainIssueSummaryHead + mainIssueSummaryTail
	mainListPinnedIssuesQuery = mainIssueSummaryHead + `
	join user_issue_state s on s.issue_key = i.key and s.login = $9 and s.pinned` + mainIssueSummaryTail
)

const (
	mainIssueReadFacts = `
		select i.key, comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown,
		       i.repo, repo.resolved, repo.too_deep,
		       i.tasks_done, i.tasks_total, progress.children_done, progress.children_total
		from issues i` + mainIssueProgressLateral + mainIssueComponentsLateral + mainIssueRepoLateral + `
		where i.key = $1`
	mainTreeIssueFacts = `
		select i.key, comp.owner_key, comp.mode, comp.reason, comp.ids, comp.unknown
		from issues i` + mainIssueComponentsLateral + `
		where i.project_key = $1
		order by ` + mainIssueStatusCase + `, i.rank asc, i.created_at asc`
	mainDeliveryIssueFacts = `
		select i.key, coalesce(comp.ids, '{}'::text[])
		from issues i` + mainIssueComponentsLateral + `
		where i.key = any($1)`
)

const mainProjectList = `
		select p.key, p.name, (
			select count(*)
			from asks a
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where a.state = 'open'
			  and coalesce(i.project_key, ar.project_key) = p.key
			  and (i.key is null or i.closed_at is null)
		), p.created_at
		from projects p
		order by p.key
	`

// If this test fails because it is brittle, delete it.
func TestTheIssueListAnswersWhatMainsStatementDid(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	closeAsCancelled(t, fixture.database, fixture.closed)
	filters := []any{"LIST", "", "", nil, []string{}, false, []int16{}, false}
	for _, listing := range []struct {
		name       string
		oracle     string
		paged      string
		unpaged    string
		pinnedBy   string
		leadColumn int
	}{
		{name: "the listing", oracle: mainListIssuesQuery, paged: listingTextsV1.walk.paged, unpaged: listingTextsV1.walk.unpaged},
		{name: "the pinned listing", oracle: mainListPinnedIssuesQuery, paged: listingTextsV1.walk.pinnedPaged, unpaged: listingTextsV1.walk.pinned, pinnedBy: "alice"},
	} {
		t.Run(listing.name, func(t *testing.T) {
			oracleArguments := slices.Clone(filters)
			arguments := append(slices.Clone(filters), nil, nil, []string{}, false, false, false, false, "", "")
			arguments[1] = []string{}
			if listing.pinnedBy != "" {
				oracleArguments = append(oracleArguments, listing.pinnedBy)
				arguments = append(arguments, listing.pinnedBy)
			}
			want := issueListRows(t, fixture.database, listing.oracle, oracleArguments, false)
			if len(want) < 4 {
				t.Fatalf("%s answered %d rows, too few for the comparison to decide anything", listing.name, len(want))
			}
			if got := issueListRows(t, fixture.database, listing.unpaged, arguments, true); !slices.Equal(got, want) {
				t.Fatalf("%s unpaged answered\n%v\nwant main's rows\n%v", listing.name, got, want)
			}
			for _, page := range []struct{ limit, offset int }{{2, 0}, {2, 2}, {3, 1}, {len(want), 0}, {2, len(want)}, {2, len(want) + 40}} {
				paged := append(slices.Clone(arguments), page.limit, page.offset)
				got, total := issueListPage(t, fixture.database, listing.paged, paged)
				start := min(page.offset, len(want))
				end := min(start+page.limit, len(want))
				if !slices.Equal(got, want[start:end]) {
					t.Errorf("%s limit %d offset %d answered\n%v\nwant main's rows\n%v", listing.name, page.limit, page.offset, got, want[start:end])
				}
				if total != len(want) {
					t.Errorf("%s limit %d offset %d counted %d, want main's %d", listing.name, page.limit, page.offset, total, len(want))
				}
			}
		})
	}
}

func closeAsCancelled(t *testing.T, database *store.Store, key string) int64 {
	t.Helper()
	ctx := context.Background()
	var seq int64
	if err := database.Pool.QueryRow(ctx, `
		with closed as (
			update issues set last_seq = last_seq + 1 where key = $1 and status = 'done' returning key, last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select key, last_seq, 'issue.closed', '{"kind":"user","id":"alice"}',
		       jsonb_build_object('key', key, 'status', 'done', 'close', jsonb_build_object('disposition', $2::text)), false, now()
		from closed
		returning seq`, key, model.IssueCloseCancelled).Scan(&seq); err != nil {
		t.Fatalf("write a cancelled close of %s: %v", key, err)
	}
	if cancelled, err := readCancelledCloses(ctx, database.Pool, []string{key}); err != nil || cancelled[key] != seq {
		t.Fatalf("the cancelled close oracle read %v (%v) for %s, want its close's seq %d", cancelled, err, key, seq)
	}
	return seq
}

func TestACancelledCloseAnswersUntilTheIssueClosesAgain(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	ctx := context.Background()
	key := fixture.keys[3]
	type answered struct {
		Key               string `json:"key"`
		Status            string `json:"status"`
		CancelledCloseSeq int64  `json:"cancelled_close_seq"`
	}
	requireAnswers := func(when string, want int64) {
		t.Helper()
		row := dispatchRequest(t, fixture.handler, http.MethodGet, "/api/v2/issues/"+key+"?exclude=artifacts", nil, "alice")
		if row.Code != http.StatusOK {
			t.Fatalf("%s: read %s: status=%d body=%s", when, key, row.Code, row.Body.String())
		}
		if got := decodeBody[answered](t, row); got.CancelledCloseSeq != want {
			t.Errorf("%s: the issue row of %s (status %s) answered cancelled_close_seq %d, want %d", when, key, got.Status, got.CancelledCloseSeq, want)
		}
		parent := fixture.keys[1]
		listing := dispatchRequest(t, fixture.handler, http.MethodGet, "/api/v1/issues?parent="+parent, nil, "alice")
		if listing.Code != http.StatusOK {
			t.Fatalf("%s: list the children of %s: status=%d body=%s", when, parent, listing.Code, listing.Body.String())
		}
		listed := decodeBody[[]answered](t, listing)
		at := slices.IndexFunc(listed, func(issue answered) bool { return issue.Key == key })
		if at < 0 {
			t.Fatalf("%s: the children of %s hold no %s: %+v", when, parent, key, listed)
		}
		if got := listed[at].CancelledCloseSeq; got != want {
			t.Errorf("%s: the listing answered %s's cancelled_close_seq %d, want %d", when, key, got, want)
		}
	}
	stored := func() int64 {
		t.Helper()
		var seq int64
		if err := fixture.database.Pool.QueryRow(ctx, `select coalesce((select seq from issue_cancelled_closes where issue_key = $1), 0)`, key).Scan(&seq); err != nil {
			t.Fatalf("read %s's row of issue_cancelled_closes: %v", key, err)
		}
		return seq
	}
	patch := func(body map[string]any) {
		t.Helper()
		if response := dispatchRequest(t, fixture.handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("patch %s with %v: status=%d body=%s", key, body, response.Code, response.Body.String())
		}
	}
	requireAnswers("after its ordinary close", 0)

	tracked := poolguard.WithTransactionTracking(ctx)
	tx, err := fixture.database.Pool.Begin(tracked)
	if err != nil {
		t.Fatalf("begin the cancelled close of %s: %v", key, err)
	}
	defer tx.Rollback(tracked)
	closed, err := fixture.server.deps.Events.Append(tracked, tx, issueOwner(key).event("issue.closed", model.Actor{Kind: "user", ID: "alice"},
		map[string]any{"key": key, "status": "done", "close": map[string]any{"disposition": model.IssueCloseCancelled}}))
	if err != nil {
		t.Fatalf("append the cancelled close of %s: %v", key, err)
	}
	if err := tx.Commit(tracked); err != nil {
		t.Fatalf("commit the cancelled close of %s: %v", key, err)
	}
	closedSeq := int64(closed.Seq)
	if got := stored(); got != closedSeq || got == 0 {
		t.Fatalf("after its cancelled close at seq %d, %s's row of issue_cancelled_closes holds %d, want the close's seq", closedSeq, key, got)
	}
	requireAnswers("after its cancelled close", closedSeq)

	patch(map[string]any{"status": "todo"})
	requireAnswers("after it was reopened", 0)
	patch(map[string]any{"status": "done"})
	if got := stored(); got != 0 {
		t.Errorf("after an ordinary close that followed its cancelled close, issue_cancelled_closes holds %s with seq %d, want no row", key, got)
	}
	requireAnswers("after an ordinary close that followed its cancelled close", 0)
}

//go:embed testdata/listing-main-8d354c25-unpaged.sql
var main8d354c25Listing string

//go:embed testdata/listing-main-8d354c25-paged.sql
var main8d354c25PagedListing string

//go:embed testdata/listing-main-8d354c25-pinned.sql
var main8d354c25PinnedListing string

//go:embed testdata/listing-main-8d354c25-pinned-paged.sql
var main8d354c25PinnedPagedListing string

func mainListing(t *testing.T, sent speedStatement) speedStatement {
	t.Helper()
	for _, shapes := range []listingShapes{listingTextsV1.walk, listingTextsV1.stored, listingTextsV1.resolved} {
		switch sent.sql {
		case shapes.unpaged:
			return speedStatement{sql: main8d354c25Listing, arguments: sent.arguments}
		case shapes.paged:
			return speedStatement{sql: main8d354c25PagedListing, arguments: sent.arguments}
		case shapes.pinned:
			return speedStatement{sql: main8d354c25PinnedListing, arguments: sent.arguments}
		case shapes.pinnedPaged:
			return speedStatement{sql: main8d354c25PinnedPagedListing, arguments: sent.arguments}
		}
	}
	for _, shapes := range []priorityPageShapes{priorityPageTexts.stored, priorityPageTexts.resolved} {
		if sent.sql == shapes.unpaged {
			return speedStatement{sql: main8d354c25Listing, arguments: priorityPageListingArguments(t, sent.arguments)}
		}
		if sent.sql == shapes.atOffset {
			return speedStatement{sql: main8d354c25PagedListing, arguments: priorityPageListingArguments(t, sent.arguments)}
		}
	}
	t.Fatalf("the listing sent a statement that is none of its twelve /api/v1 texts and no indexed single-priority listing read whole or from an offset")
	return speedStatement{}
}

func isMainListingText(statement string) bool {
	switch statement {
	case main8d354c25Listing, main8d354c25PagedListing, main8d354c25PinnedListing, main8d354c25PinnedPagedListing:
		return true
	}
	return false
}

func scanMainListing(ctx context.Context, s *server, statement string, arguments []any, paged bool) ([]displaymodel.IssueSummary, int, error) {
	issues := []displaymodel.IssueSummary{}
	total := 0
	err := s.queryListing(ctx, statement, arguments, func(rows pgx.Rows) error {
		actors := make(actorDecodeCache)
		var row issueSummaryRow
		inPage := true
		var leading []any
		if paged {
			leading = []any{&total, &inPage}
		}
		targets := row.targets(leading...)
		if last := targets[len(targets)-1]; last != any(&row.issue.CancelledCloseSeq) {
			return fmt.Errorf("the live listing row's last target is %T, not cancelled_close_seq, so main's texts no longer answer it less one column", last)
		}
		targets = targets[:len(targets)-1]
		for rows.Next() {
			row = issueSummaryRow{}
			if err := rows.Scan(targets...); err != nil {
				return err
			}
			if !inPage {
				continue
			}
			issue, err := row.resolveWith(actors)
			if err != nil {
				return err
			}
			issues = append(issues, issue)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if !paged {
		total = len(issues)
	}
	keys := make([]string, len(issues))
	for index, issue := range issues {
		keys[index] = issue.Key
	}
	cancelled, err := readCancelledCloses(ctx, s.deps.Store.Pool, keys)
	if err != nil {
		return nil, 0, err
	}
	for index := range issues {
		issues[index].CancelledCloseSeq = cancelled[issues[index].Key]
	}
	return issues, total, nil
}

const cancelledCloseOracle = `select i.key, case when i.status = 'done' then coalesce((
		select case when e.payload #>> '{close,disposition}' = 'cancelled' then e.seq else 0 end
		from events e where e.issue_key = i.key and e.type = 'issue.closed'
		order by e.seq desc limit 1), 0) else 0 end
	from issues i where i.key = any($1)`

func readCancelledCloses(ctx context.Context, q queryer, keys []string) (map[string]int64, error) {
	rows, err := q.Query(ctx, cancelledCloseOracle, keys)
	if err != nil {
		return nil, fmt.Errorf("read the cancelled closes of %d issues from their events: %w", len(keys), err)
	}
	cancelled := map[string]int64{}
	for rows.Next() {
		var key string
		var seq int64
		if err := rows.Scan(&key, &seq); err != nil {
			rows.Close()
			return nil, err
		}
		cancelled[key] = seq
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(cancelled) != len(keys) {
		return nil, fmt.Errorf("the cancelled close oracle read %d of %d issues", len(cancelled), len(keys))
	}
	return cancelled, nil
}

func priorityPageListingArguments(t *testing.T, page []any) []any {
	t.Helper()
	if len(page) != 2 && len(page) != 4 {
		t.Fatalf("an indexed single-priority listing sent arguments %v, want the priority and open, with a limit and offset for a page", page)
	}
	priority, named := page[0].(string)
	open, opened := page[1].(bool)
	if !named || !opened {
		t.Fatalf("an indexed single-priority listing sent arguments %v, want the priority and open first", page)
	}
	var none *time.Time
	arguments := []any{"", []string{}, "", none, []string{}, open, []int16{}, false, none, none,
		[]string{priority}, false, false, false, false, "", ""}
	return append(arguments, page[2:]...)
}

func listingWithPerRowResolution(t *testing.T, sent speedStatement) speedStatement {
	t.Helper()
	for _, source := range []issueListingSource{listingStored, listingResolved} {
		if sent.sql == priorityPageTexts.of(source).unpaged {
			sent = speedStatement{sql: listingTextsV1.selectText(false, false, source), arguments: priorityPageListingArguments(t, sent.arguments)}
			break
		}
	}
	const components = `comp_owner as (
		select r.issue_key as key, r.component_owner as owner_key, ic.mode, ic.reason
		from issue_resolved r
		join issue_components ic on ic.issue_key = r.component_owner
		where r.issue_key in (select key from subjects)
	)` + issueComponentsMembersByOwner
	replacements := []string{
		issueResolvedTerms + `, ` + issueComponentsTermsResolved, components,
		issueResolvedJoin, strings.Replace(issueResolvedJoin, "listed_resolved", "issue_resolved", 1),
		issueSummaryPrimaryArtifactJoin, strings.Replace(issueSummaryPrimaryArtifactJoin, "a.is_primary",
			"a.is_primary and a.issue_key in (select key from subjects)", 1),
	}
	if strings.Contains(sent.sql, "listed_resolved") {
		for index := 0; index < len(replacements); index += 2 {
			if !strings.Contains(sent.sql, replacements[index]) {
				t.Fatalf("the resolved listing has no replacement key for its per-row shared-resolution joins: %q", replacements[index])
			}
		}
	}
	perRow := strings.NewReplacer(replacements...).Replace(sent.sql)
	if perRow == sent.sql {
		t.Fatal("the per-row shared-resolution joins leave the listing statement unchanged")
	}
	return speedStatement{sql: perRow, arguments: sent.arguments}
}

// Base verdict: passes at the base commit, whose own copy of this test finishes each listing's
// rows as the listing handler does.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each count is two reads of one plan that must agree to the buffer, with no allowance (countSpeedStatement), and a reset of the backend's catalog caches between them, which the package's parallel tests cause as they create and drop databases on the same Postgres server, charges a scan node with the catalog pages it reads again.
func TestNoListingShapeReadsMoreThanMainsText(t *testing.T) {
	corpus := seedListCorpus(t)
	attachListCorpusComponents(t, corpus)
	trace := &speedTrace{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: corpus.database, tracer: trace, identity: headerIdentity(corpus.database)})
	custom := &server{deps: Deps{Store: planCacheStore(t, corpus.database, "force_custom_plan", 4)}}
	genericPlan := &server{deps: Deps{Store: planCacheStore(t, corpus.database, "force_generic_plan", 4)}}
	largest := corpus.priorities[0]
	for _, shape := range []struct {
		name, target string
		cheaper      bool
	}{
		{"an unfiltered page of 50", "/api/v1/issues?limit=50", false},
		{"the open issues' page of 50", "/api/v1/issues?open=true&limit=50", false},
		{"a project's page of 50", "/api/v1/issues?project=PRD02&limit=50", false},
		{"the open issues, unpaged", "/api/v1/issues?open=true", false},
		{"a priority's list", "/api/v1/issues?advances=" + largest, true},
		{"a priority's open list", "/api/v1/issues?advances=" + largest + "&open=true", true},
		{"a priority's page of 50", "/api/v1/issues?advances=" + largest + "&limit=50", false},
	} {
		_, listing := compareWithMergeBase(t, handler, trace, custom, genericPlan, shape.target)
		main := mainListing(t, listing)
		perRow := listingWithPerRowResolution(t, listing)
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			connection, err := corpus.database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatalf("take a connection of the corpus: %v", err)
			}
			defer connection.Release()
			for _, generic := range []bool{false, true} {
				plan := "the plan made for its arguments"
				if generic {
					plan = "the generic plan"
				}
				today := countSpeedStatement(t, connection.Conn(), shape.name+" under "+plan, listing.sql, listing.arguments, generic)
				then := countSpeedStatement(t, connection.Conn(), shape.name+" in main's text under "+plan, main.sql, main.arguments, generic)
				t.Logf("%s (%s) under %s answers main's bytes and its scans read %.0f shared buffers against %.0f in main's text, %.2fx, at most 1.00x",
					shape.name, shape.target, plan, today.buffers, then.buffers, today.buffers/then.buffers)
				if today.buffers > then.buffers {
					t.Errorf("%s (%s) under %s its scans read %.0f shared buffers against %.0f in main's text (%.2fx), want no more",
						shape.name, shape.target, plan, today.buffers, then.buffers, today.buffers/then.buffers)
				}
				previous := countSpeedStatement(t, connection.Conn(), shape.name+" with per-row shared-resolution joins under "+plan, perRow.sql, perRow.arguments, generic)
				t.Logf("%s (%s) under %s reads %.0f shared buffers against %.0f with per-row shared-resolution joins, %.2fx",
					shape.name, shape.target, plan, today.buffers, previous.buffers, today.buffers/previous.buffers)
				if today.buffers > previous.buffers || (shape.cheaper && today.buffers == previous.buffers) {
					want := "no more"
					if shape.cheaper {
						want = "strictly fewer"
					}
					t.Errorf("%s (%s) under %s reads %.0f shared buffers against %.0f with per-row shared-resolution joins, want %s",
						shape.name, shape.target, plan, today.buffers, previous.buffers, want)
				}
			}
		})
	}
}

func TestTheListedClosedIssueHoldsAnOpenAsk(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	var open int
	if err := fixture.database.Pool.QueryRow(context.Background(),
		`select count(*) from asks where issue_key = $1 and state = 'open'`, fixture.closed).Scan(&open); err != nil {
		t.Fatalf("count %s's open asks: %v", fixture.closed, err)
	}
	if open == 0 {
		t.Fatalf("%s holds no open ask, so the listing's closed-issue rule is not under test", fixture.closed)
	}
	listed := decodeBody[[]displaymodel.IssueSummary](t, dispatchRequest(t, fixture.handler, http.MethodGet, "/api/v1/issues?project=LIST", nil, "alice"))
	for _, issue := range listed {
		if issue.Key == fixture.closed && issue.OpenAsks != 0 {
			t.Fatalf("the closed %s lists %d open asks, want 0 while it holds %d", issue.Key, issue.OpenAsks, open)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheOtherResolvedReadsAnswerWhatMainsLateralsDid(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	ctx := context.Background()
	pool := fixture.database.Pool

	for _, key := range fixture.keys {
		var components componentsScan
		var repo repoScan
		var progress progressScan
		var scanned string
		targets := []any{&scanned}
		targets = append(targets, components.targets()...)
		targets = append(targets, repo.targets()...)
		targets = append(targets, progress.targets()...)
		if err := pool.QueryRow(ctx, mainIssueReadFacts, key).Scan(targets...); err != nil {
			t.Fatalf("read main's facts for %s: %v", key, err)
		}
		own, resolved, err := repo.resolve(key)
		if err != nil {
			t.Fatalf("resolve main's repository for %s: %v", key, err)
		}
		issue, read, err := fixture.server.loadIssueWithProgress(ctx, pool, key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		if got, want := issueFactText(t, issue.Components), issueFactText(t, components.resolve(key)); got != want {
			t.Errorf("the read of %s answers components %s, want main's %s", key, got, want)
		}
		if got, want := issueFactText(t, []any{issue.Repo, issue.ResolvedRepo}), issueFactText(t, []any{own, resolved}); got != want {
			t.Errorf("the read of %s answers repository %s, want main's %s", key, got, want)
		}
		if got, want := issueFactText(t, read), issueFactText(t, progress.resolve()); got != want {
			t.Errorf("the read of %s answers progress %s, want main's %s", key, got, want)
		}
	}

	treeWant := map[string]string{}
	rows, err := pool.Query(ctx, mainTreeIssueFacts, "LIST")
	if err != nil {
		t.Fatalf("read main's tree facts: %v", err)
	}
	order := []string{}
	for rows.Next() {
		var key string
		var components componentsScan
		if err := rows.Scan(append([]any{&key}, components.targets()...)...); err != nil {
			t.Fatalf("scan main's tree facts: %v", err)
		}
		treeWant[key] = issueFactText(t, components.resolve(key))
		order = append(order, key)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read main's tree facts: %v", err)
	}
	tree, err := loadTreeIssues(ctx, pool, "LIST")
	if err != nil {
		t.Fatalf("read the tree's issues: %v", err)
	}
	if len(tree) != len(order) {
		t.Fatalf("the tree reads %d issues, want main's %d", len(tree), len(order))
	}
	for index, issue := range tree {
		if issue.Key != order[index] {
			t.Fatalf("the tree reads %s at %d, want main's %s", issue.Key, index, order[index])
		}
		if got := issueFactText(t, issue.Components); got != treeWant[issue.Key] {
			t.Errorf("the tree reads %s with components %s, want main's %s", issue.Key, got, treeWant[issue.Key])
		}
	}

	deliveryWant := map[string]string{}
	rows, err = pool.Query(ctx, mainDeliveryIssueFacts, fixture.keys)
	if err != nil {
		t.Fatalf("read main's delivery facts: %v", err)
	}
	for rows.Next() {
		var key string
		var ids []string
		if err := rows.Scan(&key, &ids); err != nil {
			t.Fatalf("scan main's delivery facts: %v", err)
		}
		qualified := make([]string, len(ids))
		for index, id := range ids {
			qualified[index] = deliveryComponentKey("LIST", id)
		}
		deliveryWant[key] = fmt.Sprint(qualified)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read main's delivery facts: %v", err)
	}
	facts, err := fixture.server.deliveryIssueFacts(ctx, fixture.keys)
	if err != nil {
		t.Fatalf("read the delivery facts: %v", err)
	}
	if len(facts) != len(deliveryWant) {
		t.Fatalf("the delivery facts cover %d issues, want main's %d", len(facts), len(deliveryWant))
	}
	for key, issue := range facts {
		if got := fmt.Sprint(issue.components); got != deliveryWant[key] {
			t.Errorf("the delivery facts give %s components %s, want main's %s", key, got, deliveryWant[key])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheProjectListCountsWhatMainsSubqueryDid(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	rows, err := fixture.database.Pool.Query(context.Background(), mainProjectList)
	if err != nil {
		t.Fatalf("read main's project list: %v", err)
	}
	want := []string{}
	counted := 0
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("scan main's project list: %v", err)
		}
		want = append(want, fmt.Sprint(values...))
		if fmt.Sprint(values[2]) != "0" {
			counted++
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read main's project list: %v", err)
	}
	if len(want) < 2 || counted == 0 {
		t.Fatalf("main's project list answered %v, want several projects and at least one open ask among them", want)
	}
	listed := decodeBody[[]model.Project](t, dispatchRequest(t, fixture.handler, http.MethodGet, "/api/v1/projects", nil, "alice"))
	got := make([]string, 0, len(listed))
	for _, project := range listed {
		got = append(got, fmt.Sprint(project.Key, project.Name, project.OpenAsks, project.CreatedAt))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the project list answered\n%v\nwant main's rows\n%v", got, want)
	}
}

func TestARouteStatusPageIsStillCutAfterTheRosterFilter(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	handler, _ := routeStatusServer(t, roster)
	keys := createListedIssues(t, handler, "ROUTED", 6)
	for index, key := range keys {
		if index%2 == 1 {
			continue
		}
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"route": "role:reviewer"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("route %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	roster.set("reviewer-session", "reviewer")
	whole := listedKeys(t, handler, "project=ROUTED&route_status=live")
	if len(whole) != 3 {
		t.Fatalf("the routed listing is %v, want the three routed issues", whole)
	}
	for _, page := range []struct{ limit, offset int }{{2, 0}, {2, 2}, {2, 9}} {
		query := "project=ROUTED&route_status=live&limit=" + strconv.Itoa(page.limit) + "&offset=" + strconv.Itoa(page.offset)
		read, ok := readPage(t, handler, query)
		if !ok {
			continue
		}
		start := min(page.offset, len(whole))
		end := min(start+page.limit, len(whole))
		if got := summaryKeys(read.Issues); !slices.Equal(got, whole[start:end]) || read.Total != len(whole) {
			t.Errorf("?%s answered %v total %d, want %v total %d", query, got, read.Total, whole[start:end], len(whole))
		}
	}
}

func TestAPagedListingFailsOnlyOnABadChainOfItsOwnRows(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	keys := createListedIssues(t, handler, "LOOP", 6)
	bad := keys[len(keys)-1]
	above := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LOOP", "title": "Above the loop", "parent": bad, "force": true,
	}, "alice"))
	if _, err := database.Pool.Exec(context.Background(),
		`update issues set parent_key = $1 where key = $2`, above.Key, bad); err != nil {
		t.Fatalf("loop %s's parent chain: %v", bad, err)
	}
	for query, want := range map[string]int{
		"project=LOOP":                   http.StatusInternalServerError,
		"project=LOOP&limit=3&offset=0":  http.StatusOK,
		"project=LOOP&limit=3&offset=3":  http.StatusInternalServerError,
		"project=LOOP&limit=3&offset=90": http.StatusOK,
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
		if response.Code != want {
			t.Errorf("?%s: status=%d body=%s, want %d", query, response.Code, response.Body.String(), want)
		}
	}
	if page, ok := readPage(t, handler, "project=LOOP&limit=3&offset=0"); ok {
		if got := summaryKeys(page.Issues); !slices.Equal(got, keys[0:3]) || page.Total != len(keys)+1 {
			t.Errorf("the page before the loop answered %v total %d, want %v total %d", got, page.Total, keys[0:3], len(keys)+1)
		}
	}
}

func issueFactText(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("render %v: %v", value, err)
	}
	return string(encoded)
}

func issueListRows(t *testing.T, database *store.Store, statement string, arguments []any, advances bool) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("run the listing: %v", err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a listed row: %v", err)
		}
		if advances {
			values = issueRowWithoutAdvances(t, database, values)
		}
		read = append(read, fmt.Sprint(values...))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the listing: %v", err)
	}
	return read
}

const advancesColumnsAt = 8

func issueRowWithoutAdvances(t *testing.T, database *store.Store, values []any) []any {
	t.Helper()
	own, revision, inherited := values[advancesColumnsAt], values[advancesColumnsAt+1], values[advancesColumnsAt+2]
	if empty := fmt.Sprint(own, " ", revision, " ", inherited); empty != "[] 0 []" {
		t.Fatalf("a listed row of this fixture answered the advances columns %s, want the empty relation", empty)
	}
	if movedAt, movedBy := values[advancesColumnsAt+3], values[advancesColumnsAt+4]; movedAt != nil || movedBy != nil {
		t.Fatalf("a listed row of a request that asked for no move answered it moved at %v by %v, want neither", movedAt, movedBy)
	}
	key, _ := values[0].(string)
	last := len(values) - 1
	cancelled, err := readCancelledCloses(context.Background(), database.Pool, []string{key})
	if err != nil {
		t.Fatalf("read %s's cancelled close: %v", key, err)
	}
	if got := fmt.Sprint(values[last]); got != strconv.FormatInt(cancelled[key], 10) {
		t.Fatalf("listed %s answered %s in its last column, cancelled_close_seq, want %d from its close events", key, got, cancelled[key])
	}
	return slices.Concat(values[:advancesColumnsAt], values[advancesColumnsAt+7:last])
}

func issueListPage(t *testing.T, database *store.Store, statement string, arguments []any) ([]string, int) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("run the paged listing: %v", err)
	}
	defer rows.Close()
	read := []string{}
	total := 0
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a paged row: %v", err)
		}
		total = int(values[0].(int64))
		if !values[1].(bool) {
			continue
		}
		read = append(read, fmt.Sprint(issueRowWithoutAdvances(t, database, values[2:])...))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the paged listing: %v", err)
	}
	return read, total
}

type issueListFixture struct {
	handler  http.Handler
	server   *server
	database *store.Store
	keys     []string
	closed   string
}

func newIssueListFixture(t *testing.T) issueListFixture {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := context.Background()
	for _, project := range []string{"LIST", "OTHER"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	setDefaultRepository(t, handler, "LIST", "acme/widgets")
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('LIST', 1, 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (902, 'LIST', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('LIST', 'platform', 'The platform', '', null, 902, 1), ('LIST', 'api', 'Public API', '', 'platform', 902, 1)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the component model: %v", err)
		}
	}

	create := func(body map[string]any) string {
		t.Helper()
		body["project"], body["force"] = "LIST", true
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %v: status=%d body=%s", body["title"], response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response).Key
	}
	root := create(map[string]any{"title": "Platform work", "repo": "acme/gadgets",
		"components": map[string]any{"mode": "explicit", "ids": []string{"platform"}}})
	child := create(map[string]any{"title": "Service work", "parent": root, "priority": 1})
	grandchild := create(map[string]any{"title": "Endpoint work", "parent": child,
		"components": map[string]any{"mode": "explicit", "ids": []string{"api"}}})
	done := create(map[string]any{"title": "Finished child", "parent": child})
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+done,
		map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("finish %s: status=%d body=%s", done, response.Code, response.Body.String())
	}
	blocked := create(map[string]any{"title": "Blocked on two", "blocked_by": []string{root, child},
		"labels": []string{"frontend"}, "assignee": "bob"})
	create(map[string]any{"title": "Not architectural", "components": map[string]any{"mode": "none", "reason": "process"}})
	withSpec := create(map[string]any{"title": "Issue with a spec", "spec": "A spec\n"})
	closed := create(map[string]any{"title": "Closed with a question"})
	keys := []string{root, child, grandchild, done, blocked, withSpec, closed}

	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocked,
		map[string]any{"route": "role:reviewer"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("route %s: status=%d body=%s", blocked, response.Code, response.Body.String())
	}
	for _, key := range []string{root, grandchild, closed} {
		response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
			"question": "What next on " + key + "?",
			"actor":    sessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("ask on %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	if _, err := database.Pool.Exec(ctx,
		`update issues set status = 'done', closed_at = now() where key = $1`, closed); err != nil {
		t.Fatalf("close %s: %v", closed, err)
	}
	if _, err := database.Pool.Exec(ctx,
		`insert into issue_component_members (issue_key, project_key, component_id) values ($1, 'LIST', 'retired-thing')`,
		grandchild); err != nil {
		t.Fatalf("retire a member of %s: %v", grandchild, err)
	}
	for _, key := range []string{root, grandchild, blocked, closed} {
		if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state",
			map[string]bool{"pinned": true}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("pin %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/claim",
		map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("claim %s: status=%d body=%s", child, response.Code, response.Body.String())
	}

	for _, bulk := range []struct {
		what      string
		statement string
	}{
		{"the other issues", `
			insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			select 'LIST-' || n, 'LIST', n, 'Bulk issue ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 6, '0'),
			       case when n % 5 = 0 then $1 else null end
			from generate_series(1000, 1300) n
		`},
		{"their blockers", `
			insert into issue_links (issue_key, target_key, kind)
			select 'LIST-' || n, $1, 'blocked_by' from generate_series(1000, 1300) n where n % 7 = 0
		`},
		{"their open asks", `
			insert into asks (issue_key, author, question)
			select 'LIST-' || n, '{"kind":"user","id":"alice"}', 'Bulk question ' || n
			from generate_series(1000, 1300) n where n % 11 = 0 and $1 <> ''
		`},
		{"another project's issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'OTHER-' || n, 'OTHER', n, 'Other issue ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 6, '0')
			from generate_series(1000, 1300) n where $1 <> ''
		`},
	} {
		if _, err := database.Pool.Exec(ctx, bulk.statement, root); err != nil {
			t.Fatalf("seed %s: %v", bulk.what, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "analyze"); err != nil {
		t.Fatalf("analyze the seeded fixture: %v", err)
	}
	return issueListFixture{handler: handler, server: served, database: database, keys: keys, closed: closed}
}
