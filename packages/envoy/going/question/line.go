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

// certainlyNot is the noul under which a question of more counts as a no. A new issue that is alone
// is filed on Enter with no plan, so a doubt gives the plan, which waits for the person.
const certainlyNot = 0.4

var moreThanOneIssue = map[string]string{
	"several": "Does `request` ask for more than one new issue, such as a number of them, one for each of several things, or a list of them? Answer no when it asks for one new issue, whatever its title or text describes.",
	"from":    "Does `request` ask to split, break up, copy, duplicate, redo or replace an issue that exists already, or to make a new issue out of a part of an issue, spec, document, comment, question or conversation that exists already? Answer no when it only says under which issue the new one goes, such as a sub-issue, a child or a follow-up of it, and when such words stand only in the title or text of the new issue, such as in: file a bug, rows are duplicated.",
	"also":    "Beside creating one new issue, does `request` ask for anything else to be done, such as to change, close, link, block or move another issue, to post a comment or a message, to tell or start someone, to look something up first, or to create it later, on a schedule or again and again? The new issue's own title, text, project, parent, priority, label and assignee are not something else. Answer no when such words stand only in what the new issue is about.",
	"other":   "Does `request` ask to put its text into something else than a new issue, such as a comment, a document, a spec, a requirement, a check, an ask, a label, a view, a project or a milestone? Answer no when it asks for a new issue, bug, task, ticket, to-do, follow-up or idea, whatever that issue is about.",
}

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
// from words which name a thing to find, such as a key, a title or a few words of it, and words
// which ask for one new issue alone from words which ask for more. The state they are asked against
// holds the words as request.
func AsksQuestions() map[string]agentloop.Question {
	questions := map[string]agentloop.Question{
		asksID: noul("Does `request` ask a question, or ask for a summary, an explanation, a status, a count, a list, a table or a chart? Answer no when it only names a thing to find, such as a key, a title, a topic or a few words of them."),
		Drafts: DraftsQuestion(),
	}
	for id, words := range moreThanOneIssue {
		questions[id] = noul("%s", words)
	}
	return questions
}

// Asks reads the answer to AsksQuestions: words that ask a question, or ask for text to read.
func Asks(found map[string]agentloop.Decision) bool {
	return decisions(found).yes(asksID) || decisions(found).yes(Drafts)
}

// Alone reads the answer to AsksQuestions: words that ask for a new issue ask for one, made from
// nothing that exists already, and for nothing else. A question without an answer is a no.
func Alone(found map[string]agentloop.Decision) bool {
	for id := range moreThanOneIssue {
		if decision, answered := found[id]; !answered || decision.Noul >= certainlyNot {
			return false
		}
	}
	return true
}

// Writes is what the person's words ask Dispatch to write. Create says new issues, and Change
// says a change of existing items or a write beside them.
type Writes struct{ Create, Change bool }

// Reading is what the typed decisions said of the person's words. A nil field has no answer.
// Alone says that a new issue which the words ask for is all that they ask for.
type Reading struct {
	Writes *Writes
	Asks   *bool
	Alone  *bool
}

// FirstLine names the first line for a reading. A change is do. One new issue alone is file. New
// issues are do when the words also ask a question, so the answer comes before the plan, when they
// ask for more than that issue, and when either is not read. Words that ask nothing
// and write nothing are search. Every other reading is ask, and so is a reading without the answer
// it needs, which decided then says.
func FirstLine(r Reading) (line string, decided bool) {
	switch {
	case r.Writes == nil:
		return LineAsk, false
	case r.Writes.Change:
		return LineDo, true
	case r.Writes.Create && r.Asks != nil && !*r.Asks && r.Alone != nil && *r.Alone:
		return LineFile, true
	case r.Writes.Create:
		return LineDo, true
	case r.Asks == nil:
		return LineAsk, false
	case *r.Asks:
		return LineAsk, true
	}
	return LineSearch, true
}
