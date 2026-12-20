// packages/envoy/internal/cipher/requests/policy_age_test.go
// Approvals and releases need the committed head's shared full-validation observation, of the
// head's revision and younger than PolicyAgeLimit by the machine's clock. Create and denials are
// exempt from that bound alone. Every row runs the machine and its policy on one fake clock
// (clocktest.Fake, through policy.NewCurrentOn), as cmd/cipherd gives both one clock, so an age
// is exactly what the row moves the clock by.
package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// specAge is the bound on a validation's age, 600 seconds, written out rather than read from
// PolicyAgeLimit, so that a change of the constant fails the rows that hold the broker to it.
const specAge = 600 * time.Second

// onAFakeClock puts m, whose fixture loads file (fenceLoader), on a fake clock started now: the
// machine's clock, and a policy of its own on it that reads the store through view, a
// policytest.StaleStore that lists live and counts each listing. That policy's first load
// validates the head at the fake's start.
func onAFakeClock(t *testing.T, m *Machine, file string) (*clocktest.Fake, *policytest.StaleStore) {
	t.Helper()
	view := &policytest.StaleStore{Store: fixtureStore(m)}
	return onAFakeClockOver(t, m, view, file), view
}

// onAFakeClockOver is onAFakeClock reading the store through view.
func onAFakeClockOver(t *testing.T, m *Machine, view *policytest.StaleStore, file string) *clocktest.Fake {
	t.Helper()
	fake := clocktest.New(time.Now())
	m.Clock = fake
	rebind(t, m, fenceLoader(t, view, file))
	if head := headOf(t, m); head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(fake.Now().UTC().Truncate(time.Microsecond)) {
		t.Fatalf("the head after the fake clock's first load = %+v; want it validated at %s", head, fake.Now())
	}
	return fake
}

// agedRow is one approval, release, denial or Create on a fake clock: scene makes the fixture,
// puts it on the clock and makes what act needs, at the clock's start; exempt is Create's and a
// denial's, which the age bound alone does not hold.
type agedRow struct {
	name   string
	exempt bool
	scene  func(t *testing.T) (m *Machine, fake *clocktest.Fake, view *policytest.StaleStore, act func(ctx context.Context) error)
}

func agedRows() []agedRow {
	return []agedRow{
		{"person_approval", false, func(t *testing.T) (*Machine, *clocktest.Fake, *policytest.StaleStore, func(context.Context) error) {
			m, enr, key, approver := newFixture(t)
			fake, view := onAFakeClock(t, m, "")
			req := askDeel(t, m, enr, key)
			return m, fake, view, func(ctx context.Context) error {
				_, err := m.ApplyDecision(ctx, *req.RecordID, true, approver)
				return err
			}
		}},
		{"judge_approval", false, func(t *testing.T) (*Machine, *clocktest.Fake, *policytest.StaleStore, func(context.Context) error) {
			m, enr, key := newJudgeFixture(t)
			fake, view := onAFakeClock(t, m, "")
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			return m, fake, view, func(ctx context.Context) error {
				_, err := m.ApplyJudgeDecision(ctx, *req.RecordID, judgeModel, audit.Judged{Verdict: "grant"}, m.scopeForDecision(ctx, *req.RecordID))
				return err
			}
		}},
		{"values", false, func(t *testing.T) (*Machine, *clocktest.Fake, *policytest.StaleStore, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			fake, view := onAFakeClock(t, m, "")
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			return m, fake, view, func(ctx context.Context) error {
				_, err := m.Values(ctx, grantID, enr, ReleaseCall{})
				return err
			}
		}},
		{"airlock_values", false, func(t *testing.T) (*Machine, *clocktest.Fake, *policytest.StaleStore, func(context.Context) error) {
			m, enr, key, file := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
			fake, view := onAFakeClock(t, m, file)
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			return m, fake, view, func(ctx context.Context) error {
				_, _, err := m.AirlockValues(ctx, grantID)
				return err
			}
		}},
		{"person_denial", true, func(t *testing.T) (*Machine, *clocktest.Fake, *policytest.StaleStore, func(context.Context) error) {
			m, enr, key, approver := newFixture(t)
			fake, view := onAFakeClock(t, m, "")
			req := askDeel(t, m, enr, key)
			return m, fake, view, func(ctx context.Context) error {
				_, err := m.ApplyDecision(ctx, *req.RecordID, false, approver)
				return err
			}
		}},
		{"judge_denial", true, func(t *testing.T) (*Machine, *clocktest.Fake, *policytest.StaleStore, func(context.Context) error) {
			m, enr, key := newJudgeFixture(t)
			fake, view := onAFakeClock(t, m, "")
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			return m, fake, view, func(ctx context.Context) error {
				_, err := m.DenyJudged(ctx, *req.RecordID, judgeModel, audit.Judged{Verdict: "deny"}, "the reason names no approved post", m.scopeForDecision(ctx, *req.RecordID), DeniedByVerdict)
				return err
			}
		}},
		{"create", true, func(t *testing.T) (*Machine, *clocktest.Fake, *policytest.StaleStore, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			fake, view := onAFakeClock(t, m, "")
			compact := signRequest(t, m, key, "read it", "AUTO_TOKEN")
			return m, fake, view, func(ctx context.Context) error {
				req, err := m.Create(ctx, enr, compact, "")
				if err == nil && req.State != "granted" {
					return fmt.Errorf("Create answered %s; want a grant at once", req.State)
				}
				return err
			}
		}},
	}
}

// askDeel is a request of the session enr for DEEL_API_KEY, the operator's human-tier secret,
// which waits for the operator.
func askDeel(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) Request {
	t.Helper()
	req, err := m.Create(t.Context(), enr, signRequest(t, m, key, "close the books", "DEEL_API_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create(DEEL_API_KEY) = %+v, %v; want it pending", req, err)
	}
	return req
}

// TestAPodWhosePolicyIsTenMinutesOldRefusesApprovalsAndReleases: one pod whose policy and machine
// run on one fake clock, validated at the clock's start, and no full load after it. At 599 seconds
// of the observation's age a person's and the judge's approval, Values and AirlockValues run; at
// 600 each refuses policy.ErrPolicyStale without a load and commits nothing. A person's and the
// judge's denial and Create run at both ages, with no load: they are exempt from the age bound.
// The exemption holds only at an exact head identity: at 600 seconds, behind a head another pod
// activated at the next profile generation, Create and a denial refuse policy.ErrPolicyStale too.
// A full load whose commit fails (a trigger refuses the head's update) and one whose listing fails
// leave the observation 600 seconds old, so the next approval refuses; the next successful full
// load validates the head at its own listing start, and the approval after it runs.
func TestAPodWhosePolicyIsTenMinutesOldRefusesApprovalsAndReleases(t *testing.T) {
	t.Parallel()
	for _, row := range agedRows() {
		for _, age := range []time.Duration{specAge - time.Second, specAge} {
			t.Run(fmt.Sprintf("%s/%.0fs", row.name, age.Seconds()), func(t *testing.T) {
				t.Parallel()
				m, fake, view, act := row.scene(t)
				fake.Advance(age)
				before, lists := committedOf(t, m), view.ListCount.Load()
				err := act(t.Context())
				refused := !row.exempt && age >= specAge
				switch {
				case refused && !errors.Is(err, policy.ErrPolicyStale):
					t.Fatalf("%s at %s of the observation's age answered %v; want policy.ErrPolicyStale", row.name, age, err)
				case !refused && err != nil:
					t.Fatalf("%s at %s of the observation's age answered %v; want it to run", row.name, age, err)
				}
				if got := view.ListCount.Load() - lists; got != 0 {
					t.Fatalf("%s at %s listed the store %d times; want no load", row.name, age, got)
				}
				if after := committedOf(t, m); refused && after != before {
					t.Fatalf("%s refused at %s committed rows: %+v before, %+v after; want none", row.name, age, before, after)
				}
			})
		}
	}
	for _, path := range []string{"create", "person_denial"} {
		t.Run(path+"/600s_beside_another_generation", func(t *testing.T) {
			t.Parallel()
			m, enr, key, approver := newFixture(t)
			fake, view := onAFakeClock(t, m, "")
			req := askDeel(t, m, enr, key)
			compact := signRequest(t, m, key, "read it", "AUTO_TOKEN")
			fake.Advance(specAge)
			policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, policytest.ProfilesFile(), fixtureService)
			before, lists := committedOf(t, m), view.ListCount.Load()
			var err error
			if path == "create" {
				_, err = m.Create(t.Context(), enr, compact, "")
			} else {
				_, err = m.ApplyDecision(t.Context(), *req.RecordID, false, approver)
			}
			if !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("%s behind a head of the next generation answered %v; want policy.ErrPolicyStale", path, err)
			}
			if got := view.ListCount.Load() - lists; got != 0 {
				t.Fatalf("%s listed the store %d times; want no load, which no generation of this pod reaches", path, got)
			}
			if after := committedOf(t, m); after != before {
				t.Fatalf("%s committed rows: %+v before, %+v after; want none", path, before, after)
			}
		})
	}
	for _, failure := range []string{"failed_commit", "failed_load"} {
		t.Run(failure+"_then_one_full_load", func(t *testing.T) {
			t.Parallel()
			m, enr, key, approver := newFixture(t)
			fake, view := onAFakeClock(t, m, "")
			pending := askDeel(t, m, enr, key)
			fake.Advance(specAge)
			if failure == "failed_commit" {
				if _, err := storetest.AdminPool(t, m.Store.Pool).Exec(t.Context(), `create function refuse_head_stamp() returns trigger language plpgsql as $$ begin raise exception 'fixture: the head''s update is refused'; end $$;
					create trigger refuse_head_stamp before update on policy_head for each row execute function refuse_head_stamp()`); err != nil {
					t.Fatal(err)
				}
			} else {
				fixtureStore(m).FailNext("list", errors.New("fixture: the listing failed"))
			}
			stale := headOf(t, m)
			if err := m.Policy.Refresh(t.Context()); err == nil {
				t.Fatalf("the %s's full load answered no error", failure)
			}
			if head := headOf(t, m); !head.ValidatedAt.Equal(stale.ValidatedAt) {
				t.Fatalf("the %s moved the observation from %s to %s", failure, stale.ValidatedAt, head.ValidatedAt)
			}
			lists := view.ListCount.Load()
			if _, err := m.ApplyDecision(t.Context(), *pending.RecordID, true, approver); !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("the approval after the %s answered %v; want policy.ErrPolicyStale", failure, err)
			}
			if got := view.ListCount.Load() - lists; got != 0 {
				t.Fatalf("the refused approval listed the store %d times; want no load", got)
			}
			if failure == "failed_commit" {
				if _, err := storetest.AdminPool(t, m.Store.Pool).Exec(t.Context(), `drop trigger refuse_head_stamp on policy_head`); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Policy.Refresh(t.Context()); err != nil {
				t.Fatalf("the successful full load: %v", err)
			}
			if head := headOf(t, m); !head.ValidatedAt.Equal(fake.Now().UTC().Truncate(time.Microsecond)) || head.ValidatedRevision != head.Revision {
				t.Fatalf("the successful full load left the observation %d at %s; want the head validated at its listing start %s", head.ValidatedRevision, head.ValidatedAt, fake.Now())
			}
			if dec, err := m.ApplyDecision(t.Context(), *pending.RecordID, true, approver); err != nil || dec.State != "granted" {
				t.Fatalf("the approval after one full load = %+v, %v; want it granted", dec, err)
			}
		})
	}
}

// TestAHeldListValidatesNothing: a full load whose List the store answers from its last result
// (secretstore.HeldLister), as 1Password's budget hold does, is no listing of the store, so it
// leaves the shared full-validation observation where the last List that read the store left it.
// Each approval and release runs on one fake clock from a first load that listed the store at the
// clock's start. Two held loads follow, five minutes apart and then at the row's age, and neither
// moves the observation, whether the held List answered the kept listing or an empty one. At 599
// seconds from that first listing the approval or release runs; at 600 it refuses
// policy.ErrPolicyStale with no load and nothing committed. The first load after the hold whose
// List reads the store validates the head at that load's start, and the refused approval or
// release then runs.
func TestAHeldListValidatesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range agedRows() {
		if row.exempt {
			continue
		}
		for _, listed := range []string{"kept", "empty"} {
			for _, age := range []time.Duration{specAge - time.Second, specAge} {
				t.Run(fmt.Sprintf("%s/%s/%.0fs", row.name, listed, age.Seconds()), func(t *testing.T) {
					t.Parallel()
					m, fake, view, act := row.scene(t)
					validated := headOf(t, m)
					view.Held = true
					if listed == "empty" {
						view.Listed = []secretstore.Listing{}
					}
					for _, step := range []time.Duration{5 * time.Minute, age - 5*time.Minute} {
						fake.Advance(step)
						if err := m.Policy.Refresh(t.Context()); err != nil {
							t.Fatalf("the held load %s after the first listing: %v", fake.Now().Sub(validated.ValidatedAt).Truncate(time.Second), err)
						}
						if head := headOf(t, m); head.Revision != validated.Revision || head.ValidatedRevision != validated.ValidatedRevision || !head.ValidatedAt.Equal(validated.ValidatedAt) {
							t.Fatalf("a held load moved the head from %+v to %+v; want revision %d validated at %s, as the first listing left it", validated, head, validated.Revision, validated.ValidatedAt)
						}
					}
					before, lists := committedOf(t, m), view.ListCount.Load()
					err := act(t.Context())
					refused := age >= specAge
					switch {
					case refused && !errors.Is(err, policy.ErrPolicyStale):
						t.Fatalf("%s %s after the last listing that read the store answered %v; want policy.ErrPolicyStale", row.name, age, err)
					case !refused && err != nil:
						t.Fatalf("%s %s after the last listing that read the store answered %v; want it to run", row.name, age, err)
					}
					if got := view.ListCount.Load() - lists; got != 0 {
						t.Fatalf("%s listed the store %d times; want no load", row.name, got)
					}
					if !refused {
						return
					}
					if after := committedOf(t, m); after != before {
						t.Fatalf("%s refused at %s committed rows: %+v before, %+v after; want none", row.name, age, before, after)
					}
					view.Held, view.Listed = false, nil
					if err := m.Policy.Refresh(t.Context()); err != nil {
						t.Fatalf("the load after the hold: %v", err)
					}
					if head := headOf(t, m); head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(atTheFake(fake)) {
						t.Fatalf("the load after the hold left the observation of revision %d at %s; want the head, revision %d, validated at that load's start %s", head.ValidatedRevision, head.ValidatedAt, head.Revision, atTheFake(fake))
					}
					if err := act(t.Context()); err != nil {
						t.Fatalf("%s after the load that read the store answered %v; want it to run", row.name, err)
					}
				})
			}
		}
	}
}

// follower is one replica of TestMatchingFollowersUseOnlyARealFullValidation: its machine, the view
// its policy lists the store through, its session and the session's live grant of AUTO_TOKEN.
type follower struct {
	m     *Machine
	view  *policytest.StaleStore
	enr   string
	key   *ecdsa.PrivateKey
	grant string
}

// policyRows counts the policy revisions and the policy.changed rows of m's database.
func policyRows(t *testing.T, m *Machine) (revisions, changes int) {
	t.Helper()
	if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from policy_revisions), (select count(*) from audit where kind='policy.changed')`).Scan(&revisions, &changes); err != nil {
		t.Fatal(err)
	}
	return revisions, changes
}

// atTheFake is fake's time as Postgres holds a validation time, to the microsecond.
func atTheFake(fake *clocktest.Fake) time.Time { return fake.Now().UTC().Truncate(time.Microsecond) }

// TestMatchingFollowersUseOnlyARealFullValidation: four replicas whose policies match the head
// never load again, and one full reader loads every five minutes, all on one fake clock. Across
// three periods, each unchanged full load advances the shared observation alone, to its own
// listing start, writing no revision and no policy.changed row, and each follower's approval and
// release run on that observation with no listing of the store of its own. Once the full reader
// stops, 600 seconds after its last listing start the followers' approvals and releases refuse
// policy.ErrPolicyStale, again listing nothing.
func TestMatchingFollowersUseOnlyARealFullValidation(t *testing.T) {
	t.Parallel()
	m, _, _, approver := newFixture(t)
	fake, readerView := onAFakeClock(t, m, "")
	followers := make([]follower, 4)
	for i := range followers {
		view := &policytest.StaleStore{Store: fixtureStore(m)}
		f := replicaOf(m, policytest.Bound(t, fenceLoader(t, view, ""), m.Store, fake))
		enr, key := newEnrollment(t, m.Store, "session", fmt.Sprintf("follower-%d-%s", i, t.Name()), new(fixtureOperator), nil)
		_, grant := grantOf(t, f, enr, key, "read it", "AUTO_TOKEN")
		followers[i] = follower{m: f, view: view, enr: enr, key: key, grant: grant}
	}
	revisions, changes := policyRows(t, m)
	head := headOf(t, m)
	decide := func(t *testing.T, f follower, period int) (approval, release error) {
		t.Helper()
		req, err := f.m.Create(t.Context(), f.enr, signRequestFor(t, f.m, f.key, 3600+period, "DEEL_API_KEY"), "")
		if err != nil || req.RecordID == nil {
			t.Fatalf("Create(DEEL_API_KEY) on a follower = %+v, %v; want it pending", req, err)
		}
		_, approval = f.m.ApplyDecision(t.Context(), *req.RecordID, true, approver)
		_, release = f.m.Values(t.Context(), f.grant, f.enr, ReleaseCall{})
		return approval, release
	}
	for period := 1; period <= 3; period++ {
		fake.Advance(5 * time.Minute)
		read := readerView.ListCount.Load()
		if err := m.Policy.Refresh(t.Context()); err != nil {
			t.Fatalf("period %d's full load: %v", period, err)
		}
		if got := readerView.ListCount.Load() - read; got != 1 {
			t.Fatalf("period %d's full reader listed the store %d times; want once", period, got)
		}
		validated := headOf(t, m)
		if validated.Revision != head.Revision || validated.ValidatedRevision != head.Revision || !validated.ValidatedAt.Equal(atTheFake(fake)) {
			t.Fatalf("period %d's unchanged full load left the head %d validated %d at %s; want revision %d validated at its listing start %s", period, validated.Revision, validated.ValidatedRevision, validated.ValidatedAt, head.Revision, atTheFake(fake))
		}
		if r, c := policyRows(t, m); r != revisions || c != changes {
			t.Fatalf("period %d wrote revisions/changes %d/%d; want %d/%d, an unchanged load writes neither", period, r, c, revisions, changes)
		}
		for i, f := range followers {
			lists := f.view.ListCount.Load()
			if approval, release := decide(t, f, period); approval != nil || release != nil {
				t.Fatalf("period %d, follower %d: approval %v, release %v; want both to run on the shared observation", period, i, approval, release)
			}
			if got := f.view.ListCount.Load() - lists; got != 0 {
				t.Fatalf("period %d, follower %d listed the store %d times; want none", period, i, got)
			}
		}
	}
	// The full reader stops: two periods pass with no full load.
	fake.Advance(specAge)
	for i, f := range followers {
		lists := f.view.ListCount.Load()
		if approval, release := decide(t, f, 4); !errors.Is(approval, policy.ErrPolicyStale) || !errors.Is(release, policy.ErrPolicyStale) {
			t.Fatalf("follower %d, 600 seconds after the last full load: approval %v, release %v; want policy.ErrPolicyStale for both", i, approval, release)
		}
		if got := f.view.ListCount.Load() - lists; got != 0 {
			t.Fatalf("follower %d listed the store %d times; want none", i, got)
		}
	}
}

// TestPartialReadsNeverRefreshFullValidation: a pod's partial reread of a changed name commits a
// new revision, which takes neither the previous revision's validation nor a fresh one: the
// observation stays the previous revision's, at its time, and the reread lists nothing. A Create
// on that revision runs with no load, being exempt from the age bound. An approval and a release
// each find no full validation of the head, take the one catch-up load, exactly one listing, whose
// own listing start validates the new revision, and run.
func TestPartialReadsNeverRefreshFullValidation(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"create", "approval", "release"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			m, enr, key, approver := newFixture(t)
			fake, view := onAFakeClock(t, m, "")
			local := fixtureStore(m)
			req := askDeel(t, m, enr, key)
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			validated := headOf(t, m)
			fake.Advance(time.Minute)
			local.Put(retagged(t, local, "ALICE_KEY", policy.TagGuidance, "read the ledger"))
			lists := view.ListCount.Load()
			if _, err := m.Policy.RefreshOne(t.Context(), "ALICE_KEY"); err != nil {
				t.Fatalf("RefreshOne(ALICE_KEY): %v", err)
			}
			partial := headOf(t, m)
			if partial.Revision <= validated.Revision || partial.ValidatedRevision != validated.Revision || !partial.ValidatedAt.Equal(validated.ValidatedAt) || m.Policy.Get().Head.Revision != partial.Revision {
				t.Fatalf("after the partial reread the head is %d validated %d at %s, published %d; want a new revision with %d's validation at %s left as it was", partial.Revision, partial.ValidatedRevision, partial.ValidatedAt, m.Policy.Get().Head.Revision, validated.Revision, validated.ValidatedAt)
			}
			if got := view.ListCount.Load() - lists; got != 0 {
				t.Fatalf("the partial reread listed the store %d times; want none", got)
			}
			fake.Advance(time.Minute)
			var err error
			switch path {
			case "create":
				_, err = m.Create(t.Context(), enr, signRequest(t, m, key, "read it", "SHARED_KEY"), "")
			case "approval":
				_, err = m.ApplyDecision(t.Context(), *req.RecordID, true, approver)
			case "release":
				_, err = m.Values(t.Context(), grantID, enr, ReleaseCall{})
			}
			if err != nil {
				t.Fatalf("the %s on the partial revision: %v", path, err)
			}
			want := int64(1)
			if path == "create" {
				want = 0
			}
			if got := view.ListCount.Load() - lists; got != want {
				t.Fatalf("the %s on the partial revision listed the store %d times; want %d", path, got, want)
			}
			if path != "create" {
				if head := headOf(t, m); head.Revision != partial.Revision || head.ValidatedRevision != partial.Revision || !head.ValidatedAt.Equal(atTheFake(fake)) {
					t.Fatalf("the %s's catch-up left the head %d validated %d at %s; want revision %d validated at the catch-up's listing start %s", path, head.Revision, head.ValidatedRevision, head.ValidatedAt, partial.Revision, atTheFake(fake))
				}
			}
		})
	}
}

// TestAnOldProfileCannotRefreshTheValidationClock: another pod activates the next profile
// generation on the same clock, validating its head. Five minutes later this pod, still at the
// lower generation, runs a full load: it cannot commit over that head, and the observation keeps
// the other pod's revision and time. This pod's approval refuses policy.ErrPolicyStale without a
// listing, since no load of its immutable profile file reaches the head; the new generation's own
// next full load validates it at its listing start.
func TestAnOldProfileCannotRefreshTheValidationClock(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	fake, view := onAFakeClock(t, m, "")
	req := askDeel(t, m, enr, key)
	young := policytest.Bound(t, fenceLoader(t, fixtureStore(m), policytest.NextGeneration(t, m.Policy, policytest.ProfilesFile())), m.Store, fake)
	activated := headOf(t, m)
	if activated.ProfileGeneration <= m.Policy.Get().Head.ProfileGeneration || activated.ValidatedRevision != activated.Revision {
		t.Fatalf("the other pod's activation left the head %+v; want the next generation, validated", activated)
	}
	fake.Advance(5 * time.Minute)
	refused := m.Policy.Refresh(t.Context())
	if head := headOf(t, m); head.Revision != activated.Revision || head.ValidatedRevision != activated.ValidatedRevision || !head.ValidatedAt.Equal(activated.ValidatedAt) {
		t.Fatalf("after the lower generation's full load the head is %d validated %d at %s; want the other pod's %d at %s", head.Revision, head.ValidatedRevision, head.ValidatedAt, activated.Revision, activated.ValidatedAt)
	}
	if refused == nil {
		t.Fatal("the lower generation's full load committed over the higher generation's head")
	}
	lists := view.ListCount.Load()
	if _, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver); !errors.Is(err, policy.ErrPolicyStale) {
		t.Fatalf("the lower generation's approval answered %v; want policy.ErrPolicyStale", err)
	}
	if got := view.ListCount.Load() - lists; got != 0 {
		t.Fatalf("the lower generation's approval listed the store %d times; want none", got)
	}
	if err := young.Refresh(t.Context()); err != nil {
		t.Fatalf("the next generation's full load: %v", err)
	}
	if head := headOf(t, m); !head.ValidatedAt.Equal(atTheFake(fake)) {
		t.Fatalf("the next generation's full load left the observation at %s; want %s", head.ValidatedAt, atTheFake(fake))
	}
}

// TestOneFailedReloadCausesNoRefusal: five minutes after the last full validation one full load
// fails at its listing. The observation stays what it was, 300 seconds old, and the next approval
// and release run on it, with no catch-up load.
func TestOneFailedReloadCausesNoRefusal(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	fake, view := onAFakeClock(t, m, "")
	req := askDeel(t, m, enr, key)
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	validated := headOf(t, m)
	fake.Advance(5 * time.Minute)
	fixtureStore(m).FailNext("list", errors.New("fixture: the listing failed"))
	if err := m.Policy.Refresh(t.Context()); err == nil {
		t.Fatal("the failed full load answered no error")
	}
	if head := headOf(t, m); head.ValidatedRevision != validated.ValidatedRevision || !head.ValidatedAt.Equal(validated.ValidatedAt) {
		t.Fatalf("the failed full load left the observation %d at %s; want %d at %s", head.ValidatedRevision, head.ValidatedAt, validated.ValidatedRevision, validated.ValidatedAt)
	}
	lists := view.ListCount.Load()
	if dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver); err != nil || dec.State != "granted" {
		t.Fatalf("the approval after one failed load = %+v, %v; want it granted", dec, err)
	}
	if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
		t.Fatalf("the release after one failed load: %v", err)
	}
	if got := view.ListCount.Load() - lists; got != 0 {
		t.Fatalf("the approval and the release listed the store %d times; want none", got)
	}
}

// TestAConflictingLoadRecordsNoValidation: replicas A and B match the head. After a change to the
// store, B's full load starts listing, then, 30 seconds later, A's; B commits the change, then A
// completes and finds its start head moved (policyrev.ErrHeadMoved). The observation keeps B's
// revision and B's listing start, never A's later one. So 600 seconds after B's listing start,
// which is 570 after A's, an approval on B refuses policy.ErrPolicyStale with no listing, and an
// approval on A, which the conflict left behind the head, takes one catch-up load, whose own listing
// start validates, and is granted.
func TestAConflictingLoadRecordsNoValidation(t *testing.T) {
	t.Parallel()
	m, enrA, keyA, approver := newFixture(t)
	fake, viewA := onAFakeClock(t, m, "")
	local := fixtureStore(m)
	viewB := &policytest.StaleStore{Store: local}
	b := replicaOf(m, policytest.Bound(t, fenceLoader(t, viewB, ""), m.Store, fake))
	enrB, keyB := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
	reqA, reqB := askDeel(t, m, enrA, keyA), askDeel(t, b, enrB, keyB)
	local.Put(retagged(t, local, "ALICE_KEY", policy.TagTier, policy.TierHuman))
	bEntered, bRelease := make(chan struct{}), make(chan struct{})
	aEntered, aRelease := make(chan struct{}), make(chan struct{})
	viewB.FirstList = func() { close(bEntered); <-bRelease }
	viewA.FirstList = func() { close(aEntered); <-aRelease }
	fake.Advance(time.Minute)
	bStart := atTheFake(fake)
	bDone := make(chan error, 1)
	go func() { bDone <- b.Policy.Refresh(context.WithoutCancel(t.Context())) }()
	testwait.Receive(t, "B's earlier listing", bEntered)
	fake.Advance(30 * time.Second)
	aDone := make(chan error, 1)
	go func() { aDone <- m.Policy.Refresh(context.WithoutCancel(t.Context())) }()
	testwait.Receive(t, "A's later listing", aEntered)
	close(bRelease)
	if err := testwait.Receive(t, "B's committed load", bDone); err != nil {
		t.Fatal(err)
	}
	committed := headOf(t, m)
	close(aRelease)
	aErr := testwait.Receive(t, "A's conflicting completion", aDone)
	if got := headOf(t, m); got.Revision != committed.Revision || got.ValidatedRevision != committed.Revision || !got.ValidatedAt.Equal(bStart) {
		t.Fatalf("observation = %d validated %d at %s; want B's %d at its listing start %s", got.Revision, got.ValidatedRevision, got.ValidatedAt, committed.Revision, bStart)
	}
	if !errors.Is(aErr, policyrev.ErrHeadMoved) {
		t.Fatalf("A's completion = %v; want policyrev.ErrHeadMoved", aErr)
	}
	fake.Advance(specAge - 30*time.Second)
	lists := viewB.ListCount.Load()
	if _, err := b.ApplyDecision(t.Context(), *reqB.RecordID, true, approver); !errors.Is(err, policy.ErrPolicyStale) {
		t.Fatalf("B's approval 600 seconds after B's listing start answered %v; want policy.ErrPolicyStale", err)
	}
	if got := viewB.ListCount.Load() - lists; got != 0 {
		t.Fatalf("B's refused approval listed the store %d times; want none", got)
	}
	lists = viewA.ListCount.Load()
	if dec, err := m.ApplyDecision(t.Context(), *reqA.RecordID, true, approver); err != nil || dec.State != "granted" {
		t.Fatalf("A's approval behind the head = %+v, %v; want one catch-up load and the grant", dec, err)
	}
	if got := viewA.ListCount.Load() - lists; got != 1 {
		t.Fatalf("A's approval listed the store %d times; want its one catch-up load", got)
	}
	if got := headOf(t, m); !got.ValidatedAt.Equal(atTheFake(fake)) {
		t.Fatalf("A's catch-up left the observation at %s; want its own listing start %s", got.ValidatedAt, atTheFake(fake))
	}
}

// TestAnAnchoredFullLoadValidates: a replica whose listing lags (policytest.Stale) rereads a
// changed name, which commits a revision with no full validation and anchors the name. Its next
// full load, a minute later, while the listing still lags, describes the anchored name itself,
// once, as part of its own observation: that load validates the new revision at its listing
// start, with one listing and one describe. An approval then runs with no catch-up load.
func TestAnAnchoredFullLoadValidates(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	local := fixtureStore(m)
	view := policytest.Stale(t, local)
	fake := onAFakeClockOver(t, m, view, "")
	req := askDeel(t, m, enr, key)
	local.Put(retagged(t, local, "ALICE_KEY", policy.TagTier, policy.TierHuman))
	if _, err := m.Policy.RefreshOne(t.Context(), "ALICE_KEY"); err != nil {
		t.Fatalf("RefreshOne(ALICE_KEY): %v", err)
	}
	partial := headOf(t, m)
	if partial.ValidatedRevision == partial.Revision {
		t.Fatal("the partial reread stamped a full validation")
	}
	fake.Advance(time.Minute)
	lists, describes := view.ListCount.Load(), local.Calls("describe")
	if err := m.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("the anchored full load: %v", err)
	}
	listed, described := view.ListCount.Load()-lists, local.Calls("describe")-describes
	head := headOf(t, m)
	lists = view.ListCount.Load()
	if dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver); err != nil || dec.State != "granted" {
		t.Fatalf("the approval after the anchored full load = %+v, %v; want it granted", dec, err)
	}
	if got := view.ListCount.Load() - lists; got != 0 {
		t.Fatalf("the approval listed the store %d times; want none", got)
	}
	if head.Revision != partial.Revision || head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(atTheFake(fake)) {
		t.Fatalf("anchored full validation = %d validated %d at %s; want %d at %s", head.Revision, head.ValidatedRevision, head.ValidatedAt, partial.Revision, atTheFake(fake))
	}
	if listed != 1 || described != 1 {
		t.Fatalf("the anchored load listed %d times and described %d times; want its own one listing and one describe", listed, described)
	}
}

// policyAgeSample is the broker_policy_age_seconds sample registry writes, as its text.
func policyAgeSample(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	text := string(registry.Text("broker_policy_age_seconds"))
	_, sample, found := strings.Cut(text, "\nbroker_policy_age_seconds ")
	if !found {
		t.Fatalf("the scrape holds no broker_policy_age_seconds sample:\n%s", text)
	}
	sample, _, _ = strings.Cut(sample, "\n")
	return sample
}

// TestThePolicyAgeIsExported: broker_policy_age_seconds is the age, on the policy's clock, of the
// shared full-validation observation of the revision the pod has adopted: 0 at its load, 599 and
// 600 as the clock moves, where an approval then refuses. Where no matching observation exists it
// is NaN, never a fresh zero: after the pod's partial reread committed a revision with no full
// validation; after another pod's partial reread committed a revision this pod has not adopted,
// which leaves the head's validation at this pod's revision; after another pod's full load
// committed one; and on a pod whose policy is bound to no revision store. A full load brings back
// its age.
func TestThePolicyAgeIsExported(t *testing.T) {
	t.Parallel()
	m, enr, key, approver := newFixture(t)
	local := fixtureStore(m)
	// Postgres holds the observation to the microsecond, so a clock on a whole microsecond reads
	// the observation's own instant at the load, and every age below is the whole seconds moved.
	fake := clocktest.New(time.Now().Truncate(time.Microsecond))
	registry := metrics.New()
	m.Clock = fake
	m.Policy = policytest.BoundMetered(t, fenceLoader(t, local, ""), m.Store, registry, fake)
	m.Chain = NewChainVerifier(m.Store, m.Audience, m.Skew, m.Policy)
	req := askDeel(t, m, enr, key)
	want := func(t *testing.T, what, sample string) {
		t.Helper()
		if got := policyAgeSample(t, registry); got != sample {
			t.Fatalf("broker_policy_age_seconds %s = %s; want %s", what, got, sample)
		}
	}
	want(t, "at the load", "0")
	fake.Advance(specAge - time.Second)
	want(t, "599 seconds on", "599")
	fake.Advance(time.Second)
	want(t, "600 seconds on", "600")
	if _, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver); !errors.Is(err, policy.ErrPolicyStale) {
		t.Fatalf("the approval at an exported age of 600 answered %v; want policy.ErrPolicyStale", err)
	}
	local.Put(retagged(t, local, "ALICE_KEY", policy.TagGuidance, "read the ledger"))
	if _, err := m.Policy.RefreshOne(t.Context(), "ALICE_KEY"); err != nil {
		t.Fatalf("RefreshOne(ALICE_KEY): %v", err)
	}
	want(t, "after a partial reread's revision", "NaN")
	if err := m.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("the full load: %v", err)
	}
	want(t, "after a full load", "0")
	other := policytest.Bound(t, fenceLoader(t, local, ""), m.Store, fake)
	local.Put(retagged(t, local, "ALICE_KEY", policy.TagGuidance, "read the books"))
	if _, err := other.RefreshOne(t.Context(), "ALICE_KEY"); err != nil {
		t.Fatalf("the other pod's RefreshOne(ALICE_KEY): %v", err)
	}
	if head, adopted := headOf(t, m), m.Policy.Get().Head.Revision; head.Revision == adopted || head.ValidatedRevision != adopted {
		t.Fatalf("the head after the other pod's partial reread = %+v; want a revision past this pod's %d, validated at this pod's", head, adopted)
	}
	want(t, "behind another pod's partial reread", "NaN")
	fake.Advance(time.Minute)
	unrelated(local, "ANOTHER_KEY")
	if err := other.Refresh(t.Context()); err != nil {
		t.Fatalf("the other pod's full load: %v", err)
	}
	if other.Get().Head.Revision == m.Policy.Get().Head.Revision {
		t.Fatal("the other pod's load committed no revision past this pod's")
	}
	want(t, "behind another pod's revision", "NaN")
	unbound := metrics.New()
	policytest.MeteredCurrent(t, local, unbound, fixtureService)
	if got := policyAgeSample(t, unbound); got != "NaN" {
		t.Fatalf("broker_policy_age_seconds of a policy bound to no revision store = %s; want NaN", got)
	}
}
