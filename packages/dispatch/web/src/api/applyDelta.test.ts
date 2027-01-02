import { expect, test } from "bun:test";
import type { DeliveryLiveDelta, DeliveryLiveSnapshot } from "@legion/contracts";
import after from "../../../../contracts/fixtures/live/legion_issue_after.json";
import delta from "../../../../contracts/fixtures/live/legion_issue_delta.json";
import snapshot from "../../../../contracts/fixtures/live/legion_issue_snapshot.json";
import { applyDelta, applyRevs } from "./applyDelta";

test("the server's delta applied to its snapshot is the snapshot a page subscribing afterwards gets", () => {
  const held = snapshot as DeliveryLiveSnapshot;
  const next = after as DeliveryLiveSnapshot;
  const change = delta as DeliveryLiveDelta;
  expect(applyDelta(held.body, change)).toEqual(next.body);
  expect(applyRevs(held.revs, change.revs)).toEqual(next.revs);
});
