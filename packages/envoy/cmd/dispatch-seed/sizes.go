package main

import (
	"flag"
	"fmt"
	"math"

	"github.com/sjawhar/envoy/internal/contracts"
)

type sizeCounts struct {
	Projects int
	Issues   int
}

const (
	defaultIssueCount = 20_000
	maxSeedProjects   = 999_999
	maxSeedIssues     = defaultIssueCount * int(maxScale)
)

func addSizeFlags(flags *flag.FlagSet) *sizeCounts {
	counts := new(sizeCounts)
	flags.IntVar(&counts.Projects, "projects", 0, "exact project count, 1 to 999999; default 10")
	flags.IntVar(&counts.Issues, "issues", 0, "exact issue count, 1 to 20000000; default 20000 times scale")
	return counts
}

func (counts sizeCounts) refusal(flags *flag.FlagSet) error {
	var err error
	flags.Visit(func(f *flag.Flag) {
		var count, most int
		switch f.Name {
		case "projects":
			count, most = counts.Projects, maxSeedProjects
		case "issues":
			count, most = counts.Issues, maxSeedIssues
		default:
			return
		}
		if err == nil && (count < 1 || count > most) {
			err = fmt.Errorf("--%s must be 1 to %d, not %d", f.Name, most, count)
		}
	})
	return err
}

type sizes struct {
	Scale float64

	inboxReader string

	expertPress       bool
	TotalEvents       int
	DocumentBlocks    int
	DocumentBlockRefs int

	Projects         int
	BigProjectIssues int
	Issues           int
	BlockedBy        int
	HubLinks         int

	Documents            int
	Versions             int
	ManyVersionDocuments int
	LargeDocuments       int

	Asks         int
	AskFollowers int
	Comments     int
	Messages     int
	Events       int
	Sessions     int

	WindowDeliveries           int
	WindowSessions             int
	OldDeliveries              int
	OldSessionWindowDeliveries int

	DocumentMentions int
	CommentMentions  int
	MessageMentions  int
	AskMentions      int

	Components int

	Priorities int
	Advances   int

	LegionIssues          int
	LegionPageIssues      int
	LegionLargeTree       int
	LegionOpenRows        int
	LegionAdmissionBlocks int
	LegionStrayFilings    int
}

const (
	versionBandMin = 1 << 10
	versionBandMax = 20 << 10
	largeBandMin   = 100 << 10
	largeBandMax   = 660 << 10
)

const (
	blocksPerLatestVersion = 20
	paragraphsPerVersion   = 17
	tablesPerVersion       = 2
)

func newSizes(scale float64) sizes {
	return newSizesWithCounts(scale, sizeCounts{})
}

func newSizesWithCounts(scale float64, counts sizeCounts) sizes {
	at := func(full int) int { return scaled(full, scale) }
	s := sizes{
		Scale:                scale,
		Projects:             10,
		BigProjectIssues:     at(8_000),
		Issues:               at(defaultIssueCount),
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
	if counts.Projects != 0 {
		s.Projects = counts.Projects
	}
	if counts.Issues != 0 {
		s.Issues = counts.Issues
		s.BigProjectIssues = max(1, s.Issues*2/5)
	}
	if s.Projects == 1 {
		s.BigProjectIssues = s.Issues
	}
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
	if least := s.ManyVersionDocuments*versionsPerManyVersionDocument + (s.Documents - s.ManyVersionDocuments); s.Versions < least {
		s.Versions = least
	}
	if room := s.BigProjectIssues - 1; room < s.HubLinks {
		s.HubLinks = max(room, 1)
	}
	if s.BlockedBy < s.HubLinks {
		s.BlockedBy = s.HubLinks
	}
	if most := s.Issues * min(s.Priorities, contracts.MaxIssueAdvances); s.Advances > most {
		s.Advances = most
	}
	if s.OldSessionWindowDeliveries < len(deliveryTypes) {
		s.OldSessionWindowDeliveries = len(deliveryTypes)
	}
	if s.WindowDeliveries < s.OldSessionWindowDeliveries {
		s.WindowDeliveries = s.OldSessionWindowDeliveries
	}
	s.Sessions = max(s.Sessions, 3)
	if s.WindowSessions < 2 {
		s.WindowSessions = 2
	}
	s.fitLegionHistory()
	return s
}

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

func validProfile(profile string) bool {
	return profile == "" || profile == expertPressProfile
}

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

func (s sizes) firstIndexedVersion(index, versions int) int {
	if !s.expertPress {
		return versions
	}
	return max(1, versions-1-share(index, s.Documents, scaled(26_165, s.Scale)))
}

const versionsPerManyVersionDocument = 28

func scaled(full int, scale float64) int {
	return max(1, int(math.Round(float64(full)*scale)))
}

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

func share(position, n, total int) int {
	if n <= 0 {
		return 0
	}
	return (position+1)*total/n - position*total/n
}

const (
	legionPageTreeIssues       = 40
	legionClosedTreeIssues     = 10
	observationsPerPageIssue   = 420
	observationsPerClosedIssue = 55
	legionClaimShare           = 94
	runsPerLegionIssue         = 12
	planVersionsPerNode        = 5
	legionSettingsObservations = 1
)

type admissionPageCounts struct {
	Issues, Observations, Runs, PlanNodes int
}

func (s sizes) admissionPage() admissionPageCounts {
	return admissionPageCounts{
		Issues:       s.LegionPageIssues,
		Observations: s.LegionPageIssues * observationsPerPageIssue,
		Runs:         s.LegionPageIssues * runsPerLegionIssue,
		PlanNodes:    plannedIssues(s.LegionPageIssues),
	}
}

func (s sizes) legionObservations() int {
	return s.LegionPageIssues*observationsPerPageIssue +
		(s.LegionIssues-s.LegionPageIssues)*observationsPerClosedIssue +
		s.LegionAdmissionBlocks + legionSettingsObservations
}

func (s sizes) legionPageTrees() int {
	if s.LegionPageIssues == 0 {
		return 0
	}
	return 1 + ceilDiv(s.LegionPageIssues-s.LegionLargeTree, legionPageTreeIssues)
}

func plannedIssues(n int) int {
	return n - n/3
}

func ceilDiv(a, b int) int {
	return (a + b - 1) / b
}
