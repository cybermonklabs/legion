package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	keptSiteRunRow         = "runRow"
	keptSiteTogether       = "runTogether"
	keptSiteRaceCatchUp    = "raceRow's catch-up"
	keptSiteRaceOpRow      = "the race op's row"
	keptSiteHandOverStarts = "the hand-over's start rows"
	keptSiteLeftovers      = "quiesce's leftovers"
)

type keptLaneAudit struct {
	run   *keptRun
	sites *keptAuditedSites
	read  map[int64]string
}

func (a *keptLaneAudit) before(site string, row record.OutboxRow) {
	if a == nil {
		return
	}
	r := a.run
	r.t.Helper()
	now := time.Now().UTC()
	var rule string
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		due, err := r.records.DueRows(r.ctx, tx, "LEGION", row.Issue, []record.OutboxKind{row.Kind}, now)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(due, func(listed record.OutboxRow) bool { return listed.ID == row.ID }) {
			return nil
		}
		rule, err = keptBrokenRule(r.ctx, tx, row, now)
		return err
	}); err != nil {
		r.fatalf("read whether a lane could claim outbox row %d, which %s is about to run: %v", row.ID, site, err)
	}
	a.read[row.ID] = rule
}

func (a *keptLaneAudit) ran(site string, row record.OutboxRow) {
	if a == nil {
		return
	}
	r := a.run
	r.t.Helper()
	a.sites.note(site)
	rule, read := a.read[row.ID]
	delete(a.read, row.ID)
	switch {
	case !read:
		r.fatalf("step %d: %s ran outbox row %d (%s) with no read of the claim rule before its lease", r.step, site, row.ID,
			keptAuditedRow(row))
	case rule != "":
		r.fatalf("step %d: %s ran outbox row %d (%s), which no lane would claim then: %s", r.step, site, row.ID,
			keptAuditedRow(row), rule)
	}
}

func keptBrokenRule(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) (string, error) {
	var leased bool
	if err := tx.QueryRow(ctx, "select coalesce(lease_until > $2, false) from outbox where id = $1", row.ID, now).
		Scan(&leased); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if leased {
		return "a crash's lease is live", nil
	}
	if record.LaneOf(row.Kind) == record.LaneLifecycle {
		running, err := keptRunningLifecycleRow(ctx, tx, row, now)
		if err != nil {
			return "", err
		}
		if running != 0 {
			return fmt.Sprintf("the issue's lifecycle lane runs row %d", running), nil
		}
	}
	if payload, err := record.DecodeOutboxPayload(row); err == nil {
		if request, ok := payload.(record.SuperviseRequest); ok && request.Op == "start" {
			var branch int64
			err := tx.QueryRow(ctx, "select id from outbox where issue = $1 and kind = $2 and id < $3 order by id limit 1",
				row.Issue, string(record.OutboxKindIssueBranch), row.ID).Scan(&branch)
			if err == nil {
				return fmt.Sprintf("an older issue_branch row of its issue, row %d", branch), nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return "", err
			}
		}
	}
	return "another rule of outboxClaimable", nil
}

func keptRunningLifecycleRow(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) (int64, error) {
	rows, err := tx.Query(ctx, "select id, kind from outbox where issue = $1 and id <> $2 and lease_until > $3 order by id",
		row.Issue, row.ID, now)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			return 0, err
		}
		if record.LaneOf(record.OutboxKind(kind)) == record.LaneLifecycle {
			return id, nil
		}
	}
	return 0, rows.Err()
}

func keptAuditedRow(row record.OutboxRow) string {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return fmt.Sprintf("%s of %s", row.Kind, row.Issue)
	}
	return fmt.Sprintf("%s %s of %s", row.Kind, keptRowWhat(payload), row.Issue)
}

type keptAuditedSites struct {
	mu  sync.Mutex
	ran map[string]int
}

func (s *keptAuditedSites) note(site string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ran[site]++
}
