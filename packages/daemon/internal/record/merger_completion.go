package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// mergerCompletionSource is the processed-event source the receipt of a merger's completion of
// issue, sent by claim token at commit, is kept under (MarkMergerCompletion), and read back by
// (ReadMergerCompletion). The completion is the source, and each event under it is one generation
// and entry it was taken at (mergerCompletionEvent), so a read of one completion looks up the
// table's primary key, whose first column is the source, and reads no other completion's rows.
// An issue key and a claim token hold no colon (claim's issueKey and AgentToken), so the commit,
// last, is read whole whatever it holds. The source is the text as the store keeps it
// (storetext.Text): the workflow writes it from a fact intake.ApplyFact gave through the same
// rule, and the completion route reads it from the commit as the request carried it.
func mergerCompletionSource(issue string, token claim.Token, commit string) string {
	return storetext.Text(fmt.Sprintf("merger-completed:%s:%s:%s", issue, token, commit))
}

// mergerCompletionEvent is the event of a receipt: the generation the completion was of, then the
// entry of the merger's row it was recorded on.
func mergerCompletionEvent(generation uint64, entry int64) string {
	return fmt.Sprintf("%d:%d", generation, entry)
}

// MarkMergerCompletion keeps the receipt of the merger's completion of issue that the workflow
// takes in verifying while the record owes it (the workflow core's mergerCompleted): the completion claim
// token sent at commit, of generation, recorded on the merger's row at entry. It is marked through
// records (Store.MarkProcessed) in the completion's own transaction, as the workflow's other marks
// of its own are, so it commits with the completion and rolls back with it. Nothing else writes
// the source, and nothing deletes a row of it: Postgres.ForgetProcessed removes only the event id
// its own fact's transaction marked (intake.ApplyFact), and no fact is applied under this source.
// So the receipt outlasts what the record otherwise says of the completion: the claim's drop of
// the task it was taken from (supervise's dropPhaseLeft), and the clear of its generation when the
// next change starts (Store.ClearChangeGeneration), which empties the merger row's handoff and
// step. The completion route reads it back (ReadMergerCompletion) to answer the same completion
// sent again from a claim that serves no run. A receipt already kept for the same generation and
// entry stands as it is.
func MarkMergerCompletion(ctx context.Context, records Store, tx pgx.Tx, issue string, token claim.Token, commit string, generation uint64, entry int64) error {
	if _, err := records.MarkProcessed(ctx, tx, mergerCompletionSource(issue, token, commit), mergerCompletionEvent(generation, entry)); err != nil {
		return fmt.Errorf("keep the receipt of the merger's completion of generation %d of %s: %w", generation, issue, err)
	}
	return nil
}

// ReadMergerCompletion is the newest receipt of the merger's completion of issue that token sent
// at commit (MarkMergerCompletion): the generation it was of and the entry of the merger's row it
// was recorded on, the highest generation first and then the highest entry. Generation 0 is no
// receipt. commit is compared as the store keeps it (mergerCompletionSource). The read is of that
// one completion's rows alone, whatever count of generations the issue has run.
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
