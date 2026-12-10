package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestJudgeTierAuthorityChangedDuringMintReleasesNothing(t *testing.T) {
	t.Parallel()
	for _, proxy := range []bool{false, true} {
		for _, change := range []string{"guidance-control", "tier", "cap", "requesters", "constituent-revoked", "grant-revoked"} {
			t.Run(fmt.Sprintf("proxy-%v/%s", proxy, change), func(t *testing.T) {
				m, enr, key, _ := newPlaceholderFixture(t, bound(rule("LOGIN_KEY", "example")))
				secret := policytest.Judged(policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierJudge, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)), 900, "ordinary")
				secret = policytest.Proxied(secret, "example")
				retag(t, m, secret)
				m.Judge = func(PendingRequest) {}
				r, grant := scopedGrant(t, m, enr, key, "LOGIN_KEY")
				back := make(chan struct{}, 1)
				m.GiveBacks = map[string]GiveBack{policy.TypeGoogleLogin: func(context.Context, string, string, string) { back <- struct{}{} }}
				reached := false
				m.Minters = map[string]Minter{policy.TypeGoogleLogin: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
					reached = true
					// A read/mint may obtain both rows immediately: no network operation
					// runs beneath the enrollment, parent, or key-result row locks.
					tx, err := m.Store.Pool.Begin(ctx)
					if err != nil {
						return secrets.Minted{}, err
					}
					defer tx.Rollback(ctx)
					for _, q := range []string{`select 1 from enrollments where id=$1 for update nowait`, `select 1 from requests where enrollment_id=$1 for update nowait`, `select 1 from request_secrets where request_id in (select id from requests where enrollment_id=$1) for update nowait`} {
						if _, err := tx.Exec(ctx, q, enr); err != nil {
							return secrets.Minted{}, err
						}
					}
					if err := tx.Rollback(ctx); err != nil {
						return secrets.Minted{}, err
					}
					changed := secret
					changed.Tags = map[string]string{}
					for k, v := range secret.Tags {
						changed.Tags[k] = v
					}
					switch change {
					case "guidance-control":
						changed.Tags[policy.TagGuidance] = "different valid guidance"
					case "tier":
						changed.Tags[policy.TagTier] = policy.TierHuman
					case "cap":
						changed.Tags[policy.TagMaxGrant] = "1s"
					case "requesters":
						changed.Tags[policy.TagRequesters] = otherPerson
					case "constituent-revoked":
						s := keyState(t, m, r)
						_, err = m.Store.Pool.Exec(ctx, `insert into credential_request_events(record_id,event,actor) values ($1,'revoked','human:owner@example.com')`, s.Keys[0].RecordID)
					case "grant-revoked":
						err = m.RevokeGrant(ctx, grant, enr)
					}
					if err != nil {
						return secrets.Minted{}, err
					}
					retag(t, m, changed)
					return secrets.Minted{Value: "an-unserved-minted-token"}, nil
				}}
				before := len(grantUsedDetails(t, m, grant))
				var count int
				var err error
				if proxy {
					values, _, e := m.AirlockValues(t.Context(), grant)
					count, err = len(values), e
				} else {
					values, e := m.Values(t.Context(), grant, enr, ReleaseCall{})
					err = e
					if values.Airlock != nil {
						count = len(values.Airlock.Names)
					}
					count += len(values.Values)
				}
				if !reached {
					t.Fatal("the release never reached its mint")
				}
				if change == "guidance-control" {
					if err != nil || count != 1 {
						t.Fatalf("guidance-only mint = %d,%v", count, err)
					}
				} else {
					if err == nil || count != 0 || len(grantUsedDetails(t, m, grant)) != before {
						t.Fatalf("authority-changing mint = %d,%v", count, err)
					}
					m.givingBack.Wait()
					select {
					case <-back:
					default:
						t.Fatal("the unreleased minted token was not given back")
					}
				}
			})
		}
	}
	// The final check runs in a fenced transaction that holds the policy head for share while it
	// waits on the grant (fence): a revision commits only once that release commits or rolls
	// back. An authority change made while the final check waits therefore lands after the
	// release, which releases under the head it fenced, still the committed one; the next release
	// reads the change and refuses, giving back whatever it minted. A guidance change ends nothing.
	for _, proxy := range []bool{false, true} {
		for _, change := range []string{"guidance-control", "tier", "cap"} {
			t.Run(fmt.Sprintf("final-lock/proxy-%v/%s", proxy, change), func(t *testing.T) {
				m, enr, key, _ := newPlaceholderFixture(t, bound(rule("LOGIN_KEY", "example")))
				secret := policytest.Proxied(policytest.Judged(policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierJudge, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)), 900, "ordinary"), "example")
				retag(t, m, secret)
				m.Judge = func(PendingRequest) {}
				_, grant := scopedGrant(t, m, enr, key, "LOGIN_KEY")
				var mints, backs atomic.Int32
				m.Minters = map[string]Minter{policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
					mints.Add(1)
					return secrets.Minted{Value: "held-mint-token"}, nil
				}}
				m.GiveBacks = map[string]GiveBack{policy.TypeGoogleLogin: func(context.Context, string, string, string) { backs.Add(1) }}
				type answer struct {
					values int
					err    error
				}
				release := func() answer {
					if proxy {
						v, _, err := m.AirlockValues(t.Context(), grant)
						return answer{len(v), err}
					}
					v, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
					n := len(v.Values)
					if v.Airlock != nil {
						n += len(v.Airlock.Names)
					}
					return answer{n, err}
				}
				writer, err := m.Store.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Rollback(context.Background())
				if _, err := writer.Exec(t.Context(), `select 1 from grants where id=$1 for no key update`, grant); err != nil {
					t.Fatal(err)
				}
				done := make(chan answer, 1)
				begun := make(chan uint32, 1)
				m.testReleaseTxStarted = func(pid uint32) {
					select {
					case begun <- pid:
					default:
					}
				}
				go func() { done <- release() }()
				backend := testwait.Receive(t, "the release's own final-check backend", begun)
				testwait.Until(t, "the final release check to wait on the grant", func() (struct{}, bool) {
					return struct{}{}, slices.Contains(storetest.LockWaitersBehind(t, m.Store.Pool, writer.Conn().PgConn().PID()), int32(backend))
				})
				switch change {
				case "guidance-control":
					secret.Tags[policy.TagGuidance] = "changed guidance"
				case "tier":
					secret.Tags[policy.TagTier] = policy.TierHuman
				case "cap":
					secret.Tags[policy.TagMaxGrant] = "1s"
				}
				fixtureStore(m).Put(secret)
				committed := make(chan error, 1)
				go func() { committed <- m.Policy.Refresh(context.Background()) }()
				testwait.Until(t, "the policy change to wait behind the release's fence", func() (int, bool) {
					n := len(storetest.LockWaitersBehind(t, m.Store.Pool, backend))
					return n, n > 0
				})
				select {
				case err := <-committed:
					t.Fatalf("the policy change committed under the release's fenced head: %v", err)
				default:
				}
				if err := writer.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				first := testwait.Receive(t, "the release the policy change waited behind", done)
				if first.err != nil || first.values != 1 {
					t.Fatalf("the release whose fence held the head = %+v; want its value, under the head it fenced", first)
				}
				if err := testwait.Receive(t, "the policy change after the release", committed); err != nil {
					t.Fatalf("policy refresh: %v", err)
				}
				used, mintedBefore, backsBefore := len(grantUsedDetails(t, m, grant)), mints.Load(), backs.Load()
				next := release()
				if change == "guidance-control" {
					if next.err != nil || next.values != 1 {
						t.Fatalf("release after a guidance change = %+v", next)
					}
					return
				}
				if next.err == nil || next.values != 0 || len(grantUsedDetails(t, m, grant)) != used {
					t.Fatalf("release after the authority change = %+v", next)
				}
				m.givingBack.Wait()
				if minted, given := mints.Load()-mintedBefore, backs.Load()-backsBefore; minted != given {
					t.Fatalf("the refused release minted %d values and gave back %d", minted, given)
				}
			})
		}
	}
}

func TestAJudgedGrantEndsWhenAnUnservedKeyPrecedesAKeyWhoseJudgeTagIsTakenOff(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"values", "airlock", "reuse"} {
		for _, unservedFirst := range []bool{true, false} {
			for _, change := range []string{"tier", "cap"} {
				t.Run(fmt.Sprintf("%s/unserved-first-%v/%s", path, unservedFirst, change), func(t *testing.T) {
					file := policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"example"}`, `{"name":"SECOND_JUDGED_KEY","proxy":"example"}`)
					m, enr, key := newAirlockFixture(t, file)
					m.Judge = func(PendingRequest) {}
					makeSecret := func(name string, cap int) memory.Secret {
						return policytest.Proxied(policytest.Judged(policytest.Secret(name, fixtureOperator, policy.TierJudge, "fixture-value"), cap, "ordinary"), "example")
					}
					retag(t, m, makeSecret("DEEL_API_KEY", 900), makeSecret(secondJudgeKey, 900))
					_, grant := scopedGrant(t, m, enr, key, "DEEL_API_KEY", secondJudgeKey)
					if _, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); err != nil {
						t.Fatal(err)
					}
					absent, served := "DEEL_API_KEY", secondJudgeKey
					if !unservedFirst {
						absent, served = served, absent
					}
					// Off the agent-secrets key makes only this name unserved, for a cause of its
					// store that a later read can lift, so the grant pauses on it; a refusal of its
					// tags would end the judge's decision of it by itself (perKeyRefusalEnds).
					missing := makeSecret(absent, 900)
					missing.OffKey = true
					lost := makeSecret(served, 599)
					if change == "tier" {
						lost = makeSecret(served, 900)
						lost.Tags[policy.TagTier] = policy.TierHuman
					}
					retag(t, m, missing, lost)
					switch path {
					case "values":
						if v, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); err == nil || len(v.Values) != 0 || v.Airlock != nil {
							t.Fatalf("values = %+v,%v", v, err)
						}
					case "airlock":
						if v, _, err := m.AirlockValues(t.Context(), grant); err == nil || len(v) != 0 {
							t.Fatalf("airlock = %+v,%v", v, err)
						}
					case "reuse":
						e, err := m.enrollment(t.Context(), enr)
						if err != nil {
							t.Fatal(err)
						}
						if _, ok, err := m.reuseLiveGrant(t.Context(), e, []string{"DEEL_API_KEY", secondJudgeKey}, new(600), true, m.Policy.Get(), record.Target{}, projectFacts{}, nil); err != nil || ok {
							t.Fatalf("reuse = %v,%v", ok, err)
						}
					}
					retag(t, m, makeSecret(absent, 900), makeSecret(served, 900))
					if v, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); err == nil || len(v.Values) != 0 || v.Airlock != nil {
						t.Fatalf("restoration revived a grant: %+v,%v", v, err)
					}
					if by, n := endedForGood(t, m, grant); by != GrantEndedActor || n != 1 {
						t.Fatalf("permanent end = %s,%d", by, n)
					}
				})
			}
		}
	}
}

func TestJudgeKeySourceMovesPreserveBoundAuthority(t *testing.T) {
	t.Parallel()
	m, enr, key := newScopedFixture(t)
	secret := policytest.Proxied(policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierJudge, "old-value"), 900, "ordinary"), "example")
	secret.Name = movedSecond + "deel-api-key"
	local := memory.New(secret)
	file := policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"example"}`)
	load := func(prefix string) *policy.Current {
		// The descriptor names the same two source prefixes as the machine's move rule.
		// An explicit provider keeps policytest.Bind from replacing them with memory: forms.
		loader := policytest.Loader(resourceNamed{local}, fixtureService)
		loader.Configuration.StoreProvider = memory.Name
		loader.Configuration.Prefix, loader.Configuration.SourcePrefix = prefix, prefix
		loader.Configuration.SecondSourcePrefix = movedSecond
		if prefix == movedSecond {
			loader.Configuration.SecondSourcePrefix = movedConfigured
		}
		loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, m.Policy, file), fixtureService)
		return policytest.Bound(t, loader, m.Store, m.clock())
	}
	m.Secrets = resourceNamed{local}
	m.Policy = load(movedSecond)
	m.SourcePrefix, m.SecondSourcePrefix = movedSecond, movedConfigured
	m.Chain = NewChainVerifier(m.Store, m.Audience, m.Skew, m.Policy)
	r, grant := scopedGrant(t, m, enr, key, "DEEL_API_KEY")
	second, secondKey := nextBox(t, m)
	pending := scopedPending(t, m, second, secondKey, "DEEL_API_KEY")
	claim := keyClaim(t, m, pending, "DEEL_API_KEY")
	before := keyState(t, m, r)
	pendingBefore := keyState(t, m, pending)
	third, thirdKey := newEnrollment(t, m.Store, "session", "box-c-"+t.Name(), new(fixtureOperator), nil)
	early := scopedPending(t, m, third, thirdKey, "DEEL_API_KEY")
	earlyClaim := keyClaim(t, m, early, "DEEL_API_KEY")
	initial, err := m.Values(t.Context(), grant, enr, ReleaseCall{})
	if err != nil || initial.Airlock == nil {
		t.Fatalf("old release = %+v,%v", initial, err)
	}
	password := initial.Airlock.ProxyPassword
	moved := secret
	moved.Name = movedConfigured + "deel-api-key"
	moved.Value = "new-value"
	local.Put(moved)
	m.Policy = load(movedConfigured)
	m.SourcePrefix, m.SecondSourcePrefix = movedConfigured, movedSecond
	// A SQL projection is not a way to rebind a content-addressed v2 source.
	if _, err := m.Store.Pool.Exec(t.Context(), `update request_secrets set source=$2 where request_id=any($1::uuid[])`, []string{r.ID, pending.ID, early.ID}, movedConfigured+"deel-api-key"); err != nil {
		t.Fatal(err)
	}
	if v, _, err := m.AirlockValues(t.Context(), grant); err != nil || v["DEEL_API_KEY"].Slots[SlotValue] != "new-value" {
		t.Fatalf("moved proxy value = %+v,%v", v, err)
	}
	if _, err := m.AirlockConnection(t.Context(), password); err != nil {
		t.Fatalf("moved cached proxy authority = %v", err)
	}
	if v, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); err != nil || v.Airlock == nil {
		t.Fatalf("moved release = %+v,%v", v, err)
	}
	reused, err := m.Create(t.Context(), enr, signJudgeable(t, m, key, "reuse the moved binding", 600, "DEEL_API_KEY"), "")
	if err != nil || reused.GrantID == nil || *reused.GrantID != grant {
		t.Fatalf("moved reuse = %+v,%v", reused, err)
	}
	if got := keyState(t, m, r); got.Keys[0].Authority.Source != before.Keys[0].Authority.Source {
		t.Fatal("finalized immutable source was rewritten")
	}
	if got := keyState(t, m, pending); got.Keys[0].Authority.Source != pendingBefore.Keys[0].Authority.Source {
		t.Fatal("pending immutable source was rewritten")
	}
	completed := keyResult(t, m, claim, "grant")
	if completed.GrantID == "" || keyState(t, m, pending).Keys[0].Authority.Source != pendingBefore.Keys[0].Authority.Source {
		t.Fatal("pending judge authority did not finalize against its original source")
	}
	if _, err := m.Values(t.Context(), completed.GrantID, second, ReleaseCall{}); err != nil {
		t.Fatal(err)
	}
	m.SecondSourcePrefix = ""
	// An early removal of the second prefix fails closed:
	// the fenced admission refuses the old binding as a moved source and rolls its transaction
	// back, as every in-transaction admission refusal does. The runner's evidence recovery then
	// keeps the paid answer unapplied and the claim spent.
	earlyAnswer := JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}
	if d, err := m.ApplyJudgeKeyResult(t.Context(), earlyClaim, earlyAnswer); !errors.Is(err, ErrGrantNotLive) || !errors.Is(err, errSourceMoved) || d.GrantID != "" || d.Key.Result == "granted" {
		t.Fatalf("early prefix removal finalized old authority: %+v,%v", d, err)
	} else {
		saveRejectedKeyAnswer(t, m, earlyClaim, earlyAnswer, err)
	}
	if got := keyState(t, m, early); got.State != "pending" || got.AggregateRecordID != "" || got.Keys[0].Result != "pending" || got.Keys[0].Verdict != "grant" {
		t.Fatalf("early prefix removal left %+v; want the paid answer kept unapplied and no aggregate", got)
	}
	if _, err := m.AirlockConnection(t.Context(), password); err == nil {
		t.Fatal("early prefix removal kept cached proxy authority")
	}
	if _, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("old binding after early removal = %v", err)
	}
	if _, err := m.Values(t.Context(), completed.GrantID, second, ReleaseCall{}); err == nil {
		t.Fatal("early removal released a newly finalized old binding")
	}
	m.SecondSourcePrefix = movedSecond
	if _, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); !errors.Is(err, ErrGrantNotLive) {
		t.Fatal("restoring prefix revived a permanently ended aggregate")
	}
	if _, err := m.ApplyJudgeKeyResult(t.Context(), earlyClaim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant"}); !errors.Is(err, ErrTerminal) {
		t.Fatalf("a completed refused-to-apply answer ran again: %v", err)
	}
	if _, err := m.HandOverJudgeKeys(t.Context(), *early.RecordID, nil, "calls settled", false); err != nil {
		t.Fatal(err)
	}
	session, err := m.signInToThePage(t.Context(), fixtureOperator)
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.ApplyPersonKeyDecision(t.Context(), *early.RecordID, personScopes(t, m, early, "DEEL_API_KEY"), true, session)
	if err != nil || d.FinalizeError != nil || d.GrantID == "" {
		t.Fatalf("person's original pending binding = %+v,%v", d, err)
	}
	if _, err := m.Values(t.Context(), d.GrantID, third, ReleaseCall{}); err != nil {
		t.Fatalf("pending old binding did not survive the configured move: %v", err)
	}
}

// TestAPerKeyGrantAdoptedWhileItsValuesAreReadIsNotLive: an adoption that moves a per-key grant to
// another enrollment of the session while a release reads its values leaves the grant not live
// for that release, ErrGrantNotLive, which the proxy answers 407: the release's audit reads the
// grant afresh before its transaction and finds another enrollment holding it than the one its
// preflight found, which is a move and no claim on another session's grant (ErrNotYours, which
// the proxy answers 403). The proxy proves its grant by a placeholder and names no owner at all.
// The session's release (Values) and the proxy's (AirlockValues) alike, and neither writes a
// grant.used row. TestAReleaseWhoseGrantEndsDuringItsMintReleasesNothing holds a whole-request
// grant to the same.
func TestAPerKeyGrantAdoptedWhileItsValuesAreReadIsNotLive(t *testing.T) {
	t.Parallel()
	for _, proxy := range []bool{false, true} {
		t.Run(fmt.Sprintf("proxy-%v", proxy), func(t *testing.T) {
			t.Parallel()
			m, enr, key, _ := newPlaceholderFixture(t, bound(rule("LOGIN_KEY", "example")))
			retag(t, m, policytest.Proxied(policytest.Judged(policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierJudge, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)), 900, "ordinary"), "example"))
			m.Judge = func(PendingRequest) {}
			_, grant := scopedGrant(t, m, enr, key, "LOGIN_KEY")
			adopter, _ := newEnrollment(t, m.Store, "session", "adopter-"+t.Name(), new(fixtureOperator), nil)
			moved := false
			m.Minters = map[string]Minter{policy.TypeGoogleLogin: func(ctx context.Context, _ secrets.MintRequest) (secrets.Minted, error) {
				if !moved {
					moved = true
					if _, err := m.Store.Pool.Exec(ctx, `update grants set enrollment_id=$2 where id=$1`, grant, adopter); err != nil {
						return secrets.Minted{}, err
					}
				}
				return secrets.Minted{Value: "minted-access-token"}, nil
			}}
			var err error
			if proxy {
				_, _, err = m.AirlockValues(t.Context(), grant)
			} else {
				_, err = m.Values(t.Context(), grant, enr, ReleaseCall{})
			}
			if !moved {
				t.Fatalf("the release never reached its mint: %v", err)
			}
			if !errors.Is(err, ErrGrantNotLive) || errors.Is(err, ErrNotYours) || len(grantUsedDetails(t, m, grant)) != 0 {
				t.Fatalf("the release of a grant adopted during its mint = %v, %d grant.used rows; want ErrGrantNotLive, never ErrNotYours, and no row", err, len(grantUsedDetails(t, m, grant)))
			}
		})
	}
}
