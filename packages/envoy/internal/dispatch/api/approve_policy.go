package api

//     credential it reads (refuseLimitedToken): a route outside the approve list and the

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type approveRoute struct {
	v1            string
	state         string
	approvalsOnly bool
}

// (refuseLimitedToken), so a route added later stays closed to it until its file states
func approveList(declared []routeDecl) []approveRoute {
	var list []approveRoute
	for _, route := range declared {
		if route.ApproveOnly {
			list = append(list, approveRoute{v1: route.Method + " " + route.Pattern, state: route.ApproveState, approvalsOnly: route.ApproveApprovalAsks})
		}
	}
	return list
}

func applyApprovePolicy(table []apiRoute, list []approveRoute) []string {
	position := make(map[string]int, len(table))
	for at, route := range table {
		position[route.Method+" "+route.Pattern] = at
	}
	type admission struct {
		states []string
		asks   bool
	}
	var faults []string
	listed := map[string]bool{}
	admitted := map[int]*admission{}
	for _, entry := range list {
		at, mounted := position[entry.v1]
		switch {
		case listed[entry.v1]:
			faults = append(faults, entry.v1+" is listed twice")
			continue
		case !mounted || table[at].Version != apiV1:
			faults = append(faults, entry.v1+" is no /api/v1 route the table mounts")
			continue
		}
		listed[entry.v1] = true
		next := table[at].Successor
		target := next.Method + " " + versionPrefix(apiV2) + next.Pattern
		row, served := position[target]
		if next.Method == "" || next.Deleted || !served {
			faults = append(faults, entry.v1+" has no /api/v2 route of its own for the token to call ("+target+")")
			continue
		}
		body := table[row].Body
		switch {
		case entry.state == "" && body.Kind == bodyStateUnion:
			faults = append(faults, entry.v1+" names no state, and its successor "+target+" takes several operations by state, which the list would all admit")
			continue
		case entry.state != "" && body.Kind != bodyStateUnion:
			faults = append(faults, fmt.Sprintf("%s names the state %s, and its successor %s takes no state", entry.v1, entry.state, target))
			continue
		case entry.state != "" && !table[row].decoded():
			faults = append(faults, fmt.Sprintf("%s names the state %s, and the decoder does not read its successor %s, so no state check would hold the token to that state", entry.v1, entry.state, target))
			continue
		case entry.state != "" && body.Arms[entry.state] == nil:
			faults = append(faults, fmt.Sprintf("%s names the state %s, which its successor %s does not declare", entry.v1, entry.state, target))
			continue
		}
		for _, stamped := range [...]int{at, row} {
			if admitted[stamped] == nil {
				admitted[stamped] = &admission{}
			}
			admitted[stamped].asks = admitted[stamped].asks || entry.approvalsOnly
		}
		if entry.state != "" {
			admitted[row].states = append(admitted[row].states, entry.state)
		}
	}
	if len(faults) > 0 {
		slices.Sort(faults)
		return slices.Compact(faults)
	}
	for row, granted := range admitted {
		slices.Sort(granted.states)
		table[row].ApproveOnly, table[row].ApproveApprovalAsks = true, granted.asks
		table[row].ApproveStates = slices.Compact(granted.states)
	}
	return nil
}

// (refuseLimitedToken, server.approveRefusal): the approve list in words, the /api/v1 routes it
func approveOnlyRefusalFor(routes []apiRoute) string {
	var v1, v2 []string
	for _, route := range routes {
		if !route.ApproveOnly {
			continue
		}
		name := route.Method + " " + route.Pattern
		if route.Version == apiV1 {
			v1 = append(v1, name)
			continue
		}
		if route.ApproveStates != nil {
			name += " (state " + strings.Join(route.ApproveStates, " or ") + ")"
		}
		v2 = append(v2, name)
	}
	slices.Sort(v1)
	slices.Sort(v2)
	return "this request's credential is an approve-only token, which may call only the routes Dispatch's approve list names (on /api/v1: " +
		strings.Join(v1, ", ") + "; on /api/v2: " + strings.Join(v2, ", ") + ")" + callerIntrospectionRefusalSuffix(routes)
}

func (s *server) gateApproveOnlyStates(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if len(route.ApproveStates) == 0 {
		return next
	}
	method, pattern, states := route.Method, route.Pattern, route.ApproveStates
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, ok := decodedV2(r)
		if !ok {
			s.writeHandlerError(w, r, fmt.Errorf("%s %s: the approve-only state gate holds no decoded request", method, pattern))
			return
		}
		credential, ok := s.admittedCredential(w, r)
		if !ok {
			return
		}
		if credential.ApproveOnly {
			if state, outside := decoded.stateOutside(states); outside {
				writeError(w, r, apicode.ApproveOnlyToken, fmt.Sprintf(
					"this request's credential is an approve-only token, which may send %s %s the state %s alone, and this request sends state %q: nothing ran",
					method, pattern, strings.Join(states, " or "), state))
				return
			}
		}
		next(w, r)
	}
}

func (s *server) gateCredentialCreationStates(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if len(route.CreatesCredentialStates) == 0 {
		return next
	}
	method, pattern, states := route.Method, route.Pattern, route.CreatesCredentialStates
	return func(w http.ResponseWriter, r *http.Request) {
		credential, ok := s.admittedCredential(w, r)
		if !ok {
			return
		}
		if credential.SignInApprove {
			decoded, ok := decodedV2(r)
			if !ok || !decoded.bodyRead {
				s.writeHandlerError(w, r, fmt.Errorf("%s %s: the credential creation gate holds no decoded body", method, pattern))
				return
			}
			if slices.ContainsFunc(states, func(state string) bool {
				return authorityRule{Where: authorityWhere{In: partBody, Name: "state"}, Value: state}.holdsFor(decoded)
			}) {
				writeCredentialNeedsBrowser(w, r)
				return
			}
		}
		next(w, r)
	}
}

func (d *v2Request) stateOutside(allowed []string) (string, bool) {
	found := false
	for name, raw := range d.members {
		if !strings.EqualFold(name, "state") {
			continue
		}
		found = true
		if state := memberValue(raw); !slices.Contains(allowed, state) {
			return state, true
		}
	}
	return "", !found
}

func (s *server) gateApproveOnlyAskAnswer(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if !route.ApproveApprovalAsks {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, keyed, _ := requestKeyHeader(r); !keyed {
			next(w, r)
			return
		}
		credential, ok := s.admittedCredential(w, r)
		if !ok {
			return
		}
		if !credential.ApproveOnly {
			next(w, r)
			return
		}
		id := r.PathValue("id")
		if route.Version != apiV2 && !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
			return
		}
		kind, err := s.askKind(r.Context(), id)
		switch {
		case errors.Is(err, pgx.ErrNoRows) && route.Version == apiV2:
			err = askNotFoundV2(id)
		case err == nil:
			err = approveOnlyAnswerRefusal(true, kind)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) askKind(ctx context.Context, id string) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", pgx.ErrNoRows
	}
	pool, err := s.readyPool()
	if err != nil {
		return "", err
	}
	if hidesID(ctx, id) {
		return "", pgx.ErrNoRows
	}
	var kind string
	switch err := pool.QueryRow(ctx, `select kind from asks where id = $1`, id).Scan(&kind); {
	case errors.Is(err, pgx.ErrNoRows):
		return "", err
	case err != nil:
		return "", fmt.Errorf("read the kind of ask %s: %w", id, err)
	}
	return kind, nil
}

func approveOnlyRequest(r *http.Request) bool {
	credential := resolvedCredential(r.Context())
	return credential != nil && credential.ApproveOnly
}

// refusePersonPodDecision writes 403 PERSON_POD_TOKEN and answers true for a request whose admitted
// credential (admittedCredential) is a token the secrets broker minted for a person's pod
// (model.Credential.PersonPod), about to make its person's decision, which decision names ("an
// answer", "a decline", "handing the ask to another person"): the pod's agent acts for its person
// but is not the person deciding. The person actor a handler acts as (actingPerson) carries no
// credential, so the routes that make a person's decision read it here. A request that never
// passed the caller gate is answered 500, and true. It answers false and writes nothing for every
// other request. recordAnswer, recordDecline and handAskOn call it before they read anything
// else, and putAskStateV2 before its no-op compare, so a pod's repeat of its person's own decision
// is refused too, never answered 200. On the /api/v1 routes of those decisions the route's caller
// rule (callerThePerson) refuses the pod's token first, before the body and its key are read.
// recordResolution makes its own check inside its transaction, since only the close of another
// session's approval request is the person's.
func (s *server) refusePersonPodDecision(w http.ResponseWriter, r *http.Request, decision string) bool {
	credential, ok := s.admittedCredential(w, r)
	if !ok {
		return true
	}
	if !credential.PersonPod {
		return false
	}
	writeError(w, r, apicode.PersonPodToken, personPodDecisionRefusal(decision+" is the person's own decision"))
	return true
}

// personPodDecisionRefusal is the words of the refusal of a person's pod's token about to make its
// person's decision, which why says, on either route of that decision (callerThePerson,
// refusePersonPodDecision).
func personPodDecisionRefusal(why string) string {
	return "this request's credential is a person's pod's token, which acts for its person but is not that person, and " +
		why + ": nothing was recorded"
}

func approveOnlyAnswerRefusal(approveOnly bool, kind string) error {
	if approveOnly && kind != "approval" {
		return errorf(apicode.ApproveOnlyToken,
			"this request's credential is an approve-only token, which answers an approval request and no other ask, and this ask is a %s: nothing was recorded", kind)
	}
	return nil
}
