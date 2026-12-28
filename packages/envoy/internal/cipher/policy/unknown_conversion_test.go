package policy_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

// TestAConversionThisBuildDoesNotKnowStopsIt: a later release converted rules that this build still
// reads from its own settings, and the deployment rolls back to this build. Nothing else about the
// head says so: it is at the descriptor version this build commits, and every row in it compiles.
//
//   - A process that starts on it is refused, by the conversion's name, and commits nothing. Where that
//     release also wrote a row this build cannot compile, the name is still what refuses the start: it
//     tells the operator which release to run, and the compiler's error does not.
//   - A process that runs, and has a revision to catch up with, answers ErrPolicyStale for an
//     operation that no fence holds. It never answers from the set it published, and never calls the
//     head unread, since the database answered.
//
// Both go on once the record is gone, so the record was the one thing in their way.
//
// Its controls, in policy/testdata/mutants, are policy-unknown-conversion-served.patch,
// policy-conversion-record-read-after-the-rows.patch and policy-adoption-skips-the-conversion-record.patch.
func TestAConversionThisBuildDoesNotKnowStopsIt(t *testing.T) {
	t.Parallel()
	const later = "fixture-later-conversion"
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	file := converting(t, 1, policytest.AppProfile(convertedApp), convertedApp)
	running := storeBroker(t, r, file)
	peer := storeBroker(t, r, file)
	r.retag("KEY", policy.TagOwner, "bob@example.com")
	mustReread(t, peer, "KEY")
	published, head := running.Get(), r.head().Revision
	if published.Head.Revision == head {
		t.Fatalf("the running process publishes revision %d and so does the head; this test rests on it being behind", head)
	}

	recorded, err := r.st.Pool.Exec(t.Context(), `insert into policy_conversions (name, revision, change_id)
		select $1, revision, change_id from policy_conversions where name = 'github-apps'`, later)
	if err != nil || recorded.RowsAffected() != 1 {
		t.Fatalf("record the later conversion: %d rows, %v; want one", recorded.RowsAffected(), err)
	}
	revisions, changes := r.counts()
	started, err := r.start(storeBrokerLoader(t, r, file))
	if started != nil || !errors.Is(err, policy.ErrConversionUnknown) || !strings.Contains(err.Error(), later) {
		t.Fatalf("a start on a store that records %s = a process: %t, %v; want it refused by that name", later, started != nil, err)
	}
	requireCounts(t, r, revisions, changes)
	uncompiled := storeBrokerLoader(t, r, file)
	source, ok := uncompiled.Policies.(*cedarsource.Source)
	if !ok {
		t.Fatalf("the rig's policy source is a %T; want the real one, whose rows this test spoils", uncompiled.Policies)
	}
	source.DB = &headReads{db: r.st.Pool, unusable: true}
	started, err = r.start(uncompiled)
	if started != nil || !errors.Is(err, policy.ErrConversionUnknown) || !strings.Contains(err.Error(), later) {
		t.Fatalf("a start on that store, with a row that does not compile = a process: %t, %v; want it refused by the name %s", started != nil, err, later)
	}
	set, err := running.AtHeadRevision(t.Context())
	if set != nil || !errors.Is(err, policy.ErrPolicyStale) || !errors.Is(err, policy.ErrConversionUnknown) || errors.Is(err, policy.ErrHeadUnread) {
		t.Fatalf("AtHeadRevision on that store = a set: %t, %v; want no set, and ErrPolicyStale with ErrConversionUnknown inside and no ErrHeadUnread", set != nil, err)
	}
	if running.Get() != published {
		t.Error("the refused load changed what the running process publishes")
	}

	if _, err := r.st.Pool.Exec(t.Context(), `delete from policy_conversions where name = $1`, later); err != nil {
		t.Fatalf("take the later conversion's record out: %v", err)
	}
	storeBroker(t, r, file)
	if set, err = running.AtHeadRevision(t.Context()); err != nil || set.Head.Revision != r.head().Revision {
		t.Fatalf("AtHeadRevision once the record is gone: %v; want the head's set", err)
	}
}
