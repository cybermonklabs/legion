package question

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
)

// The first lines of the command bar. Each says what Enter on the person's words does.
const (
	LineSearch = "search"
	LineAsk    = "ask"
	LineDo     = "do"
	LineFile   = "file"
)

// The ids of the first line's typed questions, and the options of WritesID.
const (
	WritesID       = "writes"
	InstructsID    = "instructs"
	AsksID         = "asks"
	WritesNothing  = "none"
	WritesNewIssue = "new_issues"
	WritesOther    = "other"
)

// SureWrite is the least probability of the write that WritesID chooses at which ReadLine takes the
// words to ask for that write, or its confidence where the answer gives no probabilities. Below it
// the reading is too unsure to put a plan on top, and the words read as asking for no write.
const SureWrite = 0.7

// Page is the page of the command bar when the person typed: its path, and the project, the issue
// and the selected block that the bar names with it.
type Page struct {
	Path, Project, Issue, Block string
}

// LineQuestions are the typed questions that read the first line from a person's words, asked
// together against LineState: what the words ask Dispatch to write, whether they tell the assistant
// to do something at all, and whether they ask a question.
func LineQuestions() map[string]agentloop.Question {
	return map[string]agentloop.Question{
		WritesID: choice(map[string]string{
			WritesNothing: "No write. The words name or describe something to find or open: a key, a title or a few words of one (a title can " +
				"read like an instruction or a bug report), a topic, a person, a document's name, or words quoted from an item. Or they " +
				"only ask a question, or ask for an answer that Dispatch's records give: a fact, a status, a summary, an explanation, a " +
				"list, a count, a table, a chart or a trend, also about changes that were made. Or they ask for a write that only an " +
				"agent session makes, such as a phase handoff.",
			WritesNewIssue: "One or more new issues, such as a bug, a task or a follow-up, to file, open, log or track, and no other write.",
			WritesOther: "Any other write in Dispatch, alone or beside new issues: a change of an existing issue (its status, priority, " +
				"assignee, labels, title, due date, parent, blockers or a linked pull request), a claim or its release, a comment, a reply " +
				"or a message, an ask that puts a question to a person, an edit or the resolution of an ask or of a comment thread, a " +
				"suggested or a made edit of a document, an uploaded document, a request or a record of an approval or a review, a check " +
				"result, a new project, a sync of a project's architecture, or work or a message sent to an agent session. A statement of " +
				"a fact that Dispatch would record, such as who now owns an issue or that a check passed, asks for that write.",
		}, "What does `request`, typed by a person in Dispatch's command bar on `page`, ask the assistant to write in Dispatch?"),
		InstructsID: noul("Does `request` tell or ask the assistant to do something: an instruction, a polite request, or a statement " +
			"of a fact for Dispatch to record, such as who owns an issue now or that a check passed? Answer no when it is only a few " +
			"words that name or describe something to find, such as a title, a topic, a name, a bug as its title would say it, or " +
			"words quoted from an item, and when it only asks a question."),
		AsksID: noul("Does `request` ask a question, or ask for a summary, an explanation, a status, a count, a list, a table, a chart " +
			"or a trend? Answer no when it only names a thing to find, such as a key, a title, a topic or a few words of them."),
	}
}

// AsksQuestions is the question of LineQuestions that tells words which ask something Dispatch can
// answer from words which name a thing to find, alone. The state it is asked against holds the words
// as request.
func AsksQuestions() map[string]agentloop.Question {
	return map[string]agentloop.Question{AsksID: LineQuestions()[AsksID]}
}

// Asks reads the answer to AsksQuestions.
func Asks(found map[string]agentloop.Decision) bool { return decisions(found).yes(AsksID) }

// LineState is the state that LineQuestions are asked against: the words as request, and the page
// they were typed on in words.
func LineState(words string, page Page) json.RawMessage {
	state, _ := json.Marshal(map[string]string{"request": words, "page": page.words()})
	return state
}

func (p Page) words() string {
	parts := strings.Split(strings.Trim(p.Path, "/"), "/")
	var said string
	switch {
	case p.Path == "" && p.Issue != "":
		said = "the page of issue " + p.Issue
	case p.Path == "" && p.Project != "":
		said = "the page of project " + p.Project
	case p.Path == "" || p.Path == "/":
		said = "the home page"
	case len(parts) == 1 && parts[0] == "agents":
		said = "the list of agent sessions"
	case len(parts) == 2 && parts[0] == "projects":
		said = "the page of project " + parts[1]
	case len(parts) == 3 && parts[0] == "projects" && parts[2] == "issues":
		said = "the issue list of project " + parts[1]
	case len(parts) == 2 && parts[0] == "issues":
		said = "the page of issue " + parts[1]
	case len(parts) == 4 && parts[0] == "issues" && parts[2] == "artifacts":
		said = "the document " + parts[3] + " of issue " + parts[1]
	default:
		said = "the page " + p.Path
	}
	if p.Block != "" {
		said += ", with its block " + p.Block + " selected"
	}
	return said
}

// ReadLine reads the answers to LineQuestions. The words ask for the write that WritesID chooses
// only when its probability is at least SureWrite and InstructsID answers yes; otherwise they ask
// for no write. The confidence stands in for the probability only when the answer gives no
// probabilities at all. A missing answer to WritesID or InstructsID, or a choice that
// LineQuestions does not offer, leaves Writes unread, as nil, and a missing answer to AsksID leaves
// Asks nil.
func ReadLine(found map[string]agentloop.Decision) Reading {
	var reading Reading
	_, instructed := found[InstructsID]
	if instructed && misanswered(map[string]agentloop.Question{WritesID: LineQuestions()[WritesID]}, found) == "" {
		chosen := found[WritesID]
		likely := chosen.Probabilities[chosen.Choice]
		if len(chosen.Probabilities) == 0 {
			likely = chosen.Confidence
		}
		sure := likely >= SureWrite && decisions(found).yes(InstructsID)
		switch {
		case sure && chosen.Choice == WritesNewIssue:
			reading.Writes = &Writes{Create: true}
		case sure && chosen.Choice == WritesOther:
			reading.Writes = &Writes{Change: true}
		default:
			reading.Writes = &Writes{}
		}
	}
	if _, answered := found[AsksID]; answered {
		asks := decisions(found).yes(AsksID)
		reading.Asks = &asks
	}
	return reading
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
	case r.Asks == nil:
		return LineAsk, false
	case r.Writes.Create && *r.Asks:
		return LineDo, true
	case r.Writes.Create:
		return LineFile, true
	case *r.Asks:
		return LineAsk, true
	}
	return LineSearch, true
}
