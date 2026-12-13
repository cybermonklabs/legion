package api

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The Inbox's words, as its address and its bands spell them: the value a field holds for a row
// it says nothing about, the one an assignee holds for a row nobody holds, the one an assignee
// filter holds for every person, the band every snoozed ask folds into and the one band of a list
// grouped by nothing (NO_FILTER_VALUE, UNASSIGNED_FILTER_VALUE, EVERYONE_FILTER_VALUE,
// LATER_GROUP_KEY and ALL_GROUP_KEY in the dashboard's features/refs/routes.ts,
// features/inbox/sections.ts and features/inbox/grouping.ts).
const (
	inboxNoValue    = "none"
	inboxUnassigned = "unassigned"
	inboxEveryone   = "everyone"
	inboxLaterBand  = "later"
	inboxAllBand    = "all"
)

// inboxSorts and inboxGroupBys are the orders and bandings the Inbox's address names (INBOX_SORTS
// and INBOX_GROUP_BYS, features/refs/routes.ts), the first of each its default.
var (
	inboxSorts    = []string{"newest", "priority", "urgency", "type", "project", "assignee"}
	inboxGroupBys = []string{"priority", "urgency", "type", "project", "assignee", "waiting-on", "none"}
)

// inboxUrgencies are an ask's urgencies, lowest first (ASK_URGENCIES_ASCENDING,
// features/inbox/ask-urgency.ts), and inboxTurnBands the Waiting on bands, top to bottom
// (INBOX_SECTIONS, features/inbox/sections.ts).
var (
	inboxUrgencies = []string{"low", "med", "high", "blocking"}
	inboxTurnBands = []string{"human", "agent", inboxLaterBand}
)

// inboxFilterFields are the four fields the Inbox filters by, and inboxFilterValues the words
// each takes (INBOX_FILTER_FIELDS and INBOX_FILTER_VOCABULARY): project takes a project's key,
// which is whatever somebody created, so it has no list.
var (
	inboxFilterFields = [...]string{"priority", "urgency", "type", "project"}
	inboxFilterValues = map[string][]string{
		"priority": {"P0", "P1", "P2", "P3", inboxNoValue},
		"urgency":  slices.Concat(inboxUrgencies, []string{inboxNoValue}),
		"type":     inboxThreadTypes,
	}
)

// inboxNarrowing is the Inbox's address as GET /api/v1/landing's query names it
// (parseLandingInbox): what the page reads out of its own address (parseInboxSearch,
// features/refs/routes.ts), its search already split into words, beside the bands each login
// this browser keeps folds for folded under the grouping the address names. The zero value is the
// Inbox as it opens.
type inboxNarrowing struct {
	// item is the row the address names, "" for none.
	item string
	// assignees is who the list is for: nil for the default, the reader alone, and empty for
	// every person.
	assignees []string
	// agent is the session whose asks alone are listed, "" for no such narrowing.
	agent string
	// needsYou lists the asks whose turn is a person's and that the reader has not snoozed.
	needsYou bool
	// dismissed shows the reader's dismissed threads in place of their Inbox.
	dismissed bool
	// words are the search's words, lowercased; none keeps every row.
	words []string
	// sort and group are the address's order and banding, "" for the defaults.
	sort, group string
	// filters are the chosen values of each field of inboxFilterFields, by its place there.
	filters [len(inboxFilterFields)][]string
	// folds are the bands each login folded shut under group, by login; a login present with no
	// band folded none.
	folds map[string][]string
	// column says the Inbox page draws a reading column or a reading view for the row it opens,
	// so the landing picks page.inbox.opened and reads page.inbox.opened_reads.
	column bool
}

// asksOnly reports whether the narrowing lists asks alone and no threads: one session's asks, or
// the asks whose turn is a person's.
func (n inboxNarrowing) asksOnly() bool {
	return n.agent != "" || n.needsYou
}

// isDecisionBlock reports whether ask was written as a decision block of a document.
func isDecisionBlock(ask *model.Ask) bool {
	return ask.BlockID != nil && ask.BlockArtifact != nil
}

// inboxPickRow is one row of the Inbox's list as the pick reads it: one of the Inbox page's asks,
// or one of the reader's threads, with what the sort reads of it worked out once.
type inboxPickRow struct {
	ask    *inboxAsk
	thread *displaymodel.MyReplyRow
	// id is the row's identity, exactly what ?item= carries: an ask by its id, a thread by its
	// kind of row and its thread id.
	id string
	// at is when the row last had something written in it; known is false where that time does
	// not read as RFC 3339.
	at    time.Time
	known bool
	// value is what the sort's field says of the row, "" under the newest sort.
	value string
}

// inboxBand is one band of the list, its rows in the list's order.
type inboxBand struct {
	key  string
	rows []inboxPickRow
}

// inboxOpenRow answers the row the Inbox at narrowing opens in its reading column for viewer, the
// caller's login, at now, or the zero row, whose id is "", where it opens none. asks are the
// Inbox page's asks (loadInbox) and threads the caller's threads of the list narrowing shows
// (readMyReplies in the state that list reads); the row answered points into them.
//
// The page makes this pick for itself, from the same rows, by the rule of features/inbox/
// inbox-list.ts in the dashboard, whose inboxColumnPick its reading column reads, so this
// is that rule written again, field for field: the candidates, the narrowing, the sort and its tie
// on the row's id, the bands with Later last, the folds and the first page each band draws, and
// the row ?item= names. Both are held to one table (testdata/inbox-open-row.json). Strings tie as
// the browser's String.prototype.localeCompare orders them, in the root collation, which is the
// order of every locale for the keys and logins a list holds but for a few that sort letters of
// their own (aa in Danish, say). A time the page cannot read throws its sort, which draws no list,
// so where one may be compared this answers no row.
func inboxOpenRow(viewer string, now time.Time, asks []inboxAsk, threads []displaymodel.MyReplyRow, narrowing inboxNarrowing) inboxPickRow {
	nowMilli := now.UnixMilli()
	collator := collate.New(language.Und)
	// Who the list is for: the address's selection, and the reader alone where it names none.
	selection := narrowing.assignees
	if selection == nil {
		selection = []string{viewer}
	}
	rows := inboxCandidateRows(asks, threads, narrowing, nowMilli)
	rows = slices.DeleteFunc(rows, func(row inboxPickRow) bool {
		return !inboxListed(&row, &narrowing, selection, viewer)
	})
	var bands []inboxBand
	if narrowing.dismissed {
		// The Dismissed view keeps the server's own order, newest dismissal first, in one band.
		bands = []inboxBand{{key: inboxAllBand, rows: rows}}
	} else {
		sort := cmp.Or(narrowing.sort, inboxSorts[0])
		if !inboxSortRows(rows, sort, viewer, collator) {
			return inboxPickRow{}
		}
		bands = inboxGroupRows(rows, cmp.Or(narrowing.group, inboxGroupBys[0]), viewer, nowMilli, collator)
	}
	folds, stored := narrowing.folds[viewer]
	if !stored {
		folds = []string{inboxLaterBand}
	}
	folded := make(map[string]bool, len(folds))
	for _, key := range folds {
		folded[key] = true
	}
	opened := inboxColumnPick(bands, folded, narrowing.dismissed, narrowing.item)
	index := slices.IndexFunc(rows, func(row inboxPickRow) bool { return row.id == opened })
	if index < 0 {
		return inboxPickRow{}
	}
	return rows[index]
}

// inboxCandidateRows is every row the list could hold before its five fields narrow it: the asks
// narrowing's agent and section keep, then the threads. A list of asks alone - an agent's, or
// what waits on a person now - holds no thread, and the Dismissed view holds no ask, since an ask
// is never dismissed.
func inboxCandidateRows(asks []inboxAsk, threads []displaymodel.MyReplyRow, narrowing inboxNarrowing, nowMilli int64) []inboxPickRow {
	rows := make([]inboxPickRow, 0, len(asks)+len(threads))
	if !narrowing.dismissed {
		for index := range asks {
			ask := &asks[index]
			if narrowing.agent != "" && (ask.Author.Kind != "session" || ask.Author.ID != narrowing.agent) {
				continue
			}
			if narrowing.needsYou && (ask.WaitingOn != "human" || inboxSnoozed(ask, nowMilli)) {
				continue
			}
			row := inboxPickRow{ask: ask, id: ask.ID, at: ask.CreatedAt, known: true}
			if ask.LastReply != nil {
				at, err := time.Parse(time.RFC3339Nano, ask.LastReply.CreatedAt)
				row.at, row.known = at, err == nil
			}
			rows = append(rows, row)
		}
	}
	if narrowing.asksOnly() {
		return rows
	}
	for index := range threads {
		thread := &threads[index]
		row := inboxPickRow{thread: thread, at: thread.Reply.CreatedAt, known: true}
		kind := myReplyKindReply
		if thread.Kind == myReplyKindAgent {
			kind = myReplyKindAgent
		}
		row.id = kind + ":" + thread.ThreadID
		rows = append(rows, row)
	}
	return rows
}

// inboxSnoozed is whether the caller snoozed ask and its moment is still ahead of nowMilli. The
// page reads the moment to the millisecond (Date.parse), so it is compared to that.
func inboxSnoozed(ask *inboxAsk, nowMilli int64) bool {
	if ask.SnoozedUntil == nil {
		return false
	}
	until, err := time.Parse(time.RFC3339Nano, *ask.SnoozedUntil)
	return err == nil && until.UnixMilli() > nowMilli
}

// inboxListed is whether row survives the assignee selection, narrowing's words and its four
// field filters.
func inboxListed(row *inboxPickRow, narrowing *inboxNarrowing, selection []string, viewer string) bool {
	if !inboxHeldFor(row, selection, viewer) {
		return false
	}
	if len(narrowing.words) > 0 {
		text := inboxRowText(row)
		for _, word := range narrowing.words {
			if !strings.Contains(text, word) {
				return false
			}
		}
	}
	for index, field := range inboxFilterFields {
		chosen := narrowing.filters[index]
		if len(chosen) > 0 && !slices.Contains(chosen, inboxRowValue(row, field, viewer)) {
			return false
		}
	}
	return true
}

// inboxHeldFor is whether row survives the assignee selection, where an empty selection keeps
// every row. An ask is kept for the person it waits on, or for unassigned where it waits on
// nobody; a thread is the reader's own, kept where they are selected.
func inboxHeldFor(row *inboxPickRow, selection []string, viewer string) bool {
	if len(selection) == 0 {
		return true
	}
	if row.thread != nil {
		return slices.Contains(selection, viewer)
	}
	if row.ask.WaitingOnPerson == "" {
		return slices.Contains(selection, inboxUnassigned)
	}
	return slices.Contains(selection, row.ask.WaitingOnPerson)
}

// inboxRowText is the text a row's words are matched in, lowercased. An ask's is its issue key,
// the issue's title, the document's name where it stands on a document alone, its question and
// its author; a thread's is its issue's key and title or its document's name - for an Agent row
// the session it was sent to - its subject and whoever wrote in it last. An author is its id, and
// a session's stamped title and owner beside it.
func inboxRowText(row *inboxPickRow) string {
	var parts []string
	var author *model.Actor
	if row.thread != nil {
		thread := row.thread
		author = &thread.Reply.Author
		switch {
		case thread.Kind == myReplyKindAgent:
			if thread.Session != nil {
				parts = append(parts, thread.Session.ID, thread.Session.Name)
			}
		case thread.Issue != nil:
			parts = append(parts, thread.Issue.Key, thread.Issue.Title)
		case thread.Document != nil:
			parts = append(parts, thread.Document.Name)
		}
		parts = append(parts, thread.Subject)
	} else {
		ask := row.ask
		author = &ask.Author
		switch {
		case ask.Issue != nil:
			parts = append(parts, ask.Issue.Key, ask.Issue.Title)
		case ask.IssueKey != nil:
			parts = append(parts, *ask.IssueKey)
		case ask.Document != nil:
			parts = append(parts, ask.Document.Name)
		}
		parts = append(parts, ask.Question)
	}
	parts = append(parts, author.ID)
	if author.Kind == "session" {
		if author.Origin != nil {
			parts = append(parts, author.Origin.SessionTitle)
		}
		if author.Owner != nil {
			parts = append(parts, *author.Owner)
		}
	}
	parts = slices.DeleteFunc(parts, func(part string) bool { return part == "" })
	return strings.ToLower(strings.Join(parts, " "))
}

// inboxRowValue is what one field says of row, in the words the address and the bands use:
// P0 to P3, an urgency, a type, a project's key or a login - none where the field says
// nothing of the row, and unassigned for an ask nobody holds.
func inboxRowValue(row *inboxPickRow, field, viewer string) string {
	switch field {
	case "priority":
		own, resolved := (*int)(nil), (*int)(nil)
		if row.ask != nil {
			own, resolved = row.ask.Priority, row.ask.ResolvedPriority
		} else if row.thread.Kind != myReplyKindAgent {
			own, resolved = row.thread.Priority, row.thread.ResolvedPriority
		}
		// The issue's own priority where it sets one Dispatch writes, else the one it resolves
		// to from the issues above it.
		for _, level := range []*int{own, resolved} {
			if level != nil && *level >= 0 && *level <= 3 {
				return "P" + strconv.Itoa(*level)
			}
		}
		return inboxNoValue
	case "urgency":
		if row.ask == nil {
			return inboxNoValue
		}
		// An urgency this dashboard knows no word for reads as med.
		if !slices.Contains(inboxUrgencies, row.ask.Urgency) {
			return "med"
		}
		return row.ask.Urgency
	case "type":
		return inboxRowType(row)
	case "project":
		if row.thread != nil {
			if row.thread.Kind == myReplyKindAgent || row.thread.Project == nil {
				return inboxNoValue
			}
			return *row.thread.Project
		}
		ask := row.ask
		key := ask.IssueKey
		if ask.Issue != nil {
			key = &ask.Issue.Key
		}
		if key != nil {
			project, _, _ := strings.Cut(*key, "-")
			return project
		}
		if ask.Document != nil {
			return ask.Document.Project
		}
		return inboxNoValue
	default:
		if row.thread != nil {
			return viewer
		}
		if row.ask.WaitingOnPerson == "" {
			return inboxUnassigned
		}
		return row.ask.WaitingOnPerson
	}
}

// inboxRowType is the row's type (rowType, features/inbox/list-row.ts): a thread the type of the
// item it starts from (threadType), and an ask a decision where it was written as a document's
// typed block, an approval where it is a document review, and a question otherwise.
func inboxRowType(row *inboxPickRow) string {
	if row.thread != nil {
		switch row.thread.Kind {
		case myReplyKindAgent:
			return myReplyKindAgent
		case "ask":
			if row.thread.AskType == "" {
				return "question"
			}
			return row.thread.AskType
		case "message":
			return "message"
		}
		return "comment"
	}
	if isDecisionBlock(&row.ask.Ask) {
		return "decision"
	}
	if row.ask.Kind == "approval" {
		return "approval"
	}
	return "question"
}

// inboxValueRank is where value sits among its field's own: none and unassigned last, a priority
// by its number, an urgency most urgent first, a type in inboxThreadTypes' order
// (INBOX_THREAD_TYPES), and every other value - a project's key, a login - level, for its text
// to order.
func inboxValueRank(field, value string) int {
	if value == inboxNoValue || value == inboxUnassigned {
		return math.MaxInt
	}
	switch field {
	case "priority":
		level, _ := strconv.Atoi(strings.TrimPrefix(value, "P"))
		return level
	case "urgency":
		ascending := slices.Index(inboxUrgencies, value)
		if ascending < 0 {
			return -1
		}
		return len(inboxUrgencies) - 1 - ascending
	case "type":
		return slices.Index(inboxThreadTypes, value)
	}
	return 0
}

// inboxCompareValues orders two values of one field as their bands and rows are shown: by rank,
// then by their text.
func inboxCompareValues(field, left, right string, collator *collate.Collator) int {
	if ranked := cmp.Compare(inboxValueRank(field, left), inboxValueRank(field, right)); ranked != 0 {
		return ranked
	}
	if left == right {
		return 0
	}
	return collator.CompareString(left, right)
}

// inboxSortRows puts rows in the order sort names: newest is the last write in each row, and
// every other sort is that field, with rows that tie on it newest first. The row's id breaks a
// tie that reaches it. It answers false, sorting nothing, where two rows are to be ordered and a
// time of one of them cannot be read.
func inboxSortRows(rows []inboxPickRow, sort, viewer string, collator *collate.Collator) bool {
	if len(rows) > 1 && slices.ContainsFunc(rows, func(row inboxPickRow) bool { return !row.known }) {
		return false
	}
	if sort != inboxSorts[0] {
		for index := range rows {
			rows[index].value = inboxRowValue(&rows[index], sort, viewer)
		}
	}
	slices.SortStableFunc(rows, func(left, right inboxPickRow) int {
		if sort != inboxSorts[0] {
			if byField := inboxCompareValues(sort, left.value, right.value, collator); byField != 0 {
				return byField
			}
		}
		if byTime := right.at.Compare(left.at); byTime != 0 {
			return byTime
		}
		return collator.CompareString(left.id, right.id)
	})
	return true
}

// inboxGroupRows bands rows by by, each band in the order the rows were given, with every
// snoozed ask in Later at the end. The bands are ordered by their own field, the Waiting on bands
// top to bottom with a row the server names no turn for above them, and a band is made only
// where it holds a row.
func inboxGroupRows(rows []inboxPickRow, by, viewer string, nowMilli int64, collator *collate.Collator) []inboxBand {
	var later []inboxPickRow
	var bands []inboxBand
	index := map[string]int{}
	for _, row := range rows {
		if row.ask != nil && inboxSnoozed(row.ask, nowMilli) {
			later = append(later, row)
			continue
		}
		var key string
		switch {
		case by == "none":
			key = inboxAllBand
		case by == "waiting-on" && row.thread != nil:
			key = "human"
		case by == "waiting-on":
			key = row.ask.WaitingOn
			if !slices.Contains(inboxTurnBands[:2], key) {
				key = inboxNoValue
			}
		default:
			key = inboxRowValue(&row, by, viewer)
		}
		at, made := index[key]
		if !made {
			at = len(bands)
			index[key] = at
			bands = append(bands, inboxBand{key: key})
		}
		bands[at].rows = append(bands[at].rows, row)
	}
	switch by {
	case "none":
	case "waiting-on":
		slices.SortStableFunc(bands, func(left, right inboxBand) int {
			return cmp.Compare(slices.Index(inboxTurnBands, left.key), slices.Index(inboxTurnBands, right.key))
		})
	default:
		slices.SortStableFunc(bands, func(left, right inboxBand) int {
			return inboxCompareValues(by, left.key, right.key, collator)
		})
	}
	if len(later) > 0 {
		bands = append(bands, inboxBand{key: inboxLaterBand, rows: later})
	}
	return bands
}

// inboxColumnPick is the row the reading column opens on bands: the row item names where the
// bands hold it, else the first row the reader can see, else none. Where the reader cannot see
// the item, the page opens the band that holds it, for that view alone, and the column opens the
// item where they can see it then - on that band's first page - else the first row they can see
// then. The page's own pick is inboxColumnPick in the dashboard's features/inbox/inbox-list.ts.
func inboxColumnPick(bands []inboxBand, folded map[string]bool, dismissed bool, item string) string {
	first, seen := inboxInSight(bands, folded, "", dismissed, item)
	if seen {
		return item
	}
	holder := -1
	if item != "" {
		holder = slices.IndexFunc(bands, func(band inboxBand) bool {
			return slices.ContainsFunc(band.rows, func(row inboxPickRow) bool { return row.id == item })
		})
	}
	if holder < 0 {
		return first
	}
	first, seen = inboxInSight(bands, folded, bands[holder].key, dismissed, item)
	if seen {
		return item
	}
	return first
}

// inboxInSight answers the first row the reader can see in bands, and whether item is one they
// can see: the first page of every band they have not folded - every row of the Dismissed view,
// which pages at the server - with opened drawn open whatever folded says.
func inboxInSight(bands []inboxBand, folded map[string]bool, opened string, dismissed bool, item string) (first string, seen bool) {
	for _, band := range bands {
		if folded[band.key] && band.key != opened {
			continue
		}
		drawn := band.rows
		if !dismissed && len(drawn) > contracts.InboxGroupPage {
			drawn = drawn[:contracts.InboxGroupPage]
		}
		for _, row := range drawn {
			if first == "" {
				first = row.id
			}
			seen = seen || row.id == item
		}
	}
	return first, seen
}
