package core

import (
	"context"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type deliveryInputs struct {
	projects, members                   string
	sessions, pulls, runs, repositories map[string]string
}

type deliveryInputNames struct {
	sessions, pulls, runs, readers []string
	from, to                       *time.Time
	waitingIn, checkedIn, runsIn   *string
}

const ownerComparesDeliveryInputs store.OwnerRule = "compare what decides who may see the rows of a kept delivery view"

const readerProjectsSQL = "array(select jsonb_array_elements_text(reader.sees::jsonb))"

var deliveryInputsSQL = `
	with window_pulls as (` + delivery.WindowPullRequestsSQL("$5::timestamptz", "$6::timestamptz", "$7::text") + `
	), named_sessions as (
		select unnest($1::text[]) as id
		union select session_id from delivery_session_group_members
		union select unnest(sessions) from window_pulls
	), named_pulls as (
		select id, split_part(id, '#', 1) as repo, split_part(id, '#', 2)::int as number
		from (select unnest($2::text[]) as id
			union select lower(repo) || '#' || number from window_pulls
			union select lower(repo) || '#' || number from delivery_pull_requests where unfetchable_at is not null
			union select lower(checked.repo) || '#' || checked.number from (` + delivery.CheckedPullRequestsSQL("$8::text", "$5::timestamptz", "$6::timestamptz") + `
			) checked) named
	), named_runs as (
		select id, split_part(id, '#', 1) as repo, split_part(id, '#', 2)::bigint as run_id
		from (select unnest($3::text[]) as id
			union select shown.repo || '#' || shown.run_id from (` + delivery.WindowRunsSQL("$9::text", "$5::timestamptz", "$6::timestamptz") + `
			) shown) named
	)
	select
		coalesce((select jsonb_agg(key order by key)::text from projects), ''),
		coalesce((select jsonb_agg(jsonb_build_array(group_id, session_id) order by group_id, session_id)::text from delivery_session_group_members), ''),
		coalesce((
			select jsonb_object_agg(named.id, jsonb_build_array(
				held.project_key, held.person, held.owner, held.parties, titled.project_key, titled.owner, titled.parties)::text)
			from named_sessions named
			left join agent_sessions held on held.id = named.id
			left join session_titles titled on titled.session_id = named.id), '{}'),
		coalesce((
			select jsonb_object_agg(pull.id, jsonb_build_array(
				(select jsonb_agg(jsonb_build_array(head.issue_key, ` + storedKeysSQL("head") + `) order by head.repo)
					from pull_request_heads head where head.number = pull.number and lower(head.repo) = pull.repo),
				(select jsonb_build_array(item.item_claim_issue_keys, item.item_claims_unread, item.item_own_claimed, item.item_words_unread)
					from pull_request_items item where item.number = pull.number and item.repo = pull.repo),
				(select jsonb_agg(` + storedKeysSQL("merged") + ` order by merged.repo)
					from delivery_pull_requests merged where merged.number = pull.number and lower(merged.repo) = pull.repo),
				(select ` + storedKeysSQL("deploy") + `
					from pull_request_deploys shipped join deploys deploy on deploy.id = shipped.deploy_id
					where shipped.number = pull.number and shipped.repo = pull.repo))::text)
			from named_pulls pull), '{}'),
		coalesce((
			select jsonb_object_agg(run.id, (select ` + storedKeysSQL("stored") + `::text from delivery_runs stored
				where stored.repo = run.repo and stored.run_id = run.run_id))
			from named_runs run), '{}'),
		coalesce((
			select jsonb_object_agg(reader.sees, jsonb_build_array(` + sortedNamesSQL(store.ClosedRepositoriesSQL(readerProjectsSQL, "true")) + `,
				` + sortedNamesSQL(store.HiddenNamedRepositoriesSQL(readerProjectsSQL, "true")) + `)::text)
			from unnest($4::text[]) as reader(sees)), '{}')`

func storedKeysSQL(row string) string {
	return "jsonb_build_array(" + row + ".target_project_keys, " + row + ".target_owner_required, " + row + ".target_parties, " +
		row + ".source_rule_required, " + row + ".words_unread)"
}

func sortedNamesSQL(names string) string {
	return "(select jsonb_agg(given.name order by given.name) from unnest(" + names + ") as given(name))"
}

func readDeliveryInputs(ctx context.Context, q store.Queryer, named deliveryInputNames) (deliveryInputs, error) {
	var inputs deliveryInputs
	err := store.AsOwnerIn(ctx, q, ownerComparesDeliveryInputs, func(q store.Queryer) error {
		return q.QueryRow(ctx, deliveryInputsSQL, named.sessions, named.pulls, named.runs, named.readers,
			named.from, named.to, named.waitingIn, named.checkedIn, named.runsIn).
			Scan(&inputs.projects, &inputs.members, &inputs.sessions, &inputs.pulls, &inputs.runs, &inputs.repositories)
	})
	return inputs, err
}

func (p *deliveryPopulation) keepInputs(ctx context.Context, tx store.Queryer, viewer model.Viewer, named deliveryInputNames) error {
	p.readFor = viewer
	if _, live := model.SocketReader(ctx); !live {
		return nil
	}
	sees, err := json.Marshal(append([]string{}, viewer.Sees...))
	if err != nil {
		return err
	}
	named.readers = []string{string(sees)}
	p.inputs, err = readDeliveryInputs(ctx, tx, named)
	return err
}

func (kept deliveryInputs) sameIn(now deliveryInputs) bool {
	return kept.projects == now.projects && kept.members == now.members &&
		sameKeysIn(kept.sessions, now.sessions) && sameKeysIn(kept.pulls, now.pulls) &&
		sameKeysIn(kept.runs, now.runs) && sameKeysIn(kept.repositories, now.repositories)
}

func sameKeysIn(kept, now map[string]string) bool {
	for name, keys := range kept {
		if now[name] != keys {
			return false
		}
	}
	return true
}
