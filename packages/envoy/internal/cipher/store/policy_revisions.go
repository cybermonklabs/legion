package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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
	return s.ReadPolicyHead(ctx, s.Pool)
}

// PolicyIdentity is ReadPolicyIdentity on the store's pool: the identity read of
// policy.Revisions.
func (s *Store) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	return s.ReadPolicyIdentity(ctx, s.Pool)
}

// ReadPolicyHead reads the head of s.PolicyBroker and its stored identity in one statement. A
// broker whose first complete load has not committed answers Revision zero, not an invented
// identity, and so does a broker with no head row yet.
func (s *Store) ReadPolicyHead(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	return readPolicyHead(ctx, q, s.PolicyBroker, true)
}

// ReadPolicyIdentity is ReadPolicyHead without the stored snapshot: the identity and the
// validation pair alone, for a reader that compares the head rather than rebuilds it (the
// broker_policy_age_seconds scrape).
func (s *Store) ReadPolicyIdentity(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	return readPolicyHead(ctx, q, s.PolicyBroker, false)
}

// SharePolicyHead takes the head row of s.PolicyBroker for share in q's transaction and then reads
// its identity (ReadPolicyIdentity): the head read of every fenced transaction (requests' fence).
// The share lock lets fenced operations run beside each other and makes CommitPolicyRevision,
// which locks the row for update, wait until each of them has committed or rolled back; it holds
// until q's transaction ends. The lock is a statement of its own, as CommitPolicyRevision's is:
// under READ COMMITTED a statement that waited on the lock reads the locked row again once the
// commit it waited for lands, and nothing else it read, so a lock taken in the statement that also
// joins the revision row would answer the new revision beside the old revision's row, which the
// join drops, and so with no identity. A broker with no head row yet has committed nothing, so it
// locks nothing and reads Revision zero, which every fence refuses.
func (s *Store) SharePolicyHead(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	if err := q.QueryRow(ctx, `select 1 from policy_heads where broker=$1 for share`, s.PolicyBroker).Scan(new(int)); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return policyrev.Head{}, err
	}
	return s.ReadPolicyIdentity(ctx, q)
}

// readPolicyHead is the one statement the head reads make: the identity, the validation pair and,
// with snapshot, the stored snapshot, of broker's head, all empty where broker has no head row.
func readPolicyHead(ctx context.Context, q PolicyQueryer, broker string, snapshot bool) (policyrev.Head, error) {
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
		from (select $1::text as broker) k left join policy_heads h on h.broker=k.broker
		left join policy_revisions r on r.revision=h.revision`, broker).Scan(dest...)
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
// policy.Revisions to the head of s.PolicyBroker. It makes that broker's head row where it has
// none and locks it even for the first revision, checks immutable activation identity and Base,
// inserts any new revision, recording the broker, and its per-name policy.changed rows, and
// stamps only this full load's own observation. Any error rolls back all of them. Equal identity
// creates neither revision nor row. It runs at READ COMMITTED whatever the pool's default: a
// commit whose lock waited behind another commit reads the head that commit left and answers
// policyrev.ErrHeadMoved, or commits over it, where REPEATABLE READ would fail the lock with
// SQLSTATE 40001. Another broker's head neither waits for this commit nor moves with it.
func (s *Store) CommitPolicyRevision(ctx context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	// PostgreSQL stores timestamptz at microsecond precision. Return the same observation the
	// head reader will see, including in the adoption identity emitted immediately after commit.
	candidate.Started = candidate.Started.UTC().Truncate(time.Microsecond)
	var committed policyrev.Head
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// A first commit of two replicas at once: the second's insert waits for the first's to
		// commit and then inserts nothing, and its lock below reads the head the first left.
		if _, err := tx.Exec(ctx, `insert into policy_heads (broker) values ($1) on conflict (broker) do nothing`, s.PolicyBroker); err != nil {
			return err
		}
		var locked *int64
		if err := tx.QueryRow(ctx, `select revision from policy_heads where broker=$1 for update`, s.PolicyBroker).Scan(&locked); err != nil {
			return err
		}
		head, err := s.ReadPolicyIdentity(ctx, tx)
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
		if candidate.SnapshotDigest != head.SnapshotDigest || head.Revision == 0 {
			previous := head.Revision
			if err := tx.QueryRow(ctx, `insert into policy_revisions
				(broker,snapshot_digest,profile_generation,profile_file_digest,configuration_digest,descriptor_version,snapshot)
				values ($1,$2,$3,$4,$5,$6,$7) returning revision`, s.PolicyBroker, candidate.SnapshotDigest, candidate.ProfileGeneration,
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
			if _, err := tx.Exec(ctx, `update policy_heads set revision=$1 where broker=$2`, head.Revision, s.PolicyBroker); err != nil {
				return err
			}
		}
		if candidate.Full {
			if head.ValidatedRevision != head.Revision || candidate.Started.After(head.ValidatedAt) {
				head.ValidatedAt = candidate.Started
			}
			head.ValidatedRevision = head.Revision
			if _, err := tx.Exec(ctx, `update policy_heads set validated_revision=$1,validated_at=$2 where broker=$3`, head.Revision, head.ValidatedAt, s.PolicyBroker); err != nil {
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
