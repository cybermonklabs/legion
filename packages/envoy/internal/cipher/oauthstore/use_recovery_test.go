package oauthstore_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestSecondBrokerRestoreRetainsOriginalOwnClosureAndTranscriptOrigin(t *testing.T) {
	t.Parallel()
	original, _ := newStore(t)
	projects := []string{"ACME", "BETA"}
	sum := sha256.Sum256([]byte("closed-through-restores"))
	hash := hex.EncodeToString(sum[:])
	registration, at := "opaque-original-registration", int64(1798531200000)
	own := []oauthwire.OwnSessionUse{
		{Number: 80, Kind: oauthwire.OwnRestoreClosed, SessionSHA256: &hash, Projects: &projects},
		{Number: 90, Kind: oauthwire.OwnTranscriptSources, Session: "fork-of-closed", TranscriptSources: json.RawMessage(`{"kind":"sessions","sessions":["closed-through-restores"]}`), Registration: &registration, RegisteredAt: &at, TranscriptSourcesAt: &at},
	}
	batch, err := original.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answer := useAnswer(batch, nil)
	answer.OwnUses, answer.OwnNewest = own, 90
	if err := original.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	exported, err := original.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, unrelated := range []string{"unrelated-first-restore", "unrelated-second-restore"} {
		restored, _ := newStore(t)
		batch, err = restored.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		answer = useAnswer(batch, nil)
		answer.BrokerUses, answer.BrokerNewest = exported.Request.Uses, exported.Request.BrokerNewest
		answer.OwnNewest = 90
		answer.OwnUses = own
		answer.MissingOwn = []int64{80, 81, 90}
		if err := restored.ConfirmUses(t.Context(), batch, answer); err != nil {
			t.Fatal(err)
		}
		asked, err := restored.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		proof := asked.Request.OwnUses
		if len(proof) != 2 || !slices.Equal(asked.Request.NotHeldOwn, []int64{81}) {
			t.Fatalf("restored exact own proof=%+v, not held %v", proof, asked.Request.NotHeldOwn)
		}
		if proof[0].Session != "" || proof[0].SessionSHA256 == nil || *proof[0].SessionSHA256 != hash || !slices.Equal(*proof[0].Projects, projects) {
			t.Fatalf("closure identity changed: %+v", proof[0])
		}
		origin := proof[1]
		if !jsonEqual(origin.TranscriptSources, own[1].TranscriptSources) || origin.Registration == nil || *origin.Registration != registration || origin.RegisteredAt == nil || *origin.RegisteredAt != at || origin.TranscriptSourcesAt == nil || *origin.TranscriptSourcesAt != at {
			t.Fatalf("origin proof changed: %+v", origin)
		}
		for _, name := range []string{"closed-through-restores", unrelated} {
			number, err := restored.RecordUse(t.Context(), numberedUse(name, factsIssued))
			if err != nil {
				t.Fatal(err)
			}
			a, err := restored.ReadUseAdmission(t.Context(), name, number)
			if err != nil || a.Sealed != (name == "closed-through-restores") {
				t.Fatalf("restored seal %s=%+v %v", name, a, err)
			}
		}
		exported, err = restored.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestOriginalBrokerReplayMismatchRollsBackEarlierRowsAndSwitch(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	number, err := s.RecordUse(t.Context(), numberedUse("recorded-since", factsIssued))
	if err != nil {
		t.Fatal(err)
	}
	earlier := numberedUse("must-roll-back", factsIssued)
	earlier.Number = number - 1
	bad := numberedUse("another-original", factsIssued)
	bad.Number = number
	on := true
	answer := useAnswer(batch, &on)
	answer.BrokerUses, answer.BrokerNewest = []oauthwire.NumberedUse{earlier, bad}, number
	if err := s.ConfirmUses(t.Context(), batch, answer); err == nil || !strings.Contains(err.Error(), "another immutable payload") {
		t.Fatalf("another payload under a stored broker number: %v", err)
	}
	var exists bool
	if err := pool.QueryRow(t.Context(), `select exists(select 1 from oauth_token_facts where number=$1)`, number-1).Scan(&exists); err != nil || exists {
		t.Fatalf("partial replay escaped rollback=%t %v", exists, err)
	}
	current, err := s.UseBatch(t.Context())
	if err != nil || current.Request.KnewEffectiveOn != nil {
		t.Fatalf("failed replay changed effective answer=%+v %v", current.Request.KnewEffectiveOn, err)
	}
}

func lostUses(t *testing.T, uses int) (restored *oauthstore.Store, pool *pgxpool.Pool, lost []oauthwire.NumberedUse) {
	t.Helper()
	before, _ := newStore(t)
	for i := range uses {
		if _, err := before.RecordUse(t.Context(), numberedUse("lost-"+strconv.Itoa(i), factsIssued)); err != nil {
			t.Fatal(err)
		}
	}
	for {
		batch, err := before.UseBatch(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, use := range batch.Request.Uses {
			if use.Kind == oauthwire.UseRecord {
				lost = append(lost, use)
			}
		}
		if len(lost) == uses {
			restored, pool = newStore(t)
			return restored, pool, lost
		}
		if err := before.ConfirmUses(t.Context(), batch, useAnswer(batch, nil)); err != nil {
			t.Fatal(err)
		}
	}
}

func dispatchHolding(batch oauthstore.UseBatch, held []oauthwire.NumberedUse) oauthwire.UseConfirmation {
	answer := useAnswer(batch, nil)
	carried := map[int64]bool{}
	for _, use := range batch.Request.Uses {
		carried[use.Number] = true
	}
	var missing []oauthwire.NumberedUse
	for _, use := range held {
		answer.BrokerNewest = max(answer.BrokerNewest, use.Number)
		if use.Number > batch.Request.After && !carried[use.Number] && (use.Number < answer.Confirmed || use.Number > batch.Request.BrokerNewest && answer.Confirmed == batch.Request.BrokerNewest) {
			missing = append(missing, use)
		}
	}
	if len(missing) > oauthwire.MaxNumberedUses {
		missing = missing[:oauthwire.MaxNumberedUses]
		answer.Reset, answer.Confirmed, answer.BrokerComplete = true, batch.Request.After, false
	}
	answer.BrokerUses = missing
	return answer
}

func TestARestoredBrokerThatIssuedFirstGetsItsLostRowsBack(t *testing.T) {
	t.Parallel()
	for _, uses := range []int{1, 600} {
		t.Run(strconv.Itoa(uses), func(t *testing.T) {
			t.Parallel()
			s, pool, lost := lostUses(t, uses)
			projects := []string{"ACME"}
			own := oauthwire.OwnSessionUse{Number: 5, Kind: oauthwire.OwnUseRecord, Session: "told-by-dispatch", Projects: &projects}
			numbered := oauthwire.NumberedUse{Number: lost[len(lost)-1].Number + 1, Kind: oauthwire.DispatchOwnRecord, Session: own.Session, Own: &own, Principals: []string{}, CoveredBy: []int64{}}
			held := append(slices.Clone(lost), numbered)
			fresh, err := s.RecordUse(t.Context(), numberedUse("issued-first", factsIssued))
			if err != nil {
				t.Fatal(err)
			}
			if fresh <= numbered.Number {
				t.Fatalf("the new use has the number %d below a lost one, so the test proves nothing", fresh)
			}
			if err := guardUse(t, s, fresh, "issued-first"); err != nil {
				t.Fatal(err)
			}
			complete := false
			for range 6 {
				batch, err := s.UseBatch(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				answer := dispatchHolding(batch, held)
				if answer.OwnNewest = own.Number; batch.Request.OwnNewest < own.Number {
					answer.OwnUses = []oauthwire.OwnSessionUse{own}
				}
				if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
					t.Fatal(err)
				}
				if complete = answer.BrokerComplete; complete {
					break
				}
			}
			batch, err := s.UseBatch(t.Context())
			if err != nil || !complete || batch.ReplayPending {
				t.Fatalf("after 6 messages complete=%t, replay pending=%t, %v", complete, batch.ReplayPending, err)
			}
			var ownNumbers []int64
			if err := pool.QueryRow(t.Context(), `select array_agg(number) from oauth_token_facts where kind = 'dispatch_own'`).Scan(&ownNumbers); err != nil || !slices.Equal(ownNumbers, []int64{numbered.Number}) {
				t.Fatalf("Dispatch's own row stands in the record at %v, %v; want it once, at its number %d of before the restore", ownNumbers, err, numbered.Number)
			}
			for _, use := range append(lost, oauthwire.NumberedUse{Number: fresh, Session: "issued-first"}) {
				if a, err := s.ReadUseAdmission(t.Context(), use.Session, use.Number); err != nil || !a.Known || !a.Sealed {
					t.Fatalf("the use %d of %s after the exchange: %+v, %v; want it confirmed and its session sealed", use.Number, use.Session, a, err)
				}
			}
		})
	}
}

func TestARestoredBrokerGetsACoverageAfterTheRowsThatItNames(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	numbered := func(number int64, session, principal string) oauthwire.NumberedUse {
		use := numberedUse(session, factsIssued)
		use.Number, use.Principal = number, &principal
		return use
	}
	var held []oauthwire.NumberedUse
	for number := range int64(oauthwire.MaxNumberedUses) {
		held = append(held, numbered(number+1, "old-"+strconv.FormatInt(number, 10), "account:old"))
	}
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmUses(t.Context(), batch, dispatchHolding(batch, held)); err != nil {
		t.Fatal(err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	newest := batch.Request.BrokerNewest
	lost, required := numbered(600, "covered", "account:first"), numbered(newest+10, "covered", "account:second")
	coverage := oauthwire.NumberedUse{Number: newest + 11, Kind: oauthwire.IssuedWithCoverage, Session: "covered", Principals: []string{}, UseNumber: &required.Number, CoveredBy: []int64{lost.Number}}
	held = append(held, lost, required, coverage)
	early := useAnswer(batch, nil)
	early.BrokerUses, early.BrokerNewest = []oauthwire.NumberedUse{required, coverage}, coverage.Number
	if last := batch.Request.Uses[len(batch.Request.Uses)-1].Number; last >= lost.Number || early.ValidateFor(batch.Request) == nil {
		t.Fatalf("a message that ends at %d of %d got rows above its newest, and the broker took them", last, newest)
	}
	complete := false
	for range 4 {
		answer := dispatchHolding(batch, held)
		if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
			t.Fatal(err)
		}
		if complete = answer.BrokerComplete; complete {
			break
		}
		if batch, err = s.UseBatch(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where number=any($1::bigint[])`, []int64{lost.Number, required.Number, coverage.Number}).Scan(&rows); err != nil || rows != 3 || !complete {
		t.Fatalf("the broker has %d of the 3 rows that it lost, and lacks none %t, %v", rows, complete, err)
	}
}
