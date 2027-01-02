A='packages/envoy/internal/dispatch/'
def sub(p,a,b,n=1):
    s=open(p).read(); assert s.count(a)==n,(p,a[:60],s.count(a)); open(p,'w').write(s.replace(a,b))
p=A+'store/README.md'
sub(p,"In the two Legion views they are the rows of a build: of a project's board (`ReadLegionBoard`) and of an issue's Legion part (`ReadLegionIssue`).\nBoth functions take the pool from their caller, and a route gives them the system pool.\n","In the Legion view they are the rows of a build of an issue's Legion part (`ReadLegionIssue`).\nThat function takes the pool from its caller, and a route gives it the system pool.\n")
sub(p,"and so is each snapshot of a Legion view","and so is each snapshot of the Legion view")
sub(p,"An issue's priority is such a question, because it can come from a hidden issue above: on the request pool the board reads it once more as the owner (`resolvePriorities`), and leaves out whose it is.\n","")
sub(A+'api/core/legion_issue.go',"from content, as ReadLegionBoard does. Its runs_revision counts as the tables' owner\n// on every pool,","from content, which is the system pool for a route and the request\n// pool for a live view whose reader does not see every row. Its runs_revision counts as the tables' owner on every pool,")
sub('packages/envoy/ARCHITECTURE.md','The events view and the two Legion views of a live socket read content','The events view and the Legion view of a live socket read content')
