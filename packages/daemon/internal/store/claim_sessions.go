package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

var errHeldElsewhere = errors.New("a name is held for another claim")

func (s *Store) HoldSessions(ctx context.Context, project string, token claim.Token, holds []supervise.Hold) ([]claim.Token, error) {
	order := make([]int, len(holds))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		return supervise.CompareHolds(holds[a], holds[b])
	})
	holders := make([]claim.Token, len(holds))
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		added := int64(0)
		for _, i := range order {
			h := holds[i]
			tag, err := tx.Exec(ctx, `insert into claim_sessions (project, kind, name, claim) values ($1, $2, $3, $4)
				on conflict (project, kind, name) do nothing`, project, string(h.Kind), h.Name, string(token))
			if err != nil {
				return err
			}
			added += tag.RowsAffected()
			var holder string
			if err := tx.QueryRow(ctx, `select claim from claim_sessions where project = $1 and kind = $2 and name = $3`,
				project, string(h.Kind), h.Name).Scan(&holder); err != nil {
				return err
			}
			holders[i] = claim.Token(holder)
		}
		if slices.ContainsFunc(holders, func(holder claim.Token) bool { return holder != token }) {
			return errHeldElsewhere
		}
		if added == 0 {
			return nil
		}
		var held int
		if err := tx.QueryRow(ctx, `select count(*) from claim_sessions where project = $1 and claim = $2`,
			project, string(token)).Scan(&held); err != nil {
			return err
		}
		if held > supervise.MaxHeldNamesPerClaim {
			return fmt.Errorf("%d names held with this call's %d new ones, past %d: %w", held, added, supervise.MaxHeldNamesPerClaim, supervise.ErrHeldNamesCap)
		}
		return nil
	})
	if err != nil && !errors.Is(err, errHeldElsewhere) {
		return nil, fmt.Errorf("hold the session of %s: %w", token, err)
	}
	return holders, nil
}

func (s *Store) ClaimHolds(ctx context.Context, project string, token claim.Token) ([]supervise.Hold, error) {
	var holds []supervise.Hold
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select kind, name from claim_sessions where project = $1 and claim = $2
			order by kind collate "C", name collate "C"`, project, string(token))
		if err != nil {
			return err
		}
		var errCollect error
		holds, errCollect = pgx.CollectRows(rows, scanHold)
		return errCollect
	})
	if err != nil {
		return nil, fmt.Errorf("read the names %s holds: %w", token, err)
	}
	return holds, nil
}

type HeldSession struct {
	Claim      claim.Token
	Session    string
	RecordedAt time.Time
}

func (s *Store) HeldSessions(ctx context.Context, project string) ([]HeldSession, error) {
	var held []HeldSession
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select claim, name, recorded_at from claim_sessions where project = $1 and kind = $2 and claim <> ''`,
			project, string(supervise.HoldSessionID))
		if err != nil {
			return err
		}
		var errCollect error
		held, errCollect = pgx.CollectRows(rows, func(row pgx.CollectableRow) (HeldSession, error) {
			var h HeldSession
			var token string
			err := row.Scan(&token, &h.Session, &h.RecordedAt)
			h.Claim = claim.Token(token)
			return h, err
		})
		return errCollect
	})
	if err != nil {
		return nil, fmt.Errorf("read the sessions held for the claims of project %s: %w", project, err)
	}
	return held, nil
}

func (s *Store) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	kinds, names := make([]string, len(holds)), make([]string, len(holds))
	for i, h := range holds {
		kinds[i], names[i] = string(h.Kind), h.Name
	}
	var freed []supervise.Hold
	var over bool
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `delete from claim_sessions h
			using unnest($3::text[], $4::text[]) as f(kind, name)
			where h.project = $1 and h.claim = $2 and h.kind = f.kind and h.name = f.name
			returning h.kind, h.name`, c.Project, string(c.Token), kinds, names)
		if err != nil {
			return err
		}
		if freed, err = pgx.CollectRows(rows, scanHold); err != nil {
			return err
		}
		over, err = s.putClaim(ctx, tx, c)
		return err
	}); err != nil {
		return nil, false, fmt.Errorf("release the names of %s: %w", c.Token, err)
	}
	slices.SortFunc(freed, supervise.CompareHolds)
	return freed, over, nil
}

func scanHold(row pgx.CollectableRow) (supervise.Hold, error) {
	var kind, name string
	err := row.Scan(&kind, &name)
	return supervise.Hold{Kind: supervise.HoldKind(kind), Name: name}, err
}

type SessionConflict struct {
	Hold       supervise.Hold
	Holder     claim.Token
	Claims     []claim.Token
	Abandoned  []claim.Token
	Unholdable bool
}

func recordedNames(ctx context.Context, q pgx.Tx, project, dispatchProject string, now time.Time) (current, abandoned, unholdable map[supervise.Hold][]claim.Token, err error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, nil, nil, err
	}
	_, err = storetext.LiveRead(ctx, q, func() (struct{}, error) {
		rows, err := q.Query(ctx, `with over_tokens as materialized (`+storetext.ShownOverTokens+`)
			select token, session, session_file,
				case when coalesce(abandoned_session ->> 'released', '') = '' then coalesce(abandoned_session ->> 'session', '') else '' end,
				case when coalesce(abandoned_session ->> 'released', '') = '' then coalesce(abandoned_session ->> 'sessionFile', '') else '' end
			from (
				select c.token, c.session, c.session_file, c.abandoned_session from claims c where c.project = $1 and not c.over
				union all
				select c.token, c.session, c.session_file, c.abandoned_session from over_tokens r
				cross join lateral (select token, session, session_file, abandoned_session from claims where token = r.token offset 0) c
			) shown order by token collate "C"`, project, dispatchProject, now)
		if err != nil {
			return struct{}{}, err
		}
		current, abandoned, unholdable = map[supervise.Hold][]claim.Token{}, map[supervise.Hold][]claim.Token{}, map[supervise.Hold][]claim.Token{}
		var token, session, file, abandonedSession, abandonedFile string
		if _, err := pgx.ForEachRow(rows, []any{&token, &session, &file, &abandonedSession, &abandonedFile}, func() error {
			seen := map[supervise.Hold]bool{}
			for _, h := range supervise.RecordedHolds(session, file) {
				if !seen[h] {
					seen[h] = true
					current[h] = append(current[h], claim.Token(token))
				}
			}
			for _, h := range supervise.RecordedHolds(abandonedSession, abandonedFile) {
				if !seen[h] {
					seen[h] = true
					abandoned[h] = append(abandoned[h], claim.Token(token))
				}
			}
			for _, h := range supervise.UnholdableNames(session, file) {
				unholdable[h] = append(unholdable[h], claim.Token(token))
			}
			return nil
		}); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, nil
	})
	return current, abandoned, unholdable, err
}

func sortedHolds(recorders ...map[supervise.Hold][]claim.Token) []supervise.Hold {
	var holds []supervise.Hold
	seen := map[supervise.Hold]bool{}
	for _, r := range recorders {
		for h := range r {
			if !seen[h] {
				seen[h] = true
				holds = append(holds, h)
			}
		}
	}
	slices.SortFunc(holds, supervise.CompareHolds)
	return holds
}

func (s *Store) HoldRecordedSessions(ctx context.Context, project, dispatchProject string, now time.Time) (int, error) {
	held := 0
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, abandoned, _, err := recordedNames(ctx, tx, project, dispatchProject, now)
		if err != nil {
			return err
		}
		holds := sortedHolds(current, abandoned)
		kinds, names, holders := make([]string, len(holds)), make([]string, len(holds)), make([]string, len(holds))
		for i, h := range holds {
			kinds[i], names[i] = string(h.Kind), h.Name
			switch c, a := current[h], abandoned[h]; {
			case len(c) == 1 && len(a) == 0:
				holders[i] = string(c[0])
			case len(c) == 0 && len(a) == 1:
				holders[i] = string(a[0])
			}
		}
		tag, err := tx.Exec(ctx, `insert into claim_sessions (project, kind, name, claim)
			select $1, kind, name, claim from unnest($2::text[], $3::text[], $4::text[]) with ordinality as n(kind, name, claim, i)
			order by i
			on conflict (project, kind, name) do nothing`, project, kinds, names, holders)
		if err != nil {
			return err
		}
		held = int(tag.RowsAffected())
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("hold the session names claims of %s record: %w", project, err)
	}
	return held, nil
}

const conflictHoldersQuery = `select r.kind, r.name, h.claim
	from unnest($2::text[], $3::text[]) as r(kind, name)
	cross join lateral (select claim from claim_sessions h
		where h.project = $1 and h.kind = r.kind and h.name = r.name limit 1) as h`

func (s *Store) SessionConflicts(ctx context.Context, project, dispatchProject string, now time.Time) ([]SessionConflict, error) {
	var conflicts []SessionConflict
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		current, abandoned, unholdable, err := recordedNames(ctx, tx, project, dispatchProject, now)
		if err != nil {
			return err
		}
		recorded := sortedHolds(current, abandoned)
		kinds, names := make([]string, len(recorded)), make([]string, len(recorded))
		for i, h := range recorded {
			kinds[i], names[i] = string(h.Kind), h.Name
		}
		rows, err := tx.Query(ctx, conflictHoldersQuery, project, kinds, names)
		if err != nil {
			return err
		}
		holders := map[supervise.Hold]claim.Token{}
		var kind, name, holder string
		if _, err := pgx.ForEachRow(rows, []any{&kind, &name, &holder}, func() error {
			holders[supervise.Hold{Kind: supervise.HoldKind(kind), Name: name}] = claim.Token(holder)
			return nil
		}); err != nil {
			return err
		}
		others := func(tokens []claim.Token, holder claim.Token) []claim.Token {
			var out []claim.Token
			for _, token := range tokens {
				if token != holder {
					out = append(out, token)
				}
			}
			return out
		}
		for _, h := range recorded {
			holder, held := holders[h]
			if !held {
				continue
			}
			c := SessionConflict{Hold: h, Holder: holder, Claims: others(current[h], holder), Abandoned: others(abandoned[h], holder)}
			if len(c.Claims) > 0 || len(c.Abandoned) > 0 {
				conflicts = append(conflicts, c)
			}
		}
		for h, tokens := range unholdable {
			conflicts = append(conflicts, SessionConflict{Hold: h, Claims: tokens, Unholdable: true})
		}
		slices.SortStableFunc(conflicts, func(a, b SessionConflict) int {
			return cmp.Or(cmp.Compare(a.Hold.Kind, b.Hold.Kind), cmp.Compare(a.Hold.Name, b.Hold.Name))
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the session names claims of %s record without holding them: %w", project, err)
	}
	return conflicts, nil
}
