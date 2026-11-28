package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A switch of a project to private first closes it to developer boxes (access.StartClosing): the
// membership answer then says so, and the secrets broker mints and renews no developer-box token
// that lists it. The closing state commits on its own, whatever the switch answers, so the broker
// reads it. The switch completes only once the broker counts no developer-box token of the
// project live and the closing state is developerBoxSettle old; until then it is refused, and a
// later switch of the owner's completes it. The owner's switch to public ends the closing state
// (access.SetVisibility).

// developerBoxSettle is how long after the closing state began a switch to private first trusts
// the broker's count of 0: twice projectaccess.CacheTTL (30 s), once for the broker's cache of
// Dispatch's answer and once for the fence that stores a developer-box token only while the answer
// it rests on is younger than that. It is measured on the database's clock, against closing_since.
const developerBoxSettle = 60 * time.Second

var (
	// errDeveloperBoxTokensLive is a switch to private while the broker may still hold a
	// developer-box token that lists the project: 409 DEVELOPER_BOX_TOKENS_LIVE.
	errDeveloperBoxTokensLive = errors.New("the switch to private completes only once no developer-box token lists the project")
	// errDeveloperBoxTokensUnavailable is a switch to private whose count of the broker's
	// developer-box tokens could not be read: 503 DEVELOPER_BOX_TOKENS_UNAVAILABLE.
	errDeveloperBoxTokensUnavailable = errors.New("the switch to private waits for the secrets broker's count of the developer-box tokens that list the project")
	// errProjectOwnerRequired is a switch to private by anyone but the project's owner: 403
	// PROJECT_OWNER_REQUIRED.
	errProjectOwnerRequired = errors.New("only the project's owner switches it to private")
)

// readClosingForOwner takes project key's locks as an access write does (access.LockForAccessWrite)
// and answers its closing state (access.ReadClosing), or errProjectOwnerRequired when by does not
// own the project under that lock.
func readClosingForOwner(ctx context.Context, tx pgx.Tx, key string, by model.Actor) (access.Closing, error) {
	owner, err := access.LockForAccessWrite(ctx, tx, key, "", "")
	if err != nil {
		return access.Closing{}, err
	}
	if owner == nil {
		return access.Closing{}, fmt.Errorf("%w: %s has no owner", errProjectOwnerRequired, key)
	}
	if *owner != by.ID {
		return access.Closing{}, fmt.Errorf("%w: ask its owner, %s", errProjectOwnerRequired, *owner)
	}
	return access.ReadClosing(ctx, tx, key)
}

// switchToPrivate is project key's switch to private by its owner by. It is called outside any
// transaction, under the request's own viewer, and runs two of its own with the broker's count
// between them, so no transaction holds the project's lock while the broker is asked.
//
// The first starts the closing state where the project is in none, and commits. A project that
// is private already, and closing no more, is answered as it is. The broker is then asked how
// many live developer-box tokens list the project. The switch goes on only when it counts 0 and
// the first transaction's database time is developerBoxSettle or more past closing_since, so the
// count was read after every token the broker may store on an answer from before the closing
// state. The second transaction checks the owner again, and completes the switch
// (access.SetVisibility) only while the closing state is still the one the first read, so a
// switch to public and a new start in between are not taken for it.
//
// It answers the access as the last transaction it committed left it, and the events each of them
// appended, beside the refusal, which is errDeveloperBoxTokensLive,
// errDeveloperBoxTokensUnavailable or errProjectOwnerRequired, or any other failure as it is.
func (s *server) switchToPrivate(ctx context.Context, key string, by model.Actor) (model.ProjectAccess, []model.Event, error) {
	if s.deps.AgentSecrets == nil {
		return model.ProjectAccess{}, nil, fmt.Errorf("%w: this Dispatch names no secrets broker", errDeveloperBoxTokensUnavailable)
	}
	pool, err := s.readyPool()
	if err != nil {
		return model.ProjectAccess{}, nil, err
	}
	var state access.Closing
	var committed []model.Event
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if state, err = readClosingForOwner(ctx, tx, key, by); err != nil {
			return err
		}
		if state.Access.ClosingSince != nil || state.Access.Visibility == model.ProjectPrivate {
			return nil
		}
		written, started, err := access.StartClosing(ctx, tx, s.deps.Events, key, by)
		if err != nil {
			return err
		}
		state.Access, committed = written, []model.Event{started}
		return nil
	})
	if err != nil {
		return model.ProjectAccess{}, nil, err
	}
	current := state.Access
	if current.ClosingSince == nil {
		return current, nil, nil
	}
	since := *current.ClosingSince
	if len(committed) > 0 {
		slog.Info("dispatch: a switch to private started the project's closing state", "project", key, "closing_since", since)
	}

	count, err := s.deps.AgentSecrets.DeveloperBoxTokens(ctx, key)
	if err != nil {
		return current, committed, fmt.Errorf("%w: %s: %w", errDeveloperBoxTokensUnavailable, key, err)
	}
	earliest := since.Add(developerBoxSettle)
	if count.Live > 0 || state.Now.Before(earliest) {
		last := ""
		if count.LastExpiresAt != nil {
			last = ", the last expiring at " + count.LastExpiresAt.UTC().Format(time.RFC3339)
		}
		return current, committed, fmt.Errorf("%w: %s has been closing since %s, the secrets broker counts %d live developer-box tokens that list it%s, and the switch completes once that count is 0 and no sooner than %s",
			errDeveloperBoxTokensLive, key, since.UTC().Format(time.RFC3339), count.Live, last, earliest.UTC().Format(time.RFC3339))
	}

	var private model.ProjectAccess
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		latest, err := readClosingForOwner(ctx, tx, key, by)
		if err != nil {
			return err
		}
		if latest.Access.ClosingSince == nil || !latest.Access.ClosingSince.Equal(since) {
			return fmt.Errorf("%w: the closing state of %s changed while the secrets broker counted its tokens; switch again", errDeveloperBoxTokensLive, key)
		}
		written, completed, err := access.SetVisibility(ctx, tx, s.deps.Events, key, model.ProjectPrivate, by)
		if err != nil {
			return err
		}
		private, committed = written, append(committed, completed)
		return nil
	})
	if err != nil {
		return current, committed, err
	}
	slog.Info("dispatch: a switch to private completed", "project", key, "closing_since", since)
	return private, committed, nil
}

// answerSwitchToPrivate is the switch path the project-access PATCH route calls for
// `visibility: "private"` once that route takes private, outside the route's own transaction:
// it runs switchToPrivate for by, publishes every event it committed, refused or not, and answers
// 200 with the project's access, or the refusal: 409 DEVELOPER_BOX_TOKENS_LIVE, 503
// DEVELOPER_BOX_TOKENS_UNAVAILABLE, 403 PROJECT_OWNER_REQUIRED or 404 PROJECT_NOT_FOUND. A 503's
// message names no cause of the broker's, which can carry its address.
func (s *server) answerSwitchToPrivate(w http.ResponseWriter, r *http.Request, key string, by model.Actor) {
	ctx := r.Context()
	current, committed, err := s.switchToPrivate(ctx, key, by)
	s.publish(ctx, committed...)
	if err != nil {
		slog.Info("dispatch: a switch to private was refused", "project", key, "error", err)
	}
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, current)
	case errors.Is(err, errDeveloperBoxTokensLive):
		writeError(w, "DEVELOPER_BOX_TOKENS_LIVE", http.StatusConflict, err.Error())
	case errors.Is(err, errDeveloperBoxTokensUnavailable) && s.deps.AgentSecrets == nil:
		writeError(w, "DEVELOPER_BOX_TOKENS_UNAVAILABLE", http.StatusServiceUnavailable,
			"this Dispatch names no secrets broker (DISPATCH_AGENT_SECRETS_URL), so nothing counts the developer-box tokens that list "+key+": nothing was changed")
	case errors.Is(err, errDeveloperBoxTokensUnavailable):
		writeError(w, "DEVELOPER_BOX_TOKENS_UNAVAILABLE", http.StatusServiceUnavailable,
			errDeveloperBoxTokensUnavailable.Error()+", and the broker did not answer it: "+key+" stays closing, and a later switch completes it")
	case errors.Is(err, errProjectOwnerRequired):
		writeError(w, "PROJECT_OWNER_REQUIRED", http.StatusForbidden, err.Error())
	case errors.Is(err, access.ErrProjectNotFound):
		writeError(w, "PROJECT_NOT_FOUND", http.StatusNotFound, err.Error())
	default:
		s.writeHandlerError(w, err)
	}
}
