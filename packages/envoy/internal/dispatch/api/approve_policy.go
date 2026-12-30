package api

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func approveOnlyRefusalFor(routes []core.ApiRoute) string {
	var v1, v2 []string
	for _, route := range routes {
		if !route.ApproveOnly {
			continue
		}
		name := route.Method + " " + route.Pattern
		if route.Version == core.ApiV1 {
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

func (s *server) gateApproveOnlyStates(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if len(route.ApproveStates) == 0 {
		return next
	}
	method, pattern, states := route.Method, route.Pattern, route.ApproveStates
	return func(w http.ResponseWriter, r *http.Request) {
		decoded, ok := core.DecodedV2(r)
		if !ok {
			s.WriteHandlerError(w, r, fmt.Errorf("%s %s: the approve-only state gate holds no decoded request", method, pattern))
			return
		}
		credential, ok := s.AdmittedCredential(w, r)
		if !ok {
			return
		}
		if credential.ApproveOnly {
			if state, outside := decoded.StateOutside(states); outside {
				core.WriteError(w, r, apicode.ApproveOnlyToken, fmt.Sprintf(
					"this request's credential is an approve-only token, which may send %s %s the state %s alone, and this request sends state %q: nothing ran",
					method, pattern, strings.Join(states, " or "), state))
				return
			}
		}
		next(w, r)
	}
}

func (s *server) gateCredentialCreationStates(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if len(route.CreatesCredentialStates) == 0 {
		return next
	}
	method, pattern, states := route.Method, route.Pattern, route.CreatesCredentialStates
	return func(w http.ResponseWriter, r *http.Request) {
		credential, ok := s.AdmittedCredential(w, r)
		if !ok {
			return
		}
		if credential.SignInApprove {
			decoded, ok := core.DecodedV2(r)
			if !ok || !decoded.BodyRead {
				s.WriteHandlerError(w, r, fmt.Errorf("%s %s: the credential creation gate holds no decoded body", method, pattern))
				return
			}
			if slices.ContainsFunc(states, func(state string) bool {
				return holdsFor(core.AuthorityRuleForAPI{Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: state}, decoded)
			}) {
				writeCredentialNeedsBrowser(w, r)
				return
			}
		}
		next(w, r)
	}
}

func (s *server) gateApproveOnlyAskAnswer(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if !route.ApproveApprovalAsks {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, keyed, _ := core.RequestKeyHeader(r); !keyed {
			next(w, r)
			return
		}
		credential, ok := s.AdmittedCredential(w, r)
		if !ok {
			return
		}
		if !credential.ApproveOnly {
			next(w, r)
			return
		}
		id := r.PathValue("id")
		if route.Version != core.ApiV2 && !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
			return
		}
		if !s.RequireCallerReads(w, r, route.HidesRow(id), route.ProjectOf) {
			return
		}
		facts, err := s.askFacts(r.Context(), id)
		switch {
		case errors.Is(err, pgx.ErrNoRows) && route.Version == core.ApiV2:
			err = askroutes.NoAsk(id)
		case err == nil:
			err = asking.RefuseApproveOnly(facts.Kind)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) askFacts(ctx context.Context, id string) (asks.Facts, error) {
	if _, err := uuid.Parse(id); err != nil {
		return asks.Facts{}, pgx.ErrNoRows
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return asks.Facts{}, err
	}
	return asks.FactsUnchecked(ctx, pool, id)
}
