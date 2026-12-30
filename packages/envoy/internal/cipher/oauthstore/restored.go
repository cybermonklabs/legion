package oauthstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// RestoredEnds is how many rights of each kind EndRestored ended.
type RestoredEnds struct {
	Tokens        int
	DeviceCodes   int
	PodSessions   int
	PaneSessions  int
	ActorBindings int
	ResultGrants  int
}

// EndRestored ends every token, begun machine login, registration, actor's binding and result grant, in the
// transaction that ctx carries. Its caller has locked each of their tables.
func (s *Store) EndRestored(ctx context.Context) (RestoredEnds, error) {
	tx, err := txOf(ctx)
	if err != nil {
		return RestoredEnds{}, err
	}
	var ended RestoredEnds
	for _, step := range []struct {
		what string
		end  func(ctx context.Context, tx pgx.Tx) (int, error)
		into *int
	}{
		{"tokens", endAllTokens, &ended.Tokens},
		{"begun machine logins", s.endAllDeviceCodes, &ended.DeviceCodes},
		{"pod registrations", endAllPodSessions, &ended.PodSessions},
		{"pane registrations", s.endAllPaneSessions, &ended.PaneSessions},
		{"actor bindings", endAllActorBindings, &ended.ActorBindings},
		{"result grants", deleteAllResultGrants, &ended.ResultGrants},
	} {
		if *step.into, err = step.end(ctx, tx.tx); err != nil {
			return RestoredEnds{}, fmt.Errorf("oauthstore: end the %s: %w", step.what, err)
		}
	}
	return ended, nil
}

func endAllTokens(ctx context.Context, tx pgx.Tx) (int, error) {
	ended := 0
	for _, table := range []string{"oauth_refresh_tokens", "oauth_access_tokens", "oauth_narrowed_access_tokens"} {
		tag, err := tx.Exec(ctx, `update `+table+` set active = false where active`)
		if err != nil {
			return 0, err
		}
		ended += int(tag.RowsAffected())
	}
	return ended, nil
}

func (s *Store) endAllDeviceCodes(ctx context.Context, tx pgx.Tx) (int, error) {
	rows, err := tx.Query(ctx, `select signature from oauth_device_codes where status <> $1`, deviceInvalidated)
	if err != nil {
		return 0, err
	}
	signatures, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, signature := range signatures {
		if err := s.InvalidateDeviceCodeSession(ctx, signature); err != nil {
			return 0, err
		}
	}
	return len(signatures), nil
}

func endAllPodSessions(ctx context.Context, tx pgx.Tx) (int, error) {
	rows, err := tx.Query(ctx, `select registrar, array_agg(distinct session), count(*) from oauth_pod_sessions
		where registrar is not null and expires_at > now() and released_at is null group by registrar`)
	if err != nil {
		return 0, err
	}
	type registrar struct {
		Name     string
		Sessions []string
		Live     int
	}
	registrars, err := pgx.CollectRows(rows, pgx.RowToStructByPos[registrar])
	if err != nil {
		return 0, err
	}
	ended := 0
	for _, r := range registrars {
		if err := releasePodSessions(ctx, tx, r.Name, r.Sessions); err != nil {
			return 0, err
		}
		ended += r.Live
	}
	return ended, nil
}

func (s *Store) endAllPaneSessions(ctx context.Context, tx pgx.Tx) (int, error) {
	rows, err := tx.Query(ctx, `select machine, session, generation from oauth_pane_sessions where expires_at > now() and released_at is null`)
	if err != nil {
		return 0, err
	}
	type pane struct {
		Machine, Session string
		Generation       int64
	}
	panes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pane])
	if err != nil {
		return 0, err
	}
	ended := 0
	for _, p := range panes {
		released, err := s.ReleasePaneSession(ctx, p.Machine, p.Session, p.Generation)
		if err != nil {
			return 0, err
		}
		ended += released
	}
	return ended, nil
}

func endAllActorBindings(ctx context.Context, tx pgx.Tx) (int, error) {
	rows, err := tx.Query(ctx, `select `+actorBindingColumns+` from oauth_actor_bindings where ended_at is null`)
	if err != nil {
		return 0, err
	}
	bindings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ActorBinding, error) { return readActorBinding(row) })
	if err != nil {
		return 0, err
	}
	for _, b := range bindings {
		if err := endLiveActorBinding(ctx, tx, b); err != nil {
			return 0, err
		}
	}
	return len(bindings), nil
}

func deleteAllResultGrants(ctx context.Context, tx pgx.Tx) (int, error) {
	tag, err := tx.Exec(ctx, `delete from result_grants`)
	return int(tag.RowsAffected()), err
}
