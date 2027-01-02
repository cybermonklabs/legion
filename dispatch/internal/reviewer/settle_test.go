package reviewer

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/dispatch/internal/credentialtext"
	"github.com/cybermonklabs/legion/dispatch/internal/modelpace"
	"github.com/cybermonklabs/legion/dispatch/internal/modeltest"
	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

//go:embed testdata/settle_replies.json
var settleReplies []byte

const settledBySecond = `{"answered": true, "by": [2], "partly": [], "why": "An invented reason."}`

func newQuestion() SettleQuestion {
	return SettleQuestion{
		Asked: time.Date(2026, 11, 14, 1, 30, 59, 0, time.FixedZone("", 2*60*60)), Place: "DEMO-41",
		Text:    credentialtext.Mask("\n May I push the rebased branch?\nIt has two commits. \n"),
		Options: []credentialtext.Masked{credentialtext.Mask("Yes — push it now"), credentialtext.Mask("No")},
	}
}

func earlierQuestions() []SettleEarlier {
	return []SettleEarlier{
		{
			Asked: time.Date(2026, 10, 22, 9, 5, 0, 0, time.UTC), Answered: time.Date(2026, 10, 22, 11, 0, 30, 0, time.UTC), Place: "DEMO-7",
			Question: credentialtext.Mask(" May I commit and push?"), Options: credentialtext.Mask("Yes, always; No — ask me"),
			Answer: credentialtext.Mask("Chose: Yes, always | Wrote: Push without asking me."),
		},
		{
			Asked: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), Answered: time.Date(2026, 9, 2, 23, 59, 59, 0, time.UTC), Place: "a project document",
			Question: credentialtext.Mask("Which store do we keep?"), Answer: credentialtext.Mask("Wrote: The first one."),
		},
		{
			Asked: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), Answered: time.Date(2026, 8, 1, 0, 1, 0, 0, time.UTC), Place: "DEMO-41",
			Question: credentialtext.Mask("Ship it?"), Options: credentialtext.Mask("Ship"), Answer: credentialtext.Mask("Chose: Ship"),
		},
	}
}

func TestASettleMessageHoldsTheNewQuestionThenTheEarlierOnesInOrder(t *testing.T) {
	want := strings.Join([]string{
		"MARK-PROMPT",
		"",
		"NEW QUESTION (asked 2026-11-13T23:30Z on DEMO-41)",
		"<<<",
		"May I push the rebased branch?",
		"It has two commits.",
		"- Yes — push it now",
		"- No",
		">>>",
		"",
		"EARLIER QUESTIONS, each with the answer a person gave it:",
		"",
		"[1] asked 2026-10-22T09:05Z on DEMO-7, answered 2026-10-22T11:00Z",
		"Question: May I commit and push?",
		"Options: Yes, always; No — ask me",
		"Answer: Chose: Yes, always | Wrote: Push without asking me.",
		"",
		"[2] asked 2026-09-01T00:00Z on a project document, answered 2026-09-02T23:59Z",
		"Question: Which store do we keep?",
		"Options: ",
		"Answer: Wrote: The first one.",
		"",
		"[3] asked 2026-08-01T00:00Z on DEMO-41, answered 2026-08-01T00:01Z",
		"Question: Ship it?",
		"Options: Ship",
		"Answer: Chose: Ship",
		"",
	}, "\n")
	if got := settleMessage("MARK-PROMPT\n", newQuestion(), earlierQuestions()); got != want {
		t.Errorf("the message is\n%s\nwant\n%s", got, want)
	}
}

func TestASettleMessageCutsEachTextAtItsOwnLimit(t *testing.T) {
	long := func(runes int) credentialtext.Masked {
		return credentialtext.Mask(strings.Repeat("é", runes) + "\n")
	}
	message := func(over int) string {
		return settleMessage("", SettleQuestion{Text: long(3000 + over), Options: []credentialtext.Masked{long(3000 + over)}},
			[]SettleEarlier{{Question: long(1600 + over), Options: long(600 + over), Answer: long(1500 + over)}})
	}
	for _, test := range []struct {
		name string
		over int
		mark string
	}{{"at the limits", 0, ""}, {"over them", 1, " […]"}} {
		t.Run(test.name, func(t *testing.T) {
			got := message(test.over)
			for _, line := range []struct {
				before string
				runes  int
				mark   string
			}{
				{"<<<\n", 3000, test.mark},
				{"- ", 3000 + test.over, ""},
				{"Question: ", 1600, test.mark},
				{"Options: ", 600, test.mark},
				{"Answer: ", 1500, test.mark},
			} {
				_, after, _ := strings.Cut(got, "\n"+line.before)
				text, _, _ := strings.Cut(after, "\n")
				if want := strings.Repeat("é", line.runes) + line.mark; text != want {
					t.Errorf("after %q stand %d characters that end in %q, want %d that end in %q", line.before,
						utf8.RuneCountInString(text), text[max(len(text)-8, 0):], utf8.RuneCountInString(want), want[len(want)-8:])
				}
			}
		})
	}
}

func TestSettleSendsOneMessageAndNoOtherSetting(t *testing.T) {
	for _, effort := range []string{"", "off", "high"} {
		t.Run("effort "+effort, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: settledBySecond}})
			m := anthropicModel(stand.URL, "settler")
			m.Model.Effort = effort
			settled, err := Settle(t.Context(), m, newQuestion(), earlierQuestions())
			if err != nil {
				t.Fatal(err)
			}
			requests := stand.Requests()
			if len(requests) != 1 {
				t.Fatalf("the stand-in got %d requests, want 1", len(requests))
			}
			var body map[string]any
			if err := json.Unmarshal(requests[0].Body, &body); err != nil {
				t.Fatal(err)
			}
			message := settleMessage(settlePrompt, newQuestion(), earlierQuestions())
			want := map[string]any{
				"model": "settler", "max_tokens": SettleReplyBound, "stream": true,
				"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": message}}}},
			}
			if asJSON(t, body) != asJSON(t, want) {
				t.Errorf("the request has the fields %v, want one user message of one unmarked text block beside %v:\n%s",
					slices.Sorted(maps.Keys(body)), slices.Sorted(maps.Keys(want)), requests[0].Body)
			}
			if session := gatewaySession(t, requests[0]); session != "" {
				t.Errorf("the request names the session %q, want none", session)
			}
			call := settled.Call
			if call.FirstPiece.IsZero() {
				t.Error("the call holds no moment for the first piece of its reply")
			}
			call.Elapsed, call.FirstPiece = 0, time.Time{}
			if want := (Call{Purpose: PurposeSettle, Deployment: "settler", Attempts: 1, Served: "settler", Usage: agentloop.Usage{
				Input: standInTokens(message), Output: standInTokens(settledBySecond), Metered: true,
			}}); call != want {
				t.Errorf("call = %+v, want %+v", call, want)
			}
			if want := fmt.Sprintf("%x", sha256.Sum256([]byte(settlePrompt)))[:12]; settled.Prompt != want {
				t.Errorf("the prompt's version is %q, want %q", settled.Prompt, want)
			}
		})
	}
}

func TestSettleReadsTheLastObjectOfTheReply(t *testing.T) {
	var cases []struct {
		Case    string
		Earlier int
		Reply   string
		Named   []int
		Fault   agentloop.Fault
	}
	if err := json.Unmarshal(settleReplies, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("testdata/settle_replies.json holds no reply")
	}
	for _, test := range cases {
		t.Run(test.Case, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: test.Reply}})
			settled, err := Settle(t.Context(), anthropicModel(stand.URL, "settler"), newQuestion(), earlierQuestions()[:test.Earlier])
			var named []int
			for _, index := range settled.By {
				named = append(named, index+1)
			}
			if !slices.Equal(named, test.Named) {
				t.Errorf("the reply names the earlier questions %v, want %v", named, test.Named)
			}
			var fault agentloop.Fault
			var failure *ModelError
			if errors.As(err, &failure) {
				fault = failure.Fault
			} else if err != nil {
				t.Fatal(err)
			}
			if fault != test.Fault || settled.Call.Fault != test.Fault {
				t.Errorf("Settle ends on %q and its call on %q, want %q", fault, settled.Call.Fault, test.Fault)
			}
		})
	}
}

func TestSettleAsksForOneReply(t *testing.T) {
	for _, test := range []struct {
		name  string
		reply modeltest.Reply
		fault agentloop.Fault
	}{
		{"an object that is no JSON", modeltest.Reply{Text: `{"answered": yes, "by": [2]}`}, agentloop.FaultMalformed},
		{"numbers written as words", modeltest.Reply{Text: `{"answered": true, "by": ["2"]}`}, agentloop.FaultMalformed},
		{"a stream that broke", modeltest.Reply{Text: settledBySecond, CutBeforeStop: true}, agentloop.FaultProviderError},
	} {
		t.Run(test.name, func(t *testing.T) {
			stand := modeltest.New(t, modeltest.Rule{Reply: test.reply})
			settled, err := Settle(t.Context(), anthropicModel(stand.URL, "settler"), newQuestion(), earlierQuestions())
			var failure *ModelError
			if !errors.As(err, &failure) || failure.Fault != test.fault || failure.Purpose != PurposeSettle {
				t.Errorf("err = %v, want a settle call that ended on %s", err, test.fault)
			}
			if got := len(stand.Requests()); got != 1 || settled.Call.Attempts != 1 {
				t.Errorf("%d requests in %d tries, want one of each", got, settled.Call.Attempts)
			}
			if settled.By != nil || settled.Prompt == "" {
				t.Errorf("settled = %+v, want no earlier question named and the prompt's version", settled)
			}
		})
	}
}

func TestSettleReservesItsPromptAndItsOwnReplyBound(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: settledBySecond}})
	message := settleMessage(settlePrompt, newQuestion(), earlierQuestions())
	charge := modelpace.Charge(utf8.RuneCountInString(message), SettleReplyBound)
	for _, test := range []struct {
		quota  int
		served bool
	}{{charge, true}, {charge - 1, false}} {
		_, err := Settle(t.Context(), pacedOn(anthropicModel(stand.URL, "rewriter"), clocktest.New(time.Now()), test.quota), newQuestion(), earlierQuestions())
		if served := err == nil; served != test.served {
			t.Errorf("under a quota of %d tokens, where the call's charge is %d, err = %v", test.quota, charge, err)
		}
	}
}
