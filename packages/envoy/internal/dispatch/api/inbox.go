package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type inboxIssue struct {
	Key      string  `json:"key"`
	Title    string  `json:"title"`
	Assignee *string `json:"assignee"`
}

type inboxDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

// askThread is the initial data a card renders beside an ask: its reply chain, the rewordings
// the question went through, its answers, and the sessions it reaches. The Inbox and an issue's
// ask list asked for a thread both carry one per ask, so a client renders a thread without a
// fetch per ask. `answers` is empty on an Inbox row, which is an open ask; the issue ask list
// fills it for the answered asks on the page.
type askThread struct {
	Replies   []shapedComment                  `json:"replies"`
	Edits     []askEditRead                    `json:"edits"`
	Answers   []displaymodel.AskAnswerWithTree `json:"answers"`
	Followers []model.AskFollower              `json:"followers"`
	askReach
}

// askReach is who besides the followers a person's answer and replies on an ask reach: the
// session holding the claim on the ask's issue (the outbox's claimant route) and the issue's
// route, a session or a role holder. The embedded model.IssueRouteReach is that route's reach
// right now (routeRoster.reach, the same the issue reads carry): RouteStatus says whether the
// route reaches anyone (live, no_holder, or unknown when the listener did not answer), and
// RouteHolder is the session it reaches while live, so a reader can count a session that is both
// claimant and route holder once and tell an unreachable route from one it cannot see.
// Claimant is null while nobody or a person holds the claim; Route, RouteStatus and RouteHolder
// while the issue has no route; RouteHolder whenever RouteStatus is not live; and all four on a
// project document's ask, which has no issue. The single-ask read and every askThread carry it
// at the same keys.
type askReach struct {
	Claimant *string `json:"claimant"`
	Route    *string `json:"route"`
	model.IssueRouteReach
}

type inboxAsk struct {
	shapedAsk
	Issue    *inboxIssue    `json:"issue,omitempty"`
	Document *inboxDocument `json:"document,omitempty"`
	Priority *int           `json:"priority"`
	// ResolvedPriority and PriorityFrom are the ask's issue's (model.Issue's), null on a project
	// document's ask, which has no issue.
	ResolvedPriority *int                `json:"resolved_priority"`
	PriorityFrom     *string             `json:"priority_from"`
	LastReply        *model.AskLastReply `json:"last_reply"`
	// A project document's ask has no issue and no gate.
	ApprovalGate []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	// SnoozedUntil is the caller's own snooze on this row, null when they have not snoozed it.
	// It is surfaced, never filtered: the row stays in everyone's inbox including its snoozer's,
	// who folds it away while this moment is still ahead and sees it again once it passes.
	SnoozedUntil *string   `json:"snoozed_until"`
	Thread       askThread `json:"thread"`
}

// inboxAssigneeFilter turns ?assignee= into the SQL mode and email the inbox query binds:
// "" (no filter), "unassigned", or "login" with the canonical email of a person who has signed
// in. `me` is the caller; a named person is canonicalised first so a shared `?assignee=Alice@…`
// link never 400s.
func (s *server) inboxAssigneeFilter(ctx context.Context, raw string, caller model.Actor) (mode, login string, err error) {
	switch value := strings.TrimSpace(raw); value {
	case "":
		return "", "", nil
	case "unassigned":
		return "unassigned", "", nil
	case "me":
		return "login", model.CanonicalLogin(caller.ID), nil
	default:
		login, err := s.allowedLogin(ctx, value)
		if err != nil {
			return "", "", err
		}
		return "login", login, nil
	}
}

const inboxViewer = "(select arg from ask_visibility)"

func (s *server) listInbox(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	project := strings.TrimSpace(r.URL.Query().Get("project"))
	assigneeMode, assigneeLogin, err := s.inboxAssigneeFilter(r.Context(), r.URL.Query().Get("assignee"), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	credential, err := s.requestCredentialArgument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The ask threads and approval reasons share one lookup of stored display trees.
	trees := wantsDisplayTrees(r)
	reader := s.readDisplayTrees(r.Context(), trees)
	reads, err := s.readInboxAsks(r.Context(), caller, credential, project, assigneeMode, assigneeLogin, reader)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks := shapeInboxAsks(reads, s.askRouteReachReader(r.Context()), reader)
	reader.resolve()
	if err := s.inboxAtTheCut(r.Context(), asks, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	gated := 0
	for index := range asks {
		if len(asks[index].ApprovalGate) > 0 {
			gated++
		}
	}
	accesslog.NoteInboxGated(r.Context(), gated)
	// The route answers open asks alone, and no ask is a comment, so none quotes document text.
	accesslog.NoteInboxQuoted(r.Context(), 0)
	WriteJSON(w, http.StatusOK, asks)
}

// inboxAskRead is what listInbox's shape takes of one ask (shapeInboxAsks): its row with the
// details a read of asks a person is shown carries applied (queueAskReadDetails) and its issue's
// approval gate set, and the parts its card's thread is shaped from.
type inboxAskRead struct {
	ask    inboxAsk
	thread askThreadParts
}

// shapeInboxAsks is listInbox's shape half, which GET /api/v2/me/inbox's ask entries share
// (listMyInboxV2): each ask's card thread from its parts (shapeAskThread), then each row's shape
// over the request's reader, which the caller resolves. It sends no statement. The row's shape is
// taken once the ask is final: the read half has written the part ids of its options and of its
// answer into the row these fields stand in front of.
func shapeInboxAsks(reads []inboxAskRead, resolveRoute func(*askReach), reader *displayTreeReader) []inboxAsk {
	asks := make([]inboxAsk, len(reads))
	for index := range reads {
		asks[index] = reads[index].ask
		asks[index].Thread = shapeAskThread(reads[index].thread, reader)
		resolveRoute(&asks[index].Thread.askReach)
	}
	for index := range asks {
		asks[index].shape(reader)
	}
	return asks
}

// readInboxAsks is listInbox's read half: the asks the Inbox lists for project (every project
// where it is empty) under the assignee filter inboxAssigneeFilter read, in the Inbox's order, each
// with its details, its approval gate and its card thread's parts.
func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, credential []byte, project, assigneeMode, assigneeLogin string, reader *displayTreeReader) ([]inboxAskRead, error) {
	// waiting_on is askReadColumns' alias for the turn rule, 'human' or 'agent' on an open ask, so
	// sorting it descending puts the human's turn first. ORDER BY can name an output column only
	// bare, never inside an expression such as `waiting_on = 'agent'`, so the rule runs once a row.
	//
	// ?assignee= filters on the person the ask waits on (askedOfPersonExpression), not on the
	// issue's assignee: an ask with an explicit recipient is in that person's list, while an ask
	// with no explicit recipient on an unassigned issue follows the project default.
	// askReadFrom joins all three tables that expression reads - the ask's issue as
	// i, its own document as ar and their project as p - so this read joins none of them itself
	// and reads the document's columns off the shared join. `unassigned` is left standing for
	// the caller that sends it: every question reaches a person now, so it answers nothing.
	//
	// An ask is open here while its row and its node both say so (askOpenOf): the row's state
	// lets the partial index asks_open (0001) pick the candidates out of every ask of the
	// instance, and the node, the state every row here shows (scanAskRead), decides (R3). An
	// owner's lists by state read one owner's asks through that owner's own index and pick by the
	// node alone (listIssueAsksQueryOpen); the Inbox reads every owner's, which without the row's
	// test would probe the node of every ask stored. At a cut the asks shadow names no node, so
	// the shadow's state decides.
	//
	// The rows are ordered by the priority each ask's issue resolves to (refs.IssuePriorityTerms:
	// its own, else the nearest issue's above it), so an ask on a child that takes P0 from a parent
	// stands with the P0 asks. `subjects` is the issues of the asks this read can list
	// (inboxListedAsks), so the walk climbs once for the page rather than once per row, and from no
	// issue the read cannot answer.
	//
	// At a cut the inbox applies the same rule to the records at the cut (decision 10 of
	// INFRA-4620's plan). The caller's snoozes keep no history, so the read joins none and each
	// row leaves its snooze out (inboxAtTheCut). An ask whose person rests on a project default
	// that the records at the cut do not give has no person at the cut, which is neither the
	// filter's person nor nobody, so it is in no ?assignee= answer.
	// Bind no snooze login for an as-of read, because it has no snooze join.
	_, atCut := asof.CutFrom(ctx)
	args := []any{project, assigneeMode, assigneeLogin, credential}
	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	if !atCut {
		args = append(args, caller.ID)
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $5`
	}
	listed := inboxsql.InboxListedAsks("$1", inboxViewer)
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		with recursive ask_visibility as materialized (select `+access.ResolveArgumentSQL("$4")+` as arg), subjects as (
			select distinct i.key
			from asks a
			join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where `+listed+`
		), `+refs.IssuePriorityTerms+`
		select `+inboxsql.AskReadColumns+`,
		       i.key, i.title, i.assignee, i.priority, `+refs.IssuePriorityColumns+`,
		       ar.project_key, ar.slug, ar.name, `+snoozeColumn+`, statement_timestamp()
		`+inboxsql.AskReadFrom+`
		`+refs.IssuePriorityJoin+snoozeJoin+`
		where `+listed+`
		  and ($2 = ''
		       or ($2 = 'unassigned' and `+inboxsql.AskedOfPersonExpression+` is null)
		       or ($2 = 'login' and `+inboxsql.AskedOfPersonExpression+` = $3))
		order by `+refs.IssuePriorityResolved+` asc nulls last, waiting_on desc,
		         coalesce(lr.created_at, a.created_at) desc, a.id desc
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	asks := []inboxAsk{}
	var listedAt time.Time
	for rows.Next() {
		ask, err := scanInboxAsk(rows, &listedAt)
		if err != nil {
			return nil, err
		}
		if atCut && assigneeMode != "" && ask.WaitingOnPerson == "" {
			continue
		}
		asks = append(asks, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	askPointers := make([]*model.Ask, len(asks))
	askIDs := make([]string, len(asks))
	var issueKeys []string
	for index := range asks {
		askPointers[index] = &asks[index].Ask
		askIDs[index] = asks[index].ID
		if issue := asks[index].Issue; issue != nil {
			issueKeys = append(issueKeys, issue.Key)
		}
	}
	// Read gates for the same issues the Inbox listed, in its ask-details batch. The asks' counts and
	// their threads are read in slices once the read's transaction has committed
	// (countAskBacklinksInSlices, readInboxAskThreadParts), each slice a transaction of its own, so no
	// transaction grows with the Inbox; a slice takes a connection of the pool, which refuses a
	// second one to a caller that still holds the transaction's.
	batch := &pgx.Batch{}
	applyAskDetails := queueAskReadDetailsCounted(ctx, batch, caller, askPointers, false)
	gates := queueApprovalGates(ctx, batch, issueKeys)
	if batch.Len() != 0 {
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return nil, err
		}
	}
	if err := applyAskDetails(); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if err := countAskBacklinksInSlices(ctx, s.deps.Store.Pool, caller, askPointers, inboxCountSlice); err != nil {
		return nil, err
	}
	parts, err := s.readInboxAskThreadParts(ctx, caller, credential, askIDs, listedAt)
	if err != nil {
		return nil, err
	}
	// The rows of one issue share its gate, so each gate's reasons are registered once.
	for _, gate := range gates {
		registerApprovalGateTrees(reader, gate)
	}
	reads := make([]inboxAskRead, len(asks))
	for index := range asks {
		if issue := asks[index].Issue; issue != nil {
			asks[index].ApprovalGate = gates[issue.Key]
		}
		reads[index] = inboxAskRead{ask: asks[index], thread: parts[asks[index].ID]}
	}
	return reads, nil
}

// scanInboxAsk reads one row of the Inbox's ask read (readInboxAsks): the ask, its newest reply,
// its issue's key, title, assignee and priorities, its document's project, slug and name, and the
// caller's snooze; extra receives the columns after them, as GET /api/v2/me/inbox's ask records
// carry its identity event and its priority rank.
func scanInboxAsk(scanned pgx.Row, extra ...any) (inboxAsk, error) {
	var ask inboxAsk
	var issueKey, issueTitle, issueAssignee, documentProject, documentSlug, documentName *string
	var snoozedUntil *time.Time
	row, reply, err := scanAskRead(scanned, append([]any{&issueKey, &issueTitle, &issueAssignee, &ask.Priority,
		&ask.ResolvedPriority, &ask.PriorityFrom, &documentProject, &documentSlug, &documentName, &snoozedUntil}, extra...)...)
	if err != nil {
		return inboxAsk{}, err
	}
	ask.Ask = row
	ask.LastReply = reply
	if snoozedUntil != nil {
		stamp := timestampValue(*snoozedUntil)
		ask.SnoozedUntil = &stamp
	}
	if issueKey != nil {
		ask.Issue = &inboxIssue{Key: *issueKey, Title: *issueTitle, Assignee: issueAssignee}
	}
	if documentProject != nil {
		ask.Document = &inboxDocument{Project: *documentProject, Slug: *documentSlug, Name: *documentName}
	}
	return ask, nil
}
