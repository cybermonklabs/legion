import sys; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put
A='packages/dispatch/web/src/features/delivery/lib/applyDelta.test.ts'
wr(A,'''import { expect, test } from "bun:test";
import after from "../../../../../../contracts/fixtures/live/legion_issue_after.json";
import delta from "../../../../../../contracts/fixtures/live/legion_issue_delta.json";
import snapshot from "../../../../../../contracts/fixtures/live/legion_issue_snapshot.json";
import type { DeliveryLiveDelta, DeliveryLiveSnapshot } from "../../../api/types";
import { applyDelta, applyRevs } from "./applyDelta";

test("the server's delta applied to its snapshot is the snapshot a page subscribing afterwards gets", () => {
  const held = snapshot as DeliveryLiveSnapshot;
  const next = after as DeliveryLiveSnapshot;
  const change = delta as DeliveryLiveDelta;
  expect(applyDelta(held.body, change)).toEqual(next.body);
  expect(applyRevs(held.revs, change.revs)).toEqual(next.revs);
});
''')
L='packages/dispatch/web/src/api/live-socket.test.ts'
put(L,'''      code: "LEGION_NOT_CONFIGURED",
      message: "no Legion daemon",
''','''      code: "INTERNAL_ERROR",
      message: "the subscription could not read the projects its caller sees",
''',2)
put(L,'''    socket.receive({ type: "error", sub, code: "LEGION_NOT_CONFIGURED", message: "no daemon" });
''','''    socket.receive({ type: "error", sub, code: "INTERNAL_ERROR", message: "read failed" });
''')
