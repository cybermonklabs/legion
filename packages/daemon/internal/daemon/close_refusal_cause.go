package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const (
	closeRefusalSource = "automatic-close-refused"
	blockersUnread     = "-"
)

func closeRule(code string) bool {
	switch code {
	case "CLOSE_CHILD_OPEN", "CLOSE_PULL_REQUEST_OPEN", "CLOSE_DELIVERY_MISSING",
		"CLOSE_CHECK_FAILED", "CLOSE_CHECK_PENDING", "CLOSE_DEFECT_OPEN", "CLOSE_ASK_OPEN":
		return true
	}
	return false
}

type closeRefusal struct {
	generation uint64
	refusal    string
	blockers   string
}

func (c closeRefusal) marker(issue string) string {
	return fmt.Sprintf("%s %d %s %s", issue, c.generation, c.refusal, c.blockers)
}

func closeRefusalKey(refusal *dispatch.Error, cause error) string {
	said := storetext.FarSideError(cause.Error())
	if refusal != nil {
		said = refusal.Code + "\n" + refusal.Message
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(said)))
}

func closeBlockersKey(state dispatch.CloseState) string {
	if state.State != "open" || len(state.Blockers) == 0 {
		return blockersUnread
	}
	parts := make([]string, 0, len(state.Blockers))
	for _, blocker := range state.Blockers {
		blocker.Keys = slices.Sorted(slices.Values(blocker.Keys))
		blocker.Checks = slices.SortedFunc(slices.Values(blocker.Checks), func(a, b dispatch.CloseCheck) int {
			return cmp.Or(strings.Compare(a.Check, b.Check), strings.Compare(a.Repository, b.Repository),
				cmp.Compare(a.PullRequest, b.PullRequest), strings.Compare(a.MergeCommit, b.MergeCommit), strings.Compare(a.ResultID, b.ResultID))
		})
		encoded, err := json.Marshal(blocker)
		if err != nil {
			return blockersUnread
		}
		parts = append(parts, string(encoded))
	}
	slices.Sort(parts)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\n"))))
}

func readCloseRefusal(ctx context.Context, tx pgx.Tx, issue string) (*closeRefusal, error) {
	var body string
	err := tx.QueryRow(ctx, `select substr(event_id, length($2::text) + 1) from processed_events
		where source = $1 and starts_with(event_id, $2::text) order by processed_at desc limit 1`,
		closeRefusalSource, issue+" ").Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	parts := strings.Fields(body)
	if len(parts) != 3 {
		return nil, fmt.Errorf("the refused close of %s is recorded as %q", issue, body)
	}
	generation, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("the refused close of %s is recorded as %q: %w", issue, body, err)
	}
	return &closeRefusal{generation: generation, refusal: parts[1], blockers: parts[2]}, nil
}

func writeCloseRefusal(ctx context.Context, tx pgx.Tx, issue string, refusal closeRefusal) error {
	marker := refusal.marker(issue)
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and starts_with(event_id, $2::text) and event_id <> $3`,
		closeRefusalSource, issue+" ", marker); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict do nothing`, closeRefusalSource, marker)
	return err
}

func automaticCloseRefusalTold(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, cause error) (func(context.Context, pgx.Tx) error, func()) {
	refusal, _ := dispatch.PermanentRefusal(cause)
	refused := closeRefusal{generation: payload.CloseGeneration, refusal: closeRefusalKey(refusal, cause), blockers: blockersUnread}
	if refusal != nil && closeRule(refusal.Code) && r.closeState != nil {
		if state, err := r.closeState(ctx, row.Issue); err != nil {
			r.log.Warn("outbox could not read what blocks the refused close; the issue's next read asks for the close again",
				"row", row.ID, "issue", row.Issue, "error", storetext.FarSideError(err.Error()))
		} else {
			refused.blockers = closeBlockersKey(state)
		}
	}
	notice := record.Notice{Kind: "close-refused", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"Dispatch did not close %s: %s. The issue stays open. The daemon does not ask for the close again while the same things block it, "+
			"and tells you only of a different cause; once what blocks the close is gone, ask for the close again.",
		row.Issue, storetext.FarSideError(cause.Error()))}
	outcome := "its architect is told"
	return func(ctx context.Context, tx pgx.Tx) error {
			asksAgain, err := r.records.CloseRequestBeside(ctx, tx, row, payload.CloseGeneration)
			if err != nil {
				return err
			}
			if asksAgain {
				outcome = "the request queued beside it asks again"
				return nil
			}
			earlier, err := readCloseRefusal(ctx, tx, row.Issue)
			if err != nil {
				return err
			}
			if err := writeCloseRefusal(ctx, tx, row.Issue, refused); err != nil {
				return err
			}
			if earlier != nil && earlier.generation == refused.generation && earlier.refusal == refused.refusal {
				outcome = "its architect was told of this cause already"
				return nil
			}
			outcome = "its architect is told"
			return r.tellRefusal(ctx, tx, row.Issue, notice)
		}, func() {
			r.log.Warn("outbox close request refused by Dispatch; "+outcome, "row", row.ID, "issue", row.Issue,
				"error", storetext.FarSideError(cause.Error()))
		}
}

type refusedCloseRead struct {
	refused *closeRefusal
	live    string
}

func (w *workflowRuntime) readRefusedClose(ctx context.Context, issue string) (refusedCloseRead, error) {
	refused, err := store.ReadOnly(ctx, w.pool, "read the refusal of a delivered issue's close", func(ctx context.Context, tx pgx.Tx) (*closeRefusal, error) {
		return readCloseRefusal(ctx, tx, issue)
	})
	read := refusedCloseRead{refused: refused, live: blockersUnread}
	if err != nil || refused == nil || refused.blockers == blockersUnread || w.closeState == nil {
		return read, err
	}
	state, err := w.closeState(ctx, issue)
	if err != nil {
		w.log.Warn("issue worker: could not read what blocks the refused close of a delivered issue; a later read asks again",
			"issue", issue, "error", storetext.FarSideError(err.Error()))
		read.live = refused.blockers
		return read, nil
	}
	read.live = closeBlockersKey(state)
	return read, nil
}

func (r refusedCloseRead) holds(ctx context.Context, tx pgx.Tx, records record.Store, issue string) (bool, error) {
	refused, err := readCloseRefusal(ctx, tx, issue)
	if err != nil || refused == nil {
		return false, err
	}
	if r.refused == nil || *refused != *r.refused {
		return true, nil
	}
	generation := uint64(1)
	stored, err := records.Issue(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	if stored != nil {
		generation = stored.Generation
	}
	return refused.generation == generation && refused.blockers != blockersUnread && refused.blockers == r.live, nil
}
