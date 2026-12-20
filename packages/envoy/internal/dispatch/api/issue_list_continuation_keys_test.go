package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// keptKeysListSize is the count of the generated list
// TestTheKeyRowsOfAListPastTwentyThousandKeysHoldEachKeyInItsPlace keeps: two whole top-level
// slices of issueContinuationWrite's cut (20,000 keys each), then one whole middle cut (2,500) and
// 130 keys more, so its last key row is a short one.
const keptKeysListSize = 2*80*continuation.ChunkSize + 10*continuation.ChunkSize + 130

// keptKeysEnds names the first and the last of keys, for a failure that cannot print thousands.
func keptKeysEnds(keys []string) string {
	if len(keys) == 0 {
		return "no key"
	}
	return fmt.Sprintf("%d keys %q to %q", len(keys), keys[0], keys[len(keys)-1])
}

// TestTheKeyRowsOfAListPastTwentyThousandKeysHoldEachKeyInItsPlace runs the key write of a first
// page's key statement as the builder writes it (issueContinuedKeyWrite, with issueContinuedFiltered
// and issueContinuationWrite's three-level cut), its `filtered` term reading keptKeysListSize
// generated keys of one project rather than as many seeded issues. The statement answers the list's
// count and its first 250 keys and keeps one continuation of that total and that project, whose key
// rows, chunks 0 to 170, each hold the list's keys from place 250n to 250n + 249, the last its 130:
// past place 2,500 and past place 20,000 as before them. A later page's read of the kept keys
// (readKeptKeys) at limit 250 across the middle cut at place 2,375, across the top cuts at places
// 19,875 and 39,875, and at the list's end answers the list's keys at those places.
//
// Base verdict: fails at the base commit (no migration creates issue_continuations, and no key
// statement keeps a list).
func TestTheKeyRowsOfAListPastTwentyThousandKeysHoldEachKeyInItsPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('KEEP', 'Keep', 'alice')`); err != nil {
		t.Fatalf("create the project KEEP: %v", err)
	}
	list := make([]string, keptKeysListSize)
	for place := range list {
		list[place] = fmt.Sprintf("KEEP-%06d", place+1)
	}
	// Every generated key shares the status, rank and created_at the status order reads first, so
	// the list's order is its keys' own, which zero-padding makes their numbers' order.
	param := nextParameters(0)
	limit := param()
	text := `with ` + issueContinuedFiltered(`generate_series(1, `+strconv.Itoa(keptKeysListSize)+`) as n`, "",
		`'KEEP-' || lpad(n::text, 6, '0') as key, 'KEEP'::text as project_key, 'todo'::text as status, 'U'::text as rank,
		       timestamptz '2026-12-01 00:00:00+00' as created_at`, "") + `, ` +
		issueContinuedKeyWrite(param, limit, v2OrderStatus, true)
	row := issueContinuationRow{
		id: uuid.New(), owner: issuelistseed.Login(1), route: "GET /api/v2/issues", path: "",
		filters: continuation.FilterDigest(url.Values{}),
	}
	var total int
	var firstKeys []string
	var expires *time.Time
	if err := database.Pool.QueryRow(ctx, text, append([]any{continuation.ChunkSize}, row.arguments()...)...).Scan(&total, &firstKeys, &expires); err != nil {
		t.Fatalf("run the key write over %d generated keys: %v", keptKeysListSize, err)
	}
	if total != keptKeysListSize || !slices.Equal(firstKeys, list[:continuation.ChunkSize]) || expires == nil {
		t.Fatalf("the key write answers count %d, %s and expires_at %v, want %d, the list's first %s and an expires_at",
			total, keptKeysEnds(firstKeys), expires, keptKeysListSize, keptKeysEnds(list[:continuation.ChunkSize]))
	}

	stored := readStoredContinuation(t, database, row.id)
	if stored.total != keptKeysListSize || !slices.Equal(stored.projects, []string{"KEEP"}) {
		t.Errorf("the continuation keeps total %d of projects %v, want %d of [KEEP]", stored.total, stored.projects, keptKeysListSize)
	}
	chunks := (keptKeysListSize + continuation.ChunkSize - 1) / continuation.ChunkSize
	if len(stored.chunks) != chunks {
		t.Errorf("the continuation keeps %d key rows, want %d", len(stored.chunks), chunks)
	}
	var wrong []int
	for chunk, keys := range stored.chunks {
		from := chunk * continuation.ChunkSize
		want := list[min(from, len(list)):min(from+continuation.ChunkSize, len(list))]
		if slices.Equal(keys, want) {
			continue
		}
		wrong = append(wrong, chunk)
		if len(wrong) <= 5 {
			t.Errorf("key row %d holds %s, want the places %d to %d of the list, %s", chunk, keptKeysEnds(keys), from, from+len(want)-1, keptKeysEnds(want))
		}
	}
	if len(wrong) > 0 {
		t.Errorf("%d of the %d key rows hold other keys than their places of the list: %v", len(wrong), len(stored.chunks), wrong)
	}

	for _, place := range []int{2375, 19875, 39875, keptKeysListSize - 130} {
		end := min(place+continuation.ChunkSize, keptKeysListSize)
		keys, err := readKeptKeys(ctx, database.Pool, row.id, place, continuation.ChunkSize, end)
		if err != nil {
			t.Errorf("read the kept keys at place %d: %v", place, err)
			continue
		}
		if !slices.Equal(keys, list[place:end]) {
			t.Errorf("the kept keys at place %d are %s, want the list's %s", place, keptKeysEnds(keys), keptKeysEnds(list[place:end]))
		}
	}
}

// TestAFirstPageOfExactlyItsLimitKeepsNothingAndOneMoreKeepsTheList reads, over
// issuelistseed.Scale(120), four lists that each fit one page of 250: the plain list on
// GET /api/v2/projects/PS/issues and on GET /api/v2/issues (the index forms of the key statement),
// a key= set of 12 of its keys (a form of the filter terms), and route_status=live on the project
// route with every open issue routed to a role the fake listener lists (whose kept keys the roster
// chooses in Go). A first page with continuation=true whose limit is the list's count answers the
// whole list with no rel="next" and leaves both continuation tables as they were. One whose limit is
// one less answers all but the last key with a rel="next" whose token names that place, and keeps
// one continuation of the whole list; its next page answers the last key at that offset, with no
// rel="next".
//
// Base verdict: fails at the base commit (continuation=true is refused 400 QUERY_KEY_UNKNOWN).
func TestAFirstPageOfExactlyItsLimitKeepsNothingAndOneMoreKeepsTheList(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &fakeRoster{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: newFakeListenerServer(t, roster), clock: clocktest.Held()})
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where closed_at is null`, "role:"+continuationLiveRole); err != nil {
		t.Fatalf("route the open issues: %v", err)
	}
	roster.set("ses_continuation_live", continuationLiveRole)
	send := signedInAs(handler, issuelistseed.Login(1))
	projectPath := "/api/v2/projects/" + corpus.LargestProject + "/issues"

	// readWhole is the list of path and query, read without continuation in one page of 250.
	readWhole := func(t *testing.T, path string, query url.Values) []string {
		t.Helper()
		query = maps.Clone(query)
		query.Set("limit", "250")
		resp := send(t, path+"?"+query.Encode())
		if resp.Code != http.StatusOK {
			t.Fatalf("the list without continuation: status=%d body=%s", resp.Code, resp.Body.String())
		}
		page := decodeV2IssueListPage(t, resp)
		if page.Total == nil || *page.Total != len(page.Items) || len(page.Items) < 2 || hasNextLink(resp) {
			t.Fatalf("the list without continuation answers %d items of total %v, want a whole list of at least two in one page", len(page.Items), page.Total)
		}
		return pageKeys(page)
	}
	whole := readWhole(t, projectPath, url.Values{})
	var named []string
	for place := 0; place < len(whole); place += 10 {
		named = append(named, whole[place])
	}

	for _, row := range []struct {
		name, path string
		query      url.Values
	}{
		{"the plain list on the project route", projectPath, url.Values{}},
		{"the plain list across every project", "/api/v2/issues", url.Values{}},
		{"a key= set", "/api/v2/issues", url.Values{"key": named}},
		{"route_status=live on the project route", projectPath, url.Values{"route_status": {model.RouteLive}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			list := readWhole(t, row.path, row.query)
			count := len(list)
			continued := func(limit int) string {
				query := maps.Clone(row.query)
				query.Set("limit", strconv.Itoa(limit))
				query.Set("continuation", "true")
				return row.path + "?" + query.Encode()
			}

			before := continuationTablesDigest(t, database)
			exact := send(t, continued(count))
			if exact.Code != http.StatusOK {
				t.Fatalf("the first page at limit=%d: status=%d body=%s", count, exact.Code, exact.Body.String())
			}
			if page := decodeV2IssueListPage(t, exact); page.Total == nil || *page.Total != count || !slices.Equal(pageKeys(page), list) {
				t.Errorf("the first page at limit=%d answers %v of total %v, want the whole list %v", count, pageKeys(page), page.Total, list)
			}
			requireNoNextLink(t, fmt.Sprintf("the first page at limit=%d", count), exact)
			if after := continuationTablesDigest(t, database); after != before {
				t.Errorf("the first page at limit=%d changes the continuation tables from %s to %s, want them as they were", count, before, after)
			}

			var continuations int
			if err := database.Pool.QueryRow(ctx, `select count(*) from issue_continuations`).Scan(&continuations); err != nil {
				t.Fatalf("count the continuations: %v", err)
			}
			short := send(t, continued(count-1))
			if short.Code != http.StatusOK {
				t.Fatalf("the first page at limit=%d: status=%d body=%s", count-1, short.Code, short.Body.String())
			}
			if page := decodeV2IssueListPage(t, short); page.Total == nil || *page.Total != count || !slices.Equal(pageKeys(page), list[:count-1]) {
				t.Errorf("the first page at limit=%d answers %v of total %v, want all but the last of %v", count-1, pageKeys(page), page.Total, list)
			}
			next, token := nextTargetOf(t, short)
			if token.Place != uint32(count-1) {
				t.Errorf("the first page at limit=%d links place %d, want %d", count-1, token.Place, count-1)
			}
			if stored := readStoredContinuation(t, database, token.ID); stored.total != count || !slices.Equal(stored.keptKeys(), list) {
				t.Errorf("the first page at limit=%d keeps total %d and keys %v, want %d and the whole list %v", count-1, stored.total, stored.keptKeys(), count, list)
			}
			var after int
			if err := database.Pool.QueryRow(ctx, `select count(*) from issue_continuations`).Scan(&after); err != nil {
				t.Fatalf("count the continuations: %v", err)
			}
			if after != continuations+1 {
				t.Errorf("the first page at limit=%d leaves %d continuations of %d before it, want one more", count-1, after, continuations)
			}

			last := send(t, next)
			if last.Code != http.StatusOK {
				t.Fatalf("the page its link names: status=%d body=%s", last.Code, last.Body.String())
			}
			if page := decodeV2IssueListPage(t, last); page.Offset != count-1 || page.Total == nil || *page.Total != count || !slices.Equal(pageKeys(page), list[count-1:]) {
				t.Errorf("the page its link names answers %v at offset %d of total %v, want %v at offset %d of %d",
					pageKeys(page), page.Offset, page.Total, list[count-1:], count-1, count)
			}
			requireNoNextLink(t, "the page its link names", last)
		})
	}
}

// TestALaterPageWhoseKeyRowIsGoneAnswersThatItsListExpired reads continuations of
// issuelistseed.Scale(300)'s 300 issues on GET /api/v2/projects/PS/issues, each kept in two key
// rows of 250 keys and 50, and deletes one key row of a live continuation once its later page has
// answered 200: the one row a page at place 100 with limit=100 reads, and the first, then the
// second, of the two rows a page at place 200 with limit=100 reads. The same later page then answers
// 410 PAGE_TOKEN_EXPIRED with the message of a list that expired (readKeptKeys' errKeptKeysGone),
// no member of the list and no rel="next".
//
// Base verdict: fails at the base commit (continuation=true is refused 400 QUERY_KEY_UNKNOWN).
func TestALaterPageWhoseKeyRowIsGoneAnswersThatItsListExpired(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.Scale(300))
	if err != nil {
		t.Fatalf("seed Scale(300): %v", err)
	}
	send := signedInAs(handler, issuelistseed.Login(1))
	path := "/api/v2/projects/" + corpus.LargestProject + "/issues"
	for _, row := range []struct {
		name         string
		first, later int
		gone         int
	}{
		{"the one key row the later page reads", 100, 100, 0},
		{"the first of the two key rows the later page reads", 200, 100, 0},
		{"the second of the two key rows the later page reads", 200, 100, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			first := send(t, fmt.Sprintf("%s?limit=%d&continuation=true", path, row.first))
			if first.Code != http.StatusOK {
				t.Fatalf("the first page: status=%d body=%s", first.Code, first.Body.String())
			}
			target, token := nextTargetOf(t, first)
			later := targetWith(t, target, "limit", strconv.Itoa(row.later))
			if resp := send(t, later); resp.Code != http.StatusOK {
				t.Fatalf("the later page before the delete: status=%d body=%s", resp.Code, resp.Body.String())
			}
			tag, err := database.Pool.Exec(t.Context(), `delete from issue_continuation_keys where continuation_id = $1::uuid and chunk = $2`, token.ID.String(), row.gone)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("delete key row %d of continuation %s: %v (%d rows)", row.gone, token.ID, err, tag.RowsAffected())
			}
			label := fmt.Sprintf("the later page once key row %d is gone", row.gone)
			resp := send(t, later)
			requireListRefusal(t, label, resp, http.StatusGone, apicode.PageTokenExpired)
			if message := decodeBody[errorBody](t, resp).Error; message != pageTokenExpiredMessage {
				t.Errorf("%s: answers the message %q, want %q", label, message, pageTokenExpiredMessage)
			}
		})
	}
}

// TestALaterPageWhoseKeptIssueIsGoneAnswersThatItsListLostIt reads a continuation of
// issuelistseed.Scale(120)'s 120 issues on GET /api/v2/projects/PS/issues at limit=20 and, once its
// second page has answered 200, deletes one issue of that page, the first of them no issue hangs
// under, with its events and its pins. The same page then answers 410 PAGE_TOKEN_EXPIRED with the
// message of a list that keeps an issue the caller may no longer read (the short read by key that
// inKeptOrder answers), no member of the list and no rel="next".
//
// Base verdict: fails at the base commit (continuation=true is refused 400 QUERY_KEY_UNKNOWN).
func TestALaterPageWhoseKeptIssueIsGoneAnswersThatItsListLostIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	send := signedInAs(handler, issuelistseed.Login(1))
	first := send(t, "/api/v2/projects/"+corpus.LargestProject+"/issues?limit=20&continuation=true")
	if first.Code != http.StatusOK {
		t.Fatalf("the first page: status=%d body=%s", first.Code, first.Body.String())
	}
	second, _ := nextTargetOf(t, first)
	before := send(t, second)
	if before.Code != http.StatusOK {
		t.Fatalf("the second page before the delete: status=%d body=%s", before.Code, before.Body.String())
	}
	keys := pageKeys(decodeV2IssueListPage(t, before))
	// An issue's parent_key does not cascade, so the deleted issue is one no issue hangs under.
	var gone string
	if err := database.Pool.QueryRow(ctx, `
		select i.key from issues i
		where i.key = any($1::text[]) and not exists (select 1 from issues c where c.parent_key = i.key)
		order by array_position($1::text[], i.key) limit 1`, keys).Scan(&gone); err != nil {
		t.Fatalf("choose an issue of the second page %v that no issue hangs under: %v", keys, err)
	}
	// Neither an issue's events nor its pins cascade from its delete.
	if err := pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`delete from events where issue_key = $1`,
			`delete from user_issue_state where issue_key = $1`,
		} {
			if _, err := tx.Exec(ctx, statement, gone); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		tag, err := tx.Exec(ctx, `delete from issues where key = $1`, gone)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("deleted %d issues", tag.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatalf("delete the kept issue %s: %v", gone, err)
	}

	label := "the second page once its issue " + gone + " is gone"
	resp := send(t, second)
	requireListRefusal(t, label, resp, http.StatusGone, apicode.PageTokenExpired)
	if message := decodeBody[errorBody](t, resp).Error; message != pageTokenLostMessage {
		t.Errorf("%s: answers the message %q, want %q", label, message, pageTokenLostMessage)
	}
}
