package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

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

// LargestIssueCounts are the INFRA-1196-shaped issue: each kind the census reads
// (e2e/shapes/census.ts's readLargestIssue), and its open asks. Its spec holds
// the requirement, decision, ask (Questions), heading, paragraph and table blocks; its Verification
// document the check blocks; its plan the plan_task blocks. Asks are its asks in every state,
// AnsweredAsks, ResolvedAsks and OpenAsks together, its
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
// largest, its files (uploads of an image), and the layout's floors: its children, the replies to its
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
// below 0, and every rule that the layout (newShapePlan) rests on.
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
	// Only requirements and questions require a paragraph. Decisions hold a code block, so they
	// consume none of the paragraph count, even at ci's floor of requirements plus questions.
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
