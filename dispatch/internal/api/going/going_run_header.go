package going

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/internal/contracts"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func (s *Server) WithinGoingRun(handler http.HandlerFunc, keyed bool, keepsDecision func(r *http.Request, owner, key string) (bool, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		named := r.Header.Values(contracts.GoingRunHeader)
		if len(named) == 0 {
			handler(w, r)
			return
		}
		actor, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		refuse := func() {
			if !keyed {
				WriteGoingRequestNotFound(w, r)
				return
			}
			key, present, err := core.RequestKeyHeader(r)
			if !present || err != nil {
				WriteGoingRequestNotFound(w, r)
				return
			}
			login := core.RequestKeyLogin(actor, human)
			invocation, err := requestkit.ParseInvocation(r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			storageKey, found, err := requestkit.Of(s.Server).ResolveInvocationKey(ctx, login, invocation, key.Logical)
			if err != nil {
				key.Echo(w)
				s.WriteHandlerError(w, r, err)
				return
			}
			if !found {
				WriteGoingRequestNotFound(w, r)
				return
			}
			answers, failed := requestkit.Of(s.Server).LookUpRequestKeyAnswers(ctx, w, r, login, storageKey, key)
			if failed {
				return
			}
			if !answers && keepsDecision != nil {
				if answers, err = keepsDecision(r, login, storageKey); err != nil {
					key.Echo(w)
					s.WriteHandlerError(w, r, err)
					return
				}
			}
			if !answers {
				WriteGoingRequestNotFound(w, r)
				return
			}
			handler(w, r.WithContext(context.WithValue(ctx, requestkit.GoingRunRefusedKey{}, requestkit.GoingRunRefused{Login: login, Key: storageKey})))
		}
		run, ok := requestkit.GoingRunNamed(named)
		if !ok {
			refuse()
			return
		}
		author, live, err := (&Server{Server: s.Server}).ReadLiveGoingRun(ctx, run)
		if errors.Is(err, pgx.ErrNoRows) {
			refuse()
			return
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !live || !GoingRunIsTheCallers(author, actor) {
			refuse()
			return
		}
		handler(w, r.WithContext(store.WithRun(ctx, run)))
	}
}
