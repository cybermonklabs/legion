package record

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// DesignAudience is whom a told row speaks for (DesignTold).
type DesignAudience string

const (
	// AudienceHolder is an agent that holds a step of an issue: each such agent owns its own row,
	// the record of what it took (DesignTold.Agent), so a delivery to one agent clears what that
	// agent is owed and no other's.
	AudienceHolder DesignAudience = "holder"
	// AudienceArchitect is a tree root's architect, for the whole tree.
	AudienceArchitect DesignAudience = "architect"
)

// DesignTold records which approved versions one audience took. A confirmation counts its
// prompt's exact credit until the turn result makes it final; taking it back does not lower
// another delivery's credit. An irrelevant change can advance the record without a prompt.
// OpeningOwed accounts for a pending opening carried through upgrade.
type DesignTold struct {
	Issue    string
	Audience DesignAudience
	// Agent is the agent whose record a holder row is: the agent of a step of the issue in the
	// issue's generation, as newsAgent reads its stored run. It is "" for the architect's row and
	// the issue's own holder record: the record of a step of the key owner, whose agent has no name
	// on the issue, and the record store migration 20261201070351_design_news_agents keeps for an issue
	// whose phase no agent holds. A holder agent with no row of its own reads and writes the issue's
	// record (ToldRow; the SQL function design_news_recipient) until its entry writes it one.
	Agent claim.Agent
	// Session is the session of the agent's claim its record was written for, "" where none was
	// known then; the first final credit of that agent names the session its turn ran in. An entry
	// of the agent in another session starts it fresh (Postgres.BaselineAgentTold).
	Session string
	// Versions is the version of each step's document the audience took. A step with no entry is
	// one the record does not know: a holder of work already in flight when this record began, whose
	// tree's gate a changes request had closed, or a step whose row was registered after the
	// baseline. 0 is a step taken while no approved version of its document stood.
	Versions map[DesignStep]int
	// OpeningOwed says the opening sentence of the gate is owed to the audience: the gate opened
	// while it was owed news, so its news carries the opening in place of the role message.
	OpeningOwed bool
	// Opening is the number of the last settlement of the gate's opening on this row
	// (Postgres.SettleOpening, CloseOpenings): each opening that became owed to the audience, each
	// close of the gate and each opened role message the audience was sent takes the next one. An
	// owed opening is named by it, and a delivery carries the number it rendered the opening under
	// (DeliveryOpening.Seq), so its credit tells that opening and no later one.
	Opening int
	// OpeningMark orders the last write of the row's opening among every such write, as every reader
	// reads the row (TreeTold): the number the last settlement of the gate's opening on it drew
	// (Postgres.SettleOpening, CloseOpenings), or, where a standing credit cleared the opening it
	// carried, the number its delivery drew when the news its prompt carried was first written, from
	// when the credit stands until a take-back or a retirement ends it, and for good once it is final.
	// A fresh agent's record holds the mark of the record it was copied from
	// (Postgres.BaselineAgentTold). It is 0 where no write has set the opening, as on every row the
	// release before wrote.
	OpeningMark int64
	// ToldAt is when a write of its versions last touched the row: the baseline or the fill that
	// wrote it, or the last raise, which sets it whether or not a version rose. A fill of a row
	// already there keeps it. It is zero for a row that only the owed opening wrote.
	ToldAt time.Time
}

// Took is the version of step's document the audience took, and whether the record knows it.
func (t DesignTold) Took(step DesignStep) (int, bool) {
	version, known := t.Versions[step]
	return version, known
}

// ToldRow is the record agent reads and writes among told, for issue's audience: the agent's own
// row; for a holder agent with none, the issue's own record (agent ""), which such an agent reads
// and writes as its own (DesignTold.Agent, the SQL function design_news_recipient); and the zero
// row of the issue's record, which knows no version and owes no opening, where there is neither.
// Its Agent is the agent whose record it is, which a credit to agent names
// (DeliveryNewsItem.Agent). The table is keyed by issue, audience and agent, so at most one row
// matches each. The architect's audience holds one row, agent "", whatever agent is asked.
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

// VersionPair is two versions of one document, the earlier From and the later To: the key of a
// change set (DesignChanges). From 0 is a document with no approved version before To: a step its
// audience took while none stood, or one Dispatch's review history read and found none before To.
// A review history that could not be read names no pair at all (DesignHistoryUnread).
type VersionPair struct {
	ArtifactID string
	From       int
	To         int
}

// DesignHistoryQuestion is one question the reconcile asks Dispatch's review history
// (dispatch.Client.ApprovedVersionBefore): which version of the document ArtifactID a person last
// approved before version To. An owed item whose told row knows no version of its step asks it
// (NewsItem.Question), since that answer is the version its audience is taken to have worked from.
type DesignHistoryQuestion struct {
	ArtifactID string
	To         int
}

// DesignHistoryUnread is a question of Dispatch's review history that the reconcile could not
// answer within its bounded attempts (the daemon's designChanges): Reason names the failed read,
// with Dispatch's error kept as a far side's error text is (the daemon's giveUpReason), and ReadAt
// is when the reconcile gave up on it.
//
// It is a state of its own, and never a version. A read that failed says nothing about the
// document, so the told row that asked keeps no version of the step, and its item names no pair:
// the news says the version its audience took could not be read, and why, never that no version
// was approved before To, which is what a version 0 says. Every later reconcile asks the history
// again, and the read that answers fills the told row and deletes this row in one write
// (Postgres.ClearDesignHistoryUnread), so a failure Dispatch stops giving is never kept as a fact.
// For the same reason the row stands only while no reconcile of the tree that asks it is pending
// (Store.DesignNewsPending): a pending one reads the history again and replaces the row, so no
// start attaches it, and no merger is released on it, until that reconcile has run (the daemon's
// readNewsRecorded). A delivery a start already attached it to carries its reason and time
// (DeliveryNewsItem.HistoryUnread), and each send of that delivery tells it as attached.
type DesignHistoryUnread struct {
	DesignHistoryQuestion
	Reason string
	ReadAt time.Time
}

// DesignChangesState is how a change set was recorded: read from Dispatch, or recorded as one
// Dispatch could not answer.
type DesignChangesState string

const (
	// DesignChangesRead is Dispatch's answer for the pair.
	DesignChangesRead DesignChangesState = "read"
	// DesignChangesUnavailable is a pair Dispatch could not answer: a document Dispatch no longer
	// holds (dispatch.ErrDocumentNotFound), or a bounded run of failed reads, a Dispatch whose
	// every answer was that it has no changes route (dispatch.ErrNoChangesRoute) among them. Its
	// Reason says which.
	DesignChangesUnavailable DesignChangesState = "unavailable"
)

// DesignChanges is what changed in one document between two of its versions, as Dispatch read the
// two (dispatch.ArtifactChanges), or the reason it could not say. Two stored versions of a
// document never change, so a recorded change set never goes stale: keeping it is no copy of a
// value its owner can move, and a pair recorded read is never written again
// (Postgres.PutDesignChanges).
type DesignChanges struct {
	VersionPair
	State DesignChangesState
	// DecisionOnly says the two versions differ only in their ask blocks, so the change
	// tells nobody anything about the work: Sections and Blocks are empty. The name is that of
	// the changes route's field decision_only, which names ask blocks, not `decision` blocks.
	DecisionOnly bool
	// Unchanged says Dispatch found no change at all between the two versions: their stored texts
	// are the same, or what differs is in no section, run or block. It tells nobody anything about
	// the work either. Sections and Blocks are empty, DecisionOnly is false, and an unavailable
	// pair is never unchanged, since nothing was read of it.
	Unchanged bool
	Sections  []SectionChange
	Blocks    []BlockChange
	// Reason is why Dispatch could not answer, for an unavailable pair alone, with Dispatch's error
	// kept as a far side's error text is (the daemon's giveUpReason).
	Reason string
	ReadAt time.Time
}

// WorkUnchanged says whether Dispatch read the pair and found that nothing of the work changed:
// its two versions differ in ask blocks alone (DecisionOnly), or in nothing (Unchanged). It is
// the one test of that rule, read by the reconcile, which raises what a holder took past such a
// pair and sends nothing (the daemon's settlementOf), and by the news, which says such a pair
// changed nothing the issue holds in place of a change list (workflow.RenderNews). An unavailable
// pair is never one, since nothing says what changed.
func (c DesignChanges) WorkUnchanged() bool {
	return c.State == DesignChangesRead && (c.DecisionOnly || c.Unchanged)
}

// SectionChange is one top-level unit of a document that changed between two versions, as
// Dispatch names it (dispatch.SectionChange), and how it changed (`changed`, `added`, `removed`, or
// `moved` for a unit both versions hold with the same text at another place). A `##` section is
// named by its heading and how many sections before it carry that heading, a heading with no
// words counted from 1. The heading "" with occurrence 0 is a run of the text outside every `##`
// section, and Place, AfterHeading and AfterOccurrence say where it stands: above the first
// section (`before_first_section`), or directly after the `##` section the two name
// (`after_section`). A run recorded from a Dispatch that named no place has none, and a `##`
// section never has one.
type SectionChange struct {
	Heading         string `json:"heading"`
	Occurrence      int    `json:"occurrence"`
	Change          string `json:"change"`
	Place           string `json:"place,omitempty"`
	AfterHeading    string `json:"after_heading,omitempty"`
	AfterOccurrence int    `json:"after_occurrence,omitempty"`
}

// BlockChange is one typed block of a document that changed between two versions, by its `#id`,
// with its type and how it changed.
type BlockChange struct {
	ID           string                `json:"id"`
	Type         string                `json:"type"`
	Change       string                `json:"change"`
	Requirements []plan.RequirementRef `json:"requirements,omitempty"`
}

// NewsApproval is a trusted version of one issue's own design document.
type NewsApproval struct {
	Issue    string
	Step     DesignStep
	Artifact string
	Version  int
}

// NewsFacts contains the approval, delivery and running-task records read in one transaction.
type NewsFacts struct {
	Approvals map[DesignStep]NewsApproval
	Members   []Issue
	Told      []DesignTold
	Merged    map[string]bool
	Runs      []Run
	Scopes    map[StepRef][]plan.RequirementRef
}

// NewsSourceStep decodes a credit key for the renderer. Bare keys are retained for the root's
// existing told rows and pending deliveries. Credits for other documents carry their identity.
func NewsSourceStep(key DesignStep) DesignStep {
	step, _, _ := strings.Cut(string(key), ":")
	return DesignStep(step)
}

func (a NewsApproval) CitedBy(refs []plan.RequirementRef) bool {
	return slices.ContainsFunc(refs, a.cites)
}

func (a NewsApproval) cites(ref plan.RequirementRef) bool {
	return ref.Issue == a.Issue && ref.Slug == ""
}

// A missing diff does not identify an affected task. The owner can still be told what could not
// be read, without telling workers that unrelated work needs to change.
func (a NewsApproval) Affects(refs []plan.RequirementRef, changes DesignChanges) bool {
	if changes.State != DesignChangesRead || changes.WorkUnchanged() {
		return false
	}
	for _, ref := range refs {
		if slices.ContainsFunc(changes.Blocks, func(block BlockChange) bool {
			switch a.Step {
			case DesignStepSpec:
				return a.cites(ref) && block.Type == "requirement" && block.ID == ref.Block
			case DesignStepCriteria:
				return block.Type == CheckBlockType && slices.ContainsFunc(block.Requirements, func(checked plan.RequirementRef) bool {
					return checked.Issue == ref.Issue && checked.Slug == ref.Slug && checked.Block == ref.Block
				})
			}
			return false
		}) {
			return true
		}
	}
	return false
}

func (f NewsFacts) TaskAffected(issue Issue, task string, approval NewsApproval, changes DesignChanges) bool {
	for _, step := range issue.Running {
		if step.Task == task && !step.Held {
			if run, open := RunOfStep(f.Runs, issue.Key, step); open && approval.Affects(f.Scopes[run.Ref], changes) {
				return true
			}
		}
	}
	return false
}

// TreeNews is what one tree owes of its approved design: one entry for each agent of a member owed
// news, in the order the facts list the members and each member's running steps, what the tree
// root's architect is owed for the tree (the items of Architect, and the opening where
// ArchitectOpening says so), and why each member none of whose agents is owed anything is owed
// nothing (Untold, by the member's key).
type TreeNews struct {
	Members          []MemberNews
	Architect        []NewsItem
	ArchitectOpening bool
	Untold           map[string]UntoldReason
}

// ArchitectOwed says whether the tree root's architect is owed anything: an item, or the opening
// alone.
func (n TreeNews) ArchitectOwed() bool {
	return len(n.Architect) > 0 || n.ArchitectOpening
}

// Member is the first entry of issue's agents owed news, in the order of its running steps, and
// whether any of them is owed anything: the one walk over Members a reader takes that asks whether
// the member is owed news at all. An issue of one task runs one step, so its entry is its one
// agent's.
func (n TreeNews) Member(issue string) (MemberNews, bool) {
	for _, member := range n.Members {
		if member.Issue == issue {
			return member, true
		}
	}
	return MemberNews{}, false
}

// MemberOf is what agent, an agent of a step of issue, is owed, and whether it is owed anything:
// the walk over Members of every reader of one agent's news.
func (n TreeNews) MemberOf(issue string, agent claim.Agent) (MemberNews, bool) {
	for _, member := range n.Members {
		if member.Issue == issue && member.Agent == agent {
			return member, true
		}
	}
	return MemberNews{}, false
}

// UntoldReason is why OwedNews owes a member nothing (TreeNews.Untold): the first of these that
// holds, in the order they are declared. It is decided once, there, and read by each reader that
// uses the reason to describe what the member still needs.
type UntoldReason string

const (
	// UntoldTaken means the record already covers the approved versions.
	UntoldTaken UntoldReason = "taken"
	// UntoldNotConcerned means no remaining comparison matches the running task's scope.
	UntoldNotConcerned UntoldReason = "not-concerned"
	// UntoldMerged is a member whose pull request has merged, in whatever phase it stands, and
	// merged work never moves back. A merge into another issue's branch is no merge of the member
	// (PullRequest.MergedIntoIssueBase), so such a member is told (TreeNewsFacts).
	UntoldMerged UntoldReason = "merged"
	// UntoldDone is a member whose work is done.
	UntoldDone UntoldReason = "done"
	// UntoldOutOfWorkflow is a member whose status takes it out of the workflow (InWorkflow).
	UntoldOutOfWorkflow UntoldReason = "out-of-workflow"
	// UntoldAdmitted is a member that has not started: its first working entry takes the version
	// approved then as its baseline.
	UntoldAdmitted UntoldReason = "admitted"
	// UntoldAwaitingPerson is a member that waits on a person, whose phase no worker holds.
	UntoldAwaitingPerson UntoldReason = "awaiting-person"
	// UntoldHeld is a member that stands in held, whatever holds it (its stopped task, the issues
	// beneath it or its failed worker): the release that moves it back into a phase carries what it
	// is owed then.
	UntoldHeld UntoldReason = "held"
	// UntoldAwaitingChildren is a parent that stands in awaiting_children while a Dispatch child of
	// it is open: no restart moves it back, and the admission pass's return that moves it back into
	// its phase once no child of it is open (workflow's ReturnFromChildren) carries what it is owed
	// then.
	UntoldAwaitingChildren UntoldReason = "awaiting-children"
	// UntoldHeldBack means the tree lingers or there is no worker holding the current phase.
	UntoldHeldBack UntoldReason = "held-back"
)

// MemberNews is what one agent of a step of a member is owed (Agent, as newsAgent reads its run,
// "" for the issue's own record): the items its record has not taken, none where its
// record owes the opening alone (OwedNews).
type MemberNews struct {
	Issue        string
	Agent        claim.Agent
	Phase        phase.Phase
	Items        []NewsItem
	Requirements []plan.RequirementRef
}

// NewsItem compares a version the audience took with a trusted approved version. From is nil
// until Dispatch determines the earlier approved version for a record that does not know it.
// Step is the delivery credit key; NewsSourceStep extracts the actual document kind.
type NewsItem struct {
	Step       DesignStep
	ArtifactID string
	From       *int
	To         int
}

// Pair is the change set the item names, and whether it names one: from From to To. An item whose
// told row knows no version of its step names none, until the reconcile resolves that version into
// the row (Store.FillTold, from Dispatch's review history). While the history cannot be read it
// still names none, and the record says why under its question (Question, DesignHistoryUnread).
func (i NewsItem) Pair() (VersionPair, bool) {
	if i.From == nil {
		return VersionPair{}, false
	}
	return VersionPair{ArtifactID: i.ArtifactID, From: *i.From, To: i.To}, true
}

// Question is the question of Dispatch's review history the item asks while its told row knows no
// version of its step: which version of its document a person approved before To.
func (i NewsItem) Question() DesignHistoryQuestion {
	return DesignHistoryQuestion{ArtifactID: i.ArtifactID, To: i.To}
}

// OwedNews finds the work still owed a version comparison. A worker is a candidate only when
// its open run cites the approved document. The comparison identifies the changed requirements
// before the daemon can deliver the worker's news.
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
	architect := ToldRow(facts.Told, tree, AudienceArchitect, "")
	keys := slices.Sorted(maps.Keys(facts.Approvals))
	var news TreeNews
	for _, member := range facts.Members {
		var reason UntoldReason
		owed := false
		for _, weighed := range newsRecords(facts.Told, member, facts.Runs, facts.Scopes) {
			told := weighed.told
			items, other := owedItems(keys, facts.Approvals, told, func(approval NewsApproval) bool {
				return approval.CitedBy(weighed.refs)
			})
			owes := len(items) > 0 || (!lingers && told.OpeningOwed) ||
				(other && (lingers || len(member.Running) == 0 || member.Hold != nil || !InWorkflow(member) ||
					facts.Merged[member.Key] || member.Phase == phase.Held || member.Phase == phase.AwaitingChildren))
			if why := untold(member, facts.Runs, facts.Merged[member.Key], lingers, owes, other); why != "" {
				if reason == "" {
					reason = why
				}
				continue
			}
			owed = true
			entry := MemberNews{Issue: member.Key, Agent: weighed.agent, Phase: member.Phase, Items: items}
			if len(items) > 0 {
				entry.Requirements = weighed.refs
			}
			news.Members = append(news.Members, entry)
		}
		if owed {
			continue
		}
		if news.Untold == nil {
			news.Untold = map[string]UntoldReason{}
		}
		news.Untold[member.Key] = reason
	}
	if !lingers {
		news.Architect, _ = owedItems(keys, facts.Approvals, architect, func(approval NewsApproval) bool {
			return approval.Issue == tree
		})
		news.ArchitectOpening = architect.OpeningOwed
	}
	return news
}

// newsRecord is one record OwedNews weighs a member on (newsRecords): the agent whose news it is
// (MemberNews.Agent) and the record that agent is weighed on.
type newsRecord struct {
	agent claim.Agent
	told  DesignTold
	refs  []plan.RequirementRef
}

// newsRecords is each record OwedNews weighs member on: the own record (ToldRow) of the agent of
// each of member's running steps (Issue.Running, by newsAgent), each agent once, in
// task id order, a held step's and an architect's step's among them, so a member held or in
// accepting is named by the record of the agent of the step it holds; and, for a member that runs
// no step, every holder record of the issue folded into one (foldedTold), under the issue's own
// record's agent (""), which says why it is owed nothing (untold): each credit raised the record of
// the agent it went to, and each write of the opening reached the record of the agent it was
// written for, so no one of them holds what the issue took.
func newsRecords(told []DesignTold, member Issue, runs []Run, scopes map[StepRef][]plan.RequirementRef) []newsRecord {
	var records []newsRecord
	for _, step := range member.Running {
		run, open := RunOfStep(runs, member.Key, step)
		agent := newsAgent(step, run, open)
		at := slices.IndexFunc(records, func(weighed newsRecord) bool { return weighed.agent == agent })
		if at < 0 {
			records = append(records, newsRecord{agent: agent, told: ToldRow(told, member.Key, AudienceHolder, agent)})
			at = len(records) - 1
		}
		if open && !step.Held {
			records[at].refs = append(records[at].refs, scopes[run.Ref]...)
		}
	}
	if len(records) == 0 {
		return []newsRecord{{told: foldedTold(told, member.Key)}}
	}
	return records
}

// foldedTold is every holder record of issue among told folded into one: each step at the highest
// version any of them took, and a step none of them knows unknown; and the opening of the record
// with the highest mark (DesignTold.OpeningMark), since an opening settles only the records of the
// agents of open steps. Records tied at the highest mark hold one opening, and owe it if any of
// them owes it. An issue with no holder record folds to the zero row, which knows no version and
// owes no opening.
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

// Keep lifecycle reasons distinct so the owner's summary does not promise a prompt to a
// member that is no longer working.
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

func owedItems(keys []DesignStep, approvals map[DesignStep]NewsApproval, told DesignTold, include func(NewsApproval) bool) ([]NewsItem, bool) {
	var items []NewsItem
	other := false
	for _, key := range keys {
		approval := approvals[key]
		took, known := told.Took(key)
		if known && took >= approval.Version {
			continue
		}
		if !include(approval) {
			other = true
			continue
		}
		item := NewsItem{Step: key, ArtifactID: approval.Artifact, To: approval.Version}
		if known {
			item.From = new(took)
		}
		items = append(items, item)
	}
	return items, other
}
