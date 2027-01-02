with bm25_probe as materialized (
  with probe_config as (select search_items_bm25_config() as config),
       probe_indexed as (select probe_option.option_value::regconfig as config
                           from pg_catalog.pg_class probe_class
                          cross join lateral pg_catalog.pg_options_to_table(probe_class.reloptions) probe_option
                          where probe_class.oid = pg_catalog.to_regclass('public.search_items_bm25') and probe_option.option_name = 'text_config'),
       probe_words as (select probe_word.lexeme, coalesce(array_length(probe_word.positions, 1), 1) as qf
                         from probe_config cross join lateral unnest(to_tsvector(probe_config.config, $1)) probe_word),
       probe_tokens as (select distinct on (probe_debug.lexemes[1]) probe_debug.lexemes[1] as lexeme, probe_debug.token,
                               probe_parts.parts, probe_parts.length, abs(bm25_text_bm25query_score(probe_debug.token, to_bm25query(probe_debug.token, 'search_items_bm25'))) as s
                          from probe_config cross join lateral ts_debug(probe_config.config, $1) probe_debug
                         cross join lateral (select array_agg(probe_part.lexeme) as parts,
                                                    sum(coalesce(array_length(probe_part.positions, 1), 1)) as length
                                               from unnest(to_tsvector(probe_config.config, probe_debug.token)) probe_part) probe_parts
                         where array_length(probe_debug.lexemes, 1) = 1 and probe_debug.lexemes[1] in (select lexeme from probe_words)
                         order by probe_debug.lexemes[1], length(probe_debug.token)),
       probe_average as (select 0.9 * (40 / nullif(probe_pair.s1, 0) - 1 / nullif(probe_pair.s2, 0))
                                / nullif(1.3 * (1 / nullif(probe_pair.s2, 0) - 1 / nullif(probe_pair.s1, 0)), 0) as avgdl
                           from (select probe_token.s as s1, abs(bm25_text_bm25query_score(probe_token.token || repeat(' zzqxzz', 39), to_bm25query(probe_token.token, 'search_items_bm25'))) as s2
                                   from probe_tokens probe_token
                                  where probe_token.parts = array[probe_token.lexeme] and probe_token.s > 0
                                  order by probe_token.s desc limit 1) probe_pair),
       probe_avgdl as (select (select avgdl from probe_average) as avgdl),
       probe_single as (select probe_token.lexeme, probe_token.s / (1 * 2.2 / (1 + 1.2 * (0.25 + 0.75 * (1) / probe_avgdl.avgdl))) as idf
                          from probe_tokens probe_token cross join probe_avgdl
                         where probe_token.parts = array[probe_token.lexeme]),
       probe_solved as (select probe_token.lexeme,
                               case when probe_token.s = 0 then 0 else coalesce(probe_known.idf,
                                        (probe_token.s - (select coalesce(sum(probe_other.idf * (probe_piece.n * 2.2 / (probe_piece.n + 1.2 * (0.25 + 0.75 * (probe_token.length) / probe_avgdl.avgdl))) * probe_piece.n), 0)
                                                            from (select probe_vector.lexeme, coalesce(array_length(probe_vector.positions, 1), 1) as n
                                                                    from probe_config cross join lateral unnest(to_tsvector(probe_config.config, probe_token.token)) probe_vector) probe_piece
                                                            join probe_single probe_other on probe_other.lexeme = probe_piece.lexeme
                                                           where probe_piece.lexeme <> probe_token.lexeme))
                                        / nullif((probe_own.n * 2.2 / (probe_own.n + 1.2 * (0.25 + 0.75 * (probe_token.length) / probe_avgdl.avgdl))) * probe_own.n, 0)) end as idf
                          from probe_tokens probe_token cross join probe_avgdl
                          left join probe_single probe_known on probe_known.lexeme = probe_token.lexeme
                         cross join lateral (select coalesce(array_length(probe_vector.positions, 1), 1) as n
                                               from probe_config cross join lateral unnest(to_tsvector(probe_config.config, probe_token.token)) probe_vector
                                              where probe_vector.lexeme = probe_token.lexeme) probe_own)
  select probe_query.lexeme, probe_query.qf, probe_solved.idf, probe_avgdl.avgdl,
         (select case when (select probe_index.config from probe_indexed probe_index) = probe_config.config then search_items_bm25_fingerprint(probe_config.config) end
            from probe_config) as stamp
    from probe_words probe_query cross join probe_avgdl left join probe_solved on probe_solved.lexeme = probe_query.lexeme),
     condition_candidates as materialized (
  select w.kind, w.item from public.search_condition_words(querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery)::tsquery, 100001, '500 milliseconds'::interval) w
   where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T'),
     condition_issue as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c)
     and s.ctid = any(array(select c.item from condition_candidates c where c.kind = 'issue'))
     and (s.kind = 'issue') is true and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
   limit 101),
     condition_document as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c)
     and s.ctid = any(array(select c.item from condition_candidates c where c.kind = 'document'))
     and (s.kind = 'document') is true and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
   limit 101),
     condition_comment as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c)
     and s.ctid = any(array(select c.item from condition_candidates c where c.kind = 'comment'))
     and (s.kind = 'comment') is true and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id)) and not ((not (coalesce(($8::jsonb->>'all')::boolean, false) or coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))) and ((s.author->>'kind' = 'system' and s.author->>'id' = 'parent-status-rule') is true))
   limit 101),
     condition_ask as materialized (
  select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
    from search_items s
   where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c)
     and s.ctid = any(array(select c.item from condition_candidates c where c.kind = 'ask'))
     and (s.kind = 'ask') is true and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
   limit 101)
select list, kind, id, written_at
  from (select v.list, c.kind, c.id, c.written_at, v.first, v.second
          from (select kind, id, any_value(written_at) as written_at, any_value(name) as name, bool_or(body) as body,
                       any_value(item) as item, min(score) as score
                  from ((select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from condition_issue matched
  where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c) and (select count(*) from condition_issue) <= 100)
union all
(select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score
   from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
   from search_items s
  where s.kind = 'issue' and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
  order by s.text <@> to_bm25query($1, 'search_items_bm25_issue')
  limit 100) ordered
  where not ($3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c) and (select count(*) from condition_issue) <= 100))
union all
(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from condition_document matched
  where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c) and (select count(*) from condition_document) <= 100)
union all
(select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score
   from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
   from search_items s
  where s.kind = 'document' and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
  order by s.text <@> to_bm25query($1, 'search_items_bm25_document')
  limit 100) ordered
  where not ($3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c) and (select count(*) from condition_document) <= 100))
union all
(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from condition_comment matched
  where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c) and (select count(*) from condition_comment) <= 100)
union all
(select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score
   from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
   from search_items s
  where s.kind = 'comment' and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id)) and not ((not (coalesce(($8::jsonb->>'all')::boolean, false) or coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))) and ((s.author->>'kind' = 'system' and s.author->>'id' = 'parent-status-rule') is true))
  order by s.text <@> to_bm25query($1, 'search_items_bm25_comment')
  limit 100) ordered
  where not ($3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c) and (select count(*) from condition_comment) <= 100))
union all
(select matched.kind, matched.id, matched.written_at, matched.item, matched.name, matched.body, matched.score
   from condition_ask matched
  where $3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c) and (select count(*) from condition_ask) <= 100)
union all
(select ordered.kind, ordered.id, ordered.written_at, ordered.item, ordered.name, ordered.body, ordered.score
   from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body, null::float8 as score
   from search_items s
  where s.kind = 'ask' and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
  order by s.text <@> to_bm25query($1, 'search_items_bm25_ask')
  limit 100) ordered
  where not ($3 <> '' and querytree(regexp_replace($3, '<[0-9]*->|<[0-9]+>', '&', 'g')::tsquery) <> 'T' and (select count(*) <= 100000 and count(*) = count(c.kind) from condition_candidates c) and (select count(*) from condition_ask) <= 100))
union all
(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.kind = 'issue' and (($2 = '' or s.project_key = $2)) is true and s.name <> ''
    and case when numnode(plainto_tsquery('english', $9)) = 0 then false
         when numnode(plainto_tsquery('english', $9)) > 127 then true
         else (select count(*) from (select  from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', $9)
                limit 101) named) > 100 end
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', $9)
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
  order by s.name <@> to_bm25query($9, 'search_items_name_bm25_issue')
  limit 100)
union all
(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.ctid = any(array(select n.ctid from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', $9)
                limit 101))
    and case when numnode(plainto_tsquery('english', $9)) between 1 and 127
         then (select count(*) from (select  from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', $9)
                limit 101) named) <= 100
         else false end
    and (s.kind = 'issue') is true and (($2 = '' or s.project_key = $2)) is true and s.name <> ''
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', $9)
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id)))
union all
(select t.kind, t.id, t.written_at, t.item, t.name, t.body, t.score
   from (select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.kind = 'document' and (($2 = '' or s.project_key = $2)) is true and s.name <> ''
    and case when numnode(plainto_tsquery('english', $10)) = 0 then false
         when numnode(plainto_tsquery('english', $10)) > 127 then true
         else (select count(*) from (select  from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', $10)
                limit 101) named) > 100 end
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', $10)
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
  order by s.name <@> to_bm25query($10, 'search_items_name_bm25_document')
  limit 100) t
   join search_items s on s.ctid = t.item
  where ($3 = '' or (select case when pg_column_size(w.search) + pg_column_size(n.name) - 3 * (length(w.search) + length(n.name)) < 1048576 then n.name || w.search else w.search end
        from (select setweight(s.search, 'D', '{}'::text[]) as search offset 0) w,
             (select to_tsvector('english', a.name)
                     || coalesce(''' '':100'::tsvector || to_tsvector('english', nullif(regexp_replace(a.name, '\.(md|markdown)$', '', 'i'), a.name)), '')
                     || ''' '':100'::tsvector as name
                from artifacts a where a.id = (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end)) n) @@ $3::tsquery))
union all
(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body, null::float8 as score
   from search_items s
  where s.ctid = any(array(select n.ctid from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', $10)
                limit 101))
    and case when numnode(plainto_tsquery('english', $10)) between 1 and 127
         then (select count(*) from (select  from search_items n
                where n.name <> '' and (n.name || '') @@ plainto_tsquery('english', $10)
                limit 101) named) <= 100
         else false end
    and (s.kind = 'document') is true and (($2 = '' or s.project_key = $2)) is true and s.name <> ''
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', $10)
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or (select case when pg_column_size(w.search) + pg_column_size(n.name) - 3 * (length(w.search) + length(n.name)) < 1048576 then n.name || w.search else w.search end
        from (select setweight(s.search, 'D', '{}'::text[]) as search offset 0) w,
             (select to_tsvector('english', a.name)
                     || coalesce(''' '':100'::tsvector || to_tsvector('english', nullif(regexp_replace(a.name, '\.(md|markdown)$', '', 'i'), a.name)), '')
                     || ''' '':100'::tsvector as name
                from artifacts a where a.id = (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end)) n) @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id)))) candidates
                 group by kind, id) c
         cross join lateral (select coalesce(c.score, (select -coalesce((select sum(probe_stat.idf * (stored_count.n * 2.2 / (stored_count.n + 1.2 * (0.25 + 0.75 * (stored_terms.length) / probe_stat.avgdl))) * probe_stat.qf)
                             from bm25_probe probe_stat
                            cross join lateral (select stored_terms.counts[array_position(stored_terms.lexemes, probe_stat.lexeme)] as n) stored_count
                            where stored_count.n is not null), 0)
   from search_items_bm25_terms stored_terms
  where stored_terms.kind = c.kind and stored_terms.id = c.id
    and stored_terms.stamp = (select probe_stamp.stamp from bm25_probe probe_stamp limit 1)
    and (select bool_and(probe_solved_all.idf is not null and (probe_solved_all.idf = 0 or probe_solved_all.avgdl is not null)) from bm25_probe probe_solved_all)), bm25_text_bm25query_score((select candidate_text.text from search_items candidate_text
                                                   where candidate_text.ctid = c.item), to_bm25query($1, 'search_items_bm25'))) as score offset 0) cs
         cross join lateral (select 'keyword' as list, cs.score as first, null::float8 as second
                              where c.body
                             union all
                             select 'title', bm25_text_bm25query_score(c.name, to_bm25query((case when c.kind = 'document' then $10 else $9 end), 'search_items_name_bm25')), cs.score
                              where c.name <> '' and to_tsvector('english', c.name) @@ plainto_tsquery('english', (case when c.kind = 'document' then $10 else $9 end))) v
        union all
        (select 'keyword' as list, 'comment' as kind, candidate.id, candidate.written_at,
          bm25_text_bm25query_score(normalized.text, to_bm25query($1, 'search_items_bm25')) as first, null::float8 as second
   from (select s.id, s.written_at, c.body
          from (select c.id, c.body from public.comments c
                 where numnode(plainto_tsquery('english', $1)) > 0 and (not (coalesce(($8::jsonb->>'all')::boolean, false) or coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false)))
                   and ($5 = '' or $5 = 'parent-status-rule')
                   and c.deleted_at is null and ((c.author->>'kind' = 'system' and c.author->>'id' = 'parent-status-rule') is true)
                 offset 0) c
         cross join lateral (
           select status_item.* from search_items status_item
            where status_item.kind = 'comment' and status_item.id = c.id::text
           offset 0) s
         where ($2 = '' or s.project_key = $2)
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
        offset 0) candidate
   cross join lateral (select public.search_text((select coalesce(string_agg(case
    when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then case when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(b.key, '-', 1))), false)
      then 'Dispatch changed this issue because of an issue.' else line.text end
    when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(b.key, '-', 1))), false) then case
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'moved from `') then '- an issue moved (`include_children`)'
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'removed from ') then '- an issue was removed (`unlink_children`)'
      else '- an issue' end
    when starts_with(line.text, 'Dispatch ') then
      (with intro0 as materialized (select line.text),
    intro1 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro0 i
      cross join lateral (select strpos(i.text, '''s status change of ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 20 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro2 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro1 i
      cross join lateral (select strpos(i.text, ' with ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 6 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro3 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro2 i
      cross join lateral (select strpos(i.text, 'Dispatch removed this issue from ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 33 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro4 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro3 i
      cross join lateral (select strpos(i.text, 'reopened ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 9 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro5 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro4 i
      cross join lateral (select strpos(i.text, 'because ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 8 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ) select text from intro5)
    else line.text end, chr(10) order by line.n), candidate.body)
    from string_to_table(candidate.body, chr(10)) with ordinality line(text, n)
    cross join lateral (select case
      when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then substring(substr(line.text, 38) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)')
      when starts_with(line.text, '- ') then substring(substr(line.text, 3) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?: |$)') end as key) b)) as text offset 0) normalized
   cross join lateral (select public.search_vector('', normalized.text) as search offset 0) projected
  where projected.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery and ($3 = '' or projected.search @@ $3::tsquery)
  order by first, candidate.written_at desc, candidate.id
  limit 100)
        union all
        (select 'keyword' as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = 'issue' and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
  order by s.written_at desc, s.id
  limit 100)
union all
(select 'keyword' as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = 'document' and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
     and ($6::timestamptz is null or s.written_at >= $6)
  order by s.written_at desc, s.id
  limit 100)
union all
(select 'keyword' as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = 'comment' and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or (case when ((not (coalesce(($8::jsonb->>'all')::boolean, false) or coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))) and ((s.author->>'kind' = 'system' and s.author->>'id' = 'parent-status-rule') is true)) then
      (select public.search_vector('', public.search_text((select coalesce(string_agg(case
    when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then case when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(b.key, '-', 1))), false)
      then 'Dispatch changed this issue because of an issue.' else line.text end
    when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(b.key, '-', 1))), false) then case
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'moved from `') then '- an issue moved (`include_children`)'
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'removed from ') then '- an issue was removed (`unlink_children`)'
      else '- an issue' end
    when starts_with(line.text, 'Dispatch ') then
      (with intro0 as materialized (select line.text),
    intro1 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro0 i
      cross join lateral (select strpos(i.text, '''s status change of ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 20 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro2 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro1 i
      cross join lateral (select strpos(i.text, ' with ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 6 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro3 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro2 i
      cross join lateral (select strpos(i.text, 'Dispatch removed this issue from ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 33 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro4 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro3 i
      cross join lateral (select strpos(i.text, 'reopened ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 9 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro5 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro4 i
      cross join lateral (select strpos(i.text, 'because ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 8 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ) select text from intro5)
    else line.text end, chr(10) order by line.n), c.body)
    from string_to_table(c.body, chr(10)) with ordinality line(text, n)
    cross join lateral (select case
      when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then substring(substr(line.text, 38) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)')
      when starts_with(line.text, '- ') then substring(substr(line.text, 3) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?: |$)') end as key) b)))
         from (select (case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (s.id)::uuid end) as id offset 0) c_key join public.comments c on c.id = c_key.id)
      else s.search end) @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
     and ($6::timestamptz is null or s.written_at >= $6)
  order by s.written_at desc, s.id
  limit 100)
union all
(select 'keyword' as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
   from search_items s
  where s.kind = 'ask' and (($2 = '' or s.project_key = $2)) is true and numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($11::text[], $12::text[]) dropped(kind, id))
     and ($6::timestamptz is null or s.written_at >= $6)
  order by s.written_at desc, s.id
  limit 100)) lists
 order by list, first, second, written_at desc, kind, id