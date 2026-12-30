// Package serviceends holds the pods and the Google accounts that the operator ended, in the broker's own
// database, and says which HTTP callers have ended with them. The hub's ends are in the login's database
// (internal/cipher/ends), which the broker's HTTP routes do not need.
//
// A pod ends for ever, since Kubernetes goes on giving it new tokens. An account ends for the tokens that
// Google issued by then. No row is ever deleted, and no process keeps an end in its memory.
//
// An end and each write that gives a right meet at an advisory lock on the pod or the account, since an end
// has no row to lock before it is stored. The writer's transaction begins with Admit, and the end's with
// StoreEnd. Both take that lock before each lock on a row, so that neither waits for the other in a circle.
package serviceends

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// KindPod is the kind of an end whose record is a pod's uid.
	KindPod = "pod"
	// KindAccount is the kind of an end whose record is the address of a Google account.
	KindAccount = "service"

	// GoogleTokenLife is how long an identity token of Google lives at most.
	GoogleTokenLife = time.Hour
)

// ErrEnded refuses a right to a caller whose pod or account has ended.
var ErrEnded = errors.New("serviceends: the operator has ended this pod or this account's tokens")

// ErrUnjudged is Judge's answer where the ends could not be read, so nobody knows whether the caller has ended.
var ErrUnjudged = errors.New("serviceends: whether the caller's pod or account has ended could not be read")

type judgeKey struct{}

// WithJudge gives the work under ctx the question whether its caller has ended meanwhile, which answers nil,
// ErrEnded, or why the ends could not be read. A nil judge takes the question away again, for work that has to
// finish whoever began it: a revocation, or the care of something that other callers share.
func WithJudge(ctx context.Context, judge func(context.Context) error) context.Context {
	return context.WithValue(ctx, judgeKey{}, judge)
}

// Judge asks whether the caller that ctx works for has ended. Call it directly before each effect that an ended
// caller must not have any more: a write to another service, each repeat of one, and the commit of a write to
// another database. It answers nil for work that has no caller, ErrEnded, or ErrUnjudged.
func Judge(ctx context.Context) error {
	judge, _ := ctx.Value(judgeKey{}).(func(context.Context) error)
	if judge == nil {
		return nil
	}
	err := judge(ctx)
	if err == nil || errors.Is(err, ErrEnded) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnjudged, err)
}

// Store reads the ends in the table service_ends of Pool's database.
type Store struct {
	Pool *pgxpool.Pool
}

// Origin is the platform token that an authority comes from: the uid of its pod, its account, and when its
// issuer made it. An empty Pod or Account is nobody's, so no end takes it. The zero of Issued is older than
// each end of the account.
type Origin struct {
	Pod     string
	Account string
	Issued  time.Time
}

// End is an end that the operator asked for. The zero of At is the time at which StoreEnd stores it, by the
// database's clock.
type End struct {
	Kind   string
	Record string
	Reason string
	By     string
	At     time.Time
}

// LoginOrigin is the origin of a machine login, which stores when it runs out and not when its token was
// made. account is the address that the login's subject names, and empty for a login that a person made or
// approved. A Google token lives for an hour at most, and skew more by its verifier's clock, so its login
// counts as made that long before expires: never later than its token was.
func LoginOrigin(account, podUID string, expires time.Time, skew time.Duration) Origin {
	return Origin{Pod: podUID, Account: account, Issued: expires.Add(-GoogleTokenLife - skew)}
}

// EndedSQL is the SQL condition that an authority has ended. pod, account and issued are the SQL expressions
// of its Origin, each column with its table's name; a null in one of them counts as the zero of its field.
func EndedSQL(pod, account, issued string) string {
	return `(exists (select from service_ends service_end where service_end.kind = '` + KindPod + `'
			and service_end.record = ` + pod + ` and service_end.record <> '')
		or exists (select from service_ends service_end where service_end.kind = '` + KindAccount + `'
			and service_end.record = ` + account + ` and service_end.record <> ''
			and service_end.ended_at >= coalesce(` + issued + `, '-infinity')))`
}

// Ended says of each origin, in their order, whether it has ended. It asks for all of them in one statement.
func (s Store) Ended(ctx context.Context, origins ...Origin) ([]bool, error) {
	return ended(ctx, s.Pool, origins)
}

// Ends answers each pod and each account that has ended.
func (s Store) Ends(ctx context.Context) ([]End, error) {
	rows, err := s.Pool.Query(ctx, `select kind, record, reason, ended_by, ended_at from service_ends order by kind, record`)
	if err != nil {
		return nil, fmt.Errorf("serviceends: read the ended pods and accounts: %w", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[End])
	if err != nil {
		return nil, fmt.Errorf("serviceends: read the ended pods and accounts: %w", err)
	}
	return stored, nil
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func ended(ctx context.Context, db querier, origins []Origin) ([]bool, error) {
	pods, accounts, issued := make([]string, len(origins)), make([]string, len(origins)), make([]time.Time, len(origins))
	for i, origin := range origins {
		pods[i], accounts[i], issued[i] = origin.Pod, origin.Account, origin.Issued
	}
	rows, err := db.Query(ctx, `select `+EndedSQL("origin.pod", "origin.account", "origin.issued")+`
		from unnest($1::text[], $2::text[], $3::timestamptz[]) with ordinality as origin (pod, account, issued, place)
		order by origin.place`, pods, accounts, issued)
	if err != nil {
		return nil, fmt.Errorf("serviceends: read whether a pod or an account has ended: %w", err)
	}
	answers, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return nil, fmt.Errorf("serviceends: read whether a pod or an account has ended: %w", err)
	}
	return answers, nil
}

func lockKey(kind, record string) string { return "service-end " + kind + " " + record }

// Admit lets tx write a right that comes from each of the origins, or answers ErrEnded. It is the first act of
// tx, and takes all of tx's origins in one call: until tx ends, no end of one of them can be stored. tx is READ
// COMMITTED by name, because at another level it would not see an end that was stored while it waited.
func Admit(ctx context.Context, tx pgx.Tx, origins ...Origin) error {
	var keys []string
	for _, origin := range origins {
		if origin.Pod != "" {
			keys = append(keys, lockKey(KindPod, origin.Pod))
		}
		if origin.Account != "" {
			keys = append(keys, lockKey(KindAccount, origin.Account))
		}
	}
	slices.Sort(keys)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared(hashtextextended(lock.key, 0))
		from unnest($1::text[]) with ordinality as lock (key, place) order by lock.place`, keys); err != nil {
		return fmt.Errorf("serviceends: lock the ends of a right's pods and accounts: %w", err)
	}
	answers, err := ended(ctx, tx, origins)
	if err != nil {
		return err
	}
	if slices.Contains(answers, true) {
		return ErrEnded
	}
	return nil
}

// StoreEnd stores end in tx, once each right of its pod or account that is being written has been written or
// given up, and answers the time from which it counts. It is the first act of tx. A pod keeps its earliest end
// and an account its latest, each with its reason and its operator.
func StoreEnd(ctx context.Context, tx pgx.Tx, end End) (at time.Time, err error) {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey(end.Kind, end.Record)); err != nil {
		return time.Time{}, fmt.Errorf("serviceends: lock the end of a %s: %w", end.Kind, err)
	}
	var given *time.Time
	if !end.At.IsZero() {
		given = &end.At
	}
	err = tx.QueryRow(ctx, `insert into service_ends as stored (kind, record, ended_at, reason, ended_by)
		values ($1, $2, coalesce($3, clock_timestamp()), $4, $5)
		on conflict (kind, record) do update set ended_at = excluded.ended_at, reason = excluded.reason, ended_by = excluded.ended_by
			where case stored.kind when 'pod' then excluded.ended_at < stored.ended_at else excluded.ended_at > stored.ended_at end
		returning ended_at`, end.Kind, end.Record, given, end.Reason, end.By).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select ended_at from service_ends where kind = $1 and record = $2`, end.Kind, end.Record).Scan(&at)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("serviceends: store the end of a %s: %w", end.Kind, err)
	}
	return at, nil
}

// Merge answers one end for each pod and each account of sides: a pod's earliest and an account's latest, with
// the reason and the operator of that one.
func Merge(sides ...[]End) []End {
	var merged []End
	for _, end := range slices.Concat(sides...) {
		i := slices.IndexFunc(merged, end.Names)
		switch {
		case i < 0:
			merged = append(merged, end)
		case end.Kind == KindPod && end.At.Before(merged[i].At), end.Kind == KindAccount && end.At.After(merged[i].At):
			merged[i] = end
		}
	}
	return merged
}

// Names says whether other is an end of the same pod or account.
func (e End) Names(other End) bool { return e.Kind == other.Kind && e.Record == other.Record }

// StoreEnds stores ends in tx as StoreEnd does, each with its own time and in the order in which Admit takes
// their locks, and answers those that changed the database: one of a pod or an account that had none there, or
// had one that Merge would not take.
func StoreEnds(ctx context.Context, tx pgx.Tx, ends []End) (changed []End, err error) {
	merged := Merge(ends)
	slices.SortFunc(merged, func(a, b End) int { return strings.Compare(lockKey(a.Kind, a.Record), lockKey(b.Kind, b.Record)) })
	for _, end := range merged {
		var before *time.Time
		err := tx.QueryRow(ctx, `select max(ended_at) from service_ends where kind = $1 and record = $2`, end.Kind, end.Record).Scan(&before)
		if err != nil {
			return nil, fmt.Errorf("serviceends: read the end of a %s: %w", end.Kind, err)
		}
		if end.At, err = StoreEnd(ctx, tx, end); err != nil {
			return nil, err
		}
		if before == nil || !before.Equal(end.At) {
			changed = append(changed, end)
		}
	}
	return changed, nil
}

// AddEnrollments adds the enrollments that tx ended with end, once StoreEnd stored it in tx, and answers how
// many all calls for its pod have ended.
func AddEnrollments(ctx context.Context, tx pgx.Tx, end End, ended int) (total int64, err error) {
	if err := tx.QueryRow(ctx, `update service_ends set enrollments_ended = enrollments_ended + $3
		where kind = $1 and record = $2 returning enrollments_ended`, end.Kind, end.Record, ended).Scan(&total); err != nil {
		return 0, fmt.Errorf("serviceends: count the enrollments that ended with a %s: %w", end.Kind, err)
	}
	return total, nil
}
