package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	ApprovalGate []model.ApprovalGateLine `json:"approval_gate,omitempty"`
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

// inboxListedAsks is the filter of the asks the Inbox lists, over the ask aliased a, its issue i and
// its own document ar (the joins of askReadFrom): an open ask, as its row and its node both say
// (askOpenOf), on an open issue where it has one, of the project $1 names, or of any where $1 is
// empty. loadInbox reads it twice, as its own filter and as the filter of `subjects`, the issues
// its priority walk climbs from, so the walk climbs from the issue of every ask the read can list:
// a change of which asks the Inbox lists moves the walk with it, and no listed ask reads a
// resolved priority of null for want of a climb. The count reads take it as the filter of their one
// statement (inboxCountRowsStatement, api/inbox_counts.go), so they count the asks this read lists.
var inboxListedAsks = askOpenOf("a") + `
		  and (i.key is null or i.closed_at is null)
		  and ($1 = '' or coalesce(i.project_key, ar.project_key) = $1)`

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
	asks, gated, err := s.loadInbox(r.Context(), caller, project, assigneeMode, assigneeLogin, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	accesslog.NoteInboxGated(r.Context(), gated)
	// The route answers open asks alone, and no ask is a comment, so none quotes document text.
	accesslog.NoteInboxQuoted(r.Context(), 0)
	WriteJSON(w, http.StatusOK, asks)
}

// loadInbox is the read behind GET /api/v1/inbox: the open asks waiting on somebody, narrowed to
// one project and one assignee when the caller asked for that, each with the details and the
// thread a card draws, and at a cut with what inboxAtTheCut names left out. project is "" for
// every project; assigneeMode and assigneeLogin are what inboxAssigneeFilter made of ?assignee=,
// "" and "" for no narrowing.
//
// listInbox calls it, and so does GET /api/v1/landing: only an Inbox landing carries this list,
// in page.inbox. The statement lives here and in no other reader, so the two answers cannot
// differ. trees is what the request asked for (wantsDisplayTrees), so the landing's rows carry
// the trees the route's do.
// The second result counts the rows carrying an approval gate for the route's access log.
func (s *server) loadInbox(ctx context.Context, caller model.Actor, project, assigneeMode, assigneeLogin string, trees bool) ([]inboxAsk, int, error) {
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
	//
	// The caller's login is bound only where the snooze join that reads it is added, and the join
	// names it by the place it is appended at, so no other argument moves it.
	_, atCut := asof.CutFrom(ctx)
	args := []any{project, assigneeMode, assigneeLogin}
	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	if !atCut {
		args = append(args, model.CanonicalLogin(caller.ID))
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $`+strconv.Itoa(len(args))
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		with recursive subjects as (
			select distinct i.key
			from asks a
			join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where `+inboxListedAsks+`
		), `+refs.IssuePriorityTerms+`
		select `+askReadColumns+`,
		       i.key, i.title, i.assignee, i.priority, `+refs.IssuePriorityColumns+`,
		       ar.project_key, ar.slug, ar.name, `+snoozeColumn+`
		`+askReadFrom+`
		`+refs.IssuePriorityJoin+snoozeJoin+`
		where `+inboxListedAsks+`
		  and ($2 = ''
		       or ($2 = 'unassigned' and `+askedOfPersonExpression+` is null)
		       or ($2 = 'login' and `+askedOfPersonExpression+` = $3))
		order by `+refs.IssuePriorityResolved+` asc nulls last, waiting_on desc,
		         coalesce(lr.created_at, a.created_at) desc, a.id desc
	`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	asks := []inboxAsk{}
	for rows.Next() {
		var ask inboxAsk
		var issueKey, issueTitle, issueAssignee, documentProject, documentSlug, documentName *string
		var snoozedUntil *time.Time
		row, reply, err := scanAskRead(rows, &issueKey, &issueTitle, &issueAssignee, &ask.Priority, &ask.ResolvedPriority, &ask.PriorityFrom, &documentProject, &documentSlug, &documentName, &snoozedUntil)
		if err != nil {
			return nil, 0, err
		}
		if atCut && assigneeMode != "" && row.WaitingOnPerson == "" {
			continue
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
		asks = append(asks, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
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
	// Read gates and ask details in the route's shared batch.
	batch := &pgx.Batch{}
	applyAskDetails := queueAskReadDetails(ctx, batch, caller, askPointers)
	gates := queueApprovalGates(ctx, batch, issueKeys)
	if batch.Len() != 0 {
		if err := s.deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return nil, 0, err
		}
	}
	if err := applyAskDetails(); err != nil {
		return nil, 0, err
	}
	// The Inbox's asks and the threads under them are one read of the stored trees: each row
	// registers its texts with this reader, and one query answers the page.
	reader := s.readDisplayTrees(ctx, trees)
	threads, err := s.loadAskThreads(ctx, caller, askIDs, reader)
	if err != nil {
		return nil, 0, err
	}
	gated := 0
	for index := range asks {
		if issue := asks[index].Issue; issue != nil {
			asks[index].ApprovalGate = gates[issue.Key]
		}
		if len(asks[index].ApprovalGate) > 0 {
			gated++
		}
		asks[index].Thread = threads[asks[index].ID]
		// The row's shape is taken once the ask is final: attachAskReadFields has just written
		// the part ids of its options and of its answer into the row these fields stand in
		// front of.
		asks[index].shape(reader)
	}
	reader.resolve()
	if err := s.inboxAtTheCut(ctx, asks, trees); err != nil {
		return nil, 0, err
	}
	return asks, gated, nil
}
