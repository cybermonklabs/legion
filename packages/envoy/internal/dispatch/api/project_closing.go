package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A switch of a project to private first closes it to developer boxes (access.StartClosing): the
// membership answer then says so. The closing state commits on its own, whatever the switch
// answers, so the broker reads it. A later transaction stamps its visibility. The switch
// completes only after that stamp is developerBoxSettle old and the broker counts no live
// developer-box tokens for the project. The owner's switch to public ends the closing state
// (access.SetVisibility).

// developerBoxSettle starts at the closing state's visibility stamp. One projectaccess.CacheTTL
// covers an open answer asked for just before the closing state became visible. A second gives
// margin for clock skew between the broker and the database and keeps the switch at least that
// long after closing_since, which the listener relies on (dispatch://INFRA-6179).
const developerBoxSettle = 60 * time.Second

// lockClosingForOwner takes the project's access-write lock and checks that by owns the project
// under that lock, refusing with 403 PROJECT_OWNER_REQUIRED otherwise.
func lockClosingForOwner(ctx context.Context, tx pgx.Tx, key string, by model.Actor) error {
	owner, err := access.LockForAccessWrite(ctx, tx, key, "", "")
	if err != nil {
		return err
	}
	return projectOwnerRequired(by, owner)
}

// switchToPrivate is project key's switch to private by its owner by. It is called outside any
// transaction, under the request's viewer. The first transaction starts the closing state if
// needed and commits. A project that is already private and no longer closing is returned as is.
// The second transaction records the closing state's visibility stamp if it has none.
//
// Only after the floor passes does the switch ask the broker for the count, with no transaction
// holding the project's lock. The count waits for stores that already hold the broker's project
// lock; a store that takes that lock later checks the age of its answers then. If the count is
// zero, the final transaction checks the owner again and completes the switch only if the
// closing state is still the one the first transaction read.
//
// It answers the access as the last transaction it committed left it, and the events each of them
// appended, alongside any refusal or other failure.
func (s *server) switchToPrivate(ctx context.Context, key string, by model.Actor) (model.ProjectAccess, []model.Event, error) {
	if s.deps.AgentSecrets == nil {
		return model.ProjectAccess{}, nil, errorf(apicode.DeveloperBoxTokensUnavailable,
			"this Dispatch names no secrets broker (DISPATCH_AGENT_SECRETS_URL), so nothing counts the developer-box tokens that list %s: nothing was changed", key)
	}
	pool, err := s.readyPool()
	if err != nil {
		return model.ProjectAccess{}, nil, err
	}
	var current model.ProjectAccess
	var committed []model.Event
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockClosingForOwner(ctx, tx, key, by); err != nil {
			return err
		}
		project, err := access.ReadClosing(ctx, tx, key)
		if err != nil {
			return err
		}
		current = project
		if current.ClosingSince != nil || current.Visibility == model.ProjectPrivate {
			return nil
		}
		written, started, err := access.StartClosing(ctx, tx, s.deps.Events, key, by)
		if err != nil {
			return err
		}
		current, committed = written, []model.Event{started}
		return nil
	})
	if err != nil {
		return model.ProjectAccess{}, nil, err
	}
	if current.ClosingSince == nil {
		return current, nil, nil
	}
	since := *current.ClosingSince
	if len(committed) > 0 {
		slog.Info("dispatch: a switch to private started the project's closing state", "project", key, "closing_since", since)
	}

	var seen, now time.Time
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockClosingForOwner(ctx, tx, key, by); err != nil {
			return err
		}
		var err error
		seen, now, err = access.StampClosingSeen(ctx, tx, key)
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.DeveloperBoxTokensLive, "the closing state of %s ended before the switch checked its age; switch again", key)
		}
		return err
	})
	if err != nil {
		return current, committed, err
	}
	earliest := seen.Add(developerBoxSettle)
	if now.Before(earliest) {
		return current, committed, errorf(apicode.DeveloperBoxTokensLive, "the switch to private for %s can complete no sooner than %s, and only once no developer-box token lists the project",
			key, earliest.UTC().Format(time.RFC3339Nano))
	}

	count, err := s.deps.AgentSecrets.DeveloperBoxTokens(ctx, key)
	if err != nil {
		slog.Warn("dispatch: the secrets broker did not answer the developer-box token count", "project", key, "error", err)
		return current, committed, errorf(apicode.DeveloperBoxTokensUnavailable,
			"the switch to private waits for the secrets broker's count of the developer-box tokens that list the project, and the broker did not answer it: %s stays closing, and a later switch completes it", key)
	}
	if count.Live > 0 {
		last := ""
		if count.LastExpiresAt != nil {
			last = ", the last expiring at " + count.LastExpiresAt.UTC().Format(time.RFC3339)
		}
		return current, committed, errorf(apicode.DeveloperBoxTokensLive, "the switch to private completes only once no developer-box token lists the project: %s has been closing since %s, the secrets broker counts %d live developer-box tokens that list it%s, and the switch completes once that count is 0 and no sooner than %s",
			key, since.UTC().Format(time.RFC3339), count.Live, last, earliest.UTC().Format(time.RFC3339))
	}

	var private model.ProjectAccess
	var completed model.Event
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockClosingForOwner(ctx, tx, key, by); err != nil {
			return err
		}
		latest, err := access.ReadClosing(ctx, tx, key)
		if err != nil {
			return err
		}
		if latest.ClosingSince == nil || !latest.ClosingSince.Equal(since) {
			return errorf(apicode.DeveloperBoxTokensLive, "the switch to private completes only once no developer-box token lists the project: the closing state of %s changed while the secrets broker counted its tokens; switch again", key)
		}
		private, completed, err = access.SetVisibility(ctx, tx, s.deps.Events, key, model.ProjectPrivate, by)
		return err
	})
	if err != nil {
		return current, committed, err
	}
	slog.Info("dispatch: a switch to private completed", "project", key, "closing_since", since)
	return private, append(committed, completed), nil
}

// answerSwitchToPrivate runs the switch outside the project access write's own transaction
// (putProjectAccessFrom, behind both versions' routes).
// It publishes every committed event even if the switch fails. It answers with the project's
// access on success and uses writeAccessError to answer a refusal or other error.
func (s *server) answerSwitchToPrivate(w http.ResponseWriter, r *http.Request, key string, by model.Actor) {
	ctx := r.Context()
	current, committed, err := s.switchToPrivate(ctx, key, by)
	s.publish(ctx, committed...)
	if err != nil {
		slog.Info("dispatch: a switch to private was refused", "project", key, "error", err)
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, current)
}
