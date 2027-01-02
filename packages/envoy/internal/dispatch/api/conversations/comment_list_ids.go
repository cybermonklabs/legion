package conversations

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
)

type listedComment struct {
	id    string
	place keyset.Place
}

func placeOfListed(row listedComment) keyset.Place { return row.place }

// listIssueComments reads which comments of issue stand behind the place of page, in the order of the list and one more than the page
// holds, and how many the issue has. Whether the caller sees the issue is judged before it.
func listIssueComments(ctx context.Context, q core.Queryer, issue string, page resource.PlacePage) (listed []listedComment, total int, err error) {
	var reads pgx.Batch
	reads.Queue(`select count(*) from comments where issue_key = $1`, issue).QueryRow(func(row pgx.Row) error { return row.Scan(&total) })
	if page.Limit > 0 {
		arguments := []any{issue, page.Fetch()}
		behind, place := page.Behind(len(arguments) + 1)
		arguments = append(arguments, place...)
		reads.Queue(`
			select listed.id::text, `+page.Order.Place()+`
			from comments listed
			where listed.issue_key = $1 and `+behind+`
			order by `+page.Order.Terms()+`
			limit $2`, arguments...).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var row listedComment
				var place []*string
				if err := rows.Scan(&row.id, &place); err != nil {
					return err
				}
				if row.place, err = page.Order.ReadPlace(place); err != nil {
					return err
				}
				listed = append(listed, row)
			}
			return rows.Err()
		})
	}
	if err := q.SendBatch(ctx, &reads).Close(); err != nil {
		return nil, 0, fmt.Errorf("list the comments of %s: %w", issue, err)
	}
	return listed, total, nil
}
