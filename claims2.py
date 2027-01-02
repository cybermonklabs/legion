import os, re
D = os.environ['TMPDIR'] + '/join/claims/packages/envoy/internal/dispatch/delivery/'
p = D+'attribution.go'; s = open(p).read()
def r(a,b,n=1):
    global s
    c=s.count(a)
    if c!=n: print('COUNT',c,a[:80])
    s=s.replace(a,b)
r("	// ByName holds an issue by its repository's name, reads none of the ids and leaves out the task bindings.\n	ByName bool\n","")
for f in ('held','projectHeld','candidateHeld'):
    s,n=re.subn(r'^func \(c attributionColumns\) '+f+r'\(.*?^}\n\n','',s,count=1,flags=re.S|re.M)
    if n!=1: print('func',f)
r('''	bindings := ""
	if !c.ByName {
		bindings = attributionBindings(c) + `
		union all
		`
	}
''','')
r("		` + bindings + `select l.issue_key as key","		` + attributionBindings(c) + `\n		union all\n		select l.issue_key as key")
r('c.held("c.pr_repo", "c.pr_repo_id")','attributionHeld("c.pr_repo", "c.pr_repo_id")')
r('c.held("n.pr_repo", "n.pr_repo_id")','attributionHeld("n.pr_repo", "n.pr_repo_id")')
r('c.projectHeld("n.pr_check_repo"','attributionProjectHeld("n.pr_check_repo"')
r('''for links that attribute nothing and for the claims
// (pull_request_item_pick).''','for links that attribute nothing.')
a=s.index('var attributionCandidatesQuery = '); z=s.index('\n}\n', s.index('func attributionCandidatesOf('))+3
block=s[a:z]
new=block.replace('''var attributionCandidatesQuery = `with recursive ` + attributionCandidatesOf(attributionOneColumns)

func attributionCandidatesOf(c attributionColumns) string {
	return attributionCitedHeld(c) + `, ` + attributionKeysHeld(c) + `, candidates as (
	` + attributionCandidates(c) + `''','''var attributionCandidatesQuery = `with recursive ` + attributionCitedHeld(attributionOneColumns) + `, ` + attributionKeysHeld(attributionOneColumns) + `, candidates as (
	` + attributionCandidates(attributionOneColumns) + `''').replace('c.candidateHeld(c.CheckRepo, c.HeldRepositoryID, "c.rank")','attributionCandidateHeld(attributionOneColumns.CheckRepo, attributionOneColumns.HeldRepositoryID, "c.rank")')
assert new.endswith('}\n'); new=new[:-2]
s=s[:a]+new+s[z:]
open(p,'w').write(s)
