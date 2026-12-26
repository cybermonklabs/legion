package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// withinGoingRun runs a write route's handler for the run of the command bar its request names in
// is put on the context for the key layer and the handler, as refuseChangedLogin does, so it is
// (requestKeyAnswersItself, the look refuseUploadToAClosedIssue takes for its refusal too) goes on
func (s *server) withinGoingRun(handler http.HandlerFunc, keyed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		named := r.Header.Values(contracts.GoingRunHeader)
		if len(named) == 0 {
			handler(w, r)
			return
		}
		actor, human, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		ctx := context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human})
		refuse := func() {
			if !keyed {
				writeGoingRequestNotFound(w, r)
				return
			}
			key, present, err := requestKeyHeader(r)
			if !present || err != nil {
				writeGoingRequestNotFound(w, r)
				return
			}
			login := requestKeyLogin(actor, human)
			invocation, err := parseInvocation(r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			storageKey, found, err := s.resolveInvocationKey(ctx, login, invocation, key.logical)
			if err != nil {
				key.echo(w)
				s.writeHandlerError(w, r, err)
				return
			}
			if !found {
				writeGoingRequestNotFound(w, r)
				return
			}
			answers, failed := s.lookUpRequestKeyAnswers(ctx, w, r, login, storageKey, key)
			if failed {
				return
			}
			if !answers {
				writeGoingRequestNotFound(w, r)
				return
			}
			handler(w, r.WithContext(context.WithValue(ctx, goingRunRefusedKey{}, goingRunRefused{login: login, key: storageKey})))
		}
		run, ok := goingRunNamed(named)
		if !ok {
			refuse()
			return
		}
		author, live, err := s.readLiveGoingRun(ctx, run)
		if errors.Is(err, pgx.ErrNoRows) {
			refuse()
			return
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !live || !goingRunIsTheCallers(author, actor) {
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
