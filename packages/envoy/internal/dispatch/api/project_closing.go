package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/privatebucket"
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

// readClosingForOwner takes project key's locks as an access write does (access.LockForAccessWrite)
// and answers its closing state (access.ReadClosing), or refuses with 403 PROJECT_OWNER_REQUIRED
// when by does not own the project under that lock.
func readClosingForOwner(ctx context.Context, tx pgx.Tx, key string, by model.Actor) (access.Closing, error) {
	owner, err := access.LockForAccessWrite(ctx, tx, key, "", "")
	if err != nil {
		return access.Closing{}, err
	}
	if err := projectOwnerRequired(by, owner); err != nil {
		return access.Closing{}, err
	}
	return access.ReadClosing(ctx, tx, key)
}

// switchToPrivate is project key's switch to private by its owner by. It is called outside any
// transaction, under the request's own viewer, and runs two of its own with the broker's count
// between them, so no transaction holds the project's lock while the broker is asked. Each ends
// through access.WriteWithBucket: the first writes the project's key to the bucket
// envoy_private_projects before it sets closing_since (access.StartClosing), and the second, the
// completed switch, keeps it.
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
// appended, alongside any refusal or other failure.
func (s *server) switchToPrivate(ctx context.Context, key string, by model.Actor) (model.ProjectAccess, []model.Event, error) {
	if s.deps.AgentSecrets == nil {
		return model.ProjectAccess{}, nil, errorf(http.StatusServiceUnavailable, "DEVELOPER_BOX_TOKENS_UNAVAILABLE",
			"this Dispatch names no secrets broker (DISPATCH_AGENT_SECRETS_URL), so nothing counts the developer-box tokens that list %s: nothing was changed", key)
	}
	pool, err := s.readyPool()
	if err != nil {
		return model.ProjectAccess{}, nil, err
	}
	var state access.Closing
	var committed []model.Event
	err = access.WriteWithBucket(ctx, pool.Begin, s.privateBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		var err error
		if state, err = readClosingForOwner(ctx, tx, key, by); err != nil {
			return err
		}
		if state.Access.ClosingSince != nil || state.Access.Visibility == model.ProjectPrivate {
			return nil
		}
		written, started, err := access.StartClosing(ctx, tx, bucket, s.deps.Events, key, by)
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
		slog.Warn("dispatch: the secrets broker did not answer the developer-box token count", "project", key, "error", err)
		return current, committed, errorf(http.StatusServiceUnavailable, "DEVELOPER_BOX_TOKENS_UNAVAILABLE",
			"the switch to private waits for the secrets broker's count of the developer-box tokens that list the project, and the broker did not answer it: %s stays closing, and a later switch completes it", key)
	}
	earliest := since.Add(developerBoxSettle)
	if count.Live > 0 || state.Now.Before(earliest) {
		last := ""
		if count.LastExpiresAt != nil {
			last = ", the last expiring at " + count.LastExpiresAt.UTC().Format(time.RFC3339)
		}
		return current, committed, errorf(http.StatusConflict, "DEVELOPER_BOX_TOKENS_LIVE", "the switch to private completes only once no developer-box token lists the project: %s has been closing since %s, the secrets broker counts %d live developer-box tokens that list it%s, and the switch completes once that count is 0 and no sooner than %s",
			key, since.UTC().Format(time.RFC3339), count.Live, last, earliest.UTC().Format(time.RFC3339))
	}

	var private model.ProjectAccess
	err = access.WriteWithBucket(ctx, pool.Begin, s.privateBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		latest, err := readClosingForOwner(ctx, tx, key, by)
		if err != nil {
			return err
		}
		if latest.Access.ClosingSince == nil || !latest.Access.ClosingSince.Equal(since) {
			return errorf(http.StatusConflict, "DEVELOPER_BOX_TOKENS_LIVE", "the switch to private completes only once no developer-box token lists the project: the closing state of %s changed while the secrets broker counted its tokens; switch again", key)
		}
		written, completed, err := access.SetVisibility(ctx, tx, bucket, s.deps.Events, key, model.ProjectPrivate, by)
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

// answerSwitchToPrivate runs the switch outside the project-access PATCH route's own transaction.
// It publishes every committed event even if the switch fails. It answers with the project's
// access on success and uses writeAccessError to answer a refusal or other error, the bucket's
// refusals among them, as the access routes answer them.
func (s *server) answerSwitchToPrivate(w http.ResponseWriter, r *http.Request, key string, by model.Actor) {
	ctx := r.Context()
	current, committed, err := s.switchToPrivate(ctx, key, by)
	s.publish(ctx, committed...)
	if err != nil {
		slog.Info("dispatch: a switch to private was refused", "project", key, "error", err)
		s.writeAccessError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, current)
}
