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

// PolicyReplica is one broker process's row of policy_replicas (migration 0069): Process, the id
// it drew at its start; Serves, the address callers reach it at, the origin of its
// BROKER_PUBLIC_URL; the profile generation, profile-file digest and configuration digest of its
// immutable profile file and configuration; SnapshotDigest, the snapshot digest of the complete
// load it holds ready or serves; Serving, whether it serves its API yet; and LiveFor, how long
// after a beat its row still counts.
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

// BeatPolicyReplica records r.Serves in policy_addresses where it is not there yet, writes r's row
// as of now, by the database's clock, never moving seen_at backward and taking r's snapshot digest
// and serving, and deletes every other row an hour past its own live_for, which a process that died
// leaves. r's own row is left out of that delete, which one statement could not both update and
// delete with a defined outcome, so a beat after a long run of failed ones writes the row again.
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

// ServingSuccessor reports whether serves has a live row, serving, of head's generation, profile
// file and configuration: a process there that decides under head and takes traffic, so a process
// at serves that head has left behind may leave readiness without leaving serves with no ready
// process.
func (s *Store) ServingSuccessor(ctx context.Context, serves string, head policyrev.Head) (bool, error) {
	var found bool
	err := s.Pool.QueryRow(ctx, `select exists (select from policy_replicas
		where serves = $1 and serving and profile_generation = $2 and profile_file_digest = $3 and configuration_digest = $4
			and seen_at + live_for >= clock_timestamp())`,
		serves, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest).Scan(&found)
	return found, err
}

// EndPolicyReplica deletes process's row: a process that stops counts at its address no longer.
// Its address stays in policy_addresses. It holds the head as WithdrawPolicyCandidacy does.
func (s *Store) EndPolicyReplica(ctx context.Context, process string) error {
	return s.underSharedHead(ctx, `delete from policy_replicas where process = $1`, process)
}

// WithdrawPolicyCandidacy clears the snapshot process's row offers, so no commit counts the row
// toward any snapshot until the process offers one again (BeatPolicyReplica). It takes the policy
// head for share first, as a fenced operation does: it waits for a commit under way, which may
// count the offer and has landed once this returns, and no commit that begins after it counts the
// offer.
func (s *Store) WithdrawPolicyCandidacy(ctx context.Context, process string) error {
	return s.underSharedHead(ctx, `update policy_replicas set snapshot_digest = '' where process = $1`, process)
}

// underSharedHead runs statement with args in a transaction that holds the policy head for share
// first, at READ COMMITTED.
func (s *Store) underSharedHead(ctx context.Context, statement string, args ...any) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select from policy_head where singleton for share`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, args...)
		return err
	})
}

// PolicyAddress is one address of policy_addresses and the live processes at it, as
// PolicyAddresses reads them: Processes holds each live row's process, generation, digests and
// serving, with no LiveFor.
type PolicyAddress struct {
	Serves    string
	Processes []PolicyReplica
}

// PolicyAddresses reads every address of policy_addresses, in order, with its live rows, ordered by
// generation and then process.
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

// RetirePolicyAddress deletes serves from policy_addresses, and its rows with it, so a commit of a
// higher generation waits there no longer, and reports whether it did and how many live processes
// serves had. An address with a live process is left as it is unless force is set, since its
// process records it again only at its next beat and a commit in between would leave that process
// behind the head.
func (s *Store) RetirePolicyAddress(ctx context.Context, serves string, force bool) (retired bool, live int, err error) {
	err = s.Pool.QueryRow(ctx, `with alive as (
			select count(*) as n from policy_replicas where serves = $1 and seen_at + live_for >= clock_timestamp()),
		retired as (
			delete from policy_addresses where serves = $1 and ($2 or (select n from alive) = 0) returning serves)
		select exists (select from retired), (select n from alive)`, serves, force).Scan(&retired, &live)
	return retired, live, err
}

// ActivationWaiting answers the addresses a commit of candidate would wait at now
// (activationWaiting), and none once the head is at candidate's generation or later, or there is
// no head: no such commit activates a generation then. It reads the head and the rows apart, on
// the store's pool; the commit itself asks again under the head's lock. Of candidate it reads the
// generation and the three digests alone.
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

// activationWaiting answers, in order, each address of policy_addresses with no live
// policy_replicas row of candidate's generation, profile-file digest, configuration digest and
// snapshot digest: a head of candidate would leave every process still serving there unable to
// decide, with no process there holding that very snapshot ready to take over without another read
// of the secret store. A row is live while seen_at + live_for is not past, by the database's clock.
// Whether the address still has a live process of a lower generation does not matter: a process
// whose row aged out may still be serving.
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
