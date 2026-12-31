package record

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type DesignAudience string

const (
	AudienceHolder    DesignAudience = "holder"
	AudienceArchitect DesignAudience = "architect"
)

type DesignTold struct {
	Issue       string
	Audience    DesignAudience
	Agent       claim.Agent
	Session     string
	Versions    map[DesignStep]int
	OpeningOwed bool
	Opening     int
	OpeningMark int64
	ToldAt      time.Time
}

func (t DesignTold) Took(step DesignStep) (int, bool) {
	version, known := t.Versions[step]
	return version, known
}

func ToldRow(told []DesignTold, issue string, audience DesignAudience, agent claim.Agent) DesignTold {
	if audience != AudienceHolder {
		agent = ""
	}
	shared := DesignTold{Issue: issue, Audience: audience}
	for _, row := range told {
		if row.Issue != issue || row.Audience != audience {
			continue
		}
		switch row.Agent {
		case agent:
			return row
		case "":
			shared = row
		}
	}
	return shared
}

type VersionPair struct {
	ArtifactID string
	From       int
	To         int
}

type DesignHistoryQuestion struct {
	ArtifactID string
	To         int
}

type DesignHistoryUnread struct {
	DesignHistoryQuestion
	Reason string
	ReadAt time.Time
}

type DesignChangesState string

const (
	DesignChangesRead        DesignChangesState = "read"
	DesignChangesUnavailable DesignChangesState = "unavailable"
)

type DesignChanges struct {
	VersionPair
	State        DesignChangesState
	DecisionOnly bool
	Unchanged    bool
	Sections     []SectionChange
	Blocks       []BlockChange
	Reason       string
	ReadAt       time.Time
}

func (c DesignChanges) WorkUnchanged() bool {
	return c.State == DesignChangesRead && (c.DecisionOnly || c.Unchanged)
}

type SectionChange struct {
	Heading         string `json:"heading"`
	Occurrence      int    `json:"occurrence"`
	Change          string `json:"change"`
	Place           string `json:"place,omitempty"`
	AfterHeading    string `json:"after_heading,omitempty"`
	AfterOccurrence int    `json:"after_occurrence,omitempty"`
}

type BlockChange struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Change string `json:"change"`
}

type NewsFacts struct {
	Steps   []DesignStep
	Gates   map[DesignStep]DesignGate
	Members []Issue
	Told    []DesignTold
	Merged  map[string]bool
	Runs    []Run
	Workers []TaskWorker
}

type TreeNews struct {
	Members          []MemberNews
	Architect        []NewsItem
	ArchitectOpening bool
	Untold           map[string]UntoldReason
	Workers          []WorkerNews
}

// Due says whether a reconcile of the news now has somebody to tell.
func (n TreeNews) Due() bool {
	return len(n.Members) > 0 || n.ArchitectOwed() ||
		slices.ContainsFunc(n.Workers, func(worker WorkerNews) bool { return worker.Untold == "" })
}

func (n TreeNews) ArchitectOwed() bool {
	return len(n.Architect) > 0 || n.ArchitectOpening
}

func (n TreeNews) Member(issue string) (MemberNews, bool) {
	for _, member := range n.Members {
		if member.Issue == issue {
			return member, true
		}
	}
	return MemberNews{}, false
}

func (n TreeNews) MemberOf(issue string, agent claim.Agent) (MemberNews, bool) {
	for _, member := range n.Members {
		if member.Issue == issue && member.Agent == agent {
			return member, true
		}
	}
	return MemberNews{}, false
}

type UntoldReason string

const (
	UntoldTaken            UntoldReason = "taken"
	UntoldNotConcerned     UntoldReason = "not-concerned"
	UntoldMerged           UntoldReason = "merged"
	UntoldDone             UntoldReason = "done"
	UntoldOutOfWorkflow    UntoldReason = "out-of-workflow"
	UntoldAdmitted         UntoldReason = "admitted"
	UntoldAwaitingPerson   UntoldReason = "awaiting-person"
	UntoldHeld             UntoldReason = "held"
	UntoldAwaitingChildren UntoldReason = "awaiting-children"
	UntoldHeldBack         UntoldReason = "held-back"
	UntoldUnrecorded       UntoldReason = "unrecorded"
)

type MemberNews struct {
	Issue string
	Agent claim.Agent
	Phase phase.Phase
	Items []NewsItem
}

type NewsItem struct {
	Step       DesignStep
	ArtifactID string
	From       *int
	To         int
}

func (i NewsItem) Pair() (VersionPair, bool) {
	if i.From == nil {
		return VersionPair{}, false
	}
	return VersionPair{ArtifactID: i.ArtifactID, From: *i.From, To: i.To}, true
}

func (i NewsItem) Question() DesignHistoryQuestion {
	return DesignHistoryQuestion{ArtifactID: i.ArtifactID, To: i.To}
}

func stepConcerns(step DesignStep, issue, tree string) bool {
	return step != DesignStepCriteria || claim.IsTreeRoot(issue, tree)
}

func OwedNews(facts NewsFacts) TreeNews {
	tree, lingers := "", false
	for _, member := range facts.Members {
		tree = member.Tree
		if claim.IsTreeRoot(member.Key, member.Tree) {
			lingers = member.Lingers()
		}
	}
	if tree == "" {
		return TreeNews{}
	}
	heldBack := lingers || !(TreeGate{Steps: facts.Steps, Rows: facts.Gates}).Open()
	architect := ToldRow(facts.Told, tree, AudienceArchitect, "")
	steps := TreeSteps(facts.Steps, facts.Gates)
	var news TreeNews
	for _, member := range facts.Members {
		var reason UntoldReason
		owed := false
		for _, weighed := range newsRecords(facts.Told, member, facts.Runs) {
			told := weighed.told
			untaken := owedItems(steps, facts.Gates, told)
			owedAll := len(untaken)
			items := slices.DeleteFunc(untaken, func(item NewsItem) bool {
				return !stepConcerns(item.Step, member.Key, member.Tree)
			})
			other := len(items) < owedAll
			owes := len(items) > 0 || (!heldBack && told.OpeningOwed)
			if why := untold(member, facts.Runs, facts.Merged[member.Key], heldBack, owes, other); why != "" {
				if reason == "" {
					reason = why
				}
				continue
			}
			owed = true
			news.Members = append(news.Members, MemberNews{Issue: member.Key, Agent: weighed.agent, Phase: member.Phase, Items: items})
		}
		if owed {
			continue
		}
		if news.Untold == nil {
			news.Untold = map[string]UntoldReason{}
		}
		news.Untold[member.Key] = reason
	}
	if !heldBack {
		news.Architect = owedItems(steps, facts.Gates, architect)
		news.ArchitectOpening = architect.OpeningOwed
	}
	news.Workers = workerNews(facts, steps, heldBack)
	return news
}

type newsRecord struct {
	agent claim.Agent
	told  DesignTold
}

func newsRecords(told []DesignTold, member Issue, runs []Run) []newsRecord {
	var records []newsRecord
	for _, step := range member.Running {
		run, open := RunOfStep(runs, member.Key, step)
		agent := newsAgent(step, run, open)
		if !slices.ContainsFunc(records, func(weighed newsRecord) bool { return weighed.agent == agent }) {
			records = append(records, newsRecord{agent: agent, told: ToldRow(told, member.Key, AudienceHolder, agent)})
		}
	}
	if len(records) == 0 {
		return []newsRecord{{told: foldedTold(told, member.Key)}}
	}
	return records
}

func foldedTold(told []DesignTold, issue string) DesignTold {
	folded := DesignTold{Issue: issue, Audience: AudienceHolder}
	for _, row := range told {
		if row.Issue != issue || row.Audience != AudienceHolder {
			continue
		}
		for step, version := range row.Versions {
			if took, known := folded.Versions[step]; known && took >= version {
				continue
			}
			if folded.Versions == nil {
				folded.Versions = map[DesignStep]int{}
			}
			folded.Versions[step] = version
		}
		switch {
		case row.OpeningMark > folded.OpeningMark:
			folded.OpeningMark, folded.OpeningOwed = row.OpeningMark, row.OpeningOwed
		case row.OpeningMark == folded.OpeningMark:
			folded.OpeningOwed = folded.OpeningOwed || row.OpeningOwed
		}
	}
	return folded
}

func untold(member Issue, runs []Run, merged, heldBack, owes, other bool) UntoldReason {
	switch {
	case !owes && other:
		return UntoldNotConcerned
	case !owes:
		return UntoldTaken
	case merged:
		return UntoldMerged
	case member.Phase == phase.Done:
		return UntoldDone
	case !InWorkflow(member):
		return UntoldOutOfWorkflow
	case member.Phase == phase.Admitted:
		return UntoldAdmitted
	case member.Phase == phase.AwaitingPerson:
		return UntoldAwaitingPerson
	case member.Phase == phase.Held:
		return UntoldHeld
	case member.Phase == phase.AwaitingChildren:
		return UntoldAwaitingChildren
	case heldBack || member.RunWorkerAt(runs, "", member.Phase) == "":
		return UntoldHeldBack
	}
	return ""
}

func owedItems(steps []DesignStep, gates map[DesignStep]DesignGate, told DesignTold) []NewsItem {
	var items []NewsItem
	for _, step := range steps {
		gate := gates[step]
		if gate.ApprovedVersion == nil {
			continue
		}
		item := NewsItem{Step: step, ArtifactID: gate.ArtifactID, To: *gate.ApprovedVersion}
		if took, known := told.Took(step); known {
			if took >= item.To {
				continue
			}
			item.From = new(took)
		}
		items = append(items, item)
	}
	return items
}
