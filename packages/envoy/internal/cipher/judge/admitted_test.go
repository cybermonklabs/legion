package judge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writeAdmitted writes an admitted-keys file of keys at path, modified at modified.
func writeAdmitted(t *testing.T, path string, modified time.Time, keys ...AdmittedKey) {
	t.Helper()
	raw, err := json.Marshal(AdmittedFile{Version: 1, Keys: append([]AdmittedKey{}, keys...)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

// admittedKey is testSecret as replay admits it: under testGuidance, for testModel, with this
// judge's prompt digest.
func admittedKey() AdmittedKey {
	return AdmittedKey{Name: testSecret, GuidanceDigest: Digest([]byte(testGuidance)), Model: testModel, PromptDigest: PromptDigest(), ReportSHA256: Digest([]byte("report"))}
}

// TestTheJudgeDecidesOnlyAnAdmittedKey: the judge asks the model about a key only when the
// admitted-keys file (JUDGE_ADMITTED_FILE, read through ReadAdmitted) names it with the guidance
// digest of the guidance the held answer gives it, the judge's own model id and its own prompt
// digest. A file that names the key absent, or under another guidance digest, another model or
// another prompt digest, makes no model call and hands the request to its person, the verdict's
// last check, admitted, failed and saying why; a file whose entry equals all three makes one call.
// Serve reads the file again when its modification time moves, so a key admitted after the judge
// started is decided from the next poll on.
func TestTheJudgeDecidesOnlyAnAdmittedKey(t *testing.T) {
	for _, c := range []struct {
		name   string
		entry  func(*AdmittedKey)
		absent bool
		says   string
	}{
		{name: "key absent", absent: true, says: testSecret + " is not in the admitted-keys file"},
		{name: "another guidance digest", entry: func(k *AdmittedKey) { k.GuidanceDigest = Digest([]byte(testGuidance + " ")) }, says: "admitted under the guidance digest"},
		{name: "another model id", entry: func(k *AdmittedKey) { k.Model = "another-model" }, says: "admitted for the model another-model"},
		{name: "another prompt digest", entry: func(k *AdmittedKey) { k.PromptDigest = Digest([]byte("another prompt")) }, says: "admitted under the prompt digest"},
		{name: "all equal"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
			opts := testOptions(t, dispatch, model, broker)
			path := filepath.Join(t.TempDir(), "admitted.json")
			entry := admittedKey()
			if c.entry != nil {
				c.entry(&entry)
			}
			if c.absent {
				entry.Name = shortJudgeSecret
			}
			writeAdmitted(t, path, time.Now(), entry)
			admitted, err := ReadAdmitted(path)
			if err != nil {
				t.Fatal(err)
			}
			opts.Admitted = admitted
			New(t.Context(), opts).consider(t.Context(), broker.request(pending()))

			if c.says == "" {
				if granted, _ := broker.rows(); model.asked() != 1 || len(granted) != 1 {
					t.Fatalf("the model got %d calls and the run posted %d grants; want one call and its grant", model.asked(), len(granted))
				}
				if checks := broker.verdicts()[0].Checks; checks[len(checks)-1] != (wire.JudgeCheck{Check: checkAdmitted, Passed: true}) {
					t.Errorf("the grant's last check is %+v; want admitted, passed", checks[len(checks)-1])
				}
				return
			}
			v := theOneRow(t, broker)
			if model.asked() != 0 || asked(v) || v.Outcome != wire.VerdictHandOver {
				t.Errorf("the model got %d calls; the verdict holds calls %v and outcome %q; want no call and a hand-over", model.asked(), v.Calls, v.Outcome)
			}
			if failed, detail := failedCheck(t, v), failedDetail(t, v); failed != checkAdmitted || !strings.Contains(detail, c.says) {
				t.Errorf("the verdict names %q failing with %q; want %q, saying %q", failed, detail, checkAdmitted, c.says)
			}
		})
	}

	t.Run("the file read again when its modification time moves", func(t *testing.T) {
		dispatch, model, broker := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, grantReason)), newBroker()
		opts := testOptions(t, dispatch, model, broker)
		path := filepath.Join(t.TempDir(), "admitted.json")
		started := time.Now().Add(-time.Hour)
		writeAdmitted(t, path, started)
		admitted, err := ReadAdmitted(path)
		if err != nil {
			t.Fatal(err)
		}
		opts.Admitted = admitted
		runner := New(t.Context(), opts)
		first, second := heldRequest(1, "enrollment-1"), heldRequest(2, "enrollment-2")
		broker.holding = []pendingRequest{first}
		if err := runner.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		theHandOver(t, broker, "the first record's hand-over, its key admitted by no file yet")
		// The key's replay passes and writes the file again: a later modification time.
		writeAdmitted(t, path, started.Add(time.Minute), admittedKey())
		broker.mu.Lock()
		broker.holding = []pendingRequest{first, second}
		broker.mu.Unlock()
		if err := runner.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		v := theGrant(t, broker, "the second record's grant, its key admitted by the file read again")
		if v.RecordID != second.RecordID || model.asked() != 1 {
			t.Errorf("the grant names %s and the model got %d calls; want %s's one call", v.RecordID, model.asked(), second.RecordID)
		}
	})

	t.Run("a file that is not of the file's form", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "admitted.json")
		for _, raw := range []string{`{"version":2,"keys":[]}`, `{"version":1,"keys":[{"name":"A"},{"name":"A"}]}`, `{"version":1,"keys":[],"revoked":true}`, `not json`} {
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadAdmitted(path); err == nil {
				t.Errorf("ReadAdmitted of %s = nil; want a refusal", raw)
			}
		}
		if _, err := ReadAdmitted(filepath.Join(t.TempDir(), "none.json")); err == nil {
			t.Errorf("ReadAdmitted of no file = nil; want a refusal")
		}
	})
}

// theGrant waits for broker's one grant verdict and answers it.
func theGrant(t *testing.T, broker *fakeBroker, what string) wire.JudgeVerdict {
	t.Helper()
	return testwait.Until(t, what, func() (wire.JudgeVerdict, bool) {
		granted, _ := broker.rows()
		if len(granted) != 1 {
			return wire.JudgeVerdict{}, false
		}
		return granted[0], true
	})
}
