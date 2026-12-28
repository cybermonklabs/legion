package main

import (
	"context"
	"fmt"
	"regexp"
)

const searchItems = "search_items"

// searchReads matches the target of each read that takes the best rows of search_items from an
// index: where more rows score alike than it takes, the index takes those that lie first in the
// table, and each side's own writes and vacuums decide where a row lies.
var searchReads = regexp.MustCompile(`^/api/v[12]/(search|search/results|search-results)(\?|$)`)

// orderSearchItems rewrites this side's search_items in the order its items were written, which both
// sides share, and reads its statistics afresh, where a row of it was written since the last time.
// So a search takes the same items on both sides wherever its order leaves the choice to the table,
// and a head that searches or orders otherwise still answers otherwise.
func (s *sideServers) orderSearchItems(ctx context.Context) error {
	if !s.searchMoved {
		return nil
	}
	var held bool
	if err := s.pool.QueryRow(ctx, `select to_regclass('public.`+searchItems+`') is not null`).Scan(&held); err != nil {
		return fmt.Errorf("look for %s: %w", searchItems, err)
	}
	if held {
		if _, err := s.pool.Exec(ctx, `
			begin;
			set local client_min_messages = warning;
			set local max_parallel_maintenance_workers = 0;
			create index side_by_side_order on public.search_items (written_at, kind, issue_key, name, md5(text));
			cluster public.search_items using side_by_side_order;
			drop index public.side_by_side_order;
			analyze public.search_items;
			commit`); err != nil {
			return fmt.Errorf("order %s: %w", searchItems, err)
		}
	}
	s.searchMoved = false
	return nil
}
