package reviewer

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/dispatch/internal/credentialtext"
	dispatchtext "github.com/cybermonklabs/legion/dispatch/internal/text"
	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
)

// SettleReplyBound bounds the reply of a Settle in tokens, the model's reasoning included.
const SettleReplyBound = 3000

const (
	newQuestionLimit     = 3000
	earlierQuestionLimit = 1600
	earlierOptionsLimit  = 600
	earlierAnswerLimit   = 1500
)

//go:embed prompts/settle.md
var settlePrompt string

// SettleQuestion is a question that an agent is about to ask a person. Place is the key of its
// issue, or "a project document", and each of Options is "label — description", or the label alone
// where the option has no description.
type SettleQuestion struct {
	Asked   time.Time
	Place   string
	Text    credentialtext.Masked
	Options []credentialtext.Masked
}

// SettleEarlier is a question that a person answered. Place is as SettleQuestion's, Options are
// joined by "; ", and Answer is "Chose: … | Wrote: …", without the half that the answer lacks.
type SettleEarlier struct {
	Asked, Answered           time.Time
	Place                     string
	Question, Options, Answer credentialtext.Masked
}

// Settled is what one Settle answered. By holds the indexes of the earlier questions whose answer
// settles the new one, each once and in the reply's order, and none where no answer does. Prompt is
// the version of the prompt, the first 12 hex digits of its SHA-256.
type Settled struct {
	By     []int
	Prompt string
	Call   Call
}

// Settle asks the model which of earlier, whose places in the list it numbers from 1, have an
// answer that settles q. A model call that gives no usable answer is a *ModelError, and the Settled
// then still carries the call.
//
// The request is the one whose error rates were measured, whatever effort m names: one user
// message, one reply in free text, no field for effort or thinking, and no mark for the prompt
// cache. A change of the prompt, the message or these terms makes those rates unknown.
func Settle(ctx context.Context, m Model, q SettleQuestion, earlier []SettleEarlier) (Settled, error) {
	m.Model.Effort = agentloop.EffortUnset
	version := sha256.Sum256([]byte(settlePrompt))
	settled := Settled{Prompt: hex.EncodeToString(version[:6])}
	message := settleMessage(settlePrompt, q, earlier)
	reply, c, err := call(ctx, m, terms{purpose: PurposeSettle, tries: 1, output: SettleReplyBound},
		prepared{input: message, cut: len(message)}, readSettleReply, streaming{})
	settled.Call = c
	if err != nil || !reply.Answered {
		return settled, err
	}
	for _, number := range reply.By {
		if index := number - 1; index >= 0 && index < len(earlier) && !slices.Contains(settled.By, index) {
			settled.By = append(settled.By, index)
		}
	}
	return settled, nil
}

// LeastSettleRunes is the length of the shortest message that Settle sends, for a check that a
// quota serves one.
func LeastSettleRunes() int {
	return utf8.RuneCountInString(settleMessage(settlePrompt, SettleQuestion{}, nil))
}

func settleMessage(prompt string, q SettleQuestion, earlier []SettleEarlier) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nNEW QUESTION (asked %s on %s)\n<<<\n%s\n", prompt, minute(q.Asked), q.Place, cutMasked(q.Text, newQuestionLimit))
	for _, option := range q.Options {
		fmt.Fprintf(&b, "- %s\n", option)
	}
	b.WriteString(">>>\n\nEARLIER QUESTIONS, each with the answer a person gave it:\n")
	for i, e := range earlier {
		fmt.Fprintf(&b, "\n[%d] asked %s on %s, answered %s\nQuestion: %s\nOptions: %s\nAnswer: %s\n",
			i+1, minute(e.Asked), e.Place, minute(e.Answered), cutMasked(e.Question, earlierQuestionLimit),
			cutMasked(e.Options, earlierOptionsLimit), cutMasked(e.Answer, earlierAnswerLimit))
	}
	return b.String()
}

func minute(t time.Time) string { return t.UTC().Format("2006-01-02T15:04Z") }

func cutMasked(masked credentialtext.Masked, limit int) string {
	text := strings.TrimSpace(masked.String())
	if head := dispatchtext.HeadRunes(text, limit); head != text {
		return head + " " + cutMark
	}
	return text
}

type settleReply struct {
	Answered bool  `json:"answered"`
	By       []int `json:"by"`
}

var settleObject = regexp.MustCompile(`\{[^{}]*"answered"[^{}]*\}`)

func readSettleReply(result agentloop.Result) (settleReply, string) {
	var reply settleReply
	objects := settleObject.FindAllString(result.Text, -1)
	if len(objects) == 0 {
		return reply, "the reply holds no object that says whether the question is answered"
	}
	if err := json.Unmarshal([]byte(objects[len(objects)-1]), &reply); err != nil {
		return reply, err.Error()
	}
	return reply, ""
}
