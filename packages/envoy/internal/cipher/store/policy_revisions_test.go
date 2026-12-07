package store_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func revisionCandidate(t *testing.T, base int64, digest string, full bool, start time.Time, names map[string]store.PolicyFields) store.PolicyCandidate {
	t.Helper()
	snapshot, err := json.Marshal(struct {
		Audited map[string]store.PolicyFields `json:"audited"`
	}{names})
	if err != nil {
		t.Fatal(err)
	}
	return store.PolicyCandidate{Base: base, SnapshotDigest: digest, ConfigurationDigest: "configuration", DescriptorVersion: 1, Snapshot: snapshot, Full: full, Started: start}
}

func TestPolicyChangedReadsThroughTheGrantLog(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	old := store.PolicyFields{Owner: "ada@example.com", Tier: "agent", MaxGrant: "1h"}
	first, err := st.CommitPolicyRevision(t.Context(), revisionCandidate(t, 0, "first", true, start, map[string]store.PolicyFields{"KEY": old}))
	if err != nil {
		t.Fatal(err)
	}
	changed := old
	changed.Owner, changed.Tier, changed.MaxGrant = "bob@example.com", "human", "30m"
	head, err := st.CommitPolicyRevision(t.Context(), revisionCandidate(t, first.Revision, "second", true, start.Add(time.Minute), map[string]store.PolicyFields{"KEY": changed}))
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
				want = store.ErrPolicyHeadMoved
			case "generation_decreased":
				candidate.ProfileGeneration--
				want = store.ErrPolicyConfiguration
			case "file_conflict":
				candidate.ProfileFileDigest = "another"
				want = store.ErrPolicyConfiguration
			case "configuration_conflict":
				candidate.ConfigurationDigest = "another"
				want = store.ErrPolicyConfiguration
			case "partial_generation":
				candidate.ProfileGeneration++
				candidate.Full = false
				want = store.ErrPolicyIncomplete
			case "unchanged":
				candidate.SnapshotDigest = first.SnapshotDigest
			case "failed_insert":
				_, err := st.Pool.Exec(t.Context(), `create function reject_revision() returns trigger language plpgsql as $$ begin raise exception 'fixture insert refused'; end $$; create trigger reject_revision before insert on policy_revisions for each row execute function reject_revision()`)
				if err != nil {
					t.Fatal(err)
				}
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
