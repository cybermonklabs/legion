package main

import (
	"errors"
	"math"

	"github.com/sjawhar/envoy/internal/contracts"
)

// sizes is how many rows of each kind one run writes. Every figure is the parent spec's Decision
// "Test database sizes" (ten times production) multiplied by Scale, except where the comment on
// the field names another source. A figure never falls below one, so the shape survives the small
// scale the CI test runs at: a data set with no message has no message arm of the graph.
type sizes struct {
	Scale float64

	// These budgets apply only to expert-press. Events remains the filler budget once the
	// actual delivery plan is known. DocumentBlockRefs includes repeats in different blocks.
	expertPress       bool
	TotalEvents       int
	DocumentBlocks    int
	DocumentBlockRefs int

	// Projects is fixed at every scale. It is a shape, not a row count: the spec's "one project
	// with 8,000 of the 20,000 issues" is a statement about the share of one project in ten, and
	// a scale that rounded ten projects down to one would hold no such share and would leave the
	// per-project term statistics with one row to build.
	Projects int
	// BigProjectIssues is the one project of 8,000 issues; the rest are spread over the others.
	BigProjectIssues int
	Issues           int
	// BlockedBy is the 19,800 blocked_by links. HubLinks of them are the heavily linked issue's.
	BlockedBy int
	// HubLinks is the children and the blockers of the one heavily linked issue. 99 of each is
	// the subject sjawhar/legion#2177 measured, so a before-and-after is comparable with its
	// table; it overrides the spec's cap of 30 children for that one issue. A scaled project too
	// small to hold 99 children gets as many as it has issues to spare.
	HubLinks int

	// Documents is the 40,000 `artifacts`, every one a `doc`; Versions the 200,000
	// `artifact_versions` over them. Each issue has a primary document and the rest are extra
	// documents of an issue or of a project.
	Documents int
	Versions  int
	// ManyVersionDocuments have 28 versions each; LargeDocuments have a latest version of
	// LargeVersionMin to LargeVersionMax bytes. The plan's Decision "The large documents are
	// large only at their latest version" holds every other version of them to the ordinary band:
	// the other reading is about 4 GB of markdown, which does not fit the disk.
	ManyVersionDocuments int
	LargeDocuments       int

	Asks         int
	AskFollowers int
	Comments     int
	Messages     int
	Events       int
	Sessions     int

	// WindowDeliveries is the events of a person's words the seed delivers to sessions inside
	// the agents' answers window (writeDeliveries), one item each. 2,000 is the order of the
	// 1,817 buffer reads a call that production's answers read made over its window, so a read of
	// every delivery in the window reads the order of what production's read reads.
	WindowDeliveries int
	// WindowSessions is the sessions those deliveries reach beside the old session: the order of
	// the 383 to 406 sessions that read the answers route in three minutes of production.
	WindowSessions int
	// OldDeliveries is the deliveries to the old session over the 60 days that end four days
	// before the window starts (planDeliveries), and OldSessionWindowDeliveries its deliveries
	// inside the window. Neither is production's: they make the one session whose many
	// deliveries before the window the answers read must not read, and give that session a read
	// of its own in the window.
	OldDeliveries              int
	OldSessionWindowDeliveries int

	// Mentions is the 100,000 rows of `refs`, and BlockMentions the 50,000 rows spread over
	// `block_refs`, `comment_block_refs` and `message_block_refs`. Every mention a document, a
	// comment or a message writes lies inside one of its blocks, so it writes a row of both
	// tables, and that is what makes the first figure twice the second. An ask's question is a
	// part of it, so an ask's mentions write a row of `ask_block_refs` too, a fourth table the
	// spec's second figure does not count.
	DocumentMentions int
	CommentMentions  int
	MessageMentions  int
	AskMentions      int

	// Components is the components of each project, over one architecture snapshot each.
	Components int

	// Priorities is the live priorities the deployment holds, and Advances the `advances`
	// relations issues of every project state on them. The parent spec names neither: the
	// priority landed after it (INFRA-2947), so these two figures are this command's own.
	//
	// Priorities is fixed at every scale, as Projects is. It is a shape and not a row count: a
	// priority is a goal a person writes and reads on one page rather than a row the work
	// grows, a deployment holds a couple of dozen of them however much work hangs under them,
	// and the measurement corpus the api package builds for the same read holds twenty
	// (api/priority_speed_seed_test.go). A scale that rounded them to one would leave the one
	// order with nothing to sort and the parked fault with one priority to group by.
	//
	// Advances scales with the work: a tenth of the issues state a relation of their own, two
	// priorities each (advancesPerIssue), and every issue below one of them inherits what it
	// states, which is what gives the inheritance walk something to carry and leaves the rest of
	// the corpus advancing nothing.
	Priorities int
	Advances   int

	// The Legion history of the big project (write_legion.go), at the shape production INFRA
	// held per issue Legion worked on, every count of rows times Scale. These figures are
	// production's own, not ten times it as the rest of this struct is: the Legion facts
	// consumer's admission page of INFRA is the subject they are sized for, and its four counts
	// are the bar a measurement on this data set must reach (admissionPage).
	//
	// LegionIssues is the issues of the big project that carry Legion phase work, 3,423 as INFRA
	// held stored rows: the last LegionIssues of the project's issues, so no issue of the rest has
	// a parent among them (planIssues writes each issue after its parent) and the trees a scope
	// walk reaches from one of them hold none of the rest (newLegionPlan).
	LegionIssues int
	// LegionPageIssues is how many of them stand in the trees that hold an open stored row: the
	// admission page of the project, every open row with every issue of its tree. LegionLargeTree
	// is the one large tree among those trees; the rest of the page is trees of
	// legionPageTreeIssues, and the issues outside the page trees are trees of
	// legionClosedTreeIssues, all of them closed.
	LegionPageIssues int
	LegionLargeTree  int
	// LegionOpenRows is the stored rows with no close, 822 of the 3,423 (24%), as INFRA held 806 of
	// its 3,423: every page tree's root, and the rest spread over the page.
	LegionOpenRows int
	// LegionAdmissionBlocks is the admission-block observations the daemon's moves of its waiting
	// line wrote under the empty issue key (legion.AdmissionKey).
	LegionAdmissionBlocks int
	// LegionStrayFilings is the issues outside Legion's trees that a Legion session filed: each
	// is an issue of the big project before the worked ones, filed by the tester of an open row.
	LegionStrayFilings int
}

// versionBandBytes is the markdown size band of an ordinary document version, and
// largeVersionBytes the band of the latest version of each of the 400 large documents. Both are
// the spec's Decision "Test database sizes".
const (
	versionBandMin = 1 << 10
	versionBandMax = 20 << 10
	largeBandMin   = 100 << 10
	largeBandMax   = 660 << 10
)

// blocksPerLatestVersion is the identified blocks the latest version of every document holds: a
// heading, seventeen paragraphs and two tables, which is the twenty blocks the spec gives with
// the tenth of them tables it asks for. A table is one block however many rows it holds: only a
// block the renderer writes through its block path carries an offset, and a table's rows and its
// cells are written inside it (renderVersion).
const (
	blocksPerLatestVersion = 20
	paragraphsPerVersion   = 17
	tablesPerVersion       = 2
)

// newSizes is the data set at scale, every count rounded to the nearest row and held at one.
func newSizes(scale float64) sizes {
	at := func(full int) int { return scaled(full, scale) }
	s := sizes{
		Scale:                scale,
		Projects:             10,
		BigProjectIssues:     at(8_000),
		Issues:               at(20_000),
		BlockedBy:            at(19_800),
		HubLinks:             99,
		Documents:            at(40_000),
		Versions:             at(200_000),
		ManyVersionDocuments: at(4_000),
		LargeDocuments:       at(400),
		Asks:                 at(80_000),
		AskFollowers:         at(80_000),
		Comments:             at(370_000),
		Messages:             at(60_000),
		Events:               at(1_250_000),
		Sessions:             at(2_000),
		DocumentMentions:     at(25_000),
		CommentMentions:      at(20_000),
		MessageMentions:      at(5_000),
		AskMentions:          at(50_000),
		Components:           at(200),
		Priorities:           20,
		Advances:             at(4_000),

		WindowDeliveries:           at(2_000),
		WindowSessions:             at(400),
		OldDeliveries:              at(10_000),
		OldSessionWindowDeliveries: at(20),

		LegionIssues:          at(3_423),
		LegionPageIssues:      at(2_240),
		LegionLargeTree:       at(560),
		LegionOpenRows:        at(822),
		LegionAdmissionBlocks: at(1_200),
		LegionStrayFilings:    at(1_000),
	}
	// Each issue owns a primary document, so the extra documents are what is left; and a scale
	// that leaves fewer documents than issues still gives every issue its primary one.
	if s.Documents < s.Issues {
		s.Documents = s.Issues
	}
	if s.BigProjectIssues > s.Issues {
		s.BigProjectIssues = s.Issues
	}
	if s.ManyVersionDocuments > s.Documents {
		s.ManyVersionDocuments = s.Documents
	}
	if s.LargeDocuments > s.Documents {
		s.LargeDocuments = s.Documents
	}
	// A document has at least one version, and the documents with 28 need theirs.
	if least := s.ManyVersionDocuments*versionsPerManyVersionDocument + (s.Documents - s.ManyVersionDocuments); s.Versions < least {
		s.Versions = least
	}
	// The hub cannot have more children or more blockers than the big project has other issues.
	if room := s.BigProjectIssues - 1; room < s.HubLinks {
		s.HubLinks = max(room, 1)
	}
	if s.BlockedBy < s.HubLinks {
		s.BlockedBy = s.HubLinks
	}
	// Every relation is a distinct (issue, priority) pair and an issue states at most
	// contracts.MaxIssueAdvances of them, which a write of the relation holds it to, so a scale
	// whose issues cannot hold the whole figure takes as many pairs as they have.
	if most := s.Issues * min(s.Priorities, contracts.MaxIssueAdvances); s.Advances > most {
		s.Advances = most
	}
	// The old session's first deliveries in the window take the five types in turn
	// (planDeliveries), so its own read lists every kind of item at any scale, and the window
	// holds them. The answers read's three subjects are three sessions: the old one and two of
	// the others.
	if s.OldSessionWindowDeliveries < len(deliveryTypes) {
		s.OldSessionWindowDeliveries = len(deliveryTypes)
	}
	if s.WindowDeliveries < s.OldSessionWindowDeliveries {
		s.WindowDeliveries = s.OldSessionWindowDeliveries
	}
	if s.WindowSessions < 2 {
		s.WindowSessions = 2
	}
	s.fitLegionHistory()
	return s
}

// fitLegionHistory holds the Legion history to the big project: Legion works the tail of the big
// project and never its hub, whose children are all the rest of it at a small scale. A page holds
// at most the worked issues, and each of its trees holds an open row, its root's, so the open rows
// are at least the page's trees and at most its issues. A stray filing files an issue of the big
// project Legion did not work, one each, and its filer is an open row. Each constructor calls it
// after it has set BigProjectIssues.
func (s *sizes) fitLegionHistory() {
	s.LegionIssues = max(0, min(s.LegionIssues, s.BigProjectIssues-1))
	s.LegionPageIssues = min(s.LegionPageIssues, s.LegionIssues)
	s.LegionLargeTree = min(s.LegionLargeTree, s.LegionPageIssues)
	s.LegionOpenRows = min(max(s.LegionOpenRows, s.legionPageTrees()), s.LegionPageIssues)
	s.LegionStrayFilings = min(s.LegionStrayFilings, s.BigProjectIssues-s.LegionIssues)
	if s.LegionOpenRows == 0 {
		s.LegionStrayFilings = 0
	}
}

const expertPressProfile = "expert-press"

const (
	expertPressBlocksCensus   = 4_460_000
	expertPressVersionsCensus = 602_385
)

// profileSizes is the data set of profile at scale: the default corpus (newSizes) where profile
// is empty, and the expert-press profile's (newExpertPressSizes). It refuses any other profile.
// The seed and its search plan both take their sizes here.
func profileSizes(profile string, scale float64) (sizes, error) {
	switch profile {
	case "":
		return newSizes(scale), nil
	case expertPressProfile:
		return newExpertPressSizes(scale), nil
	}
	return sizes{}, errors.New("profile must be empty or expert-press")
}

// newExpertPressSizes uses the aggregate census, not the old search fixture's proportions.
// Both profiles reuse the same planners for projects, links, and delivery spans.
func newExpertPressSizes(scale float64) sizes {
	s := newSizes(scale)
	at := func(full int) int { return scaled(full, scale) }
	s.expertPress = true
	s.Issues = at(16_371)
	s.BigProjectIssues = min(at(6_548), s.Issues)
	s.HubLinks = min(s.HubLinks, s.BigProjectIssues-1)
	s.Advances = min(s.Advances, s.Issues*min(s.Priorities, contracts.MaxIssueAdvances))
	s.Documents = at(110_090)
	s.ManyVersionDocuments = int(math.Round(4_000 * scale))
	s.Versions = max(at(expertPressVersionsCensus), s.Documents+s.ManyVersionDocuments*(versionsPerManyVersionDocument-1))
	s.Asks = at(11_804)
	s.Comments = at(210_709)
	s.Messages = at(34_551)
	s.DocumentMentions = at(900_000)
	s.AskMentions = at(10_000)
	s.CommentMentions = at(65_000)
	s.MessageMentions = at(16_423)
	s.DocumentBlockRefs = at(1_303_188)
	s.DocumentBlocks = max(at(expertPressBlocksCensus), s.Documents*blocksPerLatestVersion+s.DocumentBlockRefs)
	s.TotalEvents = at(1_671_455)
	s.fitLegionHistory()
	return s
}

// A historical render reuses the latest layout (with different prose and without citations).
// Index the penultimate version and, for about 24% of documents, the one before it. This adds
// about 5.52M block texts at scale 1 without turning all 602,385 versions into full index writes.
func (s sizes) firstIndexedVersion(index, versions int) int {
	if !s.expertPress {
		return versions
	}
	return max(1, versions-1-share(index, s.Documents, scaled(26_165, s.Scale)))
}

// versionsPerManyVersionDocument is the 28 versions the spec gives 4,000 of the documents. It
// does not scale: it is the shape of one document, not a count of rows.
const versionsPerManyVersionDocument = 28

// scaled is full at scale, rounded to the nearest row and never below one: a count rounded to
// zero would empty an arm of the graph the measurements read.
func scaled(full int, scale float64) int {
	return max(1, int(math.Round(float64(full)*scale)))
}

// versions is how many versions document index holds: 28 for the first ManyVersionDocuments, and
// the rest of the budget shared evenly over the others, the lower-numbered documents taking the
// remainder, so the total is exactly Versions at every scale.
func (s sizes) versions(index int) int {
	if index < s.ManyVersionDocuments {
		return versionsPerManyVersionDocument
	}
	rest := s.Versions - s.ManyVersionDocuments*versionsPerManyVersionDocument
	others := s.Documents - s.ManyVersionDocuments
	if others <= 0 {
		return versionsPerManyVersionDocument
	}
	position := index - s.ManyVersionDocuments
	return share(position, others, rest)
}

// share is how many of total the item at position of n items takes, so the shares over every
// position sum to exactly total and differ by at most one: the whole-number split a count that
// must hit its figure exactly needs.
func share(position, n, total int) int {
	if n <= 0 {
		return 0
	}
	return (position+1)*total/n - position*total/n
}

// The shape of the Legion history (write_legion.go) per issue and per tree, at every scale: each
// is a fact of one issue or one tree, not a count of rows.
const (
	// legionPageTreeIssues is the most issues a tree of the page holds beside the large one, and
	// legionClosedTreeIssues the most a tree outside the page holds.
	legionPageTreeIssues   = 40
	legionClosedTreeIssues = 10
	// observationsPerPageIssue is the observations of each issue of the page, and
	// observationsPerClosedIssue of each worked issue outside it: on production the trees of the
	// open rows held 936,594 of INFRA's 1,007,969 observations (93%), so an issue of the page
	// holds many and an issue outside it few. At the sizes of newSizes(1) the two average 294 an
	// issue, INFRA's 1,007,969 over its 3,423.
	observationsPerPageIssue   = 420
	observationsPerClosedIssue = 55
	// legionClaimShare is the percentage of an issue's observations that are its roles' claim
	// states, as about 94% of INFRA's are; the rest are its phase, slot, tree and wait.
	legionClaimShare = 94
	// runsPerLegionIssue is the step nodes (runs) of each worked issue, legionRuns, as INFRA held
	// 25,626 runs over the 2,207 issues of its admission page.
	runsPerLegionIssue = 12
	// planVersionsPerNode is the versions of each plan node, each one write of a `tasks` and a
	// `version` value tuple at one moment.
	planVersionsPerNode = 5
	// legionSettingsObservations is the observations of the daemon's settings, under the empty
	// issue key beside the admission blocks.
	legionSettingsObservations = 1
)

// admissionPageCounts is what the Legion facts consumer reads for an admission page of the big
// project: the issues of every open stored row's tree (metrics.ReadIssues widens the open rows
// to whole trees, its treeScopeKeys), their observations, their runs and their plan nodes.
type admissionPageCounts struct {
	Issues, Observations, Runs, PlanNodes int
}

// admissionPage is the admission page the Legion history lays out at these sizes, by
// arithmetic: the page trees are LegionPageIssues issues, each with observationsPerPageIssue
// observations and runsPerLegionIssue runs, two in three of them with a plan node
// (plannedIssues). The issues outside the page stand in trees with no open row, and no issue
// Legion did not work has a parent among the worked ones (LegionIssues), so a scope walk from
// an open row reaches the page and nothing else. newLegionPlan lays the trees out by these
// figures, and the seed's tests hold the arithmetic to that plan and to a seeded database.
func (s sizes) admissionPage() admissionPageCounts {
	return admissionPageCounts{
		Issues:       s.LegionPageIssues,
		Observations: s.LegionPageIssues * observationsPerPageIssue,
		Runs:         s.LegionPageIssues * runsPerLegionIssue,
		PlanNodes:    plannedIssues(s.LegionPageIssues),
	}
}

// legionObservations is every observation of the big project: its worked issues', its admission
// blocks and its settings.
func (s sizes) legionObservations() int {
	return s.LegionPageIssues*observationsPerPageIssue +
		(s.LegionIssues-s.LegionPageIssues)*observationsPerClosedIssue +
		s.LegionAdmissionBlocks + legionSettingsObservations
}

// legionPageTrees is how many trees the page holds: the large one, and the rest of the page in
// trees of legionPageTreeIssues.
func (s sizes) legionPageTrees() int {
	if s.LegionPageIssues == 0 {
		return 0
	}
	return 1 + ceilDiv(s.LegionPageIssues-s.LegionLargeTree, legionPageTreeIssues)
}

// plannedIssues is how many of n issues laid out in a row carry a plan node: every issue but the
// third of each three (legionPlan.planned), so n less n/3.
func plannedIssues(n int) int {
	return n - n/3
}

// ceilDiv is a divided by b, rounded up.
func ceilDiv(a, b int) int {
	return (a + b - 1) / b
}
