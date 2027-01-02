package judge

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
)

func finalCheckRow() verdictRow {
	return verdictRow{checks: []check{{Check: checkPolicy, Detail: "the policy denies " + testSecret + " to this session now", Final: true}}}
}

func TestARefusalWhoseAnswerWasLostWritesNoSecondRow(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.denyErr, machine.denyCommits = fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain), true
	New(t.Context(), testOptions(t, dispatch, model, machine)).write(t.Context(), pending(), finalCheckRow())
	denied, _ := machine.refused()
	_, logged := machine.rows()
	if len(denied) != 1 || denied[0]["verdict"] != requests.JudgedRefused || len(logged) != 0 {
		t.Fatalf("the refusal wrote %v and LogJudged wrote %v; want the refusal's own row alone, refused, and no second row", denied, logged)
	}
}

func TestARefusalWhoseCommitFailedLeavesTheRequestToItsPerson(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.denyErr = fmt.Errorf("%w: conn closed", requests.ErrCommitUncertain)
	New(t.Context(), testOptions(t, dispatch, model, machine)).write(t.Context(), pending(), finalCheckRow())
	denied, _ := machine.refused()
	_, logged := machine.rows()
	if len(denied) != 1 || denied[0]["verdict"] != nil || len(logged) != 1 {
		t.Fatalf("the refusal wrote %v and LogJudged wrote %v; want a refusal that wrote nothing and the run's one row", denied, logged)
	}
	row := logged[0]
	if notApplied, _ := row["not_applied"].(string); row["verdict"] != requests.JudgedHandedOver || row["applied"] != false || !strings.Contains(notApplied, "conn closed") {
		t.Errorf("the run's row reads verdict %v, applied %v, not_applied %q; want handed to the person, applied false and the refusal's own error", row["verdict"], row["applied"], row["not_applied"])
	}
}

// TestTheJudgeLogsNoPieceOfACredentialAnErrorQuotes: an error the judge meets while it applies its
// grant, writes its refusal or writes its row may quote a credential, here the Stripe key on the
// line after the store's words, split in its prefix by U+200B. The judge writes each such error in
// its log lines, through the production handler (logging.NewCloudHandler), as the text its row
// holds (requests.SanitizeRedacted): a grant the machine refused (ErrTerminal); a grant whose
// COMMIT landed while its answer was lost (ErrCommitUncertain, then JudgedAlreadyApplied); a grant
// whose COMMIT failed and whose own row could not be read (JudgedAppliedUnknown); a refusal whose
// COMMIT landed while its answer was lost; a refusal refused for a reason the judge does not know;
// and a row that could not be written after a grant that did not land. Each error picks the log
// line its kind picks, so the judge still reads the error itself (errors.Is, errors.As). No row,
// refusal or log line holds 8 bytes of the key. The controls: a grant the machine refused in
// readable words, and a refusal of two names beside a call that failed on an answer of readable
// words, keep their words. (The key is a fixture.)
func TestTheJudgeLogsNoPieceOfACredentialAnErrorQuotes(t *testing.T) {
	stripe := credentialstest.SecretOf("a Stripe live key")
	quoting := "the store answered\n" + stripe[:3] + "\u200b" + stripe[3:]
	pieceOf := func(text string) string {
		for i := 0; i+8 <= len(stripe); i++ {
			if strings.Contains(text, stripe[i:i+8]) {
				return stripe[i : i+8]
			}
		}
		return ""
	}
	type ran struct {
		machine *fakeRequests
		lines   []map[string]any
		written string
	}
	runOn := func(t *testing.T, model *modelStandIn, request requests.PendingRequest, set func(*fakeRequests)) ran {
		t.Helper()
		logs := &logtest.Buffer{}
		logtest.SetDefault(t, logging.NewCloudHandler(logs))
		dispatch, machine := newDispatch(t, "doing", testSpec), newRequests()
		set(machine)
		New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), request)
		written := logs.String()
		return ran{machine, logtest.JSONLines(t, written), written}
	}
	run := func(t *testing.T, verdict string, set func(*fakeRequests)) ran {
		t.Helper()
		return runOn(t, newModel(t, verdictReply(verdict, "the reason names the run")), pending(), set)
	}
	lineOf := func(t *testing.T, r ran, message string) map[string]any {
		t.Helper()
		line, ok := logtest.LineWhere(r.lines, func(l map[string]any) bool {
			said, _ := l["message"].(string)
			return strings.HasPrefix(said, message)
		})
		if !ok {
			t.Fatalf("the judge logged no line that starts %q, the line its error's kind picks: %s", message, r.written)
		}
		return line
	}
	hidden := func(t *testing.T, what string, value any) string {
		t.Helper()
		text, _ := value.(string)
		if piece := pieceOf(text); piece != "" {
			t.Errorf("%s holds %q of the key: %q", what, piece, text)
		} else if !strings.Contains(text, "[redacted]") {
			t.Errorf("%s holds no [redacted] in the key's place: %q", what, text)
		}
		return text
	}
	theLoggedRow := func(t *testing.T, r ran) map[string]any {
		t.Helper()
		_, logged := r.machine.rows()
		if len(logged) != 1 {
			t.Fatalf("LogJudged wrote %d rows; want the run's one row", len(logged))
		}
		return logged[0]
	}
	// noPiece reads every log line, every row the judge handed to be written and every refusal.
	noPiece := func(t *testing.T, r ran) {
		t.Helper()
		if piece := pieceOf(r.written); piece != "" {
			t.Errorf("the judge's log lines hold %q of the key: %s", piece, r.written)
		}
		applied, logged := r.machine.rows()
		denied, refusals := r.machine.refused()
		for _, row := range slices.Concat(applied, logged, denied) {
			data, err := json.Marshal(row)
			if err != nil {
				t.Fatalf("encode a row the judge wrote: %v", err)
			}
			if piece := pieceOf(string(data)); piece != "" {
				t.Errorf("a row the judge wrote holds %q of the key: %s", piece, data)
			}
			if read := requests.RedactedGrantLogEvent(store.GrantLogEvent{Raw: data}); read.Redacted {
				t.Errorf("the grant log hides text in a row the judge wrote: %s, answered as %s", data, read.Raw)
			}
		}
		for _, refusal := range refusals {
			if piece := pieceOf(refusal); piece != "" {
				t.Errorf("a refusal the judge wrote holds %q of the key: %s", piece, refusal)
			}
		}
	}
	same := func(t *testing.T, logged, stored string) {
		t.Helper()
		if logged != stored {
			t.Errorf("the log line holds %q and the row %q; want the one text the judge writes for the error", logged, stored)
		}
	}
	const (
		grantRefused  = "broker judge: the request was decided, expired, handed over or moved out of the judge's policy before the judge's grant landed"
		grantLost     = "broker judge: the judge's approval committed, and only its answer was lost"
		grantUnknown  = "broker judge: whether the judge's approval applied could not be read"
		refusalLost   = "broker judge: the judge's refusal committed, and only its answer was lost"
		refusalDenied = "broker judge: the judge's refusal was refused"
		rowNotWritten = "broker judge: the verdict could not be written"
	)

	t.Run("a grant the machine refused, with an error that quotes the key", func(t *testing.T) {
		r := run(t, Grant, func(m *fakeRequests) { m.applyErr = fmt.Errorf("%w: %s", requests.ErrTerminal, quoting) })
		noPiece(t, r)
		same(t, hidden(t, "the log line's err", lineOf(t, r, grantRefused)["err"]), hidden(t, "the row's not_applied", theLoggedRow(t, r)["not_applied"]))
	})
	t.Run("a grant whose COMMIT landed and whose answer was lost, with an error that quotes the key", func(t *testing.T) {
		r := run(t, Grant, func(m *fakeRequests) {
			m.applyErr, m.wrote = fmt.Errorf("%w: %s", requests.ErrCommitUncertain, quoting), requests.JudgedAlreadyApplied
		})
		noPiece(t, r)
		hidden(t, "the log line's err", lineOf(t, r, grantLost)["err"])
	})
	t.Run("a grant whose COMMIT failed and whose own row could not be read, with an error that quotes the key", func(t *testing.T) {
		r := run(t, Grant, func(m *fakeRequests) {
			m.applyErr, m.wrote = fmt.Errorf("%w: %s", requests.ErrCommitUncertain, quoting), requests.JudgedAppliedUnknown
		})
		noPiece(t, r)
		row := theLoggedRow(t, r)
		if row["applied"] != requests.AppliedUnknown {
			t.Errorf("the row reads applied %v; want %q, which the judge reads off the error's kind", row["applied"], requests.AppliedUnknown)
		}
		same(t, hidden(t, "the log line's err", lineOf(t, r, grantUnknown)["err"]), hidden(t, "the row's not_applied", row["not_applied"]))
	})
	t.Run("a refusal whose COMMIT landed and whose answer was lost, with an error that quotes the key", func(t *testing.T) {
		r := run(t, Deny, func(m *fakeRequests) {
			m.denyErr, m.denyCommits = fmt.Errorf("%w: %s", requests.ErrCommitUncertain, quoting), true
		})
		noPiece(t, r)
		hidden(t, "the log line's err", lineOf(t, r, refusalLost)["err"])
	})
	t.Run("a refusal refused for a reason the judge does not know, with an error that quotes the key", func(t *testing.T) {
		r := run(t, Deny, func(m *fakeRequests) { m.denyErr = errors.New(quoting) })
		noPiece(t, r)
		same(t, hidden(t, "the log line's err", lineOf(t, r, refusalDenied)["err"]), hidden(t, "the row's not_applied", theLoggedRow(t, r)["not_applied"]))
	})
	t.Run("a row that could not be written after a grant that did not land, each error quoting the key", func(t *testing.T) {
		r := run(t, Grant, func(m *fakeRequests) {
			m.applyErr, m.logErr = fmt.Errorf("%w: %s", requests.ErrTerminal, quoting), errors.New("the audit row could not be written: "+quoting)
		})
		noPiece(t, r)
		line := lineOf(t, r, rowNotWritten)
		hidden(t, "the log line's err", line["err"])
		same(t, hidden(t, "the log line's not_applied", line["not_applied"]), hidden(t, "the row's not_applied", theLoggedRow(t, r)["not_applied"]))
	})
	t.Run("control: a grant the machine refused in readable words", func(t *testing.T) {
		refusal := fmt.Errorf("%w: the person denied the request first", requests.ErrTerminal)
		r := run(t, Grant, func(m *fakeRequests) { m.applyErr = refusal })
		if logged, stored := lineOf(t, r, grantRefused)["err"], theLoggedRow(t, r)["not_applied"]; logged != refusal.Error() || stored != refusal.Error() {
			t.Errorf("the log line's err is %q and the row's not_applied %q; want both %q, as the machine gave it", logged, stored, refusal.Error())
		}
	})
	t.Run("control: a refusal of two names beside a call that failed on an answer of readable words", func(t *testing.T) {
		const answer, reason = "I think this is fine, mostly.", "the reason names no release job"
		model := newModel(t, verdictReply(Grant, "yes"))
		model.replies = map[string]string{testSecret: answer, shortJudgeSecret: verdictReply(Deny, reason)}
		request := pending()
		request.Secrets, request.Decided, request.LifetimeSeconds = []string{testSecret, shortJudgeSecret}, []string{testSecret, shortJudgeSecret}, new(300)
		r := runOn(t, model, request, func(*fakeRequests) {})
		row, refusal := theOneRefusal(t, r.machine)
		if !strings.Contains(refusal, shortJudgeSecret) || !strings.Contains(refusal, reason) || strings.Contains(refusal, "[redacted]") {
			t.Errorf("the refusal is %q; want %s and its reason as the model gave it", refusal, shortJudgeSecret)
		}
		if said, _ := row["reason"].(string); !strings.Contains(said, reason) || strings.Contains(said, "[redacted]") {
			t.Errorf("the row's reason is %q; want the reason as the model gave it", said)
		}
		listed, _ := row["calls"].([]map[string]any)
		i := slices.IndexFunc(listed, func(c map[string]any) bool { return c["key"] == testSecret })
		if i < 0 {
			t.Fatalf("the row lists calls %v; want one for %s", row["calls"], testSecret)
		}
		failed := listed[i]
		if text, _ := failed["error"].(string); failed["verdict"] != callFailed || failed["raw_answer"] != answer || !strings.Contains(text, answer) || strings.Contains(text, "[redacted]") {
			t.Errorf("the call for %s reads %v; want it failed, with the answer as the model gave it in its raw answer and in its error", testSecret, failed)
		}
		if said, _ := lineOf(t, r, "broker judge: wrote a verdict")["reason"].(string); !strings.Contains(said, reason) || strings.Contains(said, "[redacted]") {
			t.Errorf("the log line's reason is %q; want the reason as the model gave it", said)
		}
	})
}
