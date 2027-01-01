import sys
d="packages/envoy/internal/dispatch/"
M={
"no-deletion":(d+"github/snippets.go","""		if _, err := tx.Exec(ctx, `with refs as (delete from github_snippet_refs where repository = $1)
			delete from github_snippet_files where repository = $1`, c.Repository); err != nil {
			return false, err
		}
""",""),
"no-id-at-the-last-check":(d+"api/github/github_snippet.go"," && file.RepositoryID == authority.RepositoryID",""),
"unreadable-overwrites-the-id":(d+"github/snippets.go","coalesce(nullif(excluded.repository_id, 0), v.repository_id)","excluded.repository_id"),
"another-id-does-not-end-the-evidence":(d+"github/snippets.go","	if passed || contradicted {","	if contradicted {"),
"another-id-stands":(d+"github/snippets.go","stands := current && !passed && !contradicted","stands := current && !contradicted"),
"the-name-keeps-the-old-id":(d+"github/snippets.go","case when $3 or repository_id = $2 then nullif($2::bigint, 0) end","case when $3 then nullif($2::bigint, 0) when $2 <> 0 then repository_id else repository_id end"),
"claim-before-generation":(d+"github/snippets.go",None,None),
"id-less-recheck":(d+"githubapp/repository_authority.go","	if answer.Data.Repository.ID <= 0 {","	if false {"),
"id-less-file":(d+"githubapp/file_at.go","	if repository.ID <= 0 {","	if false {"),
}
name=sys.argv[1]; p,o,n=M[name]; s=open(p).read()
if name=="claim-before-generation":
    c=s[s.index("		lost := c.held.Check(ctx, tx)\n"):s.index("		stands := generation == result.Generation\n")]
    g=s[s.index("		var generation int64\n		if err := tx.QueryRow(ctx, `select generation from"):s.index(c)]
    s=s.replace(g+c,c+g)
else:
    assert s.count(o)==1,(name,s.count(o)); s=s.replace(o,n)
open(p,"w").write(s)
