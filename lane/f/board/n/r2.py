import sys,json
sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,W
C='packages/contracts/'
put(C+'src/dispatch-api-live.ts','''export type DeliveryLiveView =
  | { readonly kind: "legion_issue"; readonly issue: string };
''','''export type DeliveryLiveView = { readonly kind: "legion_issue"; readonly issue: string };
''')
T=C+'src/live.test.ts'
s=rd(T)
i=s.index('const LEGION_BOARD_KEYS'); j=s.index('const REVISION = ')
s=s[:i]+'''const LEGION_ISSUE_KEYS = allOf<keyof LegionIssueResponse>()([
  "issue",
  "project",
  "configured",
  "state",
  "read",
  "runs_revision",
]);

'''+s[j:]
i=s.index('test("a legion view\'s snapshot is'); j=s.index('// If this test fails because it is brittle, delete it.\ntest("an error frame')
s=s[:i]+'''test("a legion_issue view's snapshot is the issue's Legion body with a revision for every field", () => {
  for (const frame of [legionIssueSnapshot, legionIssueAfter]) {
    expect(keysOf(frame)).toEqual(sorted(SNAPSHOT_KEYS));
    expect(frame.type).toBe("snapshot");
    expect(frame.seq).toMatch(/^\\d+$/);
    expect(keysOf(frame.body)).toEqual(sorted(LEGION_ISSUE_KEYS));
    expect(keysOf(frame.revs)).toEqual(sorted(REVS_KEYS));
    expect(frame.revs.items).toEqual({});
    expect(frame.revs.maps).toEqual({});
    expect(frame.revs.counts).toEqual({});
    expect(keysOf(frame.revs.fields)).toEqual(sorted(LEGION_ISSUE_KEYS));
    for (const revision of Object.values(frame.revs.fields)) expect(revision).toMatch(REVISION);
  }
});

test("a legion_issue view's delta sends whole each field that moved", () => {
  expect(keysOf(legionIssueDelta)).toEqual(sorted(DELTA_KEYS));
  expect(legionIssueDelta.type).toBe("delta");
  expect(legionIssueDelta.seq).toMatch(/^\\d+$/);
  expect(legionIssueDelta.items).toEqual({});
  expect(legionIssueDelta.maps).toEqual({});
  expect(legionIssueDelta.counts).toEqual({});
  expect(Object.keys(legionIssueDelta.set).sort()).toEqual(["read", "state"]);
  expect(keysOf(legionIssueDelta.revs)).toEqual(sorted(REV_CHANGE_KEYS));
  expect(keysOf(legionIssueDelta.revs.fields)).toEqual(keysOf(legionIssueDelta.set));
  for (const revision of Object.values(legionIssueDelta.revs.fields))
    expect(revision).toMatch(REVISION);
});

'''+s[j:]
wr(T,s)
put(T,'''    sub: "legion-1",
    code: "LEGION_NOT_CONFIGURED",
    message:
      "this project has no Legion daemon; set one through PUT /api/v2/projects/{key}/legion/daemon",
''','''    sub: "legion-issue-1",
    code: "NOT_FOUND",
    message: "not found",
''')
F=C+'fixtures/live/'
import subprocess
def raw(n): return rd(F+n)
snap=json.loads(raw('legion_issue_snapshot.json')); d=json.loads(raw('legion_issue_delta.json'))
after=json.loads(json.dumps(snap)); after['seq']=d['seq']; after['changed_at']=d['changed_at']
after['body'].update(d['set']); after['revs']['fields'].update(d['revs']['fields'])
out=json.dumps(after,indent=2,ensure_ascii=False)
assert json.dumps(snap,indent=2,ensure_ascii=False)==raw('legion_issue_snapshot.json').rstrip('\n'), 'the fixture form differs'
end='\n' if raw('legion_issue_snapshot.json').endswith('\n') else ''
wr(F+'legion_issue_after.json',out+end)
e=raw('error.json'); print(repr(e))
wr(F+'error.json',json.dumps({"type":"error","sub":"legion-issue-1","code":"NOT_FOUND","message":"not found"},indent=2)+('\n' if e.endswith('\n') else ''))
