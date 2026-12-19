// landing_names.go holds the landing's parts that name what a page draws by reference: the
// summaries of the issues and the project documents a page's texts cite (landingCited), which
// every page that draws stored texts carries, and the members the new issue page's names reads
// would read of what its outline and its Dashboard name (landingReferenceTargets), which the issue
// page carries. Both are read once the parts whose texts and addresses they read have answered,
// each through the loader of the route it stands in for, so a page drawn from the landing sends no
// names read for what it carries, in either load.
package api

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// landingCitedMax is how many summaries one landing's cited part carries: issues and project
// documents together, the page's own issue first.
//
// Each summary is read through its route's own loader, after the parts whose texts they read:
// every issue among them in one database part of two statements, whatever their number
// (loadIssueSummariesByKey), and each project document in a part of its own (one statement, more
// where its slug names no document and its filename is read), and those parts take
// landingPartsAtOnce places like every part. So the bound is what one page's citations may add to
// its landing: two statements for its issues, and a part for each document it cites, 64 of which
// are 16 groups of four reads. A page that cites more is the rare one - the Conversation of
// e2e/refetch-budget.e2e.ts cites 50 issues in one message, which this holds whole - and its
// client reads each target past the bound from its route, as it reads every target a landing does
// not carry.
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
// for, or whose read failed - every issue, where the one read of the issues failed - is left out,
// and the page reads it from its route; so is one past landingCitedMax.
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
	Ref     string                         `json:"ref"`
	Targets []displaymodel.ReferenceTarget `json:"targets"`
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
	// Piece inputs reach cite through PieceMarkdown so equal stored bytes with different
	// leading-mark meanings cannot suppress one another.
	texts map[string]struct{}
	err   error
	// Retained comment lists need addresses, not the summaries those addresses name.
	recording bool
	recorded  []string
}

// newLandingCitations is no citation yet, read with server's origins.
func (s *server) newLandingCitations() *landingCitations {
	return &landingCitations{server: s, seen: map[string]struct{}{}, texts: map[string]struct{}{}}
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

// cite adds what words cite, once for each text: the issue page passes the same question, option
// and comment texts through more than one of its parts.
func (c *landingCitations) cite(words string) {
	if words == "" || c.err != nil {
		return
	}
	if _, read := c.texts[words]; read {
		return
	}
	c.texts[words] = struct{}{}
	addresses, err := c.server.citedAddresses(words)
	if err != nil {
		c.err = err
		return
	}
	c.add(addresses)
}

func (c *landingCitations) add(addresses []string) {
	for _, address := range addresses {
		if _, held := c.seen[address]; held {
			continue
		}
		c.seen[address] = struct{}{}
		if c.recording {
			c.recorded = append(c.recorded, address)
			continue
		}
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

func (c *landingCitations) replyBlock(block *replyBlockRead) {
	if block == nil {
		return
	}
	words := block.Text
	if strings.HasPrefix(words, text.ByteOrderMark) && itemBodyBlock(replyBlockOwner(block.Node)) {
		words = pmdoc.PieceMarkdown(words)
	}
	c.cite(words)
}

// comments adds what each comment's body and the excerpt of the block it answers cite.
func (c *landingCitations) comments(comments []shapedComment) {
	for index := range comments {
		c.comment(&comments[index])
	}
}

// comment adds what a comment's body and the excerpt of the block it answers cite.
func (c *landingCitations) comment(comment *shapedComment) {
	c.cite(comment.Body)
	c.replyBlock(comment.ReplyBlock)
}

// Summaries cannot share the comment list's validator: a target can be retitled without a write
// to the comments that cite it.
type landingCommentCitations struct {
	addresses []string
	err       error
}

func (s *server) readCommentCitations(encoded []byte, comments []shapedComment) (landingCommentCitations, error) {
	citations := s.newLandingCitations()
	citations.recording = true
	if comments != nil {
		citations.comments(comments)
	} else {
		// The ordinary route can fill the byte cache first. Only citation texts need decoding.
		var texts []struct {
			Body       string            `json:"body"`
			ReplyBlock *model.ReplyBlock `json:"reply_block"`
		}
		if err := json.Unmarshal(encoded, &texts); err != nil {
			return landingCommentCitations{}, err
		}
		for _, text := range texts {
			citations.cite(text.Body)
			if text.ReplyBlock != nil {
				citations.replyBlock(&replyBlockRead{ReplyBlock: *text.ReplyBlock})
			}
		}
	}
	return landingCommentCitations{addresses: citations.recorded, err: citations.err}, nil
}

func (c *landingCitations) commentCitations(cited *landingCommentCitations) {
	if cited == nil || c.err != nil {
		return
	}
	if cited.err != nil {
		c.err = cited.err
		return
	}
	c.add(cited.addresses)
}

// messages adds what each thread's root and then its replies cite, and the excerpts of the blocks
// they answer.
func (c *landingCitations) messages(threads []messageRead) {
	for index := range threads {
		thread := &threads[index]
		c.message(&thread.Message)
		for reply := range thread.Replies {
			c.message(&thread.Replies[reply])
		}
	}
}

// agentConversations adds what the conversations of an Agent row cite, each message and reply as
// messages reads an issue's.
func (c *landingCitations) agentConversations(threads []agentConversationRead) {
	for index := range threads {
		thread := &threads[index]
		c.message(&thread.Message.shapedMessage)
		for reply := range thread.Replies {
			c.message(&thread.Replies[reply].shapedMessage)
		}
	}
}

// message adds what a message's body and the excerpt of the block it answers cite.
func (c *landingCitations) message(message *shapedMessage) {
	c.cite(message.Body)
	c.replyBlock(message.ReplyBlock)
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

// replyRows adds what each Inbox thread row's subject cites, read with the extent the page reads it
// by (`wholeText={!thread.subject_piece}` in `InboxThreadRowReads`, `ThreadTitle` and
// `ThreadPane`): a piece where the row says so (SubjectPiece, which the replies read sends only
// beside the subject's tree), so a key right after its leading U+FEFF cites nothing, and whole
// otherwise. The early and mounted readers then find every name they read in the landing.
func (c *landingCitations) replyRows(replies *displaymodel.MyRepliesResponse) {
	if replies == nil {
		return
	}
	for _, row := range replies.Rows {
		words := row.Subject
		if row.SubjectPiece && strings.HasPrefix(words, text.ByteOrderMark) {
			words = pmdoc.PieceMarkdown(words)
		}
		c.cite(words)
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
		for index := range reads.Comments {
			read := &reads.Comments[index]
			c.comment(&read.Comment)
			c.comments(read.Replies)
		}
	}
	if decisions := page.Decisions; decisions != nil {
		c.askRows(decisions.OpenQuestions)
		for index := range decisions.Entries {
			c.cite(decisions.Entries[index].Text)
		}
	}
	for index := range page.DecisionChanges {
		c.comments(page.DecisionChanges[index].Comments)
	}
	if results := page.Results; results != nil {
		for _, check := range results.Checks {
			c.cite(pmdoc.PieceMarkdown(check.Text))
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
				words := edge.Excerpt.Text
				if strings.HasPrefix(words, text.ByteOrderMark) && graphTextPiece(edge.Node, edge.Excerpt.BlockID) {
					words = pmdoc.PieceMarkdown(words)
				}
				c.cite(words)
			}
		}
	}
}

// inboxPage adds what the texts of the actual Inbox page cite: its asks and their
// threads, the rows of its threads, and what its reading column reads of the row it opens.
func (c *landingCitations) inboxPage(page *landingInboxPage) {
	for _, ask := range page.Inbox {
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
	c.commentCitations(reads.commentCitations)
	c.messages(reads.Messages)
	c.agentConversations(reads.AgentMessages)
	if read := reads.AskThread; read != nil {
		c.ask(read.Ask.Ask)
		c.thread(read.askThread)
	}
}

// landingCitedParts is a page's cited part on its way (startLandingCited): one database part for
// the summaries of every issue and one for each project document's.
type landingCitedParts struct {
	issues    *landingDatabasePart[[]issueSummary]
	documents []*landingDatabasePart[*documentSummary]
	addresses []landingCitedDocument
	// failed is whether the citations could not be read at all, which leaves the part null.
	failed bool
}

// startLandingCited starts the summary reads of what citations hold, at most landingCitedMax of
// them, issues first in the order they were cited, then documents: every issue's in one database
// part named prefix.cited.issue (loadIssueSummariesByKey), each document's in a part of its own
// named prefix.cited.document. A citation reading that failed leaves the whole part null, logged
// once.
func (s *server) startLandingCited(parts *landingDatabaseParts, prefix string, citations *landingCitations) *landingCitedParts {
	if citations.err != nil {
		landingPart[*landingCited](parts.request, prefix+".cited", nil, citations.err)
		return &landingCitedParts{failed: true}
	}
	cited := &landingCitedParts{}
	keys := citations.issues[:min(len(citations.issues), landingCitedMax)]
	if len(keys) > 0 {
		cited.issues = startLandingDatabasePart(parts, prefix+".cited.issue", func(ctx context.Context) ([]issueSummary, error) {
			return s.loadIssueSummariesByKey(ctx, keys)
		})
	}
	cited.addresses = citations.documents[:min(len(citations.documents), landingCitedMax-len(keys))]
	for _, address := range cited.addresses {
		cited.documents = append(cited.documents, startLandingDatabasePart(parts, prefix+".cited.document", func(ctx context.Context) (*documentSummary, error) {
			return landingAddressed(s.loadDocumentSummary(ctx, address.Project, address.Slug))
		}))
	}
	return cited
}

// wait answers the cited part once each of its reads has answered, each target whose read failed
// or answered not-found left out; null where the citations could not be read. Each issue's summary
// is carried under its own key, which is the key its citation writes: the issues' read compares
// each key by equality.
func (cited *landingCitedParts) wait() *landingCited {
	if cited.failed {
		return nil
	}
	summaries := cited.issues.wait()
	answer := &landingCited{Issues: make([]landingCitedIssue, 0, len(summaries)), Documents: []landingCitedDocument{}}
	for _, summary := range summaries {
		answer.Issues = append(answer.Issues, landingCitedIssue{Key: summary.Key, Summary: summary})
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
// any other kind than an issue or a project document (citations), each once and in the form the
// page asks for it, the first landingReferenceTargetsMax of them, none built past those:
//
//   - each typed block (pmdoc.IsTypedBlock) of the documents the outline draws, as the outline
//     writes it, `dispatch://<key>/artifact/<slug>#b-<id>` with the id as text.EncodeBlockID
//     writes it (refs.BlockRef; addDocumentBlocks in web/src/features/issue-page/tree-drafts.ts,
//     whose blockFragment writes it through encodeBlockId): the spec, and the plan and
//     Verification documents by the rule that picks the documents of document_blocks
//     (landingRoleDocuments), whose blocks the page carries; but a requirement of the spec, which
//     the outline names by the address its coverage writes, and an ask's block, which it names by
//     its ask's address;
//   - the address each requirement of the coverage and each check of the results writes for its
//     block (text.FormatBlockRef), which the outline names it by, and the address of each decision
//     of the decisions read's entries, an agent's or an ask a person answered (isDecisionEntry in
//     web/src/features/issue/decision-entries.ts), which the outline draws it under;
//   - each ask, comment and message of the issue, by its own address,
//     `dispatch://<key>/<kind>/<id>`: the id is a uuid, which the page's encodeURIComponent writes
//     as it is.
func landingTreeAddresses(key string, page *landingIssuePage, citations *landingCitations) []string {
	var addresses []string
	held := map[string]struct{}{}
	// add adds address where it is new, and answers whether the list has room for another.
	add := func(address string) bool {
		if _, dup := held[address]; !dup && address != "" {
			held[address] = struct{}{}
			addresses = append(addresses, address)
		}
		return len(addresses) < landingReferenceTargetsMax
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
			artifact := issue.artifact(id)
			if id == "" || artifact == nil {
				continue
			}
			document := "dispatch://" + key + "/artifact/" + artifact.Slug
			for _, block := range blocks[id] {
				if _, other := named[[2]string{id, block.ID}]; other || !pmdoc.IsTypedBlock(block.Type) {
					continue
				}
				if !add(refs.BlockRef(document, block.ID)) {
					return addresses
				}
			}
		}
	}
	if coverage := page.Coverage; coverage != nil {
		for _, requirement := range coverage.Requirements {
			if !add(requirement.Ref) {
				return addresses
			}
		}
	}
	if results := page.Results; results != nil {
		for _, check := range results.Checks {
			if !add(check.Ref) {
				return addresses
			}
		}
	}
	if decisions := page.Decisions; decisions != nil {
		for index := range decisions.Entries {
			entry := &decisions.Entries[index]
			answered := entry.AnswerState != nil && *entry.AnswerState == "answered"
			if entry.Kind != "agent" && !answered {
				continue
			}
			if !add(entry.Ref) {
				return addresses
			}
		}
	}
	for _, ask := range asks {
		if !add("dispatch://" + key + "/ask/" + ask.ID) {
			return addresses
		}
	}
	for index := range page.Comments {
		if !add("dispatch://" + key + "/comment/" + page.Comments[index].ID) {
			return addresses
		}
	}
	for index := range page.Messages {
		thread := &page.Messages[index]
		if !add("dispatch://" + key + "/message/" + thread.Message.ID) {
			return addresses
		}
		for reply := range thread.Replies {
			if !add("dispatch://" + key + "/message/" + thread.Replies[reply].ID) {
				return addresses
			}
		}
	}
	for _, address := range citations.others {
		if !add(address) {
			return addresses
		}
	}
	return addresses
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
// and wait answers null, for no address. caller is the request's own, whose credential reads its
// projects (withRequestViewer), and who the reader an author-private target is answered for.
func (s *server) startLandingReferenceTargets(parts *landingDatabaseParts, caller, who model.Actor, addresses []string, trees bool) *landingDatabasePart[[]landingReferenceTargets] {
	if len(addresses) == 0 {
		return nil
	}
	return startLandingDatabasePart(parts, "issue.reference_targets", func(ctx context.Context) ([]landingReferenceTargets, error) {
		reader := s.readDisplayTrees(ctx, trees)
		budget := newBlockTreeBudget()
		members, wholes, err := s.readReferenceTargets(ctx, caller, who, addresses, reader, &budget, true)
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
		var citedMembers []displaymodel.ReferenceTarget
		if len(union) > 0 {
			citedMembers, err = s.referenceTargets(ctx, caller, who, union[:min(len(union), referenceTargetsMax)], reader, &budget)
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
			targets := append(make([]displaymodel.ReferenceTarget, 0, 1+len(citedOf[index])), members[index])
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
func (s *server) startLandingThreadReads(parts *landingDatabaseParts, caller model.Actor, threads *displaymodel.MyRepliesResponse, trees bool) *landingThreadReadsParts {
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
