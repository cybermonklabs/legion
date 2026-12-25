package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func walksTodaysLine(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update run_retros set retro_beside_merge = false where issue = $1 and generation = $2`, key, int64(generation))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark run %d of %s as a run of today's line: %d rows, %v; want its one row, which its start wrote", generation, key, tag.RowsAffected(), err)
	}
}

func readOnlyWalk(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) Walk {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the walk of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	issue, err := engine.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		t.Fatalf("read %s: %+v, %v", key, issue, err)
	}
	s, err := engine.mergingScope(ctx, tx, *issue)
	if err != nil {
		t.Fatalf("read the walk of %s: %v", key, err)
	}
	return s.walk
}

func assertMergerBesideTheRetro(t *testing.T, pool *pgxpool.Pool, key string, run uint64, mark int64) (merger, retro record.SuperviseRequest) {
	t.Helper()
	supervises := supervisesSince(t, pool, key, mark)
	mergers := phaseStartsOf(supervises, phase.Merging)
	if len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("starts of %s's merge since mark = %+v, want the merger's one", key, mergers)
	}
	retro = assertRetroOwed(t, pool, key, run, mark)
	for _, want := range []string{"This issue is not closed: the merger merges its pull request beside this retro.",
		"holds neither the merge nor the close", "plan_rating and plan_reason", openMergedFindingsClause} {
		if !strings.Contains(retro.Task, want) {
			t.Fatalf("the retro's task of %s = %q, want it to say %q", key, retro.Task, want)
		}
	}
	if strings.Contains(retro.Task, "This issue is closed") {
		t.Fatalf("the retro's task of %s = %q, want no word of a close: the issue is in merging", key, retro.Task)
	}
	merger = mergers[0]
	if !strings.Contains(merger.Task, "then Legion's merge, with Legion's retro beside it.") || strings.Contains(merger.Task, "retro and merge") {
		t.Fatalf("the merger's task of %s = %q, want its steps to end with the merge and the retro beside it", key, merger.Task)
	}
	if sentence := waitForTheRetro(merger.Task); sentence != "" {
		t.Fatalf("the merger's task of %s = %q, want no wait for the retro; it says %q", key, merger.Task, sentence)
	}
	return merger, retro
}

func waitForTheRetro(task string) string {
	for sentence := range strings.SplitSeq(task, ".") {
		lower := strings.ToLower(sentence)
		if !strings.Contains(lower, "retro") {
			continue
		}
		for _, waits := range []string{"wait", "until", "after the retro", "retro completed", "retro is complete", "retro has completed"} {
			if strings.Contains(lower, waits) {
				return strings.TrimSpace(sentence)
			}
		}
	}
	return ""
}

func exhaustMergerLaunch(t *testing.T, r *retroRig, key string) record.Run {
	t.Helper()
	run := roleEntryOf(t, r.pool, r.engine, key, claim.RoleMerger)
	if run.Claim == "" || run.Entry.Entry == 0 {
		t.Fatalf("premise: no merger run for %s: %+v", key, run)
	}
	var found int64
	for _, row := range issueOutboxOf(t, r.pool, key, "supervise") {
		request := decodeSupervise(t, row)
		if request.Op != "start" || request.Role != claim.RoleMerger {
			continue
		}
		if found != 0 || request.Entry != run.Entry.Entry {
			t.Fatalf("unexpected merger start: %+v; current merger run: %+v", request, run)
		}
		found = row.id
		applyInTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "delete from outbox where id = $1", row.id); err != nil {
				return err
			}
			return r.engine.OwedStartFinished(ctx, tx, record.OwedStart{Issue: key, ID: row.id, OwedEffect: request.OwedEffect})
		})
	}
	if found == 0 {
		t.Fatal("premise: no merger start to deliver")
	}
	r.engine.cfg.LaunchFailureLimit = 1
	mustTake(t, "the merger launch failure", r.apply("merger-launch-failed", intake.ClaimFailed{
		Issue: key, Role: claim.RoleMerger, Claim: run.Claim, Reason: budgetRanOut, StartRow: found,
	}))
	if notices := noticesOfKind(t, r.pool, key, "worker-restarts-stopped"); len(notices) != 1 {
		t.Fatalf("merger launch cap notices = %+v, want one", notices)
	}
	if starts := roleStartsOf(t, r.pool, key, claim.RoleMerger); len(starts) != 0 {
		t.Fatalf("merger starts at the limit = %+v, want none", starts)
	}
	return run
}
