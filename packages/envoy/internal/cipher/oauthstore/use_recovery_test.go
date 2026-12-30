package oauthstore_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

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

func TestARestoredBrokerThatIssuedFirstGetsItsLostRowsBack(t *testing.T) {
	t.Parallel()
	for _, uses := range []int{1, 600} {
		t.Run(strconv.Itoa(uses), func(t *testing.T) {
			t.Parallel()
			h := newUseHistory(t, 0, oauthwire.MaxNumberedUses, oauthwire.MaxNumberedUses)
			for i := range uses {
				_, err := h.s.RecordUse(t.Context(), numberedUse("lost-"+strconv.Itoa(i), factsIssued))
				h.try("record a use", err)
			}
			h.settles()
			h.dispatch.own[5] = oauthwire.OwnSessionUse{Number: 5, Kind: oauthwire.OwnUseRecord, Session: "told-by-dispatch", Projects: &[]string{"ACME"}, TranscriptSources: json.RawMessage("null")}
			h.settles()
			lost := h.dispatch.newest()
			h.s, h.pool = newStore(t)
			h.last = ""
			fresh, err := h.s.RecordUse(t.Context(), numberedUse("issued-first", factsIssued))
			h.try("record a use after the restore", err)
			if fresh <= lost {
				t.Fatalf("the new use has the number %d and the last lost row %d, so the test proves nothing", fresh, lost)
			}
			h.try("issue a use after the restore", guardUse(t, h.s, fresh, "issued-first"))
			h.settles()
			h.checksRows()
			for _, use := range h.dispatch.rows {
				if use.Kind != oauthwire.UseRecord {
					continue
				}
				if a, err := h.s.ReadUseAdmission(t.Context(), use.Session, use.Number); err != nil || !a.Known || !a.Sealed {
					t.Fatalf("the use %d of %s after the exchange: %+v, %v; want it confirmed and its session sealed", use.Number, use.Session, a, err)
				}
			}
		})
	}
}
