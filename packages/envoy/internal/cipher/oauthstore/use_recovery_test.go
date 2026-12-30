package oauthstore_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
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
	answer.OwnUses, answer.OwnNewest, answer.OwnProjectNewest = own, 90, 90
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
		answer.OwnNewest, answer.OwnProjectNewest = 90, 90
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
	use := numberedUse("original-broker", factsIssued)
	use.Number = 200
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	answer := useAnswer(batch, nil)
	answer.BrokerUses, answer.BrokerNewest = []oauthwire.NumberedUse{use}, 200
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	batch, err = s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	batch.Request.BrokerNewest = 100
	earlier := numberedUse("must-roll-back", factsIssued)
	earlier.Number = 150
	bad := use
	bad.Session = "rewritten-original"
	on := true
	answer = useAnswer(batch, &on)
	answer.BrokerUses, answer.BrokerNewest = []oauthwire.NumberedUse{earlier, bad}, 200
	if err := s.ConfirmUses(t.Context(), batch, answer); err == nil {
		t.Fatal("changed immutable broker payload accepted")
	}
	var exists bool
	if err := pool.QueryRow(t.Context(), `select exists(select 1 from oauth_token_facts where number=150)`).Scan(&exists); err != nil || exists {
		t.Fatalf("partial replay escaped rollback=%t %v", exists, err)
	}
	current, err := s.UseBatch(t.Context())
	if err != nil || current.Request.KnewEffectiveOn != nil {
		t.Fatalf("failed replay changed effective answer=%+v %v", current.Request.KnewEffectiveOn, err)
	}
}
