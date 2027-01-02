import sys; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,res
D='docs/site/src/content/docs/dispatch/'
res(D+'delivery.md',['writes none.\n'])
put(D+'delivery.md','''A Legion view is `{"kind":"legion","project":"<KEY>"}`, the project's Legion board, or
`{"kind":"legion_issue","issue":"<KEY>-<number>"}`, what Dispatch knows of Legion's work on one issue;
it may resume with `{"seq":"…","revs":{…}}`. An event-feed view is
''','''A Legion view is `{"kind":"legion_issue","issue":"<KEY>-<number>"}`, what Dispatch knows of Legion's
work on one issue; it may resume with `{"seq":"…","revs":{…}}`. An event-feed view is
''')
put(D+'delivery.md','''A page of an older build can still ask for `timeline`, `measures` or `pipeline`. It is answered
`UNKNOWN_VIEW`, and the socket stays open.''','''A page of an older build can still ask for `timeline`, `measures`, `pipeline` or `legion`. It is answered
`UNKNOWN_VIEW`, and the socket stays open.''')
put(D+'delivery.md','''- `error`, with the code `INVALID_FRAME`, `INVALID_PROJECT`, `PROJECT_NOT_FOUND`, `NOT_FOUND` or
  `LEGION_NOT_CONFIGURED`; and
''','''- `error`, with the code `INVALID_FRAME` or `NOT_FOUND`; and
''')
put(D+'delivery.md','''  --view '{"kind":"timeline","window":{"preset":7},"query":""}' --minutes 10
''','''  --view '{"kind":"legion_issue","issue":"<KEY>-<number>"}' --minutes 10
''')
R=D+'running-dispatch.md'
res(R,['O'])
put(R,'Without the fills, searches, issue lists, priorities, session names and the Legion board leave out or misreport','Without the fills, searches, issue lists, priorities and session names leave out or misreport')
