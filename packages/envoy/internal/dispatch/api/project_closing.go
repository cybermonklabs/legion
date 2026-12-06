package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// Two projectaccess.CacheTTL periods on the database clock cover the public
// answer cache and clock drift. The floor starts only after the closing commit
// is visible, never at the transaction's start or before the bucket write.
const developerBoxSettle = 60 * time.Second

func lockClosingForOwner(ctx context.Context, tx pgx.Tx, key string, by model.Actor) error {
	owner, err := access.LockForAccessWrite(ctx, tx, key, "", "")
	if err != nil {
		return err
	}
	return projectOwnerRequired(by, owner)
}

// Start the closing through the owner's production path. GitHub is read before
// the transaction; StartClosing rechecks membership under the shared owner lock.
func (s *server) startClosing(ctx context.Context, key string, by model.Actor) (model.ProjectAccess, []model.Event, error) {
	pool, err := s.readyPool()
	if err != nil {
		return model.ProjectAccess{}, nil, err
	}
	for range 3 {
		ids := map[string]int64{}
		closed, err := access.ProjectClosed(ctx, pool, key)
		if err != nil {
			return model.ProjectAccess{}, nil, privacyProjectError(key, err)
		}
		if !closed {
			members, err := access.RepositoryMembers(ctx, pool, key)
			if err != nil {
				return model.ProjectAccess{}, nil, err
			}
			for _, name := range members {
				id, err := s.verifiedRepositoryID(ctx, name)
				if err != nil {
					return model.ProjectAccess{}, nil, err
				}
				ids[name] = id
			}
		}
		var current model.ProjectAccess
		var committed []model.Event
		err = access.WriteWithBucket(ctx, pool.Begin, s.deps.PrivateBucket, func(tx pgx.Tx, bucket *access.BucketWrite) error {
			if err := lockClosingForOwner(ctx, tx, key, by); err != nil {
				return err
			}
			current, err = access.ReadClosing(ctx, tx, key)
			if err != nil {
				return err
			}
			if current.ClosingSince != nil || current.Visibility == model.ProjectPrivate {
				return nil
			}
			var event model.Event
			current, event, err = access.StartClosing(ctx, tx, bucket, s.deps.Events, key, by, ids)
			if err == nil {
				committed = []model.Event{event}
			}
			return err
		})
		if errors.Is(err, access.ErrRepositoryMembersChanged) {
			continue
		}
		return current, committed, err
	}
	return model.ProjectAccess{}, nil, errorf(apicode.RepositoryIDUnavailable, "repository members of project %s changed during all three identity reads; try again", key)
}

func (s *server) switchToPrivate(ctx context.Context, key string, by model.Actor) (model.ProjectAccess, []model.Event, error) {
	if s.deps.AgentSecrets == nil {
		return model.ProjectAccess{}, nil, errorf(apicode.OutsideTokensUnavailable, "DISPATCH_AGENT_SECRETS_URL is not configured. No switch was started for project %s.", key)
	}
	current, committed, err := s.startClosing(ctx, key, by)
	if err != nil || current.ClosingSince == nil {
		return current, committed, err
	}
	completed, events, err := s.completeSwitch(ctx, key)
	if completed.Project != "" {
		current = completed
	}
	return current, append(committed, events...), err
}

func (s *server) missingClosingConfirmations(ctx context.Context, q access.Querier, key string, since time.Time, daemon, broker bool) ([]string, error) {
	fenced, err := access.FencedRepositories(ctx, q, key)
	if err != nil {
		return nil, err
	}
	names := access.RepositoryNames(fenced)
	required := []string{"session-watch", "store-fence", "scheduler", "scheduler-transcripts", "ctx-publish"}
	for stopper := range s.deps.ClosingConfirmers {
		if stopper != "ci-exchange" || len(names) > 0 {
			required = append(required, stopper)
		}
	}
	if len(names) > 0 {
		required = append(required, "ci-exchange")
	}
	if daemon {
		required = append(required, "daemon")
	}
	if broker {
		required = append(required, "broker")
	}
	slices.Sort(required)
	required = slices.Compact(required)
	rows, err := q.Query(ctx, `select stopper,repositories,resources from project_closing_confirmations where project_key=$1 and closing_since=$2`, key, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	confirmed := make(map[string]bool, len(required))
	for rows.Next() {
		var stopper string
		var repositories []string
		var resources *int32
		if err := rows.Scan(&stopper, &repositories, &resources); err != nil {
			return nil, err
		}
		if s.repositoryStopper(stopper) && (repositories == nil || !slices.Equal(names, repositories)) {
			continue
		}
		if countedClosingStopper(stopper) && resources == nil {
			continue
		}
		confirmed[stopper] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	missing := []string{}
	for _, stopper := range required {
		if !confirmed[stopper] || (stopper != "daemon" && stopper != "broker" && s.deps.ClosingConfirmers[stopper] == "") {
			missing = append(missing, stopper)
		}
	}
	return missing, nil
}

func missingClosingError(key string, missing []string) error {
	if len(missing) == 0 {
		return nil
	}
	return errorf(apicode.ClosingConfirmationsMissing, "project %s is waiting for closing confirmations: %s", key, strings.Join(missing, ", "))
}

// completeSwitch never starts a closing. Every network call is outside its
// transactions. A fence precedes the daemon check and count, and the final
// owner-locked transaction rechecks the generation and complete current set.
func (s *server) completeSwitch(ctx context.Context, key string) (model.ProjectAccess, []model.Event, error) {
	if s.deps.System == nil || s.deps.System.Pool == nil {
		return model.ProjectAccess{}, nil, errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	pool := s.deps.System.Pool
	var current model.ProjectAccess
	var since time.Time
	var blocked error
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := access.LockForAccessWrite(ctx, tx, key, "", ""); err != nil {
			return privacyProjectError(key, err)
		}
		var err error
		current, err = access.ReadClosing(ctx, tx, key)
		if err != nil {
			return err
		}
		if current.ClosingSince == nil {
			return nil
		}
		since = *current.ClosingSince
		seen, now, err := access.StampClosingSeen(ctx, tx, key)
		if err != nil {
			return err
		}
		if now.Before(seen.Add(developerBoxSettle)) {
			blocked = errorf(apicode.OutsideTokensLive, "the switch to private for %s can complete no sooner than %s", key, seen.Add(developerBoxSettle).UTC().Format(time.RFC3339Nano))
			return nil
		}
		missing, err := s.missingClosingConfirmations(ctx, tx, key, since, false, false)
		if err != nil {
			return err
		}
		blocked = missingClosingError(key, missing)
		return nil
	})
	if err == nil {
		err = blocked
	}
	if err != nil || current.ClosingSince == nil {
		return current, nil, err
	}
	if s.deps.AgentSecrets == nil {
		return current, nil, errorf(apicode.OutsideTokensUnavailable, "this Dispatch names no secrets broker; project %s stays closing", key)
	}
	fence, err := s.deps.AgentSecrets.FenceClosing(ctx, key, since)
	if err != nil {
		var brokerErr *cipher.Error
		if errors.As(err, &brokerErr) && brokerErr.Status == http.StatusConflict && brokerErr.Code == "PROJECT_STATE_UNREAD" {
			return current, nil, errorf(apicode.BrokerReadsNoProjectState, "the secrets broker reads no project state; project %s stays closing", key)
		}
		return current, nil, closingBrokerUnavailable(key, err)
	}
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := access.LockForAccessWrite(ctx, tx, key, "", ""); err != nil {
			return err
		}
		var latest *time.Time
		if err := tx.QueryRow(ctx, `select closing_since from projects where key=$1`, key).Scan(&latest); err != nil {
			return err
		}
		if latest == nil || !latest.Equal(since) {
			return errorf(apicode.OutsideTokensLive, "the closing state of %s changed while the broker fenced it; switch again", key)
		}
		_, err := tx.Exec(ctx, `insert into project_closing_confirmations(project_key,stopper,closing_since,confirmed_by)
			values($1,'broker',$2,'dispatch') on conflict(project_key,stopper) do update set
			closing_since=excluded.closing_since,confirmed_at=statement_timestamp(),confirmed_by=excluded.confirmed_by`, key, since)
		return err
	})
	if err != nil {
		return current, nil, err
	}
	if fence.DaemonListed {
		missing, err := s.missingClosingConfirmations(ctx, pool, key, since, true, true)
		if err != nil {
			return current, nil, err
		}
		if err = missingClosingError(key, missing); err != nil {
			return current, nil, err
		}
	}
	count, err := s.deps.AgentSecrets.OutsideTokens(ctx, key)
	if err != nil {
		return current, nil, closingBrokerUnavailable(key, err)
	}
	if count.Live > 0 {
		last := ""
		if count.LastExpiresAt != nil {
			last = ", last expiry " + count.LastExpiresAt.UTC().Format(time.RFC3339)
		}
		return current, nil, errorf(apicode.OutsideTokensLive, "project %s stays closing: the broker counts %d live outside tokens%s", key, count.Live, last)
	}
	var completed []model.Event
	err = access.WriteWithBucket(ctx, pool.Begin, s.deps.PrivateBucket, func(tx pgx.Tx, bucket *access.BucketWrite) error {
		owner, err := access.LockForAccessWrite(ctx, tx, key, "", "")
		if err != nil {
			return err
		}
		latest, err := access.ReadClosing(ctx, tx, key)
		if err != nil {
			return err
		}
		if latest.ClosingSince == nil && latest.Visibility == model.ProjectPrivate {
			current = latest
			return nil
		}
		if latest.ClosingSince == nil || !latest.ClosingSince.Equal(since) {
			return errorf(apicode.OutsideTokensLive, "the closing state of %s changed while the broker counted its tokens; switch again", key)
		}
		missing, err := s.missingClosingConfirmations(ctx, tx, key, since, fence.DaemonListed, true)
		if err != nil {
			return err
		}
		if err = missingClosingError(key, missing); err != nil {
			return err
		}
		if owner == nil {
			return errorf(apicode.ProjectOwnerRequired, "project %s has no owner to record its completed switch", key)
		}
		var event model.Event
		current, event, err = access.SetVisibility(ctx, tx, bucket, s.deps.Events, key, model.ProjectPrivate, model.Actor{Kind: "user", ID: *owner})
		if err == nil {
			completed = []model.Event{event}
		}
		return err
	})
	return current, completed, repositoryJoinNotReady(err)
}

func closingBrokerUnavailable(key string, err error) *apiError {
	refusal := errorf(apicode.OutsideTokensUnavailable, "the broker did not answer the closing fence or outside token count; project %s stays closing", key)
	refusal.retryAfter = countUnansweredWait(err, time.Now())
	return refusal
}

func (s *server) tryCompleteSwitch(ctx context.Context, key string) {
	_, committed, err := s.completeSwitch(ctx, key)
	s.publish(ctx, committed...)
	var refusal *apiError
	if err != nil && !errors.As(err, &refusal) && ctx.Err() == nil {
		slog.Warn("dispatch: closing completion failed", "project", key, "error", err)
	}
}

func (s *server) completeClosingSwitchesEvery(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		rows, err := s.deps.System.Pool.Query(ctx, `select key from projects where closing_since is not null order by key collate "C"`)
		if err == nil {
			keys := []string{}
			for rows.Next() {
				var key string
				if err = rows.Scan(&key); err != nil {
					break
				}
				keys = append(keys, key)
			}
			rows.Close()
			if err == nil {
				err = rows.Err()
			}
			if err == nil {
				for _, key := range keys {
					s.tryCompleteSwitch(ctx, key)
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			slog.Warn("dispatch: read closing projects for completion", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// countUnansweredWait is the Retry-After, in whole seconds, of the switch's 503 for a count or
// fence the broker did not answer (cipher.Client.OutsideTokens or FenceClosing): the wait the
// broker's own 503 named (cipher.Error.RetryAfter, as serverwait.Read reads it at now), rounded up
// to whole seconds, as the broker answers while it cannot read the key set of the issuer of
// Dispatch's own account token (ISSUER_UNAVAILABLE), so the owner's next switch comes no sooner
// than the broker asked; 0, no Retry-After, for every other failure, a 503 that names no wait
// among them.
func countUnansweredWait(err error, now time.Time) int {
	var brokerErr *cipher.Error
	if !errors.As(err, &brokerErr) || brokerErr.Status != http.StatusServiceUnavailable {
		return 0
	}
	if wait, _ := serverwait.Read(http.Header{"Retry-After": {brokerErr.RetryAfter}}, now); wait > 0 {
		return ratelimit.RetryAfterSeconds(wait)
	}
	return 0
}

func (s *server) answerSwitchToPrivate(w http.ResponseWriter, r *http.Request, key string, by model.Actor) {
	current, committed, err := s.switchToPrivate(r.Context(), key, by)
	s.publish(r.Context(), committed...)
	if err != nil {
		s.writeAccessError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, current)
}

// RunClosingCompletions uses the same dependencies as the registered production
// routes. Its system-work context has the process lifetime, not a request's.
func RunClosingCompletions(ctx context.Context, deps Deps) {
	if deps.System == nil || deps.System.Pool == nil {
		return
	}
	s := &server{deps: deps}
	s.completeClosingSwitchesEvery(ctx)
}
