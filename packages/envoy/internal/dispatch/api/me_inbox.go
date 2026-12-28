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

	"github.com/jackc/pgx/v5"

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

type meInboxQuery struct {
	asOfQuery
	Shape     string   `query:"shape" enum:"list,counts" default:"list"`
	State     string   `query:"state" enum:"inbox,unread" default:"inbox"`
	WaitingOn string   `query:"waiting_on"`
	Type      []string `query:"type" enum:"question,decision,approval,thread"`
	Issue     string   `query:"issue"`
	Artifact  string   `query:"artifact"`
}

const meInboxShapeCounts = "counts"

type meInbox struct {
	Items  []meInboxEntry `json:"items"`
	Counts meInboxCounts  `json:"counts"`
	Total  *int           `json:"total,omitempty"`
}

type meInboxEntry struct {
	Kind         string                   `json:"kind" enum:"ask,thread"`
	Type         string                   `json:"type" enum:"question,decision,approval,thread"`
	At           string                   `json:"at"`
	Ask          *meInboxAsk              `json:"ask,omitempty"`
	Thread       *displaymodel.MyReplyRow `json:"thread,omitempty"`
	PriorityRank *meInboxPriorityRank     `json:"priority_rank,omitempty"`
}

type meInboxAsk struct {
	inboxAsk
	OpenedEventID int64 `json:"opened_event_id"`
}

type meInboxPriorityRank struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Rank string `json:"rank"`
}

type meInboxCounts struct {
	AsksWaiting   int            `json:"asks_waiting"`
	ThreadsUnread int            `json:"threads_unread"`
	NeedsYou      int            `json:"needs_you"`
	ByType        map[string]int `json:"by_type"`
}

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
		HidesRows: viewerHidesRows(ctx),
	}
	if artifact != nil {
		request.Artifact = *artifact
	}
	var person string
	switch query.WaitingOn {
	case "", "me":
		request.WaitingOn, person = inbox.WaitingOnMe, caller.ID
	case "anyone":
		request.WaitingOn = inbox.WaitingOnAnyone
	default:
		mode, login, err := s.inboxAssigneeFilter(ctx, query.WaitingOn, caller)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if mode != "login" {
			s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "waiting_on must be me, anyone or a person's email"))
			return
		}
		request.WaitingOn, person = login, login
	}
	var shape readShape
	if request.CountsOnly {
		shape.members = append(shape.members, readShapeMember{"shape", meInboxShapeCounts})
	}
	noteReadShape(ctx, shape)
	var page inbox.Page
	var known knownPastWaits
	if _, atCut := asof.CutFrom(ctx); atCut {
		page, known, err = s.readMyInboxAtTheCut(ctx, request, person)
	} else {
		page, err = inbox.Read(ctx, s.deps.Store.Pool, request)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	body, err := s.shapeMeInbox(ctx, page, request, known)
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

func (s *server) readMyInboxAtTheCut(ctx context.Context, request inbox.Request, person string) (inbox.Page, knownPastWaits, error) {
	if _, limited := restrictedPersonViewer(ctx); !limited || request.CountsOnly {
		page, err := inbox.ReadAtCut(ctx, s.deps.Store.Pool, request)
		if err != nil || page.Viewer.Open || request.CountsOnly {
			return page, knownPastWaits{everyone: page.Viewer.Open}, err
		}
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return inbox.Page{}, knownPastWaits{}, err
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return inbox.Page{}, knownPastWaits{}, err
	}
	request.HidesRows = viewerHidesRows(ctx)
	waits, err := readPastWaits(ctx, tx, person)
	if err != nil {
		return inbox.Page{}, knownPastWaits{}, err
	}
	known, err := readKnownPastWaits(ctx, tx, viewer, waits)
	if err != nil {
		return inbox.Page{}, knownPastWaits{}, err
	}
	if !viewer.Open && person != "" && person != viewer.Person {
		request.AskIDs = make([]string, 0, len(waits))
		for _, wait := range waits {
			if known.has(wait.ask) {
				request.AskIDs = append(request.AskIDs, wait.ask)
			}
		}
	}
	page, err := inbox.ReadAtCut(ctx, tx, request)
	if err != nil {
		return inbox.Page{}, knownPastWaits{}, err
	}
	return page, known, tx.Commit(ctx)
}

const meInboxChunkEntries = 32

func (s *server) writeMeInbox(w http.ResponseWriter, r *http.Request, body meInbox) {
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
	if answerNotModified(w, r, sightedTag(r.Context(), quotedTag(tag.Sum(nil)))) {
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

const meInboxDecodeRows = 64

func (s *server) shapeMeInbox(ctx context.Context, page inbox.Page, request inbox.Request, known knownPastWaits) (meInbox, error) {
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
	identity := projectionViewer(ctx)
	page.Viewer.Person, page.Viewer.Session = identity.Person, identity.Session
	page.Viewer.HeldTo, page.Viewer.Restricted = identity.HeldTo, !page.Viewer.Open
	recordAnswerViewer(ctx, page.Viewer)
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
		reads, ranks, err := s.decodeInboxAsks(withHeldViewer(groupCtx, page.Viewer), page.Asks, request.RewriteBound)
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
		if asks, err = s.shapeInboxAsks(groupCtx, page.Viewer, reads, s.askRouteReachReader(groupCtx), reader); err != nil {
			return err
		}
		askRanks = ranks
		reader.resolve()
		return s.inboxAtTheCutUnder(ctx, asks, request.Trees, meInboxAskPlaces(page.Entries), known)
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

func meInboxAskPlaces(entries []inbox.Entry) func(int) string {
	places := map[int]string{}
	for position, entry := range entries {
		if entry.Kind == inbox.KindAsk {
			places[entry.Index] = fmt.Sprintf("/items/%d/ask", position)
		}
	}
	return func(index int) string { return places[index] }
}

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
		thread, err := decodeAskThreadParts(ctx, row)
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
	reaches := make([]*askReach, len(reads))
	replies := make([][]model.Comment, len(reads))
	for index := range reads {
		pointers[index], reaches[index] = &reads[index].ask.Ask, &reads[index].thread.reach
		replies[index] = reads[index].thread.replies
	}
	if err := hideClaimants(ctx, s.deps.Store.Pool, reaches); err != nil {
		return nil, nil, err
	}
	if err := s.hideCommentRecipients(ctx, s.deps.Store.Pool, replies...); err != nil {
		return nil, nil, err
	}
	if !atCut {
		applyAskBacklinkCounts(pointers, counts)
		applyAskPartIDs(pointers, parts.IDs(pointers))
		applyAskRewrites(pointers, rewrites)
	}
	return reads, ranks, nil
}

func decodeAskThreadParts(ctx context.Context, row inbox.AskRow) (askThreadParts, error) {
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
	var seesStatusProject func(string) bool
	if viewerHidesRows(ctx) {
		seesStatusProject = projectSeen(ctx)
	}
	for kind, records := range map[refs.ItemKind][]inbox.Record{refs.ItemAsk: row.AskBlocks, refs.ItemComment: row.CommentBlocks} {
		for _, record := range records {
			replyID, block, err := refs.ScanReplyBlock(record, kind, seesStatusProject)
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

const (
	commentSideKindColumn = 12
	commentSideFields     = 13
)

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
