package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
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

// TestAnOlderSnapshotWithoutGuidanceRecordsNoGuidanceChange: an unchanged store makes no new
// revision on upgrade, so the head stays the snapshot an older binary committed, whose audited
// fields hold judge and no guidance. The next revision records no guidance change against it: no
// row for a name whose other fields stayed, and no guidance in the row of a name whose owner moved
// or that was removed; a name it adds still records its guidance. The revision after that, over a
// snapshot that holds guidance, records a change of guidance again.
func TestAnOlderSnapshotWithoutGuidanceRecordsNoGuidanceChange(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	first, err := st.CommitPolicyRevision(t.Context(), policyrev.Candidate{SnapshotDigest: "older", ConfigurationDigest: "configuration", DescriptorVersion: 1, Full: true, Started: start,
		Snapshot: json.RawMessage(`{"audited":{` +
			`"KEPT":{"owner":"ada@example.com","tier":"judge","requesters":"","max-grant":"15m0s","judge":900},` +
			`"MOVED":{"owner":"ada@example.com","tier":"agent","requesters":"","max-grant":"1h0m0s","judge":0},` +
			`"GONE":{"owner":"ada@example.com","tier":"agent","requesters":"","max-grant":"0s","judge":0}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	kept := policyrev.Fields{Owner: "ada@example.com", Tier: "judge", MaxGrant: "15m0s", Guidance: "grant for the release job"}
	second, err := st.CommitPolicyRevision(t.Context(), revisionCandidate(t, first.Revision, "second", true, start.Add(time.Minute), map[string]policyrev.Fields{
		"KEPT":  kept,
		"MOVED": {Owner: "bob@example.com", Tier: "agent", MaxGrant: "1h0m0s", Guidance: "grant for the export"},
		"ADDED": {Owner: "ada@example.com", Tier: "judge", MaxGrant: "10m0s", Guidance: "grant for the payroll run"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	changed := kept
	changed.Guidance = "grant for the release job alone"
	third, err := st.CommitPolicyRevision(t.Context(), revisionCandidate(t, second.Revision, "third", true, start.Add(2*time.Minute), map[string]policyrev.Fields{
		"KEPT":  changed,
		"MOVED": {Owner: "bob@example.com", Tier: "agent", MaxGrant: "1h0m0s", Guidance: "grant for the export"},
		"ADDED": {Owner: "ada@example.com", Tier: "judge", MaxGrant: "10m0s", Guidance: "grant for the payroll run"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	type change struct{ Old, New any }
	rowsOf := func(head policyrev.Head) map[string]map[string]change {
		t.Helper()
		rows, err := st.Pool.Query(t.Context(), `select detail::text from audit where kind='policy.changed' and detail->>'policy_revision'=$1`, head.RevisionString())
		if err != nil {
			t.Fatal(err)
		}
		details, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		byName := map[string]map[string]change{}
		for _, raw := range details {
			var detail struct {
				Name    string            `json:"name"`
				Changes map[string]change `json:"changes"`
			}
			if err := json.Unmarshal([]byte(raw), &detail); err != nil {
				t.Fatal(err)
			}
			byName[detail.Name] = detail.Changes
		}
		return byName
	}
	upgrade := rowsOf(second)
	if _, written := upgrade["KEPT"]; written || len(upgrade) != 3 {
		t.Fatalf("the revision over the older snapshot wrote rows %v; want one each for ADDED, GONE and MOVED, and none for KEPT", upgrade)
	}
	if moved := upgrade["MOVED"]; !reflect.DeepEqual(moved, map[string]change{"owner": {"ada@example.com", "bob@example.com"}}) {
		t.Errorf("MOVED's changes are %v; want its owner alone, and no guidance the older snapshot never held", moved)
	}
	if gone := upgrade["GONE"]; len(gone) != 4 || gone["owner"] != (change{"ada@example.com", nil}) {
		t.Errorf("GONE's changes are %v; want its owner, tier, requesters and max-grant removed, and no guidance", gone)
	}
	if added := upgrade["ADDED"]; len(added) != 5 || added["guidance"] != (change{nil, "grant for the payroll run"}) {
		t.Errorf("ADDED's changes are %v; want all five fields added, its guidance among them", added)
	}
	if next := rowsOf(third); !reflect.DeepEqual(next, map[string]map[string]change{"KEPT": {"guidance": {kept.Guidance, changed.Guidance}}}) {
		t.Errorf("the revision over a snapshot that holds guidance wrote %v; want KEPT's guidance change alone", next)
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
