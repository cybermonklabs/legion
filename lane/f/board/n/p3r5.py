import re,shutil
A='packages/envoy/internal/dispatch/'
def sub(p,a,b,n=1):
    s=open(p).read(); assert s.count(a)==n,(p,a[:60],s.count(a)); open(p,'w').write(s.replace(a,b))
p=A+'api/apitest/testserver/module_legion.go'
s=open(p).read(); i=s.index('	"GET /api/v1/projects/{key}/legion/board": {'); j=s.index('	"GET /api/v2/issues/{key}/workflow": {',i); s=s[:i]+s[j:]
s=re.sub(r'\t"GET /api/v2/projects/\{key\}/legion/board": [^\n]*\n','',s); open(p,'w').write(s)
p=A+'api/tests/parts.bzl'
sub(p,'''    "board_visibility_test": _part(
        ["board_visibility"],
        limit = _SHORT,
        check = _SKIPS_CHECK,
    ),
''','')
shutil.rmtree(A+'api/tests/legion/test_membership/board_telemetry')
p=A+'store/README.md'
sub(p,"In the two Legion views they are the rows of a build: of a project's board (`ReadLegionBoard`) and of an issue's Legion part (`ReadLegionIssue`).\nBoth functions take the pool from their caller, and a route gives them the system pool.\n","In the Legion view they are the rows of a build of an issue's Legion part (`ReadLegionIssue`).\nThat function takes the pool from its caller, and a route gives it the system pool.\n")
sub(p,"and so is each snapshot of a Legion view","and so is each snapshot of the Legion view")
sub(p,"An issue's priority is such a question, because it can come from a hidden issue above: on the request pool the board reads it once more as the owner (`resolvePriorities`), and leaves out whose it is.\n","")
sub(A+'api/core/legion_issue.go',"from content, as ReadLegionBoard does. Its","from content, which is the system pool for a route and the request pool for a live view of a limited reader. Its")
p=A+'api/tests/sight/sight_plant_work_test.go'
sub(p,'plantBoard','plantLegionState'); sub(p,'seed the boards: HIDDEN','seed the Legion state: HIDDEN'); sub(p,"the boards' cards","the issues' Legion state"); sub(p,'_, card := range','_, observed := range'); sub(p,'card[0], card[1]','observed[0], observed[1]')
sub(A+'api/tests/sight/sight_plant_test.go','plantBoard','plantLegionState')
