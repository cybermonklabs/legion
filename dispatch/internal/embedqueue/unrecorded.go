package embedqueue

import (
	"context"
	"iter"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type unrecordedFailure struct {
	attempts     int
	pendingSince time.Time
	permanent    bool
}

func (f unrecordedFailure) isOf(row pendingRow) bool {
	return f.attempts == row.attempts && f.pendingSince.Equal(row.pendingSince)
}

type unrecordedFailures struct {
	mu   sync.Mutex
	kept map[pendingKey]unrecordedFailure
}

func newUnrecordedFailures() *unrecordedFailures {
	return &unrecordedFailures{kept: map[pendingKey]unrecordedFailure{}}
}

func (u *unrecordedFailures) keep(rows []pendingRow, permanent bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		u.kept[row.key()] = unrecordedFailure{row.attempts, row.pendingSince, permanent}
	}
}

func (u *unrecordedFailures) forget(written iter.Seq[pendingKey]) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for key := range written {
		delete(u.kept, key)
	}
}

const goneFailures = `select v.kind, v.id, v.content_hash
	from unnest($1::text[], $2::text[], $3::text[]) v(kind, id, content_hash)
	where not exists (select from embedding_queue q
		where (q.kind, q.id, q.content_hash) = (v.kind, v.id, v.content_hash) and not q.dead)`

func (u *unrecordedFailures) forgetGone(ctx context.Context, db store.Queryer) error {
	u.mu.Lock()
	rows := make([]pendingRow, 0, len(u.kept))
	for key := range u.kept {
		rows = append(rows, pendingRow{kind: key.kind, id: key.id, contentHash: key.hash})
	}
	u.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	kinds, ids, hashes := itemKeys(rows)
	answer, err := db.Query(ctx, goneFailures, kinds, ids, hashes)
	if err != nil {
		return err
	}
	gone, err := pgx.CollectRows(answer, func(row pgx.CollectableRow) (key pendingKey, err error) {
		err = row.Scan(&key.kind, &key.id, &key.hash)
		return key, err
	})
	if err == nil {
		u.forget(slices.Values(gone))
	}
	return err
}

func (u *unrecordedFailures) split(rows []pendingRow) (permanent, transient, rest []pendingRow) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, row := range rows {
		switch failure, kept := u.kept[row.key()]; {
		case !kept || !failure.isOf(row):
			delete(u.kept, row.key())
			rest = append(rest, row)
		case failure.permanent:
			permanent = append(permanent, row)
		default:
			transient = append(transient, row)
		}
	}
	return permanent, transient, rest
}

func recordKeptFailures(ctx context.Context, deps Deps, rows []pendingRow) (rest []pendingRow) {
	permanent, transient, rest := deps.unrecorded.split(rows)
	if len(permanent) != 0 {
		retryRows(ctx, deps, permanent, true)
	}
	if len(transient) != 0 {
		retryRows(ctx, deps, transient, false)
	}
	return rest
}
