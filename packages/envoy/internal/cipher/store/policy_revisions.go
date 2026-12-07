package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	ErrPolicyHeadMoved     = errors.New("the policy head moved while the load was running")
	ErrPolicyConfiguration = errors.New("the policy generation or configuration conflicts with the committed head")
	ErrPolicyIncomplete    = errors.New("only a complete full policy load can activate a higher profile generation")
)

// PolicyHead is the stored identity and snapshot, not a reconstruction using this binary's
// defaults. Revision zero means that no head exists. The validation pair may describe an earlier
// revision after a partial reread; it is usable only when ValidatedRevision equals Revision.
// A head read never refreshes that observation.
type PolicyHead struct {
	Revision            int64
	SnapshotDigest      string
	ProfileGeneration   int64
	ProfileFileDigest   string
	ConfigurationDigest string
	DescriptorVersion   int
	ValidatedRevision   int64
	ValidatedAt         time.Time
	Snapshot            json.RawMessage
}

// RevisionString is the exact base-10 revision used in JSON audit fields.
func (h PolicyHead) RevisionString() string { return strconv.FormatInt(h.Revision, 10) }

// PolicyFields are the five effective authorization fields audited for a served name. They are
// stored inside the snapshot's audited member, so an older head is never reinterpreted with a
// later binary's profiles. MaxGrant is a Go duration, with 0s meaning no cap; Judge is seconds.
type PolicyFields struct {
	Owner      string `json:"owner"`
	Tier       string `json:"tier"`
	Requesters string `json:"requesters"`
	MaxGrant   string `json:"max-grant"`
	Judge      uint32 `json:"judge"`
}

// PolicyCandidate is one complete configured observation. Base is the head read before listing
// for a full load, or the published revision on which a partial reread was built. Started belongs
// only to Full: the instant immediately before that load began listing, never its completion.
type PolicyCandidate struct {
	Base                int64
	SnapshotDigest      string
	ProfileGeneration   int64
	ProfileFileDigest   string
	ConfigurationDigest string
	DescriptorVersion   int
	Snapshot            json.RawMessage
	Full                bool
	Started             time.Time
}

// PolicyQueryer permits the same head read on a pool, a read-only transaction, or a transaction
// that already holds the head lock. A caller adds no lock unless its own operation requires one.
type PolicyQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// ReadPolicyHead reads the head and its stored identity in one statement. A database whose first
// complete load has not committed answers Revision zero, not an invented identity.
func ReadPolicyHead(ctx context.Context, q PolicyQueryer) (PolicyHead, error) {
	return readPolicyHead(ctx, q, true, "")
}

// ReadPolicyIdentity is ReadPolicyHead without the stored snapshot: the identity and the
// validation pair alone, for a reader that compares the head rather than rebuilds it (the
// broker_policy_age_seconds scrape).
func ReadPolicyIdentity(ctx context.Context, q PolicyQueryer) (PolicyHead, error) {
	return readPolicyHead(ctx, q, false, "")
}

// SharePolicyHead is ReadPolicyIdentity taking the head row for share, the first read of every
// fenced decision and release transaction (requests' fence). The share lock lets fenced
// operations run beside each other and makes CommitPolicyRevision, which locks the row for
// update, wait until each of them has committed or rolled back; it holds until q's transaction
// ends.
func SharePolicyHead(ctx context.Context, q PolicyQueryer) (PolicyHead, error) {
	return readPolicyHead(ctx, q, false, " for share of h")
}

// readPolicyHead is the one statement the three head reads make: the identity, the validation
// pair and, with snapshot, the stored snapshot, followed by lock (empty for none).
func readPolicyHead(ctx context.Context, q PolicyQueryer, snapshot bool, lock string) (PolicyHead, error) {
	var h PolicyHead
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
		from policy_head h left join policy_revisions r on r.revision=h.revision where h.singleton`+lock).Scan(dest...)
	if err != nil {
		return PolicyHead{}, err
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

// CommitPolicyRevision serializes complete observed snapshots, not provider writes. It locks the
// singleton even for the first revision, checks immutable activation identity and Base, inserts
// any new revision and its per-name policy.changed rows, and stamps only this full load's own
// observation. Any error rolls back all of them. Equal identity creates neither revision nor row.
func (s *Store) CommitPolicyRevision(ctx context.Context, candidate PolicyCandidate) (PolicyHead, error) {
	// PostgreSQL stores timestamptz at microsecond precision. Return the same observation the
	// head reader will see, including in the adoption identity emitted immediately after commit.
	candidate.Started = candidate.Started.UTC().Truncate(time.Microsecond)
	var committed PolicyHead
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var locked *int64
		if err := tx.QueryRow(ctx, `select revision from policy_head where singleton for update`).Scan(&locked); err != nil {
			return err
		}
		head, err := ReadPolicyHead(ctx, tx)
		if err != nil {
			return err
		}
		if head.Revision != 0 {
			if candidate.ProfileGeneration < head.ProfileGeneration || candidate.ProfileGeneration == head.ProfileGeneration &&
				(candidate.ProfileFileDigest != head.ProfileFileDigest || candidate.ConfigurationDigest != head.ConfigurationDigest) {
				return fmt.Errorf("%w: candidate generation=%d file=%s configuration=%s; head revision=%d generation=%d file=%s configuration=%s",
					ErrPolicyConfiguration, candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest,
					head.Revision, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest)
			}
			if candidate.ProfileGeneration > head.ProfileGeneration && !candidate.Full {
				return ErrPolicyIncomplete
			}
		} else if !candidate.Full {
			return ErrPolicyIncomplete
		}
		if candidate.Base != head.Revision {
			return ErrPolicyHeadMoved
		}
		if candidate.SnapshotDigest != head.SnapshotDigest || head.Revision == 0 {
			previous := head
			if err := tx.QueryRow(ctx, `insert into policy_revisions
				(snapshot_digest,profile_generation,profile_file_digest,configuration_digest,descriptor_version,snapshot)
				values ($1,$2,$3,$4,$5,$6) returning revision`, candidate.SnapshotDigest, candidate.ProfileGeneration,
				candidate.ProfileFileDigest, candidate.ConfigurationDigest, candidate.DescriptorVersion, candidate.Snapshot).Scan(&head.Revision); err != nil {
				return err
			}
			head.SnapshotDigest, head.ProfileGeneration, head.ProfileFileDigest = candidate.SnapshotDigest, candidate.ProfileGeneration, candidate.ProfileFileDigest
			head.ConfigurationDigest, head.DescriptorVersion, head.Snapshot = candidate.ConfigurationDigest, candidate.DescriptorVersion, candidate.Snapshot
			if previous.Revision != 0 {
				if err := writePolicyChanges(ctx, tx, previous.Snapshot, head); err != nil {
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
		return PolicyHead{}, err
	}
	return committed, nil
}

type policyFieldChange struct {
	Old any `json:"old"`
	New any `json:"new"`
}

func writePolicyChanges(ctx context.Context, tx pgx.Tx, previous json.RawMessage, head PolicyHead) error {
	var before, after struct {
		Audited map[string]PolicyFields `json:"audited"`
	}
	if err := json.Unmarshal(previous, &before); err != nil {
		return err
	}
	if err := json.Unmarshal(head.Snapshot, &after); err != nil {
		return err
	}
	names := make(map[string]struct{}, len(before.Audited)+len(after.Audited))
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
