package question

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/agentloop"
)

const likely = 0.5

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
	aspectChart      = "chart"
	aspectTable      = "table"
	aspectCount      = "count"
	pickSubject      = "subject"
	pickScope        = "scope"
)

var aspects = map[string]string{
	aspectChildren:   "Does `request` ask about the sub-issues or children of an issue, such as what is left of an epic, how its parts are going, or which of them are done?",
	aspectDiscussion: "Does `request` ask what people or agents said, wrote, suggested or decided in comments, messages or a thread, or for a summary of an issue?",
	aspectDocument:   "Does `request` ask what a spec, document, runbook, guide, handbook, checklist, postmortem, log or file says, or where one is?",
	aspectAsks:       "Does `request` ask about a question that waits for an answer, an ask, or what someone answered to one?",
	aspectWork:       "Does `request` ask about agent sessions or how work is going: which agent works on something or holds its claim, whether an agent is live, busy or stuck, what an agent is doing, or how far along some work is? An issue's assignee is a person, not an agent: a list or count of issues by assignee is not this.",
	aspectHistory:    "Does `request` ask what happened to something over time, such as when it was closed, opened or changed, or what came out of it?",
	aspectBlockers:   "Does `request` ask what blocks an issue, what an issue blocks, or why it cannot start?",
	aspectListing:    "Does `request` ask for several issues that it describes by project, status, label, priority, assignee, claim, parent or time rather than by key, such as a list, a count, a table or a chart of them?",
	aspectAskListing: "Does `request` ask for the asks of a whole project or of all of Dispatch, such as the open asks, a count of them or a chart of them, rather than the asks of one issue?",
	aspectChart:      "Does `request` ask for a chart, a graph or a plot?",
	aspectTable:      "Does `request` ask for a table, or for a breakdown of how many there are of each kind?",
	aspectCount:      "Does `request` ask how many of something there are?",
}

type firstLook struct {
	this, children, discussion, document, asks, work, history, blockers bool
	listing, askListing, chart, table, count                            bool
	subject, scope                                                      string
}

func (a *answer) firstQuestions(subjects map[string]string) map[string]agentloop.Question {
	questions := make(map[string]agentloop.Question, len(aspects)+3)
	for id, words := range aspects {
		questions[id] = noul("%s", words)
	}
	if a.page != nil {
		questions[aspectThis] = noul("Does `request` ask about `this_issue`, the issue of the page the person asks from, by words such as this, it, here or this issue, or by its subject, without naming another issue?")
	}
	if len(subjects) > 1 {
		questions[pickSubject] = choice(subjects, "Which one issue is `request` about? Choose none when it names no single issue or asks about many issues.")
	}
	if len(a.projects) > 0 {
		scopes := map[string]string{"all": "every project the person can see, or more than one project"}
		for _, project := range a.projects {
			scopes[project.Key] = fmt.Sprintf("only the project %s (%s)", project.Key, project.Name)
		}
		questions[pickScope] = choice(scopes, "Which project does `request` limit the issues or asks it is about to? Choose `this_project`, the page's project, when the request says here or this project, or names no project and the page is a project's. Choose all when it asks per project, across projects, or for both.")
	}
	return questions
}

func readFirstLook(found decisions) firstLook {
	return firstLook{
		this: found.yes(aspectThis), children: found.yes(aspectChildren), discussion: found.yes(aspectDiscussion),
		document: found.yes(aspectDocument), asks: found.yes(aspectAsks), work: found.yes(aspectWork),
		history: found.yes(aspectHistory), blockers: found.yes(aspectBlockers), listing: found.yes(aspectListing),
		askListing: found.yes(aspectAskListing), chart: found.yes(aspectChart), table: found.yes(aspectTable),
		count: found.yes(aspectCount), subject: found.pick(pickSubject), scope: found.pick(pickScope),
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
