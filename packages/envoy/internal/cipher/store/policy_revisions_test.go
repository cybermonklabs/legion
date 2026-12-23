package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	for _, name := range []string{"head_moved", "generation_decreased", "file_conflict", "configuration_conflict", "partial_generation", "unchanged", "failed_insert"} {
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
			case "partial_generation":
				candidate.ProfileGeneration++
				candidate.Full = false
				want = policyrev.ErrIncomplete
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

// TestAHigherGenerationWaitsForAProcessOfItAtEveryAddress: the head is at generation 1, and two
// addresses, a and b, each have a process of it in policy_replicas, as envoy-broker and cipherd do,
// which records both in policy_addresses. a's replacement at generation 2 has offered the
// candidate's snapshot, and the commit of generation 2 answers policyrev.ErrActivationWaiting
// naming b alone, leaving the head where it was, as ActivationWaiting does. Each row then opens
// the commit, or keeps it waiting at b:
//
//   - b_replacement opens it: b's replacement offers the candidate's generation, file,
//     configuration and snapshot.
//   - b_retired opens it: an operator retires b with force (RetirePolicyAddress), after a retire
//     without force has refused, b-old being live.
//   - b_stopped waits: b's old process deletes its row as it stops (EndPolicyReplica), which
//     takes no address off the list.
//   - b_aged waits: b's old process stops beating and its row ages past its live_for, though it
//     may still be serving.
//   - b_other_file waits: a process at b of generation 2 and another profile file beats, which
//     no head of the candidate's admits.
//   - b_other_snapshot waits: b's replacement offers another snapshot of generation 2, which it
//     could not publish without a load.
//   - b_replacement_aged waits: b's replacement beats and then its row ages out.
//   - a_withdrawn waits, at a: b's replacement offers the snapshot, but a's replacement withdraws
//     its offer (WithdrawPolicyCandidacy) to prepare again.
//
// Once the head is at generation 2, ActivationWaiting answers no address for a commit of
// generation 2, even of a snapshot no row offers, and names every address for one of generation 3.
// A beat deletes another row aged an hour past its live_for, which a process that died leaves, and
// writes its own process's row again however long it aged.
func TestAHigherGenerationWaitsForAProcessOfItAtEveryAddress(t *testing.T) {
	t.Parallel()
	replica := func(process, serves string, generation int64, file, snapshot string) store.PolicyReplica {
		return store.PolicyReplica{Process: process, Serves: serves, ProfileGeneration: generation, ProfileFileDigest: file, ConfigurationDigest: "configuration",
			SnapshotDigest: snapshot, LiveFor: time.Minute}
	}
	opens := map[string]bool{"b_replacement": true, "b_retired": true, "b_stopped": false, "b_aged": false, "b_other_file": false, "b_other_snapshot": false, "b_replacement_aged": false, "a_withdrawn": false}
	for _, row := range slices.Sorted(maps.Keys(opens)) {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			ctx := t.Context()
			start := time.Date(2026, 12, 22, 16, 26, 0, 0, time.UTC)
			candidate := revisionCandidate(t, 0, "first", true, start, nil)
			candidate.ProfileGeneration, candidate.ProfileFileDigest = 1, "one"
			first, err := st.CommitPolicyRevision(ctx, candidate)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range []store.PolicyReplica{replica("a-old", "https://a", 1, "one", "first"), replica("b-old", "https://b", 1, "one", "first"), replica("a-new", "https://a", 2, "two", "second")} {
				if err := st.BeatPolicyReplica(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			candidate.Base, candidate.SnapshotDigest, candidate.Started = first.Revision, "second", start.Add(time.Minute)
			candidate.ProfileGeneration, candidate.ProfileFileDigest = 2, "two"
			commit := func() (policyrev.Head, error) {
				t.Helper()
				committed, err := st.CommitPolicyRevision(ctx, candidate)
				head, readErr := store.ReadPolicyHead(ctx, st.Pool)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if err != nil && head.Revision != first.Revision {
					t.Fatalf("a refused commit left the head at revision %d; want %d", head.Revision, first.Revision)
				}
				return committed, err
			}
			if _, err := commit(); !errors.Is(err, policyrev.ErrActivationWaiting) || !strings.Contains(err.Error(), "https://b") || strings.Contains(err.Error(), "https://a") {
				t.Fatalf("commit of generation 2 with b at generation 1 alone = %v; want %v naming b alone", err, policyrev.ErrActivationWaiting)
			}
			if waiting, err := st.ActivationWaiting(ctx, candidate); err != nil || !reflect.DeepEqual(waiting, []string{"https://b"}) {
				t.Fatalf("ActivationWaiting = %v, %v; want [https://b]", waiting, err)
			}
			switch row {
			case "b_replacement":
				err = st.BeatPolicyReplica(ctx, replica("b-new", "https://b", 2, "two", "second"))
			case "b_retired":
				if retired, live, err := st.RetirePolicyAddress(ctx, "https://b", false); err != nil || retired || live != 1 {
					t.Fatalf("RetirePolicyAddress(https://b) without force, b-old live = %t, %d, %v; want it refused with 1 live", retired, live, err)
				}
				var retired bool
				if retired, _, err = st.RetirePolicyAddress(ctx, "https://b", true); err == nil && !retired {
					t.Fatal("RetirePolicyAddress with force found no address https://b")
				}
			case "b_stopped":
				err = st.EndPolicyReplica(ctx, "b-old")
			case "b_aged":
				_, err = st.Pool.Exec(ctx, `update policy_replicas set seen_at = seen_at - live_for - interval '1 second' where process = 'b-old'`)
			case "b_other_file":
				err = st.BeatPolicyReplica(ctx, replica("b-other", "https://b", 2, "other", "second"))
			case "b_other_snapshot":
				err = st.BeatPolicyReplica(ctx, replica("b-new", "https://b", 2, "two", "stale"))
			case "b_replacement_aged":
				if err = st.BeatPolicyReplica(ctx, replica("b-new", "https://b", 2, "two", "second")); err == nil {
					_, err = st.Pool.Exec(ctx, `update policy_replicas set seen_at = seen_at - live_for - interval '1 second' where process = 'b-new'`)
				}
			case "a_withdrawn":
				if err = st.BeatPolicyReplica(ctx, replica("b-new", "https://b", 2, "two", "second")); err == nil {
					err = st.WithdrawPolicyCandidacy(ctx, "a-new")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			committed, err := commit()
			if !opens[row] {
				waitsAt := map[bool]string{true: "https://a", false: "https://b"}[row == "a_withdrawn"]
				if !errors.Is(err, policyrev.ErrActivationWaiting) || !strings.Contains(err.Error(), waitsAt) {
					t.Fatalf("commit of generation 2 = %v; want %v naming %s", err, policyrev.ErrActivationWaiting, waitsAt)
				}
				return
			}
			if err != nil || committed.ProfileGeneration != 2 || committed.Revision == first.Revision {
				t.Fatalf("commit of generation 2 = %+v, %v; want generation 2 committed", committed, err)
			}
			unoffered := candidate
			unoffered.SnapshotDigest = "unoffered"
			if waiting, err := st.ActivationWaiting(ctx, unoffered); err != nil || len(waiting) != 0 {
				t.Fatalf("ActivationWaiting for generation 2, of a snapshot no row offers, with the head at generation 2 = %v, %v; want no address", waiting, err)
			}
			third := candidate
			third.ProfileGeneration, third.ProfileFileDigest, third.SnapshotDigest = 3, "three", "third"
			if waiting, err := st.ActivationWaiting(ctx, third); err != nil || !slices.Contains(waiting, "https://a") {
				t.Fatalf("ActivationWaiting for generation 3 with no process of it = %v, %v; want it naming a", waiting, err)
			}

			if _, err := st.Pool.Exec(ctx, `update policy_replicas set seen_at = seen_at - live_for - interval '61 minutes' where process in ('a-old', 'a-new')`); err != nil {
				t.Fatal(err)
			}
			if err := st.BeatPolicyReplica(ctx, replica("a-new", "https://a", 2, "two", "second")); err != nil {
				t.Fatal(err)
			}
			var pruned, own int
			if err := st.Pool.QueryRow(ctx, `select (select count(*) from policy_replicas where process = 'a-old'),
				(select count(*) from policy_replicas where process = 'a-new' and seen_at + live_for >= clock_timestamp())`).Scan(&pruned, &own); err != nil || pruned != 0 || own != 1 {
				t.Fatalf("after a beat of a-new, with a-old and a-new aged an hour past their live_for: %d a-old rows and %d live a-new rows, %v; want 0 and 1", pruned, own, err)
			}
		})
	}
}

// TestPolicyAddressesListsEveryAddressWithItsLiveProcesses: two addresses, one with two live
// processes and one whose only row aged out. PolicyAddresses lists both, in order, each with its
// live processes alone, by generation. ServingSuccessor finds a serving process of a head's identity
// at its address alone, and not one that does not serve yet. Retiring an address with no live
// process takes it and its rows off, and a beat of a process there records it again.
func TestPolicyAddressesListsEveryAddressWithItsLiveProcesses(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := t.Context()
	for _, r := range []store.PolicyReplica{
		{Process: "b-new", Serves: "https://b", ProfileGeneration: 2, ProfileFileDigest: "two", ConfigurationDigest: "configuration", SnapshotDigest: "s", LiveFor: time.Minute},
		{Process: "b-old", Serves: "https://b", ProfileGeneration: 1, ProfileFileDigest: "one", ConfigurationDigest: "configuration", SnapshotDigest: "s", Serving: true, LiveFor: time.Minute},
		{Process: "a-gone", Serves: "https://a", ProfileGeneration: 1, ProfileFileDigest: "one", ConfigurationDigest: "configuration", SnapshotDigest: "s", Serving: true, LiveFor: time.Minute},
	} {
		if err := st.BeatPolicyReplica(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Pool.Exec(ctx, `update policy_replicas set seen_at = seen_at - live_for - interval '1 second' where process = 'a-gone'`); err != nil {
		t.Fatal(err)
	}
	addresses, err := st.PolicyAddresses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range addresses {
		processes := make([]string, len(a.Processes))
		for i, p := range a.Processes {
			processes[i] = fmt.Sprintf("%s@%d/%t", p.Process, p.ProfileGeneration, p.Serving)
		}
		got = append(got, a.Serves+" "+strings.Join(processes, ","))
	}
	if want := []string{"https://a ", "https://b b-old@1/true,b-new@2/false"}; !slices.Equal(got, want) {
		t.Fatalf("PolicyAddresses = %q; want %q", got, want)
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
	if err := st.BeatPolicyReplica(ctx, store.PolicyReplica{Process: "b-new", Serves: "https://b", ProfileGeneration: 2, ProfileFileDigest: "two", ConfigurationDigest: "configuration", SnapshotDigest: "s", Serving: true, LiveFor: time.Minute}); err != nil {
		t.Fatal(err)
	}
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

	if retired, live, err := st.RetirePolicyAddress(ctx, "https://a", false); err != nil || !retired || live != 0 {
		t.Fatalf("RetirePolicyAddress(https://a), no live process = %t, %d, %v; want it retired", retired, live, err)
	}
	if retired, live, err := st.RetirePolicyAddress(ctx, "https://a", true); err != nil || retired || live != 0 {
		t.Fatalf("a second RetirePolicyAddress(https://a) = %t, %d, %v; want nothing to retire", retired, live, err)
	}
	var rows int
	if err := st.Pool.QueryRow(ctx, `select count(*) from policy_replicas where serves = 'https://a'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a's rows after it was retired: %d, %v; want none", rows, err)
	}
	if err := st.BeatPolicyReplica(ctx, store.PolicyReplica{Process: "a-back", Serves: "https://a", ProfileGeneration: 2, ProfileFileDigest: "two", ConfigurationDigest: "configuration", SnapshotDigest: "s", LiveFor: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if waiting, err := st.ActivationWaiting(ctx, policyrev.Candidate{ProfileGeneration: 3}); err != nil || len(waiting) != 0 {
		t.Fatalf("ActivationWaiting with no head = %v, %v; want no address", waiting, err)
	}
	if addresses, err := st.PolicyAddresses(ctx); err != nil || len(addresses) != 2 || addresses[0].Serves != "https://a" || len(addresses[0].Processes) != 1 {
		t.Fatalf("PolicyAddresses after a-back beat = %+v, %v; want a recorded again with a-back", addresses, err)
	}
}

// TestASharedHeadReadThatWaitsBehindACommitReadsTheRevisionItCommitted: a fenced transaction's
// head read (store.SharePolicyHead) that queues behind a commit of the next revision, which holds
// the head for update as CommitPolicyRevision does, answers that revision whole once the commit
// lands: its revision, snapshot digest, profile generation, file and configuration digests and
// descriptor version beside the validation pair. Under READ COMMITTED a statement that takes the
// share lock and reads the revision row in one join re-reads the locked head row after its wait
// but keeps the revision row it read before it, so the join answers the new revision with no row
// of it: an empty digest and generation 0, which the fence refuses as a generation this process
// cannot reach.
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

// TestACommitBehindAnotherCommitReadsTheHeadItLeft: CommitPolicyRevision locks the head and then
// reads it as READ COMMITTED reads it, whatever the pool's default, so a commit that waits behind
// another pod's commit reads the head that commit left. The waiting commit runs on a pool whose
// transactions begin at REPEATABLE READ unless they name a level
// (storetest.RepeatableReadByDefault), behind a transaction of the test's that holds the head for
// update as a commit does. In head_moved that commit moves the head to the next revision, and the
// waiting commit, over the revision before it, answers policyrev.ErrHeadMoved, which a load takes
// as a moved head and loads again. In validated that commit only stamps a later validation of the
// head's revision, as a full load that finds no change does, and the waiting commit, over that
// revision, commits its own. A commit at the pool's default would fail its lock with SQLSTATE 40001
// once the other commit landed, in both.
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
