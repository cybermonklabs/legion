package core

import (
	"net/http"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ZZFault is row with the one fault that ZZ_FAULT=<who>:<fault> plants in it, for the tester.
func ZZFault(s *Server, who string, row RouteRow) RouteRow {
	at, fault, _ := strings.Cut(os.Getenv("ZZ_FAULT"), ":")
	if at != who {
		return row
	}
	return zzFaulted(s, fault, row)
}

func zzFaulted(s *Server, fault string, row RouteRow) RouteRow {
	switch fault {
	case "", "base":
	case "caller-none":
		row.Caller = routing.Caller{Kind: routing.CallerNone}
	case "caller-person":
		row.Caller = routing.Caller{Kind: routing.CallerPerson}
	case "caller-signedin":
		row.Caller = routing.Caller{Kind: routing.CallerSignedIn}
	case "sight-deployment":
		row.Sight = routing.SightDeployment
	case "sight-filtered":
		row.Sight = routing.SightFiltered
	case "sight-open":
		row.Sight = routing.SightOpenOnly
	case "read-state":
		row.Read.Writes, row.Read.WriteNote = routing.ReadWritesState, "It writes a mark of the tester."
	case "read-refuse":
		row.Read.RefuseReadOnly = true
	case "caller-bearer":
		row.Caller = routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.HandoffForbidden}
	case "caller-session":
		row.Caller = routing.Caller{Kind: routing.CallerProvenSession}
	case "read-writes":
		run := row.Handler
		row.Handler = func(w http.ResponseWriter, r *http.Request) {
			_, _ = s.Deps.Store.Pool.Exec(r.Context(), "update issues set title = title where key = (select min(key) from issues)")
			run(w, r)
		}
	case "handler-other":
		row.Handler = func(w http.ResponseWriter, r *http.Request) {
			rows, err := s.Deps.Store.Pool.Query(r.Context(), "select key, title from issues")
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer rows.Close()
			said := map[string]string{}
			for rows.Next() {
				var key, title string
				if err := rows.Scan(&key, &title); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				said[key] = title
			}
			WriteJSON(w, http.StatusOK, said)
		}
	case "asof-answers":
		row.Read.AsOf, row.Read.AtACut, row.AbsentFields = routing.AsOfAnswers, "At a cut it answers the handoffs of that time.", []absent.Field{}
	case "deleg-read":
		row.DelegationRead = true
	case "deleg-write":
		row.Delegation = routing.DelegationIssueMessage
	case "approve":
		row.ApproveOnly = true
	case "results":
		row.ResultsScope = true
	case "deploys":
		row.DeploysScope = true
	case "introspect":
		row.CallerIntrospection = true
	case "publisher":
		row.PublisherReads = true
	case "blind":
		row.Sight, row.Scope = routing.SightDeployment, routing.ScopeNoWrite
	case "scope-session":
		row.Scope = routing.ScopeSession
	case "scope-nowrite":
		row.Scope = routing.ScopeNoWrite
	case "content":
		row.WritesContent = !row.WritesContent
	case "nokey":
		row.NoRequestKey = true
	case "norefusal":
		row.Refusals = row.Refusals[:len(row.Refusals)-1]
	default:
		panic("no fault " + fault)
	}
	return row
}

// ZZOwnName reports whether the case of the write has a name of its own, which no address serves.
func ZZOwnName() bool {
	who, _, _ := strings.Cut(os.Getenv("ZZ_FAULT"), ":")
	return strings.Contains(" w q W p P ", " "+who+" ")
}

// ZZPersons reports whether the case of the write admits each signed-in caller, so that its sight is asked of a person ("p" and "P").
func ZZPersons() bool {
	who, _, _ := strings.Cut(os.Getenv("ZZ_FAULT"), ":")
	return who != "" && strings.Contains("pPyY", who)
}

// ZZGone reports whether the old address of the write is deleted ("x" and "X").
func ZZGone() bool {
	who, _, _ := strings.Cut(os.Getenv("ZZ_FAULT"), ":")
	return who != "" && strings.Contains("xXyY", who)
}

// ZZServed is route as the server serves it, where ZZ_FAULT names it by a capital: its declaration stays right.
func ZZServed(s *Server, route ApiRoute) ApiRoute {
	who, fault, _ := strings.Cut(os.Getenv("ZZ_FAULT"), ":")
	names := map[string]string{
		"C": "GET /api/v2/issues/{key}/handoff-list", "O": "GET /api/v2/issues/{key}/handoffs",
		"W": "POST /api/v2/issues/{key}/handoff-record", "Q": "POST /api/v2/issues/{key}/handoffs", "X": "POST /api/v2/issues/{key}/handoffs",
		"P": "POST /api/v2/issues/{key}/handoff-record", "Y": "POST /api/v2/issues/{key}/handoffs", "V": "POST /api/v2/issues/{key}/comments",
	}
	if name := names[who]; name == "" || name != route.Method+" "+route.Pattern || who == "Q" && route.Ref.Entry {
		return route
	}
	route.RouteRow = zzFaulted(s, fault, route.RouteRow)
	return route
}
