select jsonb_agg(jsonb_build_object(
            'repo', n.repo, 'number', d.number, 'head_sha', '',
            'own_issue_keys', array(
                select distinct k.key
                from public.pull_request_item_named_keys('', d.title) ak
                cross join lateral unnest(
                    coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]) || coalesce(d.attribution_branch_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_keys, '{}'::text[]) || coalesce(d.attribution_body_trailer_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_trailer_keys, '{}'::text[]) || coalesce(d.attribution_title_only_keys, '{}'::text[])
                    || case when d.issue_key is null then '{}'::text[] else array[d.issue_key] end
                ) k(key)
                order by k.key
            ),
            'own_cited_issues', coalesce(d.attribution_cited_issues, '{}'::text[]),
            'own_unread', n.unread or d.issue_key is not null and not n.own_decided,
            'own_words_unread', case when n.unread or d.issue_key is not null and not n.own_decided
                or not exists (select from public.pull_request_items s
                    where s.repo = n.repo and s.number = d.number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
                        and s.item_claims_gone_since is null and not s.own_claims_unread and s.own_words_unread is not true) then true end))
        from public.delivery_pull_requests d
        cross join lateral (
            select regexp_replace(lower(d.repo), '\.git$', '') as repo, (d.attribution_inputs_stale or d.attribution_title_keys is null or d.attribution_body_trailer_keys is null
                or d.attribution_head_repo is null or d.attribution_title_only_keys is null or d.attribution_commit_keys is null
                or d.attribution_commit_trailer_keys is null) as unread,
                regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\.git$', '') = regexp_replace(lower(d.repo), '\.git$', '')
                and exists (
                    select from public.pull_request_item_pick(
                        d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
                        d.attribution_commit_keys, regexp_replace(lower(d.repo), '\.git$', ''), d.attribution_body_trailer_keys,
                        d.attribution_commit_trailer_keys, d.attribution_title_only_keys
                    ) p
                    where p.issue_key = d.issue_key and p.source in ('branch', 'title_body', 'title', 'commit_message')
                ) as own_decided
        ) n