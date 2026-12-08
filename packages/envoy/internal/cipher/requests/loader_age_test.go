// packages/envoy/internal/cipher/requests/loader_age_test.go
// The operation boundary under the leased scheduled loader: four processes over one database, one
// of which serves each period's scheduled full load (policy.NewCurrentOn on a period PostgreSQL holds
// current), and every operation fenced by the shared head's validation observation and the
// complete identity. The machines and the serving process's policy run on one fake Go clock, so an
// age is exactly what a row moves that clock by; the other processes' policies stand on fakes of
// their own that never reach a boundary. No fake moves PostgreSQL's clock, which judges every claim.
package requests

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// leasedFleet is m, whose policy serves the scheduled load of a period PostgreSQL holds current,
// beside three more processes over its database: each a policy of its own and a machine beside m
// (replicaOf). m's machine, every replica's machine and m's policy run on fake; the period began two
// seconds before PostgreSQL's clock read at the fleet's start, decades before it ends, and fake
// stands a second before its start until serve moves it there.
type leasedFleet struct {
	m        *Machine
	fake     *clocktest.Fake
	every    time.Duration
	start    time.Time
	view     *policytest.StaleStore
	registry *metrics.Registry
	replicas []*Machine
	file     string
}

// onALeasedFleet puts m, whose fixture loads file (fenceLoader), on its leased fleet. The fixture's
// own first load stamped the shared observation at the wall clock, after the fleet's start, and the
// guarded commit never moves an observation back; so the row first seeds that private observation
// three seconds before the period's start, before every fleet clock's first load. The replicas'
// policies then load, on fakes standing two seconds before the start that nothing moves, and m's
// own first load, a second before the start, is the observation the fleet starts from.
func onALeasedFleet(t *testing.T, m *Machine, file string) *leasedFleet {
	t.Helper()
	var now time.Time
	if err := m.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	seconds := now.Unix() - 2
	f := &leasedFleet{m: m, every: time.Duration(seconds) * time.Second, start: time.Unix(seconds, 0).UTC(), file: file}
	f.exec(t, `update policy_head set validated_at=$1 where singleton and validated_revision is not null`, f.start.Add(-3*time.Second))
	f.fake = clocktest.New(f.start.Add(-time.Second))
	m.Clock = f.fake
	for range 3 {
		current := f.leased(t, &policytest.StaleStore{Store: fixtureStore(m)}, clocktest.New(f.start.Add(-2*time.Second)), nil)
		f.replicas = append(f.replicas, replicaOf(m, current))
	}
	f.view, f.registry = &policytest.StaleStore{Store: fixtureStore(m)}, metrics.New()
	m.Policy = f.leased(t, f.view, f.fake, f.registry)
	var groups record.Groups
	if m.Chain != nil {
		groups = m.Chain.Groups
	}
	m.Chain = NewChainVerifier(m.Store, m.Audience, m.Skew, m.Policy)
	m.Chain.Groups = groups
	return f
}

// leased is a process's policy over view on the fleet's period and clk, a claimant of its own, its
// metrics on registry where one is given.
func (f *leasedFleet) leased(t *testing.T, view secretstore.Store, clk clock.Clock, registry *metrics.Registry) *policy.Current {
	t.Helper()
	loader := policytest.Bind(fenceLoader(t, view, f.file), f.m.Store)
	if registry != nil {
		loader.StoreReads, loader.FullLoads = policy.NewStoreReads(registry), policy.NewFullLoads(registry)
	}
	current, err := policy.NewCurrentOn(t.Context(), loader, f.every, clk)
	if err != nil {
		t.Fatalf("a leased process's first load: %v", err)
	}
	if registry != nil {
		policy.NewPolicyGauges(registry, current)
	}
	return current
}

// seconds is the fleet's period length as the period row keys it.
func (f *leasedFleet) seconds() int64 { return int64(f.every / time.Second) }

// settle returns the scheduler's sole armed timer once no statement, attempt or head-follow bound
// remains. It identifies bounds relative to the fake's current time, so it cannot establish
// completion after the fake has moved since a bound was armed. Such a caller waits on a durable
// outcome or an exact expected timer instead. A wake that has not yet started needs its own
// synchronization too.
func (f *leasedFleet) settle(t *testing.T) time.Time {
	t.Helper()
	armed := testwait.Until(t, "m's scheduled loader to wait on one timer alone", func() ([]time.Time, bool) {
		now, armed := f.fake.Now(), f.fake.Armed()
		return armed, len(armed) == 1 && !armed[0].Equal(now.Add(15*time.Second)) && !armed[0].Equal(now.Add(policyrev.LoaderAttempt))
	})
	return armed[0]
}

// served is whether the fleet's period row is served.
func (f *leasedFleet) served(t *testing.T) bool {
	t.Helper()
	var served bool
	if err := f.m.Store.Pool.QueryRow(t.Context(), `select coalesce((select served and period_start=$2 from policy_loader_periods where period_seconds=$1), false)`, f.seconds(), f.start).Scan(&served); err != nil {
		t.Fatal(err)
	}
	return served
}

// awaitReleased waits until the fleet's period row holds the period's first attempt released by
// its known failure: of the period's start, unserved, its claim lapsed by PostgreSQL's clock and
// the shared retry time set. The failed claimant counts its failure as its load returns, before its
// scheduler's release of the attempt commits, so that counter alone says nothing of the row.
func (f *leasedFleet) awaitReleased(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the claimant's failed attempt to be released", func() (policyrev.LoaderPeriod, bool) {
		row, err := f.m.Store.PolicyLoaderPeriod(t.Context(), f.seconds())
		var now time.Time
		if err == nil {
			err = f.m.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now)
		}
		if err != nil {
			t.Fatal(err)
		}
		return row, row.Found && row.PeriodStart.Equal(f.start) && row.AttemptNumber == 1 && !row.Served && !row.RetryAt.IsZero() && !row.ClaimUntil.After(now)
	})
}

// serve moves the fleet's clock to the period's start, where m's policy claims the period, lists
// the store once and serves it, and fails t unless the head is then validated at that start.
func (f *leasedFleet) serve(t *testing.T) {
	t.Helper()
	f.fake.AwaitArmedAt(t, "m's period boundary", f.start)
	lists := f.view.ListCount.Load()
	f.fake.Set(f.start)
	if at := f.settle(t); !at.Equal(f.start.Add(f.every)) || !f.served(t) {
		t.Fatalf("m's scheduled load waits next until %s, the period served %t; want the next period's boundary %s with this one served", at, f.served(t), f.start.Add(f.every))
	}
	if got := f.view.ListCount.Load() - lists; got != 1 {
		t.Fatalf("m's scheduled load listed the store %d times; want once", got)
	}
	if head := headOf(t, f.m); head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(f.start) {
		t.Fatalf("the scheduled load left the head %+v; want it validated at the period's start %s", head, f.start)
	}
}

// exec runs a private statement on the fleet's database, as a writer other than the broker would.
func (f *leasedFleet) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.m.Store.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// leasedRow is one approval, release, denial or Create on a leased fleet: scene makes the fixture,
// puts it on its fleet, serves the period's scheduled load, and makes what act needs at the
// period's start; exempt is Create's and a denial's, which the age bound alone does not hold.
type leasedRow struct {
	name   string
	exempt bool
	scene  func(t *testing.T) (*leasedFleet, func(ctx context.Context) error)
}

func leasedRows() []leasedRow {
	return []leasedRow{
		{"person_approval", false, func(t *testing.T) (*leasedFleet, func(context.Context) error) {
			m, enr, key, approver := newFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			req := askDeel(t, m, enr, key)
			return f, func(ctx context.Context) error {
				_, err := m.ApplyDecision(ctx, *req.RecordID, true, approver)
				return err
			}
		}},
		{"judge_approval", false, func(t *testing.T) (*leasedFleet, func(context.Context) error) {
			m, enr, key := newJudgeFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			return f, func(ctx context.Context) error {
				_, err := m.ApplyJudgeDecision(ctx, *req.RecordID, judgeModel, map[string]any{"verdict": "grant"}, m.scopeForDecision(ctx, *req.RecordID))
				return err
			}
		}},
		{"values", false, func(t *testing.T) (*leasedFleet, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			return f, func(ctx context.Context) error {
				_, err := m.Values(ctx, grantID, enr, ReleaseCall{})
				return err
			}
		}},
		{"airlock_values", false, func(t *testing.T) (*leasedFleet, func(context.Context) error) {
			m, enr, key, file := newPlaceholderFixture(t, bound(rule("AUTO_TOKEN", "example")))
			f := onALeasedFleet(t, m, file)
			f.serve(t)
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			return f, func(ctx context.Context) error {
				_, _, err := m.AirlockValues(ctx, grantID)
				return err
			}
		}},
		{"person_denial", true, func(t *testing.T) (*leasedFleet, func(context.Context) error) {
			m, enr, key, approver := newFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			req := askDeel(t, m, enr, key)
			return f, func(ctx context.Context) error {
				_, err := m.ApplyDecision(ctx, *req.RecordID, false, approver)
				return err
			}
		}},
		{"judge_denial", true, func(t *testing.T) (*leasedFleet, func(context.Context) error) {
			m, enr, key := newJudgeFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
			return f, func(ctx context.Context) error {
				_, err := m.DenyJudged(ctx, *req.RecordID, judgeModel, map[string]any{"verdict": "deny"}, "the reason names no approved post", m.scopeForDecision(ctx, *req.RecordID), DeniedByVerdict)
				return err
			}
		}},
		{"create", true, func(t *testing.T) (*leasedFleet, func(context.Context) error) {
			m, enr, key, _ := newFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			compact := signRequest(t, m, key, "read it", "AUTO_TOKEN")
			return f, func(ctx context.Context) error {
				req, err := m.Create(ctx, enr, compact, "")
				if err == nil && req.State != "granted" {
					return fmt.Errorf("Create answered %s; want a grant at once", req.State)
				}
				return err
			}
		}},
		{"denial_scope_mismatch", true, func(t *testing.T) (*leasedFleet, func(context.Context) error) {
			m, enr, key, approver := newFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			req := askDeel(t, m, enr, key)
			return f, func(ctx context.Context) error {
				session, err := m.signInToThePage(ctx, approver)
				if err != nil {
					return err
				}
				_, err = m.ApplyPageDecision(ctx, *req.RecordID, false, session, "sha256:a scope the page never showed")
				if errors.Is(err, ErrScopeChanged) {
					return nil
				}
				if err == nil {
					return errors.New("the denial of a scope the page never showed was decided")
				}
				return err
			}
		}},
	}
}

// TestTheLeasedFleetUsesThe599And600SecondBoundary: on a leased fleet whose period's scheduled load
// validated the head at the period's start, a person's and the judge's approval, Values and
// AirlockValues run at 599 seconds of the observation's age and each refuses policy.ErrPolicyStale
// at 600 with no load and nothing committed. With full loading stopped, neither a partial reread, a
// head hint, a head read, a held claim nor a failed load or commit advances the observation: at 600
// seconds the approval refuses. Control: altering the age predicate, using a local load time, or
// refreshing validation on any of those events.
func TestTheLeasedFleetUsesThe599And600SecondBoundary(t *testing.T) {
	t.Parallel()
	for _, row := range leasedRows() {
		if row.exempt {
			continue
		}
		for _, age := range []time.Duration{specAge - time.Second, specAge} {
			t.Run(fmt.Sprintf("%s/%.0fs", row.name, age.Seconds()), func(t *testing.T) {
				t.Parallel()
				f, act := row.scene(t)
				f.fake.Advance(age)
				before, lists := committedOf(t, f.m), f.view.ListCount.Load()
				err := act(t.Context())
				refused := age >= specAge
				switch {
				case refused && !errors.Is(err, policy.ErrPolicyStale):
					t.Fatalf("%s at %s of the observation's age answered %v; want policy.ErrPolicyStale", row.name, age, err)
				case !refused && err != nil:
					t.Fatalf("%s at %s of the observation's age answered %v; want it to run", row.name, age, err)
				}
				if got := f.view.ListCount.Load() - lists; got != 0 {
					t.Fatalf("%s at %s listed the store %d times; want no load", row.name, age, got)
				}
				if after := committedOf(t, f.m); refused && after != before {
					t.Fatalf("%s refused at %s committed rows: %+v before, %+v after; want none", row.name, age, before, after)
				}
			})
		}
	}
	for _, event := range []string{"partial_reread", "hint", "head_read", "held_claim", "failed_load", "failed_commit"} {
		t.Run("stopped_loader/"+event, func(t *testing.T) {
			t.Parallel()
			m, enr, key, approver := newFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			req := askDeel(t, m, enr, key)
			validated := headOf(t, m)
			f.fake.Advance(specAge / 2)
			switch event {
			case "partial_reread":
				replica := f.replicas[0].Policy
				fixtureStore(m).Put(retagged(t, fixtureStore(m), "ALICE_KEY", policy.TagGuidance, "read the ledger"))
				if _, err := replica.RefreshOne(t.Context(), "ALICE_KEY"); err != nil {
					t.Fatalf("the replica's partial reread: %v", err)
				}
				// The operation's one catch-up would be a real full validation; with full
				// loading stopped it fails.
				fixtureStore(m).Fail("list", errors.New("fixture: full loading stopped"))
			case "hint":
				arms := f.fake.Arms()
				m.Policy.HeadChanged()
				// Nothing else arms m's fake meanwhile: the hint's head follower arms its bound as
				// its read begins, and settle then waits for that read to end.
				testwait.Until(t, "m's head follower to take the hint", func() (int, bool) {
					n := f.fake.Arms()
					return n, n > arms
				})
				f.settle(t)
			case "head_read":
				headOf(t, m)
			case "held_claim":
				f.exec(t, `update policy_loader_periods set served=false, attempt_id=gen_random_uuid(), claimant_id=gen_random_uuid(),
					claim_until=clock_timestamp() + interval '135 seconds', attempt_number=attempt_number+1 where period_seconds=$1`, f.seconds())
			case "failed_load", "failed_commit":
				// Another process's scheduled attempt of the period, its boundary tick taken late,
				// at the fleet's present: its own first load, five seconds before the start, moved
				// no observation; a success here would validate at the present.
				view := &failingList{StaleStore: &policytest.StaleStore{Store: fixtureStore(m)}}
				attemptClock, attemptMetrics := clocktest.New(f.start.Add(-5*time.Second)), metrics.New()
				f.leased(t, view, attemptClock, attemptMetrics)
				attemptClock.AwaitArmedAt(t, "the other process's period boundary", f.start)
				f.exec(t, `update policy_loader_periods set served=false, claim_until=clock_timestamp() - interval '1 microsecond', retry_at=null where period_seconds=$1`, f.seconds())
				if event == "failed_load" {
					view.fail.Store(true)
				} else {
					f.exec(t, `create function refuse_head_stamp() returns trigger language plpgsql as $$ begin raise exception 'fixture: the head''s update is refused'; end $$;
						create trigger refuse_head_stamp before update on policy_head for each row execute function refuse_head_stamp()`)
				}
				attemptClock.Set(f.fake.Now())
				testwait.Until(t, "the other process's scheduled failure", func() (string, bool) {
					text := string(attemptMetrics.Text("broker_policy_full_loads_total"))
					return text, containsLine(text, `broker_policy_full_loads_total{cause="scheduled",result="failure"} 1`)
				})
				if event == "failed_commit" {
					f.exec(t, `drop trigger refuse_head_stamp on policy_head`)
				}
			}
			if head := headOf(t, m); head.ValidatedRevision != validated.ValidatedRevision || !head.ValidatedAt.Equal(validated.ValidatedAt) {
				t.Fatalf("the %s moved the observation from %d at %s to %d at %s", event, validated.ValidatedRevision, validated.ValidatedAt, head.ValidatedRevision, head.ValidatedAt)
			}
			f.fake.Advance(specAge / 2)
			if event != "partial_reread" {
				fixtureStore(m).Fail("list", errors.New("fixture: full loading stopped"))
			}
			if _, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver); !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("the approval 600 seconds after the last full validation, past a %s, answered %v; want policy.ErrPolicyStale", event, err)
			}
			requireUndecided(t, m, req.ID)
		})
	}
}

// failingList is a process's view whose List fails once fail is set, after its first load.
type failingList struct {
	*policytest.StaleStore
	fail atomic.Bool
}

func (s *failingList) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	if s.fail.Load() {
		s.ListCount.Add(1)
		return nil, errors.New("fixture: the scheduled listing failed")
	}
	return s.StaleStore.List(ctx, prefix, opts)
}

// heldList is a process's view whose List, once hold is set, waits for release, and answers its
// context's end where that comes first and ends is set.
type heldList struct {
	*policytest.StaleStore
	hold    atomic.Bool
	ends    bool
	entered chan struct{}
	release chan struct{}
}

func (s *heldList) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	if s.hold.CompareAndSwap(true, false) {
		close(s.entered)
		if s.ends {
			select {
			case <-s.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			<-s.release
		}
	}
	return s.StaleStore.List(ctx, prefix, opts)
}

// TestOneFailedScheduledReloadCausesNoRefusal: in each row the period's scheduled claimant fails in
// its own way - its listing fails, it passes its 120-second deadline, its guarded commit fails, or
// it is killed holding its claim - and m's policy, the healthy survivor, finds the claim held or the
// retry pending at the boundary, takes the period's next attempt once it falls due by PostgreSQL's
// clock, and validates the head. 600 seconds after the last validation before that period an
// approval and a release through m both run. Control: retrying only at the next period leaves that
// observation 600 seconds old, and both refuse.
func TestOneFailedScheduledReloadCausesNoRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"failed_listing", "deadline", "failed_publication", "killed_claimant"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			m, enr, key, approver := newFixture(t)
			f := onALeasedFleet(t, m, "")
			failing := &failingList{StaleStore: &policytest.StaleStore{Store: fixtureStore(m)}}
			held := &heldList{StaleStore: &policytest.StaleStore{Store: fixtureStore(m)}, ends: row == "deadline", entered: make(chan struct{}), release: make(chan struct{})}
			t.Cleanup(func() {
				select {
				case <-held.release:
				default:
					close(held.release)
				}
			})
			var view secretstore.Store = held
			if row == "failed_listing" || row == "failed_publication" {
				view = failing
			}
			claimantClock, claimantMetrics := clocktest.New(f.start.Add(-time.Second)), metrics.New()
			f.leased(t, view, claimantClock, claimantMetrics)
			req := askDeel(t, m, enr, key)
			_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
			last := headOf(t, m)
			switch row {
			case "failed_listing":
				failing.fail.Store(true)
			case "failed_publication":
				f.exec(t, `create function refuse_head_stamp() returns trigger language plpgsql as $$ begin raise exception 'fixture: the head''s update is refused'; end $$;
					create trigger refuse_head_stamp before update on policy_head for each row execute function refuse_head_stamp()`)
			default:
				held.hold.Store(true)
			}
			claimantClock.AwaitArmedAt(t, "the claimant's period boundary", f.start)
			claimantClock.Set(f.start)
			failure := func(t *testing.T) {
				testwait.Until(t, "the claimant's scheduled failure", func() (string, bool) {
					text := string(claimantMetrics.Text("broker_policy_full_loads_total"))
					return text, containsLine(text, `broker_policy_full_loads_total{cause="scheduled",result="failure"} 1`)
				})
			}
			switch row {
			case "failed_listing":
				failure(t)
			case "failed_publication":
				failure(t)
				f.exec(t, `drop trigger refuse_head_stamp on policy_head`)
			case "deadline":
				testwait.Receive(t, "the claimant's listing to be held", held.entered)
				claimantClock.AwaitArmedAt(t, "the claimant's deadline", f.start.Add(policyrev.LoaderAttempt))
				claimantClock.Set(f.start.Add(policyrev.LoaderAttempt))
				failure(t)
			case "killed_claimant":
				testwait.Receive(t, "the claimant's listing to be held", held.entered)
			}
			if row != "killed_claimant" {
				// The survivor meets the boundary only once the failed attempt's release has
				// committed, the retry time it set standing in the row; the claimant's failure count
				// can come first.
				f.awaitReleased(t)
			}
			f.fake.AwaitArmedAt(t, "m's period boundary", f.start)
			f.fake.Set(f.start)
			recheck := f.settle(t)
			if !recheck.Before(f.start.Add(f.every)) || f.served(t) {
				t.Fatalf("the survivor waits until %s with the period served %t; want a recheck within the unserved period", recheck, f.served(t))
			}
			if row == "killed_claimant" {
				f.exec(t, `update policy_loader_periods set claim_until=clock_timestamp() - interval '1 microsecond' where period_seconds=$1`, f.seconds())
			} else {
				f.exec(t, `update policy_loader_periods set retry_at=clock_timestamp() - interval '1 microsecond' where period_seconds=$1`, f.seconds())
			}
			f.fake.Set(recheck)
			// The survivor's scheduler arms the next period's boundary only once its retry has
			// ended and that attempt's bounds are gone, so the row waits for that exact timer; a
			// head follower's bound armed before the fake moved would read as a settled wait.
			f.fake.AwaitArmedAt(t, "the survivor's next period boundary, after its retry", f.start.Add(f.every))
			if !f.served(t) {
				t.Fatal("the survivor did not serve the period after its recheck")
			}
			if head := headOf(t, m); head.ValidatedRevision != head.Revision || !head.ValidatedAt.After(last.ValidatedAt) {
				t.Fatalf("the survivor left the head %+v; want it validated again after %s", head, last.ValidatedAt)
			}
			f.fake.Set(last.ValidatedAt.Add(specAge))
			if dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver); err != nil || dec.State != "granted" {
				t.Fatalf("the approval 600 seconds after the last validation before the failed period = %+v, %v; want it granted", dec, err)
			}
			if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
				t.Fatalf("the release 600 seconds after the last validation before the failed period: %v", err)
			}
		})
	}
}

// containsLine reports whether text holds line as one of its lines.
func containsLine(text, line string) bool {
	for start := 0; start < len(text); {
		end := start
		for end < len(text) && text[end] != '\n' {
			end++
		}
		if text[start:end] == line {
			return true
		}
		start = end + 1
	}
	return false
}

// rewriteHead points the fleet's head, revision and observation alike, at a copy of the head's
// revision whose column is value, the observation's time kept: a head of this process's generation
// whose profile file or configuration is another's, as a restored database could hold.
func (f *leasedFleet) rewriteHead(t *testing.T, column, value string) {
	t.Helper()
	if column != "profile_file_digest" && column != "configuration_digest" {
		t.Fatalf("rewriteHead of %s", column)
	}
	var revision int64
	if err := f.m.Store.Pool.QueryRow(t.Context(), `insert into policy_revisions
		(snapshot_digest, profile_generation, profile_file_digest, configuration_digest, descriptor_version, snapshot)
		select snapshot_digest, profile_generation,
			case when $1='profile_file_digest' then $2 else profile_file_digest end,
			case when $1='configuration_digest' then $2 else configuration_digest end,
			descriptor_version, snapshot
		from policy_revisions where revision=(select revision from policy_head where singleton) returning revision`, column, value).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `update policy_head set revision=$1, validated_revision=$1 where singleton`, revision)
}

// TestCreateAndDenialKeepOnlyTheirAgeException: 600 seconds after the leased fleet's validation,
// Create and the person's and the judge's denial run at an exact head identity with no load; a
// denial of a scope the page never showed is refused ErrScopeChanged; and behind a head of the next
// generation, of this generation with another profile file or configuration, or of a revision their
// one catch-up cannot load, each refuses policy.ErrPolicyStale. Controls: letting Create bypass
// the identity fence; letting a denial bypass its shown scope.
func TestCreateAndDenialKeepOnlyTheirAgeException(t *testing.T) {
	t.Parallel()
	for _, row := range leasedRows() {
		if !row.exempt {
			continue
		}
		t.Run("exact_identity/"+row.name, func(t *testing.T) {
			t.Parallel()
			f, act := row.scene(t)
			f.fake.Advance(specAge)
			lists := f.view.ListCount.Load()
			if err := act(t.Context()); err != nil {
				t.Fatalf("%s at 600 seconds of the observation's age, at the exact head identity: %v", row.name, err)
			}
			if got := f.view.ListCount.Load() - lists; got != 0 {
				t.Fatalf("%s listed the store %d times; want no load", row.name, got)
			}
		})
	}
	for _, conflict := range []string{"generation_conflict", "file_conflict", "configuration_conflict", "revision_conflict"} {
		for _, path := range []string{"create", "person_denial", "judge_denial"} {
			t.Run(conflict+"/"+path, func(t *testing.T) {
				t.Parallel()
				var (
					m   *Machine
					f   *leasedFleet
					act func(ctx context.Context) error
				)
				switch path {
				case "judge_denial":
					judged, enr, key := newJudgeFixture(t)
					m = judged
					f = onALeasedFleet(t, m, "")
					f.serve(t)
					req := pendingJudgeable(t, m, enr, key, "post the release notes", 600, "DEEL_API_KEY")
					act = func(ctx context.Context) error {
						_, err := m.DenyJudged(ctx, *req.RecordID, judgeModel, map[string]any{"verdict": "deny"}, "the reason names no approved post", m.scopeForDecision(ctx, *req.RecordID), DeniedByVerdict)
						return err
					}
				default:
					fixture, enr, key, approver := newFixture(t)
					m = fixture
					f = onALeasedFleet(t, m, "")
					f.serve(t)
					if path == "create" {
						compact := signRequest(t, m, key, "read it", "AUTO_TOKEN")
						act = func(ctx context.Context) error {
							_, err := m.Create(ctx, enr, compact, "")
							return err
						}
					} else {
						req := askDeel(t, m, enr, key)
						act = func(ctx context.Context) error {
							_, err := m.ApplyDecision(ctx, *req.RecordID, false, approver)
							return err
						}
					}
				}
				f.fake.Advance(specAge)
				switch conflict {
				case "generation_conflict":
					policytest.Roll(t, f.m.Policy, fixtureStore(f.m), f.m.Store, policytest.ProfilesFile(), fixtureService)
				case "file_conflict":
					f.rewriteHead(t, "profile_file_digest", "sha256:another profile file")
				case "configuration_conflict":
					f.rewriteHead(t, "configuration_digest", "sha256:another configuration")
				case "revision_conflict":
					unrelated(fixtureStore(f.m), "ANOTHER_KEY")
					if err := f.replicas[0].Policy.Refresh(t.Context()); err != nil {
						t.Fatal(err)
					}
					fixtureStore(f.m).Fail("list", errors.New("fixture: full loading stopped"))
				}
				before := committedOf(t, f.m)
				if err := act(t.Context()); !errors.Is(err, policy.ErrPolicyStale) {
					t.Fatalf("%s behind a %s answered %v; want policy.ErrPolicyStale", path, conflict, err)
				}
				if after := committedOf(t, f.m); after != before {
					t.Fatalf("%s behind a %s committed rows: %+v before, %+v after; want none", path, conflict, before, after)
				}
			})
		}
	}
}

// TestAChangedHeadCannotBorrowThePreviousValidation: once the leased fleet's head moves - a partial
// reread's revision, the next generation with its own file, a configuration other than this
// process's at its generation, another process's full commit - an approval through m cannot use
// the previous revision's validation: its one catch-up, failing, refuses policy.ErrPolicyStale, and
// where no load of m reaches the head it refuses with no listing; a catch-up that succeeds
// validates the head at its own listing start and the approval runs. Control: copying the old
// validation pair; matching only the revision and profile generation fails configuration.
func TestAChangedHeadCannotBorrowThePreviousValidation(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"partial_reread", "higher_generation_and_file", "configuration", "failed_catchup", "recovery"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			m, enr, key, approver := newFixture(t)
			f := onALeasedFleet(t, m, "")
			f.serve(t)
			req := askDeel(t, m, enr, key)
			validated := headOf(t, m)
			f.fake.Advance(time.Minute)
			unlisted := false
			switch row {
			case "partial_reread":
				fixtureStore(m).Put(retagged(t, fixtureStore(m), "ALICE_KEY", policy.TagGuidance, "read the ledger"))
				if _, err := f.replicas[0].Policy.RefreshOne(t.Context(), "ALICE_KEY"); err != nil {
					t.Fatal(err)
				}
				if head := headOf(t, m); head.ValidatedRevision != validated.Revision || !head.ValidatedAt.Equal(validated.ValidatedAt) {
					t.Fatalf("the partial reread's head is %+v; want the previous revision's observation left as it was", head)
				}
				fixtureStore(m).Fail("list", errors.New("fixture: full loading stopped"))
			case "higher_generation_and_file":
				policytest.Roll(t, m.Policy, fixtureStore(m), m.Store, policytest.ProfilesFile(), fixtureService)
				unlisted = true
			case "configuration":
				f.rewriteHead(t, "configuration_digest", "sha256:another configuration")
				unlisted = true
			case "failed_catchup", "recovery":
				unrelated(fixtureStore(m), "ANOTHER_KEY")
				if err := f.replicas[0].Policy.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if row == "failed_catchup" {
					fixtureStore(m).Fail("list", errors.New("fixture: full loading stopped"))
				}
			}
			lists := f.view.ListCount.Load()
			dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver)
			if row == "recovery" {
				if err != nil || dec.State != "granted" {
					t.Fatalf("the approval whose catch-up loads the moved head = %+v, %v; want it granted", dec, err)
				}
				if head := headOf(t, m); head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(f.fake.Now().UTC().Truncate(time.Microsecond)) {
					t.Fatalf("the catch-up left the head %+v; want it validated at the catch-up's listing start %s", head, f.fake.Now())
				}
				return
			}
			if !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("the approval behind the %s head answered %+v, %v; want policy.ErrPolicyStale", row, dec, err)
			}
			if got := f.view.ListCount.Load() - lists; unlisted && got != 0 {
				t.Fatalf("the approval behind the %s head listed the store %d times; want none, no load of this process reaches it", row, got)
			}
			requireUndecided(t, m, req.ID)
		})
	}
}
