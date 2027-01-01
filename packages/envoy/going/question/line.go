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
	writtenID = "written"
)

const (
	writtenAsks   = "asks"
	writtenTitle  = "title"
	writtenReport = "report"
	writtenFact   = "fact"
	writtenName   = "name"
)

const (
	fileSure        = 0.5
	fileWritten     = 0.4
	moreDoubt       = 0.5
	instructionSure = 0.6
	doPossible      = 0.2
	fileBelow       = 0.15
)

var wantedLines = []string{LineAsk, LineDo, LineFile, LineSearch}

const wantsWords = "What does the person want from Dispatch, their issue tracker, with `request`, the words they typed into its command bar?"

var wantsCriteria = map[string]string{
	LineAsk:    "An answer to read: a question, how something is done, a summary, an explanation, a status, a count, a list, a table or a chart, or a draft, rewrite or translation that the person posts themselves. So is help for the person to answer an ask in Dispatch themselves: how to answer one, what they could answer, or a draft of their answer for them to post. Not the person's own answer to an ask in Dispatch, which is a change to Dispatch's records.",
	LineDo:     "Changes to Dispatch's own records: to change, close, claim, assign, comment on, message, record, approve, attach, sync, rename, split, copy or delete issues, comments, asks, documents, checks, projects or other items in Dispatch; to record a fact or a result, such as that an issue is done or that check c3 passed at a commit; to write a handoff, a spec or a document in Dispatch; to answer or reply to an ask in Dispatch, or tell the one who asked it something, with the person's own answer or with an answer that Dispatch writes from its records, also when the words only say what that answer should hold, such as a list or a breakdown; to suggest or propose an edit to a spec, a guide or another document in Dispatch, such as a new value in place of an old one; to create a project, a label, a view or several issues; or one new issue together with a question, an assignee, a label, a due date or another change. A change wanted in the product that the issues are about is not this.",
	LineFile:   "One new issue and nothing else, with at most its project, parent issue and priority: a bug, a task, a ticket, a follow-up, a sub-issue, a feature request or an idea, asked for with words such as file, log, track, create, add or new issue, or written as the new issue's own title or description: a bug report, or a fix or a feature wanted in the product, such as `Bug: avatars blur when zoomed` or `Settings: remember the last open tab`. A suggested edit of a document in Dispatch is not this, even when the document is about the product.",
	LineSearch: "To find and open something that exists already, with nothing to be done or answered: a few keywords, a topic, a key, a title, a name, an error message, or a document or spec named by its subject, with no question and no request, such as `payment webhook retries`, `OPS-12 runbook` or `spec for the billing export`.",
}

var lineNouls = map[string]string{
	actsID:  "Does `request` tell Dispatch to do something for the person in Dispatch: to change, close, assign, claim, approve, record, attach, upload, create, file, sync, resolve, retract, edit or delete something, to write a handoff, a spec or a document into Dispatch, or to post, send or reply with a comment, a message or an ask? Answer yes also when it states a fact about the work for Dispatch to record, such as DEMO-9 is done, Kai owns DEMO-4 now, DEMO-14 waits for DEMO-30 or check c3 passed. Answer no when it asks a question, asks how something is done, asks for text written for the person to read, such as a draft that the person posts themselves, or only gives words to find, such as keywords, a title or words in quotation marks that someone wrote.",
	findsID: "Does `request` only give words to find something that exists already, such as a few keywords, a key, the title of an issue or document, a name, an error message, or words in quotation marks that someone wrote? Words in quotation marks are words to find, even when they read as an instruction. Answer no when `request` asks a question, asks for something to be done, or describes a new problem or wish in a sentence.",
}

const writtenWords = "How is `request`, the words a person typed into the command bar of Dispatch, their issue tracker, written?"

var writtenCriteria = map[string]string{
	writtenAsks:   "As words to Dispatch: a question, or a request that tells Dispatch what to do with its records now, such as to file, log, track, open, create, close, assign, move, split, find or comment on an issue, often with `can you`, `please`, `new issue:`, `file:` or `leave a note`.",
	writtenTitle:  "As the title of an issue rather than words to Dispatch: it starts with an area of the product or a kind of issue, then a colon or a dash, such as `Inbox:`, `Search:`, `Reports -`, `Bug:` or `Todo:`, followed by what the product should do or what is wrong; or it names a change wanted in the product, such as `let people mute a thread`. After such a prefix, a verb such as show, export, filter, match, find or keep says what the product should do, not what Dispatch should do now: `Search: rank exact titles first` and `Inbox: sort the threads by the last reply` are titles.",
	writtenReport: "As a report of a fault or a symptom in plain words, with nothing before a colon or a dash and no word that asks for anything, such as `uploads stall at 99 percent` or `the sidebar covers the page on tablets`.",
	writtenFact:   "As a fact about an existing issue or about the work, for the tracker to record, such as `this is waiting on legal`, `the import is done` or `Ana owns the export now`.",
	writtenName:   "As a name of something to find, with no verb: a few keywords, a topic, a key, a person or an error message, such as `retry backoff spec` or `a dark theme for reports`.",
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
// line the words want, whether they tell Dispatch to do something or only give words to find, how
// they are written: as words to Dispatch, a title, a report, a fact or a name, and whether words
// that ask for a new issue ask for more than one issue alone. They also ask whether the words ask
// a question or for text to read, which Asks reads. The state they are asked against holds the
// words as request.
func AsksQuestions() map[string]agentloop.Question {
	questions := map[string]agentloop.Question{
		asksID:    noul("Does `request` ask a question, or ask for a summary, an explanation, a status, a count, a list, a table or a chart? Answer no when it only names a thing to find, such as a key, a title, a topic or a few words of them."),
		Drafts:    DraftsQuestion(),
		wantsID:   choice(wantsCriteria, "%s", wantsWords),
		writtenID: choice(writtenCriteria, "%s", writtenWords),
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
// its name, that the words want it, and Written the probability of each way they are written. Acts
// is the noul that they tell Dispatch to do something, and Finds that they only give words to
// find. More is the highest noul of the questions of more than one new issue alone: several new
// issues, one made from an item that exists, something else beside it, such as an assignee, a
// label or a comment, or the words kept as something other than an issue. Many is the higher of
// the first two. Asks is what Asks reads: the words ask a question or for text to read, so a run
// that plans answers first. Question leaves out the text to read: words that correct a plan, such
// as make the comment shorter, read as a request for text, and the text is the plan's own.
type Asked struct {
	Wants, Written map[string]float64
	Acts, Finds    float64
	More, Many     float64
	Asks           bool
	Question       bool
}

// ReadAsked reads the answer to AsksQuestions, or gives nil when a question that the first line
// needs has no answer.
func ReadAsked(found map[string]agentloop.Decision) *Asked {
	wants, written := found[wantsID].Probabilities, found[writtenID].Probabilities
	if len(wants) == 0 || len(written) == 0 {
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
	read := &Asked{Wants: wants, Written: written, Acts: nouls[actsID], Finds: nouls[findsID], Many: max(nouls["several"], nouls["from"]), Asks: Asks(found),
		Question: decisions(found).yes(asksID)}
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
// reading without both answers is ask, which decided then says. The bounds below were set from
// three reads of each of 681 cases of words that people type (going/eval/lines.json, its dev and
// seen sets). A File filed on Enter writes without a plan, so every doubt falls to another line.
//
//   - Words written as a title are file, whichever line they want, when the writes change no
//     existing item and the nouls that they only give words to find and that they ask for several
//     issues or one made from an item are under 0.5. Words that were no new issue but met the
//     other bounds read 0.17 or less as a title; 50 in 63 reads of bare titles read over 0.5.
//   - Otherwise words that want file most are file under the same bounds, with every question of
//     more under 0.5, a probability of file of at least 0.5, and over 0.4 that they are written as
//     words to Dispatch or a title. Words that met the other bounds but were no new issue read
//     0.29 or less as words to Dispatch or a title, however likely file was; new issues such as
//     new task: write a comment policy read file at 0.52 to 0.55. Such words are search when they
//     are written as a report or a name, or only give words to find, and change no existing item,
//     and do otherwise: a bare report of a fault, such as export times out, read 0.96 or more as a
//     report or a name.
//   - Words that want do most are search when they are written as a name and the writes hold no
//     new issue and no change: such words that are changes read 0.06 or less as a name.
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
	fresh := !r.Writes.Change && a.Finds < likely
	if fresh && a.Many < moreDoubt && a.Written[writtenTitle] > likely {
		return LineFile, true
	}
	found := a.Finds >= likely || a.Written[writtenReport]+a.Written[writtenName] > likely
	switch a.wanted() {
	case LineFile:
		switch {
		case fresh && a.More < moreDoubt && a.Wants[LineFile] >= fileSure && a.Written[writtenAsks]+a.Written[writtenTitle] > fileWritten:
			return LineFile, true
		case found && !r.Writes.Change:
			return LineSearch, true
		}
		return LineDo, true
	case LineDo:
		if !r.Writes.Change && !r.Writes.Create && a.Written[writtenName] > likely {
			return LineSearch, true
		}
		return LineDo, true
	case LineAsk:
		if a.Acts > instructionSure && a.Wants[LineDo] > doPossible {
			return LineDo, true
		}
		return LineAsk, true
	}
	return LineSearch, true
}

// FileSecond says that File is the line below the first line: the words could be a new issue's
// title or a report of a fault, over 0.15 together, or want file most, but FirstLine does not file
// them, and they change no existing item and do not only give words to find. Eleven of twelve
// reads of bare titles that FirstLine did not file read over 0.15 together.
func FileSecond(r Reading) bool {
	if line, _ := FirstLine(r); line == LineFile || r.Finds || r.Writes == nil || r.Asked == nil || r.Writes.Change {
		return false
	}
	a := r.Asked
	return a.Finds < likely && (a.Written[writtenTitle]+a.Written[writtenReport] > fileBelow || a.wanted() == LineFile)
}
