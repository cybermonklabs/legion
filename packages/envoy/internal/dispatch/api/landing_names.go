// landing_names.go holds the landing's parts that name what a page draws by reference: the
// summaries of the issues and the project documents a page's texts cite (landingCited), which
// every page that draws stored texts carries, and the members the new issue page's names reads
// would read of what its outline and its Dashboard name (landingReferenceTargets), which the issue
// page carries. Both are read once the parts whose texts and addresses they read have answered,
// each through the loader of the route it stands in for, so a page drawn from the landing sends no
// names read for what it carries, in either load (dispatch://INFRA-6276/comment/795ed313-9730-4cb7-a957-16902b433d96
// and dispatch://INFRA-6276/comment/8e4c0e7b-0df8-46f2-b1b1-76bb80c80cd2).
package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// landingCitedMax is how many summaries one landing's cited part carries: issues and project
// documents together, the page's own issue first.
//
// Each summary is read through its route's own loader as a database part of its own (one
// statement for a project document, two for an issue), and those parts take landingPartsAtOnce
// places like every part, after the parts whose texts they read. So the bound is what one page's
// citations may add to its landing: 64 summaries are 16 groups of four reads. A page that cites
// more is the rare one - the Conversation of e2e/refetch-budget.e2e.ts cites 50 issues in one
// message, which this holds whole - and its client reads each target past the bound from its
// route, as it reads every target a landing does not carry.
const landingCitedMax = 64

// landingReferenceTargetsMax is how many members the issue page's reference_targets part carries.
// It is the cap of the batched read those members stand in for (referenceTargetsMax, whose own
// comment gives the measurement it is set above: the 247 distinct references of the issue the new
// issue page was designed on and its four largest documents), since the part reads them in one
// read of that route's own: a set past it is one that read could not take in one request either.
// An address past the bound is read by the client as today.
const landingReferenceTargetsMax = referenceTargetsMax

// landingThreadReadsMax is how many of the issue's unread threads the thread_reads part reads
// through their own routes, newest first, as GET /api/v1/me/replies lists them. Dashboard draws
// WAITING_STEP (5) of its items at a time (web/src/features/dashboard/WaitingList.tsx), and the
// threads among the first five it draws are the newest of the threads it draws, so ten hold every
// thread its first step can draw and as many again for the rows it leaves out (a daemon's thread,
// an ask it draws as a question). Each is its route's whole read; a thread past the bound is read
// by Dashboard from its route, as it reads one the landing left out.
const landingThreadReadsMax = 10

// landingCited is the summaries of what a page's texts cite, each the body of that target's own
// summary route, which the dashboard draws a reference by (issueSummaryQuery and
// documentSummaryQuery in web/src/api/queries.ts). A target the summary route answers not-found
// for, or whose read failed, is left out, and the page reads it from its route; so is one past
// landingCitedMax.
type landingCited struct {
	// Issues is GET /api/v1/issues/{key}/summary of each issue a text cites - by its key, its
	// spec or a document of it - and of the issue page's own issue.
	Issues []landingCitedIssue `json:"issues"`
	// Documents is GET /api/v1/projects/{project}/artifacts/{slug}/summary of each project
	// document a text cites.
	Documents []landingCitedDocument `json:"documents"`
}

// landingCitedIssue is one issue's summary under the key its citation writes, which is the key
// the route's path takes.
type landingCitedIssue struct {
	Key     string       `json:"key"`
	Summary issueSummary `json:"summary"`
}

// landingCitedDocument is one project document's summary under the project and the slug its
// citation writes, which are the ones the route's path takes.
type landingCitedDocument struct {
	Project string          `json:"project"`
	Slug    string          `json:"slug"`
	Summary documentSummary `json:"summary"`
}

// landingReferenceTargets is what GET /api/v1/reference-targets?ref=<ref>&cites=1 answers for one
// address: its member first, then a member for each address the words of that member's block cite
// (citedTargets).
type landingReferenceTargets struct {
	Ref     string                  `json:"ref"`
	Targets []model.ReferenceTarget `json:"targets"`
}

// landingThreadReads is each of the issue's unread threads (landingIssuePage.Threads) whose own
// route no other part of the issue page answers, read through that route's loader: an ask's thread
// as GET /api/v1/asks/{id} reads it and a comment thread as GET /api/v1/comments/{id} does. A
// message thread is no member here: GET /api/v1/issues/{key}/messages/{id} answers the entry of
// the issue's messages (Messages) whose root it names, both through hydrateMessageThreads.
type landingThreadReads struct {
	// Asks is GET /api/v1/asks/{id} of each ask thread.
	Asks []askRead `json:"asks"`
	// Comments is GET /api/v1/comments/{id} of each comment thread.
	Comments []commentRead `json:"comments"`
}

// landingCitations gathers what the texts a landing's parts carry cite, read by the server's own
// reading of a citation (citedAddresses), each address once in the order the texts first cite it:
// the issues and the project documents, which landingCited carries the summaries of, and every
// other address a reference-targets read can name - a block, an ask, a comment, a message, a
// component - which the issue page's reference_targets part carries the members of. A party's
// mention and an address the grammar does not read are no citation here. It is filled on the
// request's goroutine, once the parts holding the texts have answered.
type landingCitations struct {
	server    *server
	issues    []string
	documents []landingCitedDocument
	others    []string
	seen      map[string]struct{}
	err       error
}

// newLandingCitations is no citation yet, read with server's origins.
func (s *server) newLandingCitations() *landingCitations {
	return &landingCitations{server: s, seen: map[string]struct{}{}}
}

// issue adds key as a target whose summary is carried, whatever text cites it: the issue page
// adds its own issue, which its outline names.
func (c *landingCitations) issue(key string) {
	if _, held := c.seen["issue:"+key]; held || key == "" {
		return
	}
	c.seen["issue:"+key] = struct{}{}
	c.issues = append(c.issues, key)
}

// cite adds what words cite.
func (c *landingCitations) cite(words string) {
	if words == "" || c.err != nil {
		return
	}
	addresses, err := c.server.citedAddresses(words)
	if err != nil {
		c.err = err
		return
	}
	for _, address := range addresses {
		if _, held := c.seen[address]; held {
			continue
		}
		c.seen[address] = struct{}{}
		ref, err := parseRequestRef(address, c.server.deps.Origins)
		if err != nil {
			continue
		}
		switch {
		case ref.Kind == "issue":
			c.issue(ref.IssueKey)
		case ref.Kind == "artifact" && ref.Session == "" && ref.IssueKey != "":
			// The issue's spec or one of its documents, which the dashboard names by its issue's
			// summary (useReferenceData in web/src/features/refs/reference-target.ts).
			c.issue(ref.IssueKey)
		case ref.Kind == "artifact" && ref.Session == "" && ref.Project != "":
			key := "document:" + ref.Project + "/" + ref.ID
			if _, held := c.seen[key]; !held {
				c.seen[key] = struct{}{}
				c.documents = append(c.documents, landingCitedDocument{Project: ref.Project, Slug: ref.ID})
			}
		case ref.Kind != "artifact":
			c.others = append(c.others, address)
		}
	}
}

// comments adds what each comment's body and the excerpt of the block it answers cite.
func (c *landingCitations) comments(comments []shapedComment) {
	for _, comment := range comments {
		c.cite(comment.Body)
		if block := comment.ReplyBlock; block != nil {
			c.cite(block.Text)
		}
	}
}

// messages adds what each thread's root and replies cite, and the excerpts of the blocks they
// answer.
func (c *landingCitations) messages(threads []messageRead) {
	for _, thread := range threads {
		for _, message := range append([]shapedMessage{thread.Message}, thread.Replies...) {
			c.cite(message.Body)
			if block := message.ReplyBlock; block != nil {
				c.cite(block.Text)
			}
		}
	}
}

// ask adds what each stored text of ask cites (texttrees.VisitAskTexts, the walk every read of an
// ask registers its texts by).
func (c *landingCitations) ask(ask model.Ask) {
	texttrees.VisitAskTexts(texttrees.AskContentOf(ask), func(text texttrees.AskText) { c.cite(text.Text) })
}

// askRows adds what each ask of rows cites, and its thread where the row carries one.
func (c *landingCitations) askRows(rows []issueAskRow) {
	for _, row := range rows {
		c.ask(row.Ask)
		if row.Thread != nil {
			c.thread(*row.Thread)
		}
	}
}

// thread adds what an ask's thread cites: its replies, its answers and the wordings it went
// through.
func (c *landingCitations) thread(thread askThread) {
	c.comments(thread.Replies)
	for _, answer := range thread.Answers {
		if answer.Text != nil {
			c.cite(*answer.Text)
		}
	}
	for _, edit := range thread.Edits {
		texttrees.VisitAskTexts(texttrees.AskEditPreviousContent(edit.AskEdit.Previous), func(text texttrees.AskText) {
			c.cite(text.Text)
		})
	}
}

// replyRows adds what each thread row's subject and its newest reply's first line cite.
func (c *landingCitations) replyRows(replies *model.MyRepliesResponse) {
	if replies == nil {
		return
	}
	for _, row := range replies.Rows {
		c.cite(row.Subject)
		c.cite(row.Reply.FirstLine)
	}
}

// text adds what a document's text cites.
func (c *landingCitations) text(text *artifactText) {
	if text != nil {
		c.cite(text.Markdown)
	}
}

// issuePage adds what the texts of an issue page cite: its comments, messages, asks and their
// threads, the threads its Dashboard reads, its decisions and their changes, its checks and their
// results, and the text of its spec and of its tab's document; and its own issue, which its outline
// names.
func (c *landingCitations) issuePage(key string, page *landingIssuePage) {
	c.issue(key)
	c.comments(page.Comments)
	c.messages(page.Messages)
	c.askRows(page.Asks)
	c.askRows(page.OpenAsks)
	c.askRows(page.AskThreads)
	c.replyRows(page.Threads)
	if reads := page.ThreadReads; reads != nil {
		for _, read := range reads.Asks {
			c.ask(read.Ask.Ask)
			c.thread(read.askThread)
		}
		for _, read := range reads.Comments {
			c.comments(append([]shapedComment{read.Comment}, read.Replies...))
		}
	}
	if decisions := page.Decisions; decisions != nil {
		c.askRows(decisions.OpenQuestions)
		for _, decision := range decisions.Decisions {
			c.cite(decision.Text)
		}
	}
	if changes := page.DecisionChanges; changes != nil {
		c.comments(changes.Comments)
	}
	if results := page.Results; results != nil {
		for _, check := range results.Checks {
			c.cite(check.Text)
			for _, result := range check.Results {
				c.cite(result.Observed)
			}
		}
	}
	for _, document := range []*landingIssueDocument{page.Document, page.TabDocument} {
		if document != nil {
			c.text(document.Text)
		}
	}
}

// documentPage adds what the texts of a project document's page cite: its text, its asks, its
// comments, and the excerpts of its Referenced by rows.
func (c *landingCitations) documentPage(page *landingDocumentPage) {
	c.text(page.Text)
	for _, ask := range page.Asks {
		c.ask(ask.Ask)
	}
	c.comments(page.Comments)
	if references := page.References; references != nil {
		for _, edge := range references.Edges {
			if edge.Excerpt != nil {
				c.cite(edge.Excerpt.Text)
			}
		}
	}
}

// inboxPage adds what the texts of the Inbox cite: the asks of the shell's inbox and their
// threads, the rows of its threads, and what its reading column reads of the row it opens.
func (c *landingCitations) inboxPage(inbox []inboxAsk, page *landingInboxPage) {
	for _, ask := range inbox {
		c.ask(ask.Ask)
		c.thread(ask.Thread)
	}
	c.replyRows(page.Threads)
	c.replyRows(page.Dismissed)
	reads := page.OpenedReads
	if reads == nil {
		return
	}
	c.text(reads.Text)
	c.askRows(reads.Asks)
	for _, ask := range reads.DocumentAsks {
		c.ask(ask.Ask)
	}
	c.comments(reads.Comments)
	c.messages(reads.Messages)
	c.messages(reads.AgentMessages)
	if read := reads.AskThread; read != nil {
		c.ask(read.Ask.Ask)
		c.thread(read.askThread)
	}
}

// landingCitedParts is a page's cited part on its way: one database part per summary
// (startLandingCited).
type landingCitedParts struct {
	issues    []*landingDatabasePart[*issueSummary]
	documents []*landingDatabasePart[*documentSummary]
	keys      []string
	addresses []landingCitedDocument
	// failed is whether the citations could not be read at all, which leaves the part null.
	failed bool
}

// startLandingCited starts the summary reads of what citations hold, each a database part of its
// own named prefix.cited.issue or prefix.cited.document, at most landingCitedMax of them, issues
// first in the order they were cited, then documents. A citation reading that failed leaves the
// whole part null, logged once.
func (s *server) startLandingCited(parts *landingDatabaseParts, prefix string, citations *landingCitations) *landingCitedParts {
	if citations.err != nil {
		landingPart[*landingCited](parts.request, prefix+".cited", nil, citations.err)
		return &landingCitedParts{failed: true}
	}
	cited := &landingCitedParts{}
	left := landingCitedMax
	for _, key := range citations.issues[:min(len(citations.issues), left)] {
		cited.keys = append(cited.keys, key)
		cited.issues = append(cited.issues, startLandingDatabasePart(parts, prefix+".cited.issue", func(ctx context.Context) (*issueSummary, error) {
			return landingAddressed(s.loadIssueSummary(ctx, key))
		}))
	}
	left -= len(cited.keys)
	for _, address := range citations.documents[:min(len(citations.documents), left)] {
		cited.addresses = append(cited.addresses, address)
		cited.documents = append(cited.documents, startLandingDatabasePart(parts, prefix+".cited.document", func(ctx context.Context) (*documentSummary, error) {
			return landingAddressed(s.loadDocumentSummary(ctx, address.Project, address.Slug))
		}))
	}
	return cited
}

// wait answers the cited part once each of its reads has answered, each target whose read failed
// or answered not-found left out; null where the citations could not be read.
func (cited *landingCitedParts) wait() *landingCited {
	if cited.failed {
		return nil
	}
	answer := &landingCited{Issues: []landingCitedIssue{}, Documents: []landingCitedDocument{}}
	for index, part := range cited.issues {
		if summary := part.wait(); summary != nil {
			answer.Issues = append(answer.Issues, landingCitedIssue{Key: cited.keys[index], Summary: *summary})
		}
	}
	for index, part := range cited.documents {
		if summary := part.wait(); summary != nil {
			address := cited.addresses[index]
			address.Summary = *summary
			answer.Documents = append(answer.Documents, address)
		}
	}
	return answer
}

// landingTreeAddresses is every address the issue page's outline and Dashboard name in their
// batched names reads that the page holds the item or the block of, and what its texts cite of
// any other kind than an issue or a project document (citations), each once and at most
// landingReferenceTargetsMax of them:
//
//   - each typed block (pmdoc.IsTypedBlock) of the documents the outline draws, as the outline
//     writes it, `dispatch://<key>/artifact/<slug>#b-<id>` (addDocumentBlocks in
//     web/src/features/issue-page/tree-drafts.ts): the spec, and the plan, Verification and
//     decisions documents by the rule that picks the documents of document_blocks
//     (landingRoleDocuments), whose blocks the page carries; but a requirement of the spec, which
//     the outline names by the address its coverage writes, and an ask's block, which it names by
//     its ask's address;
//   - the address each requirement of the coverage, each check of the results and each decision
//     writes for its block;
//   - each ask, comment and message of the issue, by its own address.
func (s *server) landingTreeAddresses(key string, page *landingIssuePage, citations *landingCitations) []string {
	var addresses []string
	held := map[string]struct{}{}
	add := func(address string) {
		if _, dup := held[address]; dup || address == "" {
			return
		}
		held[address] = struct{}{}
		addresses = append(addresses, address)
	}
	// The blocks a part already names by another address than the outline's own for a block:
	// each spec requirement the coverage names and each ask's block, by document and block id.
	named := map[[2]string]struct{}{}
	if coverage := page.Coverage; coverage != nil {
		for _, requirement := range coverage.Requirements {
			named[[2]string{coverage.SpecArtifactID, requirement.BlockID}] = struct{}{}
		}
	}
	var asks []model.Ask
	for _, rows := range [][]issueAskRow{page.Asks, page.OpenAsks} {
		for _, row := range rows {
			asks = append(asks, row.Ask)
		}
	}
	for _, ask := range asks {
		if ask.BlockID != nil && ask.BlockArtifact != nil {
			named[[2]string{ask.BlockArtifact.ID, *ask.BlockID}] = struct{}{}
		}
	}
	if issue := page.Issue; issue != nil {
		blocks := map[string][]model.ArtifactBlock{}
		for _, document := range []*landingIssueDocument{page.Document, page.TabDocument} {
			if document != nil && document.Artifact != nil {
				blocks[document.Artifact.ID] = document.Blocks
			}
		}
		for _, document := range page.DocumentBlocks {
			blocks[document.ArtifactID] = document.Blocks
		}
		ids := []string{issue.PrimaryArtifactID}
		for _, role := range landingRoleDocuments(issue) {
			ids = append(ids, role.id)
		}
		for _, id := range ids {
			index := slices.IndexFunc(issue.Artifacts, func(artifact artifactRead) bool { return artifact.ID == id })
			if id == "" || index < 0 {
				continue
			}
			slug := issue.Artifacts[index].Slug
			for _, block := range blocks[id] {
				if _, other := named[[2]string{id, block.ID}]; other || !pmdoc.IsTypedBlock(block.Type) {
					continue
				}
				add(fmt.Sprintf("dispatch://%s/artifact/%s#b-%s", key, slug, block.ID))
			}
		}
	}
	if coverage := page.Coverage; coverage != nil {
		for _, requirement := range coverage.Requirements {
			add(requirement.Ref)
		}
	}
	if results := page.Results; results != nil {
		for _, check := range results.Checks {
			add(check.Ref)
		}
	}
	if decisions := page.Decisions; decisions != nil {
		for _, decision := range decisions.Decisions {
			add(decision.Ref)
		}
	}
	for _, ask := range asks {
		add("dispatch://" + key + "/ask/" + ask.ID)
	}
	for _, comment := range page.Comments {
		add("dispatch://" + key + "/comment/" + comment.ID)
	}
	for _, thread := range page.Messages {
		for _, message := range append([]shapedMessage{thread.Message}, thread.Replies...) {
			add("dispatch://" + key + "/message/" + message.ID)
		}
	}
	for _, address := range citations.others {
		add(address)
	}
	return addresses[:min(len(addresses), landingReferenceTargetsMax)]
}

// startLandingReferenceTargets starts the issue page's reference_targets part: what GET
// /api/v1/reference-targets?ref=<address>&cites=1 answers for each of addresses, read as that
// route reads its members and what their words cite (readReferenceTargets and citedReferences),
// in one read of the members and one of the members they cite, over a tree reader and a budget of
// the part's own. Each member and each cited member is read as the route reads it, so an entry is
// what the route answers for its address, but where the read passes its budget of placement work
// or of footnote documents (blockTreeBudget), which one read of all of them spends where a read of
// each address alone would spend its own: a block past it reads as a block of a request past it
// does. An entry whose cited addresses run past the cap one read of them takes
// (referenceTargetsMax) is left out, so no entry lacks a member the route would answer. It is nil,
// and wait answers null, for no address.
func (s *server) startLandingReferenceTargets(parts *landingDatabaseParts, caller model.Actor, addresses []string, trees bool) *landingDatabasePart[[]landingReferenceTargets] {
	if len(addresses) == 0 {
		return nil
	}
	return startLandingDatabasePart(parts, "issue.reference_targets", func(ctx context.Context) ([]landingReferenceTargets, error) {
		reader := s.readDisplayTrees(ctx, trees)
		budget := newBlockTreeBudget()
		members, wholes, err := s.readReferenceTargets(ctx, caller, addresses, reader, &budget, true)
		if err != nil {
			return nil, err
		}
		citedOf := make([][]string, len(addresses))
		var union []string
		at := map[string]int{}
		for index := range addresses {
			// wholes is nil where no address names a live block (readReferenceTargets), so an
			// address is handed its whole text only where wholes holds one for it.
			var whole []string
			if index < len(wholes) {
				whole = wholes[index : index+1]
			}
			cited, err := s.citedReferences(addresses[index:index+1], members[index:index+1], whole)
			if err != nil {
				return nil, err
			}
			for _, reference := range cited {
				if _, held := at[reference]; !held {
					at[reference] = len(union)
					union = append(union, reference)
				}
			}
			citedOf[index] = cited
		}
		var citedMembers []model.ReferenceTarget
		if len(union) > 0 {
			citedMembers, err = s.referenceTargets(ctx, caller, union[:min(len(union), referenceTargetsMax)], reader, &budget)
			if err != nil {
				return nil, err
			}
		}
		budget.warnUnread()
		// Before the members are copied into the entries: what the reader registered is a pointer
		// into each member.
		reader.resolve()
		entries := make([]landingReferenceTargets, 0, len(addresses))
	entry:
		for index, address := range addresses {
			targets := append(make([]model.ReferenceTarget, 0, 1+len(citedOf[index])), members[index])
			for _, reference := range citedOf[index] {
				position := at[reference]
				if position >= len(citedMembers) {
					continue entry
				}
				targets = append(targets, citedMembers[position])
			}
			entries = append(entries, landingReferenceTargets{Ref: address, Targets: targets})
		}
		return entries, nil
	})
}

// landingThreadReadsParts is the thread_reads part on its way (startLandingThreadReads).
type landingThreadReadsParts struct {
	asks     []*landingDatabasePart[*askRead]
	comments []*landingDatabasePart[*commentRead]
}

// startLandingThreadReads starts the read of each ask thread and comment thread among the first
// landingThreadReadsMax rows of threads, each a database part of its own through its route's
// loader, read for the caller as those routes read for theirs. Nil threads, a part left out,
// starts none, and wait answers null.
func (s *server) startLandingThreadReads(parts *landingDatabaseParts, caller model.Actor, threads *model.MyRepliesResponse, trees bool) *landingThreadReadsParts {
	if threads == nil {
		return nil
	}
	started := &landingThreadReadsParts{}
	for _, row := range threads.Rows[:min(len(threads.Rows), landingThreadReadsMax)] {
		id := row.ThreadID
		switch row.Kind {
		case "ask":
			started.asks = append(started.asks, startLandingDatabasePart(parts, "issue.thread_reads.ask", func(ctx context.Context) (*askRead, error) {
				return landingAddressed(s.loadAskRead(ctx, caller, id, trees))
			}))
		case "comment":
			started.comments = append(started.comments, startLandingDatabasePart(parts, "issue.thread_reads.comment", func(ctx context.Context) (*commentRead, error) {
				return landingAddressed(s.readCommentThread(ctx, caller, id, trees))
			}))
		}
	}
	return started
}

// wait answers the thread reads once each has answered, each one whose read failed or answered
// not-found left out.
func (started *landingThreadReadsParts) wait() *landingThreadReads {
	if started == nil {
		return nil
	}
	reads := &landingThreadReads{Asks: []askRead{}, Comments: []commentRead{}}
	for _, part := range started.asks {
		if read := part.wait(); read != nil {
			reads.Asks = append(reads.Asks, *read)
		}
	}
	for _, part := range started.comments {
		if read := part.wait(); read != nil {
			reads.Comments = append(reads.Comments, *read)
		}
	}
	return reads
}
