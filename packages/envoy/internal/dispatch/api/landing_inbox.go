// landing_inbox.go reads the landing's Inbox page (landingInboxPage): the caller's threads, the row
// the Inbox opens in its reading column, and what that column reads of the row.
package api

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// landingInboxThreads is the Inbox page's threads on their way (startLandingInboxThreads): every
// thread of its two kinds, and under show=done the first page of the dismissed ones and the first
// page of the caller's answers, nil where the page reads none.
type landingInboxThreads struct {
	threads, dismissed *landingDatabasePart[*displaymodel.MyRepliesResponse]
	answers            *landingDatabasePart[*displaymodel.MyAnswersResponse]
}

type landingCommentRead struct {
	body      json.RawMessage
	citations *landingCommentCitations
}

// Sharing the route's validator and retained bytes avoids rebuilding a whole owner on every
// browser navigation. Citation addresses share that validator and the existing byte bound;
// neither a second comment list nor parsed comment trees are retained.
func (s *server) readLandingComments(ctx context.Context, owner owner, trees bool) (*landingCommentRead, error) {
	basis, err := s.readCommentListBasis(ctx, owner)
	if err != nil {
		return nil, err
	}
	name := deref(owner.ArtifactID)
	if owner.IssueKey != nil {
		name = *owner.IssueKey
	}
	key := listAnswerKey{route: commentListRoute, owner: name, etag: s.commentListETag(owner, "", basis, trees, nil)}
	encoded, kept := s.listAnswers.load(key)
	var comments []shapedComment
	if !kept {
		if comments, err = s.readCommentList(ctx, owner, "", trees); err != nil {
			return nil, err
		}
		if encoded, err = encodeListAnswer(comments); err != nil {
			return nil, err
		}
		if basis.ownerHeld {
			s.listAnswers.keep(key, encoded)
		}
	}
	cited := key
	cited.citations = true
	if addresses, held := s.listAnswers.load(cited); held {
		read := &landingCommentRead{body: json.RawMessage(encoded), citations: &landingCommentCitations{}}
		if err := json.Unmarshal(addresses, &read.citations.addresses); err != nil {
			return nil, err
		}
		return read, nil
	}
	citations, err := s.readCommentCitations(encoded, comments)
	if err != nil {
		return nil, err
	}
	if basis.ownerHeld && citations.err == nil {
		addresses, err := json.Marshal(citations.addresses)
		if err != nil {
			return nil, err
		}
		s.listAnswers.keep(cited, addresses)
	}
	return &landingCommentRead{body: json.RawMessage(encoded), citations: &citations}, nil
}

// startLandingInboxThreads starts the Inbox page's reads of the caller's threads, which getLanding
// starts before the shell's parts, since the row the Inbox opens is picked from them: every thread
// of its two kinds, unpaged, as the page itself asks for them, each row carrying its subject's
// tree where the request asked for trees, as the route's rows do; and under show=done (unless
// narrowed to asks alone), the first page of the caller's dismissed threads, read with the same
// kinds, page size and trees as the page's own first dismissed read, and the first page of the
// caller's answers and ask replies, read as GET /api/v1/me/answers reads Done's first page.
func (s *server) startLandingInboxThreads(parts *landingDatabaseParts, caller model.Actor, narrowing inboxNarrowing, trees bool) landingInboxThreads {
	started := landingInboxThreads{
		threads: startLandingDatabasePart(parts, "inbox.threads", func(ctx context.Context) (*displaymodel.MyRepliesResponse, error) {
			return landingAddressed(s.readMyReplies(ctx, caller, myRepliesRead{
				reply: true, agent: true, state: myRepliesStateInbox, trees: trees,
			}))
		}),
	}
	if narrowing.dismissed && !narrowing.asksOnly() {
		started.dismissed = startLandingDatabasePart(parts, "inbox.dismissed", func(ctx context.Context) (*displaymodel.MyRepliesResponse, error) {
			limit := myRepliesDismissedPage
			return landingAddressed(s.readMyReplies(ctx, caller, myRepliesRead{
				reply: true, agent: true, state: myRepliesStateDismissed, limit: &limit, trees: trees,
			}))
		})
		started.answers = startLandingDatabasePart(parts, "inbox.answers", func(ctx context.Context) (*displaymodel.MyAnswersResponse, error) {
			return landingAddressed(s.readMyAnswers(ctx, caller, myAnswersDefaultLimit, 0, historyFilters{}, trees))
		})
	}
	return started
}

// landingInboxPage reads what the Inbox page draws: the caller's threads, which getLanding started
// (startLandingInboxThreads), and when narrowing.column is set, the row the Inbox at narrowing
// opens, picked from the Inbox page's asks and those threads once they have answered, together
// with what the reading column reads of that
// row, in the form and with the trees the request asked for (kept and trees, getLanding).
func (s *server) landingInboxPage(parts *landingDatabaseParts, caller model.Actor, inbox *landingDatabasePart[[]inboxAsk], started landingInboxThreads, narrowing inboxNarrowing, kept, trees bool) *landingInboxPage {
	page := &landingInboxPage{
		Inbox:     inbox.wait(),
		Threads:   started.threads.wait(),
		Dismissed: started.dismissed.wait(),
		Answers:   started.answers.wait(),
	}
	if narrowing.column {
		if opened := s.landingInboxOpened(caller.ID, page.Inbox, page.Threads, page.Dismissed, narrowing); opened.id != "" {
			page.Opened = &opened.id
			page.OpenedReads = s.landingInboxOpenedReads(parts, caller, opened, kept, trees)
		}
	}
	// What the Inbox's texts cite, once every part holding them has answered (landingCited).
	citations := s.newLandingCitations()
	citations.inboxPage(page)
	page.Cited = s.startLandingCited(parts, "inbox", citations).wait()
	return page
}

// landingInboxOpened is the row the Inbox at narrowing opens (inboxOpenRow), picked from the rows
// the page draws it from: the Inbox page's asks, and the threads of the list narrowing
// shows (none for a list of asks alone, dismissed under show=done, and else threads). It is
// no row, its id "", where one of those reads was left out: the page reads that part for itself,
// and what it lists then is no read the landing made.
func (s *server) landingInboxOpened(viewer string, inbox []inboxAsk, threads, dismissed *displaymodel.MyRepliesResponse, narrowing inboxNarrowing) inboxPickRow {
	if inbox == nil {
		return inboxPickRow{}
	}
	var rows []displaymodel.MyReplyRow
	switch {
	case narrowing.asksOnly():
	case narrowing.dismissed:
		if dismissed == nil {
			return inboxPickRow{}
		}
		rows = dismissed.Rows
	case threads == nil:
		return inboxPickRow{}
	default:
		rows = threads.Rows
	}
	return inboxOpenRow(viewer, s.clock().Now(), inbox, rows, narrowing)
}

// landingInboxOpenedReads reads what the reading column reads of row as it draws it (the type
// landingInboxOpenedReads says which reads each kind of row makes), each field through the loader
// of the route it stands in for and a database part of its own (startLandingDatabasePart), so a
// read that failed leaves that field null and no other. An issue, a document or an ask gone since
// the list read the row answers the not-found its route answers, which leaves its field null and
// warns of nothing. kept and trees are the form and the trees the request asked for (getLanding).
// It answers nil for a row the column draws from the row alone, a question in no document, and for
// an approval request, whose column's reads this part does not carry.
//
// Each read starts as soon as what names it is in. An ask's thread names its document and its
// issue only once its own read has answered. A thread in a project document that names no anchor
// names that document only once the document's read has, and with it the owner of its comments
// where the thread is on no issue. The document the column opens is the row the issue's read
// carries where it is one of the issue's (landingInboxOpenedDocument), so the document waits on the
// issue's read, and its text and its blocks wait on the document.
//
// The comments reuse their route's retained bytes and watermark. The artifact and the document's
// own asks share a display-tree reader, as the document page shapes its own (landingDocumentPage).
func (s *server) landingInboxOpenedReads(parts *landingDatabaseParts, caller model.Actor, row inboxPickRow, kept, trees bool) *landingInboxOpenedReads {
	pool := s.deps.Store.Pool
	reads := &landingInboxOpenedReads{}
	// The document the column opens the row in, "" where it opens none.
	var opens string
	thread := row.thread
	switch {
	case row.ask != nil:
		// The column's own order (subjectOf in ReadingPane.tsx): an approval request is drawn as
		// one whatever block it names, and a question that names no block, or no document for
		// its block, is the card it draws from the row.
		ask := row.ask
		if (ask.Kind == "approval" && ask.Approval != nil) || !isDecisionBlock(&ask.Ask) {
			return nil
		}
		reads.IssueKey, opens = ask.IssueKey, ask.BlockArtifact.ID
	case thread.Kind == myReplyKindAgent:
		if thread.Session == nil {
			return nil
		}
		session := thread.Session.ID
		reads.SessionID = &session
		reads.AgentMessages = startLandingDatabasePart(parts, "inbox.opened_reads.agent_messages", func(ctx context.Context) ([]agentConversationRead, error) {
			return s.loadAgentMessages(ctx, caller, session, trees)
		}).wait()
		return reads
	case thread.Kind == "message":
		// The column reads a message thread by its issue, and draws nothing of a row on none.
		if thread.Issue == nil {
			return nil
		}
		reads.IssueKey = &thread.Issue.Key
	case thread.Kind == "ask":
		id := thread.ThreadID
		reads.AskThread = startLandingDatabasePart(parts, "inbox.opened_reads.ask_thread", func(ctx context.Context) (*askRead, error) {
			return landingAddressed(s.loadAskRead(ctx, caller, id, trees))
		}).wait()
		// An ask written as a decision block opens the document holding it, as the question does
		// (AskThreadPane in ThreadPane.tsx). The column learns that from this read, so a read
		// that failed opens no document here either.
		if read := reads.AskThread; read != nil && isDecisionBlock(&read.Ask.Ask) {
			reads.IssueKey, opens = read.Ask.IssueKey, read.Ask.BlockArtifact.ID
		}
	case thread.Kind == "comment":
		if thread.Issue != nil {
			reads.IssueKey = &thread.Issue.Key
		}
		if anchor := thread.Anchor; anchor != nil && anchor.ArtifactID != "" {
			reads.ArtifactID = &anchor.ArtifactID
			// The column opens the document only at a block it can place the thread under: an
			// orphaned anchor, and one that names no block, is the thread alone with its quote.
			if !anchor.Orphaned && anchor.BlockID != nil {
				opens = anchor.ArtifactID
			}
		}
	default:
		return nil
	}

	var issue *landingDatabasePart[*issueDetail]
	if reads.IssueKey != nil {
		key := *reads.IssueKey
		issue = startLandingDatabasePart(parts, "inbox.opened_reads.issue", func(ctx context.Context) (*issueDetail, error) {
			return landingAddressed(s.loadIssueDetail(ctx, caller, key, trees, true))
		})
	}
	var asks *landingDatabasePart[[]issueAskRow]
	var documentAsks *landingDatabasePart[[]model.Ask]
	var found *landingDatabasePart[*model.Artifact]
	if opens != "" {
		reads.ArtifactID = &opens
		// The asks of the document's owner, as the column names it: the issue reads names where
		// it names one, and the document itself where it names none.
		if reads.IssueKey != nil {
			key := *reads.IssueKey
			asks = startLandingDatabasePart(parts, "inbox.opened_reads.asks", func(ctx context.Context) ([]issueAskRow, error) {
				// With no thread, as the document reads its owner's asks.
				return s.loadIssueAskRows(ctx, caller, issueOwner(key), "all", false, trees)
			})
		} else {
			documentAsks = startLandingDatabasePart(parts, "inbox.opened_reads.document_asks", func(ctx context.Context) ([]model.Ask, error) {
				asks, _, err := s.queryOwnerAsks(ctx, pool, caller, documentOwner(opens), "all")
				return asks, err
			})
		}
	} else if thread != nil && thread.Document != nil && thread.Anchor == nil {
		// A thread in a project document that names no anchor: the column finds the document by
		// its address (useProjectArtifact in ThreadBody.tsx), and reads the thread's comments, or
		// for an ask's thread its unread set, under the id that read answers.
		target, slug := artifactTarget{Project: thread.Document.Project}, thread.Document.Slug
		found = startLandingDatabasePart(parts, "inbox.opened_reads.artifact", func(ctx context.Context) (*model.Artifact, error) {
			return landingAddressed(liveArtifact(s.loadArtifactByDocumentReference(ctx, pool, target, slug)))
		})
	}
	// The owner's whole list, read as everyReader, as the comments routes read it (getLanding
	// says why): the issue's where the thread is on one, else its document's.
	startComments := func() *landingDatabasePart[*landingCommentRead] {
		owner := documentOwner(deref(reads.ArtifactID))
		if reads.IssueKey != nil {
			owner = issueOwner(*reads.IssueKey)
		}
		return startLandingDatabasePart(parts, "inbox.opened_reads.comments", func(ctx context.Context) (*landingCommentRead, error) {
			return s.readLandingComments(ctx, owner, trees)
		})
	}
	var messages *landingDatabasePart[[]messageRead]
	var comments *landingDatabasePart[*landingCommentRead]
	switch {
	case thread == nil:
	case thread.Kind == "message":
		key := *reads.IssueKey
		messages = startLandingDatabasePart(parts, "inbox.opened_reads.messages", func(ctx context.Context) ([]messageRead, error) {
			return s.loadIssueMessages(ctx, caller, key, trees)
		})
	case thread.Kind == "comment" && (reads.IssueKey != nil || reads.ArtifactID != nil):
		comments = startComments()
	}

	reader := s.readDisplayTrees(parts.request, trees)
	reads.Issue = issue.wait()
	if opens != "" {
		s.landingInboxOpenedDocument(parts, reads, opens, reader, kept, trees)
	} else if artifact := found.wait(); artifact != nil {
		reads.ArtifactID = &artifact.ID
		reads.Artifact = &artifactRead{Artifact: *artifact}
		reads.Artifact.shape(reader)
		// A comment thread on no issue, whose comments are its document's: the read above named
		// that document.
		if thread.Kind == "comment" && comments == nil {
			comments = startComments()
		}
	}
	reads.Asks = asks.wait()
	reads.DocumentAsks = shapedAsks(documentAsks.wait(), reader)
	reads.Messages = messages.wait()
	if read := comments.wait(); read != nil {
		reads.Comments, reads.commentCitations = read.body, read.citations
	}
	reader.resolve()
	return reads
}

// landingInboxOpenedDocument reads into reads the document id the reading column opens a row in,
// as the column reads it (useDocumentAtBlock in web/src/features/inbox/PaneDocument.tsx): the
// artifact, then its text and its blocks; landingInboxOpenedReads reads the asks of its owner
// beside them. The artifact is the row the issue read already carries where the document is one of
// the issue's, the same row GET /api/v1/artifacts/{id} reads (startLandingIssueDocument says why),
// so reads.Issue is the issue's answer, nil where reads names no issue or its read failed; it is
// its route's own read otherwise, and a document that could not be read reads no text and no
// blocks. reader is the part's, which an artifact read here is shaped over.
func (s *server) landingInboxOpenedDocument(parts *landingDatabaseParts, reads *landingInboxOpenedReads, id string, reader *displayTreeReader, kept, trees bool) {
	if reads.Issue != nil {
		if artifact := reads.Issue.artifact(id); artifact != nil {
			reads.Artifact = artifact
		}
	}
	if reads.Artifact == nil {
		artifact := startLandingDatabasePart(parts, "inbox.opened_reads.artifact", func(ctx context.Context) (*model.Artifact, error) {
			return landingAddressed(liveArtifact(s.loadArtifact(ctx, s.deps.Store.Pool, id)))
		}).wait()
		if artifact == nil {
			return
		}
		reads.Artifact = &artifactRead{Artifact: *artifact}
		reads.Artifact.shape(reader)
	}
	artifact := reads.Artifact.Artifact
	// No blocks beside the text: the document's blocks are a field of their own.
	text := startLandingDatabasePart(parts, "inbox.opened_reads.text", func(ctx context.Context) (*artifactText, error) {
		return landingAddressed(s.loadArtifactText(ctx, artifact, false, kept, trees))
	})
	blocks := startLandingDatabasePart(parts, "inbox.opened_reads.blocks", func(ctx context.Context) ([]model.ArtifactBlock, error) {
		return s.loadArtifactBlocks(ctx, artifact)
	})
	reads.Text = text.wait()
	reads.Blocks = blocks.wait()
}
