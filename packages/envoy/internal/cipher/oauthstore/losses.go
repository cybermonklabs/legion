package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/fold"
)

// ErrAgentTokenEnded refuses to store a token for an agent token that Dispatch has revoked.
var ErrAgentTokenEnded = errors.New("oauthstore: the agent token has been revoked")

// HoldAccess keeps each loss that names claims waiting until the transaction of ctx ends, and
// answers accesscount.ErrMoved where the decision of ctx rests on access that has been lost, and
// ErrAgentTokenEnded where the agent token of claims has been revoked. A trade calls it after the lock of
// the ends and before every lock on a row, since a loss takes these locks before those of the tokens. A
// name that the transaction holds already is not locked again. A new name outside a decision
// (accesscount.Track) is an error, since nothing could be compared.
func (s *Store) HoldAccess(ctx context.Context, claims oauthwire.Claims) error {
	state, err := txOf(ctx)
	if err != nil {
		return err
	}
	var names []accesscount.Name
	for _, person := range []string{claims.Person, claims.HeldFor} {
		if person != "" {
			names = append(names, accesscount.Person(person))
		}
	}
	for _, project := range claims.Projects {
		names = append(names, accesscount.Project(project))
	}
	agentToken := accesscount.AgentToken(claims.AgentToken)
	if claims.AgentToken != "" {
		names = append(names, agentToken)
	}
	names = slices.DeleteFunc(names, func(name accesscount.Name) bool { return state.held[name] })
	decision := accesscount.From(ctx)
	if decision == nil && len(names) > 0 {
		return errors.New("oauthstore: a token or a grant that names a person or a project is stored outside a decision (accesscount.Track)")
	}
	counts, err := accesscount.Share(ctx, state.tx, names)
	if err != nil {
		return err
	}
	if counts[agentToken] > 0 {
		return ErrAgentTokenEnded
	}
	if decision.Moved(counts) {
		return accesscount.ErrMoved
	}
	for _, name := range names {
		state.held[name] = true
	}
	return nil
}

func (s *Store) holdTokenAccess(ctx context.Context, request oauth2.Requester) error {
	session, err := sessionOf(request)
	if err != nil {
		return err
	}
	claims, err := oauthwire.ReadClaims(session.Extra)
	if err != nil {
		return err
	}
	return s.HoldAccess(ctx, claims)
}

// storeGrant runs write in the transaction of ctx, or in one of its own, once it holds what claims name.
func (s *Store) storeGrant(ctx context.Context, claims oauthwire.Claims, write func(context.Context) error) error {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = s.Rollback(ctx) }()
	if err := s.HoldAccess(ctx, claims); err != nil {
		return err
	}
	if err := write(ctx); err != nil {
		return err
	}
	return s.Commit(ctx)
}

// EndTokensSQL ends the active rows of oauth_access_tokens for which where holds, once it has locked
// them (LockTokensSQL).
func EndTokensSQL(where string) string {
	return `with named as materialized (` + LockTokensSQL(where) + `)
		update oauth_access_tokens t set active = false from named where t.signature = named.signature`
}

// LockTokensSQL locks the active rows of oauth_access_tokens for which where holds in the order of
// their signatures, as each statement does that ends several tokens, so that two that end the same
// tokens never wait for each other.
func LockTokensSQL(where string) string {
	return `select signature from oauth_access_tokens
			where active and ` + where + ` order by signature for no key update`
}

// EndLost ends the stored grants and the tokens that each of losses names, hides the lost projects in
// the kept answers, and stores the names of the tokens with the loss for the copies that cut
// connections (UnwrittenEnds). A loss that was told before ends nothing again. One that names nobody and
// nothing is left out: with an empty person it would read as everybody.
func (s *Store) EndLost(ctx context.Context, losses []wire.AccessLoss) error {
	losses = namedLosses(losses)
	if len(losses) == 0 {
		return nil
	}
	pool, err := s.besides(Beside.ForLosses)
	if err != nil {
		return fmt.Errorf("end what a loss names: %w", err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("end what a loss names: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	losses, err = storeLosses(ctx, tx, losses)
	if err != nil || len(losses) == 0 {
		return err
	}
	var counts []accesscount.Name
	var ids, persons, projects, limited, revocations, agentTokens []string
	var limitedAt []time.Time
	for _, loss := range losses {
		if loss.AgentToken != "" {
			counts = append(counts, accesscount.AgentToken(loss.AgentToken))
			revocations, agentTokens = append(revocations, loss.ID), append(agentTokens, loss.AgentToken)
			continue
		}
		ids, persons, projects = append(ids, loss.ID), append(persons, loss.Person), append(projects, loss.Project)
		if loss.Person == "" {
			counts = append(counts, accesscount.Project(loss.Project))
		} else {
			counts = append(counts, accesscount.Person(loss.Person))
		}
		if loss.Limited {
			limited, limitedAt = append(limited, loss.Person), append(limitedAt, loss.RecordedAt)
		}
	}
	if err := accesscount.Raise(ctx, tx, counts); err != nil {
		return err
	}
	// These statements begin after the counts are raised, so each sees the tokens and the grants of
	// every trade that the locks waited for.
	var batch pgx.Batch
	batch.Queue(lossPlans)
	if len(limited) > 0 {
		batch.Queue(limitMembers, limited, limitedAt)
	}
	for _, statement := range endGrants {
		batch.Queue(statement, ids, persons, projects)
	}
	for _, statement := range endTokens {
		batch.Queue(statement, ids, persons, projects, revocations, agentTokens)
	}
	batch.Queue(hideLostProjects, persons, projects)
	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
		return fmt.Errorf("end what a loss names: %w", err)
	}
	return tx.Commit(ctx)
}

// maxLostName is the most bytes of a person or a project in a loss. A longer one can fail the whole
// request each time that it is told: the primary key of access_counts holds at most 2,704 bytes.
const maxLostName = 2048

// namedLosses answers those of losses that Dispatch's own table takes and access_counts can hold, with
// each person as record.CanonicalLogin spells it.
func namedLosses(losses []wire.AccessLoss) []wire.AccessLoss {
	var named []wire.AccessLoss
	for _, loss := range losses {
		id, err := uuid.Parse(loss.ID)
		person := fold.Login(loss.Person)
		agentToken, unknown := uuid.Parse(loss.AgentToken)
		switch {
		case err != nil, strings.ContainsRune(person+loss.Project, 0):
		case loss.AgentToken != "":
			if unknown == nil && loss.Person == "" && loss.Project == "" && !loss.Limited {
				loss.ID, loss.AgentToken = id.String(), agentToken.String()
				named = append(named, loss)
			}
		case person == "" && (loss.Person != "" || loss.Project == "" || loss.Limited):
		case loss.Limited && loss.Project != "":
		case len(person) > maxLostName, len(loss.Project) > maxLostName:
		default:
			loss.ID, loss.Person = id.String(), person
			named = append(named, loss)
		}
	}
	return named
}

// storeLosses answers those of losses that no request has told before. A request that tells the same
// losses at the same time waits here for this one's end, and then finds them.
func storeLosses(ctx context.Context, tx pgx.Tx, losses []wire.AccessLoss) ([]wire.AccessLoss, error) {
	n := len(losses)
	ids, persons, projects, limited, recorded, agentTokens := make([]string, n), make([]string, n), make([]string, n), make([]bool, n), make([]time.Time, n), make([]string, n)
	for i, loss := range losses {
		ids[i], persons[i], projects[i], limited[i], recorded[i], agentTokens[i] = loss.ID, loss.Person, loss.Project, loss.Limited, loss.RecordedAt, loss.AgentToken
	}
	rows, err := tx.Query(ctx, `insert into access_losses (id, person, project, limited, recorded_at, agent_token)
		select id, person, project, limited, recorded_at, agent_token
			from unnest($1::uuid[], $2::text[], $3::text[], $4::boolean[], $5::timestamptz[], $6::text[]) as told (id, person, project, limited, recorded_at, agent_token) order by id
		on conflict do nothing returning id::text`, ids, persons, projects, limited, recorded, agentTokens)
	if err != nil {
		return nil, fmt.Errorf("store the losses: %w", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("store the losses: %w", err)
	}
	return slices.DeleteFunc(losses, func(loss wire.AccessLoss) bool { return !slices.Contains(stored, loss.ID) }), nil
}

// lossPlans makes PostgreSQL find the tokens of a loss by their expiry. Its own choice rests on the
// last statistics, and those of a time before many tokens expired make it read each of them.
const lossPlans = `select set_config('plan_cache_mode', 'force_custom_plan', true), set_config('enable_seqscan', 'off', true)`

// limitMembers does not compare as_of: Dispatch can have answered that the person is a full member
// between the time that the loss was recorded at and its commit.
const limitMembers = `insert into person_member_kind (person, member_kind, as_of)
	select person, 'restricted', max(recorded_at) from unnest($1::text[], $2::timestamptz[]) as limited (person, recorded_at) group by person
	on conflict (person) do update set member_kind = excluded.member_kind, as_of = excluded.as_of`

// hideLostProjects turns each kept answer that shows a lost project into one that hides it, and so the one
// that there is no such project, which hides nothing. Without the row, an older answer that it outdates
// would count again (store.KeptProjectStanding): that the project is public, or that there is none.
const hideLostProjects = `with named as materialized (select project, person from project_standing
			where (visible or visibility is null) and (project, person) in (
				select kept.project, kept.person from unnest($1::text[], $2::text[]) as loss (person, project)
					join project_standing kept on kept.project = loss.project and (loss.person in (kept.person, '') or kept.visibility is null)
				union all
				select kept.project, kept.person from unnest($1::text[], $2::text[]) as loss (person, project)
					join project_standing kept on kept.person = loss.person and loss.project = '')
			order by project, person for no key update)
		update project_standing kept set visibility = coalesce(kept.visibility, 'private'), visible = false from named where kept.project = named.project and kept.person = named.person`

// lossOfEach joins each row of live, by its person and its projects, with the losses that name it: a
// loss names a row where each part that the loss has fits. No loss has neither part.
const lossOfEach = `live
	cross join unnest(array[coalesce(live.person, ''), '']) as who (person)
	cross join unnest(array_append(coalesce(string_to_array(live.projects, ' '), '{}'), '')) as what (project)
	join unnest($1::uuid[], $2::text[], $3::text[]) as loss (id, person, project)
		on loss.person = who.person collate "C" and loss.project = what.project`

var (
	endGrants = []string{deleteLostGrants("result_grants"), deleteLostGrants("approve_grants")}
	endTokens = []string{endLostTokens("oauth_access_tokens"), endLostTokens("oauth_narrowed_access_tokens")}
)

func deleteLostGrants(table string) string {
	return `with live as (select id as held, lower((extra ->> 'person') collate "C") as person, extra ->> 'projects' as projects from ` + table + `),
		named as materialized (select id from ` + table + ` where id in (select live.held from ` + lossOfEach + `) order by id for update)
		delete from ` + table + ` g using named where g.id = named.id`
}

// endLostTokens also names a token that had ended before, since its connection can still stand. An
// expired one opens nothing, and its login at the hub has ended with it at the latest
// (natscallout.loginEnd). The minute is for the hub's clock. A machine's token that is held for
// somebody (oauthwire.Claims.HeldFor) ends as they are limited, and stays as they lose one project: a
// machine has its projects by the operator's entry. $4 and $5 are the losses of agent tokens and those
// tokens: they are no rows of the first three, where they would name everybody.
func endLostTokens(table string) string {
	return `with live as materialized (
			select signature, request_id, lower((request #>> '{session,extra,person}') collate "C") as person, request #>> '{session,extra,projects}' as projects,
				lower((request #>> '{session,extra,held_for}') collate "C") as holder, request #>> '{session,extra,agent_token}' as agent_token
			from ` + table + ` where expires_at > now() - interval '1 minute'),
		fits as (select live.signature, live.request_id, loss.id from ` + lossOfEach + `
			union all select live.signature, live.request_id, loss.id from live
				join unnest($1::uuid[], $2::text[], $3::text[]) as loss (id, person, project) on loss.person = live.holder collate "C" and loss.project = ''
			union all select live.signature, live.request_id, loss.id from live
				join unnest($4::uuid[], $5::text[]) as loss (id, agent_token) on loss.agent_token = live.agent_token),
		named as materialized (select distinct on (signature) signature, request_id, id from fits order by signature),
		held as materialized (select t.signature from ` + table + ` t join named using (signature) order by t.signature for no key update of t),
		ended as (update ` + table + ` t set active = false from held where t.signature = held.signature and t.active)
		update access_losses l set tokens = l.tokens || names.tokens
			from (select id, array_agg(request_id) as tokens from named group by id) names where l.id = names.id`
}

// LossEnds are the request ids of the tokens that the loss named.
type LossEnds struct {
	Loss   string
	Tokens []string
}

// unwrittenEnds goes by the time at which the broker received the loss. No token lives for two hours, so
// an older row has no connection left to cut. A note can arrive hours after Dispatch recorded it, and
// still names tokens that were good until then.
const unwrittenEnds = `select id::text, tokens from access_losses where tokens <> '{}' and received_at > now() - interval '2 hours' order by id`

// UnwrittenEnds answers each loss whose tokens' connections no copy of the broker has asked yet to be
// cut (EndsWritten).
func (s *Store) UnwrittenEnds(ctx context.Context) ([]LossEnds, error) {
	pool, err := s.besides(Beside.ForEndedRights)
	if err != nil {
		return nil, fmt.Errorf("read the tokens that losses named: %w", err)
	}
	rows, err := pool.Query(ctx, unwrittenEnds)
	if err != nil {
		return nil, fmt.Errorf("read the tokens that losses named: %w", err)
	}
	ends, err := pgx.CollectRows(rows, pgx.RowToStructByPos[LossEnds])
	if err != nil {
		return nil, fmt.Errorf("read the tokens that losses named: %w", err)
	}
	return ends, nil
}

// EndsWritten forgets the tokens of losses, once the ends of each stand in the login's database.
func (s *Store) EndsWritten(ctx context.Context, losses []string) error {
	pool, err := s.besides(Beside.ForEndedRights)
	if err != nil {
		return fmt.Errorf("forget the tokens that losses named: %w", err)
	}
	if _, err := pool.Exec(ctx, `update access_losses set tokens = '{}' where id = any($1)`, losses); err != nil {
		return fmt.Errorf("forget the tokens that losses named: %w", err)
	}
	return nil
}
