package lists

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueListV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	IssueFiltersV2 `dispatch:"private"`
	Project        []string `query:"project"`
	Ref            *string  `query:"ref"`
}

type projectIssuesV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	IssueFiltersV2 `dispatch:"private"`
}

func (s *Server) listIssuesV2(w http.ResponseWriter, r *http.Request) {
	core.DeclareReadBoundAtCut(w, r, issueListingAtCutReadBound)
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[issueListV2Query](r)
	if RefuseIssueListAtCut(w, r, query.IssueFiltersV2) || issueListContinuationRefused(w, r, query.IssueFiltersV2) {
		return
	}
	projects := make([]string, 0, len(query.Project))
	for _, project := range query.Project {
		projects = append(projects, strings.TrimSpace(project))
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.AnswerIssueListV2(w, r, viewer, projects, query.Ref, query.IssueFiltersV2, core.RequestKeyLogin(caller, human))
}

func (s *Server) listProjectIssuesV2(w http.ResponseWriter, r *http.Request) {
	core.DeclareReadBoundAtCut(w, r, issueListingAtCutReadBound)
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if !viewer.All && !slices.Contains(viewer.Sees, key) {
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
		return
	}
	filters := core.V2Query[projectIssuesV2Query](r).IssueFiltersV2
	if RefuseIssueListAtCut(w, r, filters) || issueListContinuationRefused(w, r, filters) {
		return
	}
	s.AnswerIssueListV2(w, r, viewer, []string{key}, nil, filters, core.RequestKeyLogin(caller, human))
}

func IssueListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return core.ListRefusals(slices.Concat(core.EnvoyListenerRefusals(
		apiissues.PriorityInvalidRefusal, core.LabelsInvalidRefusal, core.ActingSessionMismatchRefusal,
		apicode.Refusal{Condition: apicode.AdvancesFilterInvalid, Code: apicode.InvalidAdvances},
		apicode.Refusal{Condition: apicode.ClosedWindowInverted, Code: apicode.InvalidClosedWindow},
		apicode.Refusal{Condition: apicode.IssueListTextTooLong, Code: apicode.InvalidQuery},
		core.ValueInvalidRefusal, core.ValuePastBoundRefusal,
		apicode.Refusal{Condition: apicode.CheckInBesideChangedAfter, Code: apicode.InvalidQuery},
	), continuationRefusals, more)...)
}

var continuationRefusals = []apicode.Refusal{
	{Condition: apicode.OffsetBesideContinuation, Code: apicode.PageTokenOffset},
	{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
	{Condition: apicode.ContinuationExpired, Code: apicode.PageTokenExpired},
	{Condition: apicode.ContinuationOfAnotherCaller, Code: apicode.PageTokenCaller},
	{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
}

var IssuePinnedAuthority = routing.AuthorityRule{
	Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "pinned"}, Value: "true", Scopes: routing.Scopes{model.ScopePerson},
}

var IssueUnreadAuthority = routing.AuthorityRule{
	Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "unread"}, Value: "true", Scopes: routing.Scopes{model.ScopePerson},
}

var IssueListText = fmt.Sprintf("Only issues of projects the reader may see are listed or counted, and no row names or "+
	"counts an issue the reader may not see. ancestor=<key> keeps every issue below the named issue on its parent "+
	"chain that the reader reaches through issues it may see, up to %d links across projects, excluding the named "+
	"issue itself: the walk stops at the first issue the reader may not see and keeps neither it nor anything below "+
	"it there (a leaf, an unknown key or a key of an issue the reader may not see answers an empty page). key=<key>, repeatable, "+
	"keeps those issues alone, at most %d occurrences counted before deduplication (more is 400 INVALID_QUERY "+
	"naming %d); an unknown or unreadable key adds no item, and no key matching answers an empty page. "+
	"changed_after=<event id>, an integer of 0 or more, keeps the issues whose last_event_id is above it and not "+
	"above the commit-safe horizon, in the order of last_event_id, then key, in place of the lifecycle order; each "+
	"such read examines at most %d issues after the cursor in that order, each of a project the reader may see (a "+
	"project= the reader may not see is left out, and one naming only such projects answers no item, complete at the "+
	"horizon), whatever filters it combines, and answers "+
	"beside items changed_through, the caller's next cursor (the last item's last_event_id where the page filled, "+
	"else the largest last_event_id it examined, or the horizon where it examined every issue up to the horizon), "+
	"and changed_complete, true where it examined every issue up to the horizon; total is null, changed_after=0 "+
	"reads every issue that has an event, an offset other than 0 beside it is 400 INVALID_QUERY, and the largest "+
	"last_event_id of a page changed_after did not order is no cursor. "+
	"status=, repeatable, keeps the issues standing in any of those statuses (a "+
	"blank value names none, and a value is matched as written, so a status the lifecycle does not hold matches no "+
	"issue); parent=<key> an issue's children, where the reader may see that issue (a key of an issue it may not see "+
	"answers what a key of no issue answers); label=, repeatable, the issues carrying every label named; priority=, "+
	"repeatable, 0 to 3 or none, a value matching the priority each issue resolves to, its resolved_priority, so a "+
	"child with no priority of its own under a P0 issue is listed under 0, and none listing the issues that resolve "+
	"none; advances=, repeatable, a priority id, none for the work that advances no "+
	"live priority or any for the work that advances one, own or inherited, several a union; own=true keeps, of the "+
	"issues the advances values answer, those whose own row names a priority a value matches and no issue above them "+
	"carries it, so a child that only inherits a priority or restates one an issue above it carries is left out and "+
	"none keeps nothing, and without an advances value it filters nothing (advances=any&own=true over backlog and "+
	"icebox is the second fault of GET /api/v2/priorities); open=true the open "+
	"issues; updated_from and updated_to window updated_at, and closed_from and closed_to closed_at, RFC3339, each "+
	"from inclusive and to exclusive, so an open issue matches no closed window (a closed_to at or before closed_from "+
	"is 400 INVALID_CLOSED_WINDOW, an updated_to at or before updated_from 400 INVALID_QUERY); route_status=live, "+
	"holder_unresponsive, no_holder or unknown keeps the open issues whose route stands so (503 ENVOY_UNAVAILABLE or "+
	"ENVOY_REFILLING where the listener cannot judge a route); pinned=true the issues the caller pinned, which needs "+
	"the person scope; q is a case-insensitive literal substring of the issue key or title (up to 200 characters); "+
	"roots=true keeps the rows that read as roots to their reader: no parent, or one the reader may not see; "+
	"open_asks=true keeps open issues with an open ask; unread=true compares "+
	"the issue's last sequence with the caller's read mark and needs the person scope; claim=takeable keeps "+
	"issues whose claims are empty or can be taken from their current session, with the same listener refusals; "+
	"claim=unclaimed keeps only issues with no claim and needs no listener; "+
	"planned_or_rated=true keeps the issues that have a plan or at least one rating, as GET /api/v2/projects/{key}/plans "+
	"does for done issues, and here an open issue too, where status= and closed_from= do not leave it out. A rating "+
	"counts where include=plan_facts shows it to the reader, so not one of a run that was recorded by an agent of a "+
	"project the reader may not see. planned_or_rated=false keeps every issue, and planned_or_rated=true beside "+
	"changed_after is 400 INVALID_QUERY, as include=plan_facts is. "+
	"moved=true adds moved_at and moved_by to each issue standing in backlog or icebox, when it was "+
	"moved there and by whom. sort=status (the default) lists issues in lifecycle order of their status, then by rank, "+
	"creation time and key; sort=rank lists them in the one board order across every project: rank in byte order, "+
	"then creation time, then key in byte order; sort=created lists them by creation time, then key in byte order; "+
	"sort=closed_at lists them by closed_at, the oldest close first, then key in byte order. A - before the name reverses "+
	"every term of its order, but an open issue, which has no close, comes after every closed one in sort=closed_at and "+
	"sort=-closed_at alike. sort=delivery_rank lists them by delivery rank, the highest first. "+apiissues.DeliveryRankRule+" "+
	"At one rank, an issue that is started and that no unfinished blocker holds comes before the others. An issue that the "+
	"filters leave out lends its rank all the same, and one that the reader may not see lends none and is in no part of the "+
	"answer. Each row then has delivery_rank: sort_key, the row's place in the order as one text; inherits, whether its rank "+
	"is another issue's own rank, and rank_source, that issue; rank_chain, the blocked_by links from rank_source to the row, "+
	"[] for a rank of its own; rank_inputs, every unfinished issue whose rank it can take; done_boundary, the done issues "+
	"that the row or one of rank_inputs blocks, through which no rank comes until they reopen; and stack_lending, one entry "+
	"for each open lower-layer pull request of the row to which the last complete merge-window pass of its repository lent "+
	"a rank, which does not change the order. Each page reads its ranks from one snapshot, whose time is read_at. A row's "+
	"sort_key does not depend on which other issues the list matches: to order more keys than one list takes, read them in "+
	"several lists, and merge the rows by sort_key in byte order. Such a list matches at most %d issues, on which at most %d "+
	"issues wait: more is 400 CAP_EXCEEDED, and limit=0 counts a longer list all the same. continuation=true and "+
	"changed_after beside it are 400 INVALID_QUERY. created is fixed: an issue that matches the filters, and that "+
	"the reader may see, from the first page to the last comes exactly once. The other orders are moving: an issue whose "+
	"status, close, place in the board order or delivery rank changes during the read can come twice or not at all. "+
	"Each is one row: its own fields (%s), last_event_id (the id of the issue's newest event, null with none), "+
	"its route's reach (route_status, route_holder, "+
	"route_status_reason), closed_at, null while it is open, open_asks, how many open asks it has, and progress "+
	"{tasks, children}, tasks and children each null when it has none. To its reader a row's parent is null where "+
	"the reader may not see it, so the row reads as a root; its route reads no_holder where the reader may not see "+
	"the session that it reaches or the project of its role, which route_status= reads alike; of such a session that holds its claim, last_seen "+
	"is null, holder_state is gone and takeable_at is now if the claim can be taken now, and else holder_state is "+
	"unknown; blocked_by and needs list only the blockers the reader may "+
	"see; progress counts only the children it may see; resolved_priority is the priority the row resolves to "+
	"whatever project the issue it comes from, or any issue between, is in, which priority= reads alike, and "+
	"priority_from is null where the reader may not see the project of the issue it names; and advances lists no "+
	"entry inherited from, or through, an issue the reader may not see, which advances= and own= read alike (none "+
	"answers a row whose every entry is dropped so, and own=true counts a priority as carried from above only where "+
	"the reader may see the issue that states it and each issue between), while what a row takes from the issues "+
	"the reader may see below the first one it may not stays. To a limited member advances is empty and "+
	"advances_revision 0 on every row, so advances=none keeps every issue and any other advances value none. "+
	"include=steps adds steps and step_count to "+
	"each row: steps holds the issue's runs as GET /api/v2/issues/{key}/steps?limit=%d answers them, the first "+
	"%d in that route's order, [] for an issue no step ran on, and step_count counts every run of the issue, as "+
	"that route's total does. Where step_count is more than steps holds, read the rest from that route a page "+
	"of %d at a time: offset=%d&limit=%d, then offset=%d&limit=%d, and so on until step_count runs are read (a "+
	"page read without limit holds %d). The runs of the page's issues are read together. include=steps beside "+
	"changed_after is 400 INVALID_QUERY: a step write appends no event of its issue, so it does not move the "+
	"issue's last_event_id, and a changed_after poll would miss an issue whose steps alone changed; "+
	"GET /api/v2/issues/{key}/steps reads an issue's steps. "+
	"include=plan_facts adds plan_facts to each row, the facts of the issue's plans and runs: plans, ratings, "+
	"started_at, ended_at, attempts, failures, experiment, variant, set_model_steps and fixes, each as "+
	"GET /api/v2/projects/{key}/plans answers it of a done issue. The first of plans is the newest. An issue that is "+
	"not done has what its runs hold so far, and one that Legion never ran has no plan, no rating, null times and "+
	"counts of 0. No count holds a run that was recorded by an agent of a project the reader may not see. The facts "+
	"of the page's issues are read together. With Dispatch-Trees: 1, text_tree and role_prompt_tree stand beside a "+
	"plan task's text and role_prompt. include=plan_facts beside changed_after is 400 INVALID_QUERY, as "+
	"include=steps is: a plan write and a step write append no event of their issue. "+
	"check_in=<session id> keeps the issues whose check-in that is not removed names that session, paused "+
	"check-ins and those of closed issues too, with the other filters; a value that is no session id Envoy "+
	"routes is 400 INVALID_INPUT, and check_in beside changed_after is 400 INVALID_QUERY: when an issue's check-in goes to "+
	"another session, the issue leaves the filter and such a list never says so, and a reminder moves "+
	"next_due_at without an event of the issue. The filter is read before the page, so a row can have check_in "+
	"null, or one that names another session, by the time the page is read: skip such a row. include=check_in "+
	"adds to each row "+apiissues.CheckInMemberText+"; the check-ins of a page are read together, in the page's snapshot. "+
	"Beside changed_after, include=check_in lists an issue again only for an event of the issue, and a reminder "+
	"appends none, so next_due_at and mark can be old there. "+
	"include=billing_owner_email adds the assignee's email or the project default for an unassigned issue. "+
	"The billing owner is null for private issues or when there is no assignee or default.",
	refs.IssueDepthCap, contracts.MaxIssuePageLimit, contracts.MaxIssuePageLimit, changedAfterExamined,
	deliveryrank.MaxCandidates, deliveryrank.MaxClosure,
	issuekit.IssuePriorityFields, routing.MaxListLimit, routing.MaxListLimit, routing.MaxListLimit, routing.MaxListLimit, routing.MaxListLimit, 2*routing.MaxListLimit,
	routing.MaxListLimit, routing.DefaultListLimit)

const IssueListTotalText = " total counting every readable issue the filters match (null under changed_after); limit=0 counts them " +
	"and lists none, and is refused with changed_after and on a continued list."

const IssueListContinuationText = " next is the address of the next page, to be sent as it stands, and null on the last page. " +
	"Its page_token holds the place of the page's last issue, and the page after it starts behind that place: " +
	"it takes another limit, and no offset (400 PAGE_TOKEN_OFFSET), and with other filters, another sort or another " +
	"include it is 400 PAGE_TOKEN_FILTERS. The server keeps nothing for it, and it does not expire. " +
	"A continued list is read otherwise, and next then names the address that its Link header names. " +
	"continuation=true on a first page keeps the keys of the whole filtered list in its order for 15 minutes and " +
	`answers Link: <...>; rel="next" where rows stay after the page; a first page without it, or one that holds ` +
	`the whole list, keeps nothing and sends no rel="next". Each later page sent with the link's page_token reads ` +
	"the next part of that kept list, each issue, with the members include= names, as it stands now, and answers " +
	`Link: <...>; rel="next" while rows stay after it; a later page may send another limit. ` +
	`Follow the rel="next" link as it is and read no part of page_token. ` +
	"An offset beside continuation=true or page_token, whatever its value, is 400 PAGE_TOKEN_OFFSET; a page_token " +
	"that does not decode, names no continuation, names another route or project path, or names a place outside " +
	"its list is 400 PAGE_TOKEN_INVALID; a token another filter set, moved or include made is 400 PAGE_TOKEN_FILTERS; " +
	"a token another caller made is 400 PAGE_TOKEN_CALLER; and a token whose list expired 15 minutes after its " +
	"first page, was first read with access to a project the caller may not read now, or holds an issue the caller " +
	"may no longer read is 410 PAGE_TOKEN_EXPIRED, after which the reader starts again from the first page. " +
	"While a changed_after read has changed_complete false, its answer carries " +
	`Link: <...>; rel="next" with changed_after set to changed_through; continuation=true or page_token beside ` +
	"changed_after is 400 INVALID_QUERY. A continued list keeps the order its first page's sort names; a later " +
	"page that sends another sort is 400 PAGE_TOKEN_FILTERS."

var (
	V2IssueList  = routing.ListBounds{Default: contracts.DefaultIssuePageLimit, Max: contracts.MaxIssuePageLimit, Counts: true}
	V2IssueTimes = []string{"updated_at", "closed_at"}
)

type issueContinuationV2 struct {
	Continuation bool    `query:"continuation"`
	PageToken    *string `query:"page_token"`
}

type IssueFiltersV2 struct {
	core.PageQuery `dispatch:"private"`
	issueContinuationV2
	issuelist.BoardFilters
	Sort         routing.QuerySort `query:"sort" enum:"status,rank,created,closed_at,delivery_rank" default:"status"`
	Status       []string          `query:"status"`
	Parent       string            `query:"parent"`
	Label        []string          `query:"label"`
	Priority     []string          `query:"priority"`
	Advances     []string          `query:"advances"`
	Own          bool              `query:"own"`
	RouteStatus  string            `query:"route_status" enum:"live,holder_unresponsive,no_holder,unknown"`
	Open         bool              `query:"open"`
	Moved        bool              `query:"moved"`
	Pinned       bool              `query:"pinned"`
	UpdatedFrom  *time.Time        `query:"updated_from"`
	UpdatedTo    *time.Time        `query:"updated_to"`
	ClosedFrom   *time.Time        `query:"closed_from"`
	ClosedTo     *time.Time        `query:"closed_to"`
	Ancestor     *string           `query:"ancestor"`
	Key          []string          `query:"key"`
	ChangedAfter *int64            `query:"changed_after" min:"0"`
	CheckIn      *string           `query:"check_in"`
	Include      []string          `query:"include,comma" enum:"billing_owner_email,steps,plan_facts,check_in" renders:"steps"`

	PlannedOrRated bool `query:"planned_or_rated"`
}

func (s *Server) issueListLoginV2(w http.ResponseWriter, r *http.Request, filters IssueFiltersV2) (login string, ok bool) {
	if !filters.Pinned && !filters.Unread {
		return "", true
	}
	actor, ok := s.ActingPersonWithCredential(w, r)
	return actor.ID, ok
}

func (s *Server) AnswerIssueListV2(w http.ResponseWriter, r *http.Request, viewer model.Viewer, projects []string, ref *string, filters IssueFiltersV2, owner string) {
	var window keyset.Page
	if page := core.V2Page(r); page != nil {
		window = *page
	} else if filters.PageToken != nil {
		if _, ok := s.issueListLoginV2(w, r, filters); !ok {
			return
		}
		if advances, noAdvances, anyAdvances, err := ParseAdvancesFilter(filters.Advances); err == nil {
			accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
		}
		s.answerLaterIssueListV2(w, r, filters, owner)
		return
	}
	byDeliveryRank := filters.Sort.Field == sortDeliveryRank
	include := apiissues.IssueListIncludesOf(filters.Include)
	include.DeliveryRank = byDeliveryRank && filters.Limit > 0
	var refKeys []string
	cut, atCut := asof.CutFrom(r.Context())
	if ref != nil && !include.InSnapshot() && (filters.Continuation || filters.ChangedAfter != nil || filters.RouteStatus != "" || atCut) {
		named, err := apiissues.Of(s.Server).IssueRefKeys(r.Context(), *ref)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		refKeys, ref = named, nil
	} else if ref != nil {
		if err := validateIssueRef(*ref); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	q, fits := filters.Text()
	if !fits {
		core.WriteError(w, r, apicode.InvalidQuery, "q must be at most 200 characters")
		return
	}
	login, ok := s.issueListLoginV2(w, r, filters)
	if !ok {
		return
	}
	if err := checkV2KeyBound(filters.Key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if filters.ChangedAfter != nil && filters.Offset != 0 {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after reads a cursor page, which takes no offset: read the next page from the page's changed_through")
		return
	}
	order := v2OrderStatus
	if !byDeliveryRank {
		order = v2OrderOf(filters.Sort)
	}
	if filters.ChangedAfter != nil && (byDeliveryRank || order != v2OrderStatus) {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after reads its page in the order of last_event_id, which takes no other sort")
		return
	}
	if filters.ChangedAfter != nil && include.Steps {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after tracks issue events; step writes do not move it, so include=steps cannot be polled with changed_after; read GET /api/v2/issues/{key}/steps")
		return
	}
	if filters.ChangedAfter != nil && include.PlanFacts {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after tracks issue events; plan writes and step writes do not move it, so include=plan_facts cannot be polled with changed_after; name the issues with key= and no changed_after to read their plan facts again")
		return
	}
	if filters.ChangedAfter != nil && filters.PlannedOrRated {
		core.WriteError(w, r, apicode.InvalidQuery, "changed_after tracks issue events; plan writes and step writes do not move it, so planned_or_rated=true cannot be polled with changed_after; read the list with planned_or_rated=true and no changed_after again")
		return
	}
	if err := checkInFilterRefusal(filters); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	apiform.WarnLoneCR(r.Context(), "label", filters.Label...)
	picks, err := core.LabelFilter(filters.Label)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	labels, labelsFrom, labelsTo := picks.Keys, picks.From, picks.To
	if filters.UpdatedFrom != nil && filters.UpdatedTo != nil && !filters.UpdatedFrom.Before(*filters.UpdatedTo) {
		core.WriteError(w, r, apicode.InvalidQuery, "updated_from must be before updated_to")
		return
	}
	if filters.ClosedFrom != nil && filters.ClosedTo != nil && !filters.ClosedFrom.Before(*filters.ClosedTo) {
		core.WriteError(w, r, apicode.InvalidClosedWindow, "closed_from must be before closed_to")
		return
	}
	priorities, unsetPriority, err := ParsePriorityFilter(filters.Priority)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	advances, noAdvances, anyAdvances, err := ParseAdvancesFilter(filters.Advances)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
	if !viewer.Open {
		advances, noAdvances, anyAdvances = AdvancesFilterWithoutPriorities(advances, noAdvances, anyAdvances, filters.Own), false, false
	}
	routeStatus := filters.RouteStatus
	takeable := filters.Claim == "takeable"
	unclaimed := filters.Claim == "unclaimed"
	var claimRoster *core.RouteRoster
	var blockingClaimHolders []string
	if takeable {
		roster, ok := s.boardClaimRoster(w, r, routeStatus != "")
		if !ok {
			return
		}
		claimRoster = &roster
		blockingClaimHolders = roster.BlockingClaimHolders(time.Now())
	}
	var unreadLogin *string
	if filters.Unread {
		unreadLogin = &login
	}
	board := q != "" || filters.OpenAsks || filters.Unread || filters.Roots || takeable || unclaimed
	open := filters.Open || routeStatus != ""
	statuses := ParseStatusFilter(filters.Status)
	parent := strings.TrimSpace(filters.Parent)
	viewerArg := access.VisibilityArgument(viewer)

	filterSet := v2IssueFilterSet{Planned: filters.PlannedOrRated}
	anchor := ""
	if filters.Ancestor != nil {
		filterSet.Ancestor = true
		anchor = strings.TrimSpace(*filters.Ancestor)
	}
	var keySet []string
	switch {
	case filters.Key != nil && refKeys != nil:
		filterSet.Key = true
		keySet = intersectKeySlices(dedupeTrimmedKeys(filters.Key), refKeys)
	case filters.Key != nil:
		filterSet.Key = true
		keySet = append([]string{}, dedupeTrimmedKeys(filters.Key)...)
	case refKeys != nil:
		filterSet.Key = true
		keySet = refKeys
	case ref != nil:
		filterSet.Key = true
	}
	if filters.CheckIn != nil {
		checkIns, err := apiissues.CheckInSessionKeys(r.Context(), s.Deps.Store.Pool, *filters.CheckIn)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		filterSet.Key = true
		if keySet != nil {
			checkIns = append([]string{}, intersectKeySlices(keySet, checkIns)...)
		}
		keySet = checkIns
	}
	filterSet.ChangedAfter = filters.ChangedAfter != nil
	if !include.InSnapshot() && ref == nil && filterSet.Key && len(keySet) == 0 && !filterSet.ChangedAfter {
		routing.WriteJSON(w, http.StatusOK, newIssueListPageV2(nil, 0, filters.PageQuery, nil))
		return
	}
	shared := func() []any {
		return []any{
			projects, statuses, parent,
			store.MicrosecondCeiling(filters.UpdatedFrom), labels, open,
			priorities, unsetPriority,
			store.MicrosecondCeiling(filters.ClosedFrom), store.MicrosecondCeiling(filters.ClosedTo),
			advances, noAdvances, anyAdvances,
			filters.Moved, filters.Own, labelsFrom, labelsTo,
			store.MicrosecondCeiling(filters.UpdatedTo),
			viewerArg,
		}
	}
	if atCut {
		s.answerIssueListV2AtCut(w, r, cut, order, shared(), keySet, filters.PageQuery, window)
		return
	}
	noProjectSeen := false
	if filterSet.ChangedAfter && len(projects) > 0 && !viewer.All {
		projects = slices.DeleteFunc(projects, func(project string) bool { return !slices.Contains(viewer.Sees, project) })
		noProjectSeen = len(projects) == 0
	}
	if filters.Continuation || include.DeliveryRank {
		if noAdvances && anyAdvances && !filters.Own {
			advances, noAdvances, anyAdvances = []string{}, false, false
		}
		if unsetPriority && namesEveryPriorityLevel(priorities) {
			priorities, unsetPriority = []int16{}, false
		}
	}
	common := append(shared(), q, filters.OpenAsks, unreadLogin, filters.Roots, blockingClaimHolders, unclaimed)
	namesAdvances := len(advances) > 0 || noAdvances || anyAdvances
	namesPriority := len(priorities) > 0 || unsetPriority
	boardIndex := board && !filters.OpenAsks && !order.ofColumns()
	index := (!board || boardIndex) && !filters.Pinned && !open && parent == "" && len(labels) == 0 && !namesPriority && !namesAdvances &&
		filters.UpdatedFrom == nil && filters.UpdatedTo == nil && filters.ClosedFrom == nil && filters.ClosedTo == nil
	plainPage := !filters.Pinned && routeStatus == ""
	read := v2IssueListRead{
		filters: filterSet, order: order, common: common,
		anchor: anchor, keys: keySet, ref: ref, projects: projects, statuses: statuses, viewer: viewerArg,
		moved: filters.Moved, pinned: filters.Pinned, login: login,
		routeStatus: routeStatus, page: filters.PageQuery, noProjectSeen: noProjectSeen,
		known: claimRoster, include: include, window: window,
	}
	switch {
	case filterSet.ChangedAfter:
		s.answerChangedAfterIssueListV2(w, r, read, *filters.ChangedAfter)
		return
	case filters.Continuation, include.DeliveryRank:
		read.continued = read.textKey()
		read.continued.routes, read.continued.continued = routeStatus != "" || include.DeliveryRank, true
		if filterSet.hasFilter() {
			read.continued.terms = v2IssueFilterTerms{Priority: namesPriority || filterSet.Planned, Advances: namesAdvances || filterSet.Planned}
		} else {
			read.continued.filters.ProjectScan = len(projects) == 1
			read.continued.index = index && !board && !include.DeliveryRank
			read.continued.stored = namesPriority || namesAdvances
			read.continued.drops = namesPriority && apiissues.Of(s.Server).PrioritySideDrops(r.Context(), priorities, unsetPriority)
		}
		if include.DeliveryRank {
			s.answerDeliveryRankIssueListV2(w, r, read)
			return
		}
		s.answerContinuedIssueListV2(w, r, read, newIssueContinuationRow(r, owner, viewer.Sees))
		return
	case filterSet.hasFilter():
		s.answerFilteredIssueListV2(w, r, read)
		return
	}
	stored := plainPage && (namesAdvances || namesPriority)
	drops := stored && namesPriority && apiissues.Of(s.Server).PrioritySideDrops(r.Context(), priorities, unsetPriority)
	walkCounted := index && (q != "" || filters.Roots)
	counted := plainPage && parent == "" && (walkCounted || !index && q == "") && (stored || !namesPriority && !namesAdvances) && order == v2OrderStatus
	plain := v2PlainRead{
		texts: v2IssueListTextKey{
			filters: v2IssueFilterSet{ProjectScan: len(projects) == 1}, order: order, pinned: filters.Pinned, index: index, board: index && board,
			stored: stored, drops: drops, counted: counted, everyProject: order.ofColumns() && !filters.Pinned && len(projects) == 0,
		},
		common: common, projects: projects, statuses: statuses, viewer: viewerArg,
		login: login, moved: filters.Moved, routeStatus: routeStatus, page: filters.PageQuery, window: read.window,
		listed: claimRoster, include: include,
	}
	if plain.texts.board {
		plain.board = []any{filters.Roots, blockingClaimHolders, unclaimed, unreadLogin, q}
	}
	if !filters.Pinned && routeStatus != "" {
		var roster core.RouteRoster
		var rosterErr error
		if claimRoster != nil {
			roster = *claimRoster
		} else {
			roster, rosterErr = s.ReadListingRoster(r.Context(), routeStatus)
		}
		plain.fetched, plain.fetchErr = &roster, rosterErr
		if ListingRosterJudges(roster, rosterErr, routeStatus) {
			argument, err := RouteStatusArgumentOf(roster, routeStatus)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			plain.texts.routed, plain.listed, plain.roster = true, &roster, argument
			if order.ofColumns() {
				plain.routeStatus = ""
			}
		}
	}
	s.answerPlainIssueListV2(w, r, plain)
}
