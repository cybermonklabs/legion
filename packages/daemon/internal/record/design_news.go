package record

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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

// DesignTold is what one audience took of its tree's approved design: the approved version of each
// required design document it took.
//
// A holder row is the record of one agent (Agent), which rises only by a credit to that agent: a
// confirmed delivery's, the copy of news its prompt carried, counted while the delivery holds that
// confirmation and folded in once its turn's result says the turn ran, or a raise where what it
// would be told changes nothing of its work (the daemon's settlementOf), which tells nobody
// anything. A credit reaches only a row that took the
// version it counts from, and its give-back ends it alone (Postgres.TreeTold reads the row as its
// credits make it). So it says what that agent was given, never what the daemon meant to give it.
// Its first value is written at the agent's entry by the fresh agent's rule
// (Postgres.BaselineAgentTold): the record of the agent of its task's step that ran last before it,
// or, where there is none, the issue's own record (Agent ""), or the approved versions of its
// tree's design documents then. A tree root's architect row is written at the architect's entry
// from those versions (Postgres.BaselineTold). The rows go with the issue's generation
// (Postgres.ClearGeneration), so the next generation takes its own records.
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
	// one the record does not know: a holder of work already in flight when this record began, or
	// a step whose document the daemon recorded after the baseline. 0 is a step taken while no
	// approved version of its document stood.
	Versions map[DesignStep]int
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
	ID     string `json:"id"`
	Type   string `json:"type"`
	Change string `json:"change"`
}

// NewsFacts is what one tree's owed news is read from (OwedNews): the design documents the
// project requires approved (Steps, as `gates.design` names them), the tree root's records of
// them by step (Approvals), every member of the tree with the root among them (Members), the
// tree's told rows (Told), the members whose pull request has merged (Merged), which the caller
// reads from each pull request's own state (PullRequestMerged) whatever phase the member stands
// in, and the open runs of the members (Runs, Store.OpenRuns), which say whether a worker works a
// member's phase (Issue.RunWorkerAt).
type NewsFacts struct {
	Steps     []DesignStep
	Approvals map[DesignStep]DesignApproval
	Members   []Issue
	Told      []DesignTold
	Merged    map[string]bool
	Runs      []Run
}

// TreeNews is what one tree owes of its approved design: one entry for each agent of a member owed
// news, in the order the facts list the members and each member's running steps, what the tree
// root's architect is owed for the tree (Architect), and why each member none of whose agents is
// owed anything is owed nothing (Untold, by the member's key).
type TreeNews struct {
	Members   []MemberNews
	Architect []NewsItem
	Untold    map[string]UntoldReason
}

// ArchitectOwed says whether the tree root's architect is owed anything.
func (n TreeNews) ArchitectOwed() bool {
	return len(n.Architect) > 0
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
// holds, in the order they are declared. It is decided once, there, and read by the root
// architect's summary, which names it as the member's state (the daemon's untoldReason). So a new
// phase with no holder, or a change to stepConcerns, is made here once.
type UntoldReason string

const (
	// UntoldTaken is a member whose holder took every approved version of every required design
	// document of its tree.
	UntoldTaken UntoldReason = "taken"
	// UntoldNotConcerned is a member whose holder took every approved version that concerns it,
	// and some it has not taken are of a step that does not: criteria, whose checks are the tree
	// root's alone (stepConcerns).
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
	// UntoldHeldBack is a member none of the reasons above explains: its holder has not taken a
	// version that concerns it, and OwedNews holds that news back, because the tree lingers or no
	// worker holds the member's phase.
	UntoldHeldBack UntoldReason = "held-back"
)

// MemberNews is what one agent of a step of a member is owed (Agent, as newsAgent reads its run,
// "" for the issue's own record): the items its record has not taken (OwedNews). Tasks is the task
// of each running step of the member whose agent Agent is, in Running's order, which the
// reconcile reads the `serves` of (PlanTask.Serves); nil for the folded record of a member that
// runs no step.
type MemberNews struct {
	Issue string
	Agent claim.Agent
	Phase phase.Phase
	Tasks []string
	Items []NewsItem
}

// NewsItem is one step whose approved version is news to its audience: the step's document, the
// version the audience took (From, nil where the record does not know it, which the reconcile
// reads from Dispatch's review history, and which stays nil while that history cannot be read),
// and the version a person approved now (To).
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

// stepConcerns says whether step concerns issue, a member of tree: spec concerns every member,
// and criteria the tree root alone, since its checks are the root's to prove. It is the one
// statement of that rule, read by what a member is owed and by why it is owed nothing (OwedNews,
// UntoldNotConcerned). Of what concerns a member, the reconcile tells its holder only the changes
// that its task's `serves` cites (the daemon's settlementOf).
func stepConcerns(step DesignStep, issue, tree string) bool {
	return step != DesignStepCriteria || claim.IsTreeRoot(issue, tree)
}

// OwedNews is the one rule for what a tree owes of its approved design. Each agent of a member is
// owed what its own record lacks: the agent of each of the member's running steps, each weighed on
// its own record (newsRecords, ToldRow), and a member that runs no step on every record of its
// agents folded into one (foldedTold). An agent of a member is owed news of a step only when every
// one of these holds:
//
//   - the project requires approval of the step's document (RequiredSteps): `gates.design` names
//     it, or it is the root's Verification document beside a project that requires the spec;
//   - the step's approved version is above the version the agent's record took, or the record
//     does not know that version (DesignTold.Took);
//   - the step concerns the member (stepConcerns): spec concerns every member, and criteria the
//     tree root alone, since its checks are the root's to prove;
//   - the member is in the workflow (InWorkflow), its tree does not linger (Issue.Lingers on the
//     tree's root, as TreeLingers reads it), and its phase has a holder, a phase whose work a role
//     is named for: the role of Legion's own step there (TodaysRole), or at step the role of the
//     open run of a running step there (Issue.RunWorkerAt: the role the plan names): not
//     awaiting_person, verifying, done, held or awaiting_children, which a restart or the return
//     from the children moves back into its phase, and not admitted, the tree's architect's, which
//     comes before any working phase of the member, so its first phase's holder takes its baseline
//     at that phase's start (workflow's Engine.enter);
//   - its pull request has not merged, in whatever phase it stands: merging is the usual case,
//     but a pull request can merge while its issue still stands in reviewing, and merged work
//     never moves back.
//
// A member whose phase has a holder has started its work, so a version the record does not know
// is owed: the holder of work in flight is told what its version cannot be shown to cover. A
// member released after an approval is owed nothing, because its first entry's record is that
// approved version.
//
// Every member none of whose agents is owed anything is named in Untold with the reason its first
// agent's record gives, the first that holds of those UntoldReason lists: what the agent took, then
// the member's own record, then the tree's linger. The linger is read last, so only a member that
// would be owed news with the tree running is named for it (UntoldHeldBack).
//
// The root architect's row is owed on its own rule: while the tree does not linger, each required
// step whose approved version is above the version that row took, or whose version that row does
// not know, whatever its members are owed. So a change to the checks alone on a merged root, which
// owes no member, still reaches the architect.
//
// It is pure, and lives here beside the other rules over the record (Waiting, AtWork), so that
// the store's upgrade test can call it and the daemon, the outbox and the send all read the one
// rule.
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
	steps := RequiredSteps(facts.Steps, facts.Approvals)
	var news TreeNews
	for _, member := range facts.Members {
		var reason UntoldReason
		owed := false
		for _, weighed := range newsRecords(facts.Told, member, facts.Runs) {
			told := weighed.told
			untaken := owedItems(steps, facts.Approvals, told)
			// DeleteFunc rewrites untaken's elements in place, so how many there were is read first.
			owedAll := len(untaken)
			items := slices.DeleteFunc(untaken, func(item NewsItem) bool {
				return !stepConcerns(item.Step, member.Key, member.Tree)
			})
			other := len(items) < owedAll
			owes := len(items) > 0
			if why := untold(member, facts.Runs, facts.Merged[member.Key], lingers, owes, other); why != "" {
				if reason == "" {
					reason = why
				}
				continue
			}
			owed = true
			news.Members = append(news.Members, MemberNews{Issue: member.Key, Agent: weighed.agent, Phase: member.Phase,
				Tasks: weighed.tasks, Items: items})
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
		news.Architect = owedItems(steps, facts.Approvals, architect)
	}
	return news
}

// newsRecord is one record OwedNews weighs a member on (newsRecords): the agent whose news it is
// (MemberNews.Agent), the tasks of its running steps (MemberNews.Tasks) and the record that agent
// is weighed on.
type newsRecord struct {
	agent claim.Agent
	tasks []string
	told  DesignTold
}

// newsRecords is each record OwedNews weighs member on: the own record (ToldRow) of the agent of
// each of member's running steps (Issue.Running, by newsAgent), each agent once, in
// task id order, a held step's and an architect's step's among them, so a member held or in
// accepting is named by the record of the agent of the step it holds; and, for a member that runs
// no step, every holder record of the issue folded into one (foldedTold), under the issue's own
// record's agent (""), which says why it is owed nothing (untold): each credit raised the record of
// the agent it went to, so no one of them holds what the issue took.
func newsRecords(told []DesignTold, member Issue, runs []Run) []newsRecord {
	var records []newsRecord
	for _, step := range member.Running {
		run, open := RunOfStep(runs, member.Key, step)
		agent := newsAgent(step, run, open)
		at := slices.IndexFunc(records, func(weighed newsRecord) bool { return weighed.agent == agent })
		if at < 0 {
			records = append(records, newsRecord{agent: agent, told: ToldRow(told, member.Key, AudienceHolder, agent)})
			at = len(records) - 1
		}
		records[at].tasks = append(records[at].tasks, step.Task)
	}
	if len(records) == 0 {
		return []newsRecord{{told: foldedTold(told, member.Key)}}
	}
	return records
}

// foldedTold is every holder record of issue among told folded into one: each step at the highest
// version any of them took, and a step none of them knows unknown. An issue with no holder record
// folds to the zero row, which knows no version.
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
	}
	return folded
}

// untold is why OwedNews owes member nothing, the first of the reasons that holds (UntoldReason),
// or "" where member is owed news: owes says its holder has not taken some approved version that
// concerns it, and other that it has not taken one that does not concern it. heldBack says the
// tree lingers. Every phase no holder works is named before the last case
// (done, admitted, awaiting_person, held, awaiting_children; admitted is the tree architect's,
// which holds no member's phase), so the role check there, of the role that works the member's
// phase (Issue.RunWorkerAt: the role of its open run there, else of the step its plan names), only
// keeps a phase the record never holds, and a step no role works, from being owed.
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

// owedItems is each of steps whose approved version is news to the audience whose row is told:
// above the version it took, or a version it took that the record does not know. A step with no
// approved version names nothing. Which of them concern a member is its caller's to weigh
// (stepConcerns); every one concerns the root architect.
func owedItems(steps []DesignStep, approvals map[DesignStep]DesignApproval, told DesignTold) []NewsItem {
	var items []NewsItem
	for _, step := range steps {
		approval := approvals[step]
		if approval.ApprovedVersion == nil {
			continue
		}
		item := NewsItem{Step: step, ArtifactID: approval.ArtifactID, To: *approval.ApprovedVersion}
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
