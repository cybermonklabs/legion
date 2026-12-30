package accesslist

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

type numbered struct {
	number int64
	hash   string
	body   []byte
}

type database struct {
	body         []byte
	newest       numbered
	noted        bool
	knowsOutside bool
	behind       time.Duration
}

func (d database) owesNumber() bool {
	return d.noted || d.newest.hash != accesswire.Hash(d.body)
}

var databaseSQL = `
	select jsonb_build_object(
		'projects', (select coalesce(jsonb_agg(jsonb_build_object(
				'key', p.key,
				'created_at', p.created_at,
				'state', case when p.visibility <> 'public' then 'private' when switch.state = 'preparing' then 'preparing' else 'public' end,
				'revision', coalesce(switch.revision, 0),
				'named', array(
					select candidate.name from (
						select p.owner as name where p.owner is not null
						union select principal from project_access where project_key = p.key and principal_kind = 'person'
						union select member.person from project_access listed
							join access_group_members member on member.group_name = listed.principal
							where listed.project_key = p.key and listed.principal_kind = 'group') candidate
					where ` + accessrule.PersonSeesProjectSQL("candidate.name", "'restricted'", "p") + `),
				'owner', coalesce(p.owner, ''),
				'people', array(select principal from project_access where project_key = p.key and principal_kind = 'person'),
				'groups', array(select principal from project_access where project_key = p.key and principal_kind = 'group'))), '[]')
			from projects p
			left join lateral (select revision, state from project_privacy_preparations
				where project_key = p.key order by revision desc limit 1) switch on true),
		'groups', (select coalesce(jsonb_agg(jsonb_build_object(
				'name', g.name,
				'owner', g.owner,
				'members', array(select person from access_group_members where group_name = g.name))), '[]')
			from access_groups g),
		'limited', array(select email from people where member_kind <> 'full')),
		coalesce(newest.number, 0), coalesce(newest.hash, ''),
		exists (select from access_list_changes),
		exists (select from access_lists where number = $1 and hash = $2),
		coalesce(extract(epoch from clock_timestamp() - (select min(made_at) from access_lists
			where number > coalesce((select max(number) from access_lists where stored_at is not null), 0))), 0)::float8
	from (select) one
	left join (select number, hash from access_lists order by number desc limit 1) newest on true`

func readDatabase(ctx context.Context, q store.Queryer, stands outside) (database, error) {
	var read database
	var parts []byte
	var behind float64
	err := q.QueryRow(ctx, databaseSQL, stands.record.Number(), stands.record.Hash()).
		Scan(&parts, &read.newest.number, &read.newest.hash, &read.noted, &read.knowsOutside, &behind)
	if err != nil {
		return database{}, fmt.Errorf("read who may see which project: %w", err)
	}
	var list accesswire.List
	if err := json.Unmarshal(parts, &list); err != nil {
		return database{}, fmt.Errorf("read who may see which project: %w", err)
	}
	if read.body, err = accesswire.Encode(list); err != nil {
		return database{}, err
	}
	read.newest.body = read.body
	read.behind = time.Duration(behind * float64(time.Second))
	return read, nil
}

func giveNumber(ctx context.Context, tx pgx.Tx, now database, stands outside) (numbered, error) {
	given := numbered{hash: accesswire.Hash(now.body), body: now.body}
	above := int64(0)
	if stands.signed {
		above = stands.record.Number()
	}
	if err := tx.QueryRow(ctx, `
		insert into access_lists (number, hash, made_at, holds_change)
		values (greatest($1::bigint, $2::bigint, (extract(epoch from clock_timestamp()) * 1000000)::bigint) + 1, $3, clock_timestamp(), $4)
		returning number`, now.newest.number, above, given.hash, now.noted || now.newest.number == 0).Scan(&given.number); err != nil {
		return numbered{}, fmt.Errorf("number the access list: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from access_list_changes`); err != nil {
		return numbered{}, fmt.Errorf("take the notes that the access list %d holds: %w", given.number, err)
	}
	return given, nil
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func markStored(ctx context.Context, q execer, list numbered) error {
	if _, err := q.Exec(ctx, `update access_lists set stored_at = clock_timestamp() where number = $1 and stored_at is null`, list.number); err != nil {
		return fmt.Errorf("note that the access list %d stands outside the database: %w", list.number, err)
	}
	return nil
}

type known struct {
	Number int64  `json:"number"`
	Hash   string `json:"hash"`
}

func readBeside(ctx context.Context, q store.Queryer, list numbered) (beside, error) {
	stands := beside{Number: list.number, Hash: list.hash}
	var earlier []byte
	if err := q.QueryRow(ctx, `
		select coalesce(max(number) filter (where confirmed), 0),
			coalesce(jsonb_agg(jsonb_build_object('number', number, 'hash', hash) order by number)
				filter (where number < $1 and made_at >= (select made_at from access_lists where number = $1) - interval '30 days'), '[]')
		from access_lists where number <= $1`, list.number).Scan(&stands.Confirmed, &earlier); err != nil {
		return beside{}, fmt.Errorf("read the earlier access lists: %w", err)
	}
	if err := json.Unmarshal(earlier, &stands.Known); err != nil {
		return beside{}, fmt.Errorf("read the earlier access lists: %w", err)
	}
	return stands, nil
}
