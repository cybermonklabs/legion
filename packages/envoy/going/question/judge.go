package question

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/sjawhar/envoy/agentloop"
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
)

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

type firstLook struct {
	this, children, discussion, document, asks, work, history, blockers bool
	listing, askListing, chart, table, count                            bool
	subject, scope                                                      string
	listingNoul, askListingNoul                                         float64
}

func (l firstLook) listsAsks() bool {
	return l.askListing && (!l.listing || l.askListingNoul > l.listingNoul)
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
