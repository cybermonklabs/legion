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

	"github.com/sjawhar/envoy/fold"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// DefectKind is what a reason of a next change is: a check of the issue's Verification document
// that Dispatch computes as a fail, a production check's fail, a defect of the change a role
// reported, a request for new work on an issue whose work merged, or a task's passed head that no
// merged head holds.
type DefectKind string

const (
	// DefectKindCheck records a failing check. A counted pass or an approved removal answers it.
	DefectKindCheck DefectKind = "check"
	// DefectKindProduction is a production check's fail. The production check of the newest merge
	// answers it.
	DefectKindProduction DefectKind = "production"
	// DefectKindDefect is a defect of the change a role reported (report_defect). It holds the
	// close until a merged change carries it or a withdrawal ends it.
	DefectKindDefect DefectKind = "defect"
	// DefectKindRequest is a request for new work on an issue whose work merged. Its Role says who
	// asked (RequesterPerson, claim.RoleController or claim.RoleArchitect). It holds the close until
	// a merged change carries it, or until the asker's word ends it.
	DefectKindRequest DefectKind = "request"
	// DefectKindUnmergedHead records a task's passed head that no merged head contains.
	// A carrying merge must still prove it contains Head.
	DefectKindUnmergedHead DefectKind = "unmerged_head"
)

// RequesterPerson is who asked for a request a person made: a Dispatch user's event, an operator's
// `legion issue status`, the daemon's todo of a person's approval, and a request that names no
// actor. A request of the controller names claim.RoleController, and one of an architect
// claim.RoleArchitect.
const RequesterPerson claim.Role = "person"

// DefectClosedByPerson is the withdrawal reason of each defect a person's done ended when it
// closed its issue (CloseDefectsByPerson): the person's word ended it, and no change carried it.
const DefectClosedByPerson = "closed_by_person"

// Defect is one reason of a next change of an issue, a row of defects. Generation is the
// generation of the issue it was recorded in. Role is the role that reported a defect, and empty
// for a reason the daemon read. Head is the head of the pull request the role saw the defect at,
// for a reported defect. Check is the block id of the check it is about: always for a check's
// reason, and where the role named one for a reported defect. Result is the id of the deciding
// result of a check's reason. Person is the person who asked for a request of a person
// (DefectKindRequest, RequesterPerson): the canonical Dispatch login of the person whose event
// asked, and empty where the door named no person, the operator's grant among them.
// CarriedBy is the generation of the change that carries it, 0 for none yet. CarriedTask is the plan
// task whose return carries it (workflow's carryReturn), "" for every other carry and for none: only
// a reported defect (DefectKindDefect) a change carries names one. MergedAt is when the carrying
// change merged, WithdrawnAt when a withdrawal ended it, with its reason.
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
}

// Open says whether the defect still holds: no withdrawal ended it and no merged change carried
// it.
func (d Defect) Open() bool { return d.WithdrawnAt == nil && d.MergedAt == nil }

// CheckRead is one read of Dispatch's states of an issue's checks, as the close read stores it:
// the issue generation captured before its first Dispatch call, the moment that call began
// (ReadAt), and what Dispatch answered, kept as the read's fact carried it (Answer: the results,
// the issue's children and the Verification document's approval). A read that failed has no
// answer and says why (Failure). RecordedAt is when the read was stored.
type CheckRead struct {
	Issue      string
	Generation uint64
	ReadAt     time.Time
	Failure    string
	Answer     json.RawMessage
	RecordedAt time.Time
}

const defectColumns = `id, issue, generation, kind, text, role, head, check_block, result_id, person, reported_at, coalesce(carried_by, 0),
	carried_task, merged_at, withdrawn_at, withdraw_reason, unmerged_task`

// openDefect selects a defect that still holds: no withdrawal ended it and no merged change
// carried it.
const openDefect = `withdrawn_at is null and merged_at is null`

// liveUnmergedHead selects a head that still needs proof, whether or not its change has merged.
const liveUnmergedHead = `kind = 'unmerged_head' and withdrawn_at is null and unmerged_head_proved_at is null`

// pendingUnmergedHeadProof selects a carried head whose merge receipt is not yet proof of containment.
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
		defect.Result, fold.Login(defect.Person), defect.ReportedAt, int64(defect.CarriedBy), defect.CarriedTask, defect.UnmergedTask).Scan(&id); err != nil {
		return 0, fmt.Errorf("record a %s defect of %s: %w", defect.Kind, defect.Issue, err)
	}
	pg.TouchIssue(ctx, defect.Issue)
	return id, nil
}

// queryDefects is every defect query answers, in its order, an empty read as []Defect{}; describe
// names the read in an error.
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

func (s *Postgres) OpenCarriedPersonRequest(ctx context.Context, tx pgx.Tx, key string, generation uint64, requestID int64) (*Defect, error) {
	request, err := scanDefect(tx.QueryRow(ctx, "select "+defectColumns+` from defects
		where issue = $1 and carried_by = $2 and kind = $3 and role = $4
		and `+openDefect+` order by (id = $5) desc, id limit 1`, key, generation, string(DefectKindRequest), string(RequesterPerson), requestID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the open request of a person carried by %s's change %d: %w", key, generation, err)
	}
	return &request, nil
}

// CarriedUnmergedHeads lists distinct commits whose reasons a change carried by generation or
// earlier and marked merged, but that no counted read has proved and no person has closed over.
// A later generation's merges need not descend from a proved commit: its branch starts at the
// base, and a squash merge leaves no commit of the branch on the base.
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

// ProveCarriedUnmergedHeads retires only the pending heads that a counted read of generation
// found in a merge. The caller supplies the positive answers, not the absence of a negative one.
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

func (s *Postgres) OpenPersonRequests(ctx context.Context, tx pgx.Tx, keys []string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `select distinct issue from defects where issue = any($1) and kind = $2 and role = $3 and `+openDefect,
		keys, string(DefectKindRequest), string(RequesterPerson))
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues hold an open request of a person: %w", len(keys), err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues hold an open request of a person: %w", len(keys), err)
	}
	open := make(map[string]bool, len(issues))
	for _, issue := range issues {
		open[issue] = true
	}
	return open, nil
}

// Defects is every reason of a next change the issue holds, of any kind and whatever its state,
// oldest first: the one read of a check's whole history, which the judge of the close asks before
// it records a check's fail as a reason, so a fail whose deciding result an earlier change already
// carried is recorded no second time.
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
	tag, err := tx.Exec(ctx, "update issues set close_wait = $2 where key = $1", issue, cleared)
	if err != nil {
		return fmt.Errorf("write the stored wait of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) WithdrawDefect(ctx context.Context, tx pgx.Tx, issue string, id int64, reason string, at time.Time) (bool, error) {
	if strings.TrimSpace(reason) == "" {
		return false, fmt.Errorf("withdraw defect %d of %s: a withdrawal says why", id, issue)
	}
	tag, err := tx.Exec(ctx, `update defects set withdrawn_at = $4, withdraw_reason = $3
		where issue = $1 and id = $2 and kind in ('`+string(DefectKindDefect)+`', '`+string(DefectKindRequest)+`') and `+openDefect,
		issue, id, reason, at)
	if err != nil {
		return false, fmt.Errorf("withdraw defect %d of %s: %w", id, issue, err)
	}
	if tag.RowsAffected() != 0 {
		pg.TouchIssue(ctx, issue)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) CarryDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, ids []int64) error {
	if generation == 0 || generation > maxInt64 {
		return fmt.Errorf("carry the defects %v of %s: generation %d is no generation of a change", ids, issue, generation)
	}
	if len(ids) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `update defects set carried_by = $2, carried_task = $3
		where issue = $1 and id = any($4) and `+openDefect, issue, int64(generation), task, ids)
	if err != nil {
		return fmt.Errorf("carry the defects %v of %s by generation %d for task %q: %w", ids, issue, generation, task, err)
	}
	if tag.RowsAffected() != 0 {
		pg.TouchIssue(ctx, issue)
	}
	return nil
}

// CarryNextChangeDefects returns the reasons the next generation takes: the selected open
// defects and every unproved head, even if its previous carrying change has already merged.
func (s *Postgres) CarryNextChangeDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, ids []int64) ([]Defect, error) {
	if generation == 0 || generation > maxInt64 {
		return nil, fmt.Errorf("carry the next change's defects of %s: generation %d does not fit a bigint", issue, generation)
	}
	carried, err := queryDefects(ctx, tx, fmt.Sprintf("carry the next change's defects of %s", issue), `with carried as (
		update defects set carried_by = $2, carried_task = '', merged_at = null
		where issue = $1 and ((id = any($3) and `+openDefect+`) or `+liveUnmergedHead+`)
		returning *
	) select `+defectColumns+` from carried order by id`, issue, int64(generation), ids)
	if err == nil && len(carried) != 0 {
		pg.TouchIssue(ctx, issue)
	}
	return carried, err
}

func (s *Postgres) MergeDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, at time.Time) error {
	if generation > maxInt64 {
		return fmt.Errorf("mark the defects of %s merged: generation %d does not fit a bigint", issue, generation)
	}
	tag, err := tx.Exec(ctx, `update defects set merged_at = $3
		where issue = $1 and carried_by = $2 and `+openDefect, issue, int64(generation), at)
	if err != nil {
		return fmt.Errorf("mark the defects generation %d of %s carried merged: %w", generation, issue, err)
	}
	if tag.RowsAffected() != 0 {
		pg.TouchIssue(ctx, issue)
	}
	return nil
}

func (s *Postgres) CloseDefectsByPerson(ctx context.Context, tx pgx.Tx, issue, person string, at time.Time) ([]int64, []Defect, error) {
	person = fold.Login(person)
	requests, err := personRequestsToClose(ctx, tx, issue, person)
	if err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `update defects set withdrawn_at = $3, withdraw_reason = $4
		where issue = $1 and ((`+openDefect+`) or ($2 <> '' and `+pendingUnmergedHeadProof+`))
		and (kind <> $5 or role <> $6 or id = any($7::bigint[]))
		returning id`,
		issue, person, at, DefectClosedByPerson, string(DefectKindRequest), string(RequesterPerson), requests)
	if err != nil {
		return nil, nil, fmt.Errorf("mark the open defects of %s closed by a person: %w", issue, err)
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, nil, fmt.Errorf("mark the open defects of %s closed by a person: %w", issue, err)
	}
	if len(ended) != 0 {
		pg.TouchIssue(ctx, issue)
	}
	slices.Sort(ended)
	left, err := s.OpenDefects(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	return ended, left, nil
}

// Older request rows may keep an unnormalized login. Compare their names with the same fold
// used by the close guard instead of depending on the database's case or whitespace rules.
func personRequestsToClose(ctx context.Context, tx pgx.Tx, issue, person string) ([]int64, error) {
	if person == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select id, person from defects
		where issue = $1 and kind = $2 and role = $3 and `+openDefect+` order by id for update`,
		issue, string(DefectKindRequest), string(RequesterPerson))
	if err != nil {
		return nil, fmt.Errorf("read the open person requests of %s for close: %w", issue, err)
	}
	var matched []int64
	var id int64
	var asker string
	if _, err := pgx.ForEachRow(rows, []any{&id, &asker}, func() error {
		login := fold.Login(asker)
		if login == "" || login == person {
			matched = append(matched, id)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the open person requests of %s for close: %w", issue, err)
	}
	return matched, nil
}

func scanDefect(row scanner) (Defect, error) {
	var defect Defect
	var generation, carriedBy int64
	var kind, role string
	if err := row.Scan(&defect.ID, &defect.Issue, &generation, &kind, &defect.Text, &role, &defect.Head, &defect.Check, &defect.Result,
		&defect.Person, &defect.ReportedAt, &carriedBy, &defect.CarriedTask, &defect.MergedAt, &defect.WithdrawnAt, &defect.WithdrawReason, &defect.UnmergedTask); err != nil {
		return Defect{}, err
	}
	if generation < 0 || carriedBy < 0 {
		return Defect{}, fmt.Errorf("defect %d of %s has a negative generation", defect.ID, defect.Issue)
	}
	defect.Generation, defect.CarriedBy = uint64(generation), uint64(carriedBy)
	defect.Kind, defect.Role = DefectKind(kind), claim.Role(role)
	defect.Person = fold.Login(defect.Person)
	defect.ReportedAt = defect.ReportedAt.UTC()
	inUTC(defect.MergedAt)
	inUTC(defect.WithdrawnAt)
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
