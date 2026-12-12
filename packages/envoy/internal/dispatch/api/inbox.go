package api

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
// empty. listInbox reads it twice, as its own filter and as the filter of `subjects`, the issues
// its priority walk climbs from, so the walk climbs from the issue of every ask the read can list:
// a change of which asks the Inbox lists moves the walk with it, and no listed ask reads a
// resolved priority of null for want of a climb. The count reads take it as the filter of their one
// statement (inboxCountRowsStatement, api/inbox_counts.go), so they count the asks this read lists.
var inboxListedAsks = askOpenOf("a") + `
		  and (i.key is null or i.closed_at is null)
		  and ($1 = '' or coalesce(i.project_key, ar.project_key) = $1)`

// inboxSubjects is the head of both of readInbox's statements: `subjects`, the issues of the asks
// the read can list (inboxListedAsks), and the priority walk that climbs from them
// (refs.IssuePriorityTerms).
var inboxSubjects = `
		with recursive subjects as (
			select distinct i.key
			from asks a
			join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where ` + inboxListedAsks + `
		), ` + refs.IssuePriorityTerms

// inboxOrder is the Inbox's order, which both of readInbox's statements read: the priority each
// ask's issue resolves to, the turn rule descending, so 'human' (a person's turn) before 'agent',
// the newest reply or, for none, the ask's own creation first, then the ask's id. waitingOn is how
// the statement names the turn rule: the route's statement names askReadColumns' output column
// waiting_on, since ORDER BY can name an output column only bare, never inside an expression such
// as `waiting_on = 'agent'`, so the rule runs once a row; a window cannot name an output column at
// all, so an inbox view's statement names the expression itself (waitingOnExpression).
func inboxOrder(waitingOn string) string {
	return refs.IssuePriorityResolved + ` asc nulls last, ` + waitingOn + ` desc,
		         coalesce(lr.created_at, a.created_at) desc, a.id desc`
}

// listInbox is GET /api/v1/inbox: the caller's Inbox (readInbox), every row whole, with no access
// clause and the display trees the request asked for.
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
	listing, err := s.readInbox(r.Context(), caller, inboxRead{
		project: project, assigneeMode: assigneeMode, assigneeLogin: assigneeLogin, trees: wantsDisplayTrees(r),
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	gated := 0
	for index := range listing.asks {
		if len(listing.asks[index].ApprovalGate) > 0 {
			gated++
		}
	}
	accesslog.NoteInboxGated(r.Context(), gated)
	// The route answers open asks alone, and no ask is a comment, so none quotes document text.
	accesslog.NoteInboxQuoted(r.Context(), 0)
	WriteJSON(w, http.StatusOK, listing.asks)
}

// inboxRead is what one read of the Inbox reads (readInbox): the route's filters - project, the
// asks of one project, empty for every project's, and assigneeMode and assigneeLogin, as
// inboxAssigneeFilter answers ?assignee= - whether the rows carry their display trees, and, for
// an inbox view (live_list_inbox.go), view. Nil view is the route's read, which answers every row
// whole and binds no access clause.
type inboxRead struct {
	project, assigneeMode, assigneeLogin string
	trees                                bool
	view                                 *inboxViewRead
}

// inboxViewRead is what an inbox view's read adds to the route's (inboxBoundedStatement): bound,
// how many rows it answers whole, each row past it bringing only its keys and document
// dependencies (inboxListing.listed), and viewer, which holds the rows to what it may see
// (access.ItemOwnerClause over each ask's issue and document). The two come together, so no read
// binds a viewer without a bound or a bound without a viewer's clause.
type inboxViewRead struct {
	bound  int64
	viewer model.Viewer
}

// inboxListing is what readInbox answers: asks, the rows it answered whole, in the Inbox's order,
// and, for a bounded read, the lightweight row and gate dependencies of every listed row,
// within the bound and past it. The route's read leaves those dependencies nil.
type inboxListing struct {
	asks          []inboxAsk
	listed        []inboxListedAsk
	gateDocuments map[string][]string
	gateRoles     map[string][]string
}

// inboxListedAsk retains the document uses separately: a rename changes displayed names, while
// versions and reviews change approval requests, not a block document's metadata.
type inboxListedAsk struct {
	id, issue, document, project    string
	block, anchor, approvalDocument string
	approvalDocuments               []string
}

// readInbox reads caller's Inbox as read asks: the route's answer when read names no view, and an
// inbox view's rows when it names one.
func (s *server) readInbox(ctx context.Context, caller model.Actor, read inboxRead) (inboxListing, error) {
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
	// instance, and the node, the state every row here shows (scanAskRead), decides. An
	// owner's lists by state read one owner's asks through that owner's own index and pick by the
	// node alone (listIssueAsksQueryOpen); the Inbox reads every owner's, which without the row's
	// test would probe the node of every ask stored. At a cut the asks shadow names no node, so
	// the shadow's state decides.
	//
	// The rows are ordered by the priority each ask's issue resolves to (refs.IssuePriorityTerms:
	// its own, else the nearest issue's above it), so an ask on a child that takes P0 from a parent
	// stands with the P0 asks (inboxOrder). `subjects` is the issues of the asks this read can list
	// (inboxSubjects), so the walk climbs once for the page rather than once per row, and from no
	// issue the read cannot answer.
	//
	// At a cut the inbox applies the same rule to the records at the cut.
	// The caller's snoozes keep no history, so the read joins none and each
	// row leaves its snooze out (inboxAtTheCut). An ask whose person rests on a project default
	// that the records at the cut do not give has no person at the cut, which is neither the
	// filter's person nor nobody, so it is in no ?assignee= answer.
	//
	// The caller's login is bound only where the snooze join that reads it is added, and the join
	// names it by the place it is appended at, so no other argument moves it.
	_, atCut := asof.CutFrom(ctx)
	args := []any{read.project, read.assigneeMode, read.assigneeLogin}
	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	if !atCut {
		args = append(args, model.CanonicalLogin(caller.ID))
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $`+strconv.Itoa(len(args))
	}
	// The route's statement and an inbox view's (inboxBoundedStatement) share every part that
	// decides which rows the Inbox lists, in which order and with which columns: the head
	// (inboxSubjects), where, the filter of the listed asks and ?assignee=, row, each row's columns
	// and joins, and the order (inboxOrder).
	where := inboxListedAsks + `
		  and ($2 = ''
		       or ($2 = 'unassigned' and ` + askedOfPersonExpression + ` is null)
		       or ($2 = 'login' and ` + askedOfPersonExpression + ` = $3))`
	row := `select ` + askReadColumns + `,
		       i.key, i.title, i.assignee, i.priority, ` + refs.IssuePriorityColumns + `,
		       ar.project_key, ar.slug, ar.name, ` + snoozeColumn + `
		` + askReadFrom + `
		` + refs.IssuePriorityJoin + snoozeJoin
	var statement string
	if read.view != nil {
		statement = inboxBoundedStatement(&args, *read.view, where, row)
	} else {
		statement = inboxSubjects + `
		` + row + `
		where ` + where + `
		order by ` + inboxOrder(`waiting_on`)
	}
	rows, err := s.deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return inboxListing{}, err
	}
	defer rows.Close()
	listing := inboxListing{asks: []inboxAsk{}}
	// A bounded read's rows end in their key columns, which every row of it scans into listed (keys)
	// before listing copies it. A row past the bound reads its key columns alone, into past: every
	// column before them is null (inboxBoundedStatement), which a nil destination skips. past is made
	// at the first row past the bound and serves every row after it.
	var listed inboxListedAsk
	var keys, past []any
	if read.view != nil {
		keys = []any{&listed.id, &listed.issue, &listed.document, &listed.project,
			&listed.block, &listed.anchor, &listed.approvalDocument, &listed.approvalDocuments}
	}
	for place := int64(0); rows.Next(); place++ {
		if read.view != nil && place >= read.view.bound {
			if past == nil {
				past = make([]any, len(rows.FieldDescriptions()))
				copy(past[len(past)-len(keys):], keys)
			}
			if err := rows.Scan(past...); err != nil {
				return inboxListing{}, err
			}
			listing.listed = append(listing.listed, listed)
			listed.approvalDocuments = nil
			continue
		}
		var ask inboxAsk
		var issueKey, issueTitle, issueAssignee, documentProject, documentSlug, documentName *string
		var snoozedUntil *time.Time
		scanned, reply, err := scanAskRead(rows, append([]any{&issueKey, &issueTitle, &issueAssignee, &ask.Priority, &ask.ResolvedPriority, &ask.PriorityFrom, &documentProject, &documentSlug, &documentName, &snoozedUntil}, keys...)...)
		if err != nil {
			return inboxListing{}, err
		}
		if read.view != nil {
			listing.listed = append(listing.listed, listed)
			listed.approvalDocuments = nil
		}
		if atCut && read.assigneeMode != "" && scanned.WaitingOnPerson == "" {
			continue
		}
		ask.Ask = scanned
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
		listing.asks = append(listing.asks, ask)
	}
	if err := rows.Err(); err != nil {
		return inboxListing{}, err
	}
	asks := listing.asks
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
	// Read gates for the same issues the Inbox listed, in its ask-details batch: the route's rows
	// and an inbox view's alike.
	batch := &pgx.Batch{}
	applyAskDetails := queueAskReadDetails(ctx, batch, caller, askPointers)
	gates := queueApprovalGates(ctx, batch, issueKeys)
	if read.view != nil {
		var listedIssues []string
		for _, row := range listing.listed {
			if row.issue != "" {
				listedIssues = append(listedIssues, row.issue)
			}
		}
		slices.Sort(listedIssues)
		listedIssues = slices.Compact(listedIssues)
		if len(listedIssues) != 0 {
			listing.gateDocuments = make(map[string][]string, len(listedIssues))
			listing.gateRoles = make(map[string][]string, len(listedIssues))
			// Keep selected ids and missing roles for every issue without reading overflow
			// rows' details, reviews, versions or threads.
			batch.Queue(gateArtifactsTerms+`
				select i.key, i.steps, coalesce(d.id::text, '')
				from gate_issues i left join gate_artifacts d on d.key = i.key
			`, listedIssues).Query(func(rows pgx.Rows) error {
				for rows.Next() {
					var key, document string
					var steps []string
					if err := rows.Scan(&key, &steps, &document); err != nil {
						return err
					}
					listing.gateRoles[key] = steps
					if document != "" {
						listing.gateDocuments[key] = append(listing.gateDocuments[key], document)
					}
				}
				return rows.Err()
			})
		}
	}
	if batch.Len() != 0 {
		if err := s.deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return inboxListing{}, err
		}
	}
	if err := applyAskDetails(); err != nil {
		return inboxListing{}, err
	}
	if read.view != nil {
		// The metadata and shown gates can straddle a retirement. Merge their selected ids
		// once per issue so a displayed dependency is retained without one copy per ask.
		for issue, gate := range gates {
			documents := listing.gateDocuments[issue]
			for _, line := range gate {
				if line.ArtifactID != nil && !slices.Contains(documents, *line.ArtifactID) {
					documents = append(documents, *line.ArtifactID)
				}
			}
			listing.gateDocuments[issue] = documents
		}
	}
	// The Inbox's asks and the threads under them are one read of the stored trees: each row
	// registers its texts with this reader, and one query answers the page.
	reader := s.readDisplayTrees(ctx, read.trees)
	threads, err := s.loadAskThreads(ctx, caller, askIDs, reader)
	if err != nil {
		return inboxListing{}, err
	}
	for index := range asks {
		if issue := asks[index].Issue; issue != nil {
			asks[index].ApprovalGate = gates[issue.Key]
		}
		asks[index].Thread = threads[asks[index].ID]
		// The row's shape is taken once the ask is final: attachAskReadFields has just written
		// the part ids of its options and of its answer into the row these fields stand in
		// front of.
		asks[index].shape(reader)
	}
	reader.resolve()
	if err := s.inboxAtTheCut(ctx, asks, read.trees); err != nil {
		return inboxListing{}, err
	}
	return listing, nil
}

// inboxBoundedStatement is readInbox's one statement for an inbox view, binding what it adds to
// args, over where and row, the route's filter and each row's columns and joins (readInbox):
// `listed` numbers every row in its order, with its keys and document dependencies, held to
// view's viewer (access.ItemOwnerClause over the ask's issue and its own document). Each row
// within view's bound reads every column the route reads through a lateral join of row; each
// row past it reads those columns as null, followed by its lightweight dependencies alone.
func inboxBoundedStatement(args *[]any, view inboxViewRead, where, row string) string {
	*args = append(*args, access.VisibilityArgument(view.viewer), view.bound)
	viewer, bound := "$"+strconv.Itoa(len(*args)-1), "$"+strconv.Itoa(len(*args))
	return inboxSubjects + `, listed as (
			select a.id, coalesce(i.key, '') as issue_key, coalesce(a.artifact_id::text, '') as document_id,
			       coalesce(i.project_key, ar.project_key, '') as project_key,
			       coalesce(a.block_artifact_id::text, '') as block_document_id,
			       coalesce(aa.id::text, '') as anchor_document_id,
			       coalesce(pa.id::text, '') as approval_document_id,
			       array(select jsonb_array_elements_text(` + docs.ApprovalDocumentsJSONPath + `)) as approval_document_ids,
			       row_number() over (order by ` + inboxOrder(`(`+waitingOnExpression+`)`) + `) as place
			` + askReadFrom + `
			` + refs.IssuePriorityJoin + `
			where ` + where + `
			  and ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", viewer) + `
		)
		select whole.*, listed.id::text, listed.issue_key, listed.document_id, listed.project_key,
		       listed.block_document_id, listed.anchor_document_id, listed.approval_document_id, listed.approval_document_ids
		from listed
		left join lateral (
			` + row + `
			where a.id = listed.id and listed.place <= ` + bound + `
		) whole on true
		order by listed.place
	`
}
