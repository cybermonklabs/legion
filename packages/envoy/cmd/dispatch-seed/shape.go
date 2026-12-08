package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

// SubjectIssueCounts are the counts of the subject issue A in a resolved shape.
type SubjectIssueCounts struct {
	Comments   int `json:"comments"`
	Candidates int `json:"candidates"`
	Asks       int `json:"asks"`
	BlockAsks  int `json:"block_asks"`
	SpecBytes  int `json:"spec_bytes"`
}

// ShapeCounts are the resolved counts of one named shape, as `bun run shapes:counts` writes them
// (packages/dispatch/e2e/shapes/counts.ts, from the shapes of e2e/shapes.ts): the names of the
// JSON fields are e2e/shapes.ts's, and --counts decodes a file strictly, refusing a field it does
// not name. ReaderWaitingAsks is how many of the OtherOpenAsks are handed to the reader, so at
// most OtherOpenAsks. InboxOpenAsks is the open asks the seeded Inbox read answers: A's asks and
// block asks and OtherOpenAsks. RosterAgents is the count of session ids the subjects file holds:
// the roster lives in the fake Envoy listener, not in a table of Dispatch.
type ShapeCounts struct {
	SubjectIssue      SubjectIssueCounts `json:"subject_issue"`
	ProjectIssues     int                `json:"project_issues"`
	RosterAgents      int                `json:"roster_agents"`
	OtherOpenAsks     int                `json:"other_open_asks"`
	ReaderWaitingAsks int                `json:"reader_waiting_asks"`
	InboxOpenAsks     int                `json:"inbox_open_asks"`
}

// ShapeSubjects are the rows of a seeded shape that a measurement binds, as --subjects writes them:
// the people, the projects, the issues, A's spec and its question blocks, A's first open ask, A's
// pull request and the card comment's URL, and the session ids of the roster. Nothing in it comes
// from a draw of the run: every value is a function of the counts, so two seeds of one counts file
// write one file, except the ask ids of A's block asks, which the document service mints and the
// file leaves out (the blocks' ids name them). At the `empty` shape Empty is true and every other
// field is empty.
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
)

var (
	shapeReaderActor = model.Actor{Kind: "user", ID: shapeReaderLogin}
	shapeOtherActor  = model.Actor{Kind: "user", ID: shapeOtherLogin}
	// shapeAsker is the session that opens every open ask of the shape, as an agent does.
	shapeAsker = model.Actor{Kind: "session", ID: uuidFor("shape asker", 0)}
	// shapeOpenStatuses are the statuses P's issues take in turn: every status of the lifecycle
	// but done, so every issue is open and the Inbox lists the asks on it.
	shapeOpenStatuses = slices.DeleteFunc(slices.Clone(model.IssueStatuses), func(status string) bool { return status == "done" })
)

func (c ShapeCounts) isEmpty() bool { return c == ShapeCounts{} }

// validate refuses counts the shape cannot be written from.
func (c ShapeCounts) validate() error {
	for name, value := range map[string]int{
		"subject_issue.comments":   c.SubjectIssue.Comments,
		"subject_issue.candidates": c.SubjectIssue.Candidates,
		"subject_issue.asks":       c.SubjectIssue.Asks,
		"subject_issue.block_asks": c.SubjectIssue.BlockAsks,
		"subject_issue.spec_bytes": c.SubjectIssue.SpecBytes,
		"project_issues":           c.ProjectIssues,
		"roster_agents":            c.RosterAgents,
		"other_open_asks":          c.OtherOpenAsks,
		"reader_waiting_asks":      c.ReaderWaitingAsks,
		"inbox_open_asks":          c.InboxOpenAsks,
	} {
		if value < 0 {
			return fmt.Errorf("%s must be 0 or more, not %d", name, value)
		}
	}
	if c.isEmpty() {
		return nil
	}
	if c.ProjectIssues < 1 {
		return fmt.Errorf("project_issues must be at least 1 in a shape that holds a row, not %d", c.ProjectIssues)
	}
	if c.OtherOpenAsks > 0 && c.ProjectIssues < 2 {
		return fmt.Errorf("other_open_asks is %d and project_issues %d: the other open asks are on other issues of the project", c.OtherOpenAsks, c.ProjectIssues)
	}
	if c.SubjectIssue.Candidates > c.SubjectIssue.Comments {
		return fmt.Errorf("subject_issue.candidates is %d and subject_issue.comments %d", c.SubjectIssue.Candidates, c.SubjectIssue.Comments)
	}
	// The reader is handed other issues' asks alone: A's wait on bob (newShapePlan).
	if c.ReaderWaitingAsks > c.OtherOpenAsks {
		return fmt.Errorf("reader_waiting_asks is %d and other_open_asks %d: the asks handed to the reader are the other open asks, since A's wait on bob", c.ReaderWaitingAsks, c.OtherOpenAsks)
	}
	if want := c.SubjectIssue.Asks + c.SubjectIssue.BlockAsks + c.OtherOpenAsks; c.InboxOpenAsks != want {
		return fmt.Errorf("inbox_open_asks is %d, and the open asks the counts write are %d (subject_issue.asks, subject_issue.block_asks and other_open_asks)", c.InboxOpenAsks, want)
	}
	return nil
}

// readShapeCounts reads the resolved counts file at path. It decodes strictly: a field the file
// holds and ShapeCounts does not name, and anything after the one JSON value, is refused.
func readShapeCounts(path string) (ShapeCounts, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ShapeCounts{}, err
	}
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

// emptySubjects are the subjects of the `empty` shape: it writes no row, so there is none to name.
func emptySubjects() ShapeSubjects {
	return ShapeSubjects{Empty: true, BlockIDs: []string{}, RosterSessions: []string{}}
}

// shapePlan is the rows of a shape and the subjects they make: the plan the default data set's
// writers write (seedPlan), laid out from the counts instead of the sizes.
type shapePlan struct {
	counts   ShapeCounts
	plan     *seedPlan
	subjects ShapeSubjects
}

// newShapePlan settles every key, uuid and time of a shape that holds a row: project P with its
// issues, A the first of them and B the second, project M with its one issue, A's spec (written
// through the document service), the open asks, and A's comments. The asks of A come first,
// waiting on the project's default assignee, bob; the other open asks are on the issues of P
// after A, one on each in turn, and the first reader_waiting_asks of them are handed to the
// reader.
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

	projects := []projectPlan{
		{Key: shapeProjectKey, Name: "Shape project", Repo: shapeProjectRepo, OwnRepo: shapeProjectRepo, Issues: counts.ProjectIssues},
		{Key: shapeMarkerKey, Name: "Marker project", Repo: shapeMarkerRepo, OwnRepo: shapeMarkerRepo, FirstIssue: counts.ProjectIssues, Issues: 1},
	}
	total := counts.ProjectIssues + 1
	issues := make([]issuePlan, 0, total)
	for number := 1; number <= counts.ProjectIssues; number++ {
		index := number - 1
		issues = append(issues, issuePlan{
			Key: fmt.Sprintf("%s-%d", shapeProjectKey, number), Project: 0, Number: number,
			Parent: -1, Depth: 1, Rank: shapeRank(number),
			Status:    shapeOpenStatuses[index%len(shapeOpenStatuses)],
			CreatedAt: timeAt(index, total), Primary: -1,
		})
	}
	issues[0].Primary = 0
	issues = append(issues, issuePlan{
		Key: fmt.Sprintf("%s-1", shapeMarkerKey), Project: 1, Number: 1, Parent: -1, Depth: 1, Rank: shapeRank(1),
		Status: model.IssueStatusTriage, CreatedAt: timeAt(counts.ProjectIssues, total), Primary: -1,
	})
	subject, marker := issues[0].Key, issues[len(issues)-1].Key
	second := ""
	if counts.ProjectIssues >= 2 {
		second = issues[1].Key
	}

	specID := uuidFor("shape artifact", 0)
	documentPlans := []documentPlan{{
		ID: specID, Issue: 0, Project: 0, Slug: shapeSpecSlug, RefKey: subject + "/" + shapeSpecSlug,
		Versions: 1, Primary: true, Chain: -1,
		LiveSpec: &liveSpecPlan{Actor: shapeReaderActor, Markdown: specText},
	}}

	// The reader is handed the other issues' asks alone (validate holds reader_waiting_asks to
	// other_open_asks), so A's asks keep waiting on bob.
	askPlans := make([]askPlan, 0, counts.SubjectIssue.Asks+counts.OtherOpenAsks)
	subjectAsk := ""
	open := func(id string, issue, number int, question string, handed bool) askPlan {
		ask := askPlan{
			ID: id, Issue: issue, Document: -1, BlockDoc: -1, Options: 2, State: "open",
			CreatedAt: baseTime.Add(time.Duration(number+1) * time.Minute),
			Author:    &shapeAsker, Question: question,
		}
		if handed {
			ask.AskedOf, ask.AskedOfBy = shapeReaderLogin, shapeOtherLogin
		}
		return ask
	}
	for index := range counts.SubjectIssue.Asks {
		id := uuidFor("shape subject ask", index)
		if index == 0 {
			subjectAsk = id
		}
		askPlans = append(askPlans, open(id, 0, index,
			fmt.Sprintf("Subject question %d: which path settles this work?", index+1), false))
	}
	for index := range counts.OtherOpenAsks {
		issue := 1 + index%(counts.ProjectIssues-1)
		askPlans = append(askPlans, open(uuidFor("shape other ask", index), issue, counts.SubjectIssue.Asks+index,
			fmt.Sprintf("Project question %d on %s: ready to proceed?", index+1, issues[issue].Key), index < counts.ReaderWaitingAsks))
	}

	// A's comments alternate alice and bob. `candidates` of them hold a `#` candidate, in the
	// rule of question-map-load.e2e.ts's commentBody. The first of the others holds a GitHub issue
	// URL and nothing else, which the issue page draws as a card, and the second cites P's third
	// issue, or B where P has no third, so the issue page reads that issue's summary as it loads.
	// Where P has a third issue no comment cites B, so the measure's comment.created, which cites
	// B, adds a reference the page did not hold.
	companion := second
	if counts.ProjectIssues > 2 {
		companion = issues[2].Key
	}
	comments := make([]commentPlan, 0, counts.SubjectIssue.Comments)
	others := 0
	for index := range counts.SubjectIssue.Comments {
		author := &shapeReaderActor
		if index%2 == 1 {
			author = &shapeOtherActor
		}
		body, candidate := shapeCommentBody(counts.SubjectIssue.Comments, counts.SubjectIssue.Candidates, blockIDs, index)
		if !candidate {
			switch {
			case others == 0:
				body = shapeGitHubCardURL
			case others == 1 && companion != "":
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

	return &shapePlan{
		counts: counts,
		plan: &seedPlan{
			vocabulary: newVocabulary(), random: newRandom(), hub: -1,
			projects: projects, issues: issues, documents: documentPlans, asks: askPlans, comments: comments,
		},
		subjects: ShapeSubjects{
			Reader: shapeReaderLogin, OtherPerson: shapeOtherLogin,
			Project: shapeProjectKey, MarkerProject: shapeMarkerKey,
			SubjectIssue: subject, SecondIssue: second, MarkerIssue: marker,
			SpecSlug: shapeSpecSlug, SpecArtifactID: specID, BlockIDs: blockIDs,
			SubjectAskID:   subjectAsk,
			PullRequestURL: shapePullRequestURL, GitHubCardURL: shapeGitHubCardURL,
			RosterSessions: roster,
		},
	}, nil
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
		asks[index] = fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\nWhich way does %s settle?\n\n- Yes\n- No\n:::\n", id, id)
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

// writeSubjectsFile writes subjects as JSON to path, where path names a file.
func writeSubjectsFile(path string, subjects ShapeSubjects) error {
	if path == "" {
		return nil
	}
	encoded, err := json.MarshalIndent(subjects, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the subjects: %w", err)
	}
	if err := os.WriteFile(path, append(encoded, '\n'), 0o600); err != nil {
		return fmt.Errorf("write the subjects file: %w", err)
	}
	return nil
}
