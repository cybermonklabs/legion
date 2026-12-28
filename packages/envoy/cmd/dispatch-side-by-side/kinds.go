package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// kindTotal counts the requests of one kind and the Setup requests before them.
type kindTotal struct {
	Kind     sidebyside.Kind `json:"kind"`
	Requests int             `json:"requests"`
	Setups   int             `json:"setups"`
	Routes   int             `json:"routes"`
}

// routeKinds counts a route's requests by kind, and names each request header they carried to show
// that its handler reads it.
type routeKinds struct {
	Route   string                  `json:"route"`
	Kinds   map[sidebyside.Kind]int `json:"kinds"`
	Headers []string                `json:"headers,omitempty"`
}

// unmadeKind is a kind of request, or one request of it, that the recorder could not make for the
// routes, for one reason.
type unmadeKind struct {
	sidebyside.Unmade
	Routes []string `json:"routes"`
}

// unrefused is a refusal its routes declare and the base answered no request of the run with.
type unrefused struct {
	Refusal string   `json:"refusal"`
	Why     string   `json:"why"`
	Routes  []string `json:"routes"`
}

// kindReport is the report's part on what the requests were sent to show.
type kindReport struct {
	Kinds      []kindTotal  `json:"kinds"`
	RouteKinds []routeKinds `json:"route_kinds"`
	Unmade     []unmadeKind `json:"kinds_not_made"`
	// Silent is each kind neither sent to a route the recorder generated requests for nor named as one
	// it could not make.
	Silent    []notCovered `json:"kinds_neither_sent_nor_named"`
	Unrefused []unrefused  `json:"refusals_no_request_got"`
}

// baseAnswer is what the run keeps of the base's answer to a request: its status, and a refusal's
// code and the members of its body.
type baseAnswer struct {
	Status  int
	Code    string
	Members []string
}

func answeredBy(got answer) baseAnswer {
	kept := baseAnswer{Status: got.Status}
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
	}
	var totals []kindTotal
	for _, kind := range slices.Sorted(maps.Keys(at)) {
		totals = append(totals, *at[kind])
	}
	var byRoute []routeKinds
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		slices.Sort(headers[route])
		byRoute = append(byRoute, routeKinds{Route: route, Kinds: routes[route], Headers: slices.Compact(headers[route])})
	}
	return totals, byRoute
}

// kindsSaid is one line of how many requests each kind added, for the run's progress.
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
		for _, kind := range sidebyside.DeclaredKinds {
			if generated && !accounted[route][kind] {
				r.Silent = append(r.Silent, notCovered{What: route, Why: string(kind)})
			}
		}
	}
	r.Unrefused = refusalsNoRequestGot(input, run, of)
	return r
}

func refusalsNoRequestGot(input []sidebyside.Mount, run *runLog, of scope) []unrefused {
	answered := map[string][]baseAnswer{}
	for at, request := range run.Requests {
		if at < len(run.Answered) && request.Sent() && request.Setup == 0 && run.Answered[at].Status >= http.StatusBadRequest {
			answered[request.Mount] = append(answered[request.Mount], run.Answered[at])
		}
	}
	missing := map[string]*unrefused{}
	for _, mount := range input {
		if !of.route(mount.Name()) {
			continue
		}
		for _, refusal := range mount.Refusals {
			if slices.ContainsFunc(answered[mount.Name()], func(got baseAnswer) bool { return got.is(refusal) }) {
				continue
			}
			name := fmt.Sprintf("%d %s%s", refusal.Status, refusal.Code, refusal.Shape)
			if missing[name] == nil {
				missing[name] = &unrefused{Refusal: name, Why: whyNoRequestGets(refusal)}
			}
			missing[name].Routes = append(missing[name].Routes, mount.Name())
		}
	}
	var named []unrefused
	for _, name := range slices.Sorted(maps.Keys(missing)) {
		named = append(named, *missing[name])
	}
	return named
}

// unmadeRefusals are the codes no request and no seed of the run can make, each with why.
var unmadeRefusals = map[string]string{
	"INTERNAL_ERROR":            "a server fault: no request makes it on a server that works",
	"IDENTITY_ERROR":            "a server fault: the identity store fails",
	"PROOF_STORE_UNAVAILABLE":   "a server fault: the proof store fails",
	"SIGNIN_UNAVAILABLE":        "an outside service: the sign-in issuer does not answer",
	"OIDC_ISSUER_UNAVAILABLE":   "an outside service: the token issuer does not answer",
	"BROKER_UNAVAILABLE":        "an outside service: the token broker does not answer",
	"BROKER_TOKEN_RATE_LIMITED": "an outside service: the token broker refuses the server's rate",
	"KEY_IN_FLIGHT":             "a race: the first request of the key is still running",
	"REQUEST_BODY_UNREADABLE":   "a broken connection: the body ends before its length",
}

func whyNoRequestGets(refusal sidebyside.Refusal) string {
	if why, known := unmadeRefusals[refusal.Code]; known {
		return why
	}
	if refusal.Status >= http.StatusInternalServerError {
		return "a server fault or an outside service that fails, by its status"
	}
	return "no request of the run makes the state it answers"
}

// sections writes the report's part on the kinds.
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
	line("## Kinds of request a route was not sent (%d)", len(r.Unmade))
	line("")
	for _, missing := range r.Unmade {
		detail := ""
		if missing.Detail != "" {
			detail = " (" + missing.Detail + ")"
		}
		line("- %s%s: %s: %s", missing.Kind, detail, missing.Reason, routesSaid(missing.Routes))
	}
	line("")
	line("## Refusals a route declares and no request got (%d)", len(r.Unrefused))
	line("")
	for _, missing := range r.Unrefused {
		line("- %s: %s: %s", missing.Refusal, missing.Why, routesSaid(missing.Routes))
	}
	line("")
}

// byRoute writes the count of each kind for each route, the summary's longest part.
func (r kindReport) byRoute(line func(format string, args ...any)) {
	line("")
	line("## Requests by route and kind (%d routes)", len(r.RouteKinds))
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
		line("- %s: %s", sent.Route, strings.Join(counts, "; "))
	}
}

// shownRoutes is how many routes a line of the summary names; report.json names each.
const shownRoutes = 5

func routesSaid(routes []string) string {
	if len(routes) <= shownRoutes {
		return strings.Join(routes, ", ")
	}
	return fmt.Sprintf("%s and %d more, in report.json", strings.Join(routes[:shownRoutes], ", "), len(routes)-shownRoutes)
}
