package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"maps"
	"net/url"
	"slices"
)

func (s *Server) RecheckBrokerWriter(r *http.Request, prior model.Actor) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return nil
	}
	if s.Deps.BrokerTokens == nil || prior.Credential == nil {
		return core.ErrNoBrokerConfigured()
	}
	defer core.AuthTimeOf(r.Context()).Span()()
	return s.AskCredential(r, func() error {
		caller, err := s.Deps.BrokerTokens.RecheckCurrent(r.Context(), r, prior.Credential.KeyThumbprint)
		if err != nil {
			return s.VerifyRefusal(r, err)
		}
		if err := core.RequireSameBrokerActor(caller, prior); err != nil {
			return err
		}
		return core.CheckBrokerSessionAssignment(store.WithSystemWork(r.Context()), s.Deps.Store.Pool, caller)
	})
}

// HoldJudgeToQueries refuses a request of the Dispatch judge whose query is none of admission's
// Queries beside its Varies, or is one that decode refuses. decode is the route's own /api/v2 decoder, so the query
// is judged as the handler reads it.
func (s *Server) HoldJudgeToQueries(admission *routing.JudgeAdmission, decode func(*http.Request) (*http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !core.JudgeCalls(r.Context()) {
			next(w, r)
			return
		}
		timed := core.AuthTimeOf(r.Context())
		timed.Start()
		_, unread := url.ParseQuery(r.URL.RawQuery)
		decoded, err := decode(r)
		admitted := unread == nil && err == nil && judgeMaySend(admission, V2QueryValues(decoded))
		timed.Stop()
		if !admitted {
			core.NoteLimitedCaller(r)
			s.WriteHandlerError(w, r, core.JudgeRefusal())
			return
		}
		next(w, r)
	}
}

func judgeMaySend(admission *routing.JudgeAdmission, sent url.Values) bool {
	rest := maps.Clone(sent)
	if key := admission.Varies; key != "" {
		if values := rest[key]; len(values) != 1 || values[0] == "" {
			return false
		}
		delete(rest, key)
	}
	return slices.ContainsFunc(admission.Queries, func(query url.Values) bool {
		return maps.EqualFunc(query, rest, slices.Equal)
	})
}
