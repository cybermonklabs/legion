// landing_request.go reads a landing's query (parseLandingRequest): the page, the parameters that
// page needs, the issue page's tab and the Inbox's address, and refuses LANDING_INPUT what the
// route cannot answer.
package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// landingRequest is one landing as its query asks for it: the page, the parameters that page
// needs, the issue page's tab where the caller named one, and the Inbox's address where the
// page is the Inbox. parseLandingRequest refuses anything else, so the reads below run only for
// a request that names a page this server can answer.
type landingRequest struct {
	page    string
	key     string
	project string
	slug    string
	// tab is the issue page's tab whose own reads the landing carries (landingTabList); "" for
	// none.
	tab string
	// inbox is the Inbox's address, read with page=inbox alone; the Inbox as it opens for every
	// other page.
	inbox inboxNarrowing
}

// landingPageList names the accepted page kinds in a LANDING_INPUT refusal.
var landingPageList = strings.Join([]string{landingPageIssue, landingPageBoard, landingPageInbox, landingPageDocument, landingPageShell}, ", ")

// landingTabs are the three tabs whose reads a landing carries (landing.go's tab constants) in
// the order a LANDING_INPUT refusal names them, and landingTabList is that list joined for those
// refusals.
var (
	landingTabs    = []string{landingTabPlan, landingTabVerification, landingTabConversation}
	landingTabList = strings.Join(landingTabs, ", ")
)

// landingInboxNames are the query names of the Inbox's address and reading-column flag as a
// landing carries them (landingQuery's Item to Column), which page=inbox alone takes.
var landingInboxNames = []string{"item", "assignee", "agent", "section", "show", "word", "sort", "group", "filter", "fold", "column"}

// inboxFilterUsage describes the filter words parseLandingInbox accepts, built from
// inboxFilterValues so the refusal cannot drift from the accepted values.
var inboxFilterUsage = fmt.Sprintf(
	"priority %s, urgency %s, type %s, or project a project's key or %s",
	joinOr(inboxFilterValues["priority"]),
	joinOr(inboxFilterValues["urgency"]),
	joinOr(inboxFilterValues["type"]),
	inboxNoValue,
)

// joinOr joins words as prose ("a, b or c").
func joinOr(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	default:
		return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
	}
}

// parseLandingRequest reads ?page=, the parameters that page needs, the issue page's ?tab= and
// the Inbox's address, and writes the refusal itself when it cannot. Every refusal is 400
// LANDING_INPUT and names what the route takes: a landing answered empty instead would have the
// dashboard draw nothing, where a refusal has it read its page from the routes it already knows.
func parseLandingRequest(w http.ResponseWriter, r *http.Request) (landingRequest, bool) {
	query := r.URL.Query()
	read := landingRequest{
		page:    strings.TrimSpace(query.Get("page")),
		key:     strings.TrimSpace(query.Get("key")),
		project: strings.TrimSpace(query.Get("project")),
		slug:    strings.TrimSpace(query.Get("slug")),
		tab:     strings.TrimSpace(query.Get("tab")),
	}
	switch read.page {
	case "":
		writeError(w, r, apicode.LandingInput, fmt.Sprintf("page is required: it is %s", landingPageList))
		return landingRequest{}, false
	case landingPageIssue:
		if read.key == "" {
			writeError(w, r, apicode.LandingInput, "page=issue needs key, the issue's key")
			return landingRequest{}, false
		}
	case landingPageBoard:
		if read.project == "" {
			writeError(w, r, apicode.LandingInput, "page=board needs project, the project's key")
			return landingRequest{}, false
		}
	case landingPageDocument:
		if read.project == "" || read.slug == "" {
			writeError(w, r, apicode.LandingInput,
				"page=document needs project and slug, the project's key and the document's slug")
			return landingRequest{}, false
		}
	case landingPageInbox, landingPageShell:
		// Neither page needs an identifier from the query.
	default:
		writeError(w, r, apicode.LandingInput,
			fmt.Sprintf("page %q is no landing of this dashboard: it is %s", read.page, landingPageList))
		return landingRequest{}, false
	}
	// A tab named with no value is refused with any other value the route does not know: it is
	// something the caller wrote, and answering it as no tab would leave out the parts it asked
	// for without saying so.
	if query.Has("tab") {
		if read.page != landingPageIssue {
			writeError(w, r, apicode.LandingInput,
				fmt.Sprintf("tab names a tab of page=issue, the one page with tabs, not of page=%s", read.page))
			return landingRequest{}, false
		}
		if !slices.Contains(landingTabs, read.tab) {
			writeError(w, r, apicode.LandingInput,
				fmt.Sprintf("tab %q is no tab whose reads the landing carries: it is %s", read.tab, landingTabList))
			return landingRequest{}, false
		}
	}
	if read.page != landingPageInbox {
		// The Inbox's address and reading-column flag answer nothing of another page, and a caller
		// that sent them would read an answer that left them out without saying so.
		for _, name := range landingInboxNames {
			if query.Has(name) {
				writeError(w, r, apicode.LandingInput,
					fmt.Sprintf("%s names the Inbox's address or reading column, which page=inbox alone takes, not page=%s", name, read.page))
				return landingRequest{}, false
			}
		}
		return read, true
	}
	inbox, refusal := parseLandingInbox(query)
	if refusal != "" {
		writeError(w, r, apicode.LandingInput, refusal)
		return landingRequest{}, false
	}
	read.inbox = inbox
	return read, true
}

// parseLandingInbox reads the Inbox's address and reading-column flag off a landing's query
// (landingQuery's Item to Column) and answers the refusal of the first value that is none of its
// name's words, "" where every one reads. The values are the page's own reading of its address,
// so each is taken as it is sent: a name the address leaves at its default is not sent at all,
// and one sent empty is refused, since no row, person, session or word is the empty one.
func parseLandingInbox(query url.Values) (inboxNarrowing, string) {
	var narrowing inboxNarrowing
	if query.Has("item") {
		if narrowing.item = query.Get("item"); narrowing.item == "" {
			return inboxNarrowing{}, "item is the row the Inbox's address names: an ask's id, or reply:<thread id> or agent:<thread id>"
		}
	}
	if query.Has("assignee") {
		// Named at all, the selection replaces the default, the reader alone. everyone is the
		// cleared selection, which keeps every row, and beside a person it adds nobody, as the
		// page reads its own address.
		narrowing.assignees = []string{}
		for _, assignee := range query["assignee"] {
			switch assignee {
			case "":
				return inboxNarrowing{}, "assignee is a person's login, unassigned, or everyone for every person"
			case inboxEveryone:
			default:
				narrowing.assignees = append(narrowing.assignees, assignee)
			}
		}
	}
	if query.Has("agent") {
		if narrowing.agent = query.Get("agent"); narrowing.agent == "" {
			return inboxNarrowing{}, "agent is the id of the session whose asks alone the Inbox lists"
		}
	}
	if query.Has("section") {
		if section := query.Get("section"); section != "needs-you" {
			return inboxNarrowing{}, fmt.Sprintf("section %q is no section of the Inbox: it is needs-you", section)
		}
		narrowing.needsYou = true
	}
	if query.Has("show") {
		// done is Done, the Inbox's view of the asks the reader answered and the threads they
		// dismissed (features/inbox/inbox-route.ts); the page sends no other word for it, an older
		// ?show=dismissed of its address included, which it reads as done.
		switch show := query.Get("show"); show {
		case "inbox":
		case "done":
			narrowing.dismissed = true
		default:
			return inboxNarrowing{}, fmt.Sprintf("show %q is no list of the Inbox: it is inbox or done", show)
		}
	}
	if narrowing.words = query["word"]; slices.Contains(narrowing.words, "") {
		return inboxNarrowing{}, "word is one word of the Inbox's search, lowercased"
	}
	if query.Has("sort") {
		if narrowing.sort = query.Get("sort"); !slices.Contains(inboxSorts, narrowing.sort) {
			return inboxNarrowing{}, fmt.Sprintf("sort %q is no order of the Inbox: it is %s", narrowing.sort, strings.Join(inboxSorts, ", "))
		}
	}
	if query.Has("group") {
		if narrowing.group = query.Get("group"); !slices.Contains(inboxGroupBys, narrowing.group) {
			return inboxNarrowing{}, fmt.Sprintf("group %q is no banding of the Inbox: it is %s", narrowing.group, strings.Join(inboxGroupBys, ", "))
		}
	}
	for _, chosen := range query["filter"] {
		field, value, _ := strings.Cut(chosen, ":")
		at := slices.Index(inboxFilterFields[:], field)
		values, closed := inboxFilterValues[field]
		if at < 0 || value == "" || (closed && !slices.Contains(values, value)) {
			return inboxNarrowing{}, fmt.Sprintf("filter %q is no filter of the Inbox: it is <field>:<value>, %s", chosen, inboxFilterUsage)
		}
		narrowing.filters[at] = append(narrowing.filters[at], value)
	}
	for _, fold := range query["fold"] {
		// A login holds no colon, so the first one ends it.
		login, band, found := strings.Cut(fold, ":")
		if !found || login == "" {
			return inboxNarrowing{}, fmt.Sprintf("fold %q is no fold: it is <login>:<band key>, or <login>: for a login that folded none", fold)
		}
		if narrowing.folds == nil {
			narrowing.folds = map[string][]string{}
		}
		bands := narrowing.folds[login]
		if band != "" {
			bands = append(bands, band)
		} else if bands == nil {
			bands = []string{}
		}
		narrowing.folds[login] = bands
	}
	if query.Has("column") {
		if column := query.Get("column"); column != "1" {
			return inboxNarrowing{}, fmt.Sprintf("column %q is no value of column: it is 1", column)
		}
		narrowing.column = true
	}
	return narrowing, ""
}
