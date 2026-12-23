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
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	// The closure holds this copy rather than the parameter, which, held, would be moved to the
	// heap on every call.
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := decodedV2(r)
		if err := approveOnlyStateRefusal(resolvedCredential(r.Context()), &mounted, decoded); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func approveOnlyStateRefusal(credential *model.Credential, route *apiRoute, decoded *v2Request) error {
	if len(route.ApproveStates) == 0 {
		return nil
	}
	if decoded == nil {
		return fmt.Errorf("%s %s: the approve-only state gate holds no decoded request", route.Method, route.Pattern)
	}
	if credential == nil || !credential.ApproveOnly {
		return nil
	}
	if state, outside := decoded.stateOutside(route.ApproveStates); outside {
		return errorf(apicode.ApproveOnlyToken,
			"this request's credential is an approve-only token, which may send %s %s the state %s alone, and this request sends state %q: nothing ran",
			route.Method, route.Pattern, strings.Join(route.ApproveStates, " or "), state)
	}
	return nil
}
func (s *server) gateCredentialCreationStates(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if len(route.CreatesCredentialStates) == 0 {
		return next
	}
	// The closure holds this copy rather than the parameter, which, held, would be moved to the
	// heap on every call.
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, _ := decodedV2(r)
		if err := credentialCreationStateRefusal(resolvedCredential(r.Context()), &mounted, decoded); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func credentialCreationStateRefusal(credential *model.Credential, route *apiRoute, decoded *v2Request) error {
	if len(route.CreatesCredentialStates) == 0 || credential == nil || !credential.SignInApprove {
		return nil
	}
	if decoded == nil || !decoded.bodyRead {
		return fmt.Errorf("%s %s: the credential creation gate holds no decoded body", route.Method, route.Pattern)
	}
	if slices.ContainsFunc(route.CreatesCredentialStates, func(state string) bool {
		return authorityRule{Where: authorityWhere{In: partBody, Name: "state"}, Value: state}.holdsFor(decoded)
	}) {
		return credentialNeedsBrowserError()
	}
	return nil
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
	// The closure holds this copy rather than the parameter, which, held, would be moved to the
	// heap on every call.
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		credential := resolvedCredential(r.Context())
		if _, keyed, _ := requestKeyHeader(r); !keyed || credential == nil || !credential.ApproveOnly {
			next(w, r)
			return
		}
		caller, _, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		pool, err := s.readyPool()
		readable := false
		if err == nil {
			readable, err = s.approveOnlyAskAnswerRefusal(r.Context(), pool, caller, true, &mounted, r)
		}
		if err == nil && !readable {
			missing := error(pgx.ErrNoRows)
			if mounted.Version == apiV2 {
				missing = askNotFoundV2(r.PathValue("id"))
			}
			err = s.hiddenRowRefusal(r, missing)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) approveOnlyAskAnswerRefusal(ctx context.Context, q queryer, caller model.Actor, keyed bool, route *apiRoute, path pathValues) (readable bool, err error) {
	credential := caller.Credential
	if !route.ApproveApprovalAsks || !keyed || credential == nil || !credential.ApproveOnly {
		return true, nil
	}
	viewer, err := personViewer(ctx, q, caller)
	if err != nil {
		return false, err
	}
	id := path.PathValue("id")
	found, readable, err := readSightRow(ctx, q, projectPathAsk, path, viewer)
	if err != nil || !found || !readable {
		return false, err
	}
	if route.Version != apiV2 {
		if _, err := uuid.Parse(id); err != nil {
			return true, &apiError{code: apicode.AskIDInput, message: idPathProblem("ask")}
		}
	}
	kind, err := askKind(ctx, q, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows) && route.Version == apiV2:
		// The route's own 404, as the handler answers it. On /api/v1 writeHandlerError answers
		// pgx.ErrNoRows as the handler does.
		return true, askNotFoundV2(id)
	case err == nil:
		return true, approveOnlyAnswerRefusal(true, kind)
	}
	return true, err
}

func askKind(ctx context.Context, q queryer, id string) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", pgx.ErrNoRows
	}
	if hidesID(ctx, id) {
		return "", pgx.ErrNoRows
	}
	var kind string
	switch err := q.QueryRow(ctx, `select kind from asks where id = $1`, id).Scan(&kind); {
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

func personPodRequest(r *http.Request) bool {
	credential := resolvedCredential(r.Context())
	return credential != nil && credential.PersonPod
}

func personPodDecisionRefusal(pod bool, decision string) error {
	if !pod {
		return nil
	}
	return errorf(apicode.PersonPodToken, "%s", "this request's credential is a person's pod's token, which acts for its person but is not that person, and "+
		decision+" is the person's own decision: nothing was recorded")
}

func approveOnlyAnswerRefusal(approveOnly bool, kind string) error {
	if approveOnly && kind != "approval" {
		return errorf(apicode.ApproveOnlyToken,
			"this request's credential is an approve-only token, which answers an approval request and no other ask, and this ask is a %s: nothing was recorded", kind)
	}
	return nil
}
