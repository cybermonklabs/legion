A='packages/envoy/internal/dispatch/'
def sub(p,a,b,n=1):
    s=open(p).read(); assert s.count(a)==n,(p,a[:60],s.count(a)); open(p,'w').write(s.replace(a,b))
sub(A+'api/core/legion_issue.go','''// ReadLegionIssue reads the Legion state of an issue from content, which is the system pool for a route and the request
// pool for a live view whose reader does not see every row. Its runs_revision counts as the tables' owner on every pool, because a route and a live view have to give one reader the same number.
''','''// ReadLegionIssue reads the Legion state of an issue from content, which is the system pool for a route and the request pool for a live
// view whose reader does not see every row. Its runs_revision counts as the tables' owner on every pool, because a route and a live view
// have to give one reader the same number.
''')
sub(A+'api/tests/sight/live_visibility_test.go','drop the refusals of seenBy and holdSubsLocked and he is sent both Legion views.','drop the refusals of seenBy and holdSubsLocked and he is sent the Legion view.')
