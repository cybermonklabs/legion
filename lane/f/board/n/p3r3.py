import re,subprocess
A='packages/envoy/internal/dispatch/'
def sub(p,a,b,n=1):
    s=open(p).read(); assert s.count(a)==n,(p,a[:60],s.count(a)); open(p,'w').write(s.replace(a,b))
sub(A+'routes/v2/ended/GET%20%2Fapi%2Fv2%2Fprojects%2F%7Bkey%7D%2Flegion%2Fboard','none','GET /api/v2/issues/{key}?include=legion')
open('packages/envoy/.changes/unreleased/INFRA-10462-board-Removed-20270101-060000.yaml','w').write('''kind: Removed
body: |-
  Dispatch no longer serves a project's Legion board.
  - `GET /api/v1/projects/{key}/legion/board` answers `410 API_V1_ENDED`, and `GET /api/v2/projects/{key}/legion/board` answers `410 API_ROUTE_ENDED`. Each names `GET /api/v2/issues/{key}?include=legion`, which gives one issue's Legion state.
  - The refusal `LEGION_NOT_CONFIGURED` is gone with the board.

  No page or route reads the event store now, so `DISPATCH_CLICKHOUSE_READ_USER` and `DISPATCH_CLICKHOUSE_READ_PASSWORD` can stay unset. Dispatch still takes them, and its `worker` role still applies the store's migrations.
time: 2027-01-01T06:00:00Z
custom:
  Issue: INFRA-10462
''')
open('packages/contracts/.changes/unreleased/INFRA-10462-board-Removed-20270101-060000.yaml','w').write('''kind: Removed
body: |-
  The Dispatch OpenAPI documents no longer have a project's Legion board, and the schemas that only it used are gone. The refusal code `LEGION_NOT_CONFIGURED` is gone.
time: 2027-01-01T06:00:00Z
custom:
  Issue: INFRA-10462
''')
sub('packages/envoy/.changes/unreleased/INFRA-10462-live-legion-Removed-20270102-010500.yaml',"  - `GET /api/v1/projects/{key}/legion/board` and `GET /api/v2/projects/{key}/legion/board` still give the board.\n",'')
p=A+'api/tests/legion/legion_issue_blocker_privacy_test.go'
sub(p,'		"the v1 Legion part":   get("/api/v1/issues/" + issue + "/legion"),\n','')
s=open(p).read(); i=s.index('func readerFrame('); j=s.index('\n}\n\n',i)+3; open(p,'w').write(s[:i]+s[j:].lstrip('\n'))
