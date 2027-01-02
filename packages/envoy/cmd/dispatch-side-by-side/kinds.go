package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

type kindTotal struct {
	Kind     sidebyside.Kind `json:"kind"`
	Requests int             `json:"requests"`
	Setups   int             `json:"setups"`
	Routes   int             `json:"routes"`
}

type routeKinds struct {
	Route    string                  `json:"route"`
	Kinds    map[sidebyside.Kind]int `json:"kinds"`
	Answered map[string]int          `json:"answered"`
	Headers  []string                `json:"headers,omitempty"`
	Changed  map[string]int          `json:"changed_as,omitempty"`
}

type unmadeKind struct {
	sidebyside.Unmade
	Routes []string `json:"routes"`
}

type unrefused struct {
	Refusal string   `json:"refusal"`
	Why     string   `json:"why"`
	Gap     bool     `json:"gap,omitempty"`
	Routes  []string `json:"routes"`
}

type kindReport struct {
	Kinds      []kindTotal  `json:"kinds"`
	RouteKinds []routeKinds `json:"route_kinds"`
	Unmade     []unmadeKind `json:"kinds_not_made"`
	Silent     []notCovered `json:"kinds_neither_sent_nor_named"`
	Unrefused  []unrefused  `json:"refusals_no_request_got"`
}

type baseAnswer struct {
	Status  int
	Code    string
	Members []string
	Refused bool
}

func answeredBy(got comparison.Answer) baseAnswer {
	kept := baseAnswer{Status: got.Status, Refused: got.Refused != ""}
	if got.Status < http.StatusBadRequest {
		return kept
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(got.Body, &body) != nil {
		return kept
	}
	_ = json.Unmarshal(body["code"], &kept.Code)
	kept.Members = slices.Sorted(maps.Keys(body))
	return kept
}

func (got baseAnswer) is(refusal sidebyside.Refusal) bool {
	if got.Status != refusal.Status {
		return false
	}
	if refusal.Code != "" {
		return got.Code == refusal.Code
	}
	return !slices.ContainsFunc(refusal.Members, func(member string) bool { return !slices.Contains(got.Members, member) })
}

func countKinds(requests []sidebyside.Request) ([]kindTotal, []routeKinds) {
	at := map[sidebyside.Kind]*kindTotal{}
	routes := map[string]map[sidebyside.Kind]int{}
	headers := map[string][]string{}
	changed := map[string]map[string]int{}
	for _, request := range requests {
		if !request.Sent() || request.Kind == "" {
			continue
		}
		total := at[request.Kind]
		if total == nil {
			total = &kindTotal{Kind: request.Kind}
			at[request.Kind] = total
		}
		if request.Setup > 0 {
			total.Setups++
			continue
		}
		total.Requests++
		if routes[request.Mount] == nil {
			routes[request.Mount] = map[sidebyside.Kind]int{}
		}
		if routes[request.Mount][request.Kind] == 0 {
			total.Routes++
		}
		routes[request.Mount][request.Kind]++
		if request.Kind == sidebyside.KindHeader && request.Detail != "" {
			headers[request.Mount] = append(headers[request.Mount], request.Detail)
		}
		if request.Kind == sidebyside.KindGuard || slices.Contains(sidebyside.DeclaredKinds, request.Kind) {
			if changed[request.Mount] == nil {
				changed[request.Mount] = map[string]int{}
			}
			changed[request.Mount][request.Caller]++
		}
	}
	var totals []kindTotal
	for _, kind := range slices.Sorted(maps.Keys(at)) {
		totals = append(totals, *at[kind])
	}
	var byRoute []routeKinds
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		slices.Sort(headers[route])
		byRoute = append(byRoute, routeKinds{Route: route, Kinds: routes[route], Headers: slices.Compact(headers[route]), Changed: changed[route]})
	}
	return totals, byRoute
}

func kindsSaid(requests []sidebyside.Request) string {
	totals, _ := countKinds(requests)
	var said []string
	for _, total := range totals {
		said = append(said, fmt.Sprintf("%s %d", total.Kind, total.Requests)+setupsSaid(total.Setups))
	}
	return strings.Join(said, "; ")
}

func setupsSaid(setups int) string {
	if setups == 0 {
		return ""
	}
	return fmt.Sprintf(" (and %d of their Setups)", setups)
}

func newKindReport(input []sidebyside.Mount, run *runLog, of scope) kindReport {
	var r kindReport
	r.Kinds, r.RouteKinds = countKinds(run.Requests)
	answered := map[string]map[string]int{}
	for at, request := range run.Requests {
		if at >= len(run.Answered) || !request.Sent() || request.Setup > 0 {
			continue
		}
		if answered[request.Mount] == nil {
			answered[request.Mount] = map[string]int{}
		}
		answered[request.Mount][run.Answered[at].class()]++
	}
	for at := range r.RouteKinds {
		r.RouteKinds[at].Answered = answered[r.RouteKinds[at].Route]
	}
	accounted := map[string]map[sidebyside.Kind]bool{}
	account := func(route string, kind sidebyside.Kind) {
		if accounted[route] == nil {
			accounted[route] = map[sidebyside.Kind]bool{}
		}
		accounted[route][kind] = true
	}
	for _, sent := range r.RouteKinds {
		for kind := range sent.Kinds {
			account(sent.Route, kind)
		}
	}
	grouped := map[sidebyside.Unmade][]string{}
	for _, missing := range run.Unmade {
		account(missing.Mount, missing.Kind)
		if of.route(missing.Mount) {
			grouped[missing.Unmade] = append(grouped[missing.Unmade], missing.Mount)
		}
	}
	for missing, routes := range grouped {
		slices.Sort(routes)
		r.Unmade = append(r.Unmade, unmadeKind{Unmade: missing, Routes: slices.Compact(routes)})
	}
	slices.SortFunc(r.Unmade, func(a, b unmadeKind) int {
		return strings.Compare(string(a.Kind)+"\x00"+a.Detail+"\x00"+a.Reason, string(b.Kind)+"\x00"+b.Detail+"\x00"+b.Reason)
	})
	for _, route := range slices.Sorted(maps.Keys(accounted)) {
		generated := slices.ContainsFunc(sidebyside.DeclaredKinds, func(kind sidebyside.Kind) bool { return accounted[route][kind] })
		for _, kind := range append(slices.Clone(sidebyside.DeclaredKinds), sidebyside.KindGuard) {
			if generated && !accounted[route][kind] {
				r.Silent = append(r.Silent, notCovered{What: route, Why: string(kind)})
			}
		}
	}
	r.Unrefused = refusalsNoRequestGot(input, run, of)
	return r
}

func refusalsNoRequestGot(input []sidebyside.Mount, run *runLog, of scope) []unrefused {
	type exchange struct {
		request  sidebyside.Request
		answered baseAnswer
	}
	sent := map[string][]exchange{}
	for at, request := range run.Requests {
		if at < len(run.Answered) && request.Sent() && request.Setup == 0 {
			sent[request.Mount] = append(sent[request.Mount], exchange{request, run.Answered[at]})
		}
	}
	missing := map[unrefusedAs][]string{}
	for _, mount := range input {
		if !of.route(mount.Name()) {
			continue
		}
		for _, refusal := range mount.Refusals {
			if slices.ContainsFunc(sent[mount.Name()], func(got exchange) bool { return got.answered.is(refusal) }) {
				continue
			}
			as := unrefusedAs{refusal: fmt.Sprintf("%d %s%s", refusal.Status, refusal.Code, refusal.Shape)}
			as.why, as.gap = whyNoRequestGets(refusal)
			answers := map[string]bool{}
			for _, got := range sent[mount.Name()] {
				if sentFor(refusal.Code, got.request) {
					answers[strings.TrimSpace(fmt.Sprintf("%d %s", got.answered.Status, got.answered.Code))] = true
				}
			}
			if len(answers) > 0 {
				as.why, as.gap = "the request sent for it was answered "+strings.Join(slices.Sorted(maps.Keys(answers)), " or "), false
			}
			missing[as] = append(missing[as], mount.Name())
		}
	}
	var named []unrefused
	for as, routes := range missing {
		slices.Sort(routes)
		named = append(named, unrefused{Refusal: as.refusal, Why: as.why, Gap: as.gap, Routes: routes})
	}
	slices.SortFunc(named, func(a, b unrefused) int { return strings.Compare(a.Refusal+"\x00"+a.Why, b.Refusal+"\x00"+b.Why) })
	return named
}

type unrefusedAs struct {
	refusal, why string
	gap          bool
}

type refusalRequest struct {
	kind           sidebyside.Kind
	detail, caller string
}

var refusalRequests = map[string][]refusalRequest{
	"NO_IDENTITY":                 {{caller: sidebyside.CallerNone}},
	"UNAUTHORIZED":                {{caller: "personal-unknown"}},
	"TOKEN_REVOKED":               {{caller: "personal-revoked"}},
	"TOKEN_EXPIRED":               {{caller: "personal-expired"}},
	"OIDC_TOKEN_INVALID":          {{caller: "service-account-forged"}},
	"BROKER_TOKEN_NOT_ACTIVE":     {{caller: "broker-unknown"}},
	"BROKER_TOKEN_KEY_MISMATCH":   {{caller: "broker-other-key"}},
	"BROKER_TOKEN_PROOF_INVALID":  {{caller: "broker-no-proof"}},
	"BROKER_TOKEN_NOT_A_SESSION":  {{caller: "session-none"}},
	"APPROVE_ONLY_TOKEN":          {{caller: "approve-only"}},
	"RESULTS_ONLY_TOKEN":          {{caller: "results"}},
	"READ_ONLY_TOKEN":             {{caller: sidebyside.CallerReadOnly}},
	"AS_OF_TOKEN_NOT_SERVED":      {{caller: "read-only-cut"}},
	"DEPLOYS_ONLY_TOKEN":          {{caller: "deploys-only"}},
	"DELEGATION_ONLY_TOKEN":       {{caller: "delegation-only"}},
	"SIGN_IN_REQUIRED":            {{caller: "service-only"}},
	"LOGIN_CHANGED":               {{caller: "cookie-changed-login"}},
	"OAUTH_SCOPE_REQUIRED":        {{caller: "personal-noscope"}},
	"RESTRICTED_MEMBER":           {{caller: "restricted"}},
	"PROJECT_SCOPE":               {{caller: sidebyside.CallerElsewhere}},
	"PROJECT_SCOPE_DEPLOYMENT":    {{kind: sidebyside.KindCaller, caller: sidebyside.CallerSession}},
	"SESSION_SCOPE":               {{kind: sidebyside.KindCaller, caller: sidebyside.CallerOtherSession}},
	"ACTOR_SESSION_MISMATCH":      {{kind: sidebyside.KindOtherWriter}, {kind: sidebyside.KindSession, caller: sidebyside.CallerSession}},
	"ACTOR_KIND":                  {{kind: sidebyside.KindOtherWriter}, {kind: sidebyside.KindCaller, caller: "personal-person"}},
	"QUERY_KEY_UNKNOWN":           {{kind: sidebyside.KindUnknownKey}},
	"NUL_CHARACTER":               {{kind: sidebyside.KindWrongValue}, {kind: sidebyside.KindPathForm}},
	"INVALID_UTF8":                {{kind: sidebyside.KindWrongValue}, {kind: sidebyside.KindPathForm}},
	"INVALID_LIMIT":               {{kind: sidebyside.KindWrongValue}},
	"INVALID_QUERY":               {{kind: sidebyside.KindWrongValue}},
	"INVALID_JSON":                {{kind: sidebyside.KindRefusedBody}},
	"JSON_CONTENT_TYPE":           {{kind: sidebyside.KindRefusedBody}},
	"REQUEST_TOO_LARGE":           {{kind: sidebyside.KindPastLimit}},
	"CAP_EXCEEDED":                {{kind: sidebyside.KindLongText}},
	"KEY_REUSED":                  {{kind: sidebyside.KindKeyReused}},
	"KEY_INVALID":                 {{kind: sidebyside.KindKeyInvalid}},
	"ID_AMBIGUOUS":                {{kind: sidebyside.KindRefusal, detail: sidebyside.StateSharedPrefix}},
	"ARTIFACT_DELETED":            {{kind: sidebyside.KindRefusal, detail: sidebyside.StateDeletedDocument}},
	"POST_DELETED":                {{kind: sidebyside.KindRefusal, detail: sidebyside.StateDeletedPost}},
	"ISSUE_CLOSED":                {{kind: sidebyside.KindRefusal, detail: sidebyside.StateClosedIssue}},
	"ASK_NOT_OPEN":                {{kind: sidebyside.KindRefusal, detail: sidebyside.StateAnsweredAsk}},
	"NOT_DOCUMENT":                {{kind: sidebyside.KindRefusal, detail: sidebyside.StateFile}},
	"DOCUMENT_UNLOADABLE":         {{kind: sidebyside.KindRefusal, detail: sidebyside.StateUnloadable}},
	"DOC_NEWER_CONTENT":           {{kind: sidebyside.KindRefusal, detail: sidebyside.StateNewerContent}},
	"DOC_SCHEMA":                  {{kind: sidebyside.KindRefusal, detail: sidebyside.StateOutsideSchema}},
	"DOCUMENT_DELETED_SINCE_READ": {{kind: sidebyside.KindStale}},
	"EARLIER_PAGE_REFUSED":        {{kind: sidebyside.KindStale}},
}

func sentFor(code string, request sidebyside.Request) bool {
	return slices.ContainsFunc(refusalRequests[code], func(of refusalRequest) bool {
		return (of.kind == "" || of.kind == request.Kind) && (of.detail == "" || of.detail == request.Detail) && (of.caller == "" || of.caller == request.Caller)
	})
}

var unmadeRefusals = map[string]string{
	"INTERNAL_ERROR":            "a server fault: no request makes it on a server that works",
	"IDENTITY_ERROR":            "a server fault: the identity store fails",
	"PROOF_STORE_UNAVAILABLE":   "a server fault: the proof store fails",
	"SIGNIN_UNAVAILABLE":        "an outside service: the sign-in issuer does not answer",
	"OIDC_ISSUER_UNAVAILABLE":   "an outside service: the token issuer does not answer",
	"BROKER_UNAVAILABLE":        "an outside service: the token broker does not answer",
	"SERVICE_CALLER_ENDED":      "an outside service: the token broker has ended the caller's pod",
	"SERVICE_CALLER_UNCHECKED":  "an outside service: the token broker does not say whether the caller's pod has ended",
	"BROKER_TOKEN_RATE_LIMITED": "an outside service: the token broker refuses the server's rate",
	"KEY_IN_FLIGHT":             "a race: the first request of the key is still running",
	"KEY_COMMITTED":             "a server fault: it stopped after the write and before it kept the answer",
	"REQUEST_BODY_UNREADABLE":   "a broken connection: the body ends before its length",
	"FEATURE_OFF":               "a setting: the run's servers serve the feature",
	"BLOCK_INDEX_OWED":          "a race: the document's newest version awaits its block index, which each settle fills",
	"PARENT_CONTENDED":          concurrent,
	"CHECK_CONTENDED":           concurrent,
	"DELETE_CONTENDED":          concurrent,
	"RANK_CONTENDED":            concurrent,
	"ROUTE_CHANGED":             concurrent,
	"GOING_RUN_READERS_FULL":    "a race: other readers of the stream hold every place",

	"EDIT_LOST_TO_CONCURRENT_CHANGE": concurrent,
}

const concurrent = "a race: another request changes the record while this one runs"

func whyNoRequestGets(refusal sidebyside.Refusal) (why string, gap bool) {
	if why, known := unmadeRefusals[refusal.Code]; known {
		return why, false
	}
	if refusal.Status >= http.StatusInternalServerError {
		return "a server fault or an outside service that fails, by its status", false
	}
	return "the run holds no request for it", true
}

func (r kindReport) sections(line func(format string, args ...any)) {
	if len(r.Silent) > 0 {
		line("")
		line("**%d kinds of request were neither sent to a route nor named as one that cannot be made.**", len(r.Silent))
		line("")
		for _, silent := range r.Silent {
			line("- %s: %s", silent.What, silent.Why)
		}
	}
	line("")
	line("## Requests by kind")
	line("")
	line("| Kind | Requests | Routes | Setup requests before them |")
	line("|---|---|---|---|")
	for _, total := range r.Kinds {
		line("| %s | %d | %d | %d |", total.Kind, total.Requests, total.Routes, total.Setups)
	}
	line("")
	line("A route's valid request goes as each caller. A changed request, one of a kind that the run makes of the route's declaration or a guarded write, goes as one accepted caller of the route alone, " +
		"but where its case is another caller. The list of requests by route at the end names the callers that sent each route's changed requests.")
	line("")
	line("## Kinds of request a route was not sent (%d)", len(r.Unmade))
	line("")
	for _, missing := range r.Unmade {
		detail := ""
		if missing.Detail != "" {
			detail = " (" + missing.Detail + ")"
		}
		line("- %s%s: %s: %s", missing.Kind, detail, missing.Reason, routesSaid(missing.Routes))
	}
	for _, part := range []struct {
		title string
		gap   bool
	}{
		{"Refusals a route declares and the run holds no request for: a gap, which a pull request shows in another way", true},
		{"Refusals a route declares and no request can get, or the request sent for it did not", false},
	} {
		listed := slices.DeleteFunc(slices.Clone(r.Unrefused), func(missing unrefused) bool { return missing.Gap != part.gap })
		line("")
		line("## %s (%d)", part.title, len(listed))
		line("")
		for _, missing := range listed {
			line("- %s: %s: %s", missing.Refusal, missing.Why, routesSaid(missing.Routes))
		}
	}
	line("")
}

func (r kindReport) byRoute(line func(format string, args ...any)) {
	line("")
	line("## Requests by route, with the base's answers by status class, and by kind (%d routes)", len(r.RouteKinds))
	line("")
	for _, sent := range r.RouteKinds {
		var counts []string
		for _, kind := range slices.Sorted(maps.Keys(sent.Kinds)) {
			count := fmt.Sprintf("%s %d", kind, sent.Kinds[kind])
			if kind == sidebyside.KindHeader && len(sent.Headers) > 0 {
				count += " (" + strings.Join(sent.Headers, "; ") + ")"
			}
			counts = append(counts, count)
		}
		if len(sent.Changed) > 0 {
			counts = append(counts, "the changed ones as "+callersSaid(sent.Changed))
		}
		line("- %s (%s): %s", sent.Route, classesSaid(sent.Answered), strings.Join(counts, "; "))
	}
}

func callersSaid(requests map[string]int) string {
	callers := slices.SortedFunc(maps.Keys(requests), func(a, b string) int {
		return cmp.Or(cmp.Compare(requests[b], requests[a]), cmp.Compare(a, b))
	})
	for k, caller := range callers {
		callers[k] = fmt.Sprintf("%s %d", caller, requests[caller])
	}
	return strings.Join(callers, ", ")
}

const shownRoutes = 5

func routesSaid(routes []string) string {
	if len(routes) <= shownRoutes {
		return strings.Join(routes, ", ")
	}
	return fmt.Sprintf("%s and %d more, in report.json", strings.Join(routes[:shownRoutes], ", "), len(routes)-shownRoutes)
}
