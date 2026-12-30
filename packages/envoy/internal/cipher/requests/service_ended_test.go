package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// endForGood ends the pod that the enrollment is made for. The enrollment has a session that another pod could
// carry on, which is what the end must not leave to one.
func endForGood(t *testing.T, m *Machine, enrollmentID string) error {
	t.Helper()
	ctx := testwait.Context(t)
	var pod string
	if err := m.Store.Pool.QueryRow(ctx, `update enrollments set kind = 'pod', session_id = 'example-session', carry_principal = 'person:' || operator
		where id = $1 returning runtime_id`, enrollmentID).Scan(&pod); err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, m.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		met, err := enrollments(t, m.Store).EndService(ctx, tx, serviceends.End{Kind: serviceends.KindPod, Record: pod, Reason: "its token leaked", By: "operator@example.com"})
		if err == nil && met.Enrollments != 1 {
			t.Errorf("the end of the pod took %d enrollments, want 1", met.Enrollments)
		}
		return err
	})
}

func TestNothingNewStartsAfterAnEnd(t *testing.T) {
	t.Parallel()
	t.Run("the_runtime_ends_between_its_mint_and_its_values", func(t *testing.T) {
		t.Parallel()
		m, enr, key, _ := newPlaceholderFixture(t, bound(rule("LOGIN_KEY", "example")))
		retag(t, m, policytest.TypeSecret("LOGIN_KEY", fixtureOperator, policy.TierAgent,
			policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
		_, grantID := grantOf(t, m, enr, key, "read the login", "LOGIN_KEY")
		minted := 0
		ends := false
		var givenBack []string
		m.GiveBacks = map[string]GiveBack{policy.TypeGoogleLogin: func(_ context.Context, name, _, _ string) { givenBack = append(givenBack, name) }}
		m.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {
			Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
				minted++
				if ends {
					if err := endForGood(t, m, enr); err != nil {
						return secrets.Minted{}, err
					}
				}
				return secrets.Minted{Value: "minted-access-token"}, nil
			},
			Metadata: func(context.Context, secrets.MintRequest) (secrets.Metadata, error) { return secrets.Metadata{}, nil },
		}}
		if values, _, err := m.AirlockValues(t.Context(), grantID); err != nil || len(values) != 1 {
			t.Fatalf("the release of a runtime that has not ended = %d values, %v, want 1", len(values), err)
		}
		ends = true
		values, _, err := m.AirlockValues(t.Context(), grantID)
		if !errors.Is(err, ErrGrantNotLive) || len(values) != 0 {
			t.Errorf("the release of a runtime that ended during its mint = %d values, %v, want none and ErrGrantNotLive", len(values), err)
		}
		m.givingBack.Wait()
		if len(givenBack) != 1 || givenBack[0] != "LOGIN_KEY" {
			t.Errorf("given back: %q, want the value of the ended runtime's release alone", givenBack)
		}
		if used := len(grantUsedDetails(t, m, grantID)); minted != 2 || used != 1 {
			t.Errorf("%d mints and %d grant.used rows, want 2 and the 1 of the first release", minted, used)
		}
	})

	t.Run("the_model_judge_says_grant_after_the_end", func(t *testing.T) {
		t.Parallel()
		m, enr, key := newJudgeFixture(t)
		req := pendingJudgeable(t, m, enr, key, "the session wants the key", 600, "DEEL_API_KEY")
		scope := m.scopeForDecision(t.Context(), *req.RecordID)
		if err := endForGood(t, m, enr); err != nil {
			t.Fatal(err)
		}
		decided, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "grant", "issue": "ACME-1353"}, scope)
		if !errors.Is(err, ErrTerminal) || decided.GrantID != "" {
			t.Errorf("the judge's grant after the end = %+v, %v, want ErrTerminal and no grant", decided, err)
		}
		var state string
		var grants int
		if err := m.Store.Pool.QueryRow(t.Context(), `select state, (select count(*) from grants) from requests where id = $1`, req.ID).Scan(&state, &grants); err != nil {
			t.Fatal(err)
		}
		if state != "cancelled" || grants != 0 {
			t.Errorf("after the end and the judge's word the request is %s with %d grants, want cancelled with none", state, grants)
		}
	})

	for name, refusal := range map[string]error{"ended": serviceends.ErrEnded, "ends_unread": serviceends.ErrUnjudged} {
		t.Run("a_release_that_waits_for_the_mint_of_another/"+name, func(t *testing.T) {
			t.Parallel()
			var c scopeTokens
			key := scopeKey{account: "ada", repositories: "all", permissions: "contents:read metadata:read"}
			now := time.Now()
			clock := func() time.Time { return now }
			minting, settle := make(chan struct{}), make(chan struct{})
			type answer struct {
				minted secrets.Minted
				err    error
			}
			ended, other := make(chan answer, 1), make(chan answer, 1)
			go func() {
				minted, _, _, err := c.serve(t.Context(), key, []string{"GITHUB_READ"}, clock, func(context.Context) (secrets.Minted, error) {
					close(minting)
					<-settle
					return secrets.Minted{}, refusal
				})
				ended <- answer{minted, err}
			}()
			testwait.Receive(t, "the first release to mint", minting)
			go func() {
				minted, _, _, err := c.serve(t.Context(), key, []string{"GITHUB_READ"}, clock, func(context.Context) (secrets.Minted, error) {
					return secrets.Minted{Value: "ghs_scope", Expires: now.Add(time.Hour)}, nil
				})
				other <- answer{minted, err}
			}()
			testwait.Until(t, "the second release to wait for the first one's mint", func() (int, bool) {
				c.mu.Lock()
				defer c.mu.Unlock()
				return c.fills[key].waiters, c.fills[key].waiters == 1
			})
			close(settle)
			if got := testwait.Receive(t, "the first release", ended); !errors.Is(got.err, refusal) {
				t.Errorf("the release whose mint was not sent answers %v, want %v", got.err, refusal)
			}
			if got := testwait.Receive(t, "the second release", other); got.err != nil || got.minted.Value != "ghs_scope" {
				t.Errorf("the release that waited for it answers %q, %v, want a token of its own at its first try", got.minted.Value, got.err)
			}
		})
	}
}

func TestNoRightEscapesAnEnd(t *testing.T) {
	t.Parallel()
	writers := map[string]func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) (grant func(ctx context.Context) error){
		"a_grant_by_the_policy": func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) func(ctx context.Context) error {
			who, asked := fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "AUTO_TOKEN")
			return func(ctx context.Context) error {
				_, err := m.Create(ctx, who, asked, "")
				return err
			}
		},
		"a_persons_approval": func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) func(ctx context.Context) error {
			asked, err := m.Create(t.Context(), fixturePrincipal(t, m, enr), signRequest(t, m, key, "need it", "DEEL_API_KEY"), "")
			if err != nil {
				t.Fatal(err)
			}
			recordID := pendingRecord(t, "a request that waits for a person", asked)
			return func(ctx context.Context) error {
				_, err := m.ApplyDecision(ctx, recordID, true, fixtureOperator)
				return err
			}
		},
		"the_judges_grant": func(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey) func(ctx context.Context) error {
			policytest.JudgeTags(t, fixtureStore(m), m.Policy, "DEEL_API_KEY", 900, "")
			m.Judge = func(PendingRequest) {}
			recordID := *pendingJudgeable(t, m, enr, key, "the session wants the key", 600, "DEEL_API_KEY").RecordID
			scope := m.scopeForDecision(t.Context(), recordID)
			return func(ctx context.Context) error {
				_, err := m.ApplyJudgeDecision(ctx, recordID, judgeModel, map[string]any{"verdict": "grant", "issue": "ACME-1353"}, scope)
				return err
			}
		},
	}
	begin := func(t *testing.T, m *Machine) pgx.Tx {
		t.Helper()
		tx, err := m.Store.Pool.BeginTx(testwait.Context(t), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	behind := func(t *testing.T, m *Machine, holder uint32, call string, answered <-chan error) (waiter uint32) {
		t.Helper()
		return uint32(testwait.UntilBeforeAnswer(t, "it waits for the transaction before it", call, answered, func() ([]int32, bool) {
			waiting := storetest.LockWaitersBehind(t, m.Store.Pool, holder)
			return waiting, len(waiting) == 1
		})[0])
	}
	each := func(t *testing.T, run func(t *testing.T, m *Machine, grant func(ctx context.Context) error, end func(ctx context.Context, tx pgx.Tx) error)) {
		for name, prepare := range writers {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m, enr, key := newPersonPodFixture(t)
				svc, err := enroll.New(&enroll.Service{Store: m.Store, Subjects: m.Subjects}, PendingEnder{})
				if err != nil {
					t.Fatal(err)
				}
				var pod string
				if err := m.Store.Pool.QueryRow(t.Context(), `select runtime_id from enrollments where id = $1`, enr).Scan(&pod); err != nil {
					t.Fatal(err)
				}
				run(t, m, prepare(t, m, enr, key), func(ctx context.Context, tx pgx.Tx) error {
					_, err := svc.EndService(ctx, tx, serviceends.End{Kind: serviceends.KindPod, Record: pod, Reason: "its token leaked", By: "operator@example.com"})
					return err
				})
			})
		}
	}
	requireGrants := func(t *testing.T, m *Machine, written int) {
		t.Helper()
		var grants, live int
		if err := m.Store.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where revoked_at is null) from grants`).Scan(&grants, &live); err != nil {
			t.Fatal(err)
		}
		if grants != written || live != 0 {
			t.Errorf("after the end %d grants are written and %d of them live, want %d and none", grants, live, written)
		}
	}
	t.Run("the_end_waits_for", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, m *Machine, grant func(ctx context.Context) error, end func(ctx context.Context, tx pgx.Tx) error) {
			ctx, holder, ending := testwait.Context(t), begin(t, m), begin(t, m)
			if _, err := holder.Exec(ctx, `lock table grants in exclusive mode`); err != nil {
				t.Fatal(err)
			}
			granted, ended := make(chan error, 1), make(chan error, 1)
			go func() { granted <- grant(ctx) }()
			granting := behind(t, m, holder.Conn().PgConn().PID(), "the grant", granted)
			go func() {
				err := end(ctx, ending)
				if err == nil {
					err = ending.Commit(ctx)
				}
				ended <- err
			}()
			behind(t, m, granting, "the end", ended)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the grant that came before the end", granted); err != nil {
				t.Errorf("the grant that came before the end: %v", err)
			}
			if err := testwait.Receive(t, "the end that came after the grant", ended); err != nil {
				t.Errorf("the end that came after the grant: %v", err)
			}
			requireGrants(t, m, 1)
		})
	})
	t.Run("the_end_refuses", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, m *Machine, grant func(ctx context.Context) error, end func(ctx context.Context, tx pgx.Tx) error) {
			ctx, ending := testwait.Context(t), begin(t, m)
			if err := end(ctx, ending); err != nil {
				t.Fatal(err)
			}
			granted := make(chan error, 1)
			go func() { granted <- grant(ctx) }()
			behind(t, m, ending.Conn().PgConn().PID(), "the grant", granted)
			if err := ending.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the grant that waited for the end", granted); err == nil {
				t.Error("a grant that waited for the end of its pod was given")
			} else {
				t.Logf("refused with: %v", err)
			}
			requireGrants(t, m, 0)
		})
	})
}
