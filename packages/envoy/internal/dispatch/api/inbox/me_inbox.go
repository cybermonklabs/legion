package inbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

type meInboxQuery struct {
	core.AsOfQuery `dispatch:"private"`
	Shape          string   `query:"shape" enum:"list,counts" default:"list"`
	State          string   `query:"state" enum:"inbox,unread" default:"inbox"`
	WaitingOn      string   `query:"waiting_on"`
	Type           []string `query:"type" enum:"question,decision,approval,thread,plan"`
	Issue          string   `query:"issue"`
	Artifact       string   `query:"artifact"`
	CheckIns       bool     `query:"check_ins"`
}

const meInboxShapeCounts = "counts"

type MeInbox struct {
	Items  []meInboxEntry `json:"items"`
	Counts meInboxCounts  `json:"counts"`
	Total  *int           `json:"total,omitempty"`
}

type meInboxEntry struct {
	Kind         string                   `json:"kind" enum:"ask,thread,plan"`
	Type         string                   `json:"type" enum:"question,decision,approval,thread,plan"`
	At           string                   `json:"at"`
	Ask          *meInboxAsk              `json:"ask,omitempty"`
	Thread       *displaymodel.MyReplyRow `json:"thread,omitempty"`
	Plan         *meInboxPlan             `json:"plan,omitempty"`
	PriorityRank *meInboxPriorityRank     `json:"priority_rank,omitempty"`
	Labels       []string                 `json:"labels" nullable:"false"`
}

type meInboxPlan struct {
	Run          string            `json:"run"`
	Conversation string            `json:"conversation"`
	Title        string            `json:"title"`
	Words        string            `json:"words"`
	Context      *goingrun.Context `json:"context"`
	Plan         int               `json:"plan"`
	Version      string            `json:"version"`
	Changes      int               `json:"changes"`
	Waiting      int               `json:"waiting"`
	Issues       int               `json:"issues"`
}

type meInboxAsk struct {
	InboxAsk      `dispatch:"private"`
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
	PlansWaiting  int            `json:"plans_waiting"`
	NeedsYou      int            `json:"needs_you"`
	ByType        map[string]int `json:"by_type"`
}

func (s *Server) listMyInboxV2(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.ActingPersonWithCredential(w, r)
	if !ok {
		return
	}
	caller := reader
	caller.Credential = nil
	ctx := r.Context()
	query := core.V2Query[meInboxQuery](r)
	if query.Issue != "" && query.Artifact != "" {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "issue and artifact name two owners; name at most one"))
		return
	}
	issue, artifact, err := parseThreadOwner(query.Issue, query.Artifact)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	request := inbox.Request{
		Reader: caller.ID, Who: caller, Credential: credential, AtOwnSignIn: access.AtOwnSignIn(reader), Writer: access.WriterMark(reader),
		State: query.State,
		Types: query.Type, Issue: issue, CheckIns: query.CheckIns,
		CountsOnly: query.Shape == meInboxShapeCounts, Trees: texttrees.Wanted(r), RewriteBound: core.AskRewriteBound(),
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
		login, _, err := s.InboxAssigneeFilter(ctx, query.WaitingOn, caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if login == nil {
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "waiting_on must be me, anyone or a person's email"))
			return
		}
		request.WaitingOn = *login
	}
	var shape core.ReadShape
	if request.CountsOnly {
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "shape", Value: meInboxShapeCounts})
	}
	core.NoteReadShape(ctx, shape)
	request.Schema = pmdoc.ServedSchema()
	page, err := inbox.Read(ctx, s.Deps.Store.Pool, request)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	entries, err := s.readableInboxPlans(ctx, reader, &page)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page.Total -= len(page.Entries) - len(entries)
	page.Entries = entries
	if !request.CountsOnly {
		ctx, _, err = core.WithSnapshotViewer(ctx, page.Viewer)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	body, err := s.shapeMeInbox(ctx, page, request)
	if err == nil {
		err = s.hideLostInboxPlaces(r.Context(), reader, body)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.Header().Set(contracts.DispatchAsOfHeader, page.AsOf.UTC().Format(time.RFC3339Nano))
	if page.Absent != nil {
		asof.LeaveOut(ctx, page.Absent...)
		routing.WriteJSON(w, http.StatusOK, body)
		return
	}
	s.WriteMeInbox(w, r, body)
}

const meInboxChunkEntries = 32

func (s *Server) WriteMeInbox(w http.ResponseWriter, r *http.Request, body MeInbox) {
	empty, err := json.Marshal(MeInbox{Items: []meInboxEntry{}, Counts: body.Counts, Total: body.Total})
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("encode the inbox answer: %w", err))
		return
	}
	const opening = `{"items":[`
	if !bytes.HasPrefix(empty, []byte(opening+"]")) {
		s.WriteHandlerError(w, r, fmt.Errorf("encode the inbox answer: it opens %.20q, not with its items", empty))
		return
	}
	head, tail := empty[:len(opening)], append(empty[len(opening):], '\n')
	chunks := make([][]byte, (len(body.Items)+meInboxChunkEntries-1)/meInboxChunkEntries)
	sums := make([][sha256.Size]byte, len(chunks))
	group, _ := duty.NewGroup(r.Context(), runtime.GOMAXPROCS(0))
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
		s.WriteHandlerError(w, r, err)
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
	if core.AnswerNotModified(w, r, core.QuotedTag(tag.Sum(nil))) {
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

func (s *Server) shapeMeInbox(ctx context.Context, page inbox.Page, request inbox.Request) (MeInbox, error) {
	body := MeInbox{
		Items: []meInboxEntry{},
		Counts: meInboxCounts{
			AsksWaiting: page.Counts.AsksWaiting, ThreadsUnread: page.Counts.ThreadsUnread,
			PlansWaiting: page.Counts.PlansWaiting, NeedsYou: page.Counts.NeedsYou, ByType: page.Counts.ByType,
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
		return MeInbox{}, err
	}
	texttrees.ShapeBuilt(request.Trees, func(reader *texttrees.Reader) {
		for _, gate := range gates {
			documentkit.RegisterApprovalGateTrees(reader, gate)
		}
	})
	titles, err := decodeInboxTitles(page.Titles)
	if err != nil {
		return MeInbox{}, err
	}
	labels, err := decodeInboxLabels(page.Labels)
	if err != nil {
		return MeInbox{}, err
	}
	threadGates := gates
	if request.State != inbox.StateInbox {
		threadGates = nil
	}
	var asks []InboxAsk
	var askRanks []*meInboxPriorityRank
	var agents []displaymodel.MyReplyRow
	threads := make([]displaymodel.MyReplyRow, len(page.Threads))
	threadRanks := make([]*meInboxPriorityRank, len(page.Threads))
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
		return MeInbox{}, err
	}
	plans, err := s.decodeInboxPlans(page.Plans)
	if err != nil {
		return MeInbox{}, err
	}
	_, atCut := asof.CutFrom(ctx)
	for position, entry := range page.Entries {
		item := meInboxEntry{Kind: inbox.KindThread, Type: entry.Type, At: apiform.Timestamp(entry.At), Labels: []string{}}
		switch entry.Kind {
		case inbox.KindAsk:
			ask := asks[entry.Index]
			item.Kind, item.PriorityRank = inbox.KindAsk, askRanks[entry.Index]
			item.Ask = &meInboxAsk{InboxAsk: ask, OpenedEventID: *ask.OpenedEventID}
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
		case inbox.KindPlan:
			item.Kind, item.Plan = inbox.KindPlan, &plans[entry.Index]
		}
		body.Items = append(body.Items, item)
	}
	return body, nil
}

func (s *Server) hideLostInboxPlaces(ctx context.Context, reader model.Actor, body MeInbox) error {
	var places []**goingrun.Context
	for _, item := range body.Items {
		if item.Plan != nil {
			places = append(places, &item.Plan.Context)
		}
	}
	return s.GoingPlans.HideLostPlaces(ctx, reader, places...)
}

func (s *Server) readableInboxPlans(ctx context.Context, who model.Actor, page *inbox.Page) ([]inbox.Entry, error) {
	runs := page.WaitingPlans
	if len(runs) == 0 {
		return page.Entries, nil
	}
	refused, err := s.GoingPlans.RefusedGoingPlans(ctx, who, runs)
	if err != nil {
		return nil, err
	}
	for _, run := range runs {
		if refused[run] {
			page.Counts.PlansWaiting--
			page.Counts.NeedsYou--
			page.Counts.ByType[inbox.TypePlan]--
		}
	}
	if page.Counts.ByType[inbox.TypePlan] == 0 {
		delete(page.Counts.ByType, inbox.TypePlan)
	}
	return slices.DeleteFunc(slices.Clone(page.Entries), func(entry inbox.Entry) bool {
		return entry.Kind == inbox.KindPlan && refused[page.Plans[entry.Index].RunID]
	}), nil
}

func (s *Server) decodeInboxPlans(rows []inbox.PlanRow) ([]meInboxPlan, error) {
	plans := make([]meInboxPlan, len(rows))
	for index, row := range rows {
		plan := &plans[index]
		var context []byte
		var at time.Time
		if err := row.Row.Scan(&plan.Run, &plan.Conversation, &plan.Words, &context, &plan.Plan, &plan.Version,
			&plan.Changes, &plan.Waiting, &plan.Issues, &at); err != nil {
			return nil, fmt.Errorf("read the waiting plan of run %s: %w", row.RunID, err)
		}
		var err error
		if plan.Context, err = goingrun.DecodeContext(context); err != nil {
			return nil, err
		}
		plan.Title, _ = refs.FirstLine(plan.Words, s.Deps.Origins)
	}
	return plans, nil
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

func (s *Server) decodeInboxAsks(ctx context.Context, rows []inbox.AskRow) ([]InboxAskRead, []*meInboxPriorityRank, error) {
	reads := make([]InboxAskRead, len(rows))
	ranks := make([]*meInboxPriorityRank, len(rows))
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
			ranks[index] = &meInboxPriorityRank{ID: *rankID, Name: core.DerefString(rankTitle), Rank: core.DerefString(rankRank)}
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
	followers := make([]*[]model.AskFollower, len(reads))
	for index := range reads {
		followers[index] = &reads[index].Thread.Followers
	}
	if err := s.LeaveOutHiddenFollowers(ctx, s.Deps.Store.Pool, followers...); err != nil {
		return nil, nil, err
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
		fields := record.FieldCount()
		if err := addCommentSideRow(record, fields-1, fields, sides); err != nil {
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

func (s *Server) decodeInboxThreads(ctx context.Context, rows []inbox.ThreadRow, checkInNow time.Time) ([]displaymodel.MyReplyRow, []*meInboxPriorityRank, error) {
	threads := make([]displaymodel.MyReplyRow, len(rows))
	ranks := make([]*meInboxPriorityRank, len(rows))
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
				ranks[index] = &meInboxPriorityRank{ID: *id, Name: core.DerefString(title), Rank: core.DerefString(rank)}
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
