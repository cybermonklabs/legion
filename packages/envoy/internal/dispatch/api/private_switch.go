package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PrivateSwitches is what this process knows of the projects that go private.
type PrivateSwitches interface {
	Compared() bool
	Missing(project string, revision int64, sinceClick time.Duration) []string
}

// RowRules answers, inside the transaction that makes a project private and before it locks the
// project, why the database's row rules do not hide that project's rows: an empty refusal means
// they do.
type RowRules func(ctx context.Context, tx pgx.Tx) (refusal string, err error)

const (
	restrictionLock     = `select pg_advisory_xact_lock(hashtext('dispatch-privacy-answer'), 0)`
	restrictionLockWait = 2 * time.Second
)

const rowRulesOff = "a project cannot be made private while this Dispatch's row rules are off"

func (s *server) beginPrivate(ctx context.Context, tx pgx.Tx) error {
	if err := s.tryRestrictionLock(ctx, tx); err != nil {
		return err
	}
	if s.deps.RowRules == nil {
		return errorf(apicode.PrivateSwitchRowRules, rowRulesOff)
	}
	refusal, err := s.deps.RowRules(ctx, tx)
	if err != nil {
		return fmt.Errorf("read the row rules before a switch to private: %w", err)
	}
	if refusal != "" {
		return errorf(apicode.PrivateSwitchRowRules, "%s", refusal)
	}
	return nil
}

func (s *server) tryRestrictionLock(ctx context.Context, tx pgx.Tx) error {
	attempt, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the wait for the restriction's lock: %w", err)
	}
	taken, err := takeRestrictionLock(ctx, attempt)
	if err == nil && taken {
		return attempt.Commit(ctx)
	}
	if ended := attempt.Rollback(ctx); err != nil || ended != nil {
		return errors.Join(err, ended)
	}
	s.log().Warn("dispatch: a switch to private goes on without the restriction's lock, which another transaction holds",
		"waited", restrictionLockWait)
	return nil
}

func takeRestrictionLock(ctx context.Context, tx pgx.Tx) (bool, error) {
	var before, bounded string
	if err := tx.QueryRow(ctx, boundLockWait, restrictionLockWait.Milliseconds()).Scan(&before, &bounded); err != nil {
		return false, fmt.Errorf("bound the wait for the restriction's lock: %w", err)
	}
	err := store.ExecLockWait(ctx, tx, restrictionLock)
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("take the restriction's lock: %w", err)
	}
	if _, err := tx.Exec(ctx, restoreLockWait, before); err != nil {
		return false, fmt.Errorf("restore lock_timeout after the restriction's lock: %w", err)
	}
	return true, nil
}

func refuseSharedSlackChannel(ctx context.Context, tx pgx.Tx, key string) error {
	if err := access.LockSlackChannels(ctx, tx); err != nil {
		return err
	}
	record, err := access.ReadProject(ctx, tx, key, access.VisibilityArgument(*model.ServerViewer))
	if err != nil {
		return err
	}
	channel, _, err := access.SharedSlackChannel(ctx, tx, key, record.SlackChannels)
	if err != nil || channel == "" {
		return err
	}
	return errorf(apicode.PrivateSwitchSlackChannel, "the Slack channel %s belongs to another private project", channel)
}

func (s *server) privateSwitchesCompared() bool {
	return s.deps.PrivateSwitches != nil && s.deps.PrivateSwitches.Compared()
}

func (s *server) closingOf(ctx context.Context, q store.Queryer, record model.ProjectAccess, compared bool) (*model.ProjectClosing, error) {
	if record.Visibility != model.ProjectPrivate {
		return nil, nil
	}
	closing := &model.ProjectClosing{Missing: []string{}}
	var revision int64
	var state string
	var sinceClick float64
	err := q.QueryRow(ctx, `
		select newest.revision, newest.state, clicked.at, coalesce(extract(epoch from clock_timestamp() - clicked.at), 0)::float8
		from (`+latestPrivacyPreparation+`) newest
		cross join lateral (select case when newest.state <> 'cancelled' then coalesce(
			(select asked_at from project_privacy_preparations
				where project_key = $1 and state = 'preparing' order by revision desc limit 1),
			newest.asked_at) end as at) clicked`, record.Project).Scan(&revision, &state, &closing.ClickedAt, &sinceClick)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the switch of project %s: %w", record.Project, err)
	}
	if state == "committed" {
		if compared {
			return nil, nil
		}
		closing.Missing = []string{"Envoy"}
		return closing, nil
	}
	if s.deps.PrivateSwitches != nil {
		closing.Missing = append(closing.Missing, s.deps.PrivateSwitches.Missing(record.Project, revision, time.Duration(sinceClick*float64(time.Second)))...)
	}
	return closing, nil
}
