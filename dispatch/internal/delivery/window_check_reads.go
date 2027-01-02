package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/cievents"
	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
)

func (r *WindowReconcile) readChecks(ctx context.Context, repo windowRepo, number int, head string, cost *windowPassCost) (bool, error) {
	event := true
	if r.legacyCI != nil {
		var err error
		event, err = cievents.Serving(ctx, r.pool)
		if err != nil {
			return false, err
		}
	}
	held, err := r.windowChecksVersion(ctx, repo, number, head, event)
	if err != nil {
		return false, err
	}
	if !event {
		var state cistore.State
		var known bool
		askGitHubPage(ctx, r.clock, func(asked context.Context) ([]byte, int, http.Header, error) {
			state, known, err = r.legacyCI.Head(asked, repo.owner, repo.name, strconv.Itoa(number), head)
			return nil, 0, nil, err
		})
		if err == nil && known {
			_, err = recordLegacyWindowObservation(withWindowReadAt(ctx, r.clock.Now()), r.pool, repo.full, number, head, cistore.SummaryOf(state), func(tx pgx.Tx) error {
				return clearChecksReasons(ctx, tx, repo, number, true)
			})
			return err == nil, err
		}
		answered := err == nil
		cause := "no CI record of the head"
		if err != nil {
			cause = fmt.Sprintf("the read of its head's CI record failed: %v", err)
		}
		cost.checksUnread++
		cost.leftUnread(repo.full, number, cause, mergewindow.UnreadChecks)
		err = r.keepChecksFailure(ctx, repo, number, head, held, windowStoredCause(cause))
		return answered && err == nil, err
	}
	record, view, err := readWindowRecord(ctx, r.pool, r.ci, repo.full, head, r.verdictAppID)
	if err == nil && record.Known {
		_, err = recordWindowObservation(withWindowReadAt(ctx, r.clock.Now()), r.pool, repo.full, number, head, view, func(tx pgx.Tx) error {
			return clearChecksReasons(ctx, tx, repo, number, false)
		})
		return err == nil, err
	}
	answered := err == nil
	cause := "no CI record of the head"
	if err != nil {
		cause = fmt.Sprintf("the read of its head's CI record failed: %v", err)
	}
	cost.checksUnread++
	cost.leftUnread(repo.full, number, cause, mergewindow.UnreadChecks)
	err = r.keepChecksFailure(ctx, repo, number, head, held, windowStoredCause(cause))
	return answered && err == nil, err
}

type windowChecksRow struct {
	found   bool
	version *int64
	legacy  bool
}

func (r *WindowReconcile) windowChecksVersion(ctx context.Context, repo windowRepo, number int, head string, event ...bool) (windowChecksRow, error) {
	row := windowChecksRow{legacy: len(event) != 0 && !event[0]}
	err := r.pool.QueryRow(ctx, `
		select version from `+row.table()+` where repo = $1 and number = $2 and head_sha = $3`,
		repo.full, number, head).Scan(&row.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, nil
	}
	row.found = err == nil
	return row, err
}

func (row windowChecksRow) table() string {
	if row.legacy {
		return "pull_request_window_checks"
	}
	return "pull_request_event_window_checks"
}

const windowChecksVersionLock = `select version is not distinct from $4::bigint from pull_request_event_window_checks
	where repo = $1 and number = $2 and head_sha = $3 for update`

const windowChecksCauses = `(coalesce(unread_causes, '{}'::jsonb)
	- array(select k from jsonb_object_keys(coalesce(unread_causes, '{}'::jsonb)) k where starts_with(k, $4)))
	|| case when $5::text is null then '{}'::jsonb else jsonb_build_object($3::text, $5::text) end`

const windowChecksCausesSet = `
		update pull_request_window_facts set unread_causes = ` + windowChecksCauses + `
		where repo = $1 and number = $2 and coalesce(unread_causes, '{}'::jsonb) is distinct from ` + windowChecksCauses

func (r *WindowReconcile) keepChecksFailure(ctx context.Context, repo windowRepo, number int, head string, held windowChecksRow, failure string) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if held.found {
		var unchanged bool
		statement := windowChecksVersionLock
		if held.legacy {
			statement = strings.Replace(statement, "pull_request_event_window_checks", held.table(), 1)
		}
		err := tx.QueryRow(ctx, statement, repo.full, number, head, held.version).Scan(&unchanged)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !unchanged {
			return nil
		}
		if held.legacy {
			_, err = tx.Exec(ctx, `
				update pull_request_window_checks set unread = true
				where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, head)
		} else {
			_, err = tx.Exec(ctx, `
				update pull_request_event_window_checks set unread = true
				where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, head)
		}
		if err != nil {
			return err
		}
	} else {
		if err := lockWindowFacts(ctx, tx, repo.full, number); err != nil {
			return err
		}
		var inserted bool
		if err := tx.QueryRow(ctx, `
			select exists (select from `+held.table()+` where repo = $1 and number = $2 and head_sha = $3)`,
			repo.full, number, head).Scan(&inserted); err != nil {
			return err
		}
		if inserted {
			return nil
		}
	}
	if _, err := tx.Exec(ctx, windowChecksCausesSet,
		repo.full, number, windowChecksSourceCauseKey(head, held.legacy), windowChecksSourceCauseKey("", held.legacy), failure); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func clearChecksReasons(ctx context.Context, tx pgx.Tx, repo windowRepo, number int, legacy bool) error {
	_, err := tx.Exec(ctx, windowChecksCausesSet, repo.full, number, "", windowChecksSourceCauseKey("", legacy), nil)
	return err
}
