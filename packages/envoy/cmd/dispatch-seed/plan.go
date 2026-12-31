package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
)

type seedPlan struct {
	sizes      sizes
	vocabulary *vocabulary
	random     *rand.Rand

	projects   []projectPlan
	issues     []issuePlan
	documents  []documentPlan
	asks       []askPlan
	comments   []commentPlan
	messages   []messagePlan
	components []componentPlan
	sessions   []string

	issueAsks     []int
	issueComments []int

	hotAskThreads []int

	reader readerPlan

	hub       int
	chainHead int
	anchored  int
	deepest   int
}

type projectPlan struct {
	Key        string
	Name       string
	Repo       string
	OwnRepo    string
	FirstIssue int
	Issues     int
}

type issuePlan struct {
	Key       string
	Project   int
	Number    int
	Parent    int
	Depth     int
	Children  int
	Rank      string
	Status    string
	OwnRepo   bool
	CreatedAt time.Time
	Primary   int
}

func (issue issuePlan) closed() bool {
	return issue.Status == "done"
}

type documentPlan struct {
	ID       string
	Issue    int
	Project  int
	Slug     string
	RefKey   string
	Versions int
	Primary  bool
	Large    bool
	Tail     int
	Chain    int
}

type askPlan struct {
	ID        string
	Issue     int
	Document  int
	BlockDoc  int
	BlockID   string
	Anchored  bool
	TableRow  bool
	Options   int
	State     string
	Withdrawn bool
	CreatedAt time.Time
	Follower  string
}

type commentPlan struct {
	ID             string
	Issue          int
	Document       int
	ReplyTo        int
	Ask            int
	RepliesTo      int
	AskPart        bool
	Anchored       bool
	TableRow       bool
	Edited         bool
	Blocks         int
	CreatedAt      time.Time
	MentionTo      int
	MentionNth     int
	MentionsPerson string
}

type messagePlan struct {
	ID         string
	Issue      int
	InReplyTo  int
	RepliesTo  int
	Reindexed  bool
	Blocks     int
	CreatedAt  time.Time
	MentionTo  int
	MentionNth int
}

type componentPlan struct {
	Project int
	ID      string
	Parent  string
	Depends notes.Dependency
}

const chainLength = 9

const parentChainCap = 5

const childCap = 30

func newPlan(s sizes, legion *legionPlan) *seedPlan {
	p := &seedPlan{sizes: s, vocabulary: newVocabulary(), random: newRandom(), hub: -1}
	p.planProjects()
	p.planSessions()
	p.planIssues()
	legion.settleStatuses(p.issues)
	p.planDocuments()
	p.planComponents()
	p.planAsks()
	p.planComments()
	p.planMessages()
	p.buildMentionTargets()
	return p
}

func (p *seedPlan) planProjects() {
	s := p.sizes
	p.projects = make([]projectPlan, s.Projects)
	rest := s.Issues - s.BigProjectIssues
	for index := range p.projects {
		key := fmt.Sprintf("SEED%d", index+1)
		issues := s.BigProjectIssues
		if index > 0 {
			issues = share(index-1, s.Projects-1, rest)
		}
		p.projects[index] = projectPlan{
			Key:     key,
			Name:    p.vocabulary.phrase(p.random, 3) + " project",
			Repo:    fmt.Sprintf("seedorg/%s", fold.ASCII(key)),
			OwnRepo: fmt.Sprintf("seedorg/%s-service", fold.ASCII(key)),
			Issues:  issues,
		}
	}
}

func (p *seedPlan) expertPressPrivateProjects() []projectPlan {
	return p.projects[len(p.projects)-2:]
}

func (p *seedPlan) planSessions() {
	p.sessions = make([]string, p.sizes.Sessions)
	for index := range p.sessions {
		p.sessions[index] = fmt.Sprintf("seed-session-%05d", index+1)
	}
}

var issueStatuses = model.IssueStatuses

func (p *seedPlan) planIssues() {
	s := p.sizes
	p.issues = make([]issuePlan, 0, s.Issues)
	for projectIndex := range p.projects {
		project := &p.projects[projectIndex]
		project.FirstIssue = len(p.issues)
		var open []int
		previousRank := ""
		for number := 1; number <= project.Issues; number++ {
			index := len(p.issues)
			parent, depth := -1, 1
			switch {
			case projectIndex == 0 && number == 1:
				p.hub = index
			case projectIndex == 0 && number <= 1+s.HubLinks:
				parent, depth = p.hub, 2
			case len(open) > 0 && p.random.Float64() >= 0.25:
				parent = open[p.random.IntN(len(open))]
				depth = p.issues[parent].Depth + 1
			}
			previousRank = rank.Between(previousRank, "")
			p.issues = append(p.issues, issuePlan{
				Key:       fmt.Sprintf("%s-%d", project.Key, number),
				Project:   projectIndex,
				Number:    number,
				Parent:    parent,
				Depth:     depth,
				Rank:      previousRank,
				Status:    issueStatuses[index%len(issueStatuses)],
				OwnRepo:   index%20 == 0,
				CreatedAt: timeAt(index, s.Issues),
				Primary:   index,
			})
			if parent >= 0 {
				p.issues[parent].Children++
				if p.issues[parent].Children >= childCap && parent != p.hub {
					open = removeIndex(open, parent)
				}
			}
			if depth > p.issueDepth(p.deepest) {
				p.deepest = index
			}
			if depth < parentChainCap {
				open = append(open, index)
			}
		}
	}
}

func (p *seedPlan) issueDepth(index int) int {
	if index < 0 || index >= len(p.issues) {
		return 0
	}
	return p.issues[index].Depth
}

func removeIndex(values []int, value int) []int {
	for at, held := range values {
		if held == value {
			return append(values[:at:at], values[at+1:]...)
		}
	}
	return values
}

func (p *seedPlan) planDocuments() {
	s := p.sizes
	p.documents = make([]documentPlan, s.Documents)
	for index := range p.documents {
		document := documentPlan{
			ID:       uuidFor("artifact", index),
			Issue:    -1,
			Versions: s.versions(index),
			Large:    index < s.LargeDocuments,
			Chain:    -1,
		}
		if s.expertPress {
			document.Tail = share(index, s.Documents, s.DocumentBlocks-s.Documents*blocksPerLatestVersion)
		}
		switch {
		case index < len(p.issues):
			document.Issue = index
			document.Project = p.issues[index].Project
			document.Slug = "spec"
			document.Primary = true
		case index%3 == 0:
			document.Project = index % len(p.projects)
			document.Slug = fmt.Sprintf("brief-%d", index)
		default:
			document.Issue = index % len(p.issues)
			document.Project = p.issues[document.Issue].Project
			document.Slug = fmt.Sprintf("notes-%d", index)
		}
		if document.Issue >= 0 {
			document.RefKey = p.issues[document.Issue].Key + "/" + document.Slug
		} else {
			document.RefKey = p.projects[document.Project].Key + "/" + document.Slug
		}
		p.documents[index] = document
	}
	chains := max(1, len(p.documents)/200)
	for chain := range chains {
		for step := range chainLength - 1 {
			index := chain*chainLength + step
			if index+1 >= len(p.documents) {
				break
			}
			p.documents[index].Chain = index + 1
		}
	}
	p.chainHead = 0
	p.anchored = min(len(p.documents)-1, s.LargeDocuments)
}

func (p *seedPlan) planComponents() {
	perProject := max(3, p.sizes.Components/len(p.projects))
	p.components = make([]componentPlan, 0, perProject*len(p.projects))
	edges := 0
	for projectIndex := range p.projects {
		for number := range perProject {
			component := componentPlan{Project: projectIndex, ID: fmt.Sprintf("component-%d", number+1)}
			if number > 0 {
				component.Parent = fmt.Sprintf("component-%d", number/3+1)
			}
			if number > 1 {
				component.Depends = notes.Dependency{ID: fmt.Sprintf("component-%d", number), Kind: notes.Build}
				if edges%2 == 1 {
					component.Depends.Kind = notes.Runtime
				}
				edges++
			}
			p.components = append(p.components, component)
		}
	}
}

func (p *seedPlan) planAsks() {
	s := p.sizes
	p.asks = make([]askPlan, s.Asks)
	states := pmdoc.AskStateChoices
	var pickIssue func() int
	if s.expertPress {
		pickIssue = p.expertPressIssuePicker(true)
	}
	briefsAndNotes := len(p.documents) - len(p.issues)
	for index := range p.asks {
		ask := askPlan{
			ID:        uuidFor("ask", index),
			Issue:     -1,
			Document:  -1,
			BlockDoc:  -1,
			Options:   index % 4,
			State:     states[index%len(states)],
			CreatedAt: timeAt(index, s.Asks),
			Follower:  p.sessions[index%len(p.sessions)],
		}
		switch index % 10 {
		case 0:
			ask.Document = p.documentForAnchor(index)
			ask.Anchored = true
			ask.TableRow = index%30 == 0
		case 1:
			ask.Document = index % len(p.documents)
		case 2:
			ask.Issue = index % len(p.issues)
			if briefsAndNotes > 0 {
				ask.BlockDoc = len(p.issues) + index%briefsAndNotes
				ask.BlockID = fmt.Sprintf("b%d", 2+(index/briefsAndNotes)%paragraphsPerVersion)
				ask.Issue = p.documents[ask.BlockDoc].Issue
				if ask.Issue < 0 {
					ask.Document = ask.BlockDoc
				}
			}
		default:
			switch {
			case !s.expertPress:
				ask.Issue = index % len(p.issues)
			case ask.State == "open" && len(p.hotAskThreads) < len(expertPressThreadRoots):
				ask.Issue = p.hub
				p.hotAskThreads = append(p.hotAskThreads, index)
			default:
				ask.Issue = pickIssue()
			}
		}
		if ask.Issue >= 0 && ask.State == "open" && p.issues[ask.Issue].closed() {
			ask.State, ask.Withdrawn = "resolved", true
		}
		p.asks[index] = ask
	}
}

func (p *seedPlan) documentForAnchor(index int) int {
	if index%7 == 0 {
		return p.anchored
	}
	return index % len(p.documents)
}

func (p *seedPlan) expertPressIssuePicker(asks bool) func() int {
	cumulative := make([]int, len(p.issues))
	total := 0
	for index := range p.issues {
		weight := 1
		switch {
		case index == p.hub:
			weight = 320
		case index%100 == 0:
			weight = 40
		case index%10 == 0:
			weight = 8
		case asks && index%2 != 0:
			weight = 0
		}
		total += weight
		cumulative[index] = total
	}
	return func() int {
		draw := p.random.IntN(total)
		index, _ := slices.BinarySearch(cumulative, draw+1)
		return index
	}
}

var expertPressThreadRoots = [...]int{256, 128, 64}

func (p *seedPlan) planComments() {
	s := p.sizes
	p.comments = make([]commentPlan, s.Comments)
	mentioned := 0
	var pickIssue func() int
	if s.expertPress {
		pickIssue = p.expertPressIssuePicker(false)
	}
	hotThread, hotRoots, readyAsks := 0, 0, 0
	for index := range p.comments {
		comment := commentPlan{
			ID:        uuidFor("comment", index),
			Issue:     -1,
			Document:  -1,
			ReplyTo:   -1,
			Ask:       -1,
			RepliesTo: -1,
			Blocks:    2 + index%3,
			CreatedAt: timeAt(index, s.Comments),
			MentionTo: -1,
			Edited:    index%50 == 49,
		}
		switch index % 10 {
		case 0, 1:
			comment.Document = p.documentForAnchor(index)
			comment.Anchored = true
			comment.TableRow = index%30 == 1
		case 2:
			comment.Document = index % len(p.documents)
		case 3:
			parent := p.comments[index-1]
			comment.Issue, comment.Document, comment.Ask = parent.Issue, parent.Document, parent.Ask
			comment.ReplyTo = index - 1
		case 4:
			comment.Ask = index % len(p.asks)
			if s.expertPress {
				for readyAsks < len(p.asks) && !p.asks[readyAsks].CreatedAt.After(comment.CreatedAt) {
					readyAsks++
				}
				if hotThread < len(p.hotAskThreads) && p.hotAskThreads[hotThread] < readyAsks {
					comment.Ask = p.hotAskThreads[hotThread]
					hotRoots++
					if hotRoots == max(8, scaled(expertPressThreadRoots[hotThread], s.Scale)) {
						hotThread++
						hotRoots = 0
					}
				} else {
					comment.Ask = p.random.IntN(readyAsks)
				}
			}
			ask := p.asks[comment.Ask]
			comment.Issue, comment.Document = ask.Issue, ask.Document
			comment.AskPart = index%20 == 4
		case 5:
			parent := p.comments[index-1]
			comment.Issue, comment.Document, comment.Ask = parent.Issue, parent.Document, parent.Ask
			comment.RepliesTo = index - 1
			if s.expertPress && index%20 == 5 {
				comment.ReplyTo, comment.RepliesTo = index-1, -1
			}
		default:
			comment.Issue = index % len(p.issues)
			if s.expertPress {
				comment.Issue = pickIssue()
			}
		}
		if want := share(index, s.Comments, s.CommentMentions); want > 0 {
			comment.MentionTo = mentioned % len(mentionKinds)
			comment.MentionNth = mentioned
			mentioned++
		}
		p.comments[index] = comment
	}
}

func (p *seedPlan) planMessages() {
	s := p.sizes
	p.messages = make([]messagePlan, s.Messages)
	root := -1
	mentioned := 0
	for index := range p.messages {
		message := messagePlan{
			ID:        uuidFor("message", index),
			Issue:     index % len(p.issues),
			InReplyTo: -1,
			RepliesTo: -1,
			Blocks:    2 + index%2,
			CreatedAt: timeAt(index, s.Messages),
			MentionTo: -1,
			Reindexed: index%50 == 49,
		}
		if index%3 == 0 || root < 0 {
			root = index
		} else {
			message.InReplyTo = root
			message.Issue = p.messages[root].Issue
			if index%9 == 2 {
				message.RepliesTo = root
			}
		}
		if want := share(index, s.Messages, s.MessageMentions); want > 0 {
			message.MentionTo = mentioned % len(mentionKinds)
			message.MentionNth = mentioned
			mentioned++
		}
		p.messages[index] = message
	}
}
