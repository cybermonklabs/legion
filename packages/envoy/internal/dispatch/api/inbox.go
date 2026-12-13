package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// inboxAssigneeFilter turns ?assignee= into the SQL mode and email the inbox query binds:
// "" (no filter), "unassigned", or "login" with the canonical email of a person who has signed
// in. `me` is the caller; a named person is canonicalised first so a shared `?assignee=Alice@…`
// link never 400s.
// kept for one release: inbox-old-reads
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
// resolved priority of null for want of a climb. The count reads share this filter so their
// totals describe the asks this list answers.
var inboxListedAsks = askOpenOf("a") + `
		  and (i.key is null or i.closed_at is null)
		  and ($1 = '' or coalesce(i.project_key, ar.project_key) = $1)`

// kept for one release: inbox-old-reads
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
	// The caller's login is bound only where the snooze join that reads it is added
	// (openAskRowFrom), and the join names it by the place it is appended at, so no other argument
	// moves it. At a cut the join is a row of no snooze under the same alias, so the snooze column
	// of openAskRowColumns reads null and the read names no user_ask_snooze.
	_, atCut := asof.CutFrom(r.Context())
	args := []any{project, assigneeMode, assigneeLogin}
	from := askReadFrom + `
		left join (select null::timestamptz as snoozed_until) sn on true`
	if !atCut {
		args = append(args, model.CanonicalLogin(caller.ID))
		from = openAskRowFrom("$" + strconv.Itoa(len(args)))
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), `
		with recursive subjects as (
			select distinct i.key
			from asks a
			join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where `+inboxListedAsks+`
		), `+refs.IssuePriorityTerms+`
		select `+openAskRowColumns+`
		`+from+`
		`+refs.IssuePriorityJoin+`
		where `+inboxListedAsks+`
		  and ($2 = ''
		       or ($2 = 'unassigned' and `+askedOfPersonExpression+` is null)
		       or ($2 = 'login' and `+askedOfPersonExpression+` = $3))
		order by `+refs.IssuePriorityResolved+` asc nulls last, waiting_on desc,
		         coalesce(lr.created_at, a.created_at) desc, a.id desc
	`, args...)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	asks := []openAskRow{}
	for rows.Next() {
		row, err := scanOpenAskRow(rows)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if atCut && assigneeMode != "" && row.WaitingOnPerson == "" {
			continue
		}
		asks = append(asks, row)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	listed := make([]*openAskRow, len(asks))
	for index := range asks {
		listed[index] = &asks[index]
	}
	trees := wantsDisplayTrees(r)
	reader := s.readDisplayTrees(r.Context(), trees)
	if err := s.finishOpenAskRows(r.Context(), caller, listed, reader); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// finishOpenAskRows has filled each row's approval gate; the line counts the rows it gated.
	gated := 0
	for index := range asks {
		if len(asks[index].ApprovalGate) > 0 {
			gated++
		}
	}
	reader.resolve()
	if err := s.inboxAtTheCut(r.Context(), asks, trees); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	accesslog.NoteInboxGated(r.Context(), gated)
	// The route answers open asks alone, and no ask is a comment, so none quotes document text.
	accesslog.NoteInboxQuoted(r.Context(), 0)
	WriteJSON(w, http.StatusOK, asks)
}
