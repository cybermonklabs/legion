import re,subprocess,difflib
A='packages/envoy/internal/dispatch/api/'
H=re.compile(r'^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',re.M|re.S)
def solve(p,*pick):
    s=open(p).read(); i=iter(pick); n=len(H.findall(s)); assert n==len(pick),(p,n,len(pick))
    def one(m):
        k=next(i); o,t=m[1],m[2]
        return {'o':o,'t':t,'':''}[k] if k in('o','t','') else k(o,t) if callable(k) else k
    s=H.sub(one,s); assert not re.search(r'^(<<<<<<<|=======$|>>>>>>>)',s,re.M),p; open(p,'w').write(s)
lines=lambda pred: (lambda o,t: ''.join(l for l in o.splitlines(True) if pred(l)))
both=lambda a,b: (lambda o,t: ''.join(l for l in o.splitlines(True) if a in l)+''.join(l for l in t.splitlines(True) if b in l))
solve('bazel/casecap/fragments/packages/envoy/internal/dispatch/api/tests/legion/legion_test.tsv',both('SubscriberWhoLoses','RecordPostgres'))
solve('bazel/slow-tests.tsv','')
solve('bazel/test-case-exceptions.tsv','o','o','',both('SubscriberWhoLoses','RecordPostgres'))
solve('bazel/test-size-exceptions.tsv',lines(lambda l:'legion_test_shard_1' in l))
solve('docs/site/src/content/docs/dispatch/for-agents.md',lambda o,t:o.replace("`GET` and `PUT /api/v2/settings/delivery`,\n`GET /api/v2/projects/{key}/legion/board`, and `GET`, `PUT` and\n","`GET` and `PUT /api/v2/settings/delivery`, and `GET`, `PUT` and\n"))
solve('docs/site/src/content/docs/dispatch/running-dispatch.md',lambda o,t:o.replace("`GET` and `PUT /api/v2/settings/delivery`, `GET /api/v2/projects/{key}/legion/board`,\nand `GET`, `PUT` and\n","`GET` and `PUT /api/v2/settings/delivery`, and `GET`, `PUT` and\n"))
for p in (A+'testdata/caller_answers/legion.json',):
    f=lines(lambda l:'/legion/board"' not in l); solve(p,f,f)
solve(A+'testdata/refusal-bytes.json','')
solve(A+'tests/legion/BUILD.bazel','o','','test_parts()\n')
solve(A+'tests/legion/legion_issue_test.go','o')
solve(A+'tests/legion/legion_values_privacy_test.go','t','t')
solve(A+'tests/parts.bzl',lambda o,t:o[o.index('    "board_visibility_test"'):])
solve(A+'tests/routes/conditional_reads_test.go','// TestTheTwoINFRA979ReadsAnswerAnETagAndA304 reads the three /api/v2 GET rows marked Undecoded as the\n// route tour\'s conditional-reads reads every route it walks: the tour leaves those rows out.\n','')
solve(A+'tests/routes/snapshot_grants_legion_test.go','')
solve(A+'tests/sight/auth_gates_test.go','o',lines(lambda l:'Legion board' not in l))
solve(A+'tests/sight/sight_reads_test.go','')
solve(A+'tests/sight/sight_shown_at_test.go',lines(lambda l:'planted111stage' not in l))
solve(A+'apicode/legion_codes.go','t')
solve(A+'core/BUILD.bazel','')
solve(A+'core/server.go',lambda o,t:o.replace(" The Legion board (getLegionBoard) answers the\n	// computed_at of Clock's now and its facts as of it, as the delivery hub computing the same body\n	// does. Nil, which every deployment leaves it, is\n	// clock.Real(), for a server Register builds and for one built directly alike\n	// (server.clock); a test passes a clocktest.Fake and moves it.\n"," Nil, which every\n	// deployment leaves it, is clock.Real(), for a server Register builds and for one built directly alike\n	// (server.clock); a test passes a clocktest.Fake and moves it.\n").split('	// Telemetry reads')[0]+"	// Telemetry reads the event store's views (cmd/dispatch: DISPATCH_CLICKHOUSE_READ_USER beside\n	// DISPATCH_CLICKHOUSE_URL; telemetry.NewReader), nil in a deployment with no ClickHouse or no read\n	// user. No route reads it.\n")
solve(A+'core/bridge_delivery_testhooks.go','','')
solve(A+'core/bridge_issues_testhooks.go',lambda o,t:o[:o.index('type LegionBoardIssueFields')],lambda o,t:o[o.index('func NewRecoverableWrite'):])
solve(A+'core/bridge_shared_testhooks.go','','')
solve(A+'apitest/testserver/server.go',lambda o,t:o.split('\n')[0]+'\n'+t)
solve(A+'apitest/testserver/sight_calls.go','o')
no=lambda o,t:''.join(l for l in o.splitlines(True) if 'ventStore' not in l)
solve(A+'apitest/testserver/routes_v2_tour_fixtures.go',no,no,no,no)
solve(A+'apitest/testserver/read_class_drive.go','o'); solve(A+'apitest/testserver/read_class_drive_v2.go','o')
solve('packages/envoy/internal/dispatch/legion/issue.go','')
solve('packages/envoy/internal/dispatch/legion/store.go',lambda o,t:t.replace('(Intake.pruneHourly),\n// as delivery.PruneChanges keeps delivery_changes from the loop that writes it.\n','(Intake.pruneHourly).\n'))
open(A+'apitest/legion_state.go','w').write(subprocess.run(['git','show','HEAD:'+A+'apitest/legion_board.go'],capture_output=True,text=True,check=True).stdout)
for p in ('packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fissues.json','packages/envoy/.changes/unreleased/pr2731-Added-20261104-004519.yaml'):
    s=open(p).read(); m=H.search(s); a,b=m[1].split(' '),m[2].split(' ')
    for op,i,j,k,l in difflib.SequenceMatcher(None,a,b,False).get_opcodes():
        if op!='equal': print(p[-40:],op,'|',' '.join(a[i:j])[:400],'|=>|',' '.join(b[k:l])[:400])
