package daemon

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (r *stepRecordsRig) plannerTheReleaseBeforeStarted() *stepClaimant {
	r.t.Helper()
	planner := r.worker(claim.RolePlanner)
	planner.take()
	var started string
	r.waitSteps("the start of planning", func(got stepRecordsRead) error {
		if started = got.find("step", 1, 1).ID; started == "" {
			return errors.New("no record of planning")
		}
		return nil
	})
	r.d.stop()
	entry := roleEntryRun(r.t, r.st.Pool(), r.key, claim.RolePlanner)
	if entry.Entry.Entry == 0 || entry.StartedAt.IsZero() {
		r.t.Fatalf("the planner of %s stands on no run whose start raised its entry at a moment, %+v, want the run its start raised", r.key, entry)
	}
	given, givenGeneration := int64(0), uint64(0)
	if entry.Entry.Given != "" {
		given, givenGeneration = entry.Entry.Entry, entry.Ref.Generation()
	}
	r.exec(`update phases set entry = $2, entry_task = $3, entry_given_task = $4, entry_given_entry = $5, entry_given_generation = $6,
		entry_from = nullif($7, ''), entry_moved_back = $8, entry_raised_at = $9 where issue = $1 and role = 'planner'`,
		r.key, entry.Entry.Entry, entry.Entry.Task, entry.Entry.Given, given, int64(givenGeneration), string(entry.Entry.From),
		entry.Entry.MovedBack, entry.StartedAt)
	r.exec(`delete from step_starts where issue = $1`, r.key)
	r.exec(`delete from outbox where issue = $1 and kind = $2`, r.key, string(record.OutboxKindStepRecord))
	r.deleteNode(started)
	r.reboot()
	return planner
}

func (r *stepRecordsRig) issueStartRows() []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select row_to_json(s)::text from step_starts s where issue = $1
		order by generation, task, kind, place, starts`, r.key)
	if err != nil {
		r.t.Fatalf("read the rows of step_starts of %s: %v", r.key, err)
	}
	starts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the rows of step_starts of %s: %v", r.key, err)
	}
	return starts
}
