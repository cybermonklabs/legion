package oauthstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func numberedUse(session string, at time.Time) oauthwire.NumberedUse {
	person, service, principal, scope := "ada@example.com", "", "account:example-worker", "named"
	projects := []string{"ACME"}
	return oauthwire.NumberedUse{Kind: oauthwire.UseRecord, Session: session, Principal: &principal, Principals: []string{}, CoveredBy: []int64{},
		TokenUse: oauthwire.TokenUse{Person: &person, Service: &service, ProjectScope: &scope, Projects: &projects, FirstTokenAt: &at}}
}

func useAnswer(batch oauthstore.UseBatch, on *bool) oauthwire.UseConfirmation {
	last := batch.Request.After
	if n := len(batch.Request.Uses); n > 0 {
		last = batch.Request.Uses[n-1].Number
	}
	return oauthwire.UseConfirmation{Confirmed: last, EffectiveOn: on, OwnUses: []oauthwire.OwnSessionUse{}, BrokerUses: []oauthwire.NumberedUse{}, SessionsToSeal: []string{}, BrokerNewest: batch.Request.BrokerNewest, OwnNewest: batch.Request.OwnNewest, BrokerComplete: last == batch.Request.BrokerNewest, OwnComplete: true, SealsComplete: true, ConfirmedOwn: slices.Clone(batch.Request.HeldOwn), MissingOwn: []int64{}}
}

func markOld(t *testing.T, pool *pgxpool.Pool, session string, principals ...string) {
	t.Helper()
	if len(principals) == 0 {
		if _, err := pool.Exec(t.Context(), `insert into sessions_before_token_facts(session) values ($1)`, session); err != nil {
			t.Fatal(err)
		}
	}
	for _, principal := range principals {
		if _, err := pool.Exec(t.Context(), `insert into sessions_before_token_facts(session,principal) values ($1,$2)`, session, principal); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNumberedUsesIgnoreScopeAliasesAndAppendEarlierTimes(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	use := numberedUse("numbered", factsIssued)
	first, err := s.RecordUse(t.Context(), use)
	if err != nil {
		t.Fatal(err)
	}
	scope := "read-named"
	use.ProjectScope = &scope
	again, err := s.RecordUse(t.Context(), use)
	if err != nil || again != first {
		t.Fatalf("scope-only use = %d, %v; want %d", again, err, first)
	}
	earlier := factsIssued.Add(-time.Hour)
	use.FirstTokenAt = &earlier
	last, err := s.RecordUse(t.Context(), use)
	if err != nil || last <= first {
		t.Fatalf("earlier evidence = %d, %v", last, err)
	}
	for _, sql := range []string{`update oauth_token_facts set first_token_at=now()`, `delete from oauth_token_facts`, `truncate oauth_token_facts`} {
		if _, err := pool.Exec(t.Context(), sql); err == nil {
			t.Fatalf("immutable log accepted %s", sql)
		}
	}
}

func TestNumberedUsesKeepMissingAndEmptyClaimsDistinct(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	base := oauthwire.NumberedUse{Kind: oauthwire.UseRecord, Session: "nullable", Principals: []string{}}
	first, err := s.RecordUse(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	empty, projects := "", []string{}
	changes := []oauthwire.NumberedUse{base, base, base, base, base}
	changes[0].Principal = &empty
	changes[1].Person = &empty
	changes[2].Service = &empty
	changes[3].HeldFor = &empty
	changes[4].Projects = &projects
	for i, use := range changes {
		if number, err := s.RecordUse(t.Context(), use); err != nil || number <= first {
			t.Fatalf("nullable field %d = %d, %v", i, number, err)
		}
	}
	batch, err := s.UseBatch(t.Context())
	if err != nil || len(batch.Request.Uses) != 6 {
		t.Fatalf("nullable rows = %+v, %v", batch, err)
	}
	if batch.Request.Uses[0].Projects != nil || batch.Request.Uses[5].Projects == nil {
		t.Fatal("null and empty projects collapsed")
	}
}

func TestNumberedUsesBecomeVisibleInCommitOrder(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := oauthstore.New(pool).RecordUse(oauthstore.WithTx(t.Context(), tx), numberedUse("first", factsIssued)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.RecordUse(t.Context(), numberedUse("second", factsIssued)); done <- err }()
	storetest.AwaitLockWaiters(t, pool, tx, 1)
	batch, err := s.UseBatch(t.Context())
	if err != nil || len(batch.Request.Uses) != 0 || batch.Request.BrokerNewest != 0 {
		t.Fatalf("uncommitted batch = %+v, %v", batch, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "second broker append", done); err != nil {
		t.Fatal(err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil || len(batch.Request.Uses) != 2 || batch.Request.Uses[0].Session != "first" || batch.Request.Uses[1].Session != "second" {
		t.Fatalf("commit order = %+v, %v", batch, err)
	}
}

func TestUseBatchesConfirmOnlyCarriedRowsAndRejectObsoleteReset(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	for i := range 501 {
		if _, err := s.RecordUse(t.Context(), numberedUse(fmt.Sprintf("page-%03d", i), factsIssued)); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.UseBatch(t.Context())
	if err != nil || len(first.Request.Uses) != 500 {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	answer := useAnswer(first, nil)
	answer.Confirmed = first.Request.BrokerNewest
	if err := s.ConfirmUses(t.Context(), first, answer); err == nil {
		t.Fatal("acknowledged uncarried head")
	}
	answer = useAnswer(first, nil)
	if err := s.ConfirmUses(t.Context(), first, answer); err != nil {
		t.Fatal(err)
	}
	current, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reset := useAnswer(first, nil)
	reset.Reset = true
	reset.Confirmed = 0
	if err := s.ConfirmUses(t.Context(), first, reset); !errors.Is(err, oauthstore.ErrUseAnswerObsolete) {
		t.Fatalf("obsolete reset=%v", err)
	}
	after, err := s.UseBatch(t.Context())
	if err != nil || after.Request.After != current.Request.After {
		t.Fatalf("late reset rewound prefix: %+v, %v", after, err)
	}
}

func TestAMessageCarriesAtMostFourMebibytesOfEachKindOfRow(t *testing.T) {
	t.Parallel()
	for name, long := range map[string]string{"rows of 3 MiB": strings.Repeat("a", 3<<20), "rows of 1 MiB that JSON writes with 6": strings.Repeat("<", 1<<20)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := newStore(t)
			own := make([]oauthwire.OwnSessionUse, 2)
			for i, session := range []string{"first", "second"} {
				use := numberedUse(session, factsIssued)
				use.Person = &long
				if _, err := s.RecordUse(t.Context(), use); err != nil {
					t.Fatal(err)
				}
				own[i] = oauthwire.OwnSessionUse{Number: int64(i + 1), Kind: oauthwire.OwnUseRecord, Session: "own-" + session, Person: &long, TranscriptSources: json.RawMessage("null")}
			}
			for i, session := range []string{"first", "second"} {
				batch, err := s.UseBatch(t.Context())
				var uses []string
				for _, use := range batch.Request.Uses {
					if use.Kind == oauthwire.UseRecord {
						uses = append(uses, use.Session)
					}
				}
				if err != nil || !slices.Equal(uses, []string{session}) {
					t.Fatalf("a page of two long uses holds the uses of %v, %v; want the one of %s alone", uses, err, session)
				}
				answer := useAnswer(batch, nil)
				answer.OwnUses, answer.OwnNewest = own[i:i+1], own[i].Number
				if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
					t.Fatal(err)
				}
			}
			for i := range own {
				batch, err := s.UseBatch(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				answer := useAnswer(batch, nil)
				answer.MissingOwn = []int64{1, 2}[i:]
				if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
					t.Fatal(err)
				}
				batch, err = s.UseBatch(t.Context())
				if err != nil || len(batch.Request.OwnUses) != 1 || batch.Request.OwnUses[0].Number != own[i].Number || len(batch.Request.NotHeldOwn) != 0 {
					t.Fatalf("a message that sends back long rows of Dispatch's own has %d of them and lacks %v, %v; want %d alone", len(batch.Request.OwnUses), batch.Request.NotHeldOwn, err, own[i].Number)
				}
			}
			sendsWholeRecord(t, s)
		})
	}
}

func TestEachAnswerMovesTheListOfSealsOn(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	on, first, second := true, "first", "second"
	for _, c := range []struct {
		name   string
		on     *bool
		since  *string
		cursor string
	}{
		{"the rules are turned on", &on, &first, ""},
		{"the rules stay on", &on, &first, "place-1"},
		{"Dispatch cannot tell about the rules", nil, nil, "place-2"},
		{"the rules were turned on again", &on, &second, ""},
	} {
		batch, err := s.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		answer := useAnswer(batch, c.on)
		answer.RowRulesSince, answer.SessionsToSeal, answer.SealCursor, answer.SealsComplete = c.since, []string{"named"}, c.cursor, false
		if c.cursor == "" {
			answer.SealCursor = "a place in the list that ended"
		}
		if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
			t.Fatal(err)
		}
		if batch, err = s.UseBatch(t.Context()); err != nil || batch.Request.SealCursor != c.cursor {
			t.Errorf("%s: the next message goes on from %q, %v; want %q", c.name, batch.Request.SealCursor, err, c.cursor)
		}
	}
}

func TestUseBatchKeepsTheCurrentSwitchObservationAgainstLateAnswers(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	old, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	answer := useAnswer(old, &on)
	activation := "activation-one"
	answer.RowRulesSince = &activation
	if err := s.ConfirmUses(t.Context(), old, answer); err != nil {
		t.Fatal(err)
	}
	current, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	unknown := useAnswer(current, nil)
	if err := s.ConfirmUses(t.Context(), current, unknown); err != nil {
		t.Fatal(err)
	}
	current, err = s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if current.Request.KnewEffectiveOn == nil || !*current.Request.KnewEffectiveOn || current.Request.KnewRowRulesSince == nil {
		t.Fatal("unknown erased last-known on")
	}
	if err := s.ConfirmUses(t.Context(), current, useAnswer(current, &off)); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmUses(t.Context(), old, answer); !errors.Is(err, oauthstore.ErrUseAnswerObsolete) {
		t.Fatalf("obsolete on=%v", err)
	}
	current, err = s.UseBatch(t.Context())
	if err != nil || current.Request.KnewEffectiveOn == nil || *current.Request.KnewEffectiveOn {
		t.Fatalf("late answer regressed off: %+v, %v", current, err)
	}
}

func TestFinalUseGuardSeesPersonalOnlySealAndRefusedUsesStayNew(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	first, err := s.RecordUse(t.Context(), numberedUse("personal-only", factsIssued))
	if err != nil {
		t.Fatal(err)
	}
	initial, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	on := true
	answer := useAnswer(initial, &on)
	answer.Reset = true
	answer.Confirmed = 0
	answer.SessionsToSeal = []string{"personal-only", "ended-with-no-token"}
	if err := s.ConfirmUses(t.Context(), initial, answer); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := guardUse(t, s, first, "personal-only"); !errors.Is(err, oauthstore.ErrUseUnconfirmed) {
			t.Fatalf("new sealed use = %v", err)
		}
	}
	var ended bool
	if err := pool.QueryRow(t.Context(), `select exists(select 1 from oauth_token_facts where kind='sealed' and session='ended-with-no-token')`).Scan(&ended); err != nil || !ended {
		t.Fatalf("ended session seal = %t, %v", ended, err)
	}
}

func TestUnsealedFirstAndSecondUsesCommitFallbackButSealingWinsRace(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	for _, project := range []string{"ACME", "BETA"} {
		use := numberedUse("new-session", factsIssued)
		projects := []string{project}
		use.Projects = &projects
		number, err := s.RecordUse(t.Context(), use)
		if err != nil {
			t.Fatal(err)
		}
		if err := guardUse(t, s, number, use.Session); err != nil {
			t.Fatal(err)
		}
	}
	var fallbacks, seals int
	if err := pool.QueryRow(t.Context(), `select count(*) filter(where kind='issued_without_yes'),count(*) filter(where kind='sealed') from oauth_token_facts`).Scan(&fallbacks, &seals); err != nil || fallbacks != 2 || seals != 0 {
		t.Fatalf("fallbacks=%d seals=%d err=%v", fallbacks, seals, err)
	}
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if err := s.ConfirmUses(t.Context(), batch, useAnswer(batch, &on)); err != nil {
		t.Fatal(err)
	}
	changed := numberedUse("new-session", factsIssued)
	projects := []string{"GAMMA"}
	changed.Projects = &projects
	number, err := s.RecordUse(t.Context(), changed)
	if err != nil {
		t.Fatal(err)
	}
	if err := guardUse(t, s, number, changed.Session); !errors.Is(err, oauthstore.ErrUseUnconfirmed) {
		t.Fatalf("seal lost to fallback: %v", err)
	}
}

func TestBrokerRestoreReplaysOriginalNumbersAndBothStreamsWithInterleavedAllocation(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	on := true
	use := numberedUse("restored", factsIssued)
	use.Number = 100
	own := oauthwire.OwnSessionUse{Number: 70, Kind: oauthwire.OwnTranscriptSources, Session: "restored", TranscriptSources: json.RawMessage(`{"kind":"sessions","sessions":["parent"]}`)}
	answer := useAnswer(batch, &on)
	answer.BrokerUses = []oauthwire.NumberedUse{use}
	answer.BrokerNewest = 200
	answer.BrokerComplete = false
	answer.OwnUses = []oauthwire.OwnSessionUse{own}
	answer.OwnNewest = 70
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	number, err := s.RecordUse(t.Context(), numberedUse("during-replay", factsIssued))
	if err != nil || number <= 200 {
		t.Fatalf("allocation during replay=%d %v", number, err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	seal := oauthwire.NumberedUse{Number: 200, Kind: oauthwire.SealedRecord, Session: "restored", Principals: []string{}}
	answer = useAnswer(batch, &on)
	answer.BrokerUses = []oauthwire.NumberedUse{seal}
	answer.BrokerNewest = 200
	answer.OwnNewest = 70
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := pool.QueryRow(t.Context(), `select payload from oauth_dispatch_own_uses where number=70`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var restored oauthwire.OwnSessionUse
	if err := json.Unmarshal(stored, &restored); err != nil || restored.Number != 70 || restored.Person != nil || !jsonEqual(restored.TranscriptSources, own.TranscriptSources) {
		t.Fatalf("own restored = %s, %v", stored, err)
	}
	if after, err := s.RecordUse(t.Context(), numberedUse("after-restore", factsIssued)); err != nil || after <= number {
		t.Fatalf("new number = %d, %v", after, err)
	}
}

const numberedUsesMigration = "../store/migrations/0078_numbered_oauth_uses.up.sql"

func applyNumberedUses(t testing.TB, pool *pgxpool.Pool) error {
	t.Helper()
	migration, err := os.ReadFile(numberedUsesMigration)
	if err != nil {
		t.Fatal(err)
	}
	return pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local lock_timeout = '2s';`+string(migration))
		return err
	})
}

func TestTheNumberedMigrationWaitsForNoReaderOfATokenRow(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	beforeTokenFacts(t, pool)
	applyTokenFacts(t, pool)
	for _, table := range []string{accessTokens, narrowedTokens} {
		storeToken(t, pool, table, "held", `{"session":{"extra":{"session":"held"}}}`)
	}
	delegation, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = delegation.Rollback(context.Background()) })
	for _, table := range []string{accessTokens, narrowedTokens} {
		if _, err := delegation.Exec(t.Context(), `select signature from `+table+` where signature = 'held' for share`); err != nil {
			t.Fatal(err)
		}
	}
	if err := applyNumberedUses(t, pool); err != nil {
		t.Fatalf("the migration beside a transaction that holds a token's row: %v", err)
	}
}

func TestNumberedMigrationMarksGrantsOldSessionsAndNullableFactsInTheOrderOfTheirIssue(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	beforeTokenFacts(t, pool)
	applyTokenFacts(t, pool)
	storeToken(t, pool, accessTokens, "gone", `{"requestedAt":"2020-01-01T09:00:00Z","session":{"extra":{"session":"gone"}}}`)
	if _, err := pool.Exec(t.Context(), `delete from oauth_access_tokens where signature='gone'`); err != nil {
		t.Fatal(err)
	}
	storeToken(t, pool, accessTokens, "live", `{"requestedAt":"2020-01-02T09:00:00Z","session":{"username":"account:worker","extra":{"session":"live","projects":"BETA ACME"}}}`)
	grant := resultGrant("unminted", time.Now().Add(time.Hour))
	grant.Session = "unminted"
	if err := s.CreateResultGrant(t.Context(), grant); err != nil {
		t.Fatal(err)
	}
	markOld(t, pool, "ended", "account:first", "account:second")
	if err := applyNumberedUses(t, pool); err != nil {
		t.Fatal(err)
	}
	var numbered int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts`).Scan(&numbered); err != nil || numbered != 0 {
		t.Fatalf("the migration numbered %d rows itself, %v; want none", numbered, err)
	}
	numberUses(t, s)
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]oauthwire.NumberedUse{}
	var order []string
	for _, use := range batch.Request.Uses {
		if use.Kind == oauthwire.UseRecord || use.Kind == oauthwire.BeforeRecords {
			got[use.Session] = use
			order = append(order, use.Session)
		}
	}
	if len(got) != 4 || got["gone"].Principal != nil || got["gone"].Projects != nil || !slices.Equal(got["ended"].Principals, []string{"account:first", "account:second"}) {
		t.Fatalf("migration rows = %+v", got)
	}
	if want := []string{"ended", "gone", "live", "unminted"}; !slices.Equal(order, want) {
		t.Errorf("the uses got their numbers in the order %q, want %q", order, want)
	}
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	aa, _ := json.Marshal(x)
	bb, _ := json.Marshal(y)
	return string(aa) == string(bb)
}
