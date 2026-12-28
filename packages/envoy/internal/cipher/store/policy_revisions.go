package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// ActivatedRevision answers the head that the activation of generation committed, without its snapshot
// and its validation, and false where no activation of it has a receipt: policy_head keeps the
// validation of the newest revision alone.
func (s *Store) ActivatedRevision(ctx context.Context, generation int64) (policyrev.Head, bool, error) {
	var h policyrev.Head
	err := s.Pool.QueryRow(ctx, `select a.revision, a.snapshot_digest, a.profile_generation, a.profile_file_digest, a.configuration_digest, r.descriptor_version
		from policy_activations a join policy_revisions r on r.revision = a.revision
		where a.profile_generation = $1`, generation).
		Scan(&h.Revision, &h.SnapshotDigest, &h.ProfileGeneration, &h.ProfileFileDigest, &h.ConfigurationDigest, &h.DescriptorVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return policyrev.Head{}, false, nil
	}
	return h, err == nil, err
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

// CommitPolicyRevision commits candidate over the head it names as Base and answers the head it
// left. It never raises the profile generation over the head's: a load, a refresh, a reread and
// a boot all come through here, and each of them answers policyrev.ErrActivationRequired for a
// candidate of a higher generation, which activates only through ActivatePolicy. The one
// exception is a database with no head at all, whose first complete load has no activation to go
// through. A policy conversion follows the same rule: over a head it commits only through
// ActivatePolicy, and the first complete load writes its own.
func (s *Store) CommitPolicyRevision(ctx context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	candidate.Started = candidate.Started.UTC().Truncate(time.Microsecond)
	var committed policyrev.Head
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		head, err := lockPolicyHead(ctx, tx)
		if err != nil {
			return err
		}
		if head.Revision != 0 {
			if !head.Admits(candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest) {
				return configurationRefusal(candidate, head)
			}
			if candidate.ProfileGeneration > head.ProfileGeneration {
				return fmt.Errorf("%w: this candidate is generation %d and the head at revision %d is generation %d",
					policyrev.ErrActivationRequired, candidate.ProfileGeneration, head.Revision, head.ProfileGeneration)
			}
			if candidate.Conversion != nil {
				return fmt.Errorf("%w: the %s conversion commits only with the activation that raises the generation", policyrev.ErrActivationRequired, candidate.Conversion.Name)
			}
		} else if !candidate.Full {
			return policyrev.ErrIncomplete
		}
		if candidate.Base != head.Revision {
			return policyrev.ErrHeadMoved
		}
		committed, err = commitRevision(ctx, tx, candidate, head)
		return err
	})
	if err != nil {
		return policyrev.Head{}, err
	}
	return committed, nil
}

// PolicyActivationChannel is the channel each committed activation notifies, with an empty
// payload, in its own transaction: a process that listens reads the head and switches at once, and
// one that misses it switches at its next beat. An image from before activations listens to the
// reread channel alone and hears nothing here.
const PolicyActivationChannel = "broker_policy_activation"

// ActivatePolicy is the one explicit authorized transaction that raises the profile generation,
// and the only caller of commitRevision with a candidate above the head. It is run by a process
// that already serves, never by a boot, a refresh, a reread or a maintenance path, and it is
// driven by request, which the apply published through the deployment's own trust boundary.
//
// The candidate must be the policy the request names, and a request for a candidate that converts must
// name the head its conversion was checked over, which it checks before it locks anything. Under
// policy_head for update it binds, in this order: the receipt of an identical request, which it
// answers without committing a second time; a request older than the committed policy or than an
// activation already committed; the head the request says was checked, where it names one; the head
// the candidate's load read; the candidate's full validation, which must be
// younger than policyrev.ValidationLimit, the bound an approval or a release is held to; and the
// inventory, which must be exactly the addresses the request names, each of them recording only
// processes that hold this very candidate, draining processes included, and one of them serving.
// Then it commits the revision and writes the receipt in the same transaction, so there is no
// raised head without the record of who asked for it; the database refuses one
// (policy_head_raise_has_receipt). The age of the validation is read once more after every write.
// Any refusal rolls the whole transaction back, and the active generation does not move.
//
// committed is true only where this call wrote the revision and the receipt, and false for a
// receipt it found. An error says nothing of a commit whose answer was lost: a repeat of the
// request, or ReadPolicyActivation, answers its receipt.
//
// The inventory it binds cannot change before the commit: it locks policy_replicas in share mode
// before it reads it, so every insert, beat and delete of a row waits for this transaction. A row
// lock would not do, since a process of an image from before RegisterPolicyReplica records itself
// by a plain beat, which takes no head lock and whose new row no row lock can cover. Such a beat
// runs once this commits, and the table's own trigger (refuse_replica_beyond_head) refuses it
// where the process can hold the new head neither as its policy nor as its candidate. An image
// from before migration 0069 records no row at all, and nothing here sees it.
//
// It never waits for that lock, since it holds the head by then, which every create, approval, reuse
// and release reads for share. Where a write to the table is under way, it gives the head back at
// once and answers policyrev.ErrActivationIncomplete, and the caller tries again. It cannot take the
// table first: a registration holds the head for share while it writes its row, so the two would
// deadlock.
func (s *Store) ActivatePolicy(ctx context.Context, request policyrev.ActivationRequest, candidate policyrev.Candidate) (receipt policyrev.ActivationReceipt, committed bool, err error) {
	none := policyrev.ActivationReceipt{}
	if request.Version != policyrev.ActivationRequestVersion {
		return none, false, fmt.Errorf("%w: its request_version is %d and this broker reads request_version %d",
			policyrev.ErrActivationRequest, request.Version, policyrev.ActivationRequestVersion)
	}
	generation, err := request.Generation()
	if err != nil {
		return none, false, err
	}
	expected, err := expectedAddresses(request)
	if err != nil {
		return none, false, err
	}
	switch strings.TrimSpace(request.ID) {
	case "":
		return none, false, fmt.Errorf("%w: its request_id is empty", policyrev.ErrActivationRequest)
	case request.ID:
	default:
		return none, false, fmt.Errorf("%w: its request_id %q begins or ends with a space, so no reader would find its receipt", policyrev.ErrActivationRequest, request.ID)
	}
	if !request.Names(candidate) {
		return none, false, fmt.Errorf("%w: it names generation %s (file %s, configuration %s); this process prepared generation %d (file %s, configuration %s)",
			policyrev.ErrActivationRequest, request.ProfileGeneration, request.ProfileFileDigest, request.ConfigurationDigest,
			candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest)
	}
	if err := request.RequireCheckedHead(candidate); err != nil {
		return none, false, err
	}
	// The request is stored as it is compared, so the first answer and every repeat's are the
	// same receipt.
	request.ProfileGeneration, request.Addresses = strconv.FormatInt(generation, 10), expected
	candidate.Started = candidate.Started.UTC().Truncate(time.Microsecond)
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		head, err := lockPolicyHead(ctx, tx)
		if err != nil {
			return err
		}
		held, found, err := readActivation(ctx, tx, request.ID)
		if err != nil {
			return err
		}
		if found {
			// The candidate's snapshot is not compared: a process whose activation lost its answer
			// loads its candidate again before it retries, and the request it retries is the same.
			if held.Request.ProfileGeneration != strconv.FormatInt(generation, 10) || held.Request.ProfileFileDigest != request.ProfileFileDigest ||
				held.Request.ConfigurationDigest != request.ConfigurationDigest || !slices.Equal(held.Request.Addresses, expected) {
				return fmt.Errorf("%w: request %s committed revision %d, generation %s (file %s, configuration %s) at %s, and this one names generation %s (file %s, configuration %s) at %s",
					policyrev.ErrActivationRequest, held.Request.ID, held.Revision, held.Request.ProfileGeneration, held.Request.ProfileFileDigest,
					held.Request.ConfigurationDigest, strings.Join(held.Request.Addresses, ", "), request.ProfileGeneration, request.ProfileFileDigest,
					request.ConfigurationDigest, strings.Join(expected, ", "))
			}
			if held.Request.CheckedHead != request.CheckedHead {
				return fmt.Errorf("%w: request %s committed revision %d checked over %s, and this one was checked over %s",
					policyrev.ErrActivationRequest, held.Request.ID, held.Revision, held.Request.CheckedHead, request.CheckedHead)
			}
			receipt = held
			return nil
		}
		// A repeat answers its receipt above whatever candidate it holds; only a commit needs a
		// complete one.
		if !candidate.Full {
			return fmt.Errorf("%w: the candidate's listing was answered from the secret store's last result, so it validates nothing", policyrev.ErrIncomplete)
		}
		if head.Revision == 0 {
			return fmt.Errorf("%w: this database holds no committed policy head to activate over", policyrev.ErrActivationRequest)
		}
		if head.ProfileGeneration >= generation {
			return fmt.Errorf("%w: the head at revision %d is generation %d and the request names generation %d",
				policyrev.ErrActivationSuperseded, head.Revision, head.ProfileGeneration, generation)
		}
		passed, err := activationPassed(ctx, tx, generation)
		if err != nil {
			return err
		}
		if passed != "" {
			return fmt.Errorf("%w: activation %s has already committed generation %d or higher", policyrev.ErrActivationSuperseded, passed, generation)
		}
		if err := request.CheckedOver(head); err != nil {
			return err
		}
		if candidate.Base != head.Revision {
			return policyrev.ErrHeadMoved
		}
		if _, err := tx.Exec(ctx, `lock table policy_replicas in share mode nowait`); err != nil {
			var refused *pgconn.PgError
			if errors.As(err, &refused) && refused.Code == "55P03" {
				return fmt.Errorf("%w: a process is writing its row", policyrev.ErrActivationIncomplete)
			}
			return err
		}
		// The age is read after the last lock, so no wait for one can carry the candidate past the
		// bound.
		if err := requireYoungValidation(ctx, tx, candidate); err != nil {
			return err
		}
		recorded, bound, waiting, _, err := activationInventory(ctx, tx, request, candidate.SnapshotDigest)
		if err != nil {
			return err
		}
		if !slices.Equal(recorded, expected) {
			return fmt.Errorf("%w: it names %s; this database records %s",
				policyrev.ErrActivationAddresses, strings.Join(expected, ", "), addressesOrNone(recorded))
		}
		if len(waiting) != 0 {
			return fmt.Errorf("%w: %s", policyrev.ErrActivationIncomplete, strings.Join(waiting, "; "))
		}
		raised, err := commitRevision(ctx, tx, candidate, head)
		if err != nil {
			return err
		}
		receipt = policyrev.ActivationReceipt{Request: request, SnapshotDigest: candidate.SnapshotDigest, Revision: raised.Revision, Processes: bound}
		committed = true
		if err := writeActivation(ctx, tx, &receipt, expected); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, PolicyActivationChannel); err != nil {
			return err
		}
		// A write above can wait too, the rows of a conversion among them, so the age is read again as
		// the last statement before the commit.
		return requireYoungValidation(ctx, tx, candidate)
	})
	if err != nil {
		return none, false, err
	}
	return receipt, committed, nil
}

// requireYoungValidation refuses, with policyrev.ErrActivationStale, a candidate whose full validation
// began policyrev.ValidationLimit ago or more on the database's clock.
func requireYoungValidation(ctx context.Context, tx pgx.Tx, candidate policyrev.Candidate) error {
	var now time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return err
	}
	if age := now.Sub(candidate.Started); age >= policyrev.ValidationLimit {
		return fmt.Errorf("%w: its listing began %s ago and the bound is %s; the process prepares the candidate again",
			policyrev.ErrActivationStale, age.Truncate(time.Second), policyrev.ValidationLimit)
	}
	return nil
}

// ReadPolicyActivation answers the receipt of the activation request id committed, and false
// where no activation of that request committed. It takes no lock and writes nothing: the
// deployment reads it to find the answer of an activation whose answer was lost.
func (s *Store) ReadPolicyActivation(ctx context.Context, id string) (policyrev.ActivationReceipt, bool, error) {
	return readActivation(ctx, s.Pool, id)
}

// headHeldIdle is how long a transaction that holds the head may send nothing before the database
// ends it. A process lost with its node closes no connection, and until the database gave its
// transaction up, each operation that shares the head would wait for it.
const headHeldIdle = "10s"

// lockPolicyHead takes the one head row for update and answers the head identity it then holds.
// Every writer of the head goes through it, so two of them never interleave.
func lockPolicyHead(ctx context.Context, tx pgx.Tx) (policyrev.Head, error) {
	if _, err := tx.Exec(ctx, `select set_config('idle_in_transaction_session_timeout', $1, true)`, headHeldIdle); err != nil {
		return policyrev.Head{}, err
	}
	var locked *int64
	if err := tx.QueryRow(ctx, `select revision from policy_head where singleton for update`).Scan(&locked); err != nil {
		return policyrev.Head{}, err
	}
	return ReadPolicyIdentity(ctx, tx)
}

// insertPolicyRevision writes candidate's revision row and moves head on to it. The head row
// itself stays where it was: the caller writes it last.
func insertPolicyRevision(ctx context.Context, tx pgx.Tx, head *policyrev.Head, candidate policyrev.Candidate) error {
	if err := tx.QueryRow(ctx, `insert into policy_revisions
		(snapshot_digest,profile_generation,profile_file_digest,configuration_digest,descriptor_version,snapshot)
		values ($1,$2,$3,$4,$5,$6) returning revision`, candidate.SnapshotDigest, candidate.ProfileGeneration,
		candidate.ProfileFileDigest, candidate.ConfigurationDigest, candidate.DescriptorVersion, candidate.Snapshot).Scan(&head.Revision); err != nil {
		return err
	}
	head.SnapshotDigest, head.ProfileGeneration, head.ProfileFileDigest = candidate.SnapshotDigest, candidate.ProfileGeneration, candidate.ProfileFileDigest
	head.ConfigurationDigest, head.DescriptorVersion, head.Snapshot = candidate.ConfigurationDigest, candidate.DescriptorVersion, candidate.Snapshot
	return nil
}

// configurationRefusal is the refusal of a candidate the head does not admit, naming both
// identities so an operator reads which of the three parts differs.
func configurationRefusal(candidate policyrev.Candidate, head policyrev.Head) error {
	return fmt.Errorf("%w: candidate generation=%d file=%s configuration=%s; head revision=%d generation=%d file=%s configuration=%s",
		policyrev.ErrConfiguration, candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest,
		head.Revision, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest)
}

// commitRevision writes candidate over head inside tx: the revision row where the snapshot
// differs from the head's or the generation rises, the rows and the record of the policy conversion
// the candidate carries, the audited changes of that revision, the head row, and the
// full-validation stamp of a complete load. It is the one body a same-generation commit
// (CommitPolicyRevision) and an activation (ActivatePolicy) share, so whatever a revision writes
// is written by both, and the caller holds the head for update and has already refused a
// candidate that may not land. A raise writes a revision whatever its snapshot, so its receipt
// never names the revision of the generation before it, and a conversion's rows and its record name
// that same revision, so no revision is activated and not converted.
func commitRevision(ctx context.Context, tx pgx.Tx, candidate policyrev.Candidate, head policyrev.Head) (policyrev.Head, error) {
	if candidate.SnapshotDigest != head.SnapshotDigest || candidate.ProfileGeneration != head.ProfileGeneration || head.Revision == 0 {
		previous := head.Revision
		if candidate.Conversion != nil {
			if candidate.Persisted == nil {
				return policyrev.Head{}, errors.New("a policy conversion needs the check of the rows it leaves")
			}
			if err := checkPolicyConversion(ctx, tx, *candidate.Conversion); err != nil {
				return policyrev.Head{}, err
			}
		}
		if err := insertPolicyRevision(ctx, tx, &head, candidate); err != nil {
			return policyrev.Head{}, err
		}
		if candidate.Conversion != nil {
			if err := writePolicyConversion(ctx, tx, previous, head.Revision, *candidate.Conversion); err != nil {
				return policyrev.Head{}, err
			}
			rows, err := ReadPolicyRows(ctx, tx, head.Revision)
			if err != nil {
				return policyrev.Head{}, err
			}
			if err := candidate.Persisted(head.Revision, rows); err != nil {
				return policyrev.Head{}, err
			}
		}
		if previous != 0 {
			var snapshot json.RawMessage
			if err := tx.QueryRow(ctx, `select snapshot from policy_revisions where revision=$1`, previous).Scan(&snapshot); err != nil {
				return policyrev.Head{}, err
			}
			if err := writePolicyChanges(ctx, tx, snapshot, head, "broker"); err != nil {
				return policyrev.Head{}, err
			}
		}
		if _, err := tx.Exec(ctx, `update policy_head set revision=$1 where singleton`, head.Revision); err != nil {
			return policyrev.Head{}, err
		}
	}
	if candidate.Full {
		if head.ValidatedRevision != head.Revision || candidate.Started.After(head.ValidatedAt) {
			head.ValidatedAt = candidate.Started
		}
		head.ValidatedRevision = head.Revision
		if _, err := tx.Exec(ctx, `update policy_head set validated_revision=$1,validated_at=$2 where singleton`, head.Revision, head.ValidatedAt); err != nil {
			return policyrev.Head{}, err
		}
	}
	return head, nil
}

// expectedAddresses is the complete set of addresses request names, sorted, and an error where
// it names none, names one twice, or names an empty address: the request carries the whole
// expected inventory, and a set that cannot be compared is no evidence of anything.
func expectedAddresses(request policyrev.ActivationRequest) ([]string, error) {
	expected := slices.Sorted(slices.Values(request.Addresses))
	if len(expected) == 0 {
		return nil, fmt.Errorf("%w: it names no address, and an activation binds the complete set of them", policyrev.ErrActivationAddresses)
	}
	for i, serves := range expected {
		if strings.TrimSpace(serves) == "" {
			return nil, fmt.Errorf("%w: it names an empty address", policyrev.ErrActivationAddresses)
		}
		if i > 0 && expected[i-1] == serves {
			return nil, fmt.Errorf("%w: it names %s twice, so the deployments it names did not render distinct origins", policyrev.ErrActivationAddresses, serves)
		}
	}
	return expected, nil
}

// addressesOrNone writes recorded for a refusal, and says so where there are none, since an
// empty inventory and an inventory that differs are different faults.
func addressesOrNone(recorded []string) string {
	if len(recorded) == 0 {
		return "no address at all"
	}
	return strings.Join(recorded, ", ")
}

// activationInventory reads the addresses this database records and every process registered at
// them, and answers the addresses, the processes that hold the candidate want names, and a line
// for each one that does not. snapshot, where it is not "", is the one snapshot of that candidate
// that counts. It takes no lock: ActivatePolicy holds policy_replicas still around it.
//
// A process holds the candidate when the candidate is what it has prepared, or already what it
// serves. Three things make it wait instead, and each of them is a process that could answer a
// request under the old policy after the head moved: a row that holds no candidate, which is
// every row an older image writes; a row that holds another one; and a row whose beat is older
// than its own live_for, which proves nothing about whether its process has stopped. Age
// disqualifies a candidate here; it retires no process. A row leaves only at its process's clean
// stop (EndPolicyReplica) or against proof that the process has exited (RetireExitedReplica), and
// no operator can take one off. An address waits too until one process of the candidate there
// serves: with only processes that drain or have not become ready, the activation would leave the
// address with nobody to answer. And it waits while its processes of the candidate were started with
// different access settings, which no digest of the candidate covers: one that an earlier roll started
// can then still allow what a later one took away. Two addresses are not compared, since two
// deployments of one policy can give different accounts access.
func activationInventory(ctx context.Context, q policyReader, want policyrev.ActivationRequest, snapshot string) (recorded []string, bound []policyrev.ActivationProcess, waiting []string, agreed string, err error) {
	generation, err := want.Generation()
	if err != nil {
		return nil, nil, nil, "", err
	}
	if err := q.QueryRow(ctx, `select coalesce(array_agg(serves order by serves), '{}') from policy_addresses`).Scan(&recorded); err != nil {
		return nil, nil, nil, "", err
	}
	// The database orders that array by its own collation, and en_US.utf8, which CI's Postgres
	// runs, orders https://a:8443 before https://a.example where Go's byte order does the
	// opposite. Both sides of the comparison that follows must be ordered the same way, or a
	// request naming exactly the recorded addresses is refused for ever.
	slices.Sort(recorded)
	rows, err := q.Query(ctx, `select process, serves, profile_generation, profile_file_digest, configuration_digest, snapshot_digest,
			prepared_generation, prepared_profile_file_digest, prepared_configuration_digest, prepared_snapshot_digest,
			serving, draining, seen_at + live_for >= clock_timestamp(), pod, access_digest
		from policy_replicas order by serves, process`)
	if err != nil {
		return nil, nil, nil, "", err
	}
	defer rows.Close()
	held, serving := map[string]bool{}, map[string]bool{}
	snapshots := map[string]string{}
	// first is the first process of the candidate at each address, which the others there must agree with.
	first := map[string]PolicyReplica{}
	for rows.Next() {
		var r PolicyReplica
		var live bool
		if err := rows.Scan(&r.Process, &r.Serves, &r.ProfileGeneration, &r.ProfileFileDigest, &r.ConfigurationDigest, &r.SnapshotDigest,
			&r.PreparedGeneration, &r.PreparedProfileFileDigest, &r.PreparedConfigurationDigest, &r.PreparedSnapshotDigest,
			&r.Serving, &r.Draining, &live, &r.Pod, &r.AccessDigest); err != nil {
			return nil, nil, nil, "", err
		}
		holds, has := heldSnapshot(r, generation, want.ProfileFileDigest, want.ConfigurationDigest, snapshot)
		switch {
		case !live:
			waiting = append(waiting, fmt.Sprintf("%s: process %s has not beaten within its own live window, and nothing here proves that it has exited, so it counts as one that can still answer",
				r.Serves, r.Process))
		case !has, snapshot != "" && holds != snapshot:
			waiting = append(waiting, fmt.Sprintf("%s: process %s serves generation=%d file=%s configuration=%s snapshot=%s and prepares %s",
				r.Serves, r.Process, r.ProfileGeneration, r.ProfileFileDigest, r.ConfigurationDigest, r.SnapshotDigest, preparedOrNone(r)))
		default:
			held[r.Serves], serving[r.Serves] = true, serving[r.Serves] || r.Serving
			snapshots[holds] = r.Process
			bound = append(bound, policyrev.ActivationProcess{Process: r.Process, Pod: r.Pod, Serves: r.Serves, SnapshotDigest: holds, AccessDigest: r.AccessDigest})
			if other, seen := first[r.Serves]; !seen {
				first[r.Serves] = r
			} else if other.AccessDigest != r.AccessDigest {
				waiting = append(waiting, fmt.Sprintf("%s: processes %s and %s were started with different access settings, so one of them can still allow what the other's settings no longer do",
					r.Serves, other.Process, r.Process))
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, "", err
	}
	for _, serves := range recorded {
		switch {
		case !held[serves]:
			waiting = append(waiting, serves+": no process of this candidate")
		case !serving[serves]:
			waiting = append(waiting, serves+": no process of this candidate serves requests there")
		}
	}
	if len(snapshots) > 1 {
		for _, digest := range slices.Sorted(maps.Keys(snapshots)) {
			waiting = append(waiting, fmt.Sprintf("process %s prepared snapshot %s, and the processes of this generation do not agree on one listing yet", snapshots[digest], digest))
		}
	}
	if len(snapshots) == 1 {
		for digest := range snapshots {
			agreed = digest
		}
	}
	slices.Sort(waiting)
	return recorded, bound, waiting, agreed, nil
}

// heldSnapshot is the snapshot digest r holds of the identity generation, file and
// configuration, and false where it holds neither. want, where it is not "", is the one snapshot
// that counts, and r holds it as the policy it serves or as its candidate. A process that has
// adopted the candidate counts by what it serves, so a repeat after a lost answer is not blocked
// by the processes that moved on, nor by one that has since prepared another load beside it.
func heldSnapshot(r PolicyReplica, generation int64, file, configuration, want string) (string, bool) {
	served := r.SnapshotDigest != "" && r.ProfileGeneration == generation && r.ProfileFileDigest == file && r.ConfigurationDigest == configuration
	prepared := r.PreparedSnapshotDigest != "" && r.PreparedGeneration == generation &&
		r.PreparedProfileFileDigest == file && r.PreparedConfigurationDigest == configuration
	switch {
	case served && (want == "" || r.SnapshotDigest == want):
		return r.SnapshotDigest, true
	case prepared && (want == "" || r.PreparedSnapshotDigest == want):
		return r.PreparedSnapshotDigest, true
	case served:
		return r.SnapshotDigest, true
	case prepared:
		return r.PreparedSnapshotDigest, true
	}
	return "", false
}

// preparedOrNone writes the candidate r has prepared, and says so where it has prepared none,
// which is what a process of an image from before preparation records.
func preparedOrNone(r PolicyReplica) string {
	if r.PreparedSnapshotDigest == "" {
		return "no candidate"
	}
	return fmt.Sprintf("generation=%d file=%s configuration=%s snapshot=%s",
		r.PreparedGeneration, r.PreparedProfileFileDigest, r.PreparedConfigurationDigest, r.PreparedSnapshotDigest)
}

// activationPassed is the request of the newest activation that committed generation or a higher
// one, and "" where none did: an older request, or a second request of a generation already
// activated, is refused against it.
func activationPassed(ctx context.Context, q PolicyQueryer, generation int64) (string, error) {
	var id string
	err := q.QueryRow(ctx, `select coalesce((select request_id from policy_activations
		where profile_generation >= $1 order by profile_generation desc, committed_at desc limit 1), '')`, generation).Scan(&id)
	return id, err
}

// readActivation is the receipt of the activation request id committed, and false where no row
// holds it.
func readActivation(ctx context.Context, q PolicyQueryer, id string) (policyrev.ActivationReceipt, bool, error) {
	var receipt policyrev.ActivationReceipt
	var generation int64
	var processes, apply []byte
	err := q.QueryRow(ctx, `select request_version, profile_generation, profile_file_digest, configuration_digest, snapshot_digest,
			revision, addresses, processes, apply, committed_at, checked_revision, checked_snapshot_digest
		from policy_activations where request_id = $1`, id).
		Scan(&receipt.Request.Version, &generation, &receipt.Request.ProfileFileDigest, &receipt.Request.ConfigurationDigest,
			&receipt.SnapshotDigest, &receipt.Revision, &receipt.Request.Addresses, &processes, &apply, &receipt.CommittedAt,
			&receipt.Request.CheckedHead.Revision, &receipt.Request.CheckedHead.SnapshotDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return policyrev.ActivationReceipt{}, false, nil
	}
	if err != nil {
		return policyrev.ActivationReceipt{}, false, err
	}
	receipt.Request.ID, receipt.Request.ProfileGeneration = id, strconv.FormatInt(generation, 10)
	if err := json.Unmarshal(processes, &receipt.Processes); err != nil {
		return policyrev.ActivationReceipt{}, false, err
	}
	if err := json.Unmarshal(apply, &receipt.Request.Apply); err != nil {
		return policyrev.ActivationReceipt{}, false, err
	}
	return receipt, true, nil
}

// writeActivation writes receipt's row in the activation's own transaction and records the
// database clock's moment of the commit in it.
func writeActivation(ctx context.Context, tx pgx.Tx, receipt *policyrev.ActivationReceipt, addresses []string) error {
	generation, err := receipt.Request.Generation()
	if err != nil {
		return err
	}
	processes, err := json.Marshal(receipt.Processes)
	if err != nil {
		return err
	}
	apply, err := json.Marshal(receipt.Request.Apply)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `insert into policy_activations
		(request_id, request_version, profile_generation, profile_file_digest, configuration_digest, snapshot_digest,
		 revision, addresses, processes, apply, committed_at, checked_revision, checked_snapshot_digest)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,clock_timestamp(),$11,$12) returning committed_at`,
		receipt.Request.ID, receipt.Request.Version, generation, receipt.Request.ProfileFileDigest, receipt.Request.ConfigurationDigest,
		receipt.SnapshotDigest, receipt.Revision, addresses, processes, apply,
		receipt.Request.CheckedHead.Revision, receipt.Request.CheckedHead.SnapshotDigest).Scan(&receipt.CommittedAt)
}

// PolicyReplica is one process's row: the policy it serves, the candidate it holds prepared
// beside it, and what it is doing. The serving identity moves when the process adopts a
// candidate the head commits, so a row is read for what the process serves now and not for what
// it started with. Prepared is empty for a process that holds no candidate, which is every
// process of an image from before preparation. Such a row refuses an activation, unless the policy it
// serves is the candidate's own (heldSnapshot). Draining marks a process that has begun its drain and still answers, so
// it still counts. RegisteredAt, SeenAt and Live are read back by PolicyAddresses and written by no
// caller. RegisteredAt is zero for a row from before the database recorded it.
type PolicyReplica struct {
	Process string
	// Pod is the name of the pod this process runs in, by which a log reader joins it to the
	// container that logged, and one of the three things RetireExitedReplica matches a row by.
	Pod string
	// ExitLock identifies the file whose lock this process holds until it exits (cmd/cipherd
	// processLock), and is empty where it holds none. Nothing can then prove that it has exited.
	ExitLock string
	// The Candidate fields are the policy this process was given as its candidate beside another of its
	// own, and are empty for none. No column holds them: RegisterPolicyReplica alone reads them.
	CandidateGeneration          int64
	CandidateProfileFileDigest   string
	CandidateConfigurationDigest string
	// AccessDigest identifies the settings this process was started with that say who may do what and
	// that no digest of the policy covers (config.Config.AccessDigest): those of the candidate it holds,
	// or of the policy it serves where it holds none.
	AccessDigest                string
	Serves                      string
	ProfileGeneration           int64
	ProfileFileDigest           string
	ConfigurationDigest         string
	SnapshotDigest              string
	PreparedGeneration          int64
	PreparedProfileFileDigest   string
	PreparedConfigurationDigest string
	PreparedSnapshotDigest      string
	PreparedAt                  time.Time
	Serving                     bool
	Draining                    bool
	LiveFor                     time.Duration
	RegisteredAt                time.Time
	SeenAt                      time.Time
	Live                        bool
}

// policyReader is a pool or a transaction: the reads of the inventory run on either.
type policyReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// replicaHeld is what a row says of its process, set from PolicyReplica.held: by each beat, and by a
// registration whose row a write with a lost answer has written already. seen_at never moves backward.
const replicaHeld = `
		profile_generation = $2, profile_file_digest = $3, configuration_digest = $4, snapshot_digest = $5,
		prepared_generation = $6, prepared_profile_file_digest = $7, prepared_configuration_digest = $8, prepared_snapshot_digest = $9,
		prepared_at = $10, serving = $11, draining = $12, live_for = $13::interval, exit_lock = $14, access_digest = $15,
		seen_at = greatest(policy_replicas.seen_at, clock_timestamp())`

const beatPolicyReplica = `update policy_replicas set` + replicaHeld + ` where process = $1`

const registerPolicyReplica = `with address as (
		insert into policy_addresses (serves, registered_at) values ($16, clock_timestamp())
		on conflict (serves) do nothing)
	insert into policy_replicas (process, profile_generation, profile_file_digest, configuration_digest, snapshot_digest,
		prepared_generation, prepared_profile_file_digest, prepared_configuration_digest, prepared_snapshot_digest, prepared_at,
		serving, draining, live_for, exit_lock, access_digest, serves, pod, seen_at)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::interval, $14, $15, $16, $17, clock_timestamp())
	on conflict (process) do update set` + replicaHeld

// held is the process and what its row says of it: $1 to $15 of beatPolicyReplica and of
// registerPolicyReplica.
func (r PolicyReplica) held() []any {
	var prepared *time.Time
	if !r.PreparedAt.IsZero() {
		at := r.PreparedAt.UTC()
		prepared = &at
	}
	return []any{r.Process, r.ProfileGeneration, r.ProfileFileDigest, r.ConfigurationDigest, r.SnapshotDigest,
		r.PreparedGeneration, r.PreparedProfileFileDigest, r.PreparedConfigurationDigest, r.PreparedSnapshotDigest,
		prepared, r.Serving, r.Draining, r.LiveFor, r.ExitLock, r.AccessDigest}
}

// ErrReplicaMissing is a beat that found no row of its process. The database answered, so it proves
// that the row is gone, where every other error of a beat proves nothing about the row.
var ErrReplicaMissing = errors.New("this process has no policy_replicas row")

// BeatPolicyReplica rewrites r's row: the policy it serves, the candidate it holds prepared and its
// state, with seen_at at the database's clock. It writes no row and no address where the row is gone,
// and answers ErrReplicaMissing: an activation that has committed since counted nothing of that
// process, so only RegisterPolicyReplica, with its checks, may let it back. A beat deletes no other
// row: a row leaves at its own process's clean stop (EndPolicyReplica) or against proof that the
// process has exited (RetireExitedReplica). A row whose process died stops being live, which
// disqualifies its candidate, and goes on refusing an activation until that proof.
func (s *Store) BeatPolicyReplica(ctx context.Context, r PolicyReplica) error {
	beaten, err := s.Pool.Exec(ctx, beatPolicyReplica, r.held()...)
	if err == nil && beaten.RowsAffected() == 0 {
		return ErrReplicaMissing
	}
	return err
}

// RegisterPolicyReplica writes the row of a process that has none, at its start or where a beat
// found the row gone, and is the one place that writes a row or an address. It runs under the
// head's share lock and answers the head that transaction read. An activation holds the same head for
// update, so a registration either lands before an activation reads the inventory or waits until it
// has committed: no process appears between the check and the commit. A row that can hold the head
// neither as its policy nor as its candidate is refused by the table's trigger
// (refuse_replica_beyond_head), and refuseOtherAccess refuses a process that was given the head's
// policy as its candidate with other access settings than were activated. No head is answered with
// either. A start ends its process on any error from here, and a process that has served ends on one
// that RegistrationRefused reports.
func (s *Store) RegisterPolicyReplica(ctx context.Context, r PolicyReplica) (policyrev.Head, error) {
	var head policyrev.Head
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		if head, err = SharePolicyHead(ctx, tx); err != nil {
			return err
		}
		if err := refuseOtherAccess(ctx, tx, head, r); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, registerPolicyReplica, append(r.held(), r.Serves, r.Pod)...)
		return err
	})
	if err != nil {
		return policyrev.Head{}, err
	}
	return head, nil
}

// RegistrationRefused reports whether err, of RegisterPolicyReplica, is the answer of a check, which
// another try gets again. A database that did not answer, or that cut the transaction short for a
// reason of its own (its connections, a conflict with another transaction, its resources, a lock, its
// operator), has checked nothing. Neither has a foreign key's check: the address was retired as this
// registration found it recorded (RetirePolicyAddress), and another try records it again.
func RegistrationRefused(err error) bool {
	var answered *pgconn.PgError
	if errors.As(err, &answered) {
		return !slices.ContainsFunc([]string{"08", "23503", "40", "53", "55P03", "57"}, func(cut string) bool { return strings.HasPrefix(answered.Code, cut) })
	}
	return errors.Is(err, policyrev.ErrCandidateAccess)
}

// refuseOtherAccess refuses r where head is of the policy that r's process was given as its candidate,
// unless the process was started with the access settings that the activation of that policy bound at
// r's address. An activation compares the settings of the processes it can see. This is for the
// process it could not: a pod of an earlier preparation that starts once the activation has committed.
// It reads the receipt by the head's policy and not by its revision, since a later revision of the
// same policy has no receipt of its own. A process whose own policy is the head's was deployed with
// its settings after the activation, and is not compared.
func refuseOtherAccess(ctx context.Context, q PolicyQueryer, head policyrev.Head, r PolicyReplica) error {
	if !head.Exactly(r.CandidateGeneration, r.CandidateProfileFileDigest, r.CandidateConfigurationDigest) {
		return nil
	}
	var activated []string
	if err := q.QueryRow(ctx, `select coalesce(array_agg(distinct coalesce(bound->>'access_digest', '')), '{}')
		from policy_activations, jsonb_array_elements(processes) as bound
		where profile_generation = $1 and profile_file_digest = $2 and configuration_digest = $3 and bound->>'serves' = $4`,
		head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest, r.Serves).Scan(&activated); err != nil {
		return err
	}
	if !slices.Equal(activated, []string{r.AccessDigest}) {
		return fmt.Errorf("%w: generation %d at %s; start it with the settings that were activated, or give it that policy as its own",
			policyrev.ErrCandidateAccess, head.ProfileGeneration, r.Serves)
	}
	return nil
}

func (s *Store) ServingSuccessor(ctx context.Context, serves string, head policyrev.Head) (bool, error) {
	var found bool
	err := s.Pool.QueryRow(ctx, `select exists (select from policy_replicas
		where serves = $1 and serving and profile_generation = $2 and profile_file_digest = $3 and configuration_digest = $4
			and seen_at + live_for >= clock_timestamp())`,
		serves, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest).Scan(&found)
	return found, err
}

// EndPolicyReplica takes off the row of the calling process, which can answer nothing any more. Its end
// is recorded as proved, so a process that may still answer must not call it.
func (s *Store) EndPolicyReplica(ctx context.Context, process string) error {
	return s.retiring(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from policy_replicas where process = $1`, process)
		return err
	})
}

// RetireExitedReplica takes off the row of r, whose process its caller has proved to have exited:
// nobody holds the lock that the row names (cmd/cipherd processLock). It takes off only the row that
// the proof is of, by process, pod and lock, and only while that row is silent, so a process that
// beats keeps its row whatever the caller found. It answers whether the row went.
func (s *Store) RetireExitedReplica(ctx context.Context, r PolicyReplica) (retired bool, err error) {
	err = s.retiring(ctx, func(tx pgx.Tx) error {
		gone, err := tx.Exec(ctx, `delete from policy_replicas where process = $1 and pod = $2 and exit_lock = $3 and exit_lock <> ''
			and seen_at + live_for < clock_timestamp()`, r.Process, r.Pod, r.ExitLock)
		retired = gone.RowsAffected() == 1
		return err
	})
	return retired && err == nil, err
}

// retiring runs retire in a transaction that holds the head for share, so no activation reads the
// inventory meanwhile, and that may delete the row of a process silent for over an hour. The table
// keeps such a row from any other delete (keep_silent_replica), since a beat of an image from
// before that rule deletes them by their age alone. The end of each row that retire deletes is recorded
// as proved (record_replica_end).
func (s *Store) retiring(ctx context.Context, retire func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select from policy_head where singleton for share`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select set_config('broker.policy_replica_retired', 'on', true)`); err != nil {
			return err
		}
		return retire(tx)
	})
}

func (s *Store) WithdrawPolicyCandidacy(ctx context.Context, process string) error {
	return s.underSharedHead(ctx, `update policy_replicas set prepared_generation = 0, prepared_profile_file_digest = '',
		prepared_configuration_digest = '', prepared_snapshot_digest = '', prepared_at = null where process = $1`, process)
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

// PolicyAddresses is every address this database records and every process registered at it,
// live or not, ordered by address, then the generation the process serves, then the process. A
// process that is not live counts for nothing an activation can use, and is reported, because an
// activation waits for it.
func (s *Store) PolicyAddresses(ctx context.Context) ([]PolicyAddress, error) {
	return readPolicyAddresses(ctx, s.Pool)
}

// PolicyInventory is what the database records of the broker's processes, read at one moment: those
// registered, and those that have ended. Between CompleteFrom and CompleteTo, on the database's clock,
// Ended names every end. CompleteFrom is zero where nothing shows that it does.
type PolicyInventory struct {
	Addresses                []PolicyAddress
	Ended                    []EndedReplica
	CompleteFrom, CompleteTo time.Time
}

// EndedReplica is one row that left policy_replicas. Proved is whether the transaction that took it off
// held proof that its process answers nothing any more: the process's own clean stop, or its free lock
// once it had exited. RegisteredAt is zero for a process that registered before the database recorded
// it, and Pod empty for one of an image from before that.
type EndedReplica struct {
	Process, Serves, Pod  string
	RegisteredAt, EndedAt time.Time
	Proved                bool
}

// PolicyInventory reads the addresses, the processes at them and the ends in one snapshot, so a process
// that ends meanwhile is in one of the two and never in neither. CompleteTo is that transaction's start,
// which is before its snapshot; the time of a statement can be after it. The record covers nothing where
// a trigger that writes it is off, or on a standby, whose snapshot can lag behind its clock.
func (s *Store) PolicyInventory(ctx context.Context) (PolicyInventory, error) {
	var inventory PolicyInventory
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var from *time.Time
		if err := tx.QueryRow(ctx, `select now(), (select complete_from from policy_replica_record
				where singleton and not pg_is_in_recovery() and (select count(*) from pg_trigger
					where tgrelid = 'policy_replicas'::regclass and tgenabled = 'A'
						and tgname in ('policy_replicas_record_end', 'policy_replicas_not_truncated')) = 2)`).
			Scan(&inventory.CompleteTo, &from); err != nil {
			return err
		}
		if from != nil {
			inventory.CompleteFrom = *from
		}
		var err error
		if inventory.Addresses, err = readPolicyAddresses(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select process, serves, pod, registered_at, ended_at, proved
			from policy_replica_ends order by ended_at, process`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ended EndedReplica
			var registeredAt *time.Time
			if err := rows.Scan(&ended.Process, &ended.Serves, &ended.Pod, &registeredAt, &ended.EndedAt, &ended.Proved); err != nil {
				return err
			}
			if registeredAt != nil {
				ended.RegisteredAt = *registeredAt
			}
			inventory.Ended = append(inventory.Ended, ended)
		}
		return rows.Err()
	})
	if err != nil {
		return PolicyInventory{}, err
	}
	return inventory, nil
}

func readPolicyAddresses(ctx context.Context, q policyReader) ([]PolicyAddress, error) {
	rows, err := q.Query(ctx, `select a.serves, r.process, r.profile_generation, r.profile_file_digest, r.configuration_digest, r.snapshot_digest,
			r.prepared_generation, r.prepared_profile_file_digest, r.prepared_configuration_digest, r.prepared_snapshot_digest, r.prepared_at,
			r.serving, r.draining, r.seen_at, r.seen_at + r.live_for >= clock_timestamp(), r.pod, r.exit_lock, r.access_digest, r.registered_at
		from policy_addresses a
		left join policy_replicas r on r.serves = a.serves
		order by a.serves, r.profile_generation, r.process`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var addresses []PolicyAddress
	for rows.Next() {
		var serves string
		var process, pod, exitLock, access, file, configuration, snapshot, preparedFile, preparedConfiguration, preparedSnapshot *string
		var generation, preparedGeneration *int64
		var preparedAt, seenAt, registeredAt *time.Time
		var serving, draining, live *bool
		if err := rows.Scan(&serves, &process, &generation, &file, &configuration, &snapshot,
			&preparedGeneration, &preparedFile, &preparedConfiguration, &preparedSnapshot, &preparedAt,
			&serving, &draining, &seenAt, &live, &pod, &exitLock, &access, &registeredAt); err != nil {
			return nil, err
		}
		if len(addresses) == 0 || addresses[len(addresses)-1].Serves != serves {
			addresses = append(addresses, PolicyAddress{Serves: serves})
		}
		if process == nil {
			continue
		}
		replica := PolicyReplica{Process: *process, Pod: *pod, ExitLock: *exitLock, AccessDigest: *access, Serves: serves, ProfileGeneration: *generation,
			ProfileFileDigest: *file, ConfigurationDigest: *configuration, SnapshotDigest: *snapshot,
			PreparedGeneration: *preparedGeneration, PreparedProfileFileDigest: *preparedFile,
			PreparedConfigurationDigest: *preparedConfiguration, PreparedSnapshotDigest: *preparedSnapshot,
			Serving: *serving, Draining: *draining, SeenAt: *seenAt, Live: *live}
		if preparedAt != nil {
			replica.PreparedAt = *preparedAt
		}
		if registeredAt != nil {
			replica.RegisteredAt = *registeredAt
		}
		last := &addresses[len(addresses)-1]
		last.Processes = append(last.Processes, replica)
	}
	return addresses, rows.Err()
}

// RetirePolicyAddress takes an address with no registered process off the inventory. It refuses one
// with any, a silent one included, since silence does not prove that its process cannot still
// answer, and the table refuses to lose such a row with its address too (0073). It answers whether
// the address went and how many processes were registered at it.
func (s *Store) RetirePolicyAddress(ctx context.Context, serves string) (retired bool, registered int, err error) {
	err = s.retiring(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select from policy_addresses where serves = $1 for update`, serves); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select count(*) from policy_replicas where serves = $1`, serves).Scan(&registered); err != nil || registered != 0 {
			return err
		}
		gone, err := tx.Exec(ctx, `delete from policy_addresses where serves = $1`, serves)
		retired = gone.RowsAffected() == 1
		return err
	})
	if err != nil {
		return false, 0, err
	}
	return retired, registered, nil
}

// PolicyPreparedFor answers whether every process at every address request names holds a
// candidate of its identity, the snapshot they agree on, and a line for each process or address
// that is not ready. It takes no lock and writes nothing: the deployment reads it to prove both
// deployments support the candidate before it publishes the request. A recorded inventory that
// is not the one the request names is itself a refusal, and so is an empty one, where no process
// shows that it holds the candidate.
func (s *Store) PolicyPreparedFor(ctx context.Context, request policyrev.ActivationRequest) (ready bool, snapshot string, waiting []string, err error) {
	expected, err := expectedAddresses(request)
	if err != nil {
		return false, "", nil, err
	}
	recorded, bound, waiting, agreed, err := activationInventory(ctx, s.Pool, request, "")
	if err != nil {
		return false, "", nil, err
	}
	if !slices.Equal(recorded, expected) {
		waiting = append(waiting, fmt.Sprintf("the request names %s; this database records %s",
			strings.Join(expected, ", "), addressesOrNone(recorded)))
		slices.Sort(waiting)
	}
	return len(waiting) == 0 && len(bound) > 0 && agreed != "", agreed, waiting, nil
}

type policyFieldChange struct {
	Old any `json:"old"`
	New any `json:"new"`
}

// actor is who the row records: "broker" for a load, which no person made, and the login of the
// person who confirmed a change, which is the actor writePolicyItems records for that same change
// (change.Author), so one change's two kinds of row name one actor.
func writePolicyChanges(ctx context.Context, tx pgx.Tx, previous json.RawMessage, head policyrev.Head, actor string) error {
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
		if _, err := tx.Exec(ctx, `insert into audit(kind,actor,detail) values('policy.changed',$1,$2)`, actor, detail); err != nil {
			return err
		}
	}
	return nil
}
