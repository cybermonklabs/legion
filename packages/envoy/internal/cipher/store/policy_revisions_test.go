package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func revisionCandidate(t *testing.T, base int64, digest string, full bool, start time.Time, names map[string]policyrev.Fields) policyrev.Candidate {
	t.Helper()
	snapshot, err := json.Marshal(struct {
		Audited map[string]policyrev.Fields `json:"audited"`
	}{names})
	if err != nil {
		t.Fatal(err)
	}
	return policyrev.Candidate{Base: base, SnapshotDigest: digest, ConfigurationDigest: "configuration", DescriptorVersion: 1, Snapshot: snapshot, Full: full, Started: start}
}

func TestPolicyChangedReadsThroughTheGrantLog(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	old := policyrev.Fields{Owner: "ada@example.com", Tier: "agent", MaxGrant: "1h"}
	first, err := st.CommitPolicyRevision(t.Context(), revisionCandidate(t, 0, "first", true, start, map[string]policyrev.Fields{"KEY": old}))
	if err != nil {
		t.Fatal(err)
	}
	changed := old
	changed.Owner, changed.Tier, changed.MaxGrant = "bob@example.com", "human", "30m"
	head, err := st.CommitPolicyRevision(t.Context(), revisionCandidate(t, first.Revision, "second", true, start.Add(time.Minute), map[string]policyrev.Fields{"KEY": changed}))
	if err != nil {
		t.Fatal(err)
	}
	events, err := store.ReadGrantLog(t.Context(), st.Pool, store.GrantLogQuery{Since: time.Unix(0, 0), Until: time.Now().Add(time.Hour), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("change rows = %d, want one: %+v", len(events), events)
	}
	ev := events[0]
	if ev.Kind != "policy.changed" || ev.Actor != "broker" || ev.EnrollmentID != "" || ev.Session != (store.GrantLogSession{}) {
		t.Fatalf("grant-log identity = %+v", ev)
	}
	var detail struct {
		Revision string                            `json:"policy_revision"`
		Name     string                            `json:"name"`
		Changes  map[string]struct{ Old, New any } `json:"changes"`
	}
	if err := json.Unmarshal(ev.Raw, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Name != "KEY" || detail.Revision != head.RevisionString() || len(detail.Changes) != 3 || detail.Changes["owner"].Old != old.Owner || detail.Changes["tier"].New != changed.Tier || detail.Changes["max-grant"].New != changed.MaxGrant {
		t.Fatalf("change detail = %s", ev.Raw)
	}
}

func TestPolicyRevisionTransactionHoldsItsInvariants(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"head_moved", "generation_decreased", "file_conflict", "configuration_conflict", "higher_generation", "partial_generation", "unchanged", "failed_insert"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
			candidate := revisionCandidate(t, 0, "first", true, start, nil)
			candidate.ProfileGeneration, candidate.ProfileFileDigest = 2, "file"
			first, err := st.CommitPolicyRevision(t.Context(), candidate)
			if err != nil {
				t.Fatal(err)
			}
			candidate.Base, candidate.SnapshotDigest, candidate.Started = first.Revision, "second", start.Add(time.Minute)
			var want error
			switch name {
			case "head_moved":
				candidate.Base = 0
				want = policyrev.ErrHeadMoved
			case "generation_decreased":
				candidate.ProfileGeneration--
				want = policyrev.ErrConfiguration
			case "file_conflict":
				candidate.ProfileFileDigest = "another"
				want = policyrev.ErrConfiguration
			case "configuration_conflict":
				candidate.ConfigurationDigest = "another"
				want = policyrev.ErrConfiguration
			case "higher_generation":
				candidate.ProfileGeneration++
				want = policyrev.ErrActivationRequired
			case "partial_generation":
				candidate.ProfileGeneration++
				candidate.Full = false
				want = policyrev.ErrActivationRequired
			case "unchanged":
				candidate.SnapshotDigest = first.SnapshotDigest
			case "failed_insert":
				storetest.RejectRevisions(t, st)
			}
			_, err = st.CommitPolicyRevision(t.Context(), candidate)
			if name == "failed_insert" {
				if err == nil {
					t.Fatal("failed insert committed")
				}
			} else if !errors.Is(err, want) {
				t.Fatalf("commit error = %v, want %v", err, want)
			}
			head, err := store.ReadPolicyHead(t.Context(), st.Pool)
			if err != nil {
				t.Fatal(err)
			}
			var revisions, changes int
			if err := st.Pool.QueryRow(t.Context(), `select (select count(*) from policy_revisions), (select count(*) from audit where kind='policy.changed')`).Scan(&revisions, &changes); err != nil {
				t.Fatal(err)
			}
			if head.Revision != first.Revision || revisions != 1 || changes != 0 {
				t.Fatalf("head/revisions/changes = %d/%d/%d", head.Revision, revisions, changes)
			}
			wantTime := start
			if name == "unchanged" {
				wantTime = candidate.Started
			}
			if head.ValidatedRevision != first.Revision || !head.ValidatedAt.Equal(wantTime) {
				t.Fatalf("observation = %d %s, want %d %s", head.ValidatedRevision, head.ValidatedAt, first.Revision, wantTime)
			}
		})
	}
}

func TestAPartialFirstLoadCommitsNoHead(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	candidate := revisionCandidate(t, 0, "first", false, time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), nil)
	candidate.ProfileGeneration, candidate.ProfileFileDigest = 2, "file"
	empty := readPolicyRows(t, st)
	if empty.head.Revision != 0 {
		t.Fatalf("control: a new database has a head at revision %d; want none", empty.head.Revision)
	}
	if head, err := st.CommitPolicyRevision(t.Context(), candidate); !errors.Is(err, policyrev.ErrIncomplete) {
		t.Fatalf("commit of a partial first load = %+v, %v; want %v", head, err, policyrev.ErrIncomplete)
	}
	requireUnmoved(t, st, empty)
	candidate.Full = true
	if head, err := st.CommitPolicyRevision(t.Context(), candidate); err != nil || head.Revision == 0 || head.ProfileGeneration != candidate.ProfileGeneration {
		t.Fatalf("commit of a complete first load of generation %d = %+v, %v; want it committed with no activation", candidate.ProfileGeneration, head, err)
	}
}

// policyRows is what a commit or an activation of the policy moves: the head, and how many
// revisions, activation receipts and audited changes the database holds.
type policyRows struct {
	head                            policyrev.Head
	revisions, activations, changes int
}

func readPolicyRows(t *testing.T, st *store.Store) policyRows {
	t.Helper()
	head, err := st.PolicyIdentity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rows := policyRows{head: head}
	if err := st.Pool.QueryRow(t.Context(), `select (select count(*) from policy_revisions), (select count(*) from policy_activations),
		(select count(*) from audit where kind='policy.changed')`).Scan(&rows.revisions, &rows.activations, &rows.changes); err != nil {
		t.Fatal(err)
	}
	return rows
}

func requireUnmoved(t *testing.T, st *store.Store, before policyRows) {
	t.Helper()
	if after := readPolicyRows(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("the policy moved from %+v to %+v; want it unmoved", before, after)
	}
}

// activation is a database whose head is at generation 1, with the candidate of generation 2 over
// that head and the request that activates it. newActivation answers one that is ready:
// ActivatePolicy succeeds on it as it stands, so a test that changes one thing and meets a
// refusal met it for that thing.
type activation struct {
	st        *store.Store
	first     policyrev.Head
	candidate policyrev.Candidate
	request   policyrev.ActivationRequest
}

func newActivation(t *testing.T) *activation {
	t.Helper()
	a := &activation{}
	a.open(t, 1, "one")
	a.register(t)
	return a
}

// open puts a on a new database whose head is a complete load of generation, with no process
// registered. The loads are dated by the database's clock, which is the clock an activation reads
// a validation's age on.
func (a *activation) open(t *testing.T, generation int64, file string) {
	t.Helper()
	a.st = storetest.Open(t)
	var now time.Time
	if err := a.st.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	first := revisionCandidate(t, 0, "first", true, now.Add(-time.Minute), nil)
	first.ProfileGeneration, first.ProfileFileDigest = generation, file
	head, err := a.st.CommitPolicyRevision(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	a.first = head
	a.candidate = revisionCandidate(t, head.Revision, "second", true, now, map[string]policyrev.Fields{"KEY": {Owner: "ada@example.com", Tier: "agent"}})
	a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest = 2, "two"
	a.request = policyrev.ActivationRequest{
		Version:             policyrev.ActivationRequestVersion,
		ID:                  "request-two",
		ProfileGeneration:   "2",
		ProfileFileDigest:   "two",
		ConfigurationDigest: a.candidate.ConfigurationDigest,
		Addresses:           []string{"https://a", "https://b"},
		Apply:               policyrev.ActivationApply{Repository: "example/deploy", Commit: "c0ffee", WorkflowRun: "71", Attempt: "1"},
	}
}

func (a *activation) register(t *testing.T) {
	t.Helper()
	beatReplicas(t, a.st, a.prepared("a-1", "https://a"), a.prepared("b-1", "https://b"))
}

// old is a process that serves the head and holds no candidate, which is every process of an image
// from before preparation.
func (a *activation) old(process, serves string) store.PolicyReplica {
	return store.PolicyReplica{
		Process:             process,
		Pod:                 "pod-of-" + process,
		Serves:              serves,
		ProfileGeneration:   a.first.ProfileGeneration,
		ProfileFileDigest:   a.first.ProfileFileDigest,
		ConfigurationDigest: a.first.ConfigurationDigest,
		SnapshotDigest:      a.first.SnapshotDigest,
		Serving:             true,
		LiveFor:             time.Hour,
	}
}

// prepared is a process that serves the head and holds the candidate beside it.
func (a *activation) prepared(process, serves string) store.PolicyReplica {
	r := a.old(process, serves)
	r.PreparedGeneration, r.PreparedProfileFileDigest = a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest
	r.PreparedConfigurationDigest, r.PreparedSnapshotDigest = a.candidate.ConfigurationDigest, a.candidate.SnapshotDigest
	r.PreparedAt = a.candidate.Started
	return r
}

// adopted is a process that serves the candidate and holds nothing beside it.
func (a *activation) adopted(process, serves string) store.PolicyReplica {
	r := a.old(process, serves)
	r.ProfileGeneration, r.ProfileFileDigest = a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest
	r.ConfigurationDigest, r.SnapshotDigest = a.candidate.ConfigurationDigest, a.candidate.SnapshotDigest
	return r
}

// activate is the first activation of a's request, which commits it.
func (a *activation) activate(t *testing.T) policyrev.ActivationReceipt {
	t.Helper()
	receipt, committed, err := a.st.ActivatePolicy(t.Context(), a.request, a.candidate)
	if err != nil || !committed {
		t.Fatalf("ActivatePolicy: committed %t, %v; want it to commit", committed, err)
	}
	return receipt
}

type activated struct {
	receipt   policyrev.ActivationReceipt
	committed bool
	err       error
}

// start runs the activation through st, which may be another pool of the same database, for a test
// that makes it wait.
func (a *activation) start(t *testing.T, st *store.Store) <-chan activated {
	t.Helper()
	ctx := t.Context()
	answered := make(chan activated, 1)
	go func() {
		var got activated
		got.receipt, got.committed, got.err = st.ActivatePolicy(ctx, a.request, a.candidate)
		answered <- got
	}()
	return answered
}

// startHeldAtItsReceipt runs the activation and answers once it waits at its last write, with the
// head and the inventory locked and the revision written: the holder has inserted a receipt of the
// same request and not ended. The activation commits when the holder rolls back, and its receipt
// is refused when the holder commits.
func (a *activation) startHeldAtItsReceipt(t *testing.T) (holder pgx.Tx, answered <-chan activated) {
	t.Helper()
	holder = holding(t, a.st, `insert into policy_activations
		(request_id, request_version, profile_generation, profile_file_digest, configuration_digest, snapshot_digest,
		 revision, addresses, processes, apply, committed_at)
		values ($1, 1, 1, 'one', 'configuration', 'first', $2, '{https://a}', '[]', '{}', clock_timestamp())`, a.request.ID, a.first.Revision)
	answered = a.start(t, a.st)
	storetest.AwaitLockWaiters(t, a.st.Pool, holder, 1)
	return holder, answered
}

// beatReplicas beats each of replicas, and registers one that has no row, as its process does.
func beatReplicas(t *testing.T, st *store.Store, replicas ...store.PolicyReplica) {
	t.Helper()
	for _, r := range replicas {
		err := st.BeatPolicyReplica(t.Context(), r)
		if errors.Is(err, store.ErrReplicaMissing) {
			_, err = st.RegisterPolicyReplica(t.Context(), r)
		}
		if err != nil {
			t.Fatalf("beat %s: %v", r.Process, err)
		}
	}
}

// silenceReplica puts process's last beat past its own live_for, as a process that died or hangs
// leaves it.
func silenceReplica(t *testing.T, st *store.Store, process string) {
	t.Helper()
	silenceReplicaPast(t, st, process, time.Second)
}

func silenceReplicaPast(t *testing.T, st *store.Store, process string, past time.Duration) {
	t.Helper()
	tag, err := st.Pool.Exec(t.Context(), `update policy_replicas set seen_at = seen_at - live_for - $2::interval where process = $1`, process, past)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the beat of %s: %d rows, %v; want 1", process, tag.RowsAffected(), err)
	}
}

// registered is every process the database records, in process order, as an activation of snapshot
// binds it.
func registered(t *testing.T, st *store.Store, snapshot string) []policyrev.ActivationProcess {
	t.Helper()
	rows, err := st.Pool.Query(t.Context(), `select process, pod, serves, $1::text, access_digest from policy_replicas order by process collate "C"`, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	processes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[policyrev.ActivationProcess])
	if err != nil {
		t.Fatal(err)
	}
	return processes
}

func isRegistered(t *testing.T, st *store.Store, process string) bool {
	t.Helper()
	return slices.ContainsFunc(registered(t, st, ""), func(p policyrev.ActivationProcess) bool { return p.Process == process })
}

// holding is an open transaction that has run statement, so what it locked stays locked until it
// ends.
func holding(t *testing.T, st *store.Store, statement string, args ...any) pgx.Tx {
	t.Helper()
	holder, err := st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the locks: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return holder
}

func inUTC(receipt policyrev.ActivationReceipt) policyrev.ActivationReceipt {
	receipt.CommittedAt = receipt.CommittedAt.UTC()
	return receipt
}

// The older statements are those of the image from before activations, copied from its
// store/policy_revisions.go (git show 7e8390595397:packages/envoy/internal/cipher/store/policy_revisions.go).
// That image runs against this database while a deployment rolls, so the schema alone must hold it.

// olderBeat is that image's BeatPolicyReplica.
const olderBeat = `with address as (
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
		delete from policy_replicas where process <> $1 and seen_at + live_for < clock_timestamp() - interval '1 hour'`

func olderBeatArgs(r store.PolicyReplica) []any {
	return []any{r.Process, r.Serves, r.ProfileGeneration, r.ProfileFileDigest, r.ConfigurationDigest, r.SnapshotDigest, r.Serving, r.LiveFor}
}

// olderStop is that image's EndPolicyReplica.
const olderStop = `delete from policy_replicas where process = $1`

// olderRetire is that image's RetirePolicyAddress.
const olderRetire = `with alive as (
			select count(*) as n from policy_replicas where serves = $1 and seen_at + live_for >= clock_timestamp()),
		retired as (
			delete from policy_addresses where serves = $1 and ($2 or (select n from alive) = 0) returning serves)
		select exists (select from retired), (select n from alive)`

// olderWaiting is that image's activationWaiting: the addresses its commit of a higher generation
// waits at.
const olderWaiting = `select coalesce(array_agg(a.serves order by a.serves), '{}')
		from policy_addresses a
		where not exists (select from policy_replicas r
			where r.serves = a.serves and r.profile_generation = $1
				and r.profile_file_digest = $2 and r.configuration_digest = $3 and r.snapshot_digest = $4
				and r.seen_at + r.live_for >= clock_timestamp())`

// olderCommit is the statements of that image's CommitPolicyRevision, without the checks it makes
// in Go and the audit rows it writes.
func olderCommit(ctx context.Context, st *store.Store, candidate policyrev.Candidate) error {
	return pgx.BeginTxFunc(ctx, st.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var locked *int64
		if err := tx.QueryRow(ctx, `select revision from policy_head where singleton for update`).Scan(&locked); err != nil {
			return err
		}
		var revision int64
		if err := tx.QueryRow(ctx, `insert into policy_revisions
				(snapshot_digest,profile_generation,profile_file_digest,configuration_digest,descriptor_version,snapshot)
				values ($1,$2,$3,$4,$5,$6) returning revision`, candidate.SnapshotDigest, candidate.ProfileGeneration,
			candidate.ProfileFileDigest, candidate.ConfigurationDigest, candidate.DescriptorVersion, candidate.Snapshot).Scan(&revision); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update policy_head set revision=$1 where singleton`, revision); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update policy_head set validated_revision=$1,validated_at=$2 where singleton`, revision, candidate.Started)
		return err
	})
}

func TestACommitNeverRaisesTheGenerationEvenWithEveryProcessHoldingIt(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	before := readPolicyRows(t, a.st)
	if head, err := a.st.CommitPolicyRevision(t.Context(), a.candidate); !errors.Is(err, policyrev.ErrActivationRequired) {
		t.Fatalf("commit of generation %d over generation %d = %+v, %v; want %v", a.candidate.ProfileGeneration, a.first.ProfileGeneration, head, err, policyrev.ErrActivationRequired)
	}
	requireUnmoved(t, a.st, before)
	a.activate(t)
}

func TestAnActivationRefusesAndLeavesThePolicyUnmoved(t *testing.T) {
	t.Parallel()
	preparedAtB := func(change func(*store.PolicyReplica)) func(*testing.T, *activation) {
		return func(t *testing.T, a *activation) {
			t.Helper()
			r := a.prepared("b-1", "https://b")
			change(&r)
			beatReplicas(t, a.st, r)
		}
	}
	// says is what the refusal must name, and lags every process it must name: it names no other
	// registered process.
	for _, row := range []struct {
		name       string
		want       error
		says, lags []string
		with       func(*testing.T, *activation)
	}{
		{name: "request_of_another_version", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.Version++
		}},
		{name: "request_with_no_id", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ID = ""
		}},
		{name: "request_id_that_begins_with_a_space", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ID = " request-two"
		}},
		{name: "request_id_that_ends_with_a_space", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ID = "request-two "
		}},
		{name: "generation_not_decimal", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ProfileGeneration = "0x2"
		}},
		{name: "generation_not_whole", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ProfileGeneration = "2.0"
		}},
		{name: "generation_zero", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ProfileGeneration, a.candidate.ProfileGeneration = "0", 0
		}},
		{name: "another_generation_than_the_candidate", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ProfileGeneration = "3"
		}},
		{name: "another_file_than_the_candidate", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ProfileFileDigest = "other"
		}},
		{name: "another_configuration_than_the_candidate", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ConfigurationDigest = "other"
		}},
		{name: "no_committed_head", want: policyrev.ErrActivationRequest, with: func(t *testing.T, a *activation) {
			a.st, a.candidate.Base = storetest.Open(t), 0
			a.register(t)
		}},
		{name: "id_of_an_activation_of_another_generation", want: policyrev.ErrActivationRequest, with: func(t *testing.T, a *activation) {
			a.activate(t)
			a.request.ProfileGeneration, a.candidate.ProfileGeneration = "3", 3
		}},
		{name: "id_of_an_activation_of_another_file", want: policyrev.ErrActivationRequest, with: func(t *testing.T, a *activation) {
			a.activate(t)
			a.request.ProfileFileDigest, a.candidate.ProfileFileDigest = "other", "other"
		}},
		{name: "id_of_an_activation_of_another_configuration", want: policyrev.ErrActivationRequest, with: func(t *testing.T, a *activation) {
			a.activate(t)
			a.request.ConfigurationDigest, a.candidate.ConfigurationDigest = "other", "other"
		}},
		{name: "id_of_an_activation_of_other_addresses", want: policyrev.ErrActivationRequest, with: func(t *testing.T, a *activation) {
			a.activate(t)
			a.request.Addresses = []string{"https://a"}
		}},

		{name: "partial_candidate", want: policyrev.ErrIncomplete, with: func(_ *testing.T, a *activation) {
			a.candidate.Full = false
		}},
		{name: "head_moved_since_the_load", want: policyrev.ErrHeadMoved, with: func(t *testing.T, a *activation) {
			refreshed := revisionCandidate(t, a.first.Revision, "refreshed", true, a.candidate.Started, nil)
			refreshed.ProfileGeneration, refreshed.ProfileFileDigest = a.first.ProfileGeneration, a.first.ProfileFileDigest
			if _, err := a.st.CommitPolicyRevision(t.Context(), refreshed); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "validation_at_the_limit", want: policyrev.ErrActivationStale, with: func(_ *testing.T, a *activation) {
			a.candidate.Started = a.candidate.Started.Add(-policyrev.ValidationLimit)
		}},

		{name: "head_at_the_generation", want: policyrev.ErrActivationSuperseded, with: func(t *testing.T, a *activation) {
			a.open(t, 2, "two")
			a.register(t)
		}},
		{name: "head_above_the_generation", want: policyrev.ErrActivationSuperseded, with: func(t *testing.T, a *activation) {
			a.open(t, 3, "three")
			a.register(t)
		}},
		{name: "second_request_of_an_activated_generation", want: policyrev.ErrActivationSuperseded, with: func(t *testing.T, a *activation) {
			a.activate(t)
			a.request.ID = "another-request"
		}},
		// Only a head put back below an activation it once held, as a restored row is, reaches the
		// receipts: any other head is itself at the generation they record.
		{name: "generation_a_receipt_has_passed", want: policyrev.ErrActivationSuperseded, says: []string{"request-two"}, with: func(t *testing.T, a *activation) {
			a.activate(t)
			if _, err := a.st.Pool.Exec(t.Context(), `update policy_head set revision = $1, validated_revision = $1 where singleton`, a.first.Revision); err != nil {
				t.Fatal(err)
			}
			a.request.ID = "another-request"
		}},

		{name: "request_names_no_address", want: policyrev.ErrActivationAddresses, with: func(_ *testing.T, a *activation) {
			a.request.Addresses = nil
		}},
		{name: "request_names_an_empty_address", want: policyrev.ErrActivationAddresses, with: func(_ *testing.T, a *activation) {
			a.request.Addresses = append(a.request.Addresses, "")
		}},
		{name: "request_names_one_address_twice", want: policyrev.ErrActivationAddresses, says: []string{"https://b", "distinct origins"}, with: func(_ *testing.T, a *activation) {
			a.request.Addresses = append(a.request.Addresses, "https://b")
		}},
		{name: "request_leaves_out_a_recorded_address", want: policyrev.ErrActivationAddresses, says: []string{"https://b"}, with: func(_ *testing.T, a *activation) {
			a.request.Addresses = []string{"https://a"}
		}},
		{name: "request_names_an_unrecorded_address", want: policyrev.ErrActivationAddresses, says: []string{"https://c"}, with: func(_ *testing.T, a *activation) {
			a.request.Addresses = append(a.request.Addresses, "https://c")
		}},
		{name: "no_address_recorded", want: policyrev.ErrActivationAddresses, with: func(t *testing.T, a *activation) {
			a.open(t, 1, "one")
		}},

		{name: "old_process_beside_a_prepared_one", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-2"}, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.old("b-2", "https://b"))
		}},
		{name: "old_process_draining", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-2"}, with: func(t *testing.T, a *activation) {
			r := a.old("b-2", "https://b")
			r.Serving, r.Draining = false, true
			beatReplicas(t, a.st, r)
		}},
		{name: "old_process_silent", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-2"}, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.old("b-2", "https://b"))
			silenceReplica(t, a.st, "b-2")
		}},
		{name: "prepared_process_silent", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-2"}, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.prepared("b-2", "https://b"))
			silenceReplica(t, a.st, "b-2")
		}},
		{name: "candidate_withdrawn", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-1"}, with: func(t *testing.T, a *activation) {
			if err := a.st.WithdrawPolicyCandidacy(t.Context(), "b-1"); err != nil {
				t.Fatal(err)
			}
		}},
		{
			name: "another_generation_prepared", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-1"},
			with: preparedAtB(func(r *store.PolicyReplica) { r.PreparedGeneration++ }),
		},
		{
			name: "another_file_prepared", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-1"},
			with: preparedAtB(func(r *store.PolicyReplica) { r.PreparedProfileFileDigest = "other" }),
		},
		{
			name: "another_configuration_prepared", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-1"},
			with: preparedAtB(func(r *store.PolicyReplica) { r.PreparedConfigurationDigest = "other" }),
		},
		{
			name: "another_snapshot_prepared", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, lags: []string{"b-1"},
			with: preparedAtB(func(r *store.PolicyReplica) { r.PreparedSnapshotDigest = "other" }),
		},
		// The control of the next two: take the comparison of AccessDigest out of activationInventory,
		// and both activate.
		{name: "prepared_process_with_other_access_settings", want: policyrev.ErrActivationIncomplete, says: []string{"https://b", "different access settings"}, lags: []string{"b-1", "b-2"}, with: func(t *testing.T, a *activation) {
			r := a.prepared("b-2", "https://b")
			r.AccessDigest = "of an earlier roll"
			beatReplicas(t, a.st, r)
		}},
		{name: "draining_process_with_other_access_settings", want: policyrev.ErrActivationIncomplete, says: []string{"https://b", "different access settings"}, lags: []string{"b-1", "b-2"}, with: func(t *testing.T, a *activation) {
			r := a.prepared("b-2", "https://b")
			r.AccessDigest, r.Serving, r.Draining = "of an earlier roll", false, true
			beatReplicas(t, a.st, r)
		}},
		{
			name: "only_a_draining_process_at_an_address", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"},
			with: preparedAtB(func(r *store.PolicyReplica) { r.Serving, r.Draining = false, true }),
		},
		{
			name: "only_a_process_not_yet_ready_at_an_address", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"},
			with: preparedAtB(func(r *store.PolicyReplica) { r.Serving = false }),
		},
		{name: "address_with_no_process", want: policyrev.ErrActivationIncomplete, says: []string{"https://b"}, with: func(t *testing.T, a *activation) {
			if err := a.st.EndPolicyReplica(t.Context(), "b-1"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "no_process_at_any_address", want: policyrev.ErrActivationIncomplete, says: []string{"https://a", "https://b"}, with: func(t *testing.T, a *activation) {
			for _, process := range []string{"a-1", "b-1"} {
				if err := a.st.EndPolicyReplica(t.Context(), process); err != nil {
					t.Fatal(err)
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			row.with(t, a)
			before := readPolicyRows(t, a.st)
			receipt, committed, err := a.st.ActivatePolicy(t.Context(), a.request, a.candidate)
			if !errors.Is(err, row.want) || committed {
				t.Fatalf("ActivatePolicy = %+v, committed %t, %v; want %v", receipt, committed, err, row.want)
			}
			for _, part := range row.says {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("the refusal %q does not say %q", err, part)
				}
			}
			var named []string
			for _, p := range registered(t, a.st, "") {
				if strings.Contains(err.Error(), p.Process) {
					named = append(named, p.Process)
				}
			}
			if !slices.Equal(named, row.lags) {
				t.Errorf("the refusal %q names the processes %q; want %q", err, named, row.lags)
			}
			requireUnmoved(t, a.st, before)
		})
	}
}

func TestAnActivationCommitsOnceEveryRegisteredProcessHoldsTheCandidate(t *testing.T) {
	t.Parallel()
	// A row with a then is refused with want until then has run.
	for _, row := range []struct {
		name       string
		want       error
		with, then func(*testing.T, *activation)
	}{
		{name: "every_process_prepared"},
		{name: "one_process_serves_it_and_prepares_another_load", with: func(t *testing.T, a *activation) {
			r := a.adopted("b-1", "https://b")
			r.PreparedGeneration, r.PreparedProfileFileDigest = a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest
			r.PreparedConfigurationDigest, r.PreparedSnapshotDigest = a.candidate.ConfigurationDigest, "other"
			beatReplicas(t, a.st, r)
		}},
		{name: "one_process_serves_it_already", with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.adopted("b-1", "https://b"))
		}},
		{name: "a_draining_process_holds_it", with: func(t *testing.T, a *activation) {
			r := a.prepared("b-2", "https://b")
			r.Serving, r.Draining = false, true
			beatReplicas(t, a.st, r)
		}},
		{name: "the_old_process_prepares", want: policyrev.ErrActivationIncomplete, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.old("b-2", "https://b"))
		}, then: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.prepared("b-2", "https://b"))
		}},
		{name: "the_process_with_other_access_settings_stops", want: policyrev.ErrActivationIncomplete, with: func(t *testing.T, a *activation) {
			r := a.prepared("b-2", "https://b")
			r.AccessDigest = "of an earlier roll"
			beatReplicas(t, a.st, r)
		}, then: func(t *testing.T, a *activation) {
			if err := a.st.EndPolicyReplica(t.Context(), "b-2"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "each_address_has_access_settings_of_its_own", with: func(t *testing.T, a *activation) {
			r := a.prepared("b-1", "https://b")
			r.AccessDigest = "of another deployment"
			beatReplicas(t, a.st, r)
		}},
		{name: "the_only_process_there_becomes_ready", want: policyrev.ErrActivationIncomplete, with: func(t *testing.T, a *activation) {
			r := a.prepared("b-1", "https://b")
			r.Serving = false
			beatReplicas(t, a.st, r)
		}, then: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.prepared("b-1", "https://b"))
		}},
		{name: "the_old_process_stops", want: policyrev.ErrActivationIncomplete, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.old("b-2", "https://b"))
		}, then: func(t *testing.T, a *activation) {
			if err := a.st.EndPolicyReplica(t.Context(), "b-2"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the_silent_process_is_proved_to_have_exited", want: policyrev.ErrActivationIncomplete, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, locked(a.old("b-2", "https://b")))
			silenceReplica(t, a.st, "b-2")
		}, then: func(t *testing.T, a *activation) {
			if retired, err := a.st.RetireExitedReplica(t.Context(), locked(a.old("b-2", "https://b"))); err != nil || !retired {
				t.Fatalf("RetireExitedReplica(b-2) = %t, %v; want it retired", retired, err)
			}
		}},
		{name: "a_retired_address_leaves_the_request", want: policyrev.ErrActivationAddresses, with: func(t *testing.T, a *activation) {
			if retired, processes, err := a.st.RetirePolicyAddress(t.Context(), "https://b"); err != nil || retired || processes != 1 {
				t.Fatalf("RetirePolicyAddress(https://b) with b-1 registered = %t, %d, %v; want it refused with 1 process", retired, processes, err)
			}
			if err := a.st.EndPolicyReplica(t.Context(), "b-1"); err != nil {
				t.Fatal(err)
			}
			if retired, processes, err := a.st.RetirePolicyAddress(t.Context(), "https://b"); err != nil || !retired || processes != 0 {
				t.Fatalf("RetirePolicyAddress(https://b) with no process there = %t, %d, %v; want it retired", retired, processes, err)
			}
		}, then: func(_ *testing.T, a *activation) {
			a.request.Addresses = []string{"https://a"}
		}},
		{name: "addresses_named_in_another_order", with: func(_ *testing.T, a *activation) {
			slices.Reverse(a.request.Addresses)
		}},
		// en_US.utf8, which CI's Postgres runs, puts https://a:8443 before https://a.example, and
		// byte order puts it after.
		{name: "an_origin_with_a_port", with: func(t *testing.T, a *activation) {
			a.open(t, 1, "one")
			beatReplicas(t, a.st, a.prepared("a-1", "https://a:8443"), a.prepared("b-1", "https://a.example"))
			a.request.Addresses = []string{"https://a:8443", "https://a.example"}
		}},
		{name: "a_validation_within_the_limit", with: func(_ *testing.T, a *activation) {
			a.candidate.Started = a.candidate.Started.Add(-policyrev.ValidationLimit / 2)
		}},
		{name: "a_candidate_of_the_snapshot_the_head_holds", with: func(t *testing.T, a *activation) {
			a.candidate.SnapshotDigest = a.first.SnapshotDigest
			a.register(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			if row.with != nil {
				row.with(t, a)
			}
			before := readPolicyRows(t, a.st)
			if row.then != nil {
				if receipt, committed, err := a.st.ActivatePolicy(t.Context(), a.request, a.candidate); !errors.Is(err, row.want) || committed {
					t.Fatalf("ActivatePolicy = %+v, committed %t, %v; want %v", receipt, committed, err, row.want)
				}
				requireUnmoved(t, a.st, before)
				row.then(t, a)
			}

			receipt := a.activate(t)
			after := readPolicyRows(t, a.st)
			after.head.ValidatedAt = after.head.ValidatedAt.UTC()
			want := policyRows{revisions: before.revisions + 1, activations: before.activations + 1, changes: before.changes + 1, head: policyrev.Head{
				Revision:            receipt.Revision,
				SnapshotDigest:      a.candidate.SnapshotDigest,
				ProfileGeneration:   a.candidate.ProfileGeneration,
				ProfileFileDigest:   a.candidate.ProfileFileDigest,
				ConfigurationDigest: a.candidate.ConfigurationDigest,
				DescriptorVersion:   a.candidate.DescriptorVersion,
				ValidatedRevision:   receipt.Revision,
				ValidatedAt:         a.candidate.Started.UTC(),
			}}
			if receipt.Revision == a.first.Revision || !reflect.DeepEqual(after, want) {
				t.Fatalf("after the activation answered revision %d over revision %d: %+v; want %+v", receipt.Revision, a.first.Revision, after, want)
			}

			var revision int64
			var addresses []string
			var bound []byte
			if err := a.st.Pool.QueryRow(t.Context(), `select revision, addresses, processes from policy_activations where request_id = $1`, a.request.ID).
				Scan(&revision, &addresses, &bound); err != nil {
				t.Fatalf("read the receipt of %s: %v", a.request.ID, err)
			}
			var processes []policyrev.ActivationProcess
			if err := json.Unmarshal(bound, &processes); err != nil {
				t.Fatal(err)
			}
			slices.Sort(addresses)
			slices.SortFunc(processes, func(x, y policyrev.ActivationProcess) int { return strings.Compare(x.Process, y.Process) })
			if wantAddresses := slices.Sorted(slices.Values(a.request.Addresses)); revision != after.head.Revision || !slices.Equal(addresses, wantAddresses) {
				t.Errorf("the receipt row holds revision %d and addresses %q; want the head's revision %d and %q", revision, addresses, after.head.Revision, wantAddresses)
			}
			if wantBound := registered(t, a.st, a.candidate.SnapshotDigest); !slices.Equal(processes, wantBound) {
				t.Errorf("the receipt row binds %+v; want every registered process %+v", processes, wantBound)
			}
		})
	}
}

func TestARepeatedActivationAnswersTheReceiptOfTheFirst(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	ctx := t.Context()
	if receipt, found, err := a.st.ReadPolicyActivation(ctx, a.request.ID); err != nil || found {
		t.Fatalf("ReadPolicyActivation before the activation = %+v, %t, %v; want none", receipt, found, err)
	}
	bound := registered(t, a.st, a.candidate.SnapshotDigest)
	spelled := a.request
	spelled.ProfileGeneration = "0" + a.request.ProfileGeneration
	spelled.Addresses = []string{"https://b", "https://a"}
	answer, wrote, err := a.st.ActivatePolicy(ctx, spelled, a.candidate)
	if err != nil || !wrote {
		t.Fatalf("ActivatePolicy: committed %t, %v; want it to commit", wrote, err)
	}
	first := inUTC(answer)
	if !reflect.DeepEqual(first.Request, a.request) || !slices.Equal(first.Processes, bound) {
		t.Fatalf("the activation of %+v answered request %+v and processes %+v; want %+v and %+v", spelled, first.Request, first.Processes, a.request, bound)
	}
	committed := readPolicyRows(t, a.st)

	// An activation that read this inventory again would refuse it: b has no process, and c is an
	// address the request does not name.
	if err := a.st.EndPolicyReplica(ctx, "b-1"); err != nil {
		t.Fatal(err)
	}
	beatReplicas(t, a.st, a.adopted("c-1", "https://c"))

	loadedAgain := a.candidate
	loadedAgain.Base, loadedAgain.Started = first.Revision, a.candidate.Started.Add(time.Second)
	listedAnew, partial := loadedAgain, loadedAgain
	listedAnew.SnapshotDigest = "third"
	partial.Full = false
	retried, respelled, reordered := a.request, a.request, a.request
	retried.Apply.Attempt = "2"
	respelled.ProfileGeneration = spelled.ProfileGeneration
	reordered.Addresses = spelled.Addresses
	for _, repeat := range []struct {
		name      string
		request   policyrev.ActivationRequest
		candidate policyrev.Candidate
	}{
		{name: "the same request", request: a.request, candidate: a.candidate},
		{name: "the same request over a candidate loaded again", request: a.request, candidate: loadedAgain},
		{name: "the same request over a candidate of another snapshot", request: a.request, candidate: listedAnew},
		{name: "the same request over a partial candidate", request: a.request, candidate: partial},
		{name: "another attempt of the apply", request: retried, candidate: a.candidate},
		{name: "the generation spelled with a leading zero", request: respelled, candidate: a.candidate},
		{name: "the addresses in another order", request: reordered, candidate: a.candidate},
	} {
		again, wrote, err := a.st.ActivatePolicy(ctx, repeat.request, repeat.candidate)
		if err != nil || wrote || !reflect.DeepEqual(inUTC(again), first) {
			t.Errorf("%s answered %+v, committed %t, %v; want the first receipt %+v, not committed again", repeat.name, again, wrote, err, first)
		}
		requireUnmoved(t, a.st, committed)
	}
	if stored, found, err := a.st.ReadPolicyActivation(ctx, a.request.ID); err != nil || !found || !reflect.DeepEqual(inUTC(stored), first) {
		t.Errorf("ReadPolicyActivation = %+v, %t, %v; want the first receipt %+v", stored, found, err, first)
	}
}

func TestProcessesThatActivateAtOnceCommitOneRevision(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	before := readPolicyRows(t, a.st)
	racing := &store.Store{Pool: storetest.RepeatableReadByDefault(t, a.st)}
	holder := holding(t, a.st, `select 1 from policy_head where singleton for update`)
	one, two := a.start(t, racing), a.start(t, racing)
	storetest.AwaitLockWaiters(t, a.st.Pool, holder, 2)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release the head: %v", err)
	}
	first, second := testwait.Receive(t, "one activation the head held", one), testwait.Receive(t, "the other activation the head held", two)
	if first.err != nil || second.err != nil || !reflect.DeepEqual(inUTC(first.receipt), inUTC(second.receipt)) {
		t.Fatalf("two activations of one request at once = %+v, %v and %+v, %v; want one receipt from both", first.receipt, first.err, second.receipt, second.err)
	}
	if first.committed == second.committed {
		t.Fatalf("two activations of one request at once answered committed %t and %t; want exactly one to have committed it", first.committed, second.committed)
	}
	after := readPolicyRows(t, a.st)
	if after.head.Revision != first.receipt.Revision || after.revisions != before.revisions+1 || after.activations != before.activations+1 || after.changes != before.changes+1 {
		t.Fatalf("two activations of one request at once moved the policy from %+v to %+v; want one revision, %d, one receipt and one change", before, after, first.receipt.Revision)
	}
}

func TestOnlyACommittedActivationNotifiesTheActivationChannel(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	ctx := testwait.Context(t)
	listener, err := a.st.Listener(ctx)
	if err != nil {
		t.Fatalf("open the listener connection: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := listener.Exec(ctx, "listen "+pgx.Identifier{store.PolicyActivationChannel}.Sanitize()); err != nil {
		t.Fatalf("listen on %s: %v", store.PolicyActivationChannel, err)
	}
	// Notifications arrive in the order their transactions committed, so a mark sent after a step
	// follows all that the step sent, and shows that it sent none without a wait for silence.
	requireHeard := func(step string, want int) {
		t.Helper()
		if _, err := a.st.Pool.Exec(ctx, `select pg_notify($1, $2)`, store.PolicyActivationChannel, step); err != nil {
			t.Fatalf("mark the end of %s: %v", step, err)
		}
		heard := 0
		for {
			notification, err := listener.WaitForNotification(ctx)
			if err != nil {
				t.Fatalf("wait for the mark after %s, with %d notifications heard: %v", step, heard, err)
			}
			if notification.Payload == step {
				break
			}
			heard++
		}
		if heard != want {
			t.Fatalf("%s sent %d notifications; want %d", step, heard, want)
		}
	}

	refreshed := revisionCandidate(t, a.first.Revision, "refreshed", true, a.candidate.Started, nil)
	refreshed.ProfileGeneration, refreshed.ProfileFileDigest = a.first.ProfileGeneration, a.first.ProfileFileDigest
	head, err := a.st.CommitPolicyRevision(ctx, refreshed)
	if err != nil || head.Revision == a.first.Revision {
		t.Fatalf("commit of another load of the head's generation = %+v, %v; want a new revision", head, err)
	}
	requireHeard("a commit of the same generation", 0)

	a.candidate.Base = head.Revision
	partial := a.candidate
	partial.Full = false
	if _, committed, err := a.st.ActivatePolicy(ctx, a.request, partial); !errors.Is(err, policyrev.ErrIncomplete) || committed {
		t.Fatalf("ActivatePolicy of a partial candidate: committed %t, %v; want %v", committed, err, policyrev.ErrIncomplete)
	}
	requireHeard("a refused activation", 0)

	// The receipt's insert is the last write before the notification, and its deferred trigger fails
	// the commit after both. A notification sent outside the transaction would be heard.
	for _, statement := range []string{
		`create function fail_the_commit() returns trigger language plpgsql as 'begin raise exception ''the commit fails''; end'`,
		`create constraint trigger fail_the_commit after insert on policy_activations deferrable initially deferred for each row execute function fail_the_commit()`,
	} {
		if _, err := a.st.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if _, committed, err := a.st.ActivatePolicy(ctx, a.request, a.candidate); err == nil || committed || !strings.Contains(err.Error(), "the commit fails") {
		t.Fatalf("the activation whose commit fails: committed %t, %v; want the commit's own error", committed, err)
	}
	requireHeard("an activation whose commit fails", 0)
	if _, err := a.st.Pool.Exec(ctx, `drop trigger fail_the_commit on policy_activations`); err != nil {
		t.Fatal(err)
	}

	a.activate(t)
	requireHeard("a committed activation", 1)

	if _, committed, err := a.st.ActivatePolicy(ctx, a.request, a.candidate); err != nil || committed {
		t.Fatalf("the repeated ActivatePolicy: committed %t, %v; want the receipt of the first", committed, err)
	}
	requireHeard("a repeat of the request", 0)
}

func TestAnActivationCommitsItsRevisionAndItsReceiptTogether(t *testing.T) {
	t.Parallel()
	t.Run("receipt_refused", func(t *testing.T) {
		t.Parallel()
		a := newActivation(t)
		before := readPolicyRows(t, a.st)
		// The activation cannot see the other transaction's receipt of its request until it writes
		// its own, which is after it has written the revision.
		holder, answered := a.startHeldAtItsReceipt(t)
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatalf("commit the other receipt: %v", err)
		}
		if got := testwait.Receive(t, "the activation the other receipt held", answered); !store.IsUniqueViolation(got.err) || got.committed {
			t.Fatalf("the activation whose receipt is taken = %+v, committed %t, %v; want a unique violation", got.receipt, got.committed, got.err)
		}
		before.activations++
		requireUnmoved(t, a.st, before)
	})
	t.Run("revision_refused", func(t *testing.T) {
		t.Parallel()
		a := newActivation(t)
		before := readPolicyRows(t, a.st)
		storetest.RejectRevisions(t, a.st)
		if receipt, committed, err := a.st.ActivatePolicy(t.Context(), a.request, a.candidate); err == nil || committed {
			t.Fatalf("the activation whose revision insert fails answered %+v, committed %t, %v; want an error", receipt, committed, err)
		}
		requireUnmoved(t, a.st, before)
	})
}

func TestPolicyPreparedForNamesWhatIsNotReadyAndWaitsForNoLock(t *testing.T) {
	t.Parallel()
	// waits is one entry for each waiting line, with what that line names.
	for _, row := range []struct {
		name          string
		ready, agreed bool
		waits         [][]string
		want          error
		with          func(*testing.T, *activation)
	}{
		{name: "every_process_prepared", ready: true, agreed: true},
		{name: "one_process_serves_it_already", ready: true, agreed: true, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.adopted("b-1", "https://b"))
		}},
		{name: "old_process_beside_a_prepared_one", agreed: true, waits: [][]string{{"https://b", "b-2"}}, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.old("b-2", "https://b"))
		}},
		{name: "prepared_process_silent", agreed: true, waits: [][]string{{"https://b", "b-2"}}, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.prepared("b-2", "https://b"))
			silenceReplica(t, a.st, "b-2")
		}},
		{name: "only_a_draining_process_at_an_address", agreed: true, waits: [][]string{{"https://b"}}, with: func(t *testing.T, a *activation) {
			r := a.prepared("b-1", "https://b")
			r.Serving, r.Draining = false, true
			beatReplicas(t, a.st, r)
		}},
		{name: "another_set_of_addresses", agreed: true, waits: [][]string{{"https://a", "https://b"}}, with: func(_ *testing.T, a *activation) {
			a.request.Addresses = []string{"https://a"}
		}},
		{name: "no_process_at_any_address", waits: [][]string{{"https://a"}, {"https://b"}}, with: func(t *testing.T, a *activation) {
			for _, process := range []string{"a-1", "b-1"} {
				if err := a.st.EndPolicyReplica(t.Context(), process); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{name: "two_snapshots", waits: [][]string{{"a-1", "second"}, {"b-1", "other"}}, with: func(t *testing.T, a *activation) {
			r := a.prepared("b-1", "https://b")
			r.PreparedSnapshotDigest = "other"
			beatReplicas(t, a.st, r)
		}},
		{name: "request_names_one_address_twice", want: policyrev.ErrActivationAddresses, with: func(_ *testing.T, a *activation) {
			a.request.Addresses = append(a.request.Addresses, "https://b")
		}},
		{name: "generation_zero", want: policyrev.ErrActivationRequest, with: func(_ *testing.T, a *activation) {
			a.request.ProfileGeneration = "0"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			if row.with != nil {
				row.with(t, a)
			}
			// Of all locks, only a plain read's is compatible with an exclusive table lock.
			holding(t, a.st, `lock table policy_head, policy_addresses, policy_replicas in exclusive mode`)
			type readiness struct {
				ready    bool
				snapshot string
				waiting  []string
				err      error
			}
			ctx := t.Context()
			answered := make(chan readiness, 1)
			go func() {
				var got readiness
				got.ready, got.snapshot, got.waiting, got.err = a.st.PolicyPreparedFor(ctx, a.request)
				answered <- got
			}()
			got := testwait.Receive(t, "PolicyPreparedFor with every table it reads locked", answered)
			snapshot := ""
			if row.agreed {
				snapshot = a.candidate.SnapshotDigest
			}
			if !errors.Is(got.err, row.want) || got.ready != row.ready || got.snapshot != snapshot || len(got.waiting) != len(row.waits) {
				t.Fatalf("PolicyPreparedFor = %+v; want ready %t, snapshot %q, %d waiting lines and error %v", got, row.ready, snapshot, len(row.waits), row.want)
			}
			for _, parts := range row.waits {
				if !slices.ContainsFunc(got.waiting, func(line string) bool {
					return !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) })
				}) {
					t.Errorf("no line of %q names all of %q", got.waiting, parts)
				}
			}
		})
	}
}

// readAddresses is PolicyAddresses with each process's times made comparable: SeenAt and RegisteredAt
// are the database's own clock, so they are held to be set and then cleared.
func readAddresses(t *testing.T, st *store.Store) []store.PolicyAddress {
	t.Helper()
	addresses, err := st.PolicyAddresses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		for i := range address.Processes {
			p := &address.Processes[i]
			if p.SeenAt.IsZero() || p.RegisteredAt.IsZero() {
				t.Errorf("PolicyAddresses answers %s with SeenAt %s and RegisteredAt %s; want both set", p.Process, p.SeenAt, p.RegisteredAt)
			}
			p.SeenAt, p.RegisteredAt, p.PreparedAt = time.Time{}, time.Time{}, p.PreparedAt.UTC()
		}
	}
	return addresses
}

// asListed is how readAddresses answers the beat r: a read answers whether the row is live, and not
// the window it was beaten with.
func asListed(r store.PolicyReplica, live bool) store.PolicyReplica {
	r.LiveFor, r.Live, r.PreparedAt = 0, live, r.PreparedAt.UTC()
	return r
}

func TestPolicyAddressesListsEveryAddressWithItsRegisteredProcesses(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	bNew := store.PolicyReplica{Process: "b-new", Pod: "pod-1", AccessDigest: "access", Serves: "https://b", ProfileGeneration: 2, ProfileFileDigest: "two", ConfigurationDigest: "configuration", SnapshotDigest: "second", LiveFor: time.Hour}
	bOld := store.PolicyReplica{Process: "b-old", Pod: "pod-2", Serves: "https://b", ProfileGeneration: 1, ProfileFileDigest: "one", ConfigurationDigest: "configuration", SnapshotDigest: "first", Serving: true, LiveFor: time.Hour}
	bOld.PreparedGeneration, bOld.PreparedProfileFileDigest = 3, "three"
	bOld.PreparedConfigurationDigest, bOld.PreparedSnapshotDigest = "prepared-configuration", "third"
	bOld.PreparedAt = time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	aGone := store.PolicyReplica{Process: "a-gone", Pod: "pod-3", Serves: "https://a", ProfileGeneration: 1, ProfileFileDigest: "one", ConfigurationDigest: "configuration", SnapshotDigest: "first", Draining: true, LiveFor: time.Hour}
	cStopped := store.PolicyReplica{Process: "c-stopped", Pod: "pod-4", Serves: "https://c", ProfileGeneration: 1, ProfileFileDigest: "one", ConfigurationDigest: "configuration", SnapshotDigest: "first", LiveFor: time.Hour}
	beatReplicas(t, st, bNew, bOld, aGone, cStopped)
	if err := st.EndPolicyReplica(ctx, "c-stopped"); err != nil {
		t.Fatal(err)
	}
	silenceReplicaPast(t, st, "a-gone", 61*time.Minute)
	beatReplicas(t, st, bOld)
	want := []store.PolicyAddress{
		{Serves: "https://a", Processes: []store.PolicyReplica{asListed(aGone, false)}},
		{Serves: "https://b", Processes: []store.PolicyReplica{asListed(bOld, true), asListed(bNew, true)}},
		{Serves: "https://c"},
	}
	if got := readAddresses(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("PolicyAddresses, with a-gone an hour past its live_for and b-old beating after it = %+v; want %+v", got, want)
	}

	head := policyrev.Head{Revision: 2, ProfileGeneration: 2, ProfileFileDigest: "two", ConfigurationDigest: "configuration"}
	successor := func() bool {
		t.Helper()
		found, err := st.ServingSuccessor(ctx, "https://b", head)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if successor() {
		t.Fatal("ServingSuccessor found b-new, which does not serve yet")
	}
	bNew.Serving = true
	beatReplicas(t, st, bNew)
	if !successor() {
		t.Fatal("ServingSuccessor found no serving b-new")
	}
	if found, err := st.ServingSuccessor(ctx, "https://a", head); err != nil || found {
		t.Fatalf("ServingSuccessor at a, which has no process of the head = %t, %v; want false", found, err)
	}
	head.ProfileFileDigest = "other"
	if successor() {
		t.Fatal("ServingSuccessor found b-new for a head of another profile file")
	}

	if retired, processes, err := st.RetirePolicyAddress(ctx, "https://a"); err != nil || retired || processes != 1 {
		t.Fatalf("RetirePolicyAddress(https://a) with a-gone silent = %t, %d, %v; want it refused with 1 process", retired, processes, err)
	}
	if err := st.EndPolicyReplica(ctx, "a-gone"); err != nil {
		t.Fatal(err)
	}
	if retired, processes, err := st.RetirePolicyAddress(ctx, "https://a"); err != nil || !retired || processes != 0 {
		t.Fatalf("RetirePolicyAddress(https://a) with no process there = %t, %d, %v; want it retired", retired, processes, err)
	}
	if retired, processes, err := st.RetirePolicyAddress(ctx, "https://a"); err != nil || retired || processes != 0 {
		t.Fatalf("a second RetirePolicyAddress(https://a) = %t, %d, %v; want nothing to retire", retired, processes, err)
	}
	want = []store.PolicyAddress{
		{Serves: "https://b", Processes: []store.PolicyReplica{asListed(bOld, true), asListed(bNew, true)}},
		{Serves: "https://c"},
	}
	if got := readAddresses(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("PolicyAddresses after a was retired = %+v; want %+v", got, want)
	}
	aBack := bNew
	aBack.Process, aBack.Serves = "a-back", "https://a"
	beatReplicas(t, st, aBack)
	want = append([]store.PolicyAddress{{Serves: "https://a", Processes: []store.PolicyReplica{asListed(aBack, true)}}}, want...)
	if got := readAddresses(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("PolicyAddresses after a-back beat = %+v; want %+v", got, want)
	}
}

// locked is r with an exit lock, as a process records one that holds it.
func locked(r store.PolicyReplica) store.PolicyReplica {
	r.ExitLock = "2049:131"
	return r
}

func TestAnExitedProcessIsRetiredOnlyByTheRowItsProofIsOf(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		recorded       func(*store.PolicyReplica)
		proved         func(*store.PolicyReplica)
		beats, retired bool
	}{
		{name: "its_own_silent_row", retired: true},
		{name: "a_row_that_beats", beats: true},
		{name: "proof_of_another_process", proved: func(r *store.PolicyReplica) { r.Process = "a-2" }},
		{name: "proof_from_another_pod", proved: func(r *store.PolicyReplica) { r.Pod = "pod-of-another" }},
		{name: "proof_of_another_file", proved: func(r *store.PolicyReplica) { r.ExitLock = "2049:132" }},
		{name: "a_row_that_names_no_lock", recorded: func(r *store.PolicyReplica) { r.ExitLock = "" }},
		{name: "a_row_that_names_no_lock_and_proof_of_none", recorded: func(r *store.PolicyReplica) { r.ExitLock = "" },
			proved: func(r *store.PolicyReplica) { r.ExitLock = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			r := locked(a.prepared("a-1", "https://a"))
			proof := r
			if row.recorded != nil {
				row.recorded(&r)
			}
			beatReplicas(t, a.st, r)
			if !row.beats {
				silenceReplica(t, a.st, "a-1")
			}
			if row.proved != nil {
				row.proved(&proof)
			}
			want := registered(t, a.st, "")
			if row.retired {
				want = slices.DeleteFunc(want, func(p policyrev.ActivationProcess) bool { return p.Process == "a-1" })
			}
			if retired, err := a.st.RetireExitedReplica(t.Context(), proof); err != nil || retired != row.retired {
				t.Fatalf("RetireExitedReplica(%+v) over %+v = %t, %v; want %t", proof, r, retired, err, row.retired)
			}
			if after := registered(t, a.st, ""); !slices.Equal(after, want) {
				t.Errorf("the registered processes after it = %+v; want %+v", after, want)
			}
			if addresses := readAddresses(t, a.st); len(addresses) != 2 || addresses[0].Serves != "https://a" || addresses[1].Serves != "https://b" {
				t.Errorf("the addresses after it = %+v; want a and b still recorded", addresses)
			}
		})
	}
}

func TestRetiringAnExitedProcessYieldsToABeatThatLandsMeanwhile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		end     func(pgx.Tx, context.Context) error
		retired bool
	}{
		{name: "the_beat_commits", end: pgx.Tx.Commit},
		{name: "the_beat_rolls_back", end: pgx.Tx.Rollback, retired: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			ctx := t.Context()
			r := locked(a.old("a-1", "https://a"))
			beatReplicas(t, a.st, r)
			silenceReplica(t, a.st, "a-1")
			beating := holding(t, a.st, olderBeat, olderBeatArgs(r)...)

			type retiring struct {
				retired bool
				err     error
			}
			answered := make(chan retiring, 1)
			go func() {
				var got retiring
				got.retired, got.err = a.st.RetireExitedReplica(ctx, r)
				answered <- got
			}()
			testwait.UntilBeforeAnswer(t, "it waits for the beat of a-1", "RetireExitedReplica", answered, func() ([]int32, bool) {
				waiters := storetest.LockWaitersBehind(t, a.st.Pool, beating.Conn().PgConn().PID())
				return waiters, len(waiters) >= 1
			})
			if err := row.end(beating, ctx); err != nil {
				t.Fatalf("end the beat: %v", err)
			}
			if got := testwait.Receive(t, "the retirement the beat held", answered); got.err != nil || got.retired != row.retired {
				t.Fatalf("RetireExitedReplica(a-1) behind a beat = %+v; want retired %t", got, row.retired)
			}
			if kept := isRegistered(t, a.st, "a-1"); kept == row.retired {
				t.Fatalf("a-1 is registered after it: %t; want %t", kept, !row.retired)
			}
		})
	}
}

func TestRetiringAnAddressRefusesOneWithAnyRegisteredProcess(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		with      func(*testing.T, *activation)
		retired   bool
		processes int
	}{
		{name: "one_beats", processes: 1},
		{name: "one_is_silent", processes: 1, with: func(t *testing.T, a *activation) {
			silenceReplica(t, a.st, "b-1")
		}},
		{name: "one_beats_and_one_is_silent", processes: 2, with: func(t *testing.T, a *activation) {
			beatReplicas(t, a.st, a.old("b-2", "https://b"))
			silenceReplica(t, a.st, "b-2")
		}},
		{name: "none", retired: true, with: func(t *testing.T, a *activation) {
			if err := a.st.EndPolicyReplica(t.Context(), "b-1"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			if row.with != nil {
				row.with(t, a)
			}
			want := readAddresses(t, a.st)
			if row.retired {
				want = want[:1]
			}
			retired, processes, err := a.st.RetirePolicyAddress(t.Context(), "https://b")
			if err != nil || retired != row.retired || processes != row.processes {
				t.Fatalf("RetirePolicyAddress(https://b) = %t, %d, %v; want %t, %d", retired, processes, err, row.retired, row.processes)
			}
			if after := readAddresses(t, a.st); !reflect.DeepEqual(after, want) {
				t.Fatalf("the addresses after it = %+v; want %+v", after, want)
			}
		})
	}
}

// A process that registers holds its address by its row's foreign key before anyone can see the row.
// A retire that counted first would find no process, wait to delete the address, and then fail on
// the new row.
func TestRetiringAnAddressWaitsForAProcessThatRegistersThere(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	ctx := t.Context()
	if err := a.st.EndPolicyReplica(ctx, "b-1"); err != nil {
		t.Fatal(err)
	}
	registering := holding(t, a.st, olderBeat, olderBeatArgs(a.old("b-2", "https://b"))...)

	type retiring struct {
		retired   bool
		processes int
		err       error
	}
	answered := make(chan retiring, 1)
	go func() {
		var got retiring
		got.retired, got.processes, got.err = a.st.RetirePolicyAddress(ctx, "https://b")
		answered <- got
	}()
	testwait.UntilBeforeAnswer(t, "it waits for the registration of b-2", "RetirePolicyAddress", answered, func() ([]int32, bool) {
		waiters := storetest.LockWaitersBehind(t, a.st.Pool, registering.Conn().PgConn().PID())
		return waiters, len(waiters) >= 1
	})
	if err := registering.Commit(ctx); err != nil {
		t.Fatalf("commit the registration: %v", err)
	}
	if got := testwait.Receive(t, "the retire the registration held", answered); got.err != nil || got.retired || got.processes != 1 {
		t.Fatalf("RetirePolicyAddress(https://b) behind a registration = %+v; want it refused for 1 process", got)
	}
	if !isRegistered(t, a.st, "b-2") {
		t.Fatalf("the registered processes after it = %+v; want b-2 among them", registered(t, a.st, ""))
	}
}

func TestARegistrationWritesTheRowAndAnswersTheHead(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	newcomer := a.prepared("c-1", "https://c")
	head, err := a.st.RegisterPolicyReplica(t.Context(), newcomer)
	if err != nil {
		t.Fatal(err)
	}
	if want := readPolicyRows(t, a.st).head; head.Revision != a.first.Revision || !reflect.DeepEqual(head, want) {
		t.Errorf("RegisterPolicyReplica answered the head %+v; want %+v", head, want)
	}
	want := store.PolicyAddress{Serves: "https://c", Processes: []store.PolicyReplica{asListed(newcomer, true)}}
	if addresses := readAddresses(t, a.st); len(addresses) != 3 || !reflect.DeepEqual(addresses[2], want) {
		t.Errorf("the addresses after the registration = %+v; want a, b and %+v", addresses, want)
	}
}

// given is r of a process that was started with the access settings access, and was given a's candidate
// beside another policy of its own.
func (a *activation) given(r store.PolicyReplica, access string) store.PolicyReplica {
	r.CandidateGeneration, r.CandidateProfileFileDigest = a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest
	r.CandidateConfigurationDigest, r.AccessDigest = a.candidate.ConfigurationDigest, access
	return r
}

// A pod of an earlier preparation, with another of its deployment's access settings, can start once
// the activation has committed. The table lets its row in, since its candidate is the head's policy,
// and no activation compares it any more. The control: take refuseOtherAccess out of
// RegisterPolicyReplica, and every refused row registers.
func TestAProcessGivenTheActivatedPolicyMatchesItsActivation(t *testing.T) {
	t.Parallel()
	const last, earlier, atB = "of the last preparation", "of an earlier preparation", "of the other deployment"
	activated := func(t *testing.T, a *activation) {
		t.Helper()
		beatReplicas(t, a.st, a.given(a.prepared("a-1", "https://a"), last), a.given(a.prepared("b-1", "https://b"), atB))
		a.activate(t)
	}
	secretsChanged := func(t *testing.T, a *activation) {
		t.Helper()
		activated(t, a)
		head, err := a.st.PolicyIdentity(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		changed := revisionCandidate(t, head.Revision, "third", true, a.candidate.Started, nil)
		changed.ProfileGeneration, changed.ProfileFileDigest = a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest
		if after, err := a.st.CommitPolicyRevision(t.Context(), changed); err != nil || after.Revision == head.Revision {
			t.Fatalf("commit a revision that changes the secrets alone = revision %d, %v; want one after %d", after.Revision, err, head.Revision)
		}
	}
	for _, row := range []struct {
		name    string
		before  func(*testing.T, *activation)
		replica func(*activation) store.PolicyReplica
		refused bool
	}{
		{name: "settings_that_were_activated", before: activated, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.adopted("a-2", "https://a"), last)
		}},
		{name: "settings_of_an_earlier_preparation", before: activated, refused: true, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.adopted("a-2", "https://a"), earlier)
		}},
		{name: "settings_of_the_other_address", before: activated, refused: true, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.adopted("a-2", "https://a"), atB)
		}},
		{name: "an_address_the_activation_did_not_bind", before: activated, refused: true, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.adopted("c-1", "https://c"), last)
		}},
		{name: "loaded_before_the_activation", before: activated, refused: true, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.prepared("a-2", "https://a"), earlier)
		}},
		{name: "settings_that_were_activated_after_a_secret_changed", before: secretsChanged, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.adopted("a-2", "https://a"), last)
		}},
		{name: "settings_of_an_earlier_preparation_after_a_secret_changed", before: secretsChanged, refused: true, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.adopted("a-2", "https://a"), earlier)
		}},
		// The apply that follows an activation gives its processes the policy as their own. A deployment
		// changes its access settings from then on without a new generation.
		{name: "new_settings_with_the_policy_as_its_own", before: activated, replica: func(a *activation) store.PolicyReplica {
			r := a.adopted("a-2", "https://a")
			r.AccessDigest = "of a later deployment"
			return r
		}},
		{name: "a_generation_no_activation_committed", refused: true, before: func(t *testing.T, a *activation) {
			a.open(t, a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest)
		}, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.adopted("a-2", "https://a"), last)
		}},
		{name: "a_candidate_that_waits_for_its_activation", before: func(*testing.T, *activation) {}, replica: func(a *activation) store.PolicyReplica {
			return a.given(a.prepared("a-2", "https://a"), earlier)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			row.before(t, a)
			r, before := row.replica(a), readAddresses(t, a.st)
			head, err := a.st.RegisterPolicyReplica(t.Context(), r)
			if !row.refused {
				if err != nil || head.Revision == 0 || !isRegistered(t, a.st, r.Process) {
					t.Fatalf("RegisterPolicyReplica(%+v) = revision %d, %v; want it registered", r, head.Revision, err)
				}
				return
			}
			if !errors.Is(err, policyrev.ErrCandidateAccess) || !store.RegistrationRefused(err) || !strings.Contains(err.Error(), r.Serves) {
				t.Fatalf("RegisterPolicyReplica(%+v) = revision %d, %v; want it refused, naming %s: %v", r, head.Revision, err, r.Serves, policyrev.ErrCandidateAccess)
			}
			if after := readAddresses(t, a.st); !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused registration moved the registered processes from %+v to %+v", before, after)
			}
		})
	}
}

// A process that has served tries its registration again unless a check refused it, so each error is on
// the side its process must take.
func TestARegistrationIsRefusedOnlyByACheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		what    string
		err     error
		refused bool
	}{
		{"a check of the table", &pgconn.PgError{Code: "23514"}, true},
		{"a unique index", &pgconn.PgError{Code: "23505"}, true},
		{"a missing privilege", &pgconn.PgError{Code: "42501"}, true},
		{"the access settings", policyrev.ErrCandidateAccess, true},
		{"a lost connection the database reports", &pgconn.PgError{Code: "08006"}, false},
		{"a deadlock", &pgconn.PgError{Code: "40P01"}, false},
		{"too many connections", &pgconn.PgError{Code: "53300"}, false},
		{"a lock not available", &pgconn.PgError{Code: "55P03"}, false},
		{"its address retired meanwhile", &pgconn.PgError{Code: "23503"}, false},
		{"a restart of the database", &pgconn.PgError{Code: "57P01"}, false},
		{"no answer in time", context.DeadlineExceeded, false},
	} {
		if got := store.RegistrationRefused(fmt.Errorf("register: %w", row.err)); got != row.refused {
			t.Errorf("%s (%v) refuses a registration: %t; want %t", row.what, row.err, got, row.refused)
		}
	}
}

func TestAProcessOfAnEarlierPreparationThatRegistersDuringTheActivationIsRefused(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	ctx := t.Context()
	holder, activating := a.startHeldAtItsReceipt(t)
	r := a.given(a.prepared("a-2", "https://a"), "of an earlier preparation")
	registering := make(chan error, 1)
	go func() {
		_, err := a.st.RegisterPolicyReplica(ctx, r)
		registering <- err
	}()
	testwait.UntilBeforeAnswer(t, "the registration waits behind the activation", "the registration of a-2", registering, func() ([]int32, bool) {
		waiters := storetest.LockWaitersBehind(t, a.st.Pool, holder.Conn().PgConn().PID())
		return waiters, len(waiters) >= 2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the activation: %v", err)
	}
	if got := testwait.Receive(t, "the activation the other receipt held", activating); got.err != nil || !got.committed {
		t.Fatalf("the activation = %+v, committed %t, %v; want it to commit", got.receipt, got.committed, got.err)
	}
	if err := testwait.Receive(t, "the registration the activation held", registering); !errors.Is(err, policyrev.ErrCandidateAccess) {
		t.Fatalf("the registration the activation held answered %v; want %v", err, policyrev.ErrCandidateAccess)
	}
	if isRegistered(t, a.st, r.Process) {
		t.Fatal("the refused registration left its row")
	}
}

// Only a registration checks a process against the head and the activation, so only it may write a
// row. The controls: a beat of a row that is there rewrites it, and one that never reached the
// database says nothing of the row.
func TestABeatWritesNoRowThatIsNotThere(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	if err := a.st.EndPolicyReplica(t.Context(), "b-1"); err != nil {
		t.Fatal(err)
	}
	before := readAddresses(t, a.st)
	for _, r := range []store.PolicyReplica{a.prepared("b-1", "https://b"), a.prepared("c-1", "https://c")} {
		if err := a.st.BeatPolicyReplica(t.Context(), r); !errors.Is(err, store.ErrReplicaMissing) {
			t.Errorf("the beat of %s, which has no row = %v; want %v", r.Process, err, store.ErrReplicaMissing)
		}
	}
	if after := readAddresses(t, a.st); !reflect.DeepEqual(after, before) {
		t.Errorf("the beats of processes with no row moved the inventory from %+v to %+v", before, after)
	}
	there := a.prepared("a-1", "https://a")
	there.Serving, there.Draining = false, true
	if err := a.st.BeatPolicyReplica(t.Context(), there); err != nil {
		t.Fatalf("control: the beat of a-1, which has a row: %v", err)
	}
	requireRowWritten(t, a.st, there)
	unreached, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.st.BeatPolicyReplica(unreached, there); err == nil || errors.Is(err, store.ErrReplicaMissing) {
		t.Errorf("control: a beat that never reached the database = %v; want an error, and not %v", err, store.ErrReplicaMissing)
	}
}

// oldAtC and preparedAtC are a process at an address the database does not record yet, so a write
// that is refused must leave neither the row nor the address.
func oldAtC(a *activation) store.PolicyReplica { return a.old("c-1", "https://c") }

func preparedAtC(a *activation) store.PolicyReplica { return a.prepared("c-1", "https://c") }

// requireRowRefused fails t unless err is the database's refusal of r for the head it cannot hold,
// and the addresses and their processes are as they were before.
func requireRowRefused(t *testing.T, st *store.Store, r store.PolicyReplica, err error, before []store.PolicyAddress) {
	t.Helper()
	if !isCheckViolation(err) || !strings.Contains(err.Error(), r.Process) {
		t.Fatalf("the write of %+v answered %v; want a check violation that names %s", r, err, r.Process)
	}
	if after := readAddresses(t, st); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused write of %s moved the registered processes from %+v to %+v", r.Process, before, after)
	}
}

func requireRowWritten(t *testing.T, st *store.Store, r store.PolicyReplica) {
	t.Helper()
	after := readAddresses(t, st)
	if !slices.ContainsFunc(after, func(address store.PolicyAddress) bool {
		return address.Serves == r.Serves && slices.Contains(address.Processes, asListed(r, true))
	}) {
		t.Fatalf("the registered processes after the write = %+v; want %+v among them", after, asListed(r, true))
	}
}

// Every create, approval, reuse and release reads the head for share, and an activation holds it for
// update. One that waited for the process list with the head held would hold them all.
func TestAnActivationThatCannotLockTheInventoryGivesTheHeadBack(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	writing := holding(t, a.st, `lock table policy_replicas in row exclusive mode`)
	got := testwait.Receive(t, "the activation that cannot lock the process list", a.start(t, a.st))
	if got.committed || !errors.Is(got.err, policyrev.ErrActivationIncomplete) {
		t.Fatalf("the activation while a write holds the process list: committed %t, %v; want policyrev.ErrActivationIncomplete", got.committed, got.err)
	}
	if _, err := a.st.Pool.Exec(t.Context(), `select from policy_head where singleton for share nowait`); err != nil {
		t.Fatalf("read the head for share after the activation gave up: %v", err)
	}
	if err := writing.Rollback(t.Context()); err != nil {
		t.Fatalf("end the write: %v", err)
	}
	a.activate(t)
}

func TestAProcessThatWritesItsRowWaitsForTheActivationInProgress(t *testing.T) {
	t.Parallel()
	register := func(ctx context.Context, st *store.Store, r store.PolicyReplica) (policyrev.Head, error) {
		return st.RegisterPolicyReplica(ctx, r)
	}
	// older is how a process of an image from before RegisterPolicyReplica records itself: it takes no
	// lock on the head.
	older := func(ctx context.Context, st *store.Store, r store.PolicyReplica) (policyrev.Head, error) {
		_, err := st.Pool.Exec(ctx, olderBeat, olderBeatArgs(r)...)
		return policyrev.Head{}, err
	}
	beat := func(ctx context.Context, st *store.Store, r store.PolicyReplica) (policyrev.Head, error) {
		if err := st.BeatPolicyReplica(ctx, r); err != nil {
			return policyrev.Head{}, err
		}
		return st.PolicyIdentity(ctx)
	}
	for _, row := range []struct {
		name    string
		replica func(*activation) store.PolicyReplica
		write   func(context.Context, *store.Store, store.PolicyReplica) (policyrev.Head, error)
		refused bool
		missing bool
	}{
		{name: "registration_of_the_old_policy", replica: oldAtC, write: register, refused: true},
		{name: "registration_that_prepares_the_candidate", replica: preparedAtC, write: register},
		{name: "older_images_beat_of_the_old_policy", replica: oldAtC, write: older, refused: true},
		{name: "beat_of_a_process_with_no_row", replica: preparedAtC, write: beat, missing: true},
		{name: "beat_of_a_bound_process", write: beat, replica: func(a *activation) store.PolicyReplica {
			r := a.prepared("b-1", "https://b")
			r.Serving, r.Draining = false, true
			return r
		}},
		{name: "beat_of_a_bound_process_that_dropped_the_candidate", write: beat, refused: true, replica: func(a *activation) store.PolicyReplica {
			return a.old("b-1", "https://b")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			ctx := t.Context()
			bound, before := registered(t, a.st, a.candidate.SnapshotDigest), readAddresses(t, a.st)
			holder, activating := a.startHeldAtItsReceipt(t)

			type written struct {
				head policyrev.Head
				err  error
			}
			r := row.replica(a)
			writing := make(chan written, 1)
			go func() {
				var got written
				got.head, got.err = row.write(ctx, a.st, r)
				writing <- got
			}()
			testwait.UntilBeforeAnswer(t, "the write waits behind the activation", "the write of "+r.Process, writing, func() ([]int32, bool) {
				waiters := storetest.LockWaitersBehind(t, a.st.Pool, holder.Conn().PgConn().PID())
				return waiters, len(waiters) >= 2
			})
			if during := readAddresses(t, a.st); !reflect.DeepEqual(during, before) {
				t.Fatalf("the registered processes while the activation runs = %+v; want %+v", during, before)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the activation: %v", err)
			}

			committed := testwait.Receive(t, "the activation the other receipt held", activating)
			if committed.err != nil || !committed.committed || !slices.Equal(committed.receipt.Processes, bound) {
				t.Fatalf("the activation = %+v, committed %t, %v; want it to commit and bind %+v", committed.receipt, committed.committed, committed.err, bound)
			}
			got := testwait.Receive(t, "the write the activation held", writing)
			if row.refused {
				requireRowRefused(t, a.st, r, got.err, before)
				return
			}
			if row.missing {
				if after := readAddresses(t, a.st); !errors.Is(got.err, store.ErrReplicaMissing) || !reflect.DeepEqual(after, before) {
					t.Fatalf("the beat of %s, which has no row = %v, and the registered processes went from %+v to %+v; want %v and no change", r.Process, got.err, before, after, store.ErrReplicaMissing)
				}
				return
			}
			if got.err != nil || got.head.Revision != committed.receipt.Revision {
				t.Fatalf("the write of %s read the head %+v, %v; want the one the activation committed, revision %d", r.Process, got.head, got.err, committed.receipt.Revision)
			}
			requireRowWritten(t, a.st, r)
		})
	}
}

func TestARowIsRefusedOnlyOnceTheHeadHasPassedIt(t *testing.T) {
	t.Parallel()
	// Every row here is admitted before the activation, and admitted says whether the same row is
	// after it.
	for _, row := range []struct {
		name     string
		admitted bool
		change   func(*store.PolicyReplica)
		replica  func(*activation, string, string) store.PolicyReplica
	}{
		{name: "serves_the_policy_before_it", replica: (*activation).old},
		{name: "prepares_it", admitted: true, replica: (*activation).prepared},
		{name: "serves_it", admitted: true, replica: (*activation).adopted},
		{name: "prepares_its_generation_of_another_file", replica: (*activation).prepared, change: func(r *store.PolicyReplica) {
			r.PreparedProfileFileDigest = "other"
		}},
		{name: "prepares_its_generation_of_another_configuration", replica: (*activation).prepared, change: func(r *store.PolicyReplica) {
			r.PreparedConfigurationDigest = "other"
		}},
		{name: "serves_its_generation_of_another_file", replica: (*activation).adopted, change: func(r *store.PolicyReplica) {
			r.ProfileFileDigest = "other"
		}},
		{name: "serves_its_generation_of_another_configuration", replica: (*activation).adopted, change: func(r *store.PolicyReplica) {
			r.ConfigurationDigest = "other"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			r := row.replica(a, "b-2", "https://b")
			if row.change != nil {
				row.change(&r)
			}
			beatReplicas(t, a.st, r)
			requireRowWritten(t, a.st, r)
			if err := a.st.EndPolicyReplica(t.Context(), r.Process); err != nil {
				t.Fatal(err)
			}

			a.activate(t)
			before := readAddresses(t, a.st)
			_, err := a.st.RegisterPolicyReplica(t.Context(), r)
			if !row.admitted {
				requireRowRefused(t, a.st, r, err, before)
				return
			}
			if err != nil {
				t.Fatalf("the registration of %+v after the activation: %v", r, err)
			}
			requireRowWritten(t, a.st, r)
		})
	}
}

// One process has two identities over its life: it serves the head and prepares the candidate, and
// serves the candidate after the activation. Its row must follow, or its address looks as if no
// process serves the head, and the next activation reads a policy the process no longer has.
func TestABeatRewritesTheServedPolicyOfAProcessThatCrossedAnActivation(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	head := policyrev.Head{Revision: a.first.Revision, ProfileGeneration: a.candidate.ProfileGeneration,
		ProfileFileDigest: a.candidate.ProfileFileDigest, ConfigurationDigest: a.candidate.ConfigurationDigest}
	serves := func() bool {
		t.Helper()
		found, err := a.st.ServingSuccessor(t.Context(), "https://b", head)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	a.activate(t)
	if serves() {
		t.Fatal("control: b-1 is recorded as serving the activated policy before any beat of it says so")
	}
	crossed := a.adopted("b-1", "https://b")
	beatReplicas(t, a.st, crossed)
	addresses := readAddresses(t, a.st)
	if want := (store.PolicyAddress{Serves: "https://b", Processes: []store.PolicyReplica{asListed(crossed, true)}}); len(addresses) != 2 || !reflect.DeepEqual(addresses[1], want) {
		t.Fatalf("the addresses after b-1 beat under the policy it switched to = %+v; want %+v and no candidate left on it", addresses, want)
	}
	if !serves() {
		t.Fatal("no process at b is recorded as serving the activated policy after b-1 beat under it")
	}
}

// movableClock is another pool of a's database, on which clock_timestamp is the server's clock put
// ahead by what ahead was last given. An activation reads a candidate's age on the database's clock, so
// a test moves that clock rather than wait: under a search_path that names pg_catalog last, this
// schema's clock_timestamp is the one the activation's statements call. Every other pool of the test
// keeps the server's.
func (a *activation) movableClock(t *testing.T) (st *store.Store, ahead func(time.Duration) error) {
	t.Helper()
	ctx := t.Context()
	for _, statement := range []string{
		`create table clock_ahead (ahead interval not null)`,
		`insert into clock_ahead (ahead) values ('0')`,
		`create function clock_timestamp() returns timestamptz language sql volatile as 'select pg_catalog.clock_timestamp() + ahead from clock_ahead'`,
	} {
		if _, err := a.st.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	config := a.st.Pool.Config()
	config.ConnConfig.RuntimeParams["search_path"] = tablesSchema(t, a.st) + ", pg_catalog"
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the pool that reads the moved clock: %v", err)
	}
	t.Cleanup(pool.Close)
	return &store.Store{Pool: pool}, func(by time.Duration) error {
		if _, err := a.st.Pool.Exec(ctx, `update clock_ahead set ahead = $1`, by); err != nil {
			return fmt.Errorf("move the clock: %w", err)
		}
		return nil
	}
}

func TestAnActivationReadsTheAgeOfItsCandidateAfterItsLastLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ahead time.Duration
		want  error
	}{
		{name: "the_limit_passes_while_it_waits", ahead: policyrev.ValidationLimit, want: policyrev.ErrActivationStale},
		{name: "half_the_limit_passes_while_it_waits", ahead: policyrev.ValidationLimit / 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			st, ahead := a.movableClock(t)
			before := readPolicyRows(t, a.st)

			holder := holding(t, a.st, `select from policy_head where singleton for share`)
			answered := a.start(t, st)
			storetest.AwaitLockWaiters(t, a.st.Pool, holder, 1)
			if err := ahead(row.ahead); err != nil {
				t.Fatal(err)
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatalf("release the head: %v", err)
			}
			got := testwait.Receive(t, "the activation the head's lock held", answered)
			if !errors.Is(got.err, row.want) || got.committed != (row.want == nil) {
				t.Fatalf("the activation = %+v, committed %t, %v; want %v", got.receipt, got.committed, got.err, row.want)
			}
			if row.want != nil {
				requireUnmoved(t, a.st, before)
			}
		})
	}
}

// TestAnActivationReadsTheAgeOfItsCandidateAfterItsLastWrite: a candidate that is young enough once the
// last lock is held, and too old once the activation has written, commits nothing. The clock moves for a
// conversion once its rows are written and read back, and for a routine raise while its receipt waits.
//
// Control: testdata/mutants/store-candidate-age-read-once.patch.
func TestAnActivationReadsTheAgeOfItsCandidateAfterItsLastWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		converts bool
		ahead    time.Duration
		want     error
	}{
		{name: "the_limit_passes_once_a_conversion_is_written", converts: true, ahead: policyrev.ValidationLimit, want: policyrev.ErrActivationStale},
		{name: "half_the_limit_passes_once_a_conversion_is_written", converts: true, ahead: policyrev.ValidationLimit / 2},
		{name: "the_limit_passes_while_a_routine_raise_writes", ahead: policyrev.ValidationLimit, want: policyrev.ErrActivationStale},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			st, ahead := a.movableClock(t)
			written := false
			if row.converts {
				a.converting(func() error {
					written = true
					return ahead(row.ahead)
				})
			}
			before := readPolicyRows(t, a.st)
			var got activated
			if row.converts {
				got = testwait.Receive(t, "the activation that converts", a.start(t, st))
			} else {
				holder := holding(t, a.st, `lock table policy_activations in share mode`)
				answered := a.start(t, st)
				storetest.AwaitLockWaiters(t, a.st.Pool, holder, 1)
				if err := ahead(row.ahead); err != nil {
					t.Fatal(err)
				}
				if err := holder.Rollback(t.Context()); err != nil {
					t.Fatalf("release the receipts: %v", err)
				}
				got = testwait.Receive(t, "the activation whose receipt waited", answered)
			}
			if written != row.converts {
				t.Fatalf("the activation wrote and read back a conversion: %t; want %t, or the clock did not move where this case says (%v)", written, row.converts, got.err)
			}
			if !errors.Is(got.err, row.want) || got.committed != (row.want == nil) {
				t.Fatalf("the activation = %+v, committed %t, %v; want %v", got.receipt, got.committed, got.err, row.want)
			}
			if row.want != nil {
				requireUnmoved(t, a.st, before)
				assertChangeCounts(t, a.st, 1, 0, 0)
			}
		})
	}
}

func TestAnOlderImageCannotRaiseTheGenerationByStarting(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	ctx := t.Context()
	// That image records itself with the next generation at each address, and commits it once no
	// address is left to wait for.
	for _, r := range []store.PolicyReplica{a.adopted("a-2", "https://a"), a.adopted("b-2", "https://b")} {
		if _, err := a.st.Pool.Exec(ctx, olderBeat, olderBeatArgs(r)...); err != nil {
			t.Fatalf("the older image's beat of %s: %v", r.Process, err)
		}
	}
	var waiting []string
	if err := a.st.Pool.QueryRow(ctx, olderWaiting, a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest, a.candidate.ConfigurationDigest, a.candidate.SnapshotDigest).
		Scan(&waiting); err != nil || len(waiting) != 0 {
		t.Fatalf("control: the older image waits at %q, %v; want it to go on to its commit", waiting, err)
	}
	before := readPolicyRows(t, a.st)
	if err := olderCommit(ctx, a.st, a.candidate); !isCheckViolation(err) {
		t.Fatalf("the older image's commit of generation %d over generation %d = %v; want a check violation", a.candidate.ProfileGeneration, a.first.ProfileGeneration, err)
	}
	requireUnmoved(t, a.st, before)

	receipt := a.activate(t)
	refreshed := revisionCandidate(t, receipt.Revision, "refreshed", true, a.candidate.Started.Add(time.Second), nil)
	refreshed.ProfileGeneration, refreshed.ProfileFileDigest = a.candidate.ProfileGeneration, a.candidate.ProfileFileDigest
	if err := olderCommit(ctx, a.st, refreshed); err != nil {
		t.Fatalf("control: the older image's commit of another load of the head's generation: %v", err)
	}
	if after := readPolicyRows(t, a.st); after.head.Revision == receipt.Revision || after.head.SnapshotDigest != refreshed.SnapshotDigest || after.activations != before.activations+1 {
		t.Fatalf("the policy after that commit = %+v; want a revision after %d with snapshot %s, and one receipt", after, receipt.Revision, refreshed.SnapshotDigest)
	}
}

func TestARowSilentForOverAnHourLeavesOnlyWhenItIsRetired(t *testing.T) {
	t.Parallel()
	const overAnHour = 61 * time.Minute
	t.Run("an_older_beat_keeps_it", func(t *testing.T) {
		t.Parallel()
		a := newActivation(t)
		silenceReplicaPast(t, a.st, "a-1", overAnHour)
		beat := func() {
			t.Helper()
			if _, err := a.st.Pool.Exec(t.Context(), olderBeat, olderBeatArgs(a.old("b-2", "https://b"))...); err != nil {
				t.Fatalf("the older image's beat of b-2: %v", err)
			}
		}
		beat()
		if !isRegistered(t, a.st, "a-1") || !isRegistered(t, a.st, "b-2") {
			t.Fatalf("the registered processes after the older image's beat of b-2 = %+v; want a-1 and b-2 among them", registered(t, a.st, ""))
		}
		if _, err := a.st.Pool.Exec(t.Context(), `alter table policy_replicas disable trigger policy_replicas_keep_silent`); err != nil {
			t.Fatal(err)
		}
		beat()
		if isRegistered(t, a.st, "a-1") {
			t.Fatal("control: with the table's guard off, the older image's beat left a-1; want it deleted, or this beat proves nothing")
		}
	})
	for _, row := range []struct {
		name   string
		retire func(context.Context, *store.Store) error
	}{
		{name: "clean_stop", retire: func(ctx context.Context, st *store.Store) error {
			return st.EndPolicyReplica(ctx, "a-1")
		}},
		{name: "exited", retire: func(ctx context.Context, st *store.Store) error {
			r := locked(store.PolicyReplica{Process: "a-1", Pod: "pod-of-a-1"})
			if _, err := st.Pool.Exec(ctx, `update policy_replicas set exit_lock = $2 where process = $1`, r.Process, r.ExitLock); err != nil {
				return err
			}
			_, err := st.RetireExitedReplica(ctx, r)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			silenceReplicaPast(t, a.st, "a-1", overAnHour)
			if err := row.retire(t.Context(), a.st); err != nil {
				t.Fatal(err)
			}
			if isRegistered(t, a.st, "a-1") || !isRegistered(t, a.st, "b-1") {
				t.Fatalf("the registered processes after it = %+v; want b-1 alone", registered(t, a.st, ""))
			}
		})
	}
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("an_older_retire_of_its_address_keeps_it_with_force_%t", force), func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			silenceReplicaPast(t, a.st, "a-1", overAnHour)
			var retired bool
			var live int
			err := a.st.Pool.QueryRow(t.Context(), olderRetire, "https://a", force).Scan(&retired, &live)
			if refused := (*pgconn.PgError)(nil); !errors.As(err, &refused) || refused.Code != "23503" {
				t.Fatalf("the older image's retire of https://a = %t, %v; want the table's foreign key to refuse it", retired, err)
			}
			if !isRegistered(t, a.st, "a-1") {
				t.Fatalf("the registered processes after it = %+v; want a-1 among them", registered(t, a.st, ""))
			}
		})
	}
	for _, row := range []struct {
		name    string
		past    time.Duration
		deleted int64
	}{
		{name: "an_older_clean_stop_within_the_hour", past: 30 * time.Minute, deleted: 1},
		{name: "an_older_clean_stop_past_the_hour", past: overAnHour, deleted: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newActivation(t)
			silenceReplicaPast(t, a.st, "a-1", row.past)
			tag, err := a.st.Pool.Exec(t.Context(), olderStop, "a-1")
			if err != nil || tag.RowsAffected() != row.deleted {
				t.Fatalf("the older image's clean stop of a-1 deleted %d rows, %v; want %d", tag.RowsAffected(), err, row.deleted)
			}
		})
	}
}

func TestABeatAtRepeatableReadIsNotAdmittedByTheHeadBeforeTheActivation(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	ctx := t.Context()
	repeatable := &store.Store{Pool: storetest.RepeatableReadByDefault(t, a.st)}
	r := a.old("b-2", "https://b")
	if _, err := repeatable.Pool.Exec(ctx, olderBeat, olderBeatArgs(r)...); err != nil {
		t.Fatalf("control: the older image's beat at repeatable read, with no activation: %v", err)
	}
	if !isRegistered(t, a.st, r.Process) {
		t.Fatal("control: the older image's beat at repeatable read, with no activation, wrote no row")
	}
	if err := a.st.EndPolicyReplica(ctx, r.Process); err != nil {
		t.Fatal(err)
	}
	before := readAddresses(t, a.st)

	// The statement fixes the transaction's snapshot before the activation starts.
	beating := holding(t, repeatable, `select 1 from policy_head`)
	holder, activating := a.startHeldAtItsReceipt(t)
	beat := make(chan error, 1)
	go func() {
		_, err := beating.Exec(ctx, olderBeat, olderBeatArgs(r)...)
		beat <- err
	}()
	testwait.UntilBeforeAnswer(t, "it waits behind the activation", "the older image's beat", beat, func() ([]int32, bool) {
		waiters := storetest.LockWaitersBehind(t, a.st.Pool, holder.Conn().PgConn().PID())
		return waiters, len(waiters) >= 2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the activation: %v", err)
	}
	if got := testwait.Receive(t, "the activation the other receipt held", activating); got.err != nil || !got.committed {
		t.Fatalf("the activation = %+v, committed %t, %v; want it to commit", got.receipt, got.committed, got.err)
	}
	err := testwait.Receive(t, "the beat the activation held", beat)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "40001" {
		t.Fatalf("the beat whose snapshot is older than the activation = %v; want it refused with SQLSTATE 40001", err)
	}
	if err := beating.Rollback(ctx); err != nil {
		t.Fatalf("end the refused beat: %v", err)
	}
	if after := readAddresses(t, a.st); !reflect.DeepEqual(after, before) {
		t.Fatalf("the registered processes after the refused beat = %+v; want %+v", after, before)
	}
}

// Such a beat holds the table before its trigger reads the head, and an activation holds the head
// before it asks for the table. The trigger must not wait for the head there: the activation, which
// does not wait for the table, would be refused for as long as the beat held it.
func TestABeatAtRepeatableReadFailsAtOnceWhileAnActivationHoldsTheHead(t *testing.T) {
	t.Parallel()
	a := newActivation(t)
	ctx := t.Context()
	repeatable := &store.Store{Pool: storetest.RepeatableReadByDefault(t, a.st)}
	beating := holding(t, repeatable, `lock table policy_replicas in row exclusive mode`)
	holding(t, a.st, `select revision from policy_head where singleton for update`)

	_, err := beating.Exec(ctx, olderBeat, olderBeatArgs(a.old("b-2", "https://b"))...)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "55P03" {
		t.Fatalf("the beat while the head is held = %v; want it refused with SQLSTATE 55P03", err)
	}
	if err := beating.Rollback(ctx); err != nil {
		t.Fatalf("end the refused beat: %v", err)
	}
	if isRegistered(t, a.st, "b-2") {
		t.Fatal("the refused beat left its row")
	}
}

func TestASharedHeadReadThatWaitsBehindACommitReadsTheRevisionItCommitted(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	candidate := revisionCandidate(t, 0, "first", true, start, nil)
	candidate.ProfileGeneration, candidate.ProfileFileDigest = 2, "file"
	first, err := st.CommitPolicyRevision(ctx, candidate)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the commit of the next revision: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select 1 from policy_head where singleton for update`); err != nil {
		t.Fatalf("lock the head as a commit does: %v", err)
	}
	var second int64
	if err := holder.QueryRow(ctx, `insert into policy_revisions
		(snapshot_digest,profile_generation,profile_file_digest,configuration_digest,descriptor_version,snapshot)
		values ('second',2,'file','configuration',1,'{}') returning revision`).Scan(&second); err != nil {
		t.Fatalf("insert the next revision: %v", err)
	}
	if _, err := holder.Exec(ctx, `update policy_head set revision=$1 where singleton`, second); err != nil {
		t.Fatalf("move the head to the next revision: %v", err)
	}
	type headRead struct {
		head policyrev.Head
		err  error
	}
	answered := make(chan headRead, 1)
	go func() {
		var read headRead
		read.err = pgx.BeginFunc(ctx, st.Pool, func(tx pgx.Tx) error {
			var err error
			read.head, err = store.SharePolicyHead(ctx, tx)
			return err
		})
		answered <- read
	}()
	storetest.AwaitLockWaiters(t, st.Pool, holder, 1)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the next revision: %v", err)
	}
	got := testwait.Receive(t, "the shared head read the commit held", answered)
	if got.err != nil {
		t.Fatalf("the shared head read: %v", got.err)
	}
	got.head.ValidatedAt = got.head.ValidatedAt.UTC()
	want := policyrev.Head{Revision: second, SnapshotDigest: "second", ProfileGeneration: 2, ProfileFileDigest: "file",
		ConfigurationDigest: "configuration", DescriptorVersion: 1, ValidatedRevision: first.Revision, ValidatedAt: first.ValidatedAt}
	if !reflect.DeepEqual(got.head, want) {
		t.Fatalf("the shared head read that waited behind the commit of revision %d answered %+v; want that revision's identity %+v", second, got.head, want)
	}
}

func TestACommitBehindAnotherCommitReadsTheHeadItLeft(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"head_moved", "validated"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			ctx := t.Context()
			start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
			first, err := st.CommitPolicyRevision(ctx, revisionCandidate(t, 0, "first", true, start, nil))
			if err != nil {
				t.Fatal(err)
			}
			holder, err := st.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the other commit: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, `select 1 from policy_head where singleton for update`); err != nil {
				t.Fatalf("lock the head as a commit does: %v", err)
			}
			switch row {
			case "head_moved":
				var second int64
				if err := holder.QueryRow(ctx, `insert into policy_revisions
					(snapshot_digest,profile_generation,profile_file_digest,configuration_digest,descriptor_version,snapshot)
					values ('second',0,'','configuration',1,'{}') returning revision`).Scan(&second); err != nil {
					t.Fatalf("insert the next revision: %v", err)
				}
				if _, err := holder.Exec(ctx, `update policy_head set revision=$1 where singleton`, second); err != nil {
					t.Fatalf("move the head to the next revision: %v", err)
				}
			case "validated":
				if _, err := holder.Exec(ctx, `update policy_head set validated_at=$1 where singleton`, start.Add(time.Minute)); err != nil {
					t.Fatalf("stamp a later validation of the head: %v", err)
				}
			}
			waiting := &store.Store{Pool: storetest.RepeatableReadByDefault(t, st)}
			candidate := revisionCandidate(t, first.Revision, "third", true, start.Add(2*time.Minute), nil)
			type commit struct {
				head policyrev.Head
				err  error
			}
			answered := make(chan commit, 1)
			go func() {
				var c commit
				c.head, c.err = waiting.CommitPolicyRevision(ctx, candidate)
				answered <- c
			}()
			storetest.AwaitLockWaiters(t, st.Pool, holder, 1)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit the other commit: %v", err)
			}
			got := testwait.Receive(t, "the commit the other commit held", answered)
			switch row {
			case "head_moved":
				if !errors.Is(got.err, policyrev.ErrHeadMoved) {
					t.Fatalf("the commit over revision %d behind the head's move answered %+v, %v; want policyrev.ErrHeadMoved", first.Revision, got.head, got.err)
				}
			case "validated":
				if got.err != nil || got.head.Revision <= first.Revision || got.head.ValidatedRevision != got.head.Revision {
					t.Fatalf("the commit over revision %d behind its validation answered %+v, %v; want a later revision, validated", first.Revision, got.head, got.err)
				}
			}
		})
	}
}
