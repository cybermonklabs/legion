package question

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

const (
	likely = 0.5
	sure   = 0.6
)

type decisions map[string]agentloop.Decision

func (d decisions) yes(id string) bool { return d[id].Noul > likely }

func (d decisions) pick(id string) string { return d[id].Choice }

func noul(format string, args ...any) agentloop.Question {
	return agentloop.Question{Type: "noul", Instructions: fmt.Sprintf(format, args...)}
}

func choice(options map[string]string, format string, args ...any) agentloop.Question {
	criteria, _ := json.Marshal(options)
	return agentloop.Question{Type: "choice", Instructions: fmt.Sprintf(format, args...), Criteria: criteria}
}

// The aspects of a question that choose its reads. Each is a yes or no about the person's words.
const (
	aspectThis       = "this"
	aspectChildren   = "children"
	aspectDiscussion = "discussion"
	aspectDocument   = "document"
	aspectAsks       = "asks"
	aspectWork       = "work"
	aspectHistory    = "history"
	aspectBlockers   = "blockers"
	aspectListing    = "listing"
	aspectAskListing = "ask_listing"
	aspectAsksNamed  = "asks_named"
	aspectChart      = "chart"
	aspectTable      = "table"
	aspectCount      = "count"
	pickSubject      = "subject"
	pickScope        = "scope"
	aspectGeneral    = "general"
	aspectRecords    = "records"
	aspectWeb        = "web"
)

const (
	sentenceAsk     = "general:"
	sentencesJudged = 32
)

type sentenceState struct {
	Request   string   `json:"request"`
	Earlier   []Turn   `json:"earlier,omitempty"`
	Sentences []string `json:"sentences"`
}

const pickOther = "other"

var askWord = regexp.MustCompile(`(?i)\basks?\b`)

var aspects = map[string]string{
	aspectChildren:   "Does `request` ask about the sub-issues or children of an issue, such as what is left of an epic, how its parts are going, or which of them are done?",
	aspectDiscussion: "Does `request` ask what people or agents said, wrote, suggested or decided in comments, messages or a thread, or for a summary of an issue?",
	aspectDocument:   "Does `request` ask what a spec, document, runbook, guide, handbook, checklist, postmortem, log or file says, or where one is?",
	aspectAsks:       "Does `request` ask about a Dispatch ask, a question that someone put to a person and that waits for their answer, or about what someone answered to one? That `request` is itself a question does not make it about an ask.",
	aspectWork:       "Does `request` ask about agent sessions or how work is going: which agent works on something or holds its claim, whether an agent is live, busy or stuck, what an agent is doing, or how far along some work is? An issue's assignee is a person, not an agent: a list or count of issues by assignee is not this.",
	aspectHistory:    "Does `request` ask what happened to something over time, such as when it was closed, opened or changed, or what came out of it?",
	aspectBlockers:   "Does `request` ask what blocks an issue, what an issue blocks, or why it cannot start?",
	aspectListing:    "Does `request` ask for several issues that it describes by project, status, label, priority, assignee, claim, parent or time rather than by key, such as a list, a count, a table or a chart of them? Answer no when it asks for asks, the questions that wait for a person to answer them, and not for issues.",
	aspectAskListing: "Is `request` about Dispatch asks, the questions that wait for a person to answer them, across a whole project or all of Dispatch, such as a list, a count or a chart of the open asks, rather than about issues or the asks of one issue? The verb ask in the request, as in \"I ask\", does not make it about asks.",
	aspectChart:      "Does `request` ask for a chart, a graph or a plot?",
	aspectTable:      "Does `request` ask for a table, or for a breakdown of how many there are of each kind?",
	aspectCount:      "Does `request` ask how many of something there are?",
}

// knowledgeAspects are the aspects that say, before Dispatch reads anything, whether a question asks what
// general knowledge answers, what Dispatch or GitHub holds, or both.
var knowledgeAspects = map[string]string{
	aspectGeneral: "Does `request`, read with the `earlier` turns of its conversation that it follows on from, ask in whole or in part for what general knowledge answers and no record of Dispatch or GitHub holds, such as what a term or an idea means, how something works or a fact about the world, " +
		"or for text written for the person to read, such as a draft, a rewrite or a translation? Answer no when it asks only what Dispatch or GitHub holds or how the person's work goes.",
	aspectRecords: "Does `request`, read with the `earlier` turns of its conversation that it follows on from, ask in whole or in part about what Dispatch or GitHub holds or how the person's work goes, such as an issue, a project, a document, a comment, an ask, an agent, a person's work or a pull request, " +
		"or can it be read as such a question: as words such as this, here or it can on the page of `this_issue`, or as a question about a particular person, team, place, product or thing that is not widely known and that the person's own records could hold, such as who runs one or what became of it? " +
		"Answer yes as well when it asks for text about a particular piece of work, product or team, such as a release note, a status update or a summary of one, since that text needs what the records hold of it. " +
		"Answer no when it asks only what general knowledge answers, such as what a term or an idea means, how something works or a fact about something widely known, or for text to read that needs nothing of Dispatch, such as a translation of words it gives.",
	aspectWeb: "Does `request`, read with the `earlier` turns of its conversation that it follows on from, ask to search or look something up on the web, or ask for a fact outside Dispatch and GitHub that changes over time, " +
		"such as the newest version or release of a product, a price, a rate, a score, the weather or the news? " +
		"Answer no when knowledge that does not change answers it, such as what a term means or how something works, and when it asks only what Dispatch or GitHub holds.",
}

type firstLook struct {
	this, children, discussion, document, asks, work, history, blockers bool
	listing, askListing, chart, table, count, general, records, web     bool
	subject, scope, search                                              string
	listingNoul, askListingNoul                                         float64
	readGroup                                                           agentloop.Decision
}

func (l firstLook) listsAsks() bool {
	return l.askListing && (!l.listing || l.askListingNoul > l.listingNoul)
}

// generalOnly says that general knowledge alone answers the question, so Dispatch reads nothing.
func (l firstLook) generalOnly() bool { return l.general && !l.records }

// LookAtWords asks the decision model the questions that an answer asks first, of a question's words
// alone: whether general knowledge answers it, and whether Dispatch's or GitHub's records do. Issue
// and project are those of the page the words were typed on, if any.
func LookAtWords(ctx context.Context, decide func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error),
	words, issue, project string) (going.Look, error) {
	questions := make(map[string]agentloop.Question, len(knowledgeAspects))
	for id, aspect := range knowledgeAspects {
		questions[id] = noul("%s", aspect)
	}
	state, err := json.Marshal(judgeState{Request: words, ThisIssue: issue, ThisProject: project})
	if err != nil {
		return going.Look{}, err
	}
	found, err := decide(ctx, state, questions)
	if err != nil {
		return going.Look{}, err
	}
	if missed := misanswered(questions, found); missed != "" {
		return going.Look{}, fmt.Errorf("question: the decision model answered no %s", missed)
	}
	return going.Look{General: decisions(found).yes(aspectGeneral), Records: decisions(found).yes(aspectRecords)}, nil
}

// lookAtSubject starts the answer's first typed decision, which reads the words alone and so runs
// beside the first reads: whether the question asks what general knowledge answers, what Dispatch
// or GitHub holds, or both, and in the same decision the questions of the request's Settle. The
// function it returns waits for it and gives what Settle read. A run with no call to spare for it
// reads the question as one about Dispatch, and Settle reads no answers. An answer without Settle
// whose request holds answers to each of the decision's questions takes them and makes no call.
func (a *answer) lookAtSubject(ctx context.Context) func() (Settled, error) {
	questions := make(map[string]agentloop.Question, len(knowledgeAspects))
	for id, words := range knowledgeAspects {
		questions[id] = noul("%s", words)
	}
	settle := a.request.Settle
	if looked := decisions(a.request.Looked); settle == nil && looked != nil && misanswered(questions, looked) == "" {
		return func() (Settled, error) {
			a.look.general, a.look.records, a.look.web = looked.yes(aspectGeneral), looked.yes(aspectRecords), looked.yes(aspectWeb)
			a.look.search = looked.pick(pickSearch)
			return Settled{Answers: true}, nil
		}
	}
	asked := maps.Clone(questions)
	if words := a.searchWordsOffered(); len(a.request.Earlier) > 0 && len(words) > 1 {
		asked[pickSearch] = choice(searchOptions(words), "Which words, searched on the web, best find what `request` needs from the web? Choose words that hold an `earlier` question only when `request` follows on from that question.")
	}
	if settle != nil {
		for id, question := range settle.Questions {
			if _, held := asked[id]; held {
				return func() (Settled, error) {
					return Settled{}, fmt.Errorf("question: the line's question %s has the id of a first question of the answer", id)
				}
			}
			asked[id] = question
		}
	}
	state := a.state()
	state.ThisIssue = a.request.Issue
	type looked struct {
		found decisions
		err   error
	}
	done := make(chan looked, 1)
	go func() {
		encoded, err := firstState(state, settle)
		if err != nil {
			done <- looked{err: err}
			return
		}
		found, err := a.decideRead(ctx, encoded, asked, doLook)
		done <- looked{found, err}
	}()
	return func() (Settled, error) {
		got := <-done
		switch {
		case errors.Is(got.err, errNoCall):
			a.look.records = true
		case got.err != nil:
			return Settled{}, got.err
		default:
			if missed := misanswered(questions, got.found); missed != "" {
				return Settled{}, fmt.Errorf("question: the decision model answered no %s", missed)
			}
			a.look.general, a.look.records, a.look.web = got.found.yes(aspectGeneral), got.found.yes(aspectRecords), got.found.yes(aspectWeb)
			a.look.search = got.found.pick(pickSearch)
		}
		if settle == nil {
			return Settled{Answers: true}, nil
		}
		return settle.Read(ctx, got.found)
	}
}

func firstState(state judgeState, settle *Settle) (json.RawMessage, error) {
	encoded, err := json.Marshal(state)
	if err != nil || settle == nil || len(settle.State) == 0 {
		return encoded, err
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return nil, err
	}
	for key, value := range settle.State {
		if _, held := fields[key]; !held {
			fields[key] = value
		}
	}
	return json.Marshal(fields)
}

func (a *answer) firstQuestions(subjects map[string]string) map[string]agentloop.Question {
	questions := make(map[string]agentloop.Question, len(aspects)+3)
	for id, words := range aspects {
		questions[id] = noul("%s", words)
	}
	if askWord.MatchString(a.request.Words) {
		questions[aspectAsksNamed] = noul("Is the noun ask or asks in `request` the word for the things it wants listed, counted or grouped, as in \"asks by state\"? Answer no when the request has only the verb ask, as in \"I ask\" or \"what did they ask\", when it wants issues, or when it means one ask.")
	}
	if a.page != nil {
		questions[aspectThis] = noul("Does `request` ask about `this_issue`, the issue of the page the person asks from, by words such as this, it, here or this issue, or by its subject, without naming another issue?")
	}
	if len(subjects) > 1 {
		questions[pickSubject] = choice(subjects, "Which one issue is `request` about? Choose none when it names no single issue or asks about many issues.")
	}
	page := a.pageProject()
	if len(a.projects) > 0 || page != "" {
		scopes := map[string]string{"all": "every project the person can see, or more than one project",
			pickOther: "a project the request names by its key or as a project, and that is none of these choices"}
		if page != "" {
			scopes[page] = "only the project " + page
		}
		for at, project := range a.projects {
			if at < projectsPage || project.Key == page || a.namesProject(project) {
				scopes[project.Key] = fmt.Sprintf("only the project %s (%s)", project.Key, project.Name)
			}
		}
		questions[pickScope] = choice(scopes, "Which project does `request` limit the issues or asks it is about to? Choose all when it asks per project, across projects, or for both. When it names a project, by key or name, choose that project, or other when that project is none of the choices, whatever page it is asked on. A word for what the issues are about, such as a product, a tool, a team or a kind of issue, names no project. When it names no project, choose `this_project`, the page's project, if there is one, and all if not.")
	}
	a.askReadGroup(questions)
	return questions
}

func readFirstLook(found decisions) firstLook {
	return firstLook{
		this: found.yes(aspectThis), children: found.yes(aspectChildren), discussion: found.yes(aspectDiscussion),
		document: found.yes(aspectDocument), asks: found.yes(aspectAsks), work: found.yes(aspectWork),
		history: found.yes(aspectHistory), blockers: found.yes(aspectBlockers), listing: found.yes(aspectListing),
		askListing: found.yes(aspectAskListing) || found.yes(aspectAsksNamed), chart: found.yes(aspectChart), table: found.yes(aspectTable),
		count: found.yes(aspectCount), subject: found.pick(pickSubject), scope: found.pick(pickScope),
		listingNoul: found[aspectListing].Noul, askListingNoul: max(found[aspectAskListing].Noul, found[aspectAsksNamed].Noul),
	}
}

func misanswered(questions map[string]agentloop.Question, found decisions) string {
	for _, id := range slices.Sorted(maps.Keys(questions)) {
		question := questions[id]
		answer, answered := found[id]
		if !answered {
			return id
		}
		if question.Type != "choice" {
			continue
		}
		var offered map[string]string
		if json.Unmarshal(question.Criteria, &offered) != nil {
			return id
		}
		if _, held := offered[answer.Choice]; !held {
			return id
		}
	}
	return ""
}

// judgeGeneral keeps the sentences of an answer that speak of general knowledge alone, where the
// question asks for some: a number of theirs needs no item. Only a sentence with a number is
// judged, since its number is all that the checks would refuse.
func (a *answer) judgeGeneral(ctx context.Context, text string) error {
	a.general = nil
	if !a.look.general {
		return nil
	}
	years := a.years()
	var judged, said []string
	for _, written := range sentences(listMarker.ReplaceAllString(text, "")) {
		says := markdownLink.ReplaceAllString(written, "$2")
		for number := range going.AnswerNumbers(says) {
			if !years[number] {
				judged, said = append(judged, written), append(said, says)
				break
			}
		}
		if len(judged) == sentencesJudged {
			break
		}
	}
	if len(judged) == 0 || !a.spare(0) {
		return nil
	}
	questions := make(map[string]agentloop.Question, len(judged))
	for at := range judged {
		questions[sentenceAsk+strconv.Itoa(at)] = noul("Does sentence %d of `sentences`, counted from 0, speak only of general knowledge, such as what a term means, how something works or a fact about the world, "+
			"and of nothing that Dispatch or GitHub holds: no issue, project, pull request, person, agent, count, status, date or link of their work?", at)
	}
	state, err := json.Marshal(sentenceState{Request: a.request.Words, Earlier: a.request.Earlier, Sentences: said})
	if err != nil {
		return err
	}
	found, err := a.run.Decide(ctx, state, questions)
	if err != nil {
		return err
	}
	a.general = map[string]bool{}
	for at, written := range judged {
		if decisions(found).yes(sentenceAsk + strconv.Itoa(at)) {
			a.general[written] = true
		}
	}
	return nil
}

// ofRecords is the text without the sentences of general knowledge alone.
func (a *answer) ofRecords(text string) string {
	for _, written := range slices.Sorted(maps.Keys(a.general)) {
		text = strings.ReplaceAll(text, written, "")
	}
	return text
}
