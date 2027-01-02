import sys,json,subprocess,os; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,W
drop={'TestAnIssuesLegionReadDropsWhatTheNewestReadNoLongerCarries','TestEachProjectsDaemonAnswersItsOwnIssues','TestPhaseWorkFollowsTheNewestTitleOfASession'}
back={'TestPutProjectDefaultAssigneeRefusesABodyWithoutAssignee','TestMyAnswersUnfilteredUnchanged','TestAPrivateProjectsDaemonOpensItsOutageByItsList'}
F='bazel/casecap/fragments/packages/envoy/internal/dispatch/api/tests/'
for p in ['bazel/test-case-exceptions.tsv']+[F+x for x in ('legion/legion_test.tsv','issues/issues_test.tsv','rest/rest_test.tsv')]:
    m=subprocess.run(['git','-C',W,'show','ec0103ec5a13:'+p],capture_output=True,text=True,check=True).stdout.split('\n')
    L=rd(p).split('\n'); rows=[l for l in L[1:] if l]
    def n(l):
        k=[x for x in l.split('\t') if x.startswith('["')]; return json.loads(k[0])[0] if k else ''
    rows=[l for l in rows if n(l) not in drop]
    rows+= [l for l in m[1:] if l and n(l) in back and l not in rows and ('tests/' in p or 'api/tests' in l.split('\t')[0])]
    wr(p,'\n'.join([L[0]]+sorted(rows))+'\n')
L='packages/envoy/internal/dispatch/legion/'
s=rd(L+'store.go')
i=s.index("// Reported is the daemon's half of what makes an issue a Legion issue (TreeNode)."); j=s.index('func ReadCurrent(')
s=s[:i]+'''// The daemon reports an issue that is in its state, or that Dispatch observed a phase of: an issue with a
// field whose newest row holds a value, which is the newest good read carrying it or a state event giving
// it one, or with a `phase` row at all. Neither a whole read nor a state event writes a first `null`, so a
// field that has a row was once given a value, and an issue that left the daemon's state keeps its `phase`
// row, written `null` when it left, and has no tree, since its `tree` was written `null` with the rest. The
// rows under AdmissionKey belong to no issue (the admission block and the daemon's settings), so they
// report nothing.
'''+s[j:]
wr(L+'store.go',s)
b=rd(L+'BUILD.bazel')
for x in ('        "tree.go",\n','        "tree_test.go",\n'):
    print(b.count(x)); b=b.replace(x,'')
wr(L+'BUILD.bazel',b)
put('packages/envoy/ARCHITECTURE.md','share one live view of a Legion board or issue (`legion`, `legion_issue`; `deliveryLiveSpec.forReader`,','share one live view of an issue\'s Legion state (`legion_issue`; `deliveryLiveSpec.forReader`,')
f='packages/envoy/.changes/unreleased/INFRA-10462-board-Removed-20270101-060000.yaml'
put(f,'''a subscription to it is refused `INVALID_FRAME`. The view `legion_issue` of one issue stays.
  - The refusal `LEGION_NOT_CONFIGURED` is gone with the board.
''','''a subscription to it is refused `UNKNOWN_VIEW`, as one to a deliveries view is, and the socket stays open. The view `legion_issue` of one issue stays.
  - The refusal `LEGION_NOT_CONFIGURED` is gone with the board.
  - The log line of a live view's recompute no longer has `compute_ms`, `read_cards_ms`, `read_priority_ms`, `read_telemetry_ms`, `read_wait_ms` and `read_other_ms`, which told how long the board's reads took.
''')
put('packages/contracts/.changes/unreleased/INFRA-7287-live-views-Removed-20261231-213000.yaml','`DeliveryLiveView` is a `legion` or a `legion_issue` view alone: the live socket','`DeliveryLiveView` is a `legion_issue` view alone: the live socket')
put('packages/envoy/.changes/unreleased/INFRA-10021-delivery-counts-Changed-20261231-230000.yaml','the live views `legion` and `legion_issue` give a reader','the live view `legion_issue` gives a reader')
