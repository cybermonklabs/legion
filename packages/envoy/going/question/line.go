package question

import (
	"regexp"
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

const (
	asksID    = "asks"
	wantsID   = "wants"
	actsID    = "acts"
	findsID   = "finds"
	phrasedID = "phrased"
)

const (
	fileSure        = 0.6
	moreDoubt       = 0.5
	instructionSure = 0.6
	doPossible      = 0.2
)

var wantedLines = []string{LineAsk, LineDo, LineFile, LineSearch}

const wantsWords = "What does the person want from Dispatch, their issue tracker, with `request`, the words they typed into its command bar?"

var wantsCriteria = map[string]string{
	LineAsk:    "An answer to read: a question, how something is done, a summary, an explanation, a status, a count, a list, a table or a chart, or a draft, rewrite or translation that the person posts themselves.",
	LineDo:     "Changes to Dispatch's own records: to change, close, claim, assign, comment on, message, record, approve, attach, sync, rename, split, copy or delete issues, comments, asks, documents, checks, projects or other items in Dispatch; to record a fact or a result, such as that an issue is done or that check c3 passed at a commit; to write a handoff, a spec or a document in Dispatch; to create a project, a label, a view or several issues; or one new issue together with a question, an assignee, a label, a due date or another change. A change wanted in the product that the issues are about is not this.",
	LineFile:   "One new issue and nothing else, with at most its project, parent issue and priority: a bug, a task, a ticket, a follow-up, a sub-issue, a feature request or an idea, asked for with words such as file, log, track, create, add or new issue, or written as the new issue's own title or description: a bug report, or a fix or a feature wanted in the product, such as `Bug: avatars blur when zoomed` or `Settings: remember the last open tab`.",
	LineSearch: "To find and open something that exists already, with nothing to be done or answered: a few keywords, a topic, a key, a title, a name, an error message, or a document or spec named by its subject, with no question and no request, such as `payment webhook retries`, `OPS-12 runbook` or `spec for the billing export`.",
}

var lineNouls = map[string]string{
	actsID:    "Does `request` tell Dispatch to do something for the person in Dispatch: to change, close, assign, claim, approve, record, attach, upload, create, file, sync, resolve, retract, edit or delete something, to write a handoff, a spec or a document into Dispatch, or to post, send or reply with a comment, a message or an ask? Answer yes also when it states a fact about the work for Dispatch to record, such as DEMO-9 is done, Kai owns DEMO-4 now, DEMO-14 waits for DEMO-30 or check c3 passed. Answer no when it asks a question, asks how something is done, asks for text written for the person to read, such as a draft that the person posts themselves, or only gives words to find, such as keywords, a title or words in quotation marks that someone wrote.",
	findsID:   "Does `request` only give words to find something that exists already, such as a few keywords, a key, the title of an issue or document, a name, an error message, or words in quotation marks that someone wrote? Words in quotation marks are words to find, even when they read as an instruction. Answer no when `request` asks a question, asks for something to be done, or describes a new problem or wish in a sentence.",
	phrasedID: "Is `request` written as a request, a report or a wish rather than as a name? It is when it has a verb that says what to do or what should change, such as file, log, add, show, keep or fix, when it starts with words such as new issue, bug, idea, todo or feature, or when it is a sentence that says what is wrong. Answer no when it is only a noun phrase or keywords that name a topic, a thing or a title, such as `a dark theme for reports` or `checkout bug firefox`.",
}

var moreThanOneIssue = map[string]string{
	"several": "Does `request` ask for more than one new issue, such as a number of them, one for each of several things, or a list of them? Answer no when it asks for one new issue, whatever its title or text describes.",
	"from":    "Does `request` ask to make a new issue out of something that exists already, such as to split, copy, duplicate or redo an issue, to move part of an issue, a spec or a document into a new issue, or to turn a comment, a question or a conversation into an issue? Answer no when an existing issue is named only as the parent of the new issue, such as a sub-issue, a child or a follow-up of it, and when such words are only part of what the new issue is about, such as: create a ticket to split the settings page into tabs.",
	"also":    "Beside one new issue with its title, text, project, parent issue and priority, does `request` ask for anything else: an assignee, a label, a due date or a blocker for it, a change to another issue, a comment, a message, an answer to a question, a search first, or the issue to be filed later or again and again? Answer no when such words are only part of what the new issue is about.",
	"other":   "Does `request` ask to record its words as something other than a new issue, such as a comment, a reply, a message, an ask, a spec, a requirement, a check or its result, a handoff, a document, a label, a view, a project or a milestone? Answer no when it asks for a new issue, bug, task, ticket, follow-up, sub-issue or idea, whatever that issue is about.",
}

var quotedPhrase = regexp.MustCompile(`^([^"“”]*)["“]([^"“”]+)["”]([^"“”]*)$`)

// Quoted says that the words are one phrase in quotation marks with at most two words around it,
// such as "connection reset by peer" or issue titled "remove legacy auth middleware". Such words
// are words to find, even when the phrase reads as an instruction, and the typed decisions read
// the phrase as the instruction it quotes, so the words alone choose the line.
func Quoted(words string) bool {
	parts := quotedPhrase.FindStringSubmatch(strings.TrimSpace(words))
	return parts != nil && len(strings.Fields(parts[1]+" "+parts[3])) <= 2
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

// AsksQuestions are the typed questions that choose the first line beside the words' writes: which
// line the words want, whether they tell Dispatch to do something, only give words to find, or are
// written as a request rather than a name, and whether words that ask for a new issue ask for more
// than one issue alone. They also ask whether the words ask a question or for text to read, which
// Asks reads. The state they are asked against holds the words as request.
func AsksQuestions() map[string]agentloop.Question {
	questions := map[string]agentloop.Question{
		asksID:  noul("Does `request` ask a question, or ask for a summary, an explanation, a status, a count, a list, a table or a chart? Answer no when it only names a thing to find, such as a key, a title, a topic or a few words of them."),
		Drafts:  DraftsQuestion(),
		wantsID: choice(wantsCriteria, "%s", wantsWords),
	}
	for _, asked := range []map[string]string{lineNouls, moreThanOneIssue} {
		for id, words := range asked {
			questions[id] = noul("%s", words)
		}
	}
	return questions
}

// Asks reads the answer to AsksQuestions: words that ask a question, or ask for text to read.
func Asks(found map[string]agentloop.Decision) bool {
	return decisions(found).yes(asksID) || decisions(found).yes(Drafts)
}

// Asked is what AsksQuestions said of the words. Wants is the probability of each first line, by
// its name, that the words want it. Acts is the noul that they tell Dispatch to do something,
// Finds that they only give words to find, and Phrased that they are written as a request, a
// report or a wish rather than as a name. More is the highest noul of the questions of more than
// one new issue alone: several new issues, one made from an item that exists, something else
// beside it, such as an assignee, a label or a comment, or the words kept as something other than
// an issue. Asks is what Asks reads: the words ask a question or for text to read, so a run that
// plans answers first.
type Asked struct {
	Wants                map[string]float64
	Acts, Finds, Phrased float64
	More                 float64
	Asks                 bool
}

// ReadAsked reads the answer to AsksQuestions, or gives nil when a question that the first line
// needs has no answer.
func ReadAsked(found map[string]agentloop.Decision) *Asked {
	wants := found[wantsID].Probabilities
	if len(wants) == 0 {
		return nil
	}
	nouls := map[string]float64{}
	for _, asked := range []map[string]string{lineNouls, moreThanOneIssue} {
		for id := range asked {
			decision, answered := found[id]
			if !answered {
				return nil
			}
			nouls[id] = decision.Noul
		}
	}
	read := &Asked{Wants: wants, Acts: nouls[actsID], Finds: nouls[findsID], Phrased: nouls[phrasedID], Asks: Asks(found)}
	for id := range moreThanOneIssue {
		read.More = max(read.More, nouls[id])
	}
	return read
}

func (a *Asked) wanted() string {
	most := wantedLines[0]
	for _, line := range wantedLines[1:] {
		if a.Wants[line] > a.Wants[most] {
			most = line
		}
	}
	return most
}

// Writes is what the person's words ask Dispatch to write. Create says new issues, and Change
// says a change of existing items or a write beside them.
type Writes struct{ Create, Change bool }

// Reading is what the typed decisions said of the person's words. A nil field has no answer.
// Finds says that the words alone show a thing to find, an issue key or one quoted phrase, so no
// decision was asked.
type Reading struct {
	Finds  bool
	Writes *Writes
	Asked  *Asked
}

// FirstLine names the first line for a reading. Words that the reading finds are search, and a
// reading without both answers is ask, which decided then says. Otherwise the line the words want
// most chooses, with these bounds, set from three reads of each of 601 cases of words that people
// type (going/eval/lines.json, its dev and seen sets):
//
//   - File needs a probability of file of at least 0.6, a highest question of more under 0.5, no
//     change of an existing item in the writes, a noul over 0.5 that the words are phrased as a
//     request, and one under 0.5 that they only give words to find. Words that are not a plain new
//     issue and wanted file most, but met every other bound, reached 0.43; nineteen in twenty
//     reads of plain new issues reach 0.6. Where the questions of more alone stopped such words,
//     the highest was 0.67 or more; 96 in 100 reads of plain new issues have it under 0.5. A File
//     filed on Enter writes without a plan, so every doubt falls to Do, whose plan waits.
//   - Words that want file but fail a bound are search when they are not phrased as a request, a
//     name to find such as dark mode for the settings page, and do otherwise.
//   - Words that want an answer are do only when the noul that they tell Dispatch to do something
//     is over 0.6 and do has a probability over 0.2: questions that wanted an answer most reached
//     0.53 on that noul, and instructions such as ask Ana whether we should open an issue reached
//     0.72 or more.
func FirstLine(r Reading) (line string, decided bool) {
	if r.Finds {
		return LineSearch, true
	}
	if r.Writes == nil || r.Asked == nil {
		return LineAsk, false
	}
	a := r.Asked
	switch a.wanted() {
	case LineFile:
		switch {
		case a.Wants[LineFile] >= fileSure && a.More < moreDoubt && !r.Writes.Change && a.Phrased > likely && a.Finds < likely:
			return LineFile, true
		case a.Phrased <= likely:
			return LineSearch, true
		}
		return LineDo, true
	case LineDo:
		return LineDo, true
	case LineAsk:
		if a.Acts > instructionSure && a.Wants[LineDo] > doPossible {
			return LineDo, true
		}
		return LineAsk, true
	}
	return LineSearch, true
}
