package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// PolicyQueryer permits the same head read on a pool, a read-only transaction, or a transaction
// that already holds the head lock. A caller adds no lock unless its own operation requires one.
type PolicyQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// PolicyHead is ReadPolicyHead on the store's pool: the head read of policy.Revisions.
func (s *Store) PolicyHead(ctx context.Context) (policyrev.Head, error) {
	return ReadPolicyHead(ctx, s.Pool)
}

// PolicyIdentity is ReadPolicyIdentity on the store's pool: the identity read of
// policy.Revisions.
func (s *Store) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	return ReadPolicyIdentity(ctx, s.Pool)
}

// ReadPolicyHead reads the head and its stored identity in one statement. A database whose first
// complete load has not committed answers Revision zero, not an invented identity.
func ReadPolicyHead(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	return readPolicyHead(ctx, q, true)
}

// ReadPolicyIdentity is ReadPolicyHead without the stored snapshot: the identity and the
// validation pair alone, for a reader that compares the head rather than rebuilds it (the
// broker_policy_age_seconds scrape).
func ReadPolicyIdentity(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	return readPolicyHead(ctx, q, false)
}

// SharePolicyHead takes the head row for share in q's transaction and then reads its identity
// (ReadPolicyIdentity): the head read of every fenced transaction (requests' fence). The share
// lock lets fenced operations run beside each other and makes CommitPolicyRevision, which locks
// the row for update, wait until each of them has committed or rolled back; it holds until q's
// transaction ends. The lock is a statement of its own, as CommitPolicyRevision's is: under READ
// COMMITTED a statement that waited on the lock reads the locked row again once the commit it
// waited for lands, and nothing else it read, so a lock taken in the statement that also joins the
// revision row would answer the new revision beside the old revision's row, which the join drops,
// and so with no identity.
func SharePolicyHead(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	if err := q.QueryRow(ctx, `select 1 from policy_head where singleton for share`).Scan(new(int)); err != nil {
		return policyrev.Head{}, err
	}
	return ReadPolicyIdentity(ctx, q)
}

// readPolicyHead is the one statement the head reads make: the identity, the validation pair and,
// with snapshot, the stored snapshot.
func readPolicyHead(ctx context.Context, q PolicyQueryer, snapshot bool) (policyrev.Head, error) {
	var h policyrev.Head
	var revision, validated *int64
	var at *time.Time
	columns := ""
	dest := []any{&revision, &h.SnapshotDigest, &h.ProfileGeneration, &h.ProfileFileDigest, &h.ConfigurationDigest, &h.DescriptorVersion, &validated, &at}
	if snapshot {
		columns = ", r.snapshot"
		dest = append(dest, &h.Snapshot)
	}
	err := q.QueryRow(ctx, `select h.revision, coalesce(r.snapshot_digest,''), coalesce(r.profile_generation,0),
		coalesce(r.profile_file_digest,''), coalesce(r.configuration_digest,''), coalesce(r.descriptor_version,0),
		h.validated_revision, h.validated_at`+columns+`
		from policy_head h left join policy_revisions r on r.revision=h.revision where h.singleton`).Scan(dest...)
	if err != nil {
		return policyrev.Head{}, err
	}
	if revision != nil {
		h.Revision = *revision
	}
	if validated != nil {
		h.ValidatedRevision = *validated
	}
	if at != nil {
		h.ValidatedAt = *at
	}
	return h, nil
}

// CommitPolicyRevision serializes complete observed snapshots, not provider writes: the commit of
// policy.Revisions. It locks the singleton even for the first revision, checks immutable
// activation identity and Base, holds a candidate of a higher generation than the head's to every
// serving address (activationWaiting), inserts any new revision and its per-name policy.changed
// rows, and stamps only this full load's own observation. Any error rolls back all of them. Equal
// identity creates neither revision nor row. It runs at READ COMMITTED whatever the pool's
// default: a commit whose lock waited behind another commit reads the head that commit left and
// answers policyrev.ErrHeadMoved, or commits over it, where REPEATABLE READ would fail the lock
// with SQLSTATE 40001.
func (s *Store) CommitPolicyRevision(ctx context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	// PostgreSQL stores timestamptz at microsecond precision. Return the same observation the
	// head reader will see, including in the adoption identity emitted immediately after commit.
	candidate.Started = candidate.Started.UTC().Truncate(time.Microsecond)
	var committed policyrev.Head
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var locked *int64
		if err := tx.QueryRow(ctx, `select revision from policy_head where singleton for update`).Scan(&locked); err != nil {
			return err
		}
		head, err := ReadPolicyIdentity(ctx, tx)
		if err != nil {
			return err
		}
		if head.Revision != 0 {
			if !head.Admits(candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest) {
				return fmt.Errorf("%w: candidate generation=%d file=%s configuration=%s; head revision=%d generation=%d file=%s configuration=%s",
					policyrev.ErrConfiguration, candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest,
					head.Revision, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest)
			}
			if candidate.ProfileGeneration > head.ProfileGeneration && !candidate.Full {
				return policyrev.ErrIncomplete
			}
		} else if !candidate.Full {
			return policyrev.ErrIncomplete
		}
		if candidate.Base != head.Revision {
			return policyrev.ErrHeadMoved
		}
		if head.Revision != 0 && candidate.ProfileGeneration > head.ProfileGeneration {
			waiting, err := activationWaiting(ctx, tx, candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest)
			if err != nil {
				return err
			}
			if len(waiting) != 0 {
				return fmt.Errorf("%w: generation %d over the head's %d waits at %s, which a process of a lower generation still serves and none of this one",
					policyrev.ErrActivationWaiting, candidate.ProfileGeneration, head.ProfileGeneration, strings.Join(waiting, ", "))
			}
		}
		if candidate.SnapshotDigest != head.SnapshotDigest || head.Revision == 0 {
			previous := head.Revision
			if err := tx.QueryRow(ctx, `insert into policy_revisions
				(snapshot_digest,profile_generation,profile_file_digest,configuration_digest,descriptor_version,snapshot)
				values ($1,$2,$3,$4,$5,$6) returning revision`, candidate.SnapshotDigest, candidate.ProfileGeneration,
				candidate.ProfileFileDigest, candidate.ConfigurationDigest, candidate.DescriptorVersion, candidate.Snapshot).Scan(&head.Revision); err != nil {
				return err
			}
			head.SnapshotDigest, head.ProfileGeneration, head.ProfileFileDigest = candidate.SnapshotDigest, candidate.ProfileGeneration, candidate.ProfileFileDigest
			head.ConfigurationDigest, head.DescriptorVersion, head.Snapshot = candidate.ConfigurationDigest, candidate.DescriptorVersion, candidate.Snapshot
			if previous != 0 {
				var snapshot json.RawMessage
				if err := tx.QueryRow(ctx, `select snapshot from policy_revisions where revision=$1`, previous).Scan(&snapshot); err != nil {
					return err
				}
				if err := writePolicyChanges(ctx, tx, snapshot, head); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `update policy_head set revision=$1 where singleton`, head.Revision); err != nil {
				return err
			}
		}
		if candidate.Full {
			if head.ValidatedRevision != head.Revision || candidate.Started.After(head.ValidatedAt) {
				head.ValidatedAt = candidate.Started
			}
			head.ValidatedRevision = head.Revision
			if _, err := tx.Exec(ctx, `update policy_head set validated_revision=$1,validated_at=$2 where singleton`, head.Revision, head.ValidatedAt); err != nil {
				return err
			}
		}
		committed = head
		return nil
	})
	if err != nil {
		return policyrev.Head{}, err
	}
	return committed, nil
}

// PolicyReplica is one broker process's row of policy_replicas (migration 0068): Process, the id
// it drew at its start; Serves, the address callers reach it at (BROKER_PUBLIC_URL); the profile
// generation, profile-file digest and configuration digest of its immutable profile file and
// configuration; and LiveFor, how long after a beat its row still counts.
type PolicyReplica struct {
	Process             string
	Serves              string
	ProfileGeneration   int64
	ProfileFileDigest   string
	ConfigurationDigest string
	LiveFor             time.Duration
}

// BeatPolicyReplica writes r's row as of now, by the database's clock, never moving seen_at
// backward, and deletes every other row an hour past its own live_for, which a process that died
// leaves. r's own row is left out of that delete, which one statement could not both update and
// delete with a defined outcome, so a beat after a long run of failed ones writes the row again.
func (s *Store) BeatPolicyReplica(ctx context.Context, r PolicyReplica) error {
	_, err := s.Pool.Exec(ctx, `with beat as (
			insert into policy_replicas (process, serves, profile_generation, profile_file_digest, configuration_digest, seen_at, live_for)
			values ($1, $2, $3, $4, $5, clock_timestamp(), $6::interval)
			on conflict (process) do update set
				seen_at = greatest(policy_replicas.seen_at, excluded.seen_at),
				live_for = excluded.live_for)
		delete from policy_replicas where process <> $1 and seen_at + live_for < clock_timestamp() - interval '1 hour'`,
		r.Process, r.Serves, r.ProfileGeneration, r.ProfileFileDigest, r.ConfigurationDigest, r.LiveFor)
	return err
}

// EndPolicyReplica deletes process's row: a process that stops counts at its address no longer.
func (s *Store) EndPolicyReplica(ctx context.Context, process string) error {
	_, err := s.Pool.Exec(ctx, `delete from policy_replicas where process = $1`, process)
	return err
}

// ActivationWaiting answers the addresses a commit of generation, file and configuration would
// wait at now (activationWaiting), and none once the head is at generation or later, or there is
// no head: no such commit activates a generation then. It reads the head and the rows apart, on
// the store's pool; the commit itself asks again under the head's lock.
func (s *Store) ActivationWaiting(ctx context.Context, generation int64, file, configuration string) ([]string, error) {
	head, err := ReadPolicyIdentity(ctx, s.Pool)
	if err != nil {
		return nil, err
	}
	if head.Revision == 0 || head.ProfileGeneration >= generation {
		return nil, nil
	}
	return activationWaiting(ctx, s.Pool, generation, file, configuration)
}

// activationWaiting answers, in order, each address with a live policy_replicas row of a lower
// generation than generation and no live row of generation, file and configuration. A process
// there may still be serving, and a head of generation would leave it able to decide nothing while
// no process of the address had announced one able to reach that head. A row is live while
// seen_at + live_for is not past, by the database's clock. An address of rows of other generations
// alone, or of none, is not waited at.
func activationWaiting(ctx context.Context, q PolicyQueryer, generation int64, file, configuration string) ([]string, error) {
	var waiting []string
	err := q.QueryRow(ctx, `select coalesce(array_agg(distinct behind.serves order by behind.serves), '{}')
		from policy_replicas behind
		where behind.profile_generation < $1 and behind.seen_at + behind.live_for >= clock_timestamp()
			and not exists (select from policy_replicas ahead
				where ahead.serves = behind.serves and ahead.profile_generation = $1
					and ahead.profile_file_digest = $2 and ahead.configuration_digest = $3
					and ahead.seen_at + ahead.live_for >= clock_timestamp())`,
		generation, file, configuration).Scan(&waiting)
	return waiting, err
}

type policyFieldChange struct {
	Old any `json:"old"`
	New any `json:"new"`
}

func writePolicyChanges(ctx context.Context, tx pgx.Tx, previous json.RawMessage, head policyrev.Head) error {
	var before, after struct {
		Audited map[string]policyrev.Fields `json:"audited"`
	}
	if err := json.Unmarshal(previous, &before); err != nil {
		return err
	}
	if err := json.Unmarshal(head.Snapshot, &after); err != nil {
		return err
	}
	names := map[string]struct{}{}
	for name := range before.Audited {
		names[name] = struct{}{}
	}
	for name := range after.Audited {
		names[name] = struct{}{}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		old, had := before.Audited[name]
		now, has := after.Audited[name]
		if had == has && old == now {
			continue
		}
		changes := make(map[string]policyFieldChange, 5)
		add := func(field string, was, is any) {
			if had && has && was == is {
				return
			}
			if !had {
				was = nil
			}
			if !has {
				is = nil
			}
			changes[field] = policyFieldChange{Old: was, New: is}
		}
		add("owner", old.Owner, now.Owner)
		add("tier", old.Tier, now.Tier)
		add("requesters", old.Requesters, now.Requesters)
		add("max-grant", old.MaxGrant, now.MaxGrant)
		add("judge", old.Judge, now.Judge)
		detail, err := json.Marshal(struct {
			Revision string                       `json:"policy_revision"`
			Name     string                       `json:"name"`
			Changes  map[string]policyFieldChange `json:"changes"`
		}{head.RevisionString(), name, changes})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into audit(kind,actor,detail) values('policy.changed','broker',$1)`, detail); err != nil {
			return err
		}
	}
	return nil
}
