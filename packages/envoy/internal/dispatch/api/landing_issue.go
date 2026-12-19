// landing_issue.go reads the landing's issue page (landingIssuePage): its parts, its documents and
// their blocks, and the changes asked of its decisions.
package api

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// landingIssuePage reads what the issue page draws, each part a database part of its own
// (startLandingDatabasePart), so a read that failed leaves that part null and no other. A key
// that is no issue leaves the issue null and with it the parts read through it - its document, its
// tab's document, its coverage, its project's architecture sources, the comments of the documents
// its decisions stand in and its role documents' blocks; every other part is read by the key alone
// and is answered as its own route answers that key (landing_test.go,
// TestLandingLeavesAnUnknownIssueNullAndAnswersTheShell). tab is the tab whose own reads the
// caller asked for (landingRequest.tab), "" for none. Its subscribers, which the listener answers,
// and its check results, which read GitHub, are read beside it (startLandingServices) and set into
// it by getLanding.
//
// detail is the issue's own read (issue.detail), which getLanding starts before the shell's parts,
// since every part read through the issue waits on it. The other parts the key alone names start
// at once, the decisions first, since the decision changes wait on them too. The parts read
// through the issue start once it has answered, and the decision changes once the decisions have
// too. The comments, the page's own and the decision changes', are shaped over the page's reader
// on this goroutine once they have answered, and that reader resolves them once, after the last
// part has started, so the page reads their stored trees in one query.
func (s *server) landingIssuePage(parts *landingDatabaseParts, caller model.Actor, detail *landingDatabasePart[*issueDetail], key, tab string, kept, trees bool) *landingIssuePage {
	pool := s.deps.Store.Pool
	decisions := startLandingDatabasePart(parts, "issue.decisions", func(ctx context.Context) (*issueDecisions, error) {
		return landingAddressed(s.loadIssueDecisions(ctx, caller, key, trees))
	})
	userState := startLandingDatabasePart(parts, "issue.user_state", func(ctx context.Context) (userState, error) {
		return s.loadUserState(ctx, caller.ID)
	})
	// Read as everyReader, as the comments route reads them (getLanding says why).
	comments := startLandingDatabasePart(parts, "issue.comments", func(ctx context.Context) ([]model.Comment, error) {
		return s.loadOwnerComments(ctx, pool, everyReader, issueOwner(key), "")
	})
	var asks, askThreads *landingDatabasePart[[]issueAskRow]
	var handoffs *landingDatabasePart[[]model.HandoffSummary]
	if tab == landingTabConversation {
		// Read once with threads, as the Conversation asks for them; Asks is derived from them.
		askThreads = startLandingDatabasePart(parts, "issue.ask_threads", func(ctx context.Context) ([]issueAskRow, error) {
			return s.loadIssueAskRows(ctx, caller, issueOwner(key), "all", true, trees)
		})
		// The Conversation draws none of its list until its asks and its handoffs have answered,
		// so its cards' own reads - the names their words cite, the caller's unread threads -
		// start only once they have: read here, those wait on no other answer.
		handoffs = startLandingDatabasePart(parts, "issue.handoffs", func(ctx context.Context) ([]model.HandoffSummary, error) {
			return s.loadHandoffs(ctx, key)
		})
	} else {
		// With no thread, as the reader the page seeds this part for asks for it: the list is
		// unpaged, so a thread read here is read for every ask of the issue and drawn by no one.
		asks = startLandingDatabasePart(parts, "issue.asks", func(ctx context.Context) ([]issueAskRow, error) {
			return s.loadIssueAskRows(ctx, caller, issueOwner(key), "all", false, trees)
		})
	}
	// As GET /api/v1/issues/{key}/asks?state=open reads them, with no thread, for the caller.
	openAsks := startLandingDatabasePart(parts, "issue.open_asks", func(ctx context.Context) ([]issueAskRow, error) {
		return s.loadIssueAskRows(ctx, caller, issueOwner(key), "open", false, trees)
	})
	// As GET /api/v1/issues/{key}/messages reads it with no page, for the caller.
	messages := startLandingDatabasePart(parts, "issue.messages", func(ctx context.Context) ([]messageRead, error) {
		return s.loadIssueMessages(ctx, caller, key, trees)
	})
	// As GET /api/v1/me/replies reads ?issue=<key>&state=unread with no ?kind=: the Reply rows of
	// that one issue, unpaged, each with its subject's tree where the request asked for trees.
	threads := startLandingDatabasePart(parts, "issue.threads", func(ctx context.Context) (*displaymodel.MyRepliesResponse, error) {
		return landingAddressed(s.readMyReplies(ctx, caller, myRepliesRead{
			reply: true, state: myRepliesStateUnread, issue: key, trees: trees,
		}))
	})

	page := &landingIssuePage{Issue: detail.wait()}
	var coverage *landingDatabasePart[*displaymodel.IssueCoverage]
	var sources *landingDatabasePart[[]model.ArchitectureSource]
	var document, tabDocument *landingIssueDocumentParts
	var documentBlocks []landingDocumentBlocksPart
	if page.Issue != nil {
		// The coverage route answers 404 for an issue nobody has, so the landing reads it only
		// for an issue it has already read; a key that is no issue leaves this part null and the
		// page reads that 404 from the route itself. Each requirement registers its tree as the
		// coverage is read (issueCoverage), so on the part's goroutine, and so with a reader of
		// the part's own, which resolves them as the route's own reader does: the page's reader
		// takes registrations on this goroutine alone.
		coverage = startLandingDatabasePart(parts, "issue.coverage", func(ctx context.Context) (*displaymodel.IssueCoverage, error) {
			reader := s.readDisplayTrees(ctx, trees)
			coverage, err := s.issueCoverage(ctx, pool, caller, key, reader)
			if err != nil {
				return nil, err
			}
			reader.resolve()
			return &coverage, nil
		})
		// The sources of the issue's own project. The project is in the issue read above, so the
		// landing takes it from there rather than having the caller name it: a caller who named
		// it could name a project that is not this issue's, and the page would seed the
		// components line with another project's model.
		project := page.Issue.Project
		sources = startLandingDatabasePart(parts, "issue.architecture_sources", func(ctx context.Context) ([]model.ArchitectureSource, error) {
			return s.loadProjectArchitectureSources(ctx, project)
		})
		document = s.startLandingIssueDocument(parts, caller, page.Issue, page.Issue.PrimaryArtifactID, "issue.document", kept, trees)
		tabDocumentID := landingTabDocumentID(page.Issue, tab)
		tabDocument = s.startLandingIssueDocument(parts, caller, page.Issue, tabDocumentID, "issue.tab_document", kept, trees)
		documentBlocks = s.startLandingIssueDocumentBlocks(parts, page.Issue, tabDocumentID)
	}
	page.Decisions = decisions.wait()
	var decisionChanges []landingDecisionChangesPart
	if page.Issue != nil && page.Decisions != nil {
		decisionChanges = s.startLandingDecisionChanges(parts, key, page.Decisions)
	}

	reader := s.readDisplayTrees(parts.request, trees)
	page.UserState = userState.wait()
	page.Comments = shapedComments(comments.wait(), reader)
	if tab == landingTabConversation {
		// Asks are threadless copies of the threaded rows rather than a second read of the
		// issue's asks: Thread is omitempty, so each copy answers as GET
		// /api/v1/issues/{key}/asks?state=all does.
		page.AskThreads = askThreads.wait()
		if page.AskThreads != nil {
			threadless := make([]issueAskRow, len(page.AskThreads))
			for index, row := range page.AskThreads {
				row.Thread = nil
				threadless[index] = row
			}
			page.Asks = threadless
		}
		page.Handoffs = handoffs.wait()
	} else {
		page.Asks = asks.wait()
	}
	page.OpenAsks = openAsks.wait()
	page.Messages = messages.wait()
	page.Threads = threads.wait()
	// Each unread thread Dashboard reads by its own route, once the rows that name them are in.
	threadReads := s.startLandingThreadReads(parts, caller, page.Threads, trees)
	if page.Issue != nil {
		page.Coverage = coverage.wait()
		page.ArchitectureSources = sources.wait()
		page.Document = document.wait()
		page.TabDocument = tabDocument.wait()
		page.DocumentBlocks = landingDocumentBlocksOf(documentBlocks)
		page.DecisionChanges = landingDecisionChangesOf(decisionChanges, reader)
	}
	reader.resolve()
	page.ThreadReads = threadReads.wait()
	return page
}

// landingTabDocumentID is the id of the document tab draws: the issue's plan for the Plan tab and
// its Verification document for the Verification tab, by the role the issue names each in, which
// is how the dashboard picks them (roleDocument in web/src/api/issue-cache.ts); "" for every other
// tab, and for a role the issue names no document for.
func landingTabDocumentID(issue *issueDetail, tab string) string {
	switch tab {
	case landingTabPlan:
		return issue.PlanArtifactID
	case landingTabVerification:
		return issue.VerificationArtifactID
	}
	return ""
}

// landingIssueDocumentParts is one of the issue's documents with its three reads on their way
// (startLandingIssueDocument). A document the issue does not have is nil, and wait answers null.
type landingIssueDocumentParts struct {
	artifact *artifactRead
	text     *landingDatabasePart[*artifactText]
	blocks   *landingDatabasePart[[]model.ArtifactBlock]
	read     *landingDatabasePart[*model.DocumentRead]
}

// startLandingIssueDocument starts the reads of one of the issue's documents as its tab reads it,
// each a part of its own: the artifact of the issue's own `artifacts` whose id is id. For the Spec
// tab that is its `primary_artifact_id`, which is the document the dashboard's own primarySpec
// picks, and for the Plan and Verification tabs the role document landingTabDocumentID names,
// which is the one roleDocument picks, so neither can open a document the dashboard would not. An
// empty id, which names no document, and an id of no artifact the issue holds have no document
// part at all. name is the part the document stands in, `issue.document` or `issue.tab_document`,
// which a warning about one of its reads names (landingPart).
//
// The artifact itself is the row the issue read already carries, and is not read a second time.
// The two rows are the same row by construction, not by luck: readIssue selects the issue's
// artifacts with issueArtifactsStatement and builds each through collectArtifacts ->
// scanArtifact, queueing the detail batch queueArtifactDetails fills, while loadArtifact selects
// one row and builds it through the same scanArtifact and then loadArtifactDetails - the same
// columns, the same scan and the same details either way. So a second read would answer what
// this function is already holding, which is what its first sentence says it answers.
//
// The issue arrives by pointer because this reads its artifacts and the detail behind them is the
// whole issue: its labels and its relations too. Taken by value it would all be copied to read a
// list. Its artifacts are already shaped as the artifact route shapes one (readIssue), so the
// document part carries the same trees that route would. kept and trees are the form and the
// trees the request asked for (getLanding), which the text is read with.
func (s *server) startLandingIssueDocument(parts *landingDatabaseParts, caller model.Actor, issue *issueDetail, id, name string, kept, trees bool) *landingIssueDocumentParts {
	if id == "" {
		return nil
	}
	artifact := issue.artifact(id)
	if artifact == nil {
		return nil
	}
	return &landingIssueDocumentParts{
		artifact: artifact,
		// No blocks beside the text: the document's blocks are a part of their own.
		text: startLandingDatabasePart(parts, name+".text", func(ctx context.Context) (*artifactText, error) {
			return landingAddressed(s.loadArtifactText(ctx, artifact.Artifact, false, kept, trees))
		}),
		blocks: startLandingDatabasePart(parts, name+".blocks", func(ctx context.Context) ([]model.ArtifactBlock, error) {
			return s.loadArtifactBlocks(ctx, artifact.Artifact)
		}),
		read: startLandingDatabasePart(parts, name+".read", func(ctx context.Context) (*model.DocumentRead, error) {
			return landingAddressed(s.loadDocumentRead(ctx, caller.ID, artifact.ID))
		}),
	}
}

// artifact is the issue's document of id, as the issue's own slice holds it, which the answer
// carries anyway, so a part that names it encodes it twice and copies it never; nil where id
// names none of the issue's documents.
func (issue *issueDetail) artifact(id string) *artifactRead {
	index := slices.IndexFunc(issue.Artifacts, func(artifact artifactRead) bool {
		return artifact.ID == id
	})
	if index < 0 {
		return nil
	}
	return &issue.Artifacts[index]
}

// wait answers the document once its three reads have answered.
func (document *landingIssueDocumentParts) wait() *landingIssueDocument {
	if document == nil {
		return nil
	}
	return &landingIssueDocument{
		Artifact: document.artifact,
		Text:     document.text.wait(),
		Blocks:   document.blocks.wait(),
		Read:     document.read.wait(),
	}
}

// landingDocumentBlocksPart is the blocks of one of the issue's role documents on their way
// (startLandingIssueDocumentBlocks).
type landingDocumentBlocksPart struct {
	artifactID string
	blocks     *landingDatabasePart[[]model.ArtifactBlock]
}

// startLandingIssueDocumentBlocks starts the reads of the blocks of the issue's plan and
// Verification documents, each a part of its own - the artifacts of its own `artifacts` whose ids
// it names in plan_artifact_id and verification_artifact_id, which is how the dashboard picks
// them (roleDocument in web/src/api/issue-cache.ts) - each once and in that order, leaving out the
// primary document and tabDocument, the tab's document ("" for none), whose blocks
// startLandingIssueDocument reads. Each is read as GET /api/v1/artifacts/{id}/blocks reads it
// (loadArtifactBlocks), and one whose read fails carries null blocks and leaves the others as
// they are; an artifact that is a file is that route's NOT_DOCUMENT, the caller's own miss, which
// writes no warning.
func (s *server) startLandingIssueDocumentBlocks(parts *landingDatabaseParts, issue *issueDetail, tabDocument string) []landingDocumentBlocksPart {
	var started []landingDocumentBlocksPart
	read := []string{issue.PrimaryArtifactID, tabDocument}
	for _, role := range landingRoleDocuments(issue) {
		if role.id == "" || slices.Contains(read, role.id) {
			continue
		}
		artifact := issue.artifact(role.id)
		if artifact == nil {
			continue
		}
		read = append(read, role.id)
		row := artifact.Artifact
		started = append(started, landingDocumentBlocksPart{
			artifactID: role.id,
			blocks: startLandingDatabasePart(parts, "issue.document_blocks."+role.name, func(ctx context.Context) ([]model.ArtifactBlock, error) {
				return s.loadArtifactBlocks(ctx, row)
			}),
		})
	}
	return started
}

// landingRole is one of the parts a document of the issue plays, by the name a warning about its
// blocks' read names it by, and the id of the document the issue names in it ("" for none).
type landingRole struct{ name, id string }

// landingRoleDocuments is the issue's plan and Verification documents, in that order, as the issue
// names them in plan_artifact_id and verification_artifact_id, which is how the dashboard picks
// them (roleDocument in web/src/api/issue-cache.ts): the one rule the issue page's role documents'
// blocks (startLandingIssueDocumentBlocks) and the outline's addresses (landingTreeAddresses)
// both read, beside the issue's spec, so the server keeps one rule for the documents the new issue
// page's outline draws (treeDocumentIds in web/src/features/issue-page/useIssueTree.ts). An
// issue's decisions document an earlier release stored plays no part there: decisions are nodes
// of the documents they stand in.
func landingRoleDocuments(issue *issueDetail) []landingRole {
	return []landingRole{
		{"plan", issue.PlanArtifactID},
		{"verification", issue.VerificationArtifactID},
	}
}

// landingDocumentBlocksOf answers the role documents' blocks once each read of started has
// answered, in the order they were started, and the empty list where none was.
func landingDocumentBlocksOf(started []landingDocumentBlocksPart) []landingDocumentBlocks {
	documents := make([]landingDocumentBlocks, 0, len(started))
	for _, part := range started {
		documents = append(documents, landingDocumentBlocks{ArtifactID: part.artifactID, Blocks: part.blocks.wait()})
	}
	return documents
}

// landingDecisionChangesPart is the comments of one document a Change of the issue's decisions can
// be anchored in, on their way (startLandingDecisionChanges).
type landingDecisionChangesPart struct {
	artifactID string
	comments   *landingDatabasePart[[]model.Comment]
}

// startLandingDecisionChanges starts the reads of the comments of each document a Change of one of
// the issue's decisions can be anchored in (landingChangeDocumentIDs), each a part of its own named
// by that document's id, as GET /api/v1/issues/{key}/comments?artifact=<id> reads them: every
// comment of the issue anchored in that document, oldest first, read as everyReader (getLanding
// says why). An issue none of whose decisions stands in such a document reads none.
func (s *server) startLandingDecisionChanges(parts *landingDatabaseParts, key string, decisions *issueDecisions) []landingDecisionChangesPart {
	var started []landingDecisionChangesPart
	for _, id := range landingChangeDocumentIDs(decisions) {
		started = append(started, landingDecisionChangesPart{
			artifactID: id,
			comments: startLandingDatabasePart(parts, "issue.decision_changes."+id, func(ctx context.Context) ([]model.Comment, error) {
				return s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, issueOwner(key), id)
			}),
		})
	}
	return started
}

// landingChangeDocumentIDs is the documents a Change of one of the issue's decisions can be
// anchored in, each once, in the order the decisions read's entries first name them: the rule of
// changeDocumentIds in web/src/features/issue-page/decision-review.ts, the documents whose
// comments Dashboard reads (useWaitingItems.ts in web/src/features/dashboard). A decision an agent
// made is one: an entry of a `decision` block whose decided_by names no person, which stands in
// the document the entry names. An ask, answered or not, and a block a person decided are none,
// since no Change is asked of what a person decided. decisionEntriesRead finds each `decision`
// block through the document that holds it, so its entry always names that document.
func landingChangeDocumentIDs(decisions *issueDecisions) []string {
	var ids []string
	for _, entry := range decisions.Entries {
		if entry.Node.Kind == graphstore.KindAsk || entry.Document == nil ||
			(entry.DecidedBy != nil && entry.DecidedBy.Kind == graphstore.KindPerson) {
			continue
		}
		if id := entry.Document.ArtifactID; !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// landingDecisionChangesOf answers the decision changes once each read of started has answered, in
// the order they were started, each document's comments shaped over reader, the page's, on the
// request's goroutine, and null where its read failed; nil where none was started.
func landingDecisionChangesOf(started []landingDecisionChangesPart, reader *displayTreeReader) []landingDecisionChanges {
	if len(started) == 0 {
		return nil
	}
	changes := make([]landingDecisionChanges, 0, len(started))
	for _, part := range started {
		changes = append(changes, landingDecisionChanges{
			ArtifactID: part.artifactID,
			Comments:   shapedComments(part.comments.wait(), reader),
		})
	}
	return changes
}
