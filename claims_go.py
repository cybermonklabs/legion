import re
D='packages/envoy/internal/dispatch/delivery/'
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
CON=re.compile(r'^<<<<<<< .*?\n(.*?)^\|\|\|\|\|\|\| .*?\n(.*?)^=======\n(.*?)^>>>>>>> .*?\n',re.S|re.M)
def solve(p,fs):
    s=rd(p); it=iter(fs)
    s,n=CON.subn(lambda m: next(it)(m.group(1),m.group(3)),s)
    assert n==len(fs),(p,n)
    return s
def one(s,a,b):
    assert s.count(a)==1,(s.count(a),a[:90]); return s.replace(a,b)
ours=lambda o,t:o; theirs=lambda o,t:t



p=D+'item_claims_sql.go'; s=solve(p,[ours,theirs,ours])
s=one(s,"takes its own two the other way round. p_keys and p_addresses are what it is about to store.\n","takes its own two the other way round. p_keys and\n-- p_addresses are what it is about to store.\n")
if "public.pull_request_item_pick(text, text[]" not in s:
    s=one(s,"revoke all on function\n    public.pull_request_item_cited_keys(text, text[]),","revoke all on function\n    public.pull_request_item_pick(text, text[], text[], text[], text[], text, text[], text[], text[]),\n    public.pull_request_item_cited_keys(text, text[]),")
s=one(s,"    public.pull_request_former_heads_item_heads(),\n","    public.pull_request_former_heads_item_heads(),\n    public.delivery_pull_requests_item_claims(),\n")
s=one(s,"    public.issues_item_claims()\nfrom","    public.issues_item_claims(),\n    public.projects_item_claims()\nfrom")
if 'func itemClaimPickColumns' not in s:
    s=one(s,"// linksOfItems renders","""func itemClaimPickColumns() attributionColumns {
	columns := attributionOneColumns
	columns.Number, columns.HeldRepositoryID, columns.CheckRepo, columns.ByName = "0", "0", columns.Repo, true
	return columns
}

// linksOfItems renders""")
wr(p,s)

p=D+'item_claim_marks_triggers.go'
writes='''func itemClaimDeliveryWritesSQL(rows string) string {
	return `select jsonb_agg(jsonb_build_object(
            'repo', n.repo, 'number', d.number, 'head_sha', '',
            'own_issue_keys', array(
                select distinct k.key
                from public.pull_request_item_named_keys('', d.title) ak
                cross join lateral unnest(
                    coalesce(ak.title_keys, '{}'::text[]) || ` + itemClaimDeliveryKeys + `
                    || case when d.issue_key is null then '{}'::text[] else array[d.issue_key] end
                ) k(key)
                order by k.key
            ),
            'own_cited_issues', coalesce(d.attribution_cited_issues, '{}'::text[]),
            'own_unread', n.unread or d.issue_key is not null and not n.own_decided,
            'own_words_unread', case when n.unread or d.issue_key is not null and not n.own_decided
                or not exists (select from public.pull_request_items s
                    where s.repo = n.repo and s.number = d.number and ` + itemClaimInputsWhole + `
                        and s.item_claims_gone_since is null and not s.own_claims_unread and s.own_words_unread is not true) then true end))
        from ` + rows + ` d
        cross join lateral (
            select regexp_replace(lower(d.repo), '\\.git$', '') as repo, ` + itemClaimDeliveryUnread + ` as unread,
                regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\\.git$', '') = regexp_replace(lower(d.repo), '\\.git$', '')
                and exists (
                    select from public.pull_request_item_pick(
                        d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
                        d.attribution_commit_keys, regexp_replace(lower(d.repo), '\\.git$', ''), d.attribution_body_trailer_keys,
                        d.attribution_commit_trailer_keys, d.attribution_title_only_keys
                    ) p
                    where p.issue_key = d.issue_key and p.source in ` + itemClaimOwnSources + `
                ) as own_decided
        ) n`
}

'''
projects='''
create or replace function public.projects_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    -- No item depends on a setting of a project. Only the old delivery record did, and its drop takes this trigger away.
    return null;
end $$;
'''
s=solve(p,[lambda o,t:writes,lambda o,t:projects])
s=one(s,"	itemClaimHeadWrite = `","""	itemClaimDeliveryInputs = `repo, number, title, url, issue_key, attribution_title_keys, attribution_cited_issues, attribution_branch_keys,
                attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys,
                attribution_head_repo, attribution_inputs_stale`
	itemClaimDeliveryKeys = `coalesce(d.attribution_title_keys, '{}'::text[]) || coalesce(d.attribution_branch_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_keys, '{}'::text[]) || coalesce(d.attribution_body_trailer_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_trailer_keys, '{}'::text[]) || coalesce(d.attribution_title_only_keys, '{}'::text[])`
	itemClaimDeliveryUnread = `(d.attribution_inputs_stale or d.attribution_title_keys is null or d.attribution_body_trailer_keys is null
                or d.attribution_head_repo is null or d.attribution_title_only_keys is null or d.attribution_commit_keys is null
                or d.attribution_commit_trailer_keys is null)`
	itemClaimHeadWrite = `""")
trig='''create or replace function public.delivery_pull_requests_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_rows jsonb;
begin
    -- Only a server of the release before writes this table, and nothing reads it. So the item gets what each written row names
    -- and cites, and keeps it after the row is deleted, until a whole read.
    if tg_op = 'INSERT' then
        select jsonb_agg(to_jsonb(d)) into v_rows from new_rows d;
    elsif tg_op = 'UPDATE' then
        select jsonb_agg(to_jsonb(d)) into v_rows from (
            select ` + itemClaimDeliveryInputs + ` from new_rows
            except
            select ` + itemClaimDeliveryInputs + ` from old_rows
        ) d;
    end if;
    if v_rows is not null then
        perform public.maintain_pull_request_item_claims((
        ` + itemClaimDeliveryWritesSQL("jsonb_populate_recordset(null::public.delivery_pull_requests, v_rows)") + `), true);
    end if;
    return null;
end $$;

create or replace function public.issue_external_links_item_claims()'''
s=one(s,"create or replace function public.issue_external_links_item_claims()",trig)
s=one(s,'''	{"issue_external_links", "issue_external_links_item_claims"''','''	{"delivery_pull_requests", "delivery_pull_requests_item_claims", []string{"insert", "update", "delete"}},
	{"issue_external_links", "issue_external_links_item_claims"''')
s=one(s,'''	{"issues", "issues_item_claims", []string{"insert", "update"}},
''','''	{"issues", "issues_item_claims", []string{"insert", "update"}},
	{"projects", "projects_item_claims", []string{"update"}},
''')
wr(p,s)

p=D+'item_admission_sql.go'; s=rd(p)
a="and h.number = ` + number + `))`"
s=one(s,a,"and h.number = ` + number + `)\n				or exists (select from public.pull_request_item_claim_marks m where m.repo = ` + repo + ` and m.number = ` + number + ` and m.head_sha is not null))`")
wr(p,s)
p=D+'item_claims_sql_test.go'; s=rd(p)
s=s.replace('public.projects_item_claims()','public.issues_item_claims()').replace('"function projects_item_claims()"','"function issues_item_claims()"')
wr(p,s)
