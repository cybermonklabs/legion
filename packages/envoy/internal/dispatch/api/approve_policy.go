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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
				return holdsFor(routing.AuthorityRule{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "state"}, Value: state}, decoded)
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
		kind, err := s.askKind(r.Context(), id)
		switch {
		case errors.Is(err, pgx.ErrNoRows) && route.Version == core.ApiV2:
			err = core.AskNotFoundV2(id)
		case err == nil:
			err = approveOnlyAnswerRefusal(true, kind)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) askKind(ctx context.Context, id string) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", pgx.ErrNoRows
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return "", err
	}
	if core.HidesID(ctx, id) {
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

func (s *server) refusePersonPodDecision(w http.ResponseWriter, r *http.Request, decision string) bool {
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return true
	}
	if !credential.PersonPod {
		return false
	}
	core.WriteError(w, r, apicode.PersonPodToken, core.PersonPodDecisionRefusal(decision+" is the person's own decision"))
	return true
}

func approveOnlyAnswerRefusal(approveOnly bool, kind string) error {
	if approveOnly && kind != "approval" {
		return core.Errorf(apicode.ApproveOnlyToken,
			"this request's credential is an approve-only token, which answers an approval request and no other ask, and this ask is a %s: nothing was recorded", kind)
	}
	return nil
}
