import os, re
D = os.environ['TMPDIR'] + '/join/claims/packages/envoy/internal/dispatch/'
def rd(f): return open(D+f).read()
def wr(f,s): open(D+f,'w').write(s)
def edit(f, pairs):
    s = rd(f)
    for a,b in pairs:
        n = s.count(a)
        if n != 1: print('COUNT', n, f, a[:90].replace('\n','|'))
        s = s.replace(a,b)
    wr(f,s)
edit('delivery/item_claim_query.go', [
 ('	repo, number, heads, deliveries, saved, words string\n','	repo, number, heads, saved, words string\n'),
 ('		repo: repo, number: number, heads: "public.pull_request_heads",\n		deliveries: "public.delivery_pull_requests", saved: "public.pull_request_items",\n','		repo: repo, number: number, heads: "public.pull_request_heads", saved: "public.pull_request_items",\n'),
 ('''), deliveries as materialized (
    select n.repo, d.title, d.issue_key, d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
        d.attribution_commit_keys, d.attribution_body_trailer_keys, d.attribution_commit_trailer_keys,
        d.attribution_title_only_keys, d.attribution_head_repo,
        ` + itemClaimDeliveryUnread + ` as unread
    from ` + source.deliveries + ` d, norm n
    where regexp_replace(lower(d.repo), '\\.git$', '') = n.repo and d.number = ` + source.number + `
), saved as''','''), saved as'''),
 ('''    select false as present, d.url, d.attribution_title_keys as title_keys, d.attribution_cited_issues as cited_issues,
        d.attribution_branch_keys as branch_keys, d.attribution_commit_keys as commit_keys,
        d.attribution_body_trailer_keys as body_trailer_keys, d.attribution_commit_trailer_keys as commit_trailer_keys,
        d.attribution_title_only_keys as title_only_keys, d.attribution_head_repo as head_repo
    from deliveries d where not d.unread
    union all
    select s.present, s.own_inputs->>'url', parsed."TitleKeys", parsed."CitedIssues", parsed."BranchKeys", parsed."CommitKeys",
        parsed."BodyTrailerKeys", parsed."CommitTrailerKeys", parsed."TitleOnlyKeys", parsed."HeadRepo"
''','''    select s.present, s.own_inputs->>'url' as url, parsed."TitleKeys" as title_keys, parsed."CitedIssues" as cited_issues,
        parsed."BranchKeys" as branch_keys, parsed."CommitKeys" as commit_keys, parsed."BodyTrailerKeys" as body_trailer_keys,
        parsed."CommitTrailerKeys" as commit_trailer_keys, parsed."TitleOnlyKeys" as title_only_keys, parsed."HeadRepo" as head_repo
'''),
 ('''        select attribution_cited_issues, true from deliveries where unread
        union all
''',''),
 ('''exists (select from heads) or exists (select from deliveries) or exists (select from kept where observed) as observed''','''exists (select from heads) or exists (select from kept where observed) as observed'''),
 ('''        exists (select from deliveries) as has_deliveries,
''',''),
 ('''        case
            when exists (select from heads) then
                exists (select from heads where issue_key is not null and attribution_source in ` + itemClaimOwnSources + `)
            when exists (select from deliveries where issue_key is not null) then
                not exists (
                    select from deliveries d cross join norm n
                    where d.issue_key is not null and (
                        d.unread
                        or not exists (
                            select from public.pull_request_item_pick(
                                d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
                                d.attribution_commit_keys, n.repo, d.attribution_body_trailer_keys,
                                d.attribution_commit_trailer_keys, d.attribution_title_only_keys
                            ) p
                            where p.issue_key = d.issue_key
                                and p.source in ` + itemClaimOwnSources + `
                                and regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\\.git$', '') = n.repo
                        )
                    )
                )
            else false
        end as own_decided
''','''        exists (select from heads where issue_key is not null and attribution_source in ` + itemClaimOwnSources + `) as own_decided
'''),
 ('''attribution_source in ('external_link', 'github_issue_link', 'task_binding'))
        or not s.own_decided and not s.has_heads and exists (select from deliveries where issue_key is not null) as is_linked''','''attribution_source in ('external_link', 'github_issue_link', 'task_binding')) as is_linked'''),
 ('''    select * from words
    union all
    -- A merged pull request without a head row has its title here alone, and until the head that stands was read whole, no later
    -- write takes back a key that the row stored. They add claims, and leave the words unread.
    select false, d.url, coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]),
        d.attribution_cited_issues, d.attribution_branch_keys, d.attribution_commit_keys, d.attribution_body_trailer_keys,
        d.attribution_commit_trailer_keys, d.attribution_title_only_keys, d.attribution_head_repo
    from deliveries d
    cross join decision dec
    cross join lateral public.attribution_keys(d.repo, '', d.title, '', array[]::text[]) ak
    where d.unread and not (dec.has_heads and dec.words_present)` + incomplete + `
''','''    select * from words` + incomplete + `
'''),
 ('''    select issue_key from deliveries where issue_key is not null
    union
''',''),
 ('dec.observed and (dec.has_heads or dec.has_deliveries or dec.kept_words_unread','dec.observed and (dec.has_heads or dec.kept_words_unread'),
 ('''            select d.attribution_cited_issues as urls from deliveries d
            union all
            select kept.own_cited_issues from kept
''','''            select kept.own_cited_issues as urls from kept
'''),
])
s = rd('delivery/item_claim_query.go')
s = re.sub(r"\titemClaimDeliveryUnread = `.*?`\n", '', s); wr('delivery/item_claim_query.go', s)
edit('delivery/item_claim_marks_sql.go', [
 ('''    perform 1 from public.delivery_pull_requests d where regexp_replace(lower(d.repo), '\\.git$', '') = v_repo and d.number = p_number
        order by d.repo collate "C" for no key update;
''',''),
 ('''                where regexp_replace(lower(f.repo), '\\.git$', '') = v_repo and f.number = p_number)
            or exists (select from public.delivery_pull_requests d
                where regexp_replace(lower(d.repo), '\\.git$', '') = v_repo and d.number = p_number))
''','''                where regexp_replace(lower(f.repo), '\\.git$', '') = v_repo and f.number = p_number))
'''),
])
s = rd('delivery/item_claim_marks_triggers.go')
s = re.sub(r"\titemClaimDeliveryInputs = `.*?`\n", '', s, flags=re.S, count=1)
s = re.sub(r"\titemClaimDeliveryKeys = `.*?`\n", '', s, flags=re.S, count=1)
s = re.sub(r"^func itemClaimRemovedDeliveriesSQL\(.*?^}\n\n", '', s, flags=re.S|re.M, count=1)
s = re.sub(r"^create or replace function public\.delivery_pull_requests_item_claims\(\).*?^end \$\$;\n\n", '', s, flags=re.S|re.M, count=1)
s = re.sub(r"\ncreate or replace function public\.projects_item_claims\(\).*?^end \$\$;\n", '', s, flags=re.S|re.M, count=1)
a = s.index("        select regexp_replace(lower(d.repo), '\\.git$', ''), d.number from public.delivery_pull_requests d where d.issue_key = any(v_keys)")
z = s.index("        select i.repo, i.number from named n join public.pull_request_items i", a)
s = s[:a] + s[z:]
s = s.replace('	{"delivery_pull_requests", "delivery_pull_requests_item_claims", []string{"insert", "update", "delete"}},\n','').replace('	{"projects", "projects_item_claims", []string{"update"}},\n','')
wr('delivery/item_claim_marks_triggers.go', s)
s = rd('delivery/item_claims_sql.go')
a = s.index("            union all\n            select pulls.repo, pulls.number, key\n            from pulls join public.delivery_pull_requests d"); z = s.index("        ) stored\n", a)
s = s[:a] + s[z:]
a = s.index("    update public.delivery_pull_requests d\n"); z = s.index("end $$;", a)
s = s[:a].rstrip('\n') + '\n' + s[z:]
s = s.replace("    public.delivery_pull_requests_item_claims(),\n",'').replace("    public.issues_item_claims(),\n    public.projects_item_claims()\n", "    public.issues_item_claims()\n")
s = re.sub(r"^create or replace function public\.pull_request_item_pick\(.*?^\$\$;\n\n", '', s, flags=re.S|re.M, count=1)
s = s.replace("    public.pull_request_item_pick(text, text[], text[], text[], text[], text, text[], text[], text[]),\n",'')
s = re.sub(r"^func itemClaimPickColumns\(\).*?^}\n\n", '', s, flags=re.S|re.M, count=1)
s = s.replace(''' A write of a
-- delivery would also wait for them with the lock of the change log. p_keys''', ''' p_keys''')
wr('delivery/item_claims_sql.go', s)
edit('delivery/item_admission_sql.go', [
 ('func pullRequestItemObserved(repo, number, heads, deliveries string) string {','func pullRequestItemObserved(repo, number, heads string) string {'),
 ('''= ` + repo + ` and h.number = ` + number + `)
				or exists (select from ` + deliveries + ` d where regexp_replace(lower(d.repo), '\\.git$', '') = ` + repo + ` and d.number = ` + number + `))`''','''= ` + repo + ` and h.number = ` + number + `))`'''),
 ('"public.pull_request_heads", "public.delivery_pull_requests")','"public.pull_request_heads")'),
])
edit('delivery/item_protection.go', [('"item_effective_heads", "item_effective_deliveries")','"item_effective_heads")')])
s = rd('delivery/item_protection_answers.go')
s = re.sub(r"\), item_effective_deliveries as \(.*?attribution_inputs_stale boolean\)\n", '', s, flags=re.S, count=1)
s = s.replace('''		repo: repo, number: number, heads: "item_effective_heads", deliveries: "item_effective_deliveries",
		saved: "item_effective_saved", words: "item_answer_words",
''','''		repo: repo, number: number, heads: "item_effective_heads", saved: "item_effective_saved", words: "item_answer_words",
''')
wr('delivery/item_protection_answers.go', s)
s = rd('store/repository_naming.go')
s = re.sub(r"\t\trepositoryLink\{\n\t\t\trows: \"public\.delivery_pull_requests naming_delivery\".*?\n\t\t\},\n", '', s, flags=re.S, count=1)
s = s.replace('	held       string\n	inFunction bool\n','	held       string\n')
wr('store/repository_naming.go', s)
