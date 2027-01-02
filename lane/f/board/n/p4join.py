import re,runpy
N='/legion/scratch/tmp/i10462/f/board/n/'
SOLVE=dict(runpy.run_path(N+'p3join.py')['SOLVE'])
L=runpy.run_path(N+'live4.py'); SOLVE.update(L['SOLVE']); one=L['one']
A='packages/envoy/internal/dispatch/'
def cut(*rows):
    def f(t,m):
        for r in rows: m=one(m,r,'')
        return m
    return f
def drives(t,m):
    a=m.index('\t"GET /api/v1/projects/{key}/legion/board": {Target:'); b=m.index('\t"GET /api/v2/issues/{key}/workflow": {\n',a)
    gone=m[a:b]; assert gone.count('legion/observations')==2 and gone.count('{key}/')==2,gone
    return one(m[:a]+m[b:],'\t"GET /api/v2/projects/{key}/legion/board":  {From: "GET /api/v1/projects/{key}/legion/board"},\n','')
def calls(t,m): return one(m,'strings.HasSuffix(pattern, "/legion/observations"), ','')
def legion(t,m):
    m=L['build'](t,m)
    for d in ('legion/legiontest','telemetry','telemetry/telemetrytest'): m=one(m,f'        "//packages/envoy/internal/dispatch/{d}",\n','')
    return one(m,'test_parts(\n    capped_parts = ["board_telemetry_containers_test"],\n    long_parts = ["board_telemetry_containers_test"],\n)\n','test_parts()\n')
def reads(t,m):
    m=one(m,'''// Reader reads the views whose numbers Dispatch shows, as the read login (Config.Read), a user of
// the role legion_dispatch_reader: Dispatch computes no flow number of its own, so each number its
// Legion board shows is a column of one of these reads. Each read is
// one project's, for one viewer (Scope), and reads its view by the sort key of the table under it.
''','''// Reader reads the event store's views as the read login (Config.Read), a user of the role
// legion_dispatch_reader. Each read is one project's, for one viewer (Scope), and reads its view by
// the sort key of the table under it.
''')
    return one(m,'(Config.Reads): Dispatch then shows no flow number.','(Config.Reads).')
T=A+'api/apitest/testserver/'; R=A+'api/apitest/routedrives/'
SOLVE.update({
 T+'module_legion.go':lambda t,m: None,
 T+'sight_calls.go':lambda t,m: m,
 R+'module_legion.go':drives,
 R+'sight_calls.go':calls,
 A+'api/core/BUILD.bazel':cut('        "legion_board.go",\n','        "telemetry_status.go",\n'),
 A+'api/tests/issues/display_trees_routes_test.go':cut('\t{core.LegionBoardCardForTest{}, "Title", plainIssueTitle},\n','\t{core.LegionBoardColumnForTest{}, "Label", plainProgramWords},\n','\t{core.LegionBoardWaitingForTest{}, "Reason", plainProgramWords},\n','\t{core.LegionBoardHeaderForTest{}, "ReadError", plainProgramWords},\n'),
 A+'api/tests/legion/BUILD.bazel':legion,
 A+'telemetry/reads.go':reads,
})
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def router(t,m):
    t,n=H.subn(lambda x:x[2]+x[1],t); assert n==1,n; return t
SOLVE[A+'routes/router_test.go']=router
