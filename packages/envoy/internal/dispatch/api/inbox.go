package api

import (
	"context"
	"net/http"
	"slices"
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

type askThread struct {
	Replies   []shapedComment                  `json:"replies"`
	Edits     []askEditRead                    `json:"edits"`
	Answers   []displaymodel.AskAnswerWithTree `json:"answers"`
	Followers []model.AskFollower              `json:"followers"`
	askReach
}

type askReach struct {
	Claimant *string `json:"claimant"`
	Route    *string `json:"route"`
	model.IssueRouteReach
}

type inboxAsk struct {
	shapedAsk
	Issue            *inboxIssue                     `json:"issue,omitempty"`
	Document         *inboxDocument                  `json:"document,omitempty"`
	Priority         *int                            `json:"priority"`
	ResolvedPriority *int                            `json:"resolved_priority"`
	PriorityFrom     *string                         `json:"priority_from"`
	LastReply        *model.AskLastReply             `json:"last_reply"`
	ApprovalGate     []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	SnoozedUntil     *string                         `json:"snoozed_until"`
	Thread           askThread                       `json:"thread"`
}

func (s *server) inboxAssigneeFilter(ctx context.Context, raw string, caller model.Actor) (mode, login string, err error) {
	switch value := strings.TrimSpace(raw); value {
	case "":
		return "", "", nil
	case "unassigned":
		return "unassigned", "", nil
	case "me":
		return "login", model.CanonicalLogin(caller.ID), nil
	default:
		login, err := s.waitingOnLogin(ctx, value)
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
	trees := wantsDisplayTrees(r)
	reader := s.readDisplayTrees(r.Context(), trees)
<<<<<<< 05a4f6ee
	read, err := s.readInboxAsks(r.Context(), caller, project, assigneeMode, assigneeLogin, reader)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	reads, viewer, err := s.readInboxAsks(r.Context(), caller, project, assigneeMode, assigneeLogin, reader)
=======
	read, err := s.readInboxAsks(r.Context(), caller, project, assigneeMode, assigneeLogin, reader)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	asks, err := s.shapeInboxAsks(r.Context(), read.viewer, read.asks, s.askRouteReachReader(r.Context()), reader)
>>>>>>> origin/legion/i19-e812
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
<<<<<<< 05a4f6ee
	asks := shapeInboxAsks(withHeldViewer(r.Context(), read.viewer), read.asks, s.askRouteReachReader(r.Context()), reader)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	asks := shapeInboxAsks(withHeldViewer(r.Context(), viewer), reads, s.askRouteReachReader(r.Context()), reader)
=======
>>>>>>> origin/legion/i19-e812
	reader.resolve()
	if err := s.inboxAtTheCut(r.Context(), asks, trees, read.known); err != nil {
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
	accesslog.NoteInboxQuoted(r.Context(), 0)
	WriteJSON(w, http.StatusOK, asks)
}

type inboxAskRead struct {
	ask    inboxAsk
	thread askThreadParts
}

// inboxRead is one snapshot's answer: the asks, the viewer they were read for, and of a read at a
// cut the waiting people that viewer may know.
type inboxRead struct {
	asks   []inboxAskRead
	viewer model.Viewer
	known  knownPastWaits
}

func (s *server) shapeInboxAsks(ctx context.Context, viewer model.Viewer, reads []inboxAskRead, resolveRoute func(*askReach), reader *displayTreeReader) ([]inboxAsk, error) {
	asks := make([]inboxAsk, len(reads))
	threaded, threads := make([]model.Ask, len(reads)), make([]*askThread, len(reads))
	for index := range reads {
		asks[index] = reads[index].ask
		asks[index].Thread = shapeAskThread(reads[index].thread, reader)
		resolveRoute(&asks[index].Thread.askReach)
		threaded[index], threads[index] = reads[index].ask.Ask, &asks[index].Thread
	}
	if err := s.projectAskThreads(ctx, viewer, threaded, threads); err != nil {
		return nil, err
	}
	projection := withHeldViewer(ctx, viewer)
	for index := range asks {
		asks[index].shape(projection, reader)
	}
	return asks, nil
}

<<<<<<< 05a4f6ee
type inboxRead struct {
	asks   []inboxAskRead
	viewer model.Viewer
}

func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, project, assigneeMode, assigneeLogin string, reader *displayTreeReader) (inboxRead, error) {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, project, assigneeMode, assigneeLogin string, reader *displayTreeReader) ([]inboxAskRead, model.Viewer, error) {
=======
func (s *server) readInboxAsks(ctx context.Context, caller model.Actor, project, assigneeMode, assigneeLogin string, reader *displayTreeReader) (inboxRead, error) {
>>>>>>> origin/legion/i19-e812
	_, atCut := asof.CutFrom(ctx)
	args := []any{project, assigneeMode, assigneeLogin, nil}
	snoozeColumn, snoozeJoin := `null::timestamptz`, ``
	if !atCut {
		args = append(args, caller.ID)
		snoozeColumn, snoozeJoin = `sn.snoozed_until`, `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = $5`
	}
	args = append(args, refs.VisibilityArg(caller))
	scopeColumn := askReaderScopeColumn(len(args))
	listed := inboxsql.InboxListedAsks("$1", inboxViewer)
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return inboxRead{}, err
	}
	defer tx.Rollback(ctx)
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return inboxRead{}, err
	}
	args[3] = access.VisibilityArgument(viewer)
	rows, err := tx.Query(ctx, priorityStatement(ctx, `
		with recursive ask_visibility as materialized (select $4::jsonb as arg), subjects as (
			select distinct i.key
			from asks a
			join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where `+listed+`
		), `+refs.IssuePriorityReadTerms(ctx, "subjects", "priority_resolved")+`
		select `+inboxsql.AskReadColumns+`,
		       i.key, i.title, i.assignee, i.priority, `+refs.IssuePriorityColumns+`,
		       ar.project_key, ar.slug, ar.name, `+snoozeColumn+`, `+scopeColumn+`
		`+inboxsql.AskReadFrom+`
		`+refs.IssuePriorityJoin+snoozeJoin+`
		where `+listed+`
		  and ($2 = ''
		       or ($2 = 'unassigned' and `+inboxsql.AskedOfPersonExpression+` is null)
		       or ($2 = 'login' and `+inboxsql.AskedOfPersonExpression+` = $3))
		order by `+refs.IssuePriorityResolved+` asc nulls last, waiting_on desc,
		         coalesce(lr.created_at, a.created_at) desc, a.id desc
	`), args...)
	if err != nil {
		return inboxRead{}, err
	}
	defer rows.Close()
	asks := []inboxAsk{}
	for rows.Next() {
		var scope *string
		ask, err := scanInboxAsk(rows, &scope)
		if err != nil {
			return inboxRead{}, err
		}
		if atCut && assigneeMode != "" && ask.WaitingOnPerson == "" {
			continue
		}
		ask.Scope = model.ScopeNamed(scope)
		asks = append(asks, ask)
	}
	if err := rows.Err(); err != nil {
<<<<<<< 05a4f6ee
		return inboxRead{}, err
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		return nil, model.Viewer{}, err
=======
		return inboxRead{}, err
	}
	var known knownPastWaits
	if atCut {
		waits := make([]pastWait, len(asks))
		for index := range asks {
			waits[index] = pastWait{asks[index].ID, asks[index].WaitingOnPerson}
		}
		if known, err = readKnownPastWaits(ctx, tx, viewer, waits); err != nil {
			return inboxRead{}, err
		}
		// An ask listed with its person left out would confirm the person the filter names.
		if assigneeMode == "login" && assigneeLogin != viewer.Person {
			asks = slices.DeleteFunc(asks, func(ask inboxAsk) bool { return !known.has(ask.ID) })
		}
>>>>>>> origin/legion/i19-e812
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
	batch := &pgx.Batch{}
	applyAskDetails := queueAskReadDetails(ctx, batch, caller, askPointers)
	gates := queueApprovalGates(ctx, batch, issueKeys)
	if batch.Len() != 0 {
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return inboxRead{}, err
		}
	}
	if err := applyAskDetails(); err != nil {
		return inboxRead{}, err
	}
	parts, err := s.readAskThreadParts(ctx, tx, caller, askIDs)
	if err != nil {
		return inboxRead{}, err
	}
	for _, gate := range gates {
		registerApprovalGateTrees(reader, gate)
	}
	if err := tx.Commit(ctx); err != nil {
		return inboxRead{}, err
	}
	reads := make([]inboxAskRead, len(asks))
	for index := range asks {
		if issue := asks[index].Issue; issue != nil {
			asks[index].ApprovalGate = gates[issue.Key]
		}
		reads[index] = inboxAskRead{ask: asks[index], thread: parts[asks[index].ID]}
	}
<<<<<<< 05a4f6ee
	return inboxRead{asks: reads, viewer: viewer}, nil
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	return reads, viewer, nil
=======
	return inboxRead{asks: reads, viewer: viewer, known: known}, nil
>>>>>>> origin/legion/i19-e812
}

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
