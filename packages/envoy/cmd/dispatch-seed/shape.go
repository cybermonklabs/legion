package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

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
	// thread of 20; the other replies go one to a post, in turn.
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
// The documents are A's spec, the INFRA-1196-shaped issue's spec (its decisions included),
// Verification document and plan, and every document of each copy, all written through the
// document service; and one primary document of each other issue, written as rows (documentPlan.Small).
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
			largestCounts.Paragraphs + largestCounts.Tables + 2*largestCounts.Decisions,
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
				CopyNumber: number + 1,
			}))
		}
	}
	for index := range issues {
		if isLiveSubjectIssue(index) {
			continue
		}
		addDocument(index, shapeSpecSlug, true, nil)
	}
	for index := range documents {
		document := &documents[index]
		document.CreatedAt = shapeTimeAt(index, len(documents))
		if document.LiveSpec == nil && document.Primary && document.Issue >= 0 {
			document.CreatedAt = issues[document.Issue].CreatedAt
		}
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
		vocabulary: newVocabulary(), random: newRandom(), hub: -1, span: shapeEnd.Sub(baseTime),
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
