package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// copyDocumentBlockElements is the weight of each paragraph copyDocumentMarkdown writes:
// three for its paragraph and one for each of its two text nodes (pmdoc.elementWeight).
// e2e/shapes.ts derives the same cap with this weight.
const copyDocumentBlockElements = 5

// copyDocumentBlockCap is the most blocks the document service can seed in a new copy document.
// Its document node weighs zero beyond the blocks, leaving the whole element budget for them.
const copyDocumentBlockCap = contracts.MarkdownDocumentMaxElements / copyDocumentBlockElements

// SubjectIssueCounts are the counts of the subject issue A in a resolved shape.
type SubjectIssueCounts struct {
	Comments   int `json:"comments"`
	Candidates int `json:"candidates"`
	Asks       int `json:"asks"`
	BlockAsks  int `json:"block_asks"`
	SpecBytes  int `json:"spec_bytes"`
}

// ProjectCounts are one project of the shape beside the largest: its issues, and how many of them
// are open.
type ProjectCounts struct {
	Issues     int `json:"issues"`
	OpenIssues int `json:"open_issues"`
}

// LargestIssueCounts are the INFRA-1196-shaped issue: each kind of #4259's LARGEST_SHAPE, as the
// census reads it (e2e/shapes/census.ts's readLargestIssue), and its open asks. Its spec holds
// the requirement, ask (Questions), heading, paragraph and table blocks, and its decisions.md the
// sections its decisions are; its Verification document the check blocks; its plan the plan_task
// blocks. Asks are its asks in every state, AnsweredAsks, ResolvedAsks and OpenAsks together, its
// question blocks' asks among the answered ones. Posts are its comments with no reply_to and no
// anchor, Replies those with a reply_to, and TextComments those with an anchor and no reply_to.
type LargestIssueCounts struct {
	Requirements int `json:"requirements"`
	Decisions    int `json:"decisions"`
	Questions    int `json:"questions"`
	Headings     int `json:"headings"`
	Paragraphs   int `json:"paragraphs"`
	Tables       int `json:"tables"`
	Checks       int `json:"checks"`
	PlanTasks    int `json:"plan_tasks"`
	Children     int `json:"children"`
	Asks         int `json:"asks"`
	AnsweredAsks int `json:"answered_asks"`
	ResolvedAsks int `json:"resolved_asks"`
	Posts        int `json:"posts"`
	Replies      int `json:"replies"`
	TextComments int `json:"text_comments"`
	Messages     int `json:"messages"`
	OpenAsks     int `json:"open_asks"`
}

// CopyCounts are one copy of COPIES of e2e/scale-seed.ts: its comments, asks and messages, its
// documents (its role documents among them), the blocks of all of them together and of its
// largest, its files (uploads of an image), and the floors of R2: its children, the replies to its
// oldest comment (among its comments), the root messages its threads are (beside its messages,
// each from a session of the roster) and its asks that wait on the reader (among its asks).
type CopyCounts struct {
	Comments              int `json:"comments"`
	Asks                  int `json:"asks"`
	Messages              int `json:"messages"`
	Documents             int `json:"documents"`
	DocumentBlocks        int `json:"document_blocks"`
	LargestDocumentBlocks int `json:"largest_document_blocks"`
	Files                 int `json:"files"`
	Children              int `json:"children"`
	Replies               int `json:"replies"`
	Threads               int `json:"threads"`
	WaitingAsks           int `json:"waiting_asks"`
}

// CopiesCounts are the three copies, by the label COPIES of e2e/scale-seed.ts gives each: of
// INFRA-663 (the most comments), INFRA-3149 (the most parts) and INFRA-1098 (the 99th percentile).
type CopiesCounts struct {
	MostComments CopyCounts `json:"most_comments"`
	MostParts    CopyCounts `json:"most_parts"`
	P99Parts     CopyCounts `json:"p99_parts"`
}

// shapeCopy is one copy with the name its counts carry.
type shapeCopy struct {
	name   string
	counts CopyCounts
}

// each is the three copies in their order, the order the shape numbers them in: SHAPE-5, SHAPE-6
// and SHAPE-7.
func (c CopiesCounts) each() []shapeCopy {
	return []shapeCopy{{"most_comments", c.MostComments}, {"most_parts", c.MostParts}, {"p99_parts", c.P99Parts}}
}

// sum is the count count reads of each of the three copies, added up.
func (c CopiesCounts) sum(count func(CopyCounts) int) int {
	total := 0
	for _, copy := range c.each() {
		total += count(copy.counts)
	}
	return total
}

// waiting is the asks of the three copies that wait on the reader.
func (c CopiesCounts) waiting() int {
	return c.sum(func(copy CopyCounts) int { return copy.WaitingAsks })
}

// ShapeCounts are the resolved counts of one named shape, as `bun run shapes:counts` writes them
// (packages/dispatch/e2e/shapes/counts.ts, from the shapes of e2e/shapes.ts): the names of the
// JSON fields are e2e/shapes.ts's, and --counts decodes a file strictly, refusing a field it does
// not name.
//
// The subject issue A is the INFRA-3862-shaped issue. ProjectIssues and ProjectOpenIssues are the
// largest project P's issues and open issues, and OtherProjects each other project's, largest
// first. RosterAgents is the count of session ids the subjects file holds: the roster lives in the
// fake Envoy listener, not in a table of Dispatch. DayEvents are the events of the census's day,
// and EventRate those over its 86,400 seconds, which the seed reads nothing of. Priorities are the
// live priorities, LargestIssue the INFRA-1196-shaped issue and Copies the three copies.
//
// The Inbox: ReaderWaitingAsks is every open ask that waits on the reader, the census's largest
// Inbox, so at least the copies' WaitingAsks, which wait on the reader; the rest of them are
// among OtherOpenAsks, the open asks on no subject issue. InboxOpenAsks is the open asks the
// seeded Inbox read answers: A's asks and block asks, OtherOpenAsks, the copies' WaitingAsks and
// the INFRA-1196-shaped issue's OpenAsks.
type ShapeCounts struct {
	SubjectIssue      SubjectIssueCounts `json:"subject_issue"`
	ProjectIssues     int                `json:"project_issues"`
	RosterAgents      int                `json:"roster_agents"`
	OtherOpenAsks     int                `json:"other_open_asks"`
	ReaderWaitingAsks int                `json:"reader_waiting_asks"`
	InboxOpenAsks     int                `json:"inbox_open_asks"`
	ProjectOpenIssues int                `json:"project_open_issues"`
	OtherProjects     []ProjectCounts    `json:"other_projects"`
	DayEvents         int                `json:"day_events"`
	EventRate         float64            `json:"event_rate"`
	Priorities        int                `json:"priorities"`
	LargestIssue      LargestIssueCounts `json:"largest_issue"`
	Copies            CopiesCounts       `json:"copies"`
}

// countPath is one whole-number count of a shape, by the path its counts file names it under.
type countPath struct {
	path  string
	value int
}

// counts is every whole-number count of c, each by its path, the other projects' included: what
// validate holds to 0 or more and isEmpty to 0. EventRate is no whole number, and is read apart.
func (c ShapeCounts) counts() []countPath {
	subject, largest := c.SubjectIssue, c.LargestIssue
	counts := []countPath{
		{"subject_issue.comments", subject.Comments},
		{"subject_issue.candidates", subject.Candidates},
		{"subject_issue.asks", subject.Asks},
		{"subject_issue.block_asks", subject.BlockAsks},
		{"subject_issue.spec_bytes", subject.SpecBytes},
		{"project_issues", c.ProjectIssues},
		{"roster_agents", c.RosterAgents},
		{"other_open_asks", c.OtherOpenAsks},
		{"reader_waiting_asks", c.ReaderWaitingAsks},
		{"inbox_open_asks", c.InboxOpenAsks},
		{"project_open_issues", c.ProjectOpenIssues},
	}
	for index, project := range c.OtherProjects {
		counts = append(counts,
			countPath{fmt.Sprintf("other_projects[%d].issues", index), project.Issues},
			countPath{fmt.Sprintf("other_projects[%d].open_issues", index), project.OpenIssues})
	}
	counts = append(counts,
		countPath{"day_events", c.DayEvents},
		countPath{"priorities", c.Priorities},
		countPath{"largest_issue.requirements", largest.Requirements},
		countPath{"largest_issue.decisions", largest.Decisions},
		countPath{"largest_issue.questions", largest.Questions},
		countPath{"largest_issue.headings", largest.Headings},
		countPath{"largest_issue.paragraphs", largest.Paragraphs},
		countPath{"largest_issue.tables", largest.Tables},
		countPath{"largest_issue.checks", largest.Checks},
		countPath{"largest_issue.plan_tasks", largest.PlanTasks},
		countPath{"largest_issue.children", largest.Children},
		countPath{"largest_issue.asks", largest.Asks},
		countPath{"largest_issue.answered_asks", largest.AnsweredAsks},
		countPath{"largest_issue.resolved_asks", largest.ResolvedAsks},
		countPath{"largest_issue.posts", largest.Posts},
		countPath{"largest_issue.replies", largest.Replies},
		countPath{"largest_issue.text_comments", largest.TextComments},
		countPath{"largest_issue.messages", largest.Messages},
		countPath{"largest_issue.open_asks", largest.OpenAsks},
	)
	for _, copy := range c.Copies.each() {
		prefix := "copies." + copy.name + "."
		counts = append(counts,
			countPath{prefix + "comments", copy.counts.Comments},
			countPath{prefix + "asks", copy.counts.Asks},
			countPath{prefix + "messages", copy.counts.Messages},
			countPath{prefix + "documents", copy.counts.Documents},
			countPath{prefix + "document_blocks", copy.counts.DocumentBlocks},
			countPath{prefix + "largest_document_blocks", copy.counts.LargestDocumentBlocks},
			countPath{prefix + "files", copy.counts.Files},
			countPath{prefix + "children", copy.counts.Children},
			countPath{prefix + "replies", copy.counts.Replies},
			countPath{prefix + "threads", copy.counts.Threads},
			countPath{prefix + "waiting_asks", copy.counts.WaitingAsks},
		)
	}
	return counts
}

// isEmpty is whether c holds no row: every count 0, no other project and no event rate. The list
// of other projects makes ShapeCounts no comparable type, so each count is read.
func (c ShapeCounts) isEmpty() bool {
	if len(c.OtherProjects) > 0 || c.EventRate != 0 {
		return false
	}
	for _, count := range c.counts() {
		if count.value != 0 {
			return false
		}
	}
	return true
}

// subjectChildren is the children of the INFRA-1196-shaped issue and of the three copies together,
// P's issues from SHAPE-8 on that each of them parents.
func (c ShapeCounts) subjectChildren() int {
	return c.LargestIssue.Children + c.Copies.sum(func(copy CopyCounts) int { return copy.Children })
}

// messages is every message the shape writes: the INFRA-1196-shaped issue's, and each copy's
// census messages and its threads.
func (c ShapeCounts) messages() int {
	total := c.LargestIssue.Messages
	for _, copy := range c.Copies.each() {
		total += copy.counts.Messages + copy.counts.Threads
	}
	return total
}

// validate refuses counts the shape cannot be written from, naming each count it reads: a count
// below 0, and every rule of R2 that the layout (newShapePlan) rests on.
func (c ShapeCounts) validate() error {
	for _, count := range c.counts() {
		if count.value < 0 {
			return fmt.Errorf("%s must be 0 or more, not %d", count.path, count.value)
		}
	}
	if c.EventRate < 0 || math.IsNaN(c.EventRate) || math.IsInf(c.EventRate, 0) {
		return fmt.Errorf("event_rate must be a number of 0 or more, not %v", c.EventRate)
	}
	if c.isEmpty() {
		return nil
	}
	// P's first seven issues are the subject issues, all open, and the children of the four from
	// SHAPE-4 on follow them (newShapePlan).
	if c.ProjectOpenIssues < shapeSubjectIssues {
		return fmt.Errorf("project_open_issues is %d, below the %d open subject issues of %s (%s-1 to %s-%d)",
			c.ProjectOpenIssues, shapeSubjectIssues, shapeProjectKey, shapeProjectKey, shapeProjectKey, shapeSubjectIssues)
	}
	if children := c.subjectChildren(); c.ProjectIssues < shapeSubjectIssues+children {
		return fmt.Errorf("project_issues is %d, below the %d subject issues of %s and the %d children of %s-4 to %s-7 (largest_issue.children and each copy's children)",
			c.ProjectIssues, shapeSubjectIssues, shapeProjectKey, children, shapeProjectKey, shapeProjectKey)
	}
	if c.ProjectOpenIssues > c.ProjectIssues {
		return fmt.Errorf("project_open_issues is %d and project_issues %d", c.ProjectOpenIssues, c.ProjectIssues)
	}
	for index, project := range c.OtherProjects {
		if project.OpenIssues > project.Issues {
			return fmt.Errorf("other_projects[%d].open_issues is %d and other_projects[%d].issues %d", index, project.OpenIssues, index, project.Issues)
		}
	}
	if c.SubjectIssue.Candidates > c.SubjectIssue.Comments {
		return fmt.Errorf("subject_issue.candidates is %d and subject_issue.comments %d", c.SubjectIssue.Candidates, c.SubjectIssue.Comments)
	}
	// The copies' waiting asks wait on the reader, and the reader's other waiting asks are among
	// the other open asks, since A's and the INFRA-1196-shaped issue's wait on bob.
	waiting := c.Copies.waiting()
	if c.ReaderWaitingAsks < waiting {
		return fmt.Errorf("reader_waiting_asks is %d, below the copies' %d waiting_asks, which wait on the reader", c.ReaderWaitingAsks, waiting)
	}
	if onNoCopy := c.ReaderWaitingAsks - waiting; onNoCopy > c.OtherOpenAsks {
		return fmt.Errorf("reader_waiting_asks is %d and other_open_asks %d: the %d of the reader's waiting asks on no copy (reader_waiting_asks less the copies' %d waiting_asks) are among the other open asks",
			c.ReaderWaitingAsks, c.OtherOpenAsks, onNoCopy, waiting)
	}
	if want := c.SubjectIssue.Asks + c.SubjectIssue.BlockAsks + c.OtherOpenAsks + waiting + c.LargestIssue.OpenAsks; c.InboxOpenAsks != want {
		return fmt.Errorf("inbox_open_asks is %d, and the open asks the counts write are %d (subject_issue.asks, subject_issue.block_asks, other_open_asks, the copies' waiting_asks and largest_issue.open_asks)",
			c.InboxOpenAsks, want)
	}
	for _, copy := range c.Copies.each() {
		counts, name := copy.counts, "copies."+copy.name
		if counts.Comments <= counts.Replies {
			return fmt.Errorf("%s.comments is %d and %s.replies %d: the replies answer one of its comments", name, counts.Comments, name, counts.Replies)
		}
		if counts.Asks < counts.WaitingAsks {
			return fmt.Errorf("%s.asks is %d and %s.waiting_asks %d: the waiting asks are among its asks", name, counts.Asks, name, counts.WaitingAsks)
		}
		if counts.LargestDocumentBlocks > copyDocumentBlockCap {
			return fmt.Errorf("%s.largest_document_blocks is %d, above the document cap of %d blocks", name, counts.LargestDocumentBlocks, copyDocumentBlockCap)
		}
		if counts.LargestDocumentBlocks > counts.DocumentBlocks || counts.DocumentBlocks > counts.Documents*counts.LargestDocumentBlocks {
			return fmt.Errorf("%s holds %d documents, %d document_blocks and %d largest_document_blocks: its largest document holds at most its blocks, and its documents hold them with none above its largest",
				name, counts.Documents, counts.DocumentBlocks, counts.LargestDocumentBlocks)
		}
		if counts.Messages+counts.Threads > 0 && c.RosterAgents == 0 {
			return fmt.Errorf("%s holds %d threads and roster_agents is 0: each thread is from a session of the roster", name, counts.Threads)
		}
	}
	largest := c.LargestIssue
	if largest.Questions > largest.AnsweredAsks {
		return fmt.Errorf("largest_issue.questions is %d and largest_issue.answered_asks %d: the questions are among the answered asks", largest.Questions, largest.AnsweredAsks)
	}
	if want := largest.AnsweredAsks + largest.ResolvedAsks + largest.OpenAsks; largest.Asks != want {
		return fmt.Errorf("largest_issue.asks is %d, and largest_issue.answered_asks, resolved_asks and open_asks are %d together", largest.Asks, want)
	}
	if largest.Replies > 0 && largest.Posts == 0 {
		return fmt.Errorf("largest_issue.replies is %d and largest_issue.posts 0: a reply answers a post", largest.Replies)
	}
	if nested := largest.Requirements + largest.Questions; largest.Paragraphs < nested {
		return fmt.Errorf("largest_issue.paragraphs is %d, below the %d paragraphs its largest_issue.requirements (%d) and largest_issue.questions (%d) hold: a requirement block holds its words as a paragraph, and a question block its question",
			largest.Paragraphs, nested, largest.Requirements, largest.Questions)
	}
	if (largest.Checks > 0 || largest.TextComments > 0) && largest.Requirements == 0 {
		return fmt.Errorf("largest_issue.checks is %d, largest_issue.text_comments %d and largest_issue.requirements 0: each check serves a requirement, and each text comment is anchored on one",
			largest.Checks, largest.TextComments)
	}
	if (c.DayEvents > 0 || c.messages() > 0) && c.RosterAgents == 0 {
		return fmt.Errorf("day_events is %d, the messages %d, and roster_agents 0: the day's events are the roster's, and the one session mention names its first session",
			c.DayEvents, c.messages())
	}
	return nil
}

// readShapeCounts reads the resolved counts file at path (decodeShapeCounts).
func readShapeCounts(path string) (ShapeCounts, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ShapeCounts{}, err
	}
	return decodeShapeCounts(raw)
}

// decodeShapeCounts decodes raw, a resolved counts file's bytes, strictly: a field the file holds
// and ShapeCounts does not name, and anything after the one JSON value, is refused. The template
// step decodes the bytes its key digests (templateStep), so the counts it seeds are those it named
// the template by.
func decodeShapeCounts(raw []byte) (ShapeCounts, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var counts ShapeCounts
	if err := decoder.Decode(&counts); err != nil {
		return ShapeCounts{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ShapeCounts{}, errors.New("the counts file holds more than one JSON value")
	}
	if err := counts.validate(); err != nil {
		return ShapeCounts{}, err
	}
	return counts, nil
}

// ShapeSubjects are the rows of a seeded shape that a measurement binds, as --subjects writes them:
// the people, the projects, the issues, A's spec and its question blocks, A's first open ask, A's
// pull request and the card comment's URL, the session ids of the roster, every project with its
// issues, the INFRA-1196-shaped issue, the three copies, the first priority, the day of the
// events and A's spec again as the document a route names. Nothing in it comes from a draw of the
// run: every value is a function of the counts, so two seeds of one counts file write one file,
// except the ask ids of A's block asks, which the document service mints and the file leaves out
// (the blocks' ids name them). At the `empty` shape Empty is true and every other field is empty.
type ShapeSubjects struct {
	Empty bool `json:"empty"`
	// Reader is the person whose pages are measured, and OtherPerson the one the open asks of A
	// wait on.
	Reader      string `json:"reader"`
	OtherPerson string `json:"other_person"`
	// Project is P, whose board is measured; MarkerProject is M, which no measured page shows.
	Project       string `json:"project"`
	MarkerProject string `json:"marker_project"`
	// SubjectIssue is A, SecondIssue is B, a second issue of P, and MarkerIssue the one issue of
	// M.
	SubjectIssue string `json:"subject_issue"`
	SecondIssue  string `json:"second_issue"`
	MarkerIssue  string `json:"marker_issue"`
	// SpecSlug and SpecArtifactID are A's spec; BlockIDs are the ids of its question blocks.
	SpecSlug       string   `json:"spec_slug"`
	SpecArtifactID string   `json:"spec_artifact_id"`
	BlockIDs       []string `json:"block_ids"`
	// SubjectAskID is the first open ask of A, the ask the Inbox's reading pane opens.
	SubjectAskID string `json:"subject_ask_id"`
	// PullRequestURL is the pull request A links to, and GitHubCardURL the URL the one card
	// comment of A holds.
	PullRequestURL string `json:"pull_request_url"`
	GitHubCardURL  string `json:"github_card_url"`
	// RosterSessions are the session ids of the roster, UUIDs, since an agent view refuses any
	// other id.
	RosterSessions []string `json:"roster_sessions"`
	// Projects are every project of the shape with its issues and open issues: P, then each
	// other project in the counts' order, then M.
	Projects []ShapeProject `json:"projects"`
	// LargestIssue is the INFRA-1196-shaped issue, and Copies the key of each copy.
	LargestIssue string        `json:"largest_issue"`
	Copies       ShapeCopyKeys `json:"copies"`
	// PriorityID is the first priority's id, a slug as the default data set's priorities take.
	PriorityID string `json:"priority_id"`
	// EventsDay is the UTC day the day's events are dated in, YYYY-MM-DD.
	EventsDay string `json:"events_day"`
	// DocumentSlug is A's spec, SpecSlug named again for the route table.
	DocumentSlug string `json:"document_slug"`
}

// ShapeProject is one project of the shape, by its key, with its issues and its open issues.
type ShapeProject struct {
	Key        string `json:"key"`
	Issues     int    `json:"issues"`
	OpenIssues int    `json:"open_issues"`
}

// ShapeCopyKeys are the issue keys of the three copies, by the names their counts carry.
type ShapeCopyKeys struct {
	MostComments string `json:"most_comments"`
	MostParts    string `json:"most_parts"`
	P99Parts     string `json:"p99_parts"`
}

const (
	shapeReaderLogin    = "alice"
	shapeOtherLogin     = "bob"
	shapeProjectKey     = "SHAPE"
	shapeMarkerKey      = "MARK"
	shapeProjectRepo    = "acme/widgets"
	shapeMarkerRepo     = "acme/marker"
	shapeSpecSlug       = "spec"
	shapePullRequestURL = "https://github.com/acme/widgets/pull/1"
	shapeGitHubCardURL  = "https://github.com/acme/widgets/issues/42"
	// shapeSpecFiller is the prose of A's spec, the FILLER of question-map-load.e2e.ts.
	shapeSpecFiller = "the ledger and the mirror each keep a clock of their own, and a reader compares the two. "
	// shapeRankWidth makes the ranks of P's issues: a fixed-width key of rank.Alphabet's base-62
	// digits grows with the issue's number, where rank.Between's append grows a key a digit for
	// every 32 issues, which is 2,000 digits at 63,690.
	shapeRankWidth = 6
	// shapeSubjectIssues is P's first issues, which are its subject issues and all open: A
	// (SHAPE-1), B (SHAPE-2), the issue A's second comment cites (SHAPE-3), the INFRA-1196-shaped
	// issue (SHAPE-4) and the three copies (SHAPE-5 to SHAPE-7). The children of the last four
	// follow them, from SHAPE-8 on.
	shapeSubjectIssues = 7
	// shapeLargestIndex is the INFRA-1196-shaped issue's place among P's issues, and
	// shapeFirstCopyIndex the first copy's.
	shapeLargestIndex   = 3
	shapeFirstCopyIndex = 4
	// shapeLargestThread is the replies of the INFRA-1196-shaped issue's first post, the one
	// thread of 20 that #4259 lays out; the other replies go one to a post, in turn.
	shapeLargestThread = 20
	// shapeEventsDay is the day the day's events are dated in: 2026-12-31, the last whole UTC day
	// of seedSpan, which runs from baseTime for 365 days (ids.go).
	shapeEventsDay = "2026-12-31"
)

var (
	shapeReaderActor = model.Actor{Kind: "user", ID: shapeReaderLogin}
	shapeOtherActor  = model.Actor{Kind: "user", ID: shapeOtherLogin}
	// shapeAsker is the session that opens every ask of the shape, as an agent does.
	shapeAsker = model.Actor{Kind: "session", ID: uuidFor("shape asker", 0)}
	// shapeOpenStatuses are the statuses P's open issues take in turn: every status of the
	// lifecycle but done, so the Inbox lists the asks on each.
	shapeOpenStatuses = slices.DeleteFunc(slices.Clone(model.IssueStatuses), func(status string) bool { return status == "done" })
	// shapeEventsDayStart is the start of shapeEventsDay, the last whole day of seedSpan, and
	// shapeEnd the last second before it: every time the seed chooses for a row of the shape
	// other than the day's events falls at or before shapeEnd.
	shapeEventsDayStart = baseTime.Add(seedSpan - 24*time.Hour)
	shapeEnd            = shapeEventsDayStart.Add(-time.Second)
	// shapeCommentsStart, shapeMessagesStart and shapeFilesStart are where the comments, messages
	// and files of the INFRA-1196-shaped issue and of the copies are dated from, a second apart
	// each, after A's comments (an hour plus a minute each from baseTime) and long before shapeEnd.
	shapeCommentsStart = baseTime.Add(7 * 24 * time.Hour)
	shapeMessagesStart = baseTime.Add(21 * 24 * time.Hour)
	shapeFilesStart    = baseTime.Add(28 * 24 * time.Hour)
)

// shapeTimeAt is the instant row n of total rows of a shape is dated: timeAt's spread (spreadAt),
// from baseTime to shapeEnd rather than over the whole of seedSpan, to the second, so every row the
// shape dates by it falls before the day of its events.
func shapeTimeAt(n, total int) time.Time {
	return spreadAt(n, total, shapeEnd.Sub(baseTime))
}

// isLiveSubjectIssue is whether the issue at index of the plan, one of P's, is a subject issue whose
// documents the document service writes: A (SHAPE-1), the INFRA-1196-shaped issue (SHAPE-4) and the
// three copies (SHAPE-5 to SHAPE-7), the last of the subject issues.
func isLiveSubjectIssue(index int) bool {
	return index == 0 || index == shapeLargestIndex || (index >= shapeFirstCopyIndex && index < shapeSubjectIssues)
}

// emptySubjects are the subjects of the `empty` shape: it writes the harness's people alone, so
// there is no row a route parameter names.
func emptySubjects() ShapeSubjects {
	return ShapeSubjects{Empty: true, BlockIDs: []string{}, RosterSessions: []string{}, Projects: []ShapeProject{}}
}

// shapePlan is the rows of a shape and the subjects they make: the plan the default data set's
// writers write (seedPlan), laid out from the counts instead of the sizes, and the rows of the
// shape no writer of the default data set writes.
type shapePlan struct {
	counts   ShapeCounts
	plan     *seedPlan
	subjects ShapeSubjects
	// largestSpec is the INFRA-1196-shaped issue's spec, a document of plan.documents, and
	// questions the ids of its question blocks, whose asks the seed answers.
	largestSpec int
	questions   []string
	// liveDocuments are the documents of plan.documents written through the document service
	// beside A's spec, which is document 0: the INFRA-1196-shaped issue's role documents and every
	// document of the copies.
	liveDocuments []int
	// files are the copies' uploaded images.
	files []shapeFilePlan
}

// shapeFilePlan is one uploaded image of a copy: its artifact's id, the issue it is on, its name
// and slug, and its time.
type shapeFilePlan struct {
	ID        string
	Issue     int
	Name      string
	Slug      string
	CreatedAt time.Time
}

// newShapePlan settles every key, uuid and time of a shape that holds a row.
//
// The projects are P (SHAPE), each other project of the counts (SHAPE2, SHAPE3, … in their order)
// and M (MARK, one issue in triage). P's first seven issues are its subject issues: A (SHAPE-1),
// B (SHAPE-2), the issue A's second comment cites (SHAPE-3), the INFRA-1196-shaped issue
// (SHAPE-4) and the three copies (SHAPE-5 to SHAPE-7, most comments, most parts, p99 parts). Their
// children are P's issues from SHAPE-8 on, the INFRA-1196-shaped issue's first, then each copy's,
// so every parent has a lower number and a lower place in the plan than each of its children and
// stands in the first batch of the issues the writer commits (writeIssues, batchRows). A project's
// open issues are its first by number, and every other issue of it is done. The issues are dated
// from baseTime to shapeEnd in plan order (shapeTimeAt), M last, at shapeEnd, and a done issue is
// closed seedSpan/10 after it opens or at shapeEnd, whichever comes first.
//
// The documents are A's spec, the INFRA-1196-shaped issue's spec, Verification document, plan and,
// where it holds a decision, decisions.md, and every document of each copy, all written through
// the document service; and one primary document of each other issue, written as rows
// (documentPlan.Small).
//
// The asks of A come first, open and waiting on the project's default assignee, bob. The other
// open asks follow, round-robin over P's open issues from SHAPE-2 on, skipping the
// INFRA-1196-shaped issue and the copies, and the first of them, as many as the reader waits on
// beside the copies' waiting asks, are handed to the reader. Then the INFRA-1196-shaped issue's
// asks the default writer writes - its answered asks but its question blocks', which the seed
// answers through the document service, its resolved asks and its open asks, which wait on bob -
// and each copy's, the first waiting_asks of them handed to the reader and the rest answered.
func newShapePlan(counts ShapeCounts) (*shapePlan, error) {
	blockIDs := make([]string, counts.SubjectIssue.BlockAsks)
	for index := range blockIDs {
		blockIDs[index] = fmt.Sprintf("q%d", index+1)
	}
	specText, err := specMarkdown("Subject issue", counts.SubjectIssue.SpecBytes, blockIDs)
	if err != nil {
		return nil, err
	}
	roster := make([]string, counts.RosterAgents)
	for index := range roster {
		roster[index] = uuidFor("shape roster session", index)
	}

	// The projects: P, each other project, M.
	projects := make([]projectPlan, 0, len(counts.OtherProjects)+2)
	projects = append(projects, projectPlan{Key: shapeProjectKey, Name: "Shape project", Repo: shapeProjectRepo, OwnRepo: shapeProjectRepo, Issues: counts.ProjectIssues})
	for index, other := range counts.OtherProjects {
		key := fmt.Sprintf("%s%d", shapeProjectKey, index+2)
		repo := "acme/" + strings.ToLower(key)
		projects = append(projects, projectPlan{Key: key, Name: fmt.Sprintf("Shape project %d", index+2), Repo: repo, OwnRepo: repo, Issues: other.Issues})
	}
	projects = append(projects, projectPlan{Key: shapeMarkerKey, Name: "Marker project", Repo: shapeMarkerRepo, OwnRepo: shapeMarkerRepo, Issues: 1})
	total := 0
	for _, project := range projects {
		total += project.Issues
	}

	// The issues, project by project, each parent before its children.
	issues := make([]issuePlan, 0, total)
	addIssue := func(project, number, parent int, open bool) {
		index := len(issues)
		issue := issuePlan{
			Key: fmt.Sprintf("%s-%d", projects[project].Key, number), Project: project, Number: number,
			Parent: parent, Depth: 1, Rank: shapeRank(number),
			Status:    shapeOpenStatuses[(number-1)%len(shapeOpenStatuses)],
			CreatedAt: shapeTimeAt(index, total), Primary: -1,
		}
		if parent >= 0 {
			issue.Depth = issues[parent].Depth + 1
			issues[parent].Children++
		}
		if !open {
			issue.Status = "done"
			closedAt := issue.CreatedAt.Add(seedSpan / 10)
			if closedAt.After(shapeEnd) {
				closedAt = shapeEnd
			}
			issue.ClosedAt = &closedAt
		}
		issues = append(issues, issue)
	}
	parents := make([]int, counts.ProjectIssues)
	for index := range parents {
		parents[index] = -1
	}
	// The children of the INFRA-1196-shaped issue, then each copy's in the order of each(), which
	// is the order of their places from shapeLargestIndex on.
	children := []int{counts.LargestIssue.Children}
	for _, copy := range counts.Copies.each() {
		children = append(children, copy.counts.Children)
	}
	next := shapeSubjectIssues
	for position, count := range children {
		for range count {
			parents[next] = shapeLargestIndex + position
			next++
		}
	}
	projects[0].FirstIssue = 0
	for number := 1; number <= counts.ProjectIssues; number++ {
		addIssue(0, number, parents[number-1], number <= counts.ProjectOpenIssues)
	}
	for index, other := range counts.OtherProjects {
		projects[index+1].FirstIssue = len(issues)
		for number := 1; number <= other.Issues; number++ {
			addIssue(index+1, number, -1, number <= other.OpenIssues)
		}
	}
	marker := len(projects) - 1
	projects[marker].FirstIssue = len(issues)
	addIssue(marker, 1, -1, true)
	issues[len(issues)-1].Status = model.IssueStatusTriage

	subject, markerKey := issues[0].Key, issues[len(issues)-1].Key
	second := issues[1].Key
	largest := shapeLargestIndex
	copyIssues := []int{shapeFirstCopyIndex, shapeFirstCopyIndex + 1, shapeFirstCopyIndex + 2}

	// The documents: the live ones first, A's spec at 0, then one primary document of each other
	// issue, written as rows.
	documents := make([]documentPlan, 0, total+16)
	addDocument := func(issue int, slug string, primary bool, live *liveSpecPlan) int {
		index := len(documents)
		key := issues[issue].Key
		documents = append(documents, documentPlan{
			ID: uuidFor("shape artifact", index), Issue: issue, Project: issues[issue].Project, Slug: slug,
			RefKey: key + "/" + slug, Versions: 1, Primary: primary, Chain: -1, LiveSpec: live, Small: live == nil,
		})
		if primary {
			issues[issue].Primary = index
		}
		return index
	}
	specID := uuidFor("shape artifact", 0)
	addDocument(0, shapeSpecSlug, true, &liveSpecPlan{Actor: shapeReaderActor, Markdown: specText, Name: "spec.md"})

	shape := &shapePlan{counts: counts}
	largestCounts := counts.LargestIssue
	questions := make([]string, largestCounts.Questions)
	for index := range questions {
		questions[index] = fmt.Sprintf("lq%d", index+1)
	}
	shape.questions = questions
	shape.largestSpec = addDocument(largest, shapeSpecSlug, true, &liveSpecPlan{
		Actor: shapeReaderActor, Markdown: largestSpecMarkdown(largestCounts, questions), Name: "spec.md",
		Blocks: largestCounts.Requirements + largestCounts.Questions + largestCounts.Headings +
			largestCounts.Paragraphs + largestCounts.Tables,
	})
	shape.liveDocuments = append(shape.liveDocuments, shape.largestSpec,
		addDocument(largest, model.RoleDocumentSlugs[model.ArtifactRoleVerification], false, &liveSpecPlan{
			Actor: shapeReaderActor, Markdown: largestVerificationMarkdown(issues[largest].Key, largestCounts),
			Name: "verification.md", Role: model.ArtifactRoleVerification, Blocks: 2 * largestCounts.Checks,
		}),
		addDocument(largest, model.RoleDocumentSlugs[model.ArtifactRolePlan], false, &liveSpecPlan{
			Actor: shapeReaderActor, Markdown: largestPlanMarkdown(largestCounts),
			Name: "plan.md", Role: model.ArtifactRolePlan, Blocks: 2 * largestCounts.PlanTasks,
		}))
	if largestCounts.Decisions > 0 {
		shape.liveDocuments = append(shape.liveDocuments,
			addDocument(largest, model.RoleDocumentSlugs[model.ArtifactRoleDecisions], false, &liveSpecPlan{
				Actor: shapeReaderActor, Markdown: largestDecisionsMarkdown(largestCounts),
				Name: "decisions.md", Role: model.ArtifactRoleDecisions, Blocks: 2 * largestCounts.Decisions,
			}))
	}
	for position, copy := range counts.Copies.each() {
		issue := copyIssues[position]
		for number, blocks := range copyDocumentBlocks(copy.counts) {
			name, role, primary := copyDocumentName(number)
			slug := model.ArtifactSlug(name)
			if primary {
				slug = shapeSpecSlug
			}
			shape.liveDocuments = append(shape.liveDocuments, addDocument(issue, slug, primary, &liveSpecPlan{
				Actor: shapeReaderActor, Markdown: copyDocumentMarkdown(number+1, blocks), Name: name, Role: role, Blocks: blocks,
			}))
		}
	}
	for index := range issues {
		if isLiveSubjectIssue(index) {
			continue
		}
		addDocument(index, shapeSpecSlug, true, nil)
	}

	// The asks, each dated a minute after the one before it.
	askPlans := make([]askPlan, 0, counts.SubjectIssue.Asks+counts.OtherOpenAsks+largestCounts.Asks+
		counts.Copies.sum(func(copy CopyCounts) int { return copy.Asks }))
	subjectAsk := ""
	ask := func(id string, issue int, question, state string, handed bool) askPlan {
		plan := askPlan{
			ID: id, Issue: issue, Document: -1, BlockDoc: -1, Options: 2, State: state,
			CreatedAt: baseTime.Add(time.Duration(len(askPlans)+1) * time.Minute),
			Author:    &shapeAsker, Question: question,
		}
		if handed {
			plan.AskedOf, plan.AskedOfBy = shapeReaderLogin, shapeOtherLogin
		}
		if state != "open" {
			plan.Closer = &shapeOtherActor
		}
		return plan
	}
	for index := range counts.SubjectIssue.Asks {
		id := uuidFor("shape subject ask", index)
		if index == 0 {
			subjectAsk = id
		}
		askPlans = append(askPlans, ask(id, 0,
			fmt.Sprintf("Subject question %d: which path settles this work?", index+1), "open", false))
	}
	// P's open issues from SHAPE-2 on, but the INFRA-1196-shaped issue and the copies.
	holders := []int{1, 2}
	for index := shapeSubjectIssues; index < counts.ProjectOpenIssues; index++ {
		holders = append(holders, index)
	}
	handed := counts.ReaderWaitingAsks - counts.Copies.waiting()
	for index := range counts.OtherOpenAsks {
		issue := holders[index%len(holders)]
		askPlans = append(askPlans, ask(uuidFor("shape other ask", index), issue,
			fmt.Sprintf("Project question %d on %s: ready to proceed?", index+1, issues[issue].Key), "open", index < handed))
	}
	largestStates := []struct {
		state string
		count int
	}{
		{"answered", largestCounts.AnsweredAsks - largestCounts.Questions},
		{"resolved", largestCounts.ResolvedAsks},
		{"open", largestCounts.OpenAsks},
	}
	written := 0
	for _, each := range largestStates {
		for range each.count {
			askPlans = append(askPlans, ask(uuidFor("shape largest ask", written), largest,
				fmt.Sprintf("Largest question %d: which part goes first?", written+1), each.state, false))
			written++
		}
	}
	for position, copy := range counts.Copies.each() {
		issue := copyIssues[position]
		for index := range copy.counts.Asks {
			state := "answered"
			if index < copy.counts.WaitingAsks {
				state = "open"
			}
			askPlans = append(askPlans, ask(uuidFor("shape copy ask "+copy.name, index), issue,
				fmt.Sprintf("Which way does part %d of the copy go?", index+1), state, index < copy.counts.WaitingAsks))
		}
	}

	// A's comments alternate alice and bob. `candidates` of them hold a `#` candidate, in the
	// rule of question-map-load.e2e.ts's commentBody. The first of the others holds a GitHub issue
	// URL and nothing else, which the issue page draws as a card, and the second cites P's third
	// issue, so the issue page reads that issue's summary as it loads. No comment cites B, so the
	// measure's comment.created, which cites B, adds a reference the page did not hold.
	companion := issues[2].Key
	comments := make([]commentPlan, 0, counts.SubjectIssue.Comments+largestCounts.Posts+largestCounts.Replies+largestCounts.TextComments+
		counts.Copies.sum(func(copy CopyCounts) int { return copy.Comments }))
	others := 0
	for index := range counts.SubjectIssue.Comments {
		author := &shapeReaderActor
		if index%2 == 1 {
			author = &shapeOtherActor
		}
		body, candidate := shapeCommentBody(counts.SubjectIssue.Comments, counts.SubjectIssue.Candidates, blockIDs, index)
		if !candidate {
			switch others {
			case 0:
				body = shapeGitHubCardURL
			case 1:
				body = fmt.Sprintf("See %s for the companion issue.", companion)
			}
			others++
		}
		comments = append(comments, commentPlan{
			ID: uuidFor("shape comment", index), Issue: 0, Document: -1, ReplyTo: -1, Ask: -1, RepliesTo: -1,
			CreatedAt: baseTime.Add(time.Hour + time.Duration(index)*time.Minute), MentionTo: -1,
			Author: author, Body: body, ResolveMentions: true,
		})
	}
	// The comments of the INFRA-1196-shaped issue and of the copies, each a second after the one
	// before it, alice and bob in turn.
	comment := func(space string, number, issue int, body string, replyTo int) commentPlan {
		author := &shapeReaderActor
		if len(comments)%2 == 1 {
			author = &shapeOtherActor
		}
		return commentPlan{
			ID: uuidFor(space, number), Issue: issue, Document: -1, ReplyTo: replyTo, Ask: -1, RepliesTo: -1,
			CreatedAt: shapeCommentsStart.Add(time.Duration(len(comments)-counts.SubjectIssue.Comments) * time.Second),
			MentionTo: -1, Author: author, Body: body,
		}
	}
	firstPost := len(comments)
	for index := range largestCounts.Posts {
		comments = append(comments, comment("shape largest post", index, largest, fmt.Sprintf("Post %d on the largest issue.", index+1), -1))
	}
	for index := range largestCounts.TextComments {
		anchored := comment("shape largest text comment", index, largest, fmt.Sprintf("Note %d on a requirement of the spec.", index+1), -1)
		anchored.AnchorAt = &commentAnchor{Document: shape.largestSpec, Block: fmt.Sprintf("r%d", index%largestCounts.Requirements+1)}
		comments = append(comments, anchored)
	}
	for index := range largestCounts.Replies {
		post := 0
		if index >= shapeLargestThread && largestCounts.Posts > 1 {
			post = 1 + (index-shapeLargestThread)%(largestCounts.Posts-1)
		}
		comments = append(comments, comment("shape largest reply", index, largest, fmt.Sprintf("Reply %d on the largest issue.", index+1), firstPost+post))
	}
	for position, copy := range counts.Copies.each() {
		issue, oldest := copyIssues[position], len(comments)
		space := "shape copy comment " + copy.name
		for index := range copy.counts.Comments - copy.counts.Replies {
			comments = append(comments, comment(space, index, issue, fmt.Sprintf("Comment %d on the copy.", index+1), -1))
		}
		for index := range copy.counts.Replies {
			number := copy.counts.Comments - copy.counts.Replies + index
			comments = append(comments, comment(space, number, issue, fmt.Sprintf("Reply %d to the oldest comment of the copy.", index+1), oldest))
		}
	}

	// The messages: the INFRA-1196-shaped issue's, alice and bob in turn, and each copy's census
	// messages, alice's, then its threads, each a root message from a session of the roster.
	messages := make([]messagePlan, 0, counts.messages())
	message := func(issue int, author *model.Actor) messagePlan {
		index := len(messages)
		return messagePlan{
			ID: uuidFor("shape message", index), Issue: issue, InReplyTo: -1, RepliesTo: -1, Blocks: 2,
			CreatedAt: shapeMessagesStart.Add(time.Duration(index) * time.Second), MentionTo: -1, Author: author,
		}
	}
	for index := range largestCounts.Messages {
		author := &shapeReaderActor
		if index%2 == 1 {
			author = &shapeOtherActor
		}
		messages = append(messages, message(largest, author))
	}
	threads := 0
	for position, copy := range counts.Copies.each() {
		issue := copyIssues[position]
		for range copy.counts.Messages {
			messages = append(messages, message(issue, &shapeReaderActor))
		}
		for range copy.counts.Threads {
			session := model.Actor{Kind: "session", ID: roster[threads%len(roster)]}
			messages = append(messages, message(issue, &session))
			threads++
		}
	}

	// The files: each copy's uploads of one image.
	for position, copy := range counts.Copies.each() {
		for index := range copy.counts.Files {
			name := fmt.Sprintf("figure-%02d.png", index+1)
			shape.files = append(shape.files, shapeFilePlan{
				ID: uuidFor("shape file "+copy.name, index), Issue: copyIssues[position], Name: name,
				Slug: model.ArtifactSlug(name), CreatedAt: shapeFilesStart.Add(time.Duration(len(shape.files)) * time.Second),
			})
		}
	}

	shapeProjects := make([]ShapeProject, 0, len(projects))
	shapeProjects = append(shapeProjects, ShapeProject{Key: shapeProjectKey, Issues: counts.ProjectIssues, OpenIssues: counts.ProjectOpenIssues})
	for index, other := range counts.OtherProjects {
		shapeProjects = append(shapeProjects, ShapeProject{Key: projects[index+1].Key, Issues: other.Issues, OpenIssues: other.OpenIssues})
	}
	shapeProjects = append(shapeProjects, ShapeProject{Key: shapeMarkerKey, Issues: 1, OpenIssues: 1})
	priorityID := ""
	if counts.Priorities > 0 {
		priorityID = priorityIDOf(0)
	}

	shape.plan = &seedPlan{
		vocabulary: newVocabulary(), random: newRandom(), hub: -1, shapeDates: true,
		projects: projects, issues: issues, documents: documents, asks: askPlans, comments: comments,
		messages: messages, sessions: roster,
	}
	shape.subjects = ShapeSubjects{
		Reader: shapeReaderLogin, OtherPerson: shapeOtherLogin,
		Project: shapeProjectKey, MarkerProject: shapeMarkerKey,
		SubjectIssue: subject, SecondIssue: second, MarkerIssue: markerKey,
		SpecSlug: shapeSpecSlug, SpecArtifactID: specID, BlockIDs: blockIDs,
		SubjectAskID:   subjectAsk,
		PullRequestURL: shapePullRequestURL, GitHubCardURL: shapeGitHubCardURL,
		RosterSessions: roster,
		Projects:       shapeProjects,
		LargestIssue:   issues[largest].Key,
		Copies: ShapeCopyKeys{
			MostComments: issues[copyIssues[0]].Key, MostParts: issues[copyIssues[1]].Key, P99Parts: issues[copyIssues[2]].Key,
		},
		PriorityID:   priorityID,
		EventsDay:    shapeEventsDay,
		DocumentSlug: shapeSpecSlug,
	}
	return shape, nil
}

// shapeRank is the rank of issue number n of a project: shapeRankWidth base-62 digits, so the
// ranks sort as the numbers do and stay short at any count.
func shapeRank(n int) string {
	var digits [shapeRankWidth]byte
	for position := shapeRankWidth - 1; position >= 0; position-- {
		digits[position] = rank.Alphabet[n%len(rank.Alphabet)]
		n /= len(rank.Alphabet)
	}
	return string(digits[:])
}

// specMarkdown is the spec of the subject issue: `size` bytes of markdown, a heading, prose, and
// the question blocks blockIDs, the `specOf` of question-map-load.e2e.ts. The prose writes no `#`
// and no word shaped like an issue key, so the spec cites nothing. At 0 bytes it is the question
// blocks alone.
func specMarkdown(title string, size int, blockIDs []string) (string, error) {
	head := "# " + title + "\n\n"
	asks := make([]string, len(blockIDs))
	for index, id := range blockIDs {
		asks[index] = questionBlock(id, fmt.Sprintf("Which way does %s settle?", id))
	}
	tail := strings.Join(asks, "\n")
	if size == 0 {
		return tail, nil
	}
	room := size - len(head) - len(tail) - 2
	if room < 1 {
		return "", fmt.Errorf("spec_bytes is %d, too few for a heading and %d question blocks", size, len(blockIDs))
	}
	filler := strings.TrimRight(strings.Repeat(shapeSpecFiller, 3), " ")
	var prose strings.Builder
	for number := 1; prose.Len() < room; number++ {
		fmt.Fprintf(&prose, "Paragraph %d: %s\n\n", number, filler)
	}
	body := strings.TrimRight(prose.String()[:room], " \n")
	body += strings.Repeat(".", room-len(body))
	spec := head + body + "\n\n" + tail
	if len(spec) != size {
		return "", fmt.Errorf("the spec is %d bytes, not %d", len(spec), size)
	}
	return spec, nil
}

// questionBlock is the question block id of a spec, asking question with the two options Yes and
// No, as question-map-load.e2e.ts's specOf writes one.
func questionBlock(id, question string) string {
	return fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s\n\n- Yes\n- No\n:::\n", id, question)
}

// largestSpecMarkdown is the INFRA-1196-shaped issue's spec: each of its headings opens a part,
// and the parts share its plain paragraphs, its requirements (r1, r2, …), its tables and its
// questions (the question blocks questions names, each a question that offers no option) as
// evenly as they can, in that order within a part; with no heading, those blocks stand alone.
//
// Its paragraphs are every paragraph block the document service reads in it (docs.Service.Blocks,
// which `include=blocks` and the census read): a requirement block holds its words as a
// paragraph, its content being `paragraph+`, and a question block holds its question as one, so
// paragraphs less requirements and questions are plain paragraphs, which validate holds to 0 or
// more. A heading and a table add no paragraph block, a table being one block however many rows
// and cells it holds. Its decisions are no block of it but the sections of its decisions.md
// (largestDecisionsMarkdown): this build reads a `decision` block and refuses to write one. The
// text writes no `#` and no word shaped like an issue key, so the spec cites nothing.
func largestSpecMarkdown(counts LargestIssueCounts, questions []string) string {
	var blocks []string
	parts := counts.Headings
	plain := counts.Paragraphs - counts.Requirements - counts.Questions
	requirement, paragraph, table, question := 0, 0, 0, 0
	for part := range max(parts, 1) {
		if parts > 0 {
			blocks = append(blocks, fmt.Sprintf("## Part %d\n", part+1))
		}
		inPart := func(total int) int {
			if parts == 0 {
				return total
			}
			return share(part, parts, total)
		}
		for range inPart(plain) {
			paragraph++
			blocks = append(blocks, fmt.Sprintf("Paragraph %d: %s\n", paragraph, strings.TrimRight(shapeSpecFiller, " ")))
		}
		for range inPart(counts.Requirements) {
			requirement++
			blocks = append(blocks, fmt.Sprintf(":::requirement{#r%d}\nRequirement %d: the reader sees the page within its bound.\n:::\n", requirement, requirement))
		}
		for range inPart(counts.Tables) {
			table++
			blocks = append(blocks, fmt.Sprintf("| Table %d | Value |\n| --- | --- |\n| ledger | mirror |\n", table))
		}
		for range inPart(counts.Questions) {
			blocks = append(blocks, fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\nWhich way does question %d settle?\n:::\n",
				questions[question], question+1))
			question++
		}
	}
	return strings.Join(blocks, "\n")
}

// largestDecisionsMarkdown is the INFRA-1196-shaped issue's decisions.md: one `##` section for each
// of its decisions, a heading naming the choice and a paragraph giving the reason, as the
// Decisions view reads a decision (api/decisions.go). The census counts these sections among the
// issue's decisions beside its spec's decision blocks (census.ts's readLargestIssue).
func largestDecisionsMarkdown(counts LargestIssueCounts) string {
	sections := make([]string, counts.Decisions)
	for index := range sections {
		sections[index] = fmt.Sprintf("## Decision %d: the ledger keeps its own clock\n\nThe mirror reads the ledger's clock, so the ledger keeps it.\n", index+1)
	}
	return strings.Join(sections, "\n")
}

// largestCheckServes is how many requirements check n (from 0) of the INFRA-1196-shaped issue
// serves: one to seven, in turn, as #4259's shape does, and never more than the spec holds.
func largestCheckServes(n, requirements int) int {
	return min(1+n%7, requirements)
}

// largestVerificationMarkdown is the INFRA-1196-shaped issue's Verification document: its checks
// (c1, c2, …), check n serving largestCheckServes of the spec's requirements from requirement n
// on, in turn.
func largestVerificationMarkdown(key string, counts LargestIssueCounts) string {
	blocks := make([]string, counts.Checks)
	for index := range blocks {
		serves := make([]string, largestCheckServes(index, counts.Requirements))
		for at := range serves {
			serves[at] = fmt.Sprintf("dispatch://%s/spec#b-%s", key, text.EncodeBlockID(fmt.Sprintf("r%d", (index+at)%counts.Requirements+1)))
		}
		blocks[index] = fmt.Sprintf(":::check{#c%d serves=%q surface=\"cli\" run=\"go test ./cmd/dispatch-seed\"}\nCheck %d holds at the shape's counts.\n:::\n",
			index+1, strings.Join(serves, " "), index+1)
	}
	return strings.Join(blocks, "\n")
}

// largestPlanMarkdown is the INFRA-1196-shaped issue's plan: its plan tasks (t1, t2, …).
func largestPlanMarkdown(counts LargestIssueCounts) string {
	blocks := make([]string, counts.PlanTasks)
	for index := range blocks {
		blocks[index] = fmt.Sprintf(":::plan_task{#t%d steps=\"implementer reviewer\"}\nTask %d: write the part.\n:::\n", index+1, index+1)
	}
	return strings.Join(blocks, "\n")
}

// copyDocumentBlocks is the blocks each document of copy holds, in its order: its last document
// holds largest_document_blocks, and the others share the rest of document_blocks as evenly as
// they can, the earlier ones taking the remainder, so a document can hold none (validate holds
// the rest to at most largest_document_blocks a document).
func copyDocumentBlocks(copy CopyCounts) []int {
	if copy.Documents == 0 {
		return nil
	}
	blocks := make([]int, copy.Documents)
	blocks[copy.Documents-1] = copy.LargestDocumentBlocks
	rest, others := copy.DocumentBlocks-copy.LargestDocumentBlocks, copy.Documents-1
	for index := range others {
		blocks[index] = rest / others
		if index < rest%others {
			blocks[index]++
		}
	}
	return blocks
}

// copyDocumentName is the name of document number (from 0) of a copy, the role it plays and
// whether it is the copy's spec: its spec, its Verification document and its plan, as many as it
// holds, in that order, then the records scale-seed.ts names `record-NN.md`.
func copyDocumentName(number int) (string, string, bool) {
	switch number {
	case 0:
		return "spec.md", "", true
	case 1:
		return "verification.md", model.ArtifactRoleVerification, false
	case 2:
		return "plan.md", model.ArtifactRolePlan, false
	}
	return fmt.Sprintf("record-%02d.md", number-2), "", false
}

// copyDocumentMarkdown is document number of a copy holding blocks blocks, each a one-sentence
// paragraph, as scale-seed.ts's generatedDocument writes one; with no block it is empty.
func copyDocumentMarkdown(number, blocks int) string {
	if blocks == 0 {
		return ""
	}
	paragraphs := make([]string, blocks)
	for index := range paragraphs {
		paragraphs[index] = fmt.Sprintf("Paragraph %d of record %d of the copy.", index+1, number)
	}
	return strings.Join(paragraphs, "\n\n") + "\n"
}

// shapeCommentBody is the body of comment `index` of `total`, `candidates` of which hold a `#`
// candidate, and whether this one does: the `commentBody` of question-map-load.e2e.ts. The
// candidates alternate between a question block of A's spec and an issue number, which names
// nothing.
func shapeCommentBody(total, candidates int, blockIDs []string, index int) (string, bool) {
	before, through := index*candidates/total, (index+1)*candidates/total
	switch {
	case through == before:
		return fmt.Sprintf("Note %d: the ledger and the mirror agree on this one.", index), false
	case before%2 == 0 && len(blockIDs) > 0:
		return fmt.Sprintf("Note %d: see #%s for the decision.", index, blockIDs[before/2%len(blockIDs)]), true
	default:
		return fmt.Sprintf("Note %d: the fix landed in #%d.", index, 6224+before), true
	}
}

// writeJSONFile writes v as indented JSON to path, where path names a file; what names the file in
// an error (the subjects file, the hand-off file).
func writeJSONFile(path, what string, v any) error {
	if path == "" {
		return nil
	}
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", what, err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", what, err)
	}
	return nil
}
