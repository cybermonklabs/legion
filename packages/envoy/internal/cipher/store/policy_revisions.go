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

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

type PolicyQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (s *Store) PolicyHead(ctx context.Context) (policyrev.Head, error) {
	return ReadPolicyHead(ctx, s.Pool)
}

func (s *Store) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	return ReadPolicyIdentity(ctx, s.Pool)
}

// PolicyIdentityBeside is PolicyIdentity over the connections for short reads.
func (s *Store) PolicyIdentityBeside(ctx context.Context) (policyrev.Head, error) {
	return ReadPolicyIdentity(ctx, s.PoolFor(oauthstore.WithShortReads(ctx)))
}

func ReadPolicyHead(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	return readPolicyHead(ctx, q, true)
}

func ReadPolicyIdentity(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	return readPolicyHead(ctx, q, false)
}

func SharePolicyHead(ctx context.Context, q PolicyQueryer) (policyrev.Head, error) {
	if err := q.QueryRow(ctx, `select 1 from policy_head where singleton for share`).Scan(new(int)); err != nil {
		return policyrev.Head{}, err
	}
	return ReadPolicyIdentity(ctx, q)
}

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

func (s *Store) CommitPolicyRevision(ctx context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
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
			waiting, err := activationWaiting(ctx, tx, candidate)
			if err != nil {
				return err
			}
			if len(waiting) != 0 {
				return fmt.Errorf("%w: generation %d over the head's %d waits at %s, which has no live process ready to serve its snapshot",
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
			if err := writeOneLiveTokenTags(ctx, tx, candidate.OneLiveTokenTags, head.Revision); err != nil {
				return err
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

type PolicyReplica struct {
	Process             string
	Serves              string
	ProfileGeneration   int64
	ProfileFileDigest   string
	ConfigurationDigest string
	SnapshotDigest      string
	Serving             bool
	LiveFor             time.Duration
}

func (s *Store) BeatPolicyReplica(ctx context.Context, r PolicyReplica) error {
	_, err := s.Pool.Exec(ctx, `with address as (
			insert into policy_addresses (serves, registered_at) values ($2, clock_timestamp())
			on conflict (serves) do nothing),
		beat as (
			insert into policy_replicas (process, serves, profile_generation, profile_file_digest, configuration_digest, snapshot_digest, serving, seen_at, live_for)
			values ($1, $2, $3, $4, $5, $6, $7, clock_timestamp(), $8::interval)
			on conflict (process) do update set
				snapshot_digest = excluded.snapshot_digest,
				serving = excluded.serving,
				seen_at = greatest(policy_replicas.seen_at, excluded.seen_at),
				live_for = excluded.live_for)
		delete from policy_replicas where process <> $1 and seen_at + live_for < clock_timestamp() - interval '1 hour'`,
		r.Process, r.Serves, r.ProfileGeneration, r.ProfileFileDigest, r.ConfigurationDigest, r.SnapshotDigest, r.Serving, r.LiveFor)
	return err
}

func (s *Store) ServingSuccessor(ctx context.Context, serves string, head policyrev.Head) (bool, error) {
	var found bool
	err := s.Pool.QueryRow(ctx, `select exists (select from policy_replicas
		where serves = $1 and serving and profile_generation = $2 and profile_file_digest = $3 and configuration_digest = $4
			and seen_at + live_for >= clock_timestamp())`,
		serves, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest).Scan(&found)
	return found, err
}

func (s *Store) EndPolicyReplica(ctx context.Context, process string) error {
	return s.underSharedHead(ctx, `delete from policy_replicas where process = $1`, process)
}

func (s *Store) WithdrawPolicyCandidacy(ctx context.Context, process string) error {
	return s.underSharedHead(ctx, `update policy_replicas set snapshot_digest = '' where process = $1`, process)
}

func (s *Store) underSharedHead(ctx context.Context, statement string, args ...any) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select from policy_head where singleton for share`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, args...)
		return err
	})
}

type PolicyAddress struct {
	Serves    string
	Processes []PolicyReplica
}

func (s *Store) PolicyAddresses(ctx context.Context) ([]PolicyAddress, error) {
	rows, err := s.Pool.Query(ctx, `select a.serves, r.process, r.profile_generation, r.profile_file_digest, r.configuration_digest, r.snapshot_digest, r.serving
		from policy_addresses a
		left join policy_replicas r on r.serves = a.serves and r.seen_at + r.live_for >= clock_timestamp()
		order by a.serves, r.profile_generation, r.process`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var addresses []PolicyAddress
	for rows.Next() {
		var serves string
		var process, file, configuration, snapshot *string
		var generation *int64
		var serving *bool
		if err := rows.Scan(&serves, &process, &generation, &file, &configuration, &snapshot, &serving); err != nil {
			return nil, err
		}
		if len(addresses) == 0 || addresses[len(addresses)-1].Serves != serves {
			addresses = append(addresses, PolicyAddress{Serves: serves})
		}
		if process != nil {
			last := &addresses[len(addresses)-1]
			last.Processes = append(last.Processes, PolicyReplica{Process: *process, Serves: serves, ProfileGeneration: *generation,
				ProfileFileDigest: *file, ConfigurationDigest: *configuration, SnapshotDigest: *snapshot, Serving: *serving})
		}
	}
	return addresses, rows.Err()
}

func (s *Store) RetirePolicyAddress(ctx context.Context, serves string, force bool) (retired bool, live int, err error) {
	err = s.Pool.QueryRow(ctx, `with alive as (
			select count(*) as n from policy_replicas where serves = $1 and seen_at + live_for >= clock_timestamp()),
		retired as (
			delete from policy_addresses where serves = $1 and ($2 or (select n from alive) = 0) returning serves)
		select exists (select from retired), (select n from alive)`, serves, force).Scan(&retired, &live)
	return retired, live, err
}

func (s *Store) ActivationWaiting(ctx context.Context, candidate policyrev.Candidate) ([]string, error) {
	head, err := ReadPolicyIdentity(ctx, s.Pool)
	if err != nil {
		return nil, err
	}
	if head.Revision == 0 || head.ProfileGeneration >= candidate.ProfileGeneration {
		return nil, nil
	}
	return activationWaiting(ctx, s.Pool, candidate)
}

func activationWaiting(ctx context.Context, q PolicyQueryer, candidate policyrev.Candidate) ([]string, error) {
	var waiting []string
	err := q.QueryRow(ctx, `select coalesce(array_agg(a.serves order by a.serves), '{}')
		from policy_addresses a
		where not exists (select from policy_replicas r
			where r.serves = a.serves and r.profile_generation = $1
				and r.profile_file_digest = $2 and r.configuration_digest = $3 and r.snapshot_digest = $4
				and r.seen_at + r.live_for >= clock_timestamp())`,
		candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest, candidate.SnapshotDigest).Scan(&waiting)
	return waiting, err
}

// writeOneLiveTokenTags records revision against each stored secret whose one-live-token tag
// differs from the one recorded, a secret that has never carried the tag recording nothing
// (the table's migration states the rows). tags holds the secrets revision lists, so one it does
// not list keeps its row. The caller holds the policy head for update.
func writeOneLiveTokenTags(ctx context.Context, tx pgx.Tx, tags map[string]*string, revision int64) error {
	secrets := slices.Sorted(maps.Keys(tags))
	values := make([]*string, len(secrets))
	for i, secret := range secrets {
		values[i] = tags[secret]
	}
	_, err := tx.Exec(ctx, `insert into one_live_token_tags (secret, tag, revision)
		select v.secret, v.tag, $3 from unnest($1::text[], $2::text[]) as v(secret, tag)
		where v.tag is not null or exists (select from one_live_token_tags t where t.secret = v.secret)
		on conflict (secret) do update set tag = excluded.tag, revision = excluded.revision
		where one_live_token_tags.tag is distinct from excluded.tag`, secrets, values, revision)
	return err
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
