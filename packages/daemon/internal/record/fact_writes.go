package record

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// issueWritesKey is the context key of the issues one transaction's writes touched.
type issueWritesKey struct{}

// issueWrites is each issue one transaction's writes touched, in the order of the first write of
// each, each issue whose row of the copy of Dispatch's issues they changed, in the same order, and
// whether a write matched a row of a record admission reads (RecordsWritten).
type issueWrites struct {
	// written is each issue a write touched (IssuesWritten).
	written keySet
	// mirrored is each issue whose row of the copy a write changed (IssuesMirrored).
	mirrored keySet
	// records is whether a write matched a row of a record admission reads that IssuesWritten
	// does not name (RecordsWritten).
	records bool
	// issueRecords is, for each issue whose record a write named (noteIssueRecords), the count of
	// namings, issueRecordNamings, at its last naming. IssueRecordsSince reads them.
	issueRecords       map[string]int
	issueRecordNamings int
}

// keySet is a set of issue keys in the order of the first add of each. The zero keySet is empty.
type keySet struct {
	keys []string
	seen map[string]bool
}

// add keeps key in s once, at the place of its first add.
func (s *keySet) add(key string) {
	if s.seen[key] {
		return
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	s.seen[key] = true
	s.keys = append(s.keys, key)
}

// WithIssueWrites answers ctx in which the store keeps each issue a write touches — its record
// (PutIssue), its pull request (PutPullRequest) or its hand-over fence (PutHandover,
// DeleteHandover, DeleteHandoverAt), the inputs of the end of a step's run the store writes —
// which IssuesWritten answers, each issue whose row of the copy of Dispatch's issues a write
// changes (PutDispatchIssue), which IssuesMirrored answers, each issue whose record a write names
// (noteIssueRecords), which IssueRecordsSince answers, and whether a write changed any record of
// the project, which RecordsWritten answers. A ctx that keeps them already is answered as it is,
// so the writes of one transaction are kept once whoever asks for them.
func WithIssueWrites(ctx context.Context) context.Context {
	if _, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		return ctx
	}
	return context.WithValue(ctx, issueWritesKey{}, &issueWrites{issueRecords: map[string]int{}})
}

// WithFreshIssueWrites isolates tentative writes from the surrounding fact.
// Discarding this context discards its in-memory marks, as a SQL savepoint
// discards its rows. The caller owns whether any of those rows may commit.
func WithFreshIssueWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, issueWritesKey{}, &issueWrites{issueRecords: map[string]int{}})
}

// IssuesWritten is the key of each issue a write in ctx touched, in the order of the first write of
// each: nothing for a ctx that keeps no writes (WithIssueWrites).
func IssuesWritten(ctx context.Context) []string {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return nil
	}
	return slices.Clone(writes.written.keys)
}

// IssuesMirrored is the key of each issue whose row of the copy of Dispatch's issues a write in ctx
// changed (PutDispatchIssue), in the order of the first such write of each: nothing for a ctx that
// keeps no writes (WithIssueWrites). The copy is a record admission reads, so such a write keeps
// the mark RecordsWritten reads as well; it names no issue among IssuesWritten, since the copy is
// no input of the end of a step's run. The pass rule reads both lists to find the recorded runs
// whose wait the fact ended (admit's Admission.Apply, Store.WaitsEndedBy).
func IssuesMirrored(ctx context.Context) []string {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return nil
	}
	return slices.Clone(writes.mirrored.keys)
}

// IssueRecordMark is a moment of one transaction's writes of issues' records (IssueRecordsMark),
// after which IssueRecordsSince answers the issues those writes named. The zero mark is the mark of
// a ctx that keeps no writes.
type IssueRecordMark struct {
	writes  *issueWrites
	namings int
}

// IssueRecordsMark is the moment of ctx's writes of issues' records now (IssueRecordsSince): the
// zero mark for a ctx that keeps no writes (WithIssueWrites).
func IssueRecordsMark(ctx context.Context) IssueRecordMark {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok {
		return IssueRecordMark{}
	}
	return IssueRecordMark{writes: writes, namings: writes.issueRecordNamings}
}

// IssueRecordsSince is the key of each issue whose record a write in ctx after mark may have
// changed, in key order, and whether ctx keeps the writes mark was taken of. An issue's record, as
// the store reads it (issueColumns), is its row of issues, its hold's row of issue_holds and the
// rows of its plan (issue_plans, plan_tasks, plan_steps), and each writer of those rows names the
// issues whose rows it wrote (noteIssueRecords, noteIssueRecordRows), so a read of the issues
// IssueRecordsSince names, by key, reads every record the writes after mark changed (admit's
// refreshIssues). It answers false for the zero mark, for a ctx that keeps no writes, and for a
// ctx that keeps writes other than the ones mark was taken of.
func IssueRecordsSince(ctx context.Context, mark IssueRecordMark) ([]string, bool) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok || mark.writes != writes {
		return nil, false
	}
	var keys []string
	for key, naming := range writes.issueRecords {
		if naming > mark.namings {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys, true
}

// RecordsWritten says whether a write in ctx matched a row of a record of the project that
// admission reads, which is what a fact runs the admission pass for (admit's Admission.Apply).
// That record is an issue's own rows — its issues row in any column, its phase rows, its slot,
// its pull request, its hand-over fence, and what a clear of its generation empties — the copy of
// what Dispatch says of an issue and of its claim, a root's asks, a design gate, a plan's
// rows, and the delivery rank state. Every writer of those rows keeps the mark when its
// statement matches a row (noteRowsWritten). A statement that matches no row, one a row's own
// fence refuses among them, keeps nothing. A statement that matches a row and sets a value the
// row already holds keeps the mark all the same, which costs a pass and decides nothing new. The
// writers of an issue's repository columns that run outside any fact (the one-time backfill and
// rename passes) keep nothing either. Only the writes of an issue's record, pull request and
// hand-over fence name the issue among IssuesWritten, which the end of a step's run reads.
// The pass reads other rows that change outside this set — the starts a project owes in the
// outbox, the claims the supervisor writes, the tree lifecycles — and their writers keep no mark:
// the tick's pass, which runs whatever it wrote, reads them. False for a ctx that keeps no writes
// (WithIssueWrites).
func RecordsWritten(ctx context.Context) bool {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	return ok && (len(writes.written.keys) > 0 || writes.records)
}

// noteRecordWrite keeps that a write in ctx matched a row of a record admission reads
// (RecordsWritten). A ctx that keeps no writes keeps nothing.
func noteRecordWrite(ctx context.Context) {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		writes.records = true
	}
}

// noteRowsWritten is noteRecordWrite for a statement that matched rows (PostgreSQL's count of the
// rows a statement touched, a row set to the value it held among them), and nothing for one that
// matched none.
func noteRowsWritten(ctx context.Context, tag pgconn.CommandTag) {
	if tag.RowsAffected() > 0 {
		noteRecordWrite(ctx)
	}
}

// noteIssueWrite keeps key among the issues the writes of ctx touched, once per key, in the order
// of the transaction's first write of each. A ctx that keeps no writes keeps nothing.
func noteIssueWrite(ctx context.Context, key string) {
	if writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites); ok {
		writes.written.add(key)
	}
}

// noteMirrorWrite keeps key among the issues whose row of the copy of Dispatch's issues the writes
// of ctx changed (IssuesMirrored), once per key, in the order of the first such write, for a
// statement that matched a row (tag), and nothing for one that matched none. A ctx that keeps no
// writes keeps nothing.
func noteMirrorWrite(ctx context.Context, tag pgconn.CommandTag, key string) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok || tag.RowsAffected() == 0 {
		return
	}
	writes.mirrored.add(key)
}

// noteIssueRecords keeps each of keys among the issues whose record the writes of ctx may have
// changed (IssueRecordsSince), at one more naming. A ctx that keeps no writes keeps nothing.
func noteIssueRecords(ctx context.Context, keys ...string) {
	writes, ok := ctx.Value(issueWritesKey{}).(*issueWrites)
	if !ok || len(keys) == 0 {
		return
	}
	writes.issueRecordNamings++
	for _, key := range keys {
		writes.issueRecords[key] = writes.issueRecordNamings
	}
}

// noteIssueRecordRows is noteIssueRecords for a statement that matched rows (tag), and nothing for
// one that matched none.
func noteIssueRecordRows(ctx context.Context, tag pgconn.CommandTag, keys ...string) {
	if tag.RowsAffected() > 0 {
		noteIssueRecords(ctx, keys...)
	}
}

// noteIssueRecordWrite keeps that a write of the records of keys matched a row admission reads
// (noteRecordWrite) and names each of keys (noteIssueRecords). With no keys it keeps nothing.
func noteIssueRecordWrite(ctx context.Context, keys ...string) {
	if len(keys) == 0 {
		return
	}
	noteRecordWrite(ctx)
	noteIssueRecords(ctx, keys...)
}

// noteIssueRecordRowsWritten is noteIssueRecordWrite for a statement that matched rows (tag), and
// nothing for one that matched none.
func noteIssueRecordRowsWritten(ctx context.Context, tag pgconn.CommandTag, keys ...string) {
	if tag.RowsAffected() > 0 {
		noteIssueRecordWrite(ctx, keys...)
	}
}

// IssueStepRun is one place of an issue the store holds a row of starts for: the place, the
// latest start's count, agent, moment and run, the generation that start's kept write names, and
// that write (Kept), the record's identity, which the end of a run no step of its walk holds
// writes again (workflow's endOffWalk). Each writer of a row keeps the write with the count in its
// own transaction (RaiseStepStarts, OpenUncountedStep), so a committed row names one; the 0 that a
// row with none reads as is the read's default alone. NoticeEndedAt is the moment the last
// owner-step of the run ended, told or not (MarkOwnerStepEnded), zero where none has: the owner's
// silence runs from the latest of its last step, the run's start and that moment
// (workflow.OwnerSilentSince).
type IssueStepRun struct {
	Issue string
	Place StepPlace
	StepStart
	Generation    uint64
	Kept          StepRecord
	NoticeEndedAt time.Time
}

// StepRuns is every row of starts of each of issues, by issue and place, in one read of the
// table's key: what the end of a step's run reads of the runs of the issues one fact touched
// (workflow's settleRuns). No issues read nothing.
func (s *Postgres) StepRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]IssueStepRun, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select issue, task, kind, place, starts, agent, started_at, run,
		coalesce((record->>'generation')::bigint, 0), record, owner_notice_ended_at from step_starts where issue = any($1) order by issue, kind, place`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the runs of %v: %w", issues, err)
	}
	defer rows.Close()
	var runs []IssueStepRun
	for rows.Next() {
		var run IssueStepRun
		var at, ended *time.Time
		var kept []byte
		if err := rows.Scan(&run.Issue, &run.Place.Task, &run.Place.Kind, &run.Place.Place, &run.Starts, &run.Agent, &at, &run.Run, &run.Generation, &kept, &ended); err != nil {
			return nil, fmt.Errorf("read the runs of %v: %w", issues, err)
		}
		if at != nil {
			run.StartedAt = at.UTC()
		}
		if ended != nil {
			run.NoticeEndedAt = ended.UTC()
		}
		if kept != nil {
			if err := json.Unmarshal(kept, &run.Kept); err != nil {
				return nil, fmt.Errorf("read the kept start of %s %s/%s/%d: %w", run.Issue, run.Place.Task, run.Place.Kind, run.Place.Place, err)
			}
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the runs of %v: %w", issues, err)
	}
	return runs, nil
}
