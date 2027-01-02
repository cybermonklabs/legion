// Package serviceends holds the pods and the accounts that the operator ended, in the broker's own
// database, and is the one place that says whether an authority has ended with them. The hub's ends are in
// the login's database (internal/cipher/ends), which the broker's HTTP routes do not need.
//
// A pod ends for ever, since Kubernetes goes on giving it new tokens. An account ends for the tokens that
// its issuer made by then. No row is ever deleted, and no process keeps an end in its memory.
//
// An end is stored first, and waits for no write that gives a right: the one that ends can keep such a write open.
// After that the two meet at an advisory lock on the pod or the account. The writer's transaction begins with Admit,
// which shares the lock and refuses each writer that comes after the end. LockEnd takes it alone, so whoever has it
// finds all that the writers from before the end have written. Each takes that lock before each lock on a row, so
// that none waits for another in a circle.
package serviceends

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// KindPod is the kind of an end whose record is a pod's uid.
	KindPod = "pod"
	// KindAccount is the kind of an end whose record is the address of a Google account or the ARN of
	// an AWS role. No route takes a role, so that one counts at the hub alone.
	KindAccount = "service"

	// GoogleTokenLife is how long an identity token of Google lives at most.
	GoogleTokenLife = time.Hour
)

// ErrEnded refuses a right to a caller whose pod or account has ended.
var ErrEnded = errors.New("serviceends: the operator has ended this pod or this account's tokens")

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

// End is an end that the operator asked for: its kind, the pod's uid or the account's address, the
// operator's reason, and who the operator is.
type End struct {
	Kind   string
	Record string
	Reason string
	By     string
}

// Takes says whether end, which counts from at, takes an authority of origin: what EndedSQL says of an authority
// while end is the only one stored.
func (end End) Takes(at time.Time, origin Origin) bool {
	if end.Kind == KindPod {
		return origin.Pod != "" && origin.Pod == end.Record
	}
	return origin.Account != "" && origin.Account == end.Record && !origin.Issued.After(at)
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

// EndedAt is the time from which the end of a pod or an account counts, by the database's clock, and the zero
// time where the operator has ended none. kind and record are those of End, whose Takes says which tokens of an
// account the end takes.
func (s Store) EndedAt(ctx context.Context, kind, record string) (time.Time, error) {
	at, err := endedAt(ctx, s.Pool, kind, record)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("serviceends: read the end of a %s: %w", kind, err)
	}
	return at, nil
}

func endedAt(ctx context.Context, db querier, kind, record string) (at time.Time, err error) {
	err = db.QueryRow(ctx, `select ended_at from service_ends where kind = $1 and record = $2`, kind, record).Scan(&at)
	return at, err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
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
// tx, and takes all of tx's origins in one call: until tx ends, LockEnd waits for it. tx is READ COMMITTED by name,
// because at another level it would not see an end that was stored while it waited.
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
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared(hashtextextended(lock.key, 0))
		from unnest($1::text[]) with ordinality as lock (key, place) order by lock.place`, keys); err != nil {
		return fmt.Errorf("serviceends: lock the ends of a right's pods and accounts: %w", err)
	}
	return RefuseEnded(ctx, tx, origins...)
}

// RefuseEnded answers ErrEnded where one of the origins has ended by now. An end is stored without waiting for what
// Admit let in, so tx asks again as its last act where it can have waited for a row, and what it writes counts by
// itself from then on.
func RefuseEnded(ctx context.Context, tx pgx.Tx, origins ...Origin) error {
	answers, err := ended(ctx, tx, origins)
	if err != nil {
		return err
	}
	if slices.Contains(answers, true) {
		return ErrEnded
	}
	return nil
}

// LockEnd takes the lock of an end in tx, as its first act, once each right of its pod or account that is being
// written has been written or given up. Until tx ends, no other right of them is.
func LockEnd(ctx context.Context, tx pgx.Tx, kind, record string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey(kind, record)); err != nil {
		return fmt.Errorf("serviceends: lock the end of a %s: %w", kind, err)
	}
	return nil
}

// StoreEnd stores end, and answers the time from which it counts, by the database's clock. It waits for no right
// that is being written, and LockEnd after it does. A pod keeps its first end and an account its last, each with its
// reason and its operator.
func StoreEnd(ctx context.Context, db querier, end End) (at time.Time, err error) {
	err = db.QueryRow(ctx, `insert into service_ends as stored (kind, record, ended_at, reason, ended_by)
		values ($1, $2, clock_timestamp(), $3, $4)
		on conflict (kind, record) do update set ended_at = excluded.ended_at, reason = excluded.reason, ended_by = excluded.ended_by
			where stored.kind = '`+KindAccount+`' and excluded.ended_at > stored.ended_at
		returning ended_at`, end.Kind, end.Record, end.Reason, end.By).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		at, err = endedAt(ctx, db, end.Kind, end.Record)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("serviceends: store the end of a %s: %w", end.Kind, err)
	}
	return at, nil
}
