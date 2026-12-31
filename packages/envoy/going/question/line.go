package question

import (
	"github.com/sjawhar/envoy/agentloop"
)

// The first lines of the command bar. Each says what Enter on the person's words does.
const (
	LineSearch = "search"
	LineAsk    = "ask"
	LineDo     = "do"
	LineFile   = "file"
)

const asksID = "asks"

// Drafts names the typed question that tells words which ask for text written for the person to
// read, such as a draft, a rewrite, a translation or a summary, from words which ask Dispatch to
// post, send or save it. A yes is text to read: words that ask a question, and no change.
const Drafts = "drafts"

// DraftsQuestion is the question that Drafts names. The state it is asked against holds the words
// as request.
func DraftsQuestion() agentloop.Question {
	return noul("Does `request` ask for text written for the person to read, such as to write, draft, rewrite, translate or summarise something? Answer no when it asks to post, send or save that text in Dispatch, such as a comment, a message or a spec.")
}

// AsksQuestions are the typed questions that tell words which ask something Dispatch can answer
// from words which name a thing to find, such as a key, a title or a few words of it. The state
// they are asked against holds the words as request.
func AsksQuestions() map[string]agentloop.Question {
	return map[string]agentloop.Question{
		asksID: noul("Does `request` ask a question, or ask for a summary, an explanation, a status, a count, a list, a table or a chart? Answer no when it only names a thing to find, such as a key, a title, a topic or a few words of them."),
		Drafts: DraftsQuestion(),
	}
}

// Asks reads the answer to AsksQuestions: words that ask a question, or ask for text to read.
func Asks(found map[string]agentloop.Decision) bool {
	return decisions(found).yes(asksID) || decisions(found).yes(Drafts)
}

// Writes is what the person's words ask Dispatch to write. Create says new issues, and Change
// says a change of existing items or a write beside them.
type Writes struct{ Create, Change bool }

// Reading is what the typed decisions said of the person's words. A nil field has no answer.
type Reading struct {
	Writes *Writes
	Asks   *bool
}

// FirstLine names the first line for a reading. A change is do. New issues alone are file, or do
// when the words also ask a question, so the answer comes before the plan. Words that ask nothing
// and write nothing are search. Every other reading is ask, and so is a reading without the answer
// it needs, which decided then says.
func FirstLine(r Reading) (line string, decided bool) {
	switch {
	case r.Writes == nil:
		return LineAsk, false
	case r.Writes.Change:
		return LineDo, true
	case r.Writes.Create && r.Asks != nil && *r.Asks:
		return LineDo, true
	case r.Writes.Create:
		return LineFile, true
	case r.Asks == nil:
		return LineAsk, false
	case *r.Asks:
		return LineAsk, true
	}
	return LineSearch, true
}
