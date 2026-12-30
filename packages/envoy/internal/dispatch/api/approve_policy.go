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
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func approveOnlyRefusalFor(routes []core.ApiRoute) string {
	var v1, v2 []string
	for _, route := range routes {
		if !route.ApproveOnly || route.TestHook {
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
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		credential, ok := s.AdmittedCredential(w, r)
		if !ok {
			return
		}
		decoded, _ := core.DecodedV2(r)
		if err := approveOnlyStateRefusal(credential, &mounted, decoded); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func approveOnlyStateRefusal(credential *model.Credential, route *core.ApiRoute, decoded *core.V2Request) error {
	if len(route.ApproveStates) == 0 {
		return nil
	}
	if decoded == nil {
		return fmt.Errorf("%s %s: the approve-only state gate holds no decoded request", route.Method, route.Pattern)
	}
	if credential == nil || !credential.ApproveOnly {
		return nil
	}
	if state, outside := decoded.StateOutside(route.ApproveStates); outside {
		return core.Errorf(apicode.ApproveOnlyToken,
			"this request's credential is an approve-only token, which may send %s %s the state %s alone, and this request sends state %q: nothing ran",
			route.Method, route.Pattern, strings.Join(route.ApproveStates, " or "), state)
	}
	return nil
}

func (s *server) gateCredentialCreationStates(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	if len(route.CreatesCredentialStates) == 0 {
		return next
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		credential, ok := s.AdmittedCredential(w, r)
		if !ok {
			return
		}
		decoded, _ := core.DecodedV2(r)
		if err := credentialCreationStateRefusal(credential, &mounted, decoded); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func credentialCreationStateRefusal(credential *model.Credential, route *core.ApiRoute, decoded *core.V2Request) error {
	if len(route.CreatesCredentialStates) == 0 || credential == nil || !credential.SignInApprove {
		return nil
	}
	if decoded == nil || !decoded.BodyRead {
		return fmt.Errorf("%s %s: the credential creation gate holds no decoded body", route.Method, route.Pattern)
	}
	if slices.ContainsFunc(route.CreatesCredentialStates, func(state string) bool {
		return holdsFor(core.AuthorityRuleForAPI{Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: state}, decoded)
	}) {
		return core.CredentialNeedsBrowserError()
	}
	return nil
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
		kind, err := askKind(r.Context(), s.Deps.Store.Pool, id)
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

func askKind(ctx context.Context, q core.Queryer, id string) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", pgx.ErrNoRows
	}
	if core.HidesID(ctx, id) {
		return "", pgx.ErrNoRows
	}
	defer core.AuthTimeOf(ctx).Span()()
	var kind string
	switch err := q.QueryRow(ctx, `select kind from asks where id = $1`, id).Scan(&kind); {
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
	if err := personPodRefusal(credential, decision); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	return false
}

func personPodRefusal(credential *model.Credential, decision string) error {
	if credential == nil || !credential.PersonPod {
		return nil
	}
	return core.Errorf(apicode.PersonPodToken, "%s", core.PersonPodDecisionRefusal(decision+" is the person's own decision"))
}

func approveOnlyAnswerRefusal(approveOnly bool, kind string) error {
	if approveOnly && kind != "approval" {
		return core.Errorf(apicode.ApproveOnlyToken,
			"this request's credential is an approve-only token, which answers an approval request and no other ask, and this ask is a %s: nothing was recorded", kind)
	}
	return nil
}
