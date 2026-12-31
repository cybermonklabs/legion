package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apigoing "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func authorizeKeyedBeforeRun(authorize func(http.ResponseWriter, *http.Request) bool, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, present, _ := core.RequestKeyHeader(r); present && !authorize(w, r) {
			return
		}
		handler(w, r)
	}
}

func (s *server) withinGoingRun(handler http.HandlerFunc, keyed bool) http.HandlerFunc {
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
				apigoing.WriteGoingRequestNotFound(w, r)
				return
			}
			key, present, err := core.RequestKeyHeader(r)
			if !present || err != nil {
				apigoing.WriteGoingRequestNotFound(w, r)
				return
			}
			login := core.RequestKeyLogin(actor, human)
			invocation, err := parseInvocation(r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			storageKey, found, err := s.resolveInvocationKey(ctx, login, invocation, key.Logical)
			if err != nil {
				key.Echo(w)
				s.WriteHandlerError(w, r, err)
				return
			}
			if !found {
				apigoing.WriteGoingRequestNotFound(w, r)
				return
			}
			answers, failed := s.lookUpRequestKeyAnswers(ctx, w, r, login, storageKey, key)
			if failed {
				return
			}
			if !answers {
				apigoing.WriteGoingRequestNotFound(w, r)
				return
			}
			handler(w, r.WithContext(context.WithValue(ctx, goingRunRefusedKey{}, goingRunRefused{login: login, key: storageKey})))
		}
		run, ok := goingRunNamed(named)
		if !ok {
			refuse()
			return
		}
		author, live, err := (&apigoing.Server{Server: s.Server}).ReadLiveGoingRun(ctx, run)
		if errors.Is(err, pgx.ErrNoRows) {
			refuse()
			return
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !live || !apigoing.GoingRunIsTheCallers(author, actor) {
			refuse()
			return
		}
		handler(w, r.WithContext(store.WithRun(ctx, run)))
	}
}

// withinGoingRun admits it and writeRequestFields digests it: the parsed uuid's own spelling, where
func goingRunNamed(named []string) (string, bool) {
	if len(named) != 1 {
		return "", false
	}
	parsed, err := uuid.Parse(named[0])
	if err != nil {
		return "", false
	}
	return parsed.String(), true
}

// goingRunRefused is a request whose run withinGoingRun refused and left to its Idempotency-Key,
// key, which login's key row held an answer for when withinGoingRun looked: the key layer answers
type goingRunRefused struct{ login, key string }

type goingRunRefusedKey struct{}
