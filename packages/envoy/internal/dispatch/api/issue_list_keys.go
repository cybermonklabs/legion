package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Unsorted callers keep their existing envelope. A sorted terminal page sends
// an explicit null, so a reader can distinguish it from an older server.
type issueListContinuation struct {
	NextCursor *string `json:"next_cursor"`
}

func (s *server) issueOrderFilled(ctx context.Context) bool {
	if _, historical := asof.CutFrom(ctx); historical {
		return false
	}
	if s.issueOrderReady.Load() {
		return true
	}
	// Only the completion bit is system work. An unavailable receipt leaves
	// this read on the inherited-values walk, with the caller's own grants.
	done, err := s.deps.System.IssueOrderFillDone(ctx)
	if err != nil || !done {
		return false
	}
	s.issueOrderReady.Store(true)
	return true
}

// Use the same viewer-bound predicates for the full count and the keyset window.
// Hydrate only those keys through the canonical V2 reader, in the same snapshot.
func (s *server) answerOrderedIssues(w http.ResponseWriter, r *http.Request, f issueFiltersV2, args []any, login string, sorted, steps bool, roster *routeRoster, set v2IssueFilterSet, anchor string, keySet []string, ref *string) {
	var err error
	keys := issuelist.Keys{
		Group: f.Group, Descending: f.Sort.Descending, BoardFilters: f.BoardFilters,
		Ancestor: anchor, Assignee: strings.TrimSpace(f.Assignee),
		WithoutLabel: f.WithoutLabel, Cursor: f.Cursor,
	}
	if sorted {
		keys.Sort = f.Sort.Field
	}
	if err := keys.Validate(strings.TrimSpace(f.Parent), f.Offset); err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	if !sorted {
		keys.Sort = issuelist.SortStatus
	}
	bind := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}

	terms := []string{issueAdvancesFilterTermsV2}
	filters := issuePlainFiltersV2(false)
	path := `null::text[]`
	baseRows := "issues i"
	if set.Ancestor {
		start, _ := issueFilteredStartTerms(v2IssueFilterSet{Ancestor: true}, bind(anchor), "", "$19")
		terms = append(terms, start)
		baseRows = `ancestor_walk d cross join lateral
			(select * from issues where key=d.key limit 1) i`
		filters += ` and d.depth > 0`
		path = "d.path"
	}
	keyArgument := len(args)
	if set.Key {
		filters += ` and i.key=any(` + bind(nil) + `::text[])`
	}
	if keys.Assignee != "" {
		assignee := login
		if keys.Assignee != "me" {
			assignee, err = s.allowedLogin(r.Context(), keys.Assignee)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		} else if login == "" {
			writeError(w, r, apicode.InvalidQuery, "assignee must name a login or me")
			return
		}
		filters += ` and i.assignee=` + bind(assignee)
	}
	if len(keys.WithoutLabel) != 0 {
		labels, err := normalizeLabels(keys.WithoutLabel, labelFilterLimit)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		for i, label := range labels {
			labels[i] = labelKey(label)
		}
		from, to := labelFoldMap(labels)
		filters += ` and not exists (select from unnest(i.labels) label where translate(label, ` +
			bind(from) + `::text, ` + bind(to) + `::text) = any(` + bind(labels) + `::text[]))`
	}
	if f.Pinned {
		filters += ` and exists (select from user_issue_state pinned where pinned.issue_key=i.key and pinned.pinned and pinned.login=` + bind(login) + `)`
	}
	if f.RouteStatus != "" {
		if roster == nil && f.RouteStatus != "unknown" {
			known, ok := s.boardClaimRoster(w, r)
			if !ok {
				return
			}
			roster = &known
		}
		listed, argument, ok := s.routeStatusRoster(w, r, f.RouteStatus, roster)
		if !ok {
			return
		}
		roster = listed
		bind(argument)
		filters += ` and ` + routeStatusPredicate(len(args))
	}

	from := baseRows
	order := keys.Order(issueStatusCase, walkedOrderPriority)
	if (keys.Sort == issuelist.SortPriority || keys.Group == "priority") && s.issueOrderFilled(r.Context()) {
		// Priority resolves through all ancestors. Issue visibility and the
		// source key still come from the V2 reader, never the ordering index.
		from = "issue_resolved ordering join issues i on i.key=ordering.issue_key"
		if set.Ancestor {
			from = baseRows + ` cross join lateral
				(select * from issue_resolved where issue_key=i.key limit 1) ordering`
		}
		order = keys.Order(issueStatusCase, "coalesce(ordering.priority, 4)").OnProjection()
	}
	countParams := len(args)
	seek := ""
	if keys.Cursor != nil {
		predicate, err := order.After(*keys.Cursor, bind)
		if err != nil {
			writeError(w, r, apicode.InvalidQuery, err.Error())
			return
		}
		seek = " and " + predicate
	}
	orderBy, fields, final, position := order.SQL()
	// Only one extra key is read to distinguish a full terminal page. Count the
	// entire filtered relation, not the cursor suffix or the hydrated rows.
	var total int
	var items []issueListItemV2
	var continuation *issueListContinuation
	if sorted {
		continuation = &issueListContinuation{}
	}
	err = withIssueListSnapshot(r, s.inPlainReadSnapshot, func(ctx context.Context, tx pgx.Tx, snapshot model.Viewer) error {
		if set.Key {
			named, err := issueListKeysOn(ctx, tx, keySet, ref)
			if err != nil {
				return err
			}
			if len(named) == 0 {
				continuation = nil
				return nil
			}
			args[keyArgument] = named
		}
		viewer := access.VisibilityArgument(snapshot)
		args[issueListViewerIndex] = viewer
		set.HidesRows = !access.SeesEveryRow(snapshot)
		terms = append(terms, issuePriorityFilterTermsV2Of(set))
		if f.Roots && access.SeesEveryRow(snapshot) {
			// With no hidden projects a visible root is precisely a physical root.
			args[22] = false
			filters += ` and i.parent_key is null`
		}
		base := `with recursive ` + strings.Join(terms, ", ")
		count := base + ` select count(*) from ` + baseRows + ` ` + filters
		query := base + `, selected as materialized (
			select i.key, ` + fields + `, ` + path + ` as lineage from ` + from + ` ` + filters + seek + `
			order by ` + orderBy + ` limit ` + bind(f.Limit+1) + ` offset ` + bind(f.Offset) + `
		) select key, lineage, ` + position + ` from selected order by ` + final
		if err := tx.QueryRow(ctx, count, args[:countParams]...).Scan(&total); err != nil {
			return err
		}
		if total == 0 || f.Offset >= total {
			return nil
		}
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		pageKeys := make([]string, 0, f.Limit)
		paths := make([][]string, 0, f.Limit)
		var last []byte
		for rows.Next() {
			if len(pageKeys) == f.Limit {
				if sorted {
					next := issuelist.Encode(last)
					continuation.NextCursor = &next
				}
				break
			}
			var key string
			var path []string
			if err := rows.Scan(&key, &path, &last); err != nil {
				return err
			}
			pageKeys = append(pageKeys, key)
			paths = append(paths, path)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(pageKeys) == 0 {
			return nil
		}
		summaries, err := readPageSummaries(ctx, tx, viewer, f.Moved, pageKeys, v2OrderRank)
		if err != nil {
			return err
		}
		byKey := make(map[string]int, len(summaries))
		for i := range summaries {
			byKey[summaries[i].Key] = i
		}
		items = make([]issueListItemV2, len(pageKeys))
		for i, key := range pageKeys {
			at, ok := byKey[key]
			if !ok {
				return errors.New("a selected issue was not visible to the page reader")
			}
			items[i] = summaries[at]
			if set.Ancestor {
				items[i].AncestorPath = &paths[i]
			}
		}
		return addListedIssueSteps(ctx, tx, items, steps)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items, ok := s.enrichIssueListV2(w, r, items, roster)
	if !ok {
		return
	}
	page := newIssueListPageV2(items, total, f.pageQuery)
	page.issueListContinuation = continuation
	s.writeIssueListPageV2(w, r, page)
}

const walkedOrderPriority = `coalesce(i.priority, (select priority from dispatch_issue_inherited_values(array[i.key], ` + asof.CutArgument + `)), 4)`
