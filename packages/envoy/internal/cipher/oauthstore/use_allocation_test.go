package oauthstore_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func setUseAllocationClock(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var definition string
	if err := pool.QueryRow(t.Context(), `select pg_get_functiondef('append_oauth_use(jsonb,boolean)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	const clock = "floor(extract(epoch from clock_timestamp()) * 1000000)::bigint"
	if !strings.Contains(definition, clock) {
		t.Fatal("allocation clock fixture did not find database clock")
	}
	definition = strings.Replace(definition, clock, "3600000001::bigint", 1)
	if _, err := pool.Exec(t.Context(), definition); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreBoundPrecedesClockAndAllowsAllocationAcrossTwoOriginalReplays(t *testing.T) {
	t.Parallel()
	original := oauthwire.NumberedUse{Number: 7200000001, Kind: oauthwire.BeforeRecords, Session: "original-lost-mark", Principals: []string{"account:retained"}, CoveredBy: []int64{}}
	retained := []oauthwire.NumberedUse{original}
	for _, attempt := range []string{"first-restore", "second-restore"} {
		t.Run(attempt, func(t *testing.T) {
			s, pool := newStore(t)
			setUseAllocationClock(t, pool)
			batch, err := s.UseBatch(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			base := oauthwire.NumberedUse{Number: 100, Kind: oauthwire.BeforeRecords, Session: "restored-base", Principals: []string{}, CoveredBy: []int64{}}
			answer := useAnswer(batch, nil)
			answer.BrokerUses, answer.BrokerNewest = []oauthwire.NumberedUse{base}, 100
			if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
				t.Fatal(err)
			}
			bound := retained[len(retained)-1].Number
			input := oauthwire.SessionUseRestore{ID: attempt, Sessions: []string{}, Projects: []string{}, RowRulesSince: "restored-on", BrokerNewest: bound}
			if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{}); err != nil {
				t.Fatal(err)
			}
			number, err := s.RecordUse(t.Context(), numberedUse("new-during-"+attempt, factsIssued))
			if err != nil || number != bound+1 {
				t.Fatalf("new number=%d %v, want %d above the retained bound and slow clock", number, err, bound+1)
			}
			batch, err = s.UseBatch(t.Context())
			if err != nil || !batch.ReplayPending || batch.Request.BrokerNewest != 100 {
				t.Fatalf("local allocation skipped original replay: %+v %v", batch, err)
			}
			answer = useAnswer(batch, nil)
			answer.BrokerUses, answer.BrokerNewest = retained, bound
			if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
				t.Fatal(err)
			}
			for _, original := range retained {
				var count int
				if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where number=$1`, original.Number).Scan(&count); err != nil || count != 1 {
					t.Fatalf("original %d retained %d times: %v", original.Number, count, err)
				}
			}
			for range 3 {
				batch, err = s.UseBatch(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if len(batch.Request.Uses) == 0 {
					break
				}
				if err := s.ConfirmUses(t.Context(), batch, useAnswer(batch, nil)); err != nil {
					t.Fatal(err)
				}
			}
			batch, err = s.UseBatch(t.Context())
			if err != nil || batch.ReplayPending || len(batch.Request.Uses) != 0 {
				t.Fatalf("replay did not drain: %+v %v", batch, err)
			}
			rows, err := pool.Query(t.Context(), `select payload from oauth_token_facts where number>100 order by number`)
			if err != nil {
				t.Fatal(err)
			}
			retained, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (oauthwire.NumberedUse, error) {
				var use oauthwire.NumberedUse
				err := row.Scan(&use)
				return use, err
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRestoreBoundValidationAndMonotoneIdempotentPreparation(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	input := oauthwire.SessionUseRestore{ID: "valid", Sessions: []string{}, Projects: []string{}, RowRulesSince: "on", BrokerNewest: 7200000001}
	if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{}); err != nil {
		t.Fatal(err)
	}
	input.ID, input.BrokerNewest = "smaller", 100
	if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{}); err != nil {
		t.Fatal(err)
	}
	var head int64
	if err := pool.QueryRow(t.Context(), `select broker_head from oauth_token_facts_delivery`).Scan(&head); err != nil || head != 7200000001 {
		t.Fatalf("restore bound regressed=%d %v", head, err)
	}
	input.ID, input.BrokerNewest = "negative", -1
	if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{}); err == nil {
		t.Fatal("negative typed restore bound accepted")
	}
	var decoded oauthwire.SessionUseRestore
	if err := json.Unmarshal([]byte(`{"id":"missing","sessions":[],"projects":[],"rules_were_off":false,"all":false,"row_rules_since":"on"}`), &decoded); err == nil {
		t.Fatal("missing broker bound accepted")
	}
}

func TestHubOnlyBrokerBoundDoesNotPreventReplayCompletion(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	setUseAllocationClock(t, pool)
	input := oauthwire.SessionUseRestore{ID: "hub-only-bound", Sessions: []string{}, Projects: []string{}, RowRulesSince: "on", BrokerNewest: 7200000001}
	if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{}); err != nil {
		t.Fatal(err)
	}
	number, err := s.RecordUse(t.Context(), numberedUse("after-hub-only-loss", factsIssued))
	if err != nil || number != 7200000002 {
		t.Fatalf("allocation above hub-only bound=%d %v", number, err)
	}
	batch, err := s.UseBatch(t.Context())
	if err != nil || batch.Request.BrokerNewest != 0 || len(batch.Request.Uses) != 0 || batch.Request.KnewEffectiveOn != nil || batch.Request.KnewRowRulesSince != nil {
		t.Fatalf("pending page leaked fresh rows or switch knowledge: %+v %v", batch.Request, err)
	}
	on, activation := true, "on"
	answer := useAnswer(batch, &on)
	answer.RowRulesSince = &activation
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil || batch.ReplayPending || batch.Request.BrokerNewest != number || len(batch.Request.Uses) != 1 || batch.Request.Uses[0].Number != number || batch.Request.KnewEffectiveOn == nil || !*batch.Request.KnewEffectiveOn || batch.Request.KnewRowRulesSince == nil || *batch.Request.KnewRowRulesSince != activation {
		t.Fatalf("complete surviving streams did not expose fresh rows and current switch: %+v %v", batch, err)
	}
	a, err := s.ReadUseAdmission(t.Context(), "after-hub-only-loss", number)
	if err != nil || a.Known {
		t.Fatalf("replay completion confirmed an uncarried new use: %+v %v", a, err)
	}
	var head int64
	if err := pool.QueryRow(t.Context(), `select broker_head from oauth_token_facts_delivery`).Scan(&head); err != nil || head != 7200000001 {
		t.Fatalf("completion discarded allocation bound=%d %v", head, err)
	}
}

func TestPendingReplayFreezesPrefixAndSwitchKnowledgeAcrossLateAnswers(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	setUseAllocationClock(t, pool)
	input := oauthwire.SessionUseRestore{ID: "first-page", Sessions: []string{}, Projects: []string{}, RowRulesSince: "on", BrokerNewest: 7200000001}
	if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{}); err != nil {
		t.Fatal(err)
	}
	stale, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	on, activation := true, "on"
	first := oauthwire.NumberedUse{Number: 100, Kind: oauthwire.SealedRecord, Session: "first-original", Principals: []string{}, CoveredBy: []int64{}}
	answer := useAnswer(stale, &on)
	answer.RowRulesSince, answer.BrokerUses, answer.BrokerNewest = &activation, []oauthwire.NumberedUse{first}, 200
	answer.BrokerComplete, answer.OwnComplete = false, false
	if err := s.ConfirmUses(t.Context(), stale, answer); err != nil {
		t.Fatal(err)
	}
	number, err := s.RecordUse(t.Context(), numberedUse("interleaved", factsIssued))
	if err != nil || number != 7200000002 {
		t.Fatalf("interleaved allocation=%d %v", number, err)
	}
	input.ID = "next-operator-page"
	if _, err := s.PrepareSessionUseRestore(t.Context(), input, []string{}); err != nil {
		t.Fatal(err)
	}
	off := false
	if err := s.ConfirmUses(t.Context(), stale, useAnswer(stale, &off)); !errors.Is(err, oauthstore.ErrUseAnswerObsolete) {
		t.Fatalf("late answer changed replay or switch: %v", err)
	}
	for range 2 {
		batch, err := s.UseBatch(t.Context())
		if err != nil || !batch.ReplayPending || batch.Request.BrokerNewest != 100 || batch.Request.KnewEffectiveOn != nil || batch.Request.KnewRowRulesSince != nil {
			t.Fatalf("pending page unfroze prefix or exposed switch: %+v %v", batch, err)
		}
		for _, use := range batch.Request.Uses {
			if use.Number > 100 {
				t.Fatalf("pending page exposed new local row: %+v", use)
			}
		}
		answer := useAnswer(batch, &on)
		answer.RowRulesSince, answer.BrokerNewest = &activation, 200
		answer.BrokerComplete, answer.OwnComplete = false, false
		if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
			t.Fatal(err)
		}
	}
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	last := oauthwire.NumberedUse{Number: 200, Kind: oauthwire.SealedRecord, Session: "last-original", Principals: []string{}, CoveredBy: []int64{}}
	answer = useAnswer(batch, &on)
	answer.RowRulesSince, answer.BrokerUses, answer.BrokerNewest = &activation, []oauthwire.NumberedUse{last}, 200
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil || batch.ReplayPending || batch.Request.BrokerNewest != number || batch.Request.KnewEffectiveOn == nil || !*batch.Request.KnewEffectiveOn || batch.Request.KnewRowRulesSince == nil || *batch.Request.KnewRowRulesSince != activation {
		t.Fatalf("completed replay failed to expose fresh prefix and switch: %+v %v", batch, err)
	}
}
