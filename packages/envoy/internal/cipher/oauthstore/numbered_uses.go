package oauthstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	useLockSQL   = `select lock_oauth_token_facts()`
	rulesLockKey = `hashtextextended('oauth row rules', 0::bigint)`
)

// ErrUseUnconfirmed refuses a new use of a sealed session while the row rules are on.
var ErrUseUnconfirmed = errors.New("oauthstore: Dispatch has not confirmed this session's new use")

// ErrUseAnswerObsolete is an answer to a message that another answer has overtaken.
var ErrUseAnswerObsolete = errors.New("oauthstore: session-use answer is obsolete")

// RecordBusy reports whether err is a wait for the record's lock that outlasted its bound.
func RecordBusy(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Code == "55P03"
}

// UseBatch is one message to Dispatch, and the stored state that ConfirmUses checks its answer
// against.
type UseBatch struct {
	Request       oauthwire.NumberedUses
	Generation    int64
	ReplayPending bool
	// Unsealed says that the record holds a row whose session it has still to seal.
	Unsealed bool
}

// UseAdmission is what the record says of one use of a session. Person, Service and Project say what
// the use brings that Dispatch has not confirmed for the session, and Known that it brings nothing.
// Added says that GuardUse wrote how the use was issued, which it does once for each identity.
type UseAdmission struct {
	Number      int64
	Known       bool
	Sealed      bool
	EffectiveOn bool
	Person      bool
	Service     bool
	Project     bool
	Added       bool

	confirmed bool
	coveredBy []int64
}

// Refused reports whether the use may not be issued: the row rules are on, it is new, and its session
// is sealed. Until Dispatch has given this process an answer that leaves nothing out (startupComplete),
// every session counts as sealed.
func (a UseAdmission) Refused(startupComplete bool) bool {
	return a.EffectiveOn && !a.Known && (a.Sealed || !startupComplete)
}

// RecordUse commits a distinct identity or earlier evidence under the record's lock. An existing
// caller transaction stays its caller's; no sender publishes it before that commit.
func (s *Store) RecordUse(ctx context.Context, use oauthwire.NumberedUse) (int64, error) {
	if use.Session == "" || use.Kind != oauthwire.UseRecord && use.Kind != oauthwire.BeforeRecords {
		return 0, errors.New("oauthstore: a use needs a session and a known use kind")
	}
	issued := pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}
	if use.FirstTokenAt != nil {
		issued = pgtype.Timestamptz{Time: use.FirstTokenAt.UTC(), Valid: true}
	}
	var projects []string
	if use.Projects != nil {
		projects = *use.Projects
		if projects == nil {
			projects = []string{}
		}
	}
	var number int64
	err := s.db(ctx).QueryRow(ctx, `select record_oauth_use($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, use.Session, use.Principal, use.Person, use.Service, use.HeldFor, use.ProjectScope, projects, issued, use.Kind, use.Principals).Scan(&number)
	if err != nil {
		return 0, fmt.Errorf("record the credential use: %w", err)
	}
	return number, nil
}

// AddedUse is a use of an issued credential that NumberUses added to the record.
type AddedUse struct {
	Session string
	Number  int64
}

// NumberUses gives their numbers to the uses that the inserts of credentials left, at most
// oauthwire.MaxNumberedUses of them, and returns those that the record did not have. Several processes
// may call it at once. The error can come beside numbers, since a use whose number fails keeps no other
// use from its own: it then says how many such uses are left.
func (s *Store) NumberUses(ctx context.Context) ([]AddedUse, error) {
	rows, err := s.pool.Query(ctx, `select numbered_session,numbered from number_oauth_uses($1)`, oauthwire.MaxNumberedUses)
	if err != nil {
		return nil, fmt.Errorf("number the session uses: %w", err)
	}
	added, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AddedUse])
	if err != nil {
		return nil, fmt.Errorf("number the session uses: %w", err)
	}
	var failed int64
	var problem *string
	if err := s.pool.QueryRow(ctx, `select count(*),min(problem) from oauth_unnumbered_uses where problem is not null`).Scan(&failed, &problem); err != nil {
		return added, fmt.Errorf("count the session uses without a number: %w", err)
	}
	if failed != 0 {
		return added, fmt.Errorf("oauthstore: %d session uses got no number: %s", failed, *problem)
	}
	return added, nil
}

// HoldRulesOff keeps the row rules off until the transaction of ctx ends, so that it can issue a
// credential whose use has no number yet. It waits for nothing, and reports false where the rules are on
// or ConfirmUses is turning them on.
func (s *Store) HoldRulesOff(ctx context.Context) (bool, error) {
	var held bool
	if err := s.db(ctx).QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+rulesLockKey+`)`).Scan(&held); err != nil || !held {
		return false, err
	}
	on, err := s.SessionUsesEffectiveOn(ctx)
	return err == nil && !on, err
}

func jsonRows[T any](rows []T) ([]string, error) {
	texts := make([]string, 0, len(rows))
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			return nil, err
		}
		texts = append(texts, string(raw))
	}
	return texts, nil
}

func appendUses(ctx context.Context, tx pgx.Tx, uses ...oauthwire.NumberedUse) ([]int64, error) {
	for i := range uses {
		if uses[i].Principals == nil {
			uses[i].Principals = []string{}
		}
		if uses[i].CoveredBy == nil {
			uses[i].CoveredBy = []int64{}
		}
	}
	texts, err := jsonRows(uses)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select append_oauth_use(row) from unnest($1::text[]::jsonb[]) with ordinality as uses(row,place) order by place`, texts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// ReadUseAdmission reads what the record says of the use number of session now. GuardUse reads it
// again under the record's lock, since another process may seal the session meanwhile.
func (s *Store) ReadUseAdmission(ctx context.Context, session string, number int64) (UseAdmission, error) {
	a := UseAdmission{Number: number}
	if err := s.db(ctx).QueryRow(ctx, `select exists(select 1 from oauth_token_facts where session=$1 and kind='sealed')
  or exists(select 1 from oauth_restore_closures where session_sha256=sha256(convert_to($1,'UTF8'))),
 coalesce((select effective_on from oauth_token_facts_delivery where singleton),false),
 exists(select 1 from oauth_token_facts asked join oauth_token_facts same on same.facts_sha256=asked.facts_sha256
  join oauth_confirmed_uses c on c.number=same.number where asked.number=$2)`, session, number).Scan(&a.Sealed, &a.EffectiveOn, &a.confirmed); err != nil {
		return a, err
	}
	if a.confirmed {
		a.Known = true
		return a, nil
	}
	found, err := s.coverage(ctx, session, number, nil, 0)
	if err != nil {
		return a, err
	}
	a.Known, a.coveredBy = found.whole(), found.by
	a.Person, a.Service, a.Project = found.person, found.service, found.project
	return a, nil
}

// UseConfirmed reports whether Dispatch has confirmed the use number itself.
func (s *Store) UseConfirmed(ctx context.Context, number int64) (bool, error) {
	var confirmed bool
	err := s.db(ctx).QueryRow(ctx, `select exists(select 1 from oauth_confirmed_uses where number=$1)`, number).Scan(&confirmed)
	return confirmed, err
}

type useList[T oauthwire.NumberedUse | oauthwire.OwnSessionUse] struct {
	rows    []T
	written int
}

func (l *useList[T]) take(row T) (bool, error) {
	raw, err := json.Marshal(row)
	if err != nil {
		return false, err
	}
	written := l.written + len(raw) + len(",")
	if len(l.rows) != 0 && len("[")+written > oauthwire.MaxUseBytes {
		return false, nil
	}
	l.rows, l.written = append(l.rows, row), written
	return true, nil
}

// UseBatch reads the next message in one snapshot and ends its transaction before the caller sends
// it: at most oauthwire.MaxNumberedUses uses that Dispatch has not confirmed, and the rows of
// Dispatch's own that it asked for. While a restored record is still being filled, the message ends
// below the uses recorded since and names no row rules, or Dispatch could take the record for complete.
// While a use waits for its number, the message names no row rules for the same reason. It says that the
// broker lacks a row only once everything else has been exchanged.
func (s *Store) UseBatch(ctx context.Context) (UseBatch, error) {
	batch := UseBatch{Request: oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{}, HeldOwn: []int64{}, NotHeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}}}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var requested []int64
		var complete, behind bool
		if err := tx.QueryRow(ctx, `select generation,effective_on,row_rules_since,seal_cursor,peer_missing_own,replay_pending,confirmed,own_newest,
 broker_complete and own_complete and not replay_pending,
 case when replay_pending then replay_through else (select coalesce(max(number),0) from oauth_token_facts) end,
 array(select number from oauth_dispatch_own_uses where receipt_pending order by number limit $1),
 exists(select 1 from oauth_dispatch_own_uses where broker_number is null) or exists(select 1 from oauth_pending_seals),
 exists(select 1 from oauth_unnumbered_uses)
 from oauth_token_facts_delivery where singleton`, oauthwire.MaxNumberedUses).Scan(&batch.Generation, &batch.Request.KnewEffectiveOn, &batch.Request.KnewRowRulesSince, &batch.Request.SealCursor, &requested, &batch.ReplayPending, &batch.Request.After, &batch.Request.OwnNewest, &complete, &batch.Request.BrokerNewest, &batch.Request.HeldOwn, &batch.Unsealed, &behind); err != nil {
			return err
		}
		if batch.ReplayPending || behind {
			batch.Request.KnewEffectiveOn, batch.Request.KnewRowRulesSince = nil, nil
		}
		rows, err := tx.Query(ctx, `select payload from oauth_token_facts where number>$1 and number<=$2 order by number limit $3`, batch.Request.After, batch.Request.BrokerNewest, oauthwire.MaxNumberedUses)
		if err != nil {
			return err
		}
		uses := useList[oauthwire.NumberedUse]{rows: batch.Request.Uses}
		for taken := true; taken && rows.Next(); {
			var use oauthwire.NumberedUse
			if err := rows.Scan(&use); err != nil {
				return err
			}
			if taken, err = uses.take(use); err != nil {
				return err
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		batch.Request.Uses = uses.rows
		batch.Request.OwnUses, batch.Request.NotHeldOwn, err = ownUseProof(ctx, tx, requested, complete)
		if err != nil {
			return err
		}
		last := batch.Request.After
		if n := len(batch.Request.Uses); n != 0 {
			last = batch.Request.Uses[n-1].Number
		}
		if last != batch.Request.BrokerNewest {
			batch.Request.NotHeldOwn = []int64{}
		}
		return nil
	})
	return batch, err
}

func insertOriginalUses(ctx context.Context, tx pgx.Tx, uses []oauthwire.NumberedUse) error {
	if len(uses) == 0 {
		return nil
	}
	texts, err := jsonRows(uses)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into oauth_token_facts select fact.*
from unnest($1::text[]::jsonb[]) with ordinality as uses(p,place), lateral oauth_use_row(p) fact order by place on conflict(number) do nothing`, texts); err != nil {
		return err
	}
	var changed bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from unnest($1::text[]::jsonb[]) p join oauth_token_facts f on f.number=(p->>'number')::bigint where f.payload<>p)`, texts).Scan(&changed); err != nil {
		return err
	}
	if changed {
		return errors.New("oauthstore: an original broker number has another immutable payload")
	}
	return nil
}

func insertOriginalOwn(ctx context.Context, tx pgx.Tx, own []oauthwire.OwnSessionUse) error {
	if len(own) == 0 {
		return nil
	}
	texts, err := jsonRows(own)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into oauth_dispatch_own_uses(number,payload)
 select (p->>'number')::bigint,p from unnest($1::text[]::jsonb[]) p on conflict(number) do nothing`, texts); err != nil {
		return err
	}
	var changed bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from unnest($1::text[]::jsonb[]) p join oauth_dispatch_own_uses o on o.number=(p->>'number')::bigint where o.payload<>p)`, texts).Scan(&changed); err != nil {
		return err
	}
	if changed {
		return errors.New("oauthstore: an original own number has another immutable payload")
	}
	var closed []oauthwire.OwnSessionUse
	for _, row := range own {
		if row.Kind == oauthwire.OwnRestoreClosed {
			closed = append(closed, row)
		}
	}
	return closeSessions(ctx, tx, closed)
}

func closeSessions(ctx context.Context, tx pgx.Tx, closed []oauthwire.OwnSessionUse) error {
	if len(closed) == 0 {
		return nil
	}
	texts, err := jsonRows(closed)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into oauth_restore_closures as kept (session_sha256,session,projects)
select coalesce(decode(p->>'session_sha256','hex'),sha256(convert_to(p->>'session','UTF8'))) digest,max(p->>'session'),
 coalesce(array_agg(distinct project) filter(where project is not null),'{}')
from unnest($1::text[]::jsonb[]) p left join lateral jsonb_array_elements_text(p->'projects') project on true group by digest
on conflict(session_sha256) do update set session=coalesce(nullif(kept.session,''),excluded.session),
 projects=array(select distinct project from unnest(kept.projects||excluded.projects) project order by project),
 broker_number=case when kept.projects @> excluded.projects then kept.broker_number end`, texts)
	return err
}

func queueSeals(ctx context.Context, tx pgx.Tx, sessions []string) error {
	if len(sessions) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `insert into oauth_pending_seals(session_sha256,session)
 select distinct sha256(convert_to(name,'UTF8')),name from unnest($1::text[]) name where name<>'' on conflict do nothing`, sessions)
	return err
}

func confirmUses(ctx context.Context, tx pgx.Tx, uses []oauthwire.NumberedUse) error {
	var numbers []int64
	var sessions []string
	for _, use := range uses {
		if use.Kind == oauthwire.UseRecord {
			numbers, sessions = append(numbers, use.Number), append(sessions, use.Session)
		}
	}
	if len(numbers) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into oauth_confirmed_uses(number) select unnest($1::bigint[]) on conflict do nothing`, numbers); err != nil {
		return err
	}
	return queueSeals(ctx, tx, sessions)
}

func (s *Store) restoreBrokerUses(ctx context.Context, tx pgx.Tx, uses []oauthwire.NumberedUse) error {
	if err := insertOriginalUses(ctx, tx, uses); err != nil {
		return err
	}
	var own, closed []oauthwire.OwnSessionUse
	var ownNumbers, brokerNumbers []int64
	var sessions []string
	for _, use := range uses {
		switch use.Kind {
		case oauthwire.DispatchOwnRecord:
			own = append(own, *use.Own)
			ownNumbers, brokerNumbers = append(ownNumbers, use.Own.Number), append(brokerNumbers, use.Number)
			sessions = append(sessions, use.Session)
		case oauthwire.RestoreClosedRecord:
			closed = append(closed, oauthwire.OwnSessionUse{Session: use.Session, Projects: use.Projects})
		case oauthwire.IssuedWithCoverage:
			if err := s.ValidateUseCoverage(WithTx(ctx, tx), use); err != nil {
				return err
			}
		}
	}
	if err := closeSessions(ctx, tx, closed); err != nil {
		return err
	}
	if err := insertOriginalOwn(ctx, tx, own); err != nil {
		return err
	}
	if len(own) != 0 {
		if _, err := tx.Exec(ctx, `update oauth_dispatch_own_uses o set broker_number=n.broker_number
 from unnest($1::bigint[],$2::bigint[]) n(number,broker_number) where o.number=n.number and o.broker_number is null`, ownNumbers, brokerNumbers); err != nil {
			return err
		}
		if err := queueSeals(ctx, tx, sessions); err != nil {
			return err
		}
	}
	return confirmUses(ctx, tx, uses)
}

func numberOwnUses(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select payload from oauth_dispatch_own_uses where broker_number is null order by number limit $1`, oauthwire.MaxNumberedUses)
	if err != nil {
		return err
	}
	own, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (oauthwire.OwnSessionUse, error) {
		var own oauthwire.OwnSessionUse
		err := row.Scan(&own)
		return own, err
	})
	if err != nil || len(own) == 0 {
		return err
	}
	uses := make([]oauthwire.NumberedUse, len(own))
	originals, sessions := make([]int64, len(own)), make([]string, len(own))
	for i := range own {
		uses[i] = oauthwire.NumberedUse{Kind: oauthwire.DispatchOwnRecord, Session: own[i].Session, Own: &own[i]}
		originals[i], sessions[i] = own[i].Number, own[i].Session
	}
	numbers, err := appendUses(ctx, tx, uses...)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update oauth_dispatch_own_uses o set broker_number=n.broker_number
 from unnest($1::bigint[],$2::bigint[]) n(number,broker_number) where o.number=n.number`, originals, numbers); err != nil {
		return err
	}
	return queueSeals(ctx, tx, sessions)
}

func numberSeals(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select session from oauth_pending_seals p
 where not exists(select 1 from oauth_unnumbered_uses u where u.session=p.session) order by session collate "C" limit $1`, oauthwire.MaxNumberedUses)
	if err != nil {
		return err
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(sessions) == 0 {
		return err
	}
	seals := make([]oauthwire.NumberedUse, len(sessions))
	for i, session := range sessions {
		seals[i] = oauthwire.NumberedUse{Kind: oauthwire.SealedRecord, Session: session}
	}
	if _, err := appendUses(ctx, tx, seals...); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `delete from oauth_pending_seals where session_sha256 in (select sha256(convert_to(name,'UTF8')) from unnest($1::text[]) name)`, sessions)
	return err
}

func numberClosures(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select session,projects from oauth_restore_closures c where broker_number is null and session<>''
 and not exists(select 1 from oauth_unnumbered_uses u where u.session=c.session) order by session collate "C" limit $1`, oauthwire.MaxNumberedUses)
	if err != nil {
		return err
	}
	type closure struct {
		Session  string
		Projects []string
	}
	closures, err := pgx.CollectRows(rows, pgx.RowToStructByPos[closure])
	if err != nil || len(closures) == 0 {
		return err
	}
	uses, sessions := make([]oauthwire.NumberedUse, 0, 2*len(closures)), make([]string, len(closures))
	for i := range closures {
		sessions[i] = closures[i].Session
		uses = append(uses,
			oauthwire.NumberedUse{Kind: oauthwire.RestoreClosedRecord, Session: closures[i].Session, TokenUse: oauthwire.TokenUse{Projects: &closures[i].Projects}},
			oauthwire.NumberedUse{Kind: oauthwire.SealedRecord, Session: closures[i].Session})
	}
	numbers, err := appendUses(ctx, tx, uses...)
	if err != nil {
		return err
	}
	closed := make([]int64, len(closures))
	for i := range closed {
		closed[i] = numbers[2*i]
	}
	_, err = tx.Exec(ctx, `update oauth_restore_closures c set broker_number=n.number
 from unnest($1::text[],$2::bigint[]) n(session,number) where c.session_sha256=sha256(convert_to(n.session,'UTF8'))`, sessions, closed)
	return err
}

// ConfirmUses stores Dispatch's answer to batch in one transaction: the rows that it confirms, the
// rows that it sends back under their own numbers, and the sessions that it names to be sealed. An
// answer that another one has overtaken changes nothing and is ErrUseAnswerObsolete. The row rules stay
// off while a transaction holds them off (HoldRulesOff), until a later answer turns them on.
func (s *Store) ConfirmUses(ctx context.Context, batch UseBatch, answer oauthwire.UseConfirmation) error {
	if err := answer.ValidateFor(batch.Request); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, useLockSQL); err != nil {
			return err
		}
		var generation, confirmed int64
		var restoring bool
		if err := tx.QueryRow(ctx, `select generation,confirmed,replay_pending from oauth_token_facts_delivery where singleton`).Scan(&generation, &confirmed, &restoring); err != nil {
			return err
		}
		if generation != batch.Generation || confirmed != batch.Request.After {
			return ErrUseAnswerObsolete
		}
		if err := s.restoreBrokerUses(ctx, tx, answer.BrokerUses); err != nil {
			return err
		}
		if err := insertOriginalOwn(ctx, tx, answer.OwnUses); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update oauth_dispatch_own_uses set receipt_pending=false where number=any($1::bigint[])`, answer.ConfirmedOwn); err != nil {
			return err
		}
		ownNewest, brokerThrough := batch.Request.OwnNewest, batch.Request.BrokerNewest
		if n := len(answer.OwnUses); n != 0 {
			ownNewest = answer.OwnUses[n-1].Number
		}
		if n := len(answer.BrokerUses); n != 0 {
			brokerThrough = max(brokerThrough, answer.BrokerUses[n-1].Number)
		}
		if answer.EffectiveOn != nil && *answer.EffectiveOn {
			var mayBeOn bool
			if err := tx.QueryRow(ctx, `select case when effective_on then true else pg_try_advisory_xact_lock(`+rulesLockKey+`) end
from oauth_token_facts_delivery where singleton`).Scan(&mayBeOn); err != nil {
				return err
			}
			if !mayBeOn {
				answer.EffectiveOn = nil
			}
		}
		pending := brokerThrough < answer.BrokerNewest || restoring && (!answer.BrokerComplete || !answer.OwnComplete)
		if _, err := tx.Exec(ctx, `update oauth_token_facts_delivery set confirmed=$1,generation=generation+1,
 effective_on=case when $2::boolean is null then effective_on else $2 end,
 row_rules_since=case when $2::boolean is null then row_rules_since else $3 end,
 seal_cursor=case when $2::boolean is not null and row_rules_since is distinct from $3 then '' else $4 end,
 own_newest=$5,broker_head=greatest(broker_head,$6),replay_pending=$7,
 peer_missing_own=$8,broker_complete=$9,own_complete=$10,replay_through=greatest(replay_through,$11) where singleton`, answer.Confirmed, answer.EffectiveOn, answer.RowRulesSince, answer.SealCursor, ownNewest, answer.BrokerNewest, pending, answer.MissingOwn, answer.BrokerComplete, answer.OwnComplete, brokerThrough); err != nil {
			return err
		}
		if !answer.Reset {
			if err := confirmUses(ctx, tx, batch.Request.Uses); err != nil {
				return err
			}
		}
		if err := queueSeals(ctx, tx, answer.SessionsToSeal); err != nil {
			return err
		}
		if pending {
			return nil
		}
		if answer.BrokerComplete {
			if err := numberOwnUses(ctx, tx); err != nil {
				return err
			}
		}
		if err := numberSeals(ctx, tx); err != nil {
			return err
		}
		return numberClosures(ctx, tx)
	})
}

// GuardUse is the last step of a credential's transaction before its commit. Under the record's lock
// it reads what the record says of the use, refuses it with ErrUseUnconfirmed where the seal does, and
// else records how it was issued. The locks of rows come before this one, which the triggers of the
// commit take again.
func (s *Store) GuardUse(ctx context.Context, session string, number int64, startupComplete bool) (UseAdmission, error) {
	return s.guardUse(ctx, session, number, startupComplete, true)
}

// GuardUseWithoutDispatch is GuardUse for a broker that has no address of a Dispatch: it treats
// Dispatch as one that does not answer, and never as one that said that the row rules are off.
func (s *Store) GuardUseWithoutDispatch(ctx context.Context, session string, number int64) (UseAdmission, error) {
	return s.guardUse(ctx, session, number, true, false)
}

func (s *Store) guardUse(ctx context.Context, session string, number int64, startupComplete, configured bool) (UseAdmission, error) {
	tx, ok := TxFrom(ctx)
	if !ok {
		return UseAdmission{}, errors.New("oauthstore: credential use guard needs its transaction")
	}
	if _, err := tx.Exec(ctx, useLockSQL); err != nil {
		return UseAdmission{}, err
	}
	a, err := s.ReadUseAdmission(ctx, session, number)
	if err != nil {
		return a, err
	}
	if a.Refused(startupComplete) {
		return a, ErrUseUnconfirmed
	}
	var issued bool
	if err := tx.QueryRow(ctx, `select oauth_use_issued(number) from oauth_token_facts where number=$1 and session=$2 and kind='use'`, number, session).Scan(&issued); err != nil {
		return a, err
	}
	if issued {
		return a, nil
	}
	switch {
	case configured && a.confirmed:
		_, err = appendUses(ctx, tx, oauthwire.NumberedUse{Kind: oauthwire.IssuedWithYes, Session: session, UseNumber: &number})
	case configured && a.Known:
		_, err = appendUses(ctx, tx, oauthwire.NumberedUse{Kind: oauthwire.IssuedWithCoverage, Session: session, UseNumber: &number, CoveredBy: a.coveredBy})
	default:
		_, err = tx.Exec(ctx, `select append_oauth_use(payload || '{"kind":"issued_without_yes"}') from oauth_token_facts where number=$1`, number)
	}
	a.Added = err == nil
	return a, err
}
