package inbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"time"

	inboxops "github.com/sjawhar/envoy/dispatchops/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// Operations binds the operations of the Inbox to handlers that run on the server that server answers.
func Operations(server func() *core.Server) []routing.Binding {
	handle := inboxHandlers{server}
	return []routing.Binding{routing.Bind(inboxops.Read, handle.read, routing.Hooks{})}
}

type inboxHandlers struct{ server func() *core.Server }

func (h inboxHandlers) read(ctx context.Context, in *inboxops.ReadInput) (*inboxops.ReadOutput, error) {
	s := &Server{Server: h.server()}
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	caller := person.(model.Actor)
	if in.Issue != "" && in.Artifact != "" {
		return nil, core.Errorf(apicode.InvalidQuery, "issue and artifact name two owners; name at most one")
	}
	issue, artifact, err := parseThreadOwner(in.Issue, in.Artifact)
	if err != nil {
		return nil, err
	}
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	request := inbox.Request{
		Reader: caller.ID, Who: caller, Credential: credential, State: in.State,
		Types: in.Type, Issue: issue, CheckIns: in.CheckIns,
		CountsOnly: in.Shape == inboxops.ShapeCounts, Trees: in.Trees == "1", RewriteBound: core.AskRewriteBound(),
	}
	if artifact != nil {
		request.Artifact = *artifact
	}
	switch in.WaitingOn {
	case "", inbox.WaitingOnMe:
		request.WaitingOn = inbox.WaitingOnMe
	case inbox.WaitingOnAnyone:
		request.WaitingOn = inbox.WaitingOnAnyone
	default:
		login, _, err := s.InboxAssigneeFilter(ctx, in.WaitingOn, caller)
		if err != nil {
			return nil, err
		}
		if login == nil {
			return nil, core.Errorf(apicode.InvalidQuery, "waiting_on must be me, anyone or a person's email")
		}
		request.WaitingOn = *login
	}
	var shape core.ReadShape
	if request.CountsOnly {
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "shape", Value: inboxops.ShapeCounts})
	}
	core.NoteReadShape(ctx, shape)
	request.Schema = pmdoc.ServedSchema()
	page, err := inbox.Read(ctx, s.Deps.Store.Pool, request)
	if err != nil {
		return nil, err
	}
	shown := ctx
	if !request.CountsOnly {
		shown, _, err = core.WithSnapshotViewer(ctx, page.Viewer)
		if err != nil {
			return nil, err
		}
	}
	body, err := s.shapeMeInbox(shown, page, request)
	if err != nil {
		return nil, err
	}
	answer := &inboxops.ReadOutput{Body: body}
	if page.Absent != nil {
		asof.LeaveOut(ctx, page.Absent...)
	} else {
		sent, _ := routing.RequestOf(ctx)
		if answer, err = conditionalMeInbox(ctx, body, sent.Headers.Values("If-None-Match")); err != nil {
			return nil, err
		}
	}
	answer.AsOf = page.AsOf.UTC().Format(time.RFC3339Nano)
	return answer, nil
}

const meInboxChunkEntries = 32

func conditionalMeInbox(ctx context.Context, body inboxops.MeInbox, ifNoneMatch []string) (*inboxops.ReadOutput, error) {
	empty, err := json.Marshal(inboxops.MeInbox{Items: []inboxops.MeInboxEntry{}, Counts: body.Counts, Total: body.Total})
	if err != nil {
		return nil, fmt.Errorf("encode the inbox answer: %w", err)
	}
	const opening = `{"items":[`
	if !bytes.HasPrefix(empty, []byte(opening+"]")) {
		return nil, fmt.Errorf("encode the inbox answer: it opens %.20q, not with its items", empty)
	}
	head, tail := empty[:len(opening)], append(empty[len(opening):], '\n')
	chunks := make([][]byte, (len(body.Items)+meInboxChunkEntries-1)/meInboxChunkEntries)
	sums := make([][sha256.Size]byte, len(chunks))
	group, _ := duty.NewGroup(ctx, runtime.GOMAXPROCS(0))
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
		return nil, err
	}
	tag := sha256.New()
	for _, piece := range [][]byte{head, tail} {
		sum := sha256.Sum256(piece)
		tag.Write(sum[:])
	}
	for index := range sums {
		tag.Write(sums[index][:])
	}
	answer := &inboxops.ReadOutput{ETag: core.SightedTag(ctx, core.QuotedTag(tag.Sum(nil)))}
	if core.IfNoneMatchMatches(ifNoneMatch, answer.ETag) {
		answer.Status, answer.Body = http.StatusNotModified, []byte{}
		return answer, nil
	}
	size := len(head) + len(chunks) + len(tail)
	for _, chunk := range chunks {
		size += len(chunk)
	}
	encoded := append(make([]byte, 0, size), head...)
	for index, chunk := range chunks {
		if index > 0 {
			encoded = append(encoded, ',')
		}
		encoded = append(encoded, chunk...)
	}
	answer.ContentType, answer.Body = "application/json", append(encoded, tail...)
	return answer, nil
}

const meInboxDecodeRows = 64

func (s *Server) shapeMeInbox(ctx context.Context, page inbox.Page, request inbox.Request) (inboxops.MeInbox, error) {
	body := inboxops.MeInbox{
		Items: []inboxops.MeInboxEntry{},
		Counts: inboxops.MeInboxCounts{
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
		return inboxops.MeInbox{}, err
	}
	texttrees.ShapeBuilt(request.Trees, func(reader *texttrees.Reader) {
		for _, gate := range gates {
			documentkit.RegisterApprovalGateTrees(reader, gate)
		}
	})
	titles, err := decodeInboxTitles(page.Titles)
	if err != nil {
		return inboxops.MeInbox{}, err
	}
	labels, err := decodeInboxLabels(page.Labels)
	if err != nil {
		return inboxops.MeInbox{}, err
	}
	threadGates := gates
	if request.State != inbox.StateInbox {
		threadGates = nil
	}
	var asks []inboxops.InboxAsk
	var askRanks []*inboxops.MeInboxPriorityRank
	var agents []displaymodel.MyReplyRow
	threads := make([]displaymodel.MyReplyRow, len(page.Threads))
	threadRanks := make([]*inboxops.MeInboxPriorityRank, len(page.Threads))
	checkInNow := s.CheckInClock().Now()
	group, groupCtx := duty.NewGroup(ctx, 0)
	group.Go(func() error {
		reads, ranks, err := s.decodeInboxAsks(groupCtx, page.Asks)
		if err != nil {
			return err
		}
		for index := range reads {
			if issue := reads[index].Ask.Issue; issue != nil {
				reads[index].Ask.ApprovalGate = gates[issue.Key]
			}
		}
		reader := s.ReadDisplayTrees(groupCtx, request.Trees)
		if request.Trees {
			stored, err := decodeInboxTrees(page.Trees)
			if err != nil {
				return err
			}
			reader.Prime(request.Schema, stored)
		}
		asks, askRanks = ShapeInboxAsks(reads, s.askRouteReachReader(groupCtx, reads), reader), ranks
		reader.Resolve()
		return s.meInboxAtTheCut(ctx, asks, request.Trees, meInboxAskPlaces(page.Entries))
	})
	group.Go(func() error {
		shaped := make([]displaymodel.MyReplyRow, len(page.Agents))
		for index, row := range page.Agents {
			var err error
			if shaped[index], err = scanMyAgentRow(row.Row, s.Deps.Origins); err != nil {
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
			decoded, ranks, err := s.decodeInboxThreads(ctx, inbox.ThreadRowsApart(page.Threads[start:end]), checkInNow)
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
		return inboxops.MeInbox{}, err
	}
	_, atCut := asof.CutFrom(ctx)
	for position, entry := range page.Entries {
		item := inboxops.MeInboxEntry{Kind: inbox.KindThread, Type: entry.Type, At: apiform.Timestamp(entry.At), Labels: []string{}}
		switch entry.Kind {
		case inbox.KindAsk:
			ask := asks[entry.Index]
			item.Kind, item.PriorityRank = inbox.KindAsk, askRanks[entry.Index]
			item.Ask = &inboxops.MeInboxAsk{InboxAsk: ask, OpenedEventID: *ask.OpenedEventID}
			if ask.Issue != nil {
				item.Labels = labelsOf(labels, ask.Issue.Key)
			}
			if atCut {
				asof.LeaveOut(ctx, fmt.Sprintf("/items/%d/priority_rank", position))
			}
		case inbox.KindThread:
			item.Thread, item.PriorityRank = &threads[entry.Index], threadRanks[entry.Index]
			if issue := item.Thread.Issue; issue != nil {
				item.Labels = labelsOf(labels, issue.Key)
			}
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

func (s *Server) decodeInboxAsks(ctx context.Context, rows []inbox.AskRow) ([]InboxAskRead, []*inboxops.MeInboxPriorityRank, error) {
	reads := make([]InboxAskRead, len(rows))
	ranks := make([]*inboxops.MeInboxPriorityRank, len(rows))
	shown := make([]asks.Shown, len(rows))
	pointers := make([]*asks.Ask, len(rows))
	beside := asks.Beside{Opened: make(map[string]int64, len(rows)), Mentions: map[string]int{}, Reworded: map[string]model.TextRewrite{}}
	parts := refs.AskPartRows{}
	var failed []conversationkit.FailedAttempt
	_, atCut := asof.CutFrom(ctx)
	for index, row := range rows {
		var opened *int64
		var rankID, rankTitle, rankRank, scope *string
		read, err := asks.ScanShown(row.Row, &opened, &rankID, &rankTitle, &rankRank, &scope)
		if err != nil {
			return nil, nil, err
		}
		if opened != nil {
			beside.Opened[read.ID] = *opened
		}
		read.Scope = model.ScopeNamed(scope)
		if rankID != nil {
			ranks[index] = &inboxops.MeInboxPriorityRank{ID: *rankID, Name: core.DerefString(rankTitle), Rank: core.DerefString(rankRank)}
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
				beside.Mentions[id] = count
			}
			if row.Parts.Held() {
				if err := parts.Scan(row.Parts); err != nil {
					return nil, nil, err
				}
			}
			if row.Rewrite.Held() {
				if err := s.AskReads().ScanRewording(row.Rewrite, beside.Reworded); err != nil {
					return nil, nil, fmt.Errorf("read an ask's rewrite: %w", err)
				}
			}
		}
		for reply := range thread.Replies {
			failed = conversationkit.AppendFailedCommentAttempts(failed, thread.Replies[reply].Deliveries)
		}
		shown[index], reads[index].Thread = read, thread
	}
	if err := conversationkit.LoadCommentAttemptTimes(ctx, s.Deps.Store.Pool, failed); err != nil {
		return nil, nil, err
	}
	if atCut {
		beside.Mentions = nil
	} else {
		beside.Parts = parts.IDs
	}
	for index := range shown {
		pointers[index] = &shown[index].Ask
	}
	if err := beside.Give(pointers); err != nil {
		return nil, nil, err
	}
	for index := range shown {
		reads[index].Ask = InboxAskOf(ctx, shown[index])
	}
	return reads, ranks, nil
}

func decodeAskThreadParts(ctx context.Context, row inbox.AskRow) (asking.Thread, error) {
	parts := asking.Thread{
		History: asks.History{Edits: []model.AskEdit{}, Followers: []model.AskFollower{}},
		Replies: []model.Comment{},
	}
	replyScopes := make(map[string]model.TextScope, len(row.Replies))
	for _, record := range row.Replies {
		var askID string
		var bodyScope, blockScope *string
		comment, err := conversationkit.ScanComment(record, &askID, &bodyScope, &blockScope)
		if err != nil {
			return asking.Thread{}, fmt.Errorf("scan inbox ask reply: %w", err)
		}
		comment.Body = conversationkit.ShownCommentBody(ctx, comment.Author, comment.Body)
		comment.Scope = model.ScopeNamed(bodyScope)
		replyScopes[comment.ID] = model.ScopeNamed(blockScope)
		parts.Replies = append(parts.Replies, comment)
	}
	sides := make(map[string]conversationkit.CommentSideRows)
	for _, record := range row.ReplySides {
		if err := addCommentSideRow(record, commentSideKindColumn, commentSideFields, sides); err != nil {
			return asking.Thread{}, err
		}
	}
	blocks := map[refs.ItemKind]map[string]*model.ReplyBlock{refs.ItemAsk: {}, refs.ItemComment: {}}
	seesStatusProject := core.StatusProjectSeen(ctx)
	for kind, records := range map[refs.ItemKind][]inbox.Record{refs.ItemAsk: row.AskBlocks, refs.ItemComment: row.CommentBlocks} {
		for _, record := range records {
			replyID, block, err := refs.ScanReplyBlock(record, kind, seesStatusProject)
			if err != nil {
				return asking.Thread{}, err
			}
			blocks[kind][replyID] = block
		}
	}
	for index := range parts.Replies {
		comment := &parts.Replies[index]
		side := sides[comment.ID]
		comment.Mentions, comment.Deliveries = side.Mentions, side.Deliveries
		if comment.Mentions == nil {
			comment.Mentions = []model.Mention{}
		}
		if comment.Deliveries == nil {
			comment.Deliveries = []model.CommentDelivery{}
		}
		if comment.RepliesToBlock != nil && comment.ReplyBlock == nil {
			if block, read := blocks[refs.ReplyBlockOwner(*comment.RepliesToBlock)][comment.ID]; read {
				comment.ReplyBlock = block
			}
		}
		if comment.ReplyBlock != nil {
			comment.ReplyBlock.Scope = replyScopes[comment.ID]
		}
	}
	for _, record := range row.Edits {
		_, edit, err := asks.ScanEdit(record)
		if err != nil {
			return asking.Thread{}, err
		}
		parts.Edits = append(parts.Edits, edit)
	}
	for _, record := range row.Followers {
		_, follower, err := asks.ScanFollower(record)
		if err != nil {
			return asking.Thread{}, err
		}
		parts.Followers = append(parts.Followers, follower)
	}
	if row.Reach.Held() {
		_, reach, err := asks.ScanReach(row.Reach)
		if err != nil {
			return asking.Thread{}, err
		}
		parts.Reach = reach
	}
	return parts, nil
}

const (
	commentSideKindColumn = 12
	commentSideFields     = 13
)

func (s *Server) decodeInboxThreads(ctx context.Context, rows []inbox.ThreadRow, checkInNow time.Time) ([]displaymodel.MyReplyRow, []*inboxops.MeInboxPriorityRank, error) {
	threads := make([]displaymodel.MyReplyRow, len(rows))
	ranks := make([]*inboxops.MeInboxPriorityRank, len(rows))
	for index, row := range rows {
		thread, answerWrite, err := scanMyReplyRow(ctx, row.Row, s.Deps.Origins)
		if err != nil {
			return nil, nil, err
		}
		if row.CheckIn.Held() {
			if thread.CheckIn, err = checkInRowMark(row.CheckIn, checkInNow, nil); err != nil {
				return nil, nil, err
			}
		}
		if answerWrite && row.Answer.Held() {
			ask, err := scanMyReplyAnswer(row.Answer)
			if err != nil {
				return nil, nil, err
			}
			answerReply(&thread.Reply, ask, s.Deps.Origins)
		}
		threads[index] = thread
		if row.Rank.Held() {
			var threadID string
			var id, title, rank *string
			if err := row.Rank.Scan(&threadID, &id, &title, &rank); err != nil {
				return nil, nil, fmt.Errorf("read a thread's priority rank: %w", err)
			}
			if id != nil {
				ranks[index] = &inboxops.MeInboxPriorityRank{ID: *id, Name: core.DerefString(title), Rank: core.DerefString(rank)}
			}
		}
	}
	return threads, ranks, nil
}

func decodeInboxGates(records inbox.Gates) (map[string][]displaymodel.ApprovalGateLine, error) {
	if len(records.Versions) == 0 {
		return nil, nil
	}
	facts := core.ApprovalFacts{Reviews: map[string]model.ArtifactReview{}, Requests: map[string]core.OpenApprovalRequest{}}
	for _, record := range records.Reviews {
		review, err := docs.ScanReview(record)
		if err != nil {
			return nil, err
		}
		facts.Reviews[review.ArtifactID] = review
	}
	for _, record := range records.Requests {
		artifactID, request, err := core.ScanOpenApprovalRequest(record)
		if err != nil {
			return nil, err
		}
		facts.Requests[artifactID] = request
	}
	inputs := map[string]*documentkit.GateInput{}
	for _, record := range records.Versions {
		if err := documentkit.AddGateVersion(record, facts, inputs); err != nil {
			return nil, err
		}
	}
	gates := make(map[string][]displaymodel.ApprovalGateLine, len(inputs))
	documentkit.FillGates(gates, inputs)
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

func decodeInboxLabels(records []inbox.Record) (map[string][]string, error) {
	labels := make(map[string][]string, len(records))
	for _, record := range records {
		var key string
		var carried []string
		if err := record.Scan(&key, &carried); err != nil {
			return nil, fmt.Errorf("read an inbox issue's labels: %w", err)
		}
		labels[key] = carried
	}
	return labels, nil
}

func labelsOf(labels map[string][]string, issue string) []string {
	if carried, held := labels[issue]; held {
		return carried
	}
	return []string{}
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
