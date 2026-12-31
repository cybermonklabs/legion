package oauthstore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// SessionUseRestoreState is what a restored database knows: Dispatch's last stored answer about the
// row rules, and one page of the names of its sessions. Next is where the following page starts.
type SessionUseRestoreState struct {
	EffectiveOn   *bool
	RowRulesSince *string
	Sessions      []string
	Next          string
	Complete      bool
}

// SessionUsesEffectiveOn reports whether the last answer of Dispatch that the database stored says
// that the row rules are on. It is false where Dispatch has never said.
func (s *Store) SessionUsesEffectiveOn(ctx context.Context) (bool, error) {
	var on bool
	err := s.db(ctx).QueryRow(ctx, `select coalesce(effective_on,false) from oauth_token_facts_delivery where singleton`).Scan(&on)
	return on, err
}

// ReadSessionUseRestoreState reads the page of at most oauthwire.MaxNumberedUses session names after
// the given one, for the operator's step after a restore. The step joins them with the names that
// Dispatch and Envoy know, since a restored database can lack a session.
func (s *Store) ReadSessionUseRestoreState(ctx context.Context, after string) (SessionUseRestoreState, error) {
	state := SessionUseRestoreState{Sessions: []string{}}
	if err := s.db(ctx).QueryRow(ctx, `select effective_on,row_rules_since from oauth_token_facts_delivery where singleton`).Scan(&state.EffectiveOn, &state.RowRulesSince); err != nil {
		return state, err
	}
	rows, err := s.db(ctx).Query(ctx, `select session from (
 select session from oauth_token_facts where session<>'' union select session from sessions_before_token_facts
 union select payload->>'session' from oauth_dispatch_own_uses where payload->>'session'<>'' union select session from oauth_pending_seals
 union select session from oauth_restore_closures where session<>'' union select session from oauth_unnumbered_uses) names
 where session collate "C">$1 collate "C" order by session collate "C" limit $2`, after, oauthwire.MaxNumberedUses+1)
	if err != nil {
		return state, err
	}
	state.Sessions, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return state, err
	}
	state.Complete = len(state.Sessions) <= oauthwire.MaxNumberedUses
	if !state.Complete {
		state.Sessions = state.Sessions[:oauthwire.MaxNumberedUses]
	}
	if len(state.Sessions) != 0 {
		state.Next = state.Sessions[len(state.Sessions)-1]
	}
	return state, nil
}

func restoreNames(names []string) ([]string, error) {
	names = append([]string{}, names...)
	for _, name := range names {
		if name == "" || !utf8.ValidString(name) || strings.ContainsRune(name, 0) {
			return nil, errors.New("oauthstore: restore name must be nonempty UTF-8 without NUL")
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// PrepareSessionUseRestore applies one page of the operator's step to a restored broker database,
// while every broker is stopped, and returns the sessions that it closed. It closes each named
// session that neither Dispatch (dispatchSealed) nor the restored record calls sealed, and with All
// or RulesWereOff, or where the database does not say that the row rules are on, each named one. A
// page is at most oauthwire.MaxNumberedUses names under an ID of its own: the same page again changes
// nothing. What the database itself says is read once, with the first page of a restore, since that
// page turns the row rules on.
func (s *Store) PrepareSessionUseRestore(ctx context.Context, input oauthwire.SessionUseRestore, dispatchSealed []string) ([]string, error) {
	if input.Restore == "" || input.ID == "" || input.RowRulesSince == "" || input.BrokerNewest < 0 || input.BrokerNewest > oauthwire.MaxUseNumber || len(input.Sessions) > oauthwire.MaxNumberedUses || len(dispatchSealed) > oauthwire.MaxNumberedUses {
		return nil, errors.New("oauthstore: restore page needs the name of its restore, an ID, on-state activation, a broker bound from 0 to 2^62 and at most " + strconv.Itoa(oauthwire.MaxNumberedUses) + " names")
	}
	var err error
	input.Sessions, err = restoreNames(input.Sessions)
	if err != nil {
		return nil, err
	}
	dispatchSealed, err = restoreNames(dispatchSealed)
	if err != nil {
		return nil, err
	}
	input.Projects, err = restoreNames(input.Projects)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(struct {
		Input  oauthwire.SessionUseRestore `json:"input"`
		Sealed []string                    `json:"dispatch_sealed"`
	}{input, dispatchSealed})
	if err != nil {
		return nil, err
	}
	closed := []string{}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, useLockSQL); err != nil {
			return err
		}
		var previous []byte
		err := tx.QueryRow(ctx, `select input,closed from oauth_use_restore_steps where id=$1`, input.ID).Scan(&previous, &closed)
		if err == nil {
			var same bool
			if err := tx.QueryRow(ctx, `select $1::jsonb=$2::jsonb`, previous, payload).Scan(&same); err != nil {
				return err
			}
			if !same {
				return errors.New("oauthstore: restore page ID has different input")
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var saidOn bool
		if err := tx.QueryRow(ctx, `with first as (
 insert into oauth_use_restores(name,database_said_on)
 select $1,coalesce(effective_on,false) from oauth_token_facts_delivery where singleton
 on conflict(name) do nothing returning database_said_on)
select database_said_on from first union all select database_said_on from oauth_use_restores where name=$1`, input.Restore).Scan(&saidOn); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select names.session from unnest($1::text[]) as names(session) where
 $2 or $3 or not $5
 or (not names.session=any($4::text[]) and not exists(select 1 from oauth_token_facts f where f.session=names.session and f.kind='sealed'))
 order by names.session collate "C"`, input.Sessions, input.All, input.RulesWereOff, dispatchSealed, saidOn)
		if err != nil {
			return err
		}
		closed, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		closures := make([]oauthwire.OwnSessionUse, len(closed))
		for i, session := range closed {
			closures[i] = oauthwire.OwnSessionUse{Session: session, Projects: &input.Projects}
		}
		if err := closeSessions(ctx, tx, closures); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into oauth_use_restore_steps(id,input,closed) values($1,$2,$3)`, input.ID, payload, closed); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update oauth_token_facts_delivery set effective_on=true,row_rules_since=$1,
 broker_head=greatest(broker_head,$2),replay_through=case when replay_pending then replay_through else (select coalesce(max(number),0) from oauth_token_facts) end,
 replay_pending=true,broker_complete=false,own_complete=false,generation=generation+1,seal_cursor='' where singleton`, input.RowRulesSince, input.BrokerNewest)
		return err
	})
	return closed, err
}
