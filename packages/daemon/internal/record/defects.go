package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type DefectKind string

const (
	DefectKindCheck        DefectKind = "check"
	DefectKindProduction   DefectKind = "production"
	DefectKindDefect       DefectKind = "defect"
	DefectKindRequest      DefectKind = "request"
	DefectKindUnmergedHead DefectKind = "unmerged_head"
)

const RequesterPerson claim.Role = "person"

const (
	DefectClosedByPerson      = "closed_by_person"
	DefectClosedOutOfWorkflow = "closed_out_of_workflow"
)

type Defect struct {
	ID             int64
	Issue          string
	Generation     uint64
	Kind           DefectKind
	Text           string
	Role           claim.Role
	Head           string
	UnmergedTask   string
	Check          string
	Result         string
	Person         string
	ReportedAt     time.Time
	CarriedBy      uint64
	CarriedTask    string
	MergedAt       *time.Time
	WithdrawnAt    *time.Time
	WithdrawReason string
	HeadProvedAt   *time.Time
}

func (d Defect) Open() bool { return d.WithdrawnAt == nil && d.MergedAt == nil }

type CheckRead struct {
	Issue      string
	Generation uint64
	ReadAt     time.Time
	Failure    string
	Answer     json.RawMessage
	RecordedAt time.Time
}

const defectColumns = `id, issue, generation, kind, text, role, head, check_block, result_id, person, reported_at, coalesce(carried_by, 0),
	carried_task, merged_at, withdrawn_at, withdraw_reason, unmerged_task, unmerged_head_proved_at`

const openDefect = `withdrawn_at is null and merged_at is null`

const liveUnmergedHead = `kind = 'unmerged_head' and withdrawn_at is null and unmerged_head_proved_at is null`

const pendingUnmergedHeadProof = liveUnmergedHead + ` and merged_at is not null`

func (s *Postgres) PutDefect(ctx context.Context, tx pgx.Tx, defect Defect) (int64, error) {
	switch {
	case defect.Issue == "":
		return 0, errors.New("record a defect: it names the issue it is of")
	case strings.TrimSpace(defect.Text) == "":
		return 0, fmt.Errorf("record a defect of %s: it says what is wrong", defect.Issue)
	case defect.ReportedAt.IsZero():
		return 0, fmt.Errorf("record a defect of %s: it says when it was reported", defect.Issue)
	case defect.Generation > maxInt64 || defect.CarriedBy > maxInt64:
		return 0, fmt.Errorf("record a defect of %s: generation %d or %d does not fit a bigint", defect.Issue, defect.Generation, defect.CarriedBy)
	case defect.Person != "" && (defect.Kind != DefectKindRequest || defect.Role != RequesterPerson):
		return 0, fmt.Errorf("record a %s defect of %s: only a request of a person names the person who asked", defect.Kind, defect.Issue)
	case defect.CarriedTask != "" && (defect.Kind != DefectKindDefect || defect.CarriedBy == 0):
		return 0, fmt.Errorf("record a %s defect of %s: only a reported defect a change carries names the task that carries it", defect.Kind, defect.Issue)
	}
	var id int64
	if err := tx.QueryRow(ctx, `insert into defects (issue, generation, kind, text, role, head, check_block, result_id, person, reported_at, carried_by,
		carried_task, unmerged_task)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, nullif($11::bigint, 0), $12, $13)
		on conflict (issue, head) where `+liveUnmergedHead+`
		do update set carried_by = case when defects.merged_at is null then defects.carried_by end, merged_at = null
		returning id`,
		defect.Issue, int64(defect.Generation), string(defect.Kind), defect.Text, string(defect.Role), defect.Head, defect.Check,
		defect.Result, defect.Person, defect.ReportedAt, int64(defect.CarriedBy), defect.CarriedTask, defect.UnmergedTask).Scan(&id); err != nil {
		return 0, fmt.Errorf("record a %s defect of %s: %w", defect.Kind, defect.Issue, err)
	}
	return id, nil
}

// RecordCheckRepairUndelivered adds the delivery failure to the defect while it still needs repair.
func (s *Postgres) RecordCheckRepairUndelivered(ctx context.Context, tx pgx.Tx, issue string, id int64, reason string) error {
	tag, err := tx.Exec(ctx, `update defects set text = text || E'\n\n' || $3
		where issue = $1 and id = $2 and kind = 'check'`, issue, id, reason)
	if err != nil {
		return fmt.Errorf("record why the repair question for defect %d of %s went undelivered: %w", id, issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("no check defect %d belongs to %s", id, issue)
	}
	return nil
}

func queryDefects(ctx context.Context, tx pgx.Tx, describe, query string, args ...any) ([]Defect, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	defects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Defect, error) { return scanDefect(row) })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	if defects == nil {
		return []Defect{}, nil
	}
	return defects, nil
}

func (s *Postgres) OpenDefects(ctx context.Context, tx pgx.Tx, issue string) ([]Defect, error) {
	return queryDefects(ctx, tx, fmt.Sprintf("read the open defects of %s", issue),
		"select "+defectColumns+" from defects where issue = $1 and "+openDefect+" order by id", issue)
}

// LiveDefects reads the issue's open defects and its live unmerged_head reasons, which the merge of
// the change that carried them leaves live: every defect a withdrawal can name.
func (s *Postgres) LiveDefects(ctx context.Context, tx pgx.Tx, issue string) ([]Defect, error) {
	return queryDefects(ctx, tx, fmt.Sprintf("read the live defects of %s", issue),
		"select "+defectColumns+" from defects where issue = $1 and (("+openDefect+") or "+liveUnmergedHead+") order by id", issue)
}

func (s *Postgres) CarriedUnmergedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]UnmergedHead, error) {
	if generation > maxInt64 {
		return nil, fmt.Errorf("read carried task heads of %s: generation %d does not fit a bigint", issue, generation)
	}
	rows, err := tx.Query(ctx, `select head, unmerged_task from defects
		where issue = $1 and carried_by <= $2 and `+pendingUnmergedHeadProof+` and head <> ''
		order by head`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read carried task heads of %s: %w", issue, err)
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (UnmergedHead, error) {
		var head UnmergedHead
		err := row.Scan(&head.Head, &head.Task)
		return head, err
	})
	if err != nil {
		return nil, fmt.Errorf("read carried task heads of %s: %w", issue, err)
	}
	return heads, nil
}

func (s *Postgres) ProveCarriedUnmergedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64, heads []string, at time.Time) error {
	if len(heads) == 0 {
		return nil
	}
	if generation > maxInt64 {
		return fmt.Errorf("record containment of %s's carried heads: generation %d does not fit a bigint", issue, generation)
	}
	if _, err := tx.Exec(ctx, `update defects set unmerged_head_proved_at = $4
		where issue = $1 and carried_by <= $2 and head = any($3) and `+pendingUnmergedHeadProof,
		issue, int64(generation), heads, at); err != nil {
		return fmt.Errorf("record containment of %s's carried heads: %w", issue, err)
	}
	return nil
}

func (s *Postgres) Defects(ctx context.Context, tx pgx.Tx, issue string) ([]Defect, error) {
	return queryDefects(ctx, tx, fmt.Sprintf("read the defects of %s", issue),
		"select "+defectColumns+" from defects where issue = $1 order by id", issue)
}

func (s *Postgres) Defect(ctx context.Context, tx pgx.Tx, issue string, id int64) (*Defect, error) {
	defect, err := scanDefect(tx.QueryRow(ctx, "select "+defectColumns+" from defects where issue = $1 and id = $2", issue, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read defect %d of %s: %w", id, issue, err)
	}
	return &defect, nil
}

func (s *Postgres) ClearWaitShown(ctx context.Context, tx pgx.Tx, issue string, shown StoredWait) error {
	if len(shown.Withdrawn) == 0 && shown.Ended == nil {
		return nil
	}
	var encoded []byte
	if err := tx.QueryRow(ctx, "select close_wait from issues where key = $1 for update", issue).Scan(&encoded); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("read the stored wait of %s: %w", issue, err)
	}
	if len(encoded) == 0 {
		return nil
	}
	var wait StoredWait
	if err := json.Unmarshal(encoded, &wait); err != nil {
		return fmt.Errorf("read the stored wait of %s: %w", issue, err)
	}
	held := len(wait.Withdrawn)
	wait.Withdrawn = slices.DeleteFunc(wait.Withdrawn, func(withdrawn WaitWithdrawal) bool {
		return slices.ContainsFunc(shown.Withdrawn, func(said WaitWithdrawal) bool { return said.ID == withdrawn.ID && said.At.Equal(withdrawn.At) })
	})
	changed := len(wait.Withdrawn) != held
	if said, ended := shown.Ended, wait.Ended; said != nil && ended != nil &&
		ended.Generation == said.Generation && ended.PullRequest == said.PullRequest && ended.At.Equal(said.At) {
		wait.Ended = nil
		changed = true
	}
	if !changed {
		return nil
	}
	cleared, err := json.Marshal(wait)
	if err != nil {
		return fmt.Errorf("write the stored wait of %s: %w", issue, err)
	}
	if _, err := changeIssue(ctx, tx, issue, "close_wait = $2", "true", cleared); err != nil {
		return fmt.Errorf("write the stored wait of %s: %w", issue, err)
	}
	return nil
}

// WithdrawDefect ends an open reported defect or request, or a live unmerged_head reason, with the
// owning architect's reason. The workflow decides which unmerged_head reason may end.
func (s *Postgres) WithdrawDefect(ctx context.Context, tx pgx.Tx, issue string, id int64, reason string, at time.Time) (bool, error) {
	if strings.TrimSpace(reason) == "" {
		return false, fmt.Errorf("withdraw defect %d of %s: a withdrawal says why", id, issue)
	}
	tag, err := tx.Exec(ctx, `update defects set withdrawn_at = $4, withdraw_reason = $3
		where issue = $1 and id = $2 and ((kind in ('`+string(DefectKindDefect)+`', '`+string(DefectKindRequest)+`') and `+openDefect+`)
			or (`+liveUnmergedHead+`))`,
		issue, id, reason, at)
	if err != nil {
		return false, fmt.Errorf("withdraw defect %d of %s: %w", id, issue, err)
	}
	return tag.RowsAffected() == 1, nil
}

// RetractCheckResultDefect withdraws the check defect with the same result identity. An empty head withdraws it at any commit: Dispatch
// gives the withdrawal without its commit to a reader who may not see the issue that recorded the result.
func (s *Postgres) RetractCheckResultDefect(ctx context.Context, tx pgx.Tx, issue, check, result, head string, at time.Time) error {
	if issue == "" || check == "" || result == "" || at.IsZero() {
		return fmt.Errorf("the check result retraction requires its issue, check, receipt and time")
	}
	tag, err := tx.Exec(ctx, `update defects set withdrawn_at = $5, withdraw_reason = 'Dispatch retracted result ' || $3
		where issue = $1 and check_block = $2 and result_id = $3 and $4 in ('', head) and kind = 'check' and `+openDefect,
		issue, check, result, head, at)
	if err != nil {
		return fmt.Errorf("withdraw check %s result %s of %s: %w", check, result, issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) CarryDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, ids []int64) error {
	if generation == 0 || generation > maxInt64 {
		return fmt.Errorf("carry the defects %v of %s: generation %d is no generation of a change", ids, issue, generation)
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update defects set carried_by = $2, carried_task = $3
		where issue = $1 and id = any($4) and `+openDefect, issue, int64(generation), task, ids); err != nil {
		return fmt.Errorf("carry the defects %v of %s by generation %d for task %q: %w", ids, issue, generation, task, err)
	}
	return nil
}

func (s *Postgres) CarryNextChangeDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, ids []int64) ([]Defect, error) {
	if generation == 0 || generation > maxInt64 {
		return nil, fmt.Errorf("carry the next change's defects of %s: generation %d does not fit a bigint", issue, generation)
	}
	return queryDefects(ctx, tx, fmt.Sprintf("carry the next change's defects of %s", issue), `with carried as (
		update defects set carried_by = $2, carried_task = '', merged_at = null
		where issue = $1 and ((id = any($3) and `+openDefect+`) or `+liveUnmergedHead+`)
		returning *
	) select `+defectColumns+` from carried order by id`, issue, int64(generation), ids)
}

func (s *Postgres) MergeDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, at time.Time) error {
	if generation > maxInt64 {
		return fmt.Errorf("mark the defects of %s merged: generation %d does not fit a bigint", issue, generation)
	}
	if _, err := tx.Exec(ctx, `update defects set merged_at = $3
		where issue = $1 and carried_by = $2 and `+openDefect, issue, int64(generation), at); err != nil {
		return fmt.Errorf("mark the defects generation %d of %s carried merged: %w", generation, issue, err)
	}
	return nil
}

func (s *Postgres) CloseDefectsAtClose(ctx context.Context, tx pgx.Tx, issue, person, reason string, at time.Time) ([]int64, []Defect, error) {
	rows, err := tx.Query(ctx, `update defects set withdrawn_at = $3, withdraw_reason = $4
		where issue = $1 and ((`+openDefect+`) or ($2 <> '' and `+pendingUnmergedHeadProof+`))
		and (kind <> $5 or role <> $6 or ($2 <> '' and person in ('', $2)))
		returning id`,
		issue, person, at, reason, string(DefectKindRequest), string(RequesterPerson))
	if err != nil {
		return nil, nil, fmt.Errorf("mark the open defects of %s closed %s: %w", issue, reason, err)
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, nil, fmt.Errorf("mark the open defects of %s closed %s: %w", issue, reason, err)
	}
	slices.Sort(ended)
	left, err := s.OpenDefects(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	return ended, left, nil
}

func scanDefect(row scanner) (Defect, error) {
	var defect Defect
	var generation, carriedBy int64
	var kind, role string
	if err := row.Scan(&defect.ID, &defect.Issue, &generation, &kind, &defect.Text, &role, &defect.Head, &defect.Check, &defect.Result,
		&defect.Person, &defect.ReportedAt, &carriedBy, &defect.CarriedTask, &defect.MergedAt, &defect.WithdrawnAt, &defect.WithdrawReason, &defect.UnmergedTask,
		&defect.HeadProvedAt); err != nil {
		return Defect{}, err
	}
	if generation < 0 || carriedBy < 0 {
		return Defect{}, fmt.Errorf("defect %d of %s has a negative generation", defect.ID, defect.Issue)
	}
	defect.Generation, defect.CarriedBy = uint64(generation), uint64(carriedBy)
	defect.Kind, defect.Role = DefectKind(kind), claim.Role(role)
	defect.ReportedAt = defect.ReportedAt.UTC()
	inUTC(defect.MergedAt)
	inUTC(defect.WithdrawnAt)
	inUTC(defect.HeadProvedAt)
	return defect, nil
}

func (s *Postgres) PutCheckRead(ctx context.Context, tx pgx.Tx, read CheckRead) (bool, error) {
	switch {
	case read.Issue == "":
		return false, errors.New("store a read of the checks: it names the issue it read")
	case read.ReadAt.IsZero() || read.RecordedAt.IsZero():
		return false, fmt.Errorf("store a read of the checks of %s: it says when it began and when it was stored", read.Issue)
	case (read.Failure == "") == (len(read.Answer) == 0):
		return false, fmt.Errorf("store a read of the checks of %s: a read holds Dispatch's answer or says why it failed, and not both", read.Issue)
	case read.Generation > maxInt64:
		return false, fmt.Errorf("store a read of the checks of %s: generation %d does not fit a bigint", read.Issue, read.Generation)
	}
	var answer any
	if len(read.Answer) > 0 {
		answer = []byte(read.Answer)
	}
	tag, err := tx.Exec(ctx, `insert into close_reads (issue, generation, read_at, failure, answer, recorded_at)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (issue) do update set generation = excluded.generation, read_at = excluded.read_at, failure = excluded.failure,
			answer = excluded.answer, recorded_at = excluded.recorded_at
		where close_reads.read_at <= excluded.read_at`,
		read.Issue, int64(read.Generation), read.ReadAt, read.Failure, answer, read.RecordedAt)
	if err != nil {
		return false, fmt.Errorf("store a read of the checks of %s: %w", read.Issue, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) NewestCheckRead(ctx context.Context, tx pgx.Tx, issue string) (*CheckRead, error) {
	read := CheckRead{Issue: issue}
	var generation int64
	var answer []byte
	err := tx.QueryRow(ctx, `select generation, read_at, failure, answer, recorded_at from close_reads where issue = $1`, issue).
		Scan(&generation, &read.ReadAt, &read.Failure, &answer, &read.RecordedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest read of the checks of %s: %w", issue, err)
	}
	if generation < 0 {
		return nil, fmt.Errorf("the read of the checks of %s has negative generation %d", issue, generation)
	}
	read.Generation = uint64(generation)
	read.ReadAt, read.RecordedAt = read.ReadAt.UTC(), read.RecordedAt.UTC()
	if len(answer) > 0 {
		read.Answer = json.RawMessage(answer)
	}
	return &read, nil
}
