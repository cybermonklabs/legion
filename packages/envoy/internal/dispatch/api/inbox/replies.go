package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/labelfold"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const myRepliesDismissedCursor = `
	  and (u.dismissed_at, u.thread_id) < ($6::text::timestamptz, $7::uuid)`

const myRepliesCount = `
	with matched as materialized (
		select u.thread_id `
const myRepliesCountRest = `
	)
	select count(*) from matched`

var myRepliesVisible = `
	  and ` + inboxsql.ThreadVisible("u.project_key", "$4")

var (
	myRepliesCountQuery      = myRepliesCount + inboxsql.MyRepliesUnread + myRepliesVisible + myRepliesCountRest
	myRepliesInboxCountQuery = myRepliesCount + inboxsql.MyRepliesInbox + myRepliesVisible + myRepliesCountRest
)

const myRepliesPage = `
	with recursive picked as (
		select u.thread_id `

const myRepliesPageRows = `
	),
	page as (
		select p.thread_id, case kept.kind when 'message' then 'comment' else kept.kind end as kind,
		       kept.replied_at, kept.dismissed_at, kept.last_reply_id,
		       kept.issue_key, kept.artifact_id, kept.read_through, kept.project_key, kept.unread,
		       kept.version, kept.muted
		from picked p
		join lateral (
			select u.kind, u.replied_at, u.dismissed_at, u.last_reply_id, u.issue_key,
			       u.artifact_id, u.read_through, u.project_key, u.unread, u.version, u.muted
			from user_threads u
			where u.login = $1 and u.thread_id = p.thread_id
			offset 0
		) kept on true
	),`

const myRepliesPageCut = `
		order by u.replied_at desc, u.thread_id desc
		limit $5`
const myRepliesDismissedCut = `
		order by u.dismissed_at desc, u.thread_id desc
		limit $5`

var (
	myRepliesPageQuery          = myRepliesPage + inboxsql.MyRepliesUnread + myRepliesVisible + myRepliesPageCut + myRepliesPageRows + inboxsql.MyRepliesPageRestFor("$6", "$4")
	myRepliesInboxPageQuery     = myRepliesPage + inboxsql.MyRepliesInbox + myRepliesVisible + myRepliesPageCut + myRepliesPageRows + inboxsql.MyRepliesPageRestFor("$6", "$4")
	myRepliesDismissedPageQuery = myRepliesPage + inboxsql.MyRepliesDismissed + myRepliesVisible +
		myRepliesDismissedCut + myRepliesPageRows + inboxsql.MyRepliesPageRestFor("$6", "$4")
	myRepliesDismissedFromQuery = myRepliesPage + inboxsql.MyRepliesDismissed + myRepliesVisible + myRepliesDismissedCursor +
		myRepliesDismissedCut + myRepliesPageRows + inboxsql.MyRepliesPageRestFor("$8", "$4")
)

const (
	myRepliesDismissedForwardCut = `
		order by u.dismissed_at, u.thread_id
		limit $5`
	myAgentDismissedForwardCut = `
		order by d.dismissed_at, d.comment_id
		limit $4
	)`
)

func dismissedAbove(markColumn, idColumn string, first int) string {
	return fmt.Sprintf(`
	  and (%s, %s) > ($%d::text::timestamptz, $%d::uuid)`, markColumn, idColumn, first, first+1)
}

func myRepliesDismissedForwardQuery(before *myRepliesCursor) string {
	if before != nil {
		return myRepliesDismissedForwardBelow
	}
	return myRepliesDismissedForwardFrom
}

var (
	myRepliesDismissedForwardFrom  = myRepliesDismissedForward(false)
	myRepliesDismissedForwardBelow = myRepliesDismissedForward(true)
)

func myRepliesDismissedForward(below bool) string {
	query, next := myRepliesPage+inboxsql.MyRepliesDismissed+myRepliesVisible, 6
	if below {
		query, next = query+myRepliesDismissedCursor, 8
	}
	return query + dismissedAbove("u.dismissed_at", "u.thread_id", next) + myRepliesDismissedForwardCut +
		myRepliesPageRows + inboxsql.MyRepliesPageRestFor("$"+strconv.Itoa(next+2), "$4")
}

func myAgentDismissedForwardQuery(before *myRepliesCursor) string {
	return myAgentDismissedForward(myAgentDismissedRootsHead, before, "")
}

func myAgentDismissedForward(head string, before *myRepliesCursor, viewer string) string {
	query, next := head, 5
	if before != nil {
		query, next = query+myAgentDismissedCursor, 7
	}
	return query + dismissedAbove("d.dismissed_at", "d.comment_id", next) + myAgentDismissedForwardCut + inboxsql.MyAgentRowsSelect(viewer)
}

var myDismissedReachesQuery = `
	select exists (
		select 1 from user_threads u
		where u.login = $1 and u.dismissed_at is not null
		  and (u.dismissed_at, u.thread_id) >= ($2::text::timestamptz, $3::uuid)
		  and ` + inboxsql.ThreadVisible("u.project_key", "$4") + `
	) or exists (
		select 1 from user_agent_comment_thread_dismissed d
		where d.login = $1 and (d.dismissed_at, d.comment_id) >= ($2::text::timestamptz, $3::uuid)
		  and case when ` + access.EveryRowSeen("$4") + ` then true else ` + myAgentRootListed("d.comment_id", "$4") + ` end
	)`

func parseThreadOwner(rawIssue, rawArtifact string) (issue string, artifact *string, err error) {
	issue = strings.TrimSpace(rawIssue)
	rawArtifact = strings.TrimSpace(rawArtifact)
	if issue != "" && rawArtifact != "" {
		return "", nil, core.Errorf(apicode.InvalidQuery, "name issue or artifact, not both")
	}
	if rawArtifact != "" {
		parsed, err := uuid.Parse(rawArtifact)
		if err != nil {
			return "", nil, core.Errorf(apicode.InvalidQuery, "artifact must be a document id")
		}
		canonical := parsed.String()
		artifact = &canonical
	}
	return issue, artifact, nil
}

func parseMyRepliesOwner(r *http.Request) (issue string, artifact *string, err error) {
	query := r.URL.Query()
	return parseThreadOwner(query.Get("issue"), query.Get("artifact"))
}

const (
	myReplyKindReply        = "reply"
	myReplyKindComment      = "comment"
	myReplyKindAgent        = "agent"
	myRepliesStateUnread    = "unread"
	myRepliesStateInbox     = "inbox"
	myRepliesStateDismissed = "dismissed"
)

const myRepliesDismissedPage = 200

func parseThreadKinds(values []string) (reply, agent bool, err error) {
	for _, value := range values {
		switch strings.TrimSpace(value) {
		case myReplyKindReply:
			reply = true
		case myReplyKindAgent:
			agent = true
		default:
			return false, false, core.Errorf(apicode.InvalidQuery,
				"kind takes %s and %s", myReplyKindReply, myReplyKindAgent)
		}
	}
	return reply, agent, nil
}

func parseMyRepliesKinds(r *http.Request) (reply, agent bool, err error) {
	named := []string{}
	for _, value := range strings.Split(r.URL.Query().Get("kind"), ",") {
		if strings.TrimSpace(value) != "" {
			named = append(named, value)
		}
	}
	reply, agent, err = parseThreadKinds(named)
	if err != nil {
		return false, false, err
	}
	if !reply && !agent {
		reply = true
	}
	return reply, agent, nil
}

func parseMyRepliesState(r *http.Request) (state string, err error) {
	switch value := strings.TrimSpace(r.URL.Query().Get("state")); value {
	case "":
		return myRepliesStateUnread, nil
	case myRepliesStateUnread, myRepliesStateInbox, myRepliesStateDismissed:
		return value, nil
	default:
		return "", core.Errorf(apicode.InvalidQuery, "state is %s, %s or %s",
			myRepliesStateUnread, myRepliesStateInbox, myRepliesStateDismissed)
	}
}

type myRepliesCursor struct {
	at     string
	thread string
}

func myRepliesCursorOf(row displaymodel.MyReplyRowFields) string {
	return row.DismissedAt.UTC().Format(time.RFC3339Nano) + "," + row.ThreadID
}

func parseMyRepliesCursor(raw string) (*myRepliesCursor, error) {
	at, thread, found := strings.Cut(raw, ",")
	refusal := core.Errorf(apicode.InvalidQuery, "cursor is one this route answered in next_cursor")
	if !found {
		return nil, refusal
	}
	if _, err := time.Parse(time.RFC3339, at); err != nil {
		return nil, refusal
	}
	if _, err := uuid.Parse(thread); err != nil {
		return nil, refusal
	}
	return &myRepliesCursor{at: at, thread: thread}, nil
}

func parseMyRepliesPage(r *http.Request, state string) (limit *int, offset int, cursor *myRepliesCursor, err error) {
	query := r.URL.Query()
	if state == myRepliesStateDismissed {
		for _, name := range []string{"limit", "offset"} {
			if query.Has(name) {
				return nil, 0, nil, core.Errorf(apicode.InvalidQuery,
					"%s is not a query parameter of state=%s, which pages with cursor, %d rows at a time",
					name, myRepliesStateDismissed, myRepliesDismissedPage)
			}
		}
		page := myRepliesDismissedPage
		if raw := strings.TrimSpace(query.Get("cursor")); raw != "" {
			cursor, err = parseMyRepliesCursor(raw)
			if err != nil {
				return nil, 0, nil, err
			}
		}
		return &page, 0, cursor, nil
	}
	if query.Has("cursor") {
		return nil, 0, nil, core.Errorf(apicode.InvalidQuery,
			"cursor is a query parameter of state=%s alone; this state pages with limit and offset",
			myRepliesStateDismissed)
	}
	if value, present, valid := apiform.QueryInt(query, "limit", 1, ownhistory.MaxLimit); present {
		if !valid {
			return nil, 0, nil, core.Errorf(apicode.InvalidQuery, "limit must be one integer from 1 to %d", ownhistory.MaxLimit)
		}
		limit = &value
	}
	if value, present, valid := apiform.QueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			return nil, 0, nil, core.Errorf(apicode.InvalidQuery, "offset must be one non-negative integer")
		}
		offset = value
	}
	return limit, offset, nil, nil
}

func (s *Server) listMyReplies(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	wantReply, wantAgent, err := parseMyRepliesKinds(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	state, err := parseMyRepliesState(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	limit, offset, from, err := parseMyRepliesPage(r, state)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	issue, artifact, err := parseMyRepliesOwner(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page, err := s.readMyReplies(r, caller, myRepliesRead{
		reply: wantReply, agent: wantAgent, state: state,
		limit: limit, offset: offset, from: from, issue: issue, artifact: artifact, trees: texttrees.Wanted(r),
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	response := page.MyRepliesResponse
	response.Rows = make([]displaymodel.MyReplyRow, len(page.Rows))
	for i, row := range page.Rows {
		response.Rows[i] = row.V1()
	}
	noteInboxRead(r.Context(), state, from != nil || offset > 0, page.Rows)
	routing.WriteJSON(w, http.StatusOK, response)
}

func noteInboxRead(ctx context.Context, state string, past bool, rows []displaymodel.MyReplyRowV2) {
	switch state {
	case myRepliesStateUnread:
		accesslog.NoteInboxState(ctx, accesslog.InboxStateUnread)
	case myRepliesStateInbox:
		accesslog.NoteInboxState(ctx, accesslog.InboxStateInbox)
	case myRepliesStateDismissed:
		accesslog.NoteInboxState(ctx, accesslog.InboxStateDismissed)
	}
	page := accesslog.InboxPageFirst
	if past {
		page = accesslog.InboxPageNext
	}
	accesslog.NoteInboxPage(ctx, page)
	gated, quoted := 0, 0
	for index := range rows {
		row := &rows[index]
		if len(row.ApprovalGate) > 0 {
			gated++
		}
		if row.Kind == "comment" && row.Anchor != nil {
			quoted++
		}
	}
	accesslog.NoteInboxGated(ctx, gated)
	accesslog.NoteInboxQuoted(ctx, quoted)
}

type myRepliesRead struct {
	reply, agent bool
	state        string
	limit        *int
	offset       int
	from         *myRepliesCursor
	after        *myRepliesCursor
	afterRaw     string
	issue        string
	artifact     *string
	labels       labelfold.Picks
	issueLabels  bool
	trees        bool
	previews     bool
}

// myRepliesRows is a page of readMyReplies, and the labels of its rows' issues where the read asks
// for them (issueLabels).
type myRepliesRows struct {
	displaymodel.MyRepliesResponse
	Rows   []displaymodel.MyReplyRowV2
	labels map[string][]string
}

func (s *Server) readMyReplies(r *http.Request, caller model.Actor, read myRepliesRead) (myRepliesRows, error) {
	ctx := r.Context()
	limit, offset, from, after, state := read.limit, read.offset, read.from, read.after, read.state
	forward := state == myRepliesStateDismissed && after != nil
	if !forward {
		after = nil
	}
	wantReply, wantAgent := read.reply, read.agent && read.issue == "" && read.artifact == nil && !read.labels.Picked()

	login := model.CanonicalLogin(caller.ID)
	response := myRepliesRows{
		MyRepliesResponse: displaymodel.MyRepliesResponse{Offset: offset},
		Rows:              []displaymodel.MyReplyRowV2{},
	}
	if limit != nil {
		response.Limit = *limit
	}
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return myRepliesRows{}, fmt.Errorf("read my replies: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var visibility []byte
	if wantReply || after != nil || core.ViewerHidesRows(ctx) {
		var viewer model.Viewer
		ctx, viewer, err = core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return myRepliesRows{}, err
		}
		visibility = access.VisibilityArgument(viewer)
	}
	if after != nil {
		if err := dismissedAfterWritten(ctx, tx, login, read.afterRaw, after, visibility); err != nil {
			return myRepliesRows{}, err
		}
	}
	var first pgx.Batch
	first.Queue(apiaccess.SelectNowQuery).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&response.AsOf); err != nil {
			return fmt.Errorf("read my replies: %w", err)
		}
		return nil
	})
	var reach *int
	if limit != nil {
		through := math.MaxInt
		if offset <= math.MaxInt-*limit {
			through = offset + *limit
		}
		reach = &through
	}
	counted := limit != nil && state != myRepliesStateDismissed
	var replyRows, agentRows []displaymodel.MyReplyRowV2
	var answered map[string]struct{}
	var replyTotal, agentTotal int
	if wantReply {
		countQuery, pageQuery := myRepliesQueries(state, from)
		if forward {
			pageQuery = myRepliesDismissedForwardQuery(from)
		}
		args := []any{login, read.issue, read.artifact, string(visibility)}
		restorePlans := func() {}
		if read.labels.Picked() {
			restorePlans = store.QueuePlanCacheMode(&first, "force_custom_plan")
		}
		if counted {
			narrowed, countArgs := withLabels(countQuery, slices.Clone(args), read.labels)
			first.Queue(narrowed, countArgs...).QueryRow(func(row pgx.Row) error {
				if err := row.Scan(&replyTotal); err != nil {
					return fmt.Errorf("count my replies: %w", err)
				}
				return nil
			})
		}
		replyArgs := append(withAfter(myRepliesPageArgs(args, reach, from), after), refs.VisibilityArg(caller))
		pageQuery, replyArgs = withLabels(pageQuery, replyArgs, read.labels)
		first.Queue(pageQuery, replyArgs...).Query(func(rows pgx.Rows) error {
			var err error
			replyRows, answered, err = s.ScanMyReplyRows(ctx, rows)
			return err
		})
		restorePlans()
	}
	if wantAgent {
		args := withAfter(myRepliesPageArgs(core.UnreadDirectRepliesArgs(caller.ID, nil), reach, from), after)
		var pageQuery string
		switch {
		case core.ViewerHidesRows(ctx):
			args = append(args, string(visibility))
			pageQuery = heldMyAgentPageQuery(state, from, counted, forward, "$"+strconv.Itoa(len(args)))
		case forward:
			pageQuery = myAgentDismissedForwardQuery(from)
		default:
			pageQuery = myAgentPageQuery(state, from, counted)
		}
		first.Queue(pageQuery, args...).Query(func(rows pgx.Rows) error {
			var err error
			agentRows, agentTotal, err = s.ScanMyAgentRows(ctx, rows, counted)
			return err
		})
	}
	if err := s.Deps.Store.Pool.SendTxBatchInOneTrip(ctx, tx, &first).Close(); err != nil {
		return myRepliesRows{}, err
	}
	response.Total = replyTotal + agentTotal
	rows := append(replyRows, agentRows...)
	if limit == nil {
		response.Total = len(rows)
	}

	slices.SortFunc(rows, func(left, right displaymodel.MyReplyRowV2) int {
		if forward {
			left, right = right, left
		}
		if order := myRepliesOrderOf(state, right).Compare(myRepliesOrderOf(state, left)); order != 0 {
			return order
		}
		return strings.Compare(right.ThreadID, left.ThreadID)
	})
	if offset < len(rows) {
		rows = rows[offset:]
	} else {
		rows = nil
	}
	if limit != nil && *limit < len(rows) {
		rows = rows[:*limit]
	}
	if state == myRepliesStateDismissed {
		response.Total = len(rows)
	}
	if state == myRepliesStateDismissed && !forward && limit != nil && len(rows) == *limit {
		response.NextCursor = myRepliesCursorOf(rows[len(rows)-1].MyReplyRowFields)
	}
	var second pgx.Batch
	showGates := state == myRepliesStateInbox || state == myRepliesStateDismissed
	gates, sessions := queueMyReplyPageDetails(ctx, &second, rows, answered, showGates, s.Deps.Origins)
	forms := queueMyReplyCheckIns(&second, rows, s.CheckInClock().Now(), string(visibility), caller)
	titles := delivery.QueueSessionTitles(&second, sessions)
	var labels map[string][]string
	if read.issueLabels {
		labels = queueIssueLabels(&second, rows)
	}
	if err := s.Deps.Store.Pool.SendTxBatchInOneTrip(ctx, tx, &second).Close(); err != nil {
		return myRepliesRows{}, fmt.Errorf("read my replies' page details: %w", err)
	}
	if read.previews {
		flags, err := inbox.CheckInReaderFlags(ctx, tx, forms, string(visibility), caller, s.Deps.Origins)
		if err != nil {
			return myRepliesRows{}, err
		}
		for i := range rows {
			if rows[i].CheckIn != nil {
				fromYou := flags[rows[i].ThreadID]
				rows[i].CheckIn.FromYou = &fromYou
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return myRepliesRows{}, fmt.Errorf("read my replies: %w", err)
	}
	response.Rows = append(response.Rows, rows...)
	reader := s.ReadDisplayTrees(ctx, read.trees)
	for _, gate := range gates {
		documentkit.RegisterApprovalGateTrees(reader, gate)
	}
	reader.Resolve()
	shapeMyReplyRows(response.Rows, gates, titles, read.trees)
	response.labels = labels
	return response, nil
}

func shapeMyReplyRows(rows []displaymodel.MyReplyRowV2, gates map[string][]displaymodel.ApprovalGateLine, titles map[string]string, trees bool) {
	for index := range rows {
		row := &rows[index]
		if issue := row.Issue; issue != nil && gates != nil {
			row.ApprovalGate = gates[issue.Key]
		}
		if session := row.Session; session != nil && titles != nil {
			session.Name = delivery.SessionTitle(titles, session.ID)
		}
		if row.Kind == myReplyKindAgent {
			agent := row.Reply
			row.AgentReply = &agent
		}
	}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range rows {
			row := &rows[index]
			kind := row.Kind
			if kind == myReplyKindAgent {
				kind = "comment"
			}
			reader.FirstLineIn(texttrees.ModeOfKind(kind), &row.SubjectTree, row.Subject, row.SubjectPiece)
			shapeReplyPreview(reader, &row.Reply)
			if row.AgentReply != nil {
				shapeReplyPreview(reader, row.AgentReply)
			}
		}
	})
	for index := range rows {
		row := &rows[index]
		row.SubjectPiece = row.SubjectPiece && len(row.SubjectTree) != 0
	}
}

func shapeReplyPreview(reader *texttrees.Reader, reply *displaymodel.MyReplyReply) {
	mode := pmdoc.DisplayBody
	if reply.Kind == "answer" || reply.Kind == "ask" {
		mode = pmdoc.DisplayLatest
	}
	reader.TextIn(mode, &reply.FirstLineTree, reply.FirstLine)
}

// queueIssueLabels reads, in one statement of b, the labels of the issues of the page's rows.
func queueIssueLabels(b *pgx.Batch, page []displaymodel.MyReplyRowV2) map[string][]string {
	labels := map[string][]string{}
	var keys []string
	for _, row := range page {
		if row.Issue != nil {
			keys = append(keys, row.Issue.Key)
		}
	}
	if len(keys) == 0 {
		return labels
	}
	b.Queue(labelfold.IssueLabelsQuery, keys).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var key string
			var carried []string
			if err := rows.Scan(&key, &carried); err != nil {
				return fmt.Errorf("read the labels of my replies' issues: %w", err)
			}
			labels[key] = carried
		}
		return rows.Err()
	})
	return labels
}

// withLabels keeps, of the threads a reply statement reads, those whose issue carries every picked
// label, and binds the picks after args. It leaves a statement with no label picked as it is.
func withLabels(query string, args []any, picks labelfold.Picks) (string, []any) {
	if !picks.Picked() {
		return query, args
	}
	if count := strings.Count(query, myRepliesVisible); count != 1 {
		panic(fmt.Sprintf("a reply statement holds the visibility test %d times, want once", count))
	}
	keys, from, to := len(args)+1, len(args)+2, len(args)+3
	narrowed := myRepliesVisible + `
	  and exists (select 1 from issues i where i.key = u.issue_key and ` +
		labelfold.CarriesEvery("i.labels", fmt.Sprintf("$%d::text[]", keys), fmt.Sprintf("$%d::text", from), fmt.Sprintf("$%d::text", to)) + `)`
	return strings.Replace(query, myRepliesVisible, narrowed, 1), append(args, picks.Keys, picks.From, picks.To)
}

func withAfter(args []any, after *myRepliesCursor) []any {
	if after == nil {
		return args
	}
	return append(args, after.at, after.thread)
}

func myRepliesQueries(state string, from *myRepliesCursor) (count, page string) {
	switch state {
	case myRepliesStateInbox:
		return myRepliesInboxCountQuery, myRepliesInboxPageQuery
	case myRepliesStateDismissed:
		if from != nil {
			return "", myRepliesDismissedFromQuery
		}
		return "", myRepliesDismissedPageQuery
	default:
		return myRepliesCountQuery, myRepliesPageQuery
	}
}

func myRepliesPageArgs(countArgs []any, reach *int, from *myRepliesCursor) []any {
	args := append(slices.Clone(countArgs), reach)
	if from != nil {
		args = append(args, from.at, from.thread)
	}
	return args
}

func myRepliesOrderOf(state string, row displaymodel.MyReplyRowV2) time.Time {
	if state == myRepliesStateDismissed && row.DismissedAt != nil {
		return *row.DismissedAt
	}
	return row.Reply.CreatedAt
}

func (s *Server) ScanMyReplyRows(ctx context.Context, rows pgx.Rows) ([]displaymodel.MyReplyRowV2, map[string]struct{}, error) {
	read := []displaymodel.MyReplyRowV2{}
	var answered map[string]struct{}
	for rows.Next() {
		row, answerWrite, err := scanMyReplyRow(ctx, rows, s.Deps.Origins)
		if err != nil {
			return nil, nil, err
		}
		if answerWrite {
			if answered == nil {
				answered = make(map[string]struct{})
			}
			answered[row.ThreadID] = struct{}{}
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("list my replies: %w", err)
	}
	return read, answered, nil
}

func scanMyReplyRow(ctx context.Context, scanned pgx.Row, origins text.Origins) (displaymodel.MyReplyRowV2, bool, error) {
	var row displaymodel.MyReplyRowV2
	var issueKey, issueTitle, project, slug, name, replyID, askType *string
	var subject, body string
	var author, rootAuthor, anchor, subjectDeletedBy, replyDeletedBy []byte
	var subjectEditedAt, subjectDeletedAt, replyDeletedAt *time.Time
	var answerWrite bool
	var readThrough time.Time
	var projectKey string
	var version int64
	var muted bool
	var rootScope, replyScope, agentID, agentKind, agentBody, agentScope *string
	var agentAuthor []byte
	var agentAt *time.Time
	if err := scanned.Scan(
		&row.ThreadID, &row.Kind, &row.Ref,
		&issueKey, &issueTitle, &row.IssueStatus, &project, &slug, &name,
		&subject, &subjectEditedAt, &subjectDeletedAt, &subjectDeletedBy,
		&replyID, &answerWrite, &author, &body, &replyDeletedAt, &replyDeletedBy, &row.Reply.CreatedAt,
		&row.Priority, &row.ResolvedPriority, &row.PriorityFrom, &projectKey, &readThrough, &row.Unread, &row.UnreadCount, &anchor,
		&row.DismissedAt, &version, &rootAuthor, &askType, &rootScope, &replyScope, &muted,
		&agentID, &agentKind, &agentAuthor, &agentBody, &agentAt, &agentScope,
	); err != nil {
		return displaymodel.MyReplyRowV2{}, false, fmt.Errorf("scan my reply: %w", err)
	}
	if askType != nil {
		row.AskType = *askType
	}
	row.PriorityFrom = core.ShownIssueKey(ctx, row.PriorityFrom)
	row.EditedAt = subjectEditedAt
	var err error
	if row.DeletedAt, row.DeletedBy, err = model.DeletedPostMark(subjectDeletedAt, subjectDeletedBy); err != nil {
		return displaymodel.MyReplyRowV2{}, false, err
	}
	if row.Reply.DeletedAt, row.Reply.DeletedBy, err = model.DeletedPostMark(replyDeletedAt, replyDeletedBy); err != nil {
		return displaymodel.MyReplyRowV2{}, false, err
	}
	if row.DeletedBy != nil {
		*row.DeletedBy = shownThreadActor(ctx, *row.DeletedBy)
	}
	if row.Reply.DeletedBy != nil {
		*row.Reply.DeletedBy = shownThreadActor(ctx, *row.Reply.DeletedBy)
	}
	row.Reply.Kind = "reply"
	if issueKey != nil {
		row.Issue = &model.OpenAskIssue{Key: *issueKey, Title: *issueTitle}
	} else if project != nil {
		row.Document = &model.OpenAskDocument{Project: *project, Slug: *slug, Name: *name}
	}
	row.Project = &projectKey
	row.ReadThrough = &readThrough
	row.Version, row.Muted = &version, &muted
	if replyID != nil {
		row.Reply.ID = *replyID
	}
	if err := readReplyPreview(ctx, &row.Reply, author, body, replyScope, origins); err != nil {
		return displaymodel.MyReplyRowV2{}, false, err
	}
	if rootAuthor != nil {
		row.RootAuthor = &model.Actor{}
		if err := json.Unmarshal(rootAuthor, row.RootAuthor); err != nil {
			return displaymodel.MyReplyRowV2{}, false, fmt.Errorf("decode my reply root author: %w", err)
		}
		subject = conversationkit.ShownCommentBody(ctx, *row.RootAuthor, subject)
		*row.RootAuthor = shownThreadActor(ctx, *row.RootAuthor)
	}
	row.Subject, row.SubjectPiece = refs.FirstLine(subject, origins)
	if len(anchor) > 0 {
		var value model.Anchor
		if err := model.DecodeAnchor(anchor, &value); err != nil {
			return displaymodel.MyReplyRowV2{}, false, fmt.Errorf("decode my reply anchor: %w", err)
		}
		row.Anchor = &value
	}
	row.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(rootScope))
	if agentID != nil && !access.HidesID(ctx, *agentID) {
		agent := displaymodel.MyReplyReply{ID: *agentID, Kind: "reply", CreatedAt: *agentAt}
		if *agentKind == "ask" {
			agent.Kind = "ask"
		}
		if err := readReplyPreview(ctx, &agent, agentAuthor, *agentBody, agentScope, origins); err != nil {
			return displaymodel.MyReplyRowV2{}, false, err
		}
		row.AgentReply = &agent
	}
	return row, answerWrite, nil
}

func readReplyPreview(ctx context.Context, reply *displaymodel.MyReplyReply, author []byte, body string, scope *string, origins text.Origins) error {
	if author != nil {
		if err := json.Unmarshal(author, &reply.Author); err != nil {
			return fmt.Errorf("decode my reply author: %w", err)
		}
		body = conversationkit.ShownCommentBody(ctx, reply.Author, body)
		reply.Author = shownThreadActor(ctx, reply.Author)
	}
	reply.FirstLine, _ = refs.FirstLine(body, origins)
	reply.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
	return nil
}

func shownThreadActor(ctx context.Context, actor model.Actor) model.Actor {
	viewer, held := core.ViewerFrom(ctx)
	if !held {
		return actor
	}
	if kind, id := core.ActorToldTo(viewer, actor.Kind, actor.ID); id != actor.ID {
		return model.Actor{Kind: kind, ID: id}
	}
	if actor.Act != nil {
		if _, id := core.ActorToldTo(viewer, "session", actor.Act.Session); id != actor.Act.Session {
			actor.Act, actor.Origin, actor.Project = nil, nil, nil
		}
	}
	return actor
}

func queueMyReplyPageDetails(ctx context.Context, b *pgx.Batch, page []displaymodel.MyReplyRowV2, answered map[string]struct{}, showGates bool, origins text.Origins) (map[string][]displaymodel.ApprovalGateLine, []string) {
	var issueKeys, sessions []string
	for index := range page {
		row := &page[index]
		if showGates && row.Issue != nil {
			issueKeys = append(issueKeys, row.Issue.Key)
		}
		if row.Session != nil {
			sessions = append(sessions, row.Session.ID)
		}
	}
	queueMyReplyAnswers(b, page, answered, origins)
	var gates map[string][]displaymodel.ApprovalGateLine
	if len(issueKeys) != 0 {
		gates = documentkit.QueueApprovalGates(ctx, b, issueKeys)
	}
	return gates, sessions
}

func queueMyReplyAnswers(b *pgx.Batch, page []displaymodel.MyReplyRowV2, answered map[string]struct{}, origins text.Origins) {
	ids := []string{}
	var rowOf map[string]*displaymodel.MyReplyRowV2
	for i := range page {
		row := &page[i]
		if _, ok := answered[row.ThreadID]; !ok || row.Kind != "ask" {
			continue
		}
		if rowOf == nil {
			rowOf = make(map[string]*displaymodel.MyReplyRowV2)
		}
		ids = append(ids, row.ThreadID)
		rowOf[row.ThreadID] = row
	}
	b.Queue(inboxsql.MyReplyAnswers, ids).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			ask, err := scanMyReplyAnswer(rows)
			if err != nil {
				return err
			}
			answerReply(&rowOf[ask.ID].Reply, ask, origins)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the answers of my replies: %w", err)
		}
		return nil
	})
}

func queueMyReplyCheckIns(b *pgx.Batch, page []displaymodel.MyReplyRowV2, now time.Time, visibility string, who model.Actor) map[string][]inbox.CheckInForm {
	var ids []string
	rowOf := make(map[string]*displaymodel.MyReplyRowV2)
	for index := range page {
		row := &page[index]
		if row.Kind != myReplyKindComment {
			continue
		}
		ids = append(ids, row.ThreadID)
		rowOf[row.ThreadID] = row
	}
	if len(ids) == 0 {
		return nil
	}
	forms := make(map[string][]inbox.CheckInForm)
	b.Queue(inboxsql.PageCheckIns, ids, visibility, refs.VisibilityArg(who)).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var thread string
			var candidates []inbox.CheckInForm
			mark, err := checkInRowMark(rows, now, &candidates, &thread)
			if err != nil {
				return err
			}
			if row := rowOf[thread]; row != nil {
				row.CheckIn = mark
				forms[thread] = candidates
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the check-ins of my replies: %w", err)
		}
		return nil
	})
	return forms
}

func checkInRowMark(row pgx.Row, now time.Time, extra ...any) (*displaymodel.CheckInRowMarkV2, error) {
	var silent *time.Time
	read, err := checkins.ScanRow(row, append([]any{&silent}, extra...)...)
	if err != nil {
		return nil, fmt.Errorf("read a thread's check-in: %w", err)
	}
	mark, next := checkins.Judge(read, silent, now)
	return &displaymodel.CheckInRowMarkV2{
		CheckInRowMark: displaymodel.CheckInRowMark{ID: read.ID, State: read.State, NextDueAt: next, Mark: mark},
	}, nil
}

func scanMyReplyAnswer(row pgx.Row) (asks.Ask, error) {
	var id, state string
	var answer, nodeAnswer []byte
	if err := row.Scan(&id, &state, &answer, &nodeAnswer); err != nil {
		return asks.Ask{}, fmt.Errorf("scan the answer of my reply: %w", err)
	}
	return asks.ReadAnswer(id, state, answer, nodeAnswer)
}

func answerReply(reply *displaymodel.MyReplyReply, ask asks.Ask, origins text.Origins) {
	if ask.Answer == nil {
		return
	}
	reply.Kind = "answer"
	reply.Author = model.Actor{Kind: "user", ID: ask.Answer.User}
	reply.FirstLine, _ = refs.FirstLine(ask.Answer.Line(), origins)
}

type threadReadInput struct {
	ReadThrough *string `json:"read_through" required:"true"`
}

const threadReadMoves = `login = $1 and thread_id = $2 and read_through < least($3::text::timestamptz, now())`

func (s *Server) putThreadRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "thread", apicode.ThreadIDInput) {
		return
	}
	var input threadReadInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.ReadThrough == nil {
		core.WriteError(w, r, apicode.InvalidState, "read_through is required")
		return
	}
	if err := checkAgentStateCutoff(s.Clock().Now(), "read_through", input.ReadThrough); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var project string
	var moves bool
	tx, err := s.beginMarkInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if err := capCutoffs(ctx, tx, input.ReadThrough); err != nil {
			return err
		}
		project, moves, err = lockThreadRead(ctx, tx, actor, r.PathValue("id"), *input.ReadThrough)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var event *model.Event
	if moves {
		if event, err = writeThreadReadIn(r.Context(), tx, actor, r.PathValue("id"), project, *input.ReadThrough); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if event != nil {
		written, err := s.AppendEvent(r.Context(), tx, *event)
		if err == nil {
			err = tx.Commit(r.Context())
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.Publish(r.Context(), written)
	}
	w.WriteHeader(http.StatusNoContent)
}

func lockThreadRead(ctx context.Context, tx pgx.Tx, actor model.Actor, threadID, readThrough string) (project string, moves bool, err error) {
	if access.HidesID(ctx, threadID) {
		return "", false, nil
	}
	login := model.CanonicalLogin(actor.ID)
	var issueKey, artifactID *string
	err = tx.QueryRow(ctx, `
		select project_key, issue_key, artifact_id::text from user_threads
		where login = $1 and thread_id = $2 and `+store.ProjectThreadPartSQL("user_threads"), login, threadID).Scan(&project, &issueKey, &artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	owner := store.OwnerOf(issueKey, artifactID)
	if owner == nil {
		return "", false, fmt.Errorf("the caller's user_threads row of thread %s names no issue and no document", threadID)
	}
	if err := store.LockOwnerAndRead(ctx, tx, *owner,
		`select exists (select 1 from user_threads where `+threadReadMoves+`)`,
		[]any{login, threadID, readThrough}, &moves); err != nil || !moves {
		return "", false, err
	}
	return project, true, lockInboxProjects(ctx, tx, []string{project})
}

func writeThreadReadIn(ctx context.Context, tx pgx.Tx, actor model.Actor, threadID, project, readThrough string) (*model.Event, error) {
	login := model.CanonicalLogin(actor.ID)
	moved, err := tx.Exec(ctx, `
		update user_threads set read_through = least($3::text::timestamptz, now())
		where `+threadReadMoves+` and project_key = $4`, login, threadID, readThrough, project)
	if err != nil || moved.RowsAffected() == 0 {
		return nil, err
	}
	event := model.UserThreadStateUpdated.New(
		model.Event{ProjectKey: &project}, actor, model.UserThreadStateEventPayload{Login: login, ThreadID: threadID},
	)
	return &event, nil
}
