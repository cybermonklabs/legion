//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type V2IssueListTestItem struct {
	displaymodel.IssueSummary
	model.IssueEligibility
	LastEventID *int64 `json:"last_event_id"`
}

type V2IssueListTestPage struct {
	Items  []V2IssueListTestItem `json:"items"`
	Total  *int                  `json:"total"`
	Limit  int                   `json:"limit"`
	Offset int                   `json:"offset"`
	Next   *string               `json:"next"`
}

func DecodeV2IssueListPage(t testing.TB, resp *httptest.ResponseRecorder) V2IssueListTestPage {
	t.Helper()
	page := DecodeBody[V2IssueListTestPage](t, resp)
	if page.Items == nil {
		t.Fatalf("the page answers no items: %s", resp.Body.String())
	}
	RequireStatedEventIDs(t, resp, len(page.Items))
	RequireNextOfLink(t, resp, page.Next)
	return page
}

// RequireNextOfLink fails the test where an issue list's page carries a Link header with rel="next" and
// its next is another address than the header's.
func RequireNextOfLink(t testing.TB, resp *httptest.ResponseRecorder, next *string) {
	t.Helper()
	for _, link := range resp.Header().Values("Link") {
		target, named := strings.CutSuffix(link, `>; rel="next"`)
		if named && (next == nil || "<"+*next != target) {
			t.Fatalf("the page's Link is %s and its next %v: %s", link, next, resp.Body.String())
		}
	}
}

// FollowV2IssuePages reads an issue list from the address of its first page to its last page, by
// each page's next as it stands. It fails the test where a page is no whole page and names a next one,
// or where a page counts another total than want.
func FollowV2IssuePages(t testing.TB, send func(target string) *httptest.ResponseRecorder, first string, want int) []string {
	t.Helper()
	keys := []string{}
	for target, pages := first, 0; ; pages++ {
		if pages > want {
			t.Fatalf("%s: %d pages of a list of %d issues, and no last one", first, pages, want)
		}
		resp := send(target)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, resp.Code, resp.Body.String())
		}
		page := DecodeV2IssueListPage(t, resp)
		if page.Total == nil || *page.Total != want {
			t.Fatalf("GET %s: total %v, want %d: %s", target, page.Total, want, resp.Body.String())
		}
		for _, item := range page.Items {
			keys = append(keys, item.Key)
		}
		if page.Next == nil {
			return keys
		}
		if len(page.Items) != page.Limit {
			t.Fatalf("GET %s: %d items at limit %d, and a next page %s", target, len(page.Items), page.Limit, *page.Next)
		}
		target = *page.Next
	}
}

func RequireStatedEventIDs(t testing.TB, resp *httptest.ResponseRecorder, items int) {
	t.Helper()
	if stated := bytes.Count(resp.Body.Bytes(), []byte(`"last_event_id":`)); stated != items {
		t.Fatalf("the page of %d items states last_event_id %d times, want once for each: %s", items, stated, resp.Body.String())
	}
}

type StoredIssueMeta struct {
	Key         string
	Title       string
	Project     string
	Parent      *string
	Status      string
	Priority    *int16
	Rank        string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	Labels      []string
	Route       *string
	ClosedAt    *time.Time
	LastEventID *int64
	Claimed     bool
}

func LoadStoredIssues(t *testing.T, database *store.Store) map[string]StoredIssueMeta {
	t.Helper()
	ctx := t.Context()
	rows, err := database.Pool.Query(ctx, `
		select i.key, i.title, i.project_key, i.parent_key, i.status, i.priority, i.rank, i.created_at,
		       i.updated_at, i.labels, i.route, i.closed_at,
		       (select max(e.id) from events e where e.issue_key = i.key) as max_event_id,
		       i.claimed_by is not null
		from issues i
	`)
	if err != nil {
		t.Fatalf("load stored issues: %v", err)
	}
	defer rows.Close()
	out := map[string]StoredIssueMeta{}
	for rows.Next() {
		var m StoredIssueMeta
		if err := rows.Scan(&m.Key, &m.Title, &m.Project, &m.Parent, &m.Status, &m.Priority, &m.Rank,
			&m.CreatedAt, &m.UpdatedAt, &m.Labels, &m.Route, &m.ClosedAt, &m.LastEventID, &m.Claimed); err != nil {
			t.Fatalf("scan stored issue: %v", err)
		}
		out[m.Key] = m
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate stored issues: %v", err)
	}
	return out
}

func OracleReadablePriority(issues map[string]StoredIssueMeta, key string, sees func(StoredIssueMeta) bool) (*int16, *string) {
	at, ok := issues[key]
	if !ok {
		return nil, nil
	}
	if at.Priority != nil {
		return at.Priority, nil
	}
	for depth := 1; depth <= refs.IssueDepthCap && at.Parent != nil; depth++ {
		parent, ok := issues[*at.Parent]
		if !ok {
			return nil, nil
		}
		if parent.Priority != nil {
			if !sees(parent) {
				return parent.Priority, nil
			}
			return parent.Priority, &parent.Key
		}
		at = parent
	}
	return nil, nil
}

func LoadIssueAdvances(t *testing.T, database *store.Store) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select t.from_id, array_agg(t.to_id order by t.to_id collate "C")
		from (
			select distinct on (from_id, to_id) from_id, to_id, asserted from priority_tuples
			where from_kind = 'issue' and kind = 'advances' and to_kind = 'priority'
			order by from_id, to_id, seq desc
		) t
		join priority_nodes n on n.kind = 'priority' and n.id = t.to_id and n.state = 'live'
		where t.asserted
		group by t.from_id`)
	if err != nil {
		t.Fatalf("load the advances relations: %v", err)
	}
	defer rows.Close()
	stated := map[string][]string{}
	for rows.Next() {
		var key string
		var priorities []string
		if err := rows.Scan(&key, &priorities); err != nil {
			t.Fatalf("scan an advances relation: %v", err)
		}
		stated[key] = priorities
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the advances relations: %v", err)
	}
	return stated
}

func OracleReadableAdvances(issues map[string]StoredIssueMeta, stated map[string][]string, key string, sees func(StoredIssueMeta) bool) (own, inherited map[string]bool) {
	own, inherited = map[string]bool{}, map[string]bool{}
	for _, id := range stated[key] {
		own[id] = true
	}
	at := issues[key]
	for depth := 1; depth <= refs.IssueDepthCap && at.Parent != nil; depth++ {
		parent, ok := issues[*at.Parent]
		if !ok || !sees(parent) {
			break
		}
		for _, id := range stated[parent.Key] {
			inherited[id] = true
		}
		at = parent
	}
	return own, inherited
}

func OracleMatchesAdvances(filter string, ownOnly bool, own, inherited map[string]bool) bool {
	switch {
	case ownOnly:
		return own[filter] && !inherited[filter]
	case filter == "none":
		return len(own) == 0 && len(inherited) == 0
	case filter == "any":
		return len(own) > 0 || len(inherited) > 0
	}
	return own[filter] || inherited[filter]
}

func FetchAllV2IssuePages(
	t testing.TB,
	send func(target string) *httptest.ResponseRecorder,
	baseTarget string,
	pageSize int,
) ([]V2IssueListTestItem, int) {
	t.Helper()
	var all []V2IssueListTestItem
	seen := map[string]bool{}
	wantTotal := -1
	for offset := 0; ; offset += pageSize {
		target := WithQuery(baseTarget, fmt.Sprintf("limit=%d&offset=%d", pageSize, offset))
		resp := send(target)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, resp.Code, resp.Body.String())
		}
		var p V2IssueListTestPage
		if err := json.Unmarshal(resp.Body.Bytes(), &p); err != nil {
			t.Fatalf("GET %s: decode %s: %v", target, resp.Body.String(), err)
		}
		if p.Items == nil {
			t.Fatalf("GET %s: the page answers no items: %s", target, resp.Body.String())
		}
		RequireStatedEventIDs(t, resp, len(p.Items))
		if p.Total == nil {
			t.Fatalf("GET %s: total is null, want integer count: %s", target, resp.Body.String())
		}
		if wantTotal < 0 {
			wantTotal = *p.Total
		} else if *p.Total != wantTotal {
			t.Fatalf("GET %s: total changed across pages: got %d, want %d", target, *p.Total, wantTotal)
		}
		for _, item := range p.Items {
			if seen[item.Key] {
				t.Fatalf("GET %s: duplicate item %s across pages", target, item.Key)
			}
			seen[item.Key] = true
			all = append(all, item)
		}
		if len(p.Items) < pageSize {
			break
		}
	}
	if len(all) != wantTotal {
		t.Fatalf("GET %s: joined %d items across pages, total=%d", baseTarget, len(all), wantTotal)
	}
	return all, wantTotal
}

func BuiltV2IssueListTexts(served any) map[string]string {
	if method := reflect.ValueOf(served).MethodByName("V2IssueListTexts"); method.IsValid() {
		return method.Call(nil)[0].Interface().(map[string]string)
	}
	return map[string]string{}
}

// SideBySide returns a t.Run that starts each subtest beside the others, four at a time, and a
// function that waits for them all. A subtest that calls t.Parallel waits behind every parallel
// test of the binary that is ready to run, and the time of the test above it counts that wait.
func SideBySide(t *testing.T) (run func(name string, test func(*testing.T)), wait func()) {
	t.Helper()
	var running sync.WaitGroup
	slots := make(chan struct{}, 4)
	return func(name string, test func(*testing.T)) {
		slots <- struct{}{}
		running.Go(func() {
			defer func() { <-slots }()
			t.Run(name, test)
		})
	}, running.Wait
}
