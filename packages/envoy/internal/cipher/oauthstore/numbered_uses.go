package oauthstore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const useLockSQL = `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('oauth token facts',0::bigint))`

// ErrUseUnconfirmed refuses a new use of a sealed session while the effective rules are on.
var ErrUseUnconfirmed = errors.New("oauthstore: Dispatch has not confirmed this session's new use")

// ErrUseAnswerObsolete identifies an overlapping reply whose request state has already advanced.
var ErrUseAnswerObsolete = errors.New("oauthstore: session-use answer is obsolete")

// UseBatch is one message to Dispatch, and the stored state that ConfirmUses checks its answer
// against. The caller sets ConfirmedAt to the time of the answer.
type UseBatch struct {
	Request       oauthwire.NumberedUses
	Generation    int64
	ConfirmedAt   time.Time
	ReplayPending bool
}

// UseAdmission describes only additions not covered by Dispatch's confirmed session evidence.
type UseAdmission struct {
	Number      int64
	Known       bool
	Issued      bool
	Sealed      bool
	EffectiveOn bool
	Person      bool
	Service     bool
	Project     bool
}

// RecordUse commits a distinct identity or earlier evidence under the existing facts lock. An
// existing caller transaction stays its caller's; no sender publishes it before that commit.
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

func appendUse(ctx context.Context, tx pgx.Tx, use oauthwire.NumberedUse) (int64, error) {
	if use.Principals == nil {
		use.Principals = []string{}
	}
	if use.CoveredBy == nil {
		use.CoveredBy = []int64{}
	}
	raw, err := json.Marshal(use)
	if err != nil {
		return 0, err
	}
	var number int64
	if err := tx.QueryRow(ctx, `select append_oauth_use($1)`, raw).Scan(&number); err != nil {
		return 0, err
	}
	return number, nil
}

const useCoverageSQL = `with known as (
 select f.person,f.service,f.projects from oauth_token_facts f where f.session=$1 and f.number<>$2 and (
  f.kind='use' and exists(select 1 from oauth_confirmed_uses c where c.number=f.number)
   and exists(select 1 from oauth_token_facts i where i.use_number=f.number and i.kind in ('issued_with_yes','issued_with_coverage'))
  or f.kind='issued_without_yes' and exists(select 1 from oauth_token_facts u join oauth_confirmed_uses c on c.number=u.number
   where u.kind='use' and u.session=f.session and u.person is not distinct from f.person
    and u.service is not distinct from f.service and u.projects is not distinct from f.projects))
 union all select payload->>'person',null::text,case when payload->'projects'<>'null'::jsonb then array(select jsonb_array_elements_text(payload->'projects')) end
 from oauth_dispatch_own_uses where payload->>'session'=$1 and payload->>'kind'='use'
), wanted as(select * from oauth_token_facts where number=$2 and session=$1 and kind='use')
select exists(select 1 from oauth_token_facts where session=$1 and kind='sealed')
 or exists(select 1 from oauth_restore_closures where session_sha256=sha256(convert_to($1,'UTF8'))),
 coalesce((select effective_on from oauth_token_facts_delivery where singleton),false),
 exists(select 1 from wanted w where w.person is null or w.person<>'' and not exists(select 1 from known k where k.person=w.person)),
 exists(select 1 from wanted w where coalesce(w.person,'')='' and not exists(select 1 from known k where k.person is not distinct from w.person and k.service is not distinct from w.service)),
 exists(select 1 from wanted w where w.projects is null
   or exists(select 1 from unnest(w.projects) p where not exists(select 1 from known k where p=any(k.projects))))`

// ReadUseAdmission reads current confirmed coverage. GuardUse repeats it under the final lock,
// since another process may seal a session while its credential transaction is open.
func (s *Store) ReadUseAdmission(ctx context.Context, session string, number int64) (UseAdmission, error) {
	a := UseAdmission{Number: number}
	if err := s.db(ctx).QueryRow(ctx, useCoverageSQL, session, number).Scan(&a.Sealed, &a.EffectiveOn, &a.Person, &a.Service, &a.Project); err != nil {
		return a, err
	}
	if err := s.db(ctx).QueryRow(ctx, `select exists(
 select 1 from oauth_token_facts issued join oauth_token_facts original on original.number=$1
 where issued.session=$2 and (
  issued.kind in ('issued_with_yes','issued_with_coverage') and issued.use_number in
   (select u.number from oauth_token_facts u where u.kind='use' and u.facts_sha256=original.facts_sha256)
  or issued.kind='issued_without_yes' and
   (issued.payload-'number'-'kind'-'project_scope'-'first_token_at')=
   (original.payload-'number'-'kind'-'project_scope'-'first_token_at')))`, number, session).Scan(&a.Issued); err != nil {
		return a, err
	}
	var exact bool
	if err := s.db(ctx).QueryRow(ctx, `select exists(select 1 from oauth_confirmed_uses where number=$1)`, number).Scan(&exact); err != nil {
		return a, err
	}
	_, covered, err := s.readCoverage(ctx, session, number)
	a.Known, a.Issued = exact || covered, a.Issued || covered
	return a, err
}

// UseBatch reads the next message in one snapshot and ends its transaction before the caller sends
// it: at most 500 uses that Dispatch has not confirmed, and the rows of Dispatch's own that it asked
// for. While a restored record is still being filled, the message ends below the uses recorded since
// and names no row rules, or Dispatch could take the record for complete. For the same reason it
// says that the broker lacks a row only once everything else has been exchanged.
func (s *Store) UseBatch(ctx context.Context) (UseBatch, error) {
	batch := UseBatch{Request: oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{}, MissingOwn: []int64{}, HeldOwn: []int64{}, NotHeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}}}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var requested []int64
		var complete bool
		if err := tx.QueryRow(ctx, `select generation,effective_on,row_rules_since,seal_cursor,peer_missing_own,replay_pending,confirmed,own_newest,
 broker_complete and own_complete and not replay_pending,
 case when replay_pending then replay_through else (select coalesce(max(number),0) from oauth_token_facts) end,
 array(select number from oauth_dispatch_own_uses where receipt_pending order by number limit 500)
 from oauth_token_facts_delivery where singleton`).Scan(&batch.Generation, &batch.Request.KnewEffectiveOn, &batch.Request.KnewRowRulesSince, &batch.Request.SealCursor, &requested, &batch.ReplayPending, &batch.Request.After, &batch.Request.OwnNewest, &complete, &batch.Request.BrokerNewest, &batch.Request.HeldOwn); err != nil {
			return err
		}
		if batch.ReplayPending {
			batch.Request.KnewEffectiveOn, batch.Request.KnewRowRulesSince = nil, nil
		}
		rows, err := tx.Query(ctx, `select payload from oauth_token_facts where number>$1 and number<=$2 order by number limit 500`, batch.Request.After, batch.Request.BrokerNewest)
		if err != nil {
			return err
		}
		uses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (oauthwire.NumberedUse, error) {
			var use oauthwire.NumberedUse
			err := row.Scan(&use)
			return use, err
		})
		if err != nil {
			return err
		}
		batch.Request.Uses = uses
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

func insertOriginalUse(ctx context.Context, tx pgx.Tx, use oauthwire.NumberedUse) error {
	raw, err := json.Marshal(use)
	if err != nil {
		return err
	}
	var same bool
	err = tx.QueryRow(ctx, `select payload=$2::jsonb from oauth_token_facts where number=$1`, use.Number, raw).Scan(&same)
	if err == nil {
		if !same {
			return errors.New("oauthstore: an original broker number has another immutable payload")
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	_, err = tx.Exec(ctx, `insert into oauth_token_facts(number,facts_sha256,kind,session,principal,person,service,held_for,project_scope,projects,first_token_at,principals,use_number,own,payload)
 select $1,sha256(convert_to(($2::jsonb-'number'-'project_scope'-'first_token_at')::text,'UTF8')),$2::jsonb->>'kind',$2::jsonb->>'session',$2::jsonb->>'principal',$2::jsonb->>'person',$2::jsonb->>'service',$2::jsonb->>'held_for',$2::jsonb->>'project_scope',
 case when $2::jsonb->'projects'<>'null'::jsonb then array(select jsonb_array_elements_text($2::jsonb->'projects')) end,oauth_token_requested_at($2::jsonb->>'first_token_at'),array(select jsonb_array_elements_text($2::jsonb->'principals')),($2::jsonb->>'use_number')::bigint,nullif($2::jsonb->'own','null'::jsonb),$2::jsonb`, use.Number, raw)
	return err
}

func retainClosure(ctx context.Context, tx pgx.Tx, own oauthwire.OwnSessionUse) error {
	if own.Kind != oauthwire.OwnRestoreClosed {
		return nil
	}
	var hash []byte
	var err error
	if own.SessionSHA256 != nil {
		hash, err = hex.DecodeString(*own.SessionSHA256)
		if err != nil || len(hash) != 32 {
			return errors.New("oauthstore: closure has an invalid session hash")
		}
	}
	_, err = tx.Exec(ctx, `insert into oauth_restore_closures(session_sha256,session,projects,restore_id)
 values(coalesce($1::bytea,sha256(convert_to($2,'UTF8'))),$2,$3,'dispatch-own')
 on conflict(session_sha256) do update set projects=array(select distinct p from unnest(oauth_restore_closures.projects||excluded.projects)p order by p)`, hash, own.Session, *own.Projects)
	return err
}

func insertOriginalOwn(ctx context.Context, tx pgx.Tx, own oauthwire.OwnSessionUse) error {
	raw, err := json.Marshal(own)
	if err != nil {
		return err
	}
	var same bool
	err = tx.QueryRow(ctx, `select payload=$2::jsonb from oauth_dispatch_own_uses where number=$1`, own.Number, raw).Scan(&same)
	if err == nil {
		if !same {
			return errors.New("oauthstore: an original own number has another immutable payload")
		}
		return retainClosure(ctx, tx, own)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into oauth_dispatch_own_uses(number,payload) values($1,$2)`, own.Number, raw); err != nil {
		return err
	}
	return retainClosure(ctx, tx, own)
}

func queueSeal(ctx context.Context, tx pgx.Tx, session string) error {
	if session == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `insert into oauth_pending_seals(session_sha256,session) values(sha256(convert_to($1,'UTF8')),$1) on conflict do nothing`, session)
	return err
}

func flushUseEvidence(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select payload from oauth_dispatch_own_uses where broker_number is null order by number limit 500`)
	if err != nil {
		return err
	}
	own, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (oauthwire.OwnSessionUse, error) {
		var own oauthwire.OwnSessionUse
		err := row.Scan(&own)
		return own, err
	})
	if err != nil {
		return err
	}
	for _, original := range own {
		number, err := appendUse(ctx, tx, oauthwire.NumberedUse{Kind: oauthwire.DispatchOwnRecord, Session: original.Session, Own: &original})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update oauth_dispatch_own_uses set broker_number=$2 where number=$1`, original.Number, number); err != nil {
			return err
		}
		if err := queueSeal(ctx, tx, original.Session); err != nil {
			return err
		}
	}
	rows, err = tx.Query(ctx, `select session from oauth_pending_seals order by session collate "C" limit 500`)
	if err != nil {
		return err
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, session := range sessions {
		if _, err := appendUse(ctx, tx, oauthwire.NumberedUse{Kind: oauthwire.SealedRecord, Session: session}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from oauth_pending_seals where session_sha256=sha256(convert_to($1,'UTF8'))`, session); err != nil {
			return err
		}
	}
	rows, err = tx.Query(ctx, `select session,projects from oauth_restore_closures where broker_number is null and session<>'' order by session collate "C" limit 500`)
	if err != nil {
		return err
	}
	type closure struct {
		session  string
		projects []string
	}
	closures, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closure, error) {
		var c closure
		err := row.Scan(&c.session, &c.projects)
		return c, err
	})
	if err != nil {
		return err
	}
	for _, c := range closures {
		number, err := appendUse(ctx, tx, oauthwire.NumberedUse{Kind: oauthwire.RestoreClosedRecord, Session: c.session, TokenUse: oauthwire.TokenUse{Projects: &c.projects}})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update oauth_restore_closures set broker_number=$2 where session_sha256=sha256(convert_to($1,'UTF8'))`, c.session, number); err != nil {
			return err
		}
		if _, err := appendUse(ctx, tx, oauthwire.NumberedUse{Kind: oauthwire.SealedRecord, Session: c.session}); err != nil {
			return err
		}
	}
	return nil
}

// ConfirmUses restores original pages before changing cursors or allocating any new number.
// The generation check rejects late answers, including stale effective-state observations.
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
		if !answer.Reset {
			numbers := make([]int64, 0, len(batch.Request.Uses))
			for _, use := range batch.Request.Uses {
				if use.Kind == oauthwire.UseRecord {
					numbers = append(numbers, use.Number)
				}
			}
			if err := s.ConfirmUseCosts(WithTx(ctx, tx), numbers, batch.ConfirmedAt); err != nil {
				return err
			}
		}
		for _, use := range answer.BrokerUses {
			if err := insertOriginalUse(ctx, tx, use); err != nil {
				return err
			}
			switch use.Kind {
			case oauthwire.DispatchOwnRecord:
				if err := insertOriginalOwn(ctx, tx, *use.Own); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update oauth_dispatch_own_uses set broker_number=$2 where number=$1 and broker_number is null`, use.Own.Number, use.Number); err != nil {
					return err
				}
			case oauthwire.UseRecord:
				if _, err := tx.Exec(ctx, `insert into oauth_confirmed_uses(number) values($1) on conflict do nothing`, use.Number); err != nil {
					return err
				}
				if err := queueSeal(ctx, tx, use.Session); err != nil {
					return err
				}
			case oauthwire.IssuedWithCoverage:
				if err := s.ValidateUseCoverage(WithTx(ctx, tx), use); err != nil {
					return err
				}
			}
		}
		for _, own := range answer.OwnUses {
			if err := insertOriginalOwn(ctx, tx, own); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update oauth_dispatch_own_uses set receipt_pending=false where number=any($1::bigint[])`, answer.ConfirmedOwn); err != nil {
			return err
		}
		ownNewest := batch.Request.OwnNewest
		for _, own := range answer.OwnUses {
			if own.Number > ownNewest {
				ownNewest = own.Number
			}
		}
		brokerThrough := batch.Request.BrokerNewest
		if n := len(answer.BrokerUses); n != 0 {
			brokerThrough = answer.BrokerUses[n-1].Number
		}
		pending := brokerThrough < answer.BrokerNewest || restoring && (!answer.BrokerComplete || !answer.OwnComplete)
		if _, err := tx.Exec(ctx, `update oauth_token_facts_delivery set confirmed=$1,generation=generation+1,
 effective_on=case when $2::boolean is null then effective_on else $2 end,
 row_rules_since=case when $2::boolean is null then row_rules_since else $3 end,
 seal_cursor=case when $2::boolean is null then seal_cursor when row_rules_since is distinct from $3 then '' else $4 end,
 own_newest=$5,broker_head=greatest(broker_head,$6),replay_pending=$7,
 peer_missing_own=$8,broker_complete=$9,own_complete=$10,replay_through=greatest(replay_through,$11) where singleton`, answer.Confirmed, answer.EffectiveOn, answer.RowRulesSince, answer.SealCursor, ownNewest, answer.BrokerNewest, pending, answer.MissingOwn, answer.BrokerComplete, answer.OwnComplete, brokerThrough); err != nil {
			return err
		}
		if !answer.Reset {
			for _, use := range batch.Request.Uses {
				if use.Kind != oauthwire.UseRecord {
					continue
				}
				if _, err := tx.Exec(ctx, `insert into oauth_confirmed_uses(number) values($1) on conflict do nothing`, use.Number); err != nil {
					return err
				}
				if err := queueSeal(ctx, tx, use.Session); err != nil {
					return err
				}
			}
		}
		for _, session := range answer.SessionsToSeal {
			if err := queueSeal(ctx, tx, session); err != nil {
				return err
			}
		}
		if pending {
			return nil
		}
		return flushUseEvidence(ctx, tx)
	})
}

// GuardUse is the final explicit lock of a credential transaction. Ordinary row, issuer and FK
// locks precede it; deferred token-fact triggers reenter this same lock at commit.
func (s *Store) GuardUse(ctx context.Context, session string, required int64, startupComplete bool) error {
	return s.guardUse(ctx, session, required, startupComplete, true)
}

// GuardUseWithoutDispatch treats a missing address as an unavailable peer, not an OFF answer.
func (s *Store) GuardUseWithoutDispatch(ctx context.Context, session string, required int64) error {
	return s.guardUse(ctx, session, required, true, false)
}

func (s *Store) guardUse(ctx context.Context, session string, required int64, startupComplete, configured bool) error {
	tx, ok := TxFrom(ctx)
	if !ok {
		return errors.New("oauthstore: credential use guard needs its transaction")
	}
	if _, err := tx.Exec(ctx, useLockSQL); err != nil {
		return err
	}
	a, err := s.ReadUseAdmission(ctx, session, required)
	if err != nil {
		return err
	}
	if a.EffectiveOn && (!startupComplete && !(a.Known && a.Issued) || !a.Known && a.Sealed) {
		return ErrUseUnconfirmed
	}
	if a.Issued {
		var exactIssued bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from oauth_token_facts where session=$1 and (
 kind in ('issued_with_yes','issued_with_coverage') and use_number=$2
 or kind='issued_without_yes' and (payload-'number'-'kind'-'project_scope'-'first_token_at')=
  (select payload-'number'-'kind'-'project_scope'-'first_token_at' from oauth_token_facts where number=$2)))`, session, required).Scan(&exactIssued); err != nil {
			return err
		}
		if exactIssued {
			return nil
		}
	}
	var exact bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from oauth_confirmed_uses where number=$1)`, required).Scan(&exact); err != nil {
		return err
	}
	if configured && a.Known && !exact {
		refs, covered, err := s.readCoverage(ctx, session, required)
		if err != nil {
			return err
		}
		if !covered {
			return ErrUseUnconfirmed
		}
		return s.attestCoverage(ctx, tx, session, required, refs)
	}
	var original oauthwire.NumberedUse
	if err := tx.QueryRow(ctx, `select payload from oauth_token_facts where number=$1 and session=$2 and kind='use'`, required, session).Scan(&original); err != nil {
		return err
	}
	if exact && configured {
		_, err = appendUse(ctx, tx, oauthwire.NumberedUse{Kind: oauthwire.IssuedWithYes, Session: session, UseNumber: &required})
	} else {
		original.Number, original.Kind = 0, oauthwire.IssuedWithoutYes
		_, err = appendUse(ctx, tx, original)
	}
	return err
}
