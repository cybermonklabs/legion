package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

func mergerCompletionSource(issue string, token claim.Token, commit string) string {
	return storetext.Text(fmt.Sprintf("merger-completed:%s:%s:%s", issue, token, commit))
}

func mergerCompletionEvent(generation uint64, entry int64) string {
	return fmt.Sprintf("%d:%d", generation, entry)
}

func MarkMergerCompletion(ctx context.Context, records Store, tx pgx.Tx, issue string, token claim.Token, commit string, generation uint64, entry int64) error {
	if _, err := records.MarkProcessed(ctx, tx, mergerCompletionSource(issue, token, commit), mergerCompletionEvent(generation, entry)); err != nil {
		return fmt.Errorf("keep the receipt of the merger's completion of generation %d of %s: %w", generation, issue, err)
	}
	return nil
}

func ReadMergerCompletion(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, commit string) (generation uint64, entry int64, err error) {
	err = tx.QueryRow(ctx, `select split_part(event_id, ':', 1)::bigint as generation, split_part(event_id, ':', 2)::bigint as entry
		from processed_events where source = $1
		order by generation desc, entry desc
		limit 1`, mergerCompletionSource(issue, token, commit)).Scan(&generation, &entry)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read the receipt of the merger's completion of %s: %w", issue, err)
	}
	return generation, entry, nil
}
