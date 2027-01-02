p='packages/dispatch/web/src/api/applyDelta.test.ts'
s=open(p).read()
for a,b in ((''' type {
  DeliveryLiveDelta,
  DeliveryLiveSnapshot,
  LegionBoardResponse,
} from''',''' type { DeliveryLiveDelta, DeliveryLiveSnapshot } from'''),('legion_after','legion_issue_after'),('legion_delta','legion_issue_delta'),('legion_snapshot','legion_issue_snapshot'),
('''  const { computed_at: _applied, ...applied } = applyDelta(
    held.body,
    change
  ) as LegionBoardResponse;
  const { computed_at: _next, ...expected } = next.body as LegionBoardResponse;
  expect(applied).toEqual(expected);
''','''  expect(applyDelta(held.body, change)).toEqual(next.body);
''')):
    assert s.count(a)==1,a; s=s.replace(a,b)
open(p,'w').write(s)
