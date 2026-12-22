package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"golang.org/x/sync/errgroup"
)

// meInboxQuery is GET /api/v2/me/inbox's query. The route is a report, not a list (INFRA-2946's
// R1, routes_v2_shape_test.go): it answers every entry and takes no limit, offset or project, which
// the page applies in the browser.
type meInboxQuery struct {
	// asOfQuery is the past time the read answers as of (decision 18 of INFRA-1152's plan).
	asOfQuery
	// Shape is list, every entry, their total and the counts, or counts, the counts alone, read by
	// two statements that build no entry and answer no total.
	Shape string `query:"shape" enum:"list,counts" default:"list"`
	// State narrows the thread entries: inbox, every thread in the Inbox, or unread. Every ask
	// entry is kept under both.
	State string `query:"state" enum:"inbox,unread" default:"inbox"`
	// WaitingOn decides whose asks: me, one person's email, or anyone.
	WaitingOn string `query:"waiting_on"`
	// Type keeps the entries of these types.
	Type []string `query:"type" enum:"question,decision,approval,thread"`
	// Issue and Artifact keep one owner's entries, at most one of them.
	Issue    string `query:"issue"`
	Artifact string `query:"artifact"`
}

// meInboxShapeCounts is the shape that answers the counts alone, with no total; the default, list,
// answers every entry and their total beside them.
const meInboxShapeCounts = "counts"

// meInbox is the body GET /api/v2/me/inbox answers.
type meInbox struct {
	Items  []meInboxEntry `json:"items"`
	Counts meInboxCounts  `json:"counts"`
	// Total counts the entries the query keeps; shape=counts, which builds no entry, leaves it out.
	Total *int `json:"total,omitempty"`
}

// meInboxEntry is one entry: an ask that waits on somebody, carrying the item GET /api/v1/inbox
// answers for it, or a thread or agent conversation of the reader's, carrying the item GET
// /api/v2/me/threads answers for it. An entry whose issue advances no live priority carries no
// priority_rank, so the answer spends no bytes on a rank it does not have.
type meInboxEntry struct {
	Kind         string                   `json:"kind" enum:"ask,thread"`
	Type         string                   `json:"type" enum:"question,decision,approval,thread"`
	At           string                   `json:"at"`
	Ask          *meInboxAsk              `json:"ask,omitempty"`
	Thread       *displaymodel.MyReplyRow `json:"thread,omitempty"`
	PriorityRank *meInboxPriorityRank     `json:"priority_rank,omitempty"`
}

// meInboxAsk is an ask entry's item: the item GET /api/v1/inbox answers for the ask, with its
// opened_event_id a value, as every ask of /api/v2 carries it (dispatch://INFRA-4071/spec R6),
// where model.Ask's is a pointer the /api/v1 document leaves optional. Its JSON is the /api/v1
// item's, byte for byte.
type meInboxAsk struct {
	inboxAsk
	OpenedEventID int64 `json:"opened_event_id"`
}

// meInboxPriorityRank is the highest-ranked live priority an entry's issue advances.
type meInboxPriorityRank struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Rank string `json:"rank"`
}

// meInboxCounts are the reader's whole Inbox, whatever the query narrows.
type meInboxCounts struct {
	AsksWaiting   int            `json:"asks_waiting"`
	ThreadsUnread int            `json:"threads_unread"`
	NeedsYou      int            `json:"needs_you"`
	ByType        map[string]int `json:"by_type"`
}

// listMyInboxV2 answers GET /api/v2/me/inbox from one read (inbox.Read), two statements side by
// side over one snapshot: it reads the page's rows, decodes each record with the scanner of the
// older read it was spliced from, and shapes the rows with those reads' shape halves
// (shapeInboxAsks, shapeMyReplyRows), so an entry is the item the older read answers.
func (s *server) listMyInboxV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	query := v2Query[meInboxQuery](r)
	if query.Issue != "" && query.Artifact != "" {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "issue and artifact name two owners; name at most one"))
		return
	}
	// The owner is read as the thread reads read it, so an artifact that is no document id is
	// refused here rather than reaching the statement's uuid cast.
	issue, artifact, err := parseThreadOwner(query.Issue, query.Artifact)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	credential, err := s.requestCredentialArgument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	request := inbox.Request{
		Reader: caller.ID, Who: caller, Credential: credential, State: query.State,
		Types: query.Type, Issue: issue,
		CountsOnly: query.Shape == meInboxShapeCounts, Trees: wantsDisplayTrees(r), RewriteBound: askRewriteBound(),
	}
	if artifact != nil {
		request.Artifact = *artifact
	}
	switch query.WaitingOn {
	case "", inbox.WaitingOnMe:
		request.WaitingOn = inbox.WaitingOnMe
	case inbox.WaitingOnAnyone:
		request.WaitingOn = inbox.WaitingOnAnyone
	default:
		// A person by email, or me with spaces around it. inboxAssigneeFilter reads unassigned, and
		// a value of spaces alone, as no person, which waitingOf would read as the reader.
		mode, login, err := s.inboxAssigneeFilter(ctx, query.WaitingOn, caller)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if mode != "login" {
			s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "waiting_on must be me, anyone or a person's email"))
			return
		}
		request.WaitingOn = login
	}
	// The counts are a form of the route's read of their own (read_shape=shape=counts); the list,
	// its default form, notes no member, and at a cut noteReadShape adds as_of=set.
	var shape readShape
	if request.CountsOnly {
		shape.members = append(shape.members, readShapeMember{"shape", meInboxShapeCounts})
	}
	noteReadShape(ctx, shape)
	page, err := inbox.Read(ctx, s.deps.Store.Pool, request)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	body, err := s.shapeMeInbox(ctx, page, request)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set(contracts.DispatchAsOfHeader, page.AsOf.UTC().Format(time.RFC3339Nano))
	if page.Absent != nil {
		leaveOut(ctx, page.Absent...)
		WriteJSON(w, http.StatusOK, body)
		return
	}
	s.writeMeInbox(w, r, body)
}

// meInboxChunkEntries is how many entries one worker of writeMeInbox encodes and hashes. It is
// fixed, not a share of the processors, so one answer is cut into the same chunks, and so has the
// same tag, on every server.
const meInboxChunkEntries = 32

// writeMeInbox writes body as WriteJSON writes it, byte for byte, under an ETag of its own: its
// entries are encoded in chunks of meInboxChunkEntries side by side, each chunk hashed by the
// worker that encoded it, and the tag is the SHA-256 of the hashes of the answer's pieces in their
// order. The answer of a heavy reader is over a megabyte, which one encoder takes milliseconds to
// encode and the conditional-read layer (tagAnswers) would then copy and hash again on its own; a
// route that sets its tag passes that layer as written. Like the layer's tag, this one changes
// whenever a byte of the answer does, so a re-read that names it is answered 304 while the
// reader's answer is unchanged, and it is one tag for every content coding, as a route's own tag is.
func (s *server) writeMeInbox(w http.ResponseWriter, r *http.Request, body meInbox) {
	// The answer with no entry opens with the items' brackets; the entries go between them.
	empty, err := json.Marshal(meInbox{Items: []meInboxEntry{}, Counts: body.Counts, Total: body.Total})
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("encode the inbox answer: %w", err))
		return
	}
	const opening = `{"items":[`
	if !bytes.HasPrefix(empty, []byte(opening+"]")) {
		s.writeHandlerError(w, r, fmt.Errorf("encode the inbox answer: it opens %.20q, not with its items", empty))
		return
	}
	head, tail := empty[:len(opening)], append(empty[len(opening):], '\n')
	chunks := make([][]byte, (len(body.Items)+meInboxChunkEntries-1)/meInboxChunkEntries)
	sums := make([][sha256.Size]byte, len(chunks))
	var group errgroup.Group
	group.SetLimit(runtime.GOMAXPROCS(0))
	for index := range chunks {
		group.Go(func() error {
			entries := body.Items[index*meInboxChunkEntries : min((index+1)*meInboxChunkEntries, len(body.Items))]
			encoded, err := json.Marshal(entries)
			if err != nil {
				return fmt.Errorf("encode the inbox answer: %w", err)
			}
			chunks[index] = encoded[1 : len(encoded)-1]
			sums[index] = sha256.Sum256(chunks[index])
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tag := sha256.New()
	for _, piece := range [][]byte{head, tail} {
		sum := sha256.Sum256(piece)
		tag.Write(sum[:])
	}
	for index := range sums {
		tag.Write(sums[index][:])
	}
	if answerNotModified(w, r, quotedTag(tag.Sum(nil))) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(head)
	for index, chunk := range chunks {
		if index > 0 {
			_, _ = w.Write([]byte{','})
		}
		_, _ = w.Write(chunk)
	}
	_, _ = w.Write(tail)
}

// meInboxDecodeRows is how many thread rows one worker of shapeMeInbox decodes and shapes: a heavy
// reader's Inbox holds hundreds, which one worker took milliseconds to decode after both halves
// were read.
const meInboxDecodeRows = 64

// shapeMeInbox decodes page and shapes its entries in the read's order. The ask entries, the agent
// entries and each meInboxDecodeRows of the thread entries are decoded and shaped side by side, as
// the halves are read side by side (inbox.Read): each touches its own rows, each run of thread
// rows decodes its records apart (inbox.ThreadRowsApart), and the gates and the sessions' names,
// which several read, are decoded before them. None sends a statement: the ask shape reads the
// trees the statement already read (primeDisplayTrees) and the thread shape builds its subjects'
// readings where they stand.
func (s *server) shapeMeInbox(ctx context.Context, page inbox.Page, request inbox.Request) (meInbox, error) {
	body := meInbox{
		Items: []meInboxEntry{},
		Counts: meInboxCounts{
			AsksWaiting: page.Counts.AsksWaiting, ThreadsUnread: page.Counts.ThreadsUnread,
			NeedsYou: page.Counts.NeedsYou, ByType: page.Counts.ByType,
		},
	}
	if request.CountsOnly {
		return body, nil
	}
	total := page.Total
	body.Total = &total
	if len(page.Entries) == 0 {
		return body, nil
	}
	gates, err := decodeInboxGates(page.Gates)
	if err != nil {
		return meInbox{}, err
	}
	// Gates are shared by ask and thread rows. Fill their reasons once, before shaping rows
	// concurrently, without fetching or writing trees outside the Inbox snapshot.
	shapeBuilt(request.Trees, func(reader *displayTreeReader) {
		for _, gate := range gates {
			registerApprovalGateTrees(reader, gate)
		}
	})
	titles, err := decodeInboxTitles(page.Titles)
	if err != nil {
		return meInbox{}, err
	}
	threadGates := gates
	if request.State != inbox.StateInbox {
		threadGates = nil
	}
	var asks []inboxAsk
	var askRanks []*meInboxPriorityRank
	var agents []displaymodel.MyReplyRow
	threads := make([]displaymodel.MyReplyRow, len(page.Threads))
	threadRanks := make([]*meInboxPriorityRank, len(page.Threads))
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		reads, ranks, err := s.decodeInboxAsks(groupCtx, page.Asks, request.RewriteBound)
		if err != nil {
			return err
		}
		for index := range reads {
			if issue := reads[index].ask.Issue; issue != nil {
				reads[index].ask.ApprovalGate = gates[issue.Key]
			}
		}
		reader := s.readDisplayTrees(groupCtx, request.Trees)
		if request.Trees {
			stored, err := decodeInboxTrees(page.Trees)
			if err != nil {
				return err
			}
			reader.primeDisplayTrees(stored)
		}
		asks, askRanks = shapeInboxAsks(reads, s.askRouteReachReader(groupCtx), reader), ranks
		reader.resolve()
		return s.inboxAtTheCutUnder(ctx, asks, request.Trees, meInboxAskPlaces(page.Entries))
	})
	group.Go(func() error {
		shaped := make([]displaymodel.MyReplyRow, len(page.Agents))
		for index, row := range page.Agents {
			var err error
			if shaped[index], err = scanMyAgentRow(row.Row, s.deps.Origins); err != nil {
				return err
			}
		}
		shapeMyReplyRows(shaped, nil, titles, request.Trees)
		agents = shaped
		return nil
	})
	for start := 0; start < len(page.Threads); start += meInboxDecodeRows {
		end := min(start+meInboxDecodeRows, len(page.Threads))
		group.Go(func() error {
			decoded, ranks, err := s.decodeInboxThreads(inbox.ThreadRowsApart(page.Threads[start:end]))
			if err != nil {
				return err
			}
			shapeMyReplyRows(decoded, threadGates, titles, request.Trees)
			copy(threads[start:end], decoded)
			copy(threadRanks[start:end], ranks)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return meInbox{}, err
	}
	_, atCut := asof.CutFrom(ctx)
	for position, entry := range page.Entries {
		item := meInboxEntry{Kind: inbox.KindThread, Type: entry.Type, At: timestampValue(entry.At)}
		switch entry.Kind {
		case inbox.KindAsk:
			ask := asks[entry.Index]
			// decodeInboxAsks refuses an ask with no identity event, so the pointer is set.
			item.Kind, item.PriorityRank = inbox.KindAsk, askRanks[entry.Index]
			item.Ask = &meInboxAsk{inboxAsk: ask, OpenedEventID: *ask.OpenedEventID}
			if atCut {
				leaveOut(ctx, fmt.Sprintf("/items/%d/priority_rank", position))
			}
		case inbox.KindThread:
			item.Thread, item.PriorityRank = &threads[entry.Index], threadRanks[entry.Index]
		case inbox.KindAgent:
			item.Thread = &agents[entry.Index]
		}
		body.Items = append(body.Items, item)
	}
	return body, nil
}

// meInboxAskPlaces is the place of each ask entry's item in the answer, by its index among the
// page's asks, which a read at a cut names the members it leaves out under.
func meInboxAskPlaces(entries []inbox.Entry) func(int) string {
	places := map[int]string{}
	for position, entry := range entries {
		if entry.Kind == inbox.KindAsk {
			places[entry.Index] = fmt.Sprintf("/items/%d/ask", position)
		}
	}
	return func(index int) string { return places[index] }
}

// decodeInboxAsks decodes each ask row's records with the scanners of listInbox's read half: its
// row, the details a read of asks a person is shown carries (identity event, reference count, part
// ids, rewrite), its thread's parts, and its priority rank.
func (s *server) decodeInboxAsks(ctx context.Context, rows []inbox.AskRow, bound time.Duration) ([]inboxAskRead, []*meInboxPriorityRank, error) {
	reads := make([]inboxAskRead, len(rows))
	ranks := make([]*meInboxPriorityRank, len(rows))
	pointers := make([]*model.Ask, len(rows))
	counts := map[string]int{}
	parts := refs.AskPartRows{}
	rewrites := map[string]model.TextRewrite{}
	_, atCut := asof.CutFrom(ctx)
	for index, row := range rows {
		var opened *int64
		var rankID, rankTitle, rankRank, scope *string
		ask, err := scanInboxAsk(row.Row, &opened, &rankID, &rankTitle, &rankRank, &scope)
		if err != nil {
			return nil, nil, err
		}
		if opened == nil {
			return nil, nil, missingAskOpenedEvent(ask.ID)
		}
		ask.OpenedEventID = opened
		ask.Scope = model.ScopeNamed(scope)
		if rankID != nil {
			ranks[index] = &meInboxPriorityRank{ID: *rankID, Name: derefString(rankTitle), Rank: derefString(rankRank)}
		}
		thread, err := decodeAskThreadParts(row)
		if err != nil {
			return nil, nil, err
		}
		if !atCut {
			if row.Backlinks.Held() {
				var id string
				var count int
				if err := row.Backlinks.Scan(&id, &count); err != nil {
					return nil, nil, fmt.Errorf("read an ask's reference count: %w", err)
				}
				counts[id] = count
			}
			if row.Parts.Held() {
				if err := parts.Scan(row.Parts); err != nil {
					return nil, nil, err
				}
			}
			if row.Rewrite.Held() {
				if err := scanAskRewrite(row.Rewrite, bound, rewrites); err != nil {
					return nil, nil, fmt.Errorf("read an ask's rewrite: %w", err)
				}
			}
		}
		reads[index] = inboxAskRead{ask: ask, thread: thread}
	}
	for index := range reads {
		pointers[index] = &reads[index].ask.Ask
	}
	if !atCut {
		applyAskBacklinkCounts(pointers, counts)
		applyAskPartIDs(pointers, parts.IDs(pointers))
		applyAskRewrites(pointers, rewrites)
	}
	return reads, ranks, nil
}

// decodeAskThreadParts decodes an ask row's thread records as readAskThreadParts reads them: its
// replies, each with its mentions, attempts and block, its rewordings, followers and reach.
func decodeAskThreadParts(row inbox.AskRow) (askThreadParts, error) {
	parts := askThreadParts{replies: []model.Comment{}, edits: []model.AskEdit{}, followers: []model.AskFollower{}}
	replyScopes := make(map[string]model.TextScope, len(row.Replies))
	for _, record := range row.Replies {
		var askID string
		var bodyScope, blockScope *string
		comment, err := scanComment(record, &askID, &bodyScope, &blockScope)
		if err != nil {
			return askThreadParts{}, fmt.Errorf("scan inbox ask reply: %w", err)
		}
		comment.Scope = model.ScopeNamed(bodyScope)
		replyScopes[comment.ID] = model.ScopeNamed(blockScope)
		parts.replies = append(parts.replies, comment)
	}
	sides := make(map[string]commentSideRows)
	for _, record := range row.ReplySides {
		if err := addCommentSideRow(record, commentSideKindColumn, commentSideFields, sides); err != nil {
			return askThreadParts{}, err
		}
	}
	blocks := map[refs.ItemKind]map[string]*model.ReplyBlock{refs.ItemAsk: {}, refs.ItemComment: {}}
	for kind, records := range map[refs.ItemKind][]inbox.Record{refs.ItemAsk: row.AskBlocks, refs.ItemComment: row.CommentBlocks} {
		for _, record := range records {
			replyID, block, err := refs.ScanReplyBlock(record, kind)
			if err != nil {
				return askThreadParts{}, err
			}
			blocks[kind][replyID] = block
		}
	}
	for index := range parts.replies {
		comment := &parts.replies[index]
		side := sides[comment.ID]
		comment.Mentions, comment.Deliveries = side.mentions, side.deliveries
		if comment.Mentions == nil {
			comment.Mentions = []model.Mention{}
		}
		if comment.Deliveries == nil {
			comment.Deliveries = []model.CommentDelivery{}
		}
		if comment.RepliesToBlock != nil && comment.ReplyBlock == nil {
			if block, read := blocks[replyBlockOwner(*comment.RepliesToBlock)][comment.ID]; read {
				comment.ReplyBlock = block
			}
		}
		if comment.ReplyBlock != nil {
			comment.ReplyBlock.Scope = replyScopes[comment.ID]
		}
	}
	for _, record := range row.Edits {
		_, edit, err := scanAskEdit(record)
		if err != nil {
			return askThreadParts{}, err
		}
		parts.edits = append(parts.edits, edit)
	}
	for _, record := range row.Followers {
		_, follower, err := scanAskFollower(record)
		if err != nil {
			return askThreadParts{}, err
		}
		parts.followers = append(parts.followers, follower)
	}
	if row.Reach.Held() {
		_, reach, err := scanAskReach(row.Reach)
		if err != nil {
			return askThreadParts{}, err
		}
		parts.reach = reach
	}
	return parts, nil
}

// commentSideKindColumn and commentSideFields are where a record of inboxsql.CommentSideTables
// holds its kind, the column named mention, and how many fields it holds: its columns
// (inboxsql.CommentDeliveryColumns, twelve) and the kind after them.
const (
	commentSideKindColumn = 12
	commentSideFields     = 13
)

// decodeInboxThreads decodes each thread row's records as readMyReplies reads them, the answer of
// an ask whose newest write by somebody else is that answer included, and each row's priority
// rank.
func (s *server) decodeInboxThreads(rows []inbox.ThreadRow) ([]displaymodel.MyReplyRow, []*meInboxPriorityRank, error) {
	threads := make([]displaymodel.MyReplyRow, len(rows))
	ranks := make([]*meInboxPriorityRank, len(rows))
	for index, row := range rows {
		thread, answerWrite, err := scanMyReplyRow(row.Row, s.deps.Origins)
		if err != nil {
			return nil, nil, err
		}
		if answerWrite && row.Answer.Held() {
			ask, err := scanMyReplyAnswer(row.Answer)
			if err != nil {
				return nil, nil, err
			}
			answerReply(&thread.Reply, ask, s.deps.Origins)
		}
		threads[index] = thread
		if row.Rank.Held() {
			var threadID string
			var id, title, rank *string
			if err := row.Rank.Scan(&threadID, &id, &title, &rank); err != nil {
				return nil, nil, fmt.Errorf("read a thread's priority rank: %w", err)
			}
			if id != nil {
				ranks[index] = &meInboxPriorityRank{ID: *id, Name: derefString(title), Rank: derefString(rank)}
			}
		}
	}
	return threads, ranks, nil
}

// decodeInboxGates builds the approval gate of each issue the page names, as queueApprovalGates
// does, from the records of its three statements.
func decodeInboxGates(records inbox.Gates) (map[string][]displaymodel.ApprovalGateLine, error) {
	if len(records.Versions) == 0 {
		return nil, nil
	}
	facts := approvalFacts{reviews: map[string]model.ArtifactReview{}, requests: map[string]openApprovalRequest{}}
	for _, record := range records.Reviews {
		review, err := docs.ScanReview(record)
		if err != nil {
			return nil, err
		}
		facts.reviews[review.ArtifactID] = review
	}
	for _, record := range records.Requests {
		artifactID, request, err := scanOpenApprovalRequest(record)
		if err != nil {
			return nil, err
		}
		facts.requests[artifactID] = request
	}
	inputs := map[string]*gateInput{}
	for _, record := range records.Versions {
		if err := addGateVersion(record, facts, inputs); err != nil {
			return nil, err
		}
	}
	gates := make(map[string][]displaymodel.ApprovalGateLine, len(inputs))
	fillGates(gates, inputs)
	return gates, nil
}

// decodeInboxTitles reads the stored names of the page's agent sessions. The map is never nil, so
// a session with no stored name is named by its id (delivery.SessionTitle), as readMyReplies
// names it.
func decodeInboxTitles(records []inbox.Record) (map[string]string, error) {
	titles := make(map[string]string, len(records))
	for _, record := range records {
		var session, title string
		if err := record.Scan(&session, &title); err != nil {
			return nil, fmt.Errorf("read a session's name: %w", err)
		}
		titles[session] = title
	}
	return titles, nil
}

// decodeInboxTrees reads the stored display trees of the page's texts, as texttrees reads them.
func decodeInboxTrees(records []inbox.Record) (map[texttrees.Key]json.RawMessage, error) {
	stored := make(map[texttrees.Key]json.RawMessage, len(records))
	for _, record := range records {
		var sum, tree []byte
		var mode int16
		if err := record.Scan(&sum, &mode, &tree); err != nil {
			return nil, fmt.Errorf("read a stored display tree: %w", err)
		}
		if len(sum) != 32 {
			return nil, fmt.Errorf("read a stored display tree of a %d-byte sum", len(sum))
		}
		stored[texttrees.Key{Sum: [32]byte(sum), Mode: pmdoc.DisplayMode(mode)}] = tree
	}
	return stored, nil
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
