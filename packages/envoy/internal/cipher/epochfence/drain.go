package epochfence

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CutAfter is how long a registered write of the airlock may go on: its registration's cut_by is
// the database's now() and CutAfter, and so is each renewal's that commits (Register, Renew).
// GitHub gives a request 10 s to answer, and a write the airlock cuts at its cut is answered
// unknown, never fenced.
const CutAfter = 10 * time.Second

// pastCut is how long after a write's cut_by a raise still waits for it: an unanswered write ends
// at cut_by + pastCut, so a raise answers within 21 s of the last registration it waits for (its
// CutAfter, this, and one poll). The airlock cuts each write by its own clock before cut_by, so
// the margin holds a pod whose clock runs behind the database's by up to pastCut.
const pastCut = 10 * time.Second

// drainPoll is how often a drain reads the writes it waits for again.
const drainPoll = 250 * time.Millisecond

// Registration is one airlock write of a grant of an epoch, as Register wrote it: the row's id,
// which the airlock renews and ends it by, and its cut_by on the database's clock.
type Registration struct {
	ID    string
	CutBy time.Time
}

// registerWrite writes one row of legion_epoch_writes: $1 the account, $2 and $3 the project and
// epoch, $4 the grant; cut_by CutAfter past the transaction's now().
const registerWrite = `insert into legion_epoch_writes (id, account, project, epoch, grant_id, cut_by)
	values (gen_random_uuid(), $1, $2, $3, $4, now() + make_interval(secs => $5))
	returning id::text, cut_by`

// Register registers one airlock write of grantID, a grant of account at e, before the airlock
// sends any byte of it upstream, in one short transaction: Check reads the account's fence row for
// e's project FOR SHARE, and a lower epoch than the row's is the *Refusal of StaleEpoch, which
// writes nothing (a higher one cannot be a live grant's: its request was checked against the
// fence when it was made, and the fence only rises); then one row of legion_epoch_writes, whose
// cut_by is CutAfter past the database's now(). A raise that commits first is read by Check, and
// one that comes after waits on the row's share lock and then waits for the write (Drain).
func Register(ctx context.Context, pool *pgxpool.Pool, grantID, account string, e Epoch) (Registration, error) {
	if account == "" {
		return Registration{}, errors.New("epochfence: a registration names the account whose fence its write is held to")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Registration{}, err
	}
	defer tx.Rollback(ctx)
	if err := Check(ctx, tx, account, &e); err != nil {
		return Registration{}, err
	}
	var r Registration
	if err := tx.QueryRow(ctx, registerWrite, account, e.Project, e.Value, grantID, CutAfter.Seconds()).Scan(&r.ID, &r.CutBy); err != nil {
		return Registration{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Registration{}, err
	}
	return r, nil
}

// renewWrite moves a registered write's cut_by to CutAfter past the transaction's now(), while
// GitHub has not answered it.
const renewWrite = `update legion_epoch_writes set cut_by = now() + make_interval(secs => $2) where id = $1 and not answered`

// Renew moves the cut_by of the write id, of account at e, to CutAfter past the database's now(),
// in one short transaction that reads the account's fence row for e's project FOR SHARE first and
// moves the row only while the fence holds e's epoch: after a raise no renewal of an older epoch
// moves anything, so its write is cut CutAfter after its last renewal, by the airlock's own clock,
// paused process or not. It answers whether the row moved, and true only once the move committed:
// a renewal that does not commit moves nothing.
func Renew(ctx context.Context, pool *pgxpool.Pool, id, account string, e Epoch) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	fence, err := read(ctx, tx, fenceRead+` for share`, account, e.Project)
	if err != nil || fence != e.Value {
		return false, err
	}
	moved, err := tx.Exec(ctx, renewWrite, id, CutAfter.Seconds())
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return moved.RowsAffected() == 1, nil
}

// End marks the write id answered: GitHub's status line reached the airlock, so no raise waits
// for it any more.
func End(ctx context.Context, pool *pgxpool.Pool, id string) error {
	_, err := pool.Exec(ctx, `update legion_epoch_writes set answered = true where id = $1`, id)
	return err
}

// Sweep deletes every write that has ended, of any account, project and epoch: each answered
// one, and each unanswered one at or past its cut_by + 10 s on the database's clock, which no
// raise waits for any more. A drain deletes the writes it waited for; Sweep deletes those no raise
// came for, so the table holds the open writes alone between raises (requests.Sweeper). It
// answers how many it deleted.
func Sweep(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	deleted, err := pool.Exec(ctx, `delete from legion_epoch_writes where answered or cut_by + make_interval(secs => $1) <= now()`, pastCut.Seconds())
	return deleted.RowsAffected(), err
}

// olderWrites is the ids of every write of account $1 and project $2 below epoch $3, the writes a
// raise to $3 waits for.
const olderWrites = `select id::text from legion_epoch_writes where account = $1 and project = $2 and epoch < $3 order by id`

// openWrites is the moment a drain reads at, $4 or the database's clock_timestamp() where $4 is
// null, and the ids of olderWrites still open then: unanswered and before cut_by + pastCut ($5).
const openWrites = `with moment as (select coalesce($4::timestamptz, clock_timestamp()) as at)
	select moment.at, coalesce(array_agg(w.id::text order by w.id) filter (where w.id is not null), '{}')
	from moment left join legion_epoch_writes w on w.account = $1 and w.project = $2 and w.epoch < $3
		and not w.answered and moment.at < w.cut_by + make_interval(secs => $5)
	group by moment.at`

// deleteEnded deletes olderWrites ended at the moment $4: answered, or at or past cut_by +
// pastCut.
const deleteEnded = `delete from legion_epoch_writes where account = $1 and project = $2 and epoch < $3
	and (answered or cut_by + make_interval(secs => $5) <= $4)`

// Clock is what a drain waits on and judges the writes' cuts by.
type Clock struct {
	// Waits sleeps the drain between its reads: clock.Real() in a broker, a clocktest.Fake in a
	// test. The raise route takes its bound on it too, so a drain the bound ends ends on it.
	Waits Waits
	// Now is the moment each write's cut is judged against, nil for the database's own
	// clock_timestamp(), which is a broker's: cut_by is written on the database's clock. A test
	// gives its fake's Now, so its fake drives both the drain's reading and its sleep.
	Now func() time.Time
}

// Waits is the part of internal/clock's Clock a drain sleeps on: clock.Real and a clocktest.Fake
// fit it.
type Waits interface {
	Sleep(ctx context.Context, d time.Duration) error
}

// DrainIncomplete is a drain whose context's deadline passed while writes it waits for were
// still open, which the raise route answers 503 EPOCH_DRAIN_INCOMPLETE: the fence row has moved
// already, and a raise of the same epoch is the retry that waits for them again.
type DrainIncomplete struct {
	Project string
	Epoch   int64
	// Open are the writes still open at the drain's last read.
	Open []string
}

func (d *DrainIncomplete) Error() string {
	return fmt.Sprintf("the fence of project %s holds epoch %d, and the airlock's writes of a lower epoch %s were still open at the raise's deadline: raise to the same epoch again to wait for them",
		d.Project, d.Epoch, strings.Join(d.Open, ", "))
}

// Drain waits for every airlock write of account and e's project below e's epoch, the writes a
// raise to e no longer lets register or renew, and answers their ids: the ones there at its start,
// which the raise's answer names as the writes it waited for. Every 250 ms on clock it reads them
// again, until none is open: none unanswered while clock's moment is before its cut_by + 10 s.
// Then it deletes those of them that are answered or past that time. A write whose airlock cut it
// may still have reached GitHub, which the airlock answers unknown, so no write the drain waits
// for is fenced.
//
// It waits as long as ctx lets it: the raise route bounds ctx to 25 s on clock's Waits. A drain
// whose ctx's deadline passes first answers *DrainIncomplete naming the writes still open at its
// last read, and deletes nothing; any other end of ctx, and any other failed read, is its error.
func Drain(ctx context.Context, pool *pgxpool.Pool, account string, e Epoch, clock Clock) ([]string, error) {
	waited, err := writeIDs(ctx, pool, olderWrites, account, e.Project, e.Value)
	if err != nil {
		return nil, drainEnded(ctx, e, nil, err)
	}
	open := waited
	for {
		if err := ctx.Err(); err != nil {
			return nil, drainEnded(ctx, e, open, err)
		}
		var moment *time.Time
		if clock.Now != nil {
			moment = new(clock.Now())
		}
		var now time.Time
		var still []string
		err := pool.QueryRow(ctx, openWrites, account, e.Project, e.Value, moment, pastCut.Seconds()).Scan(&now, &still)
		if err != nil {
			return nil, drainEnded(ctx, e, open, err)
		}
		if open = still; len(open) == 0 {
			if _, err := pool.Exec(ctx, deleteEnded, account, e.Project, e.Value, now, pastCut.Seconds()); err != nil {
				return nil, drainEnded(ctx, e, open, err)
			}
			return waited, nil
		}
		if err := clock.Waits.Sleep(ctx, drainPoll); err != nil {
			return nil, drainEnded(ctx, e, open, err)
		}
	}
}

// writeIDs is the ids statement answers.
func writeIDs(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) ([]string, error) {
	rows, err := pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// drainEnded is a drain's answer to err: *DrainIncomplete, naming open, where ctx's deadline has
// passed, and err itself otherwise.
func drainEnded(ctx context.Context, e Epoch, open []string, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &DrainIncomplete{Project: e.Project, Epoch: e.Value, Open: open}
	}
	return err
}
