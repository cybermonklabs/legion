package main

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// planShapeAsks lays out A's asks, the other open asks, the largest issue's and each copy's.
func planShapeAsks(counts *ShapeCounts, issues []issuePlan, copyIssues []int) ([]askPlan, string) {
	largestCounts := &counts.LargestIssue
	largest := shapeLargestIndex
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
	return askPlans, subjectAsk
}

// planShapeComments lays out A's comments, then the largest issue's and each copy's.
func planShapeComments(counts *ShapeCounts, issues []issuePlan, blockIDs []string, largestSpec int, copyIssues []int) []commentPlan {
	largestCounts := &counts.LargestIssue
	largest := shapeLargestIndex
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
		anchored.AnchorAt = &commentAnchor{Document: largestSpec, Block: fmt.Sprintf("r%d", index%largestCounts.Requirements+1)}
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
	return comments
}

// planShapeMessages lays out the largest issue's messages and each copy's messages and threads.
func planShapeMessages(counts *ShapeCounts, roster []string, copyIssues []int) []messagePlan {
	largestCounts := &counts.LargestIssue
	largest := shapeLargestIndex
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
	return messages
}

// planShapeFiles lays out each copy's uploaded images.
func planShapeFiles(counts *ShapeCounts, copyIssues []int) []shapeFilePlan {
	var files []shapeFilePlan
	// The files: each copy's uploads of one image.
	for position, copy := range counts.Copies.each() {
		for index := range copy.counts.Files {
			name := fmt.Sprintf("figure-%02d.png", index+1)
			files = append(files, shapeFilePlan{
				ID: uuidFor("shape file "+copy.name, index), Issue: copyIssues[position], Name: name,
				Slug: model.ArtifactSlug(name), CreatedAt: shapeFilesStart.Add(time.Duration(len(files)) * time.Second),
			})
		}
	}
	return files
}
