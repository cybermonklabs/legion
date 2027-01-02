import { expect, test } from "bun:test";
import type { LegionBoardResponse } from "@legion/contracts";
import after from "../../../../../../contracts/fixtures/live/legion_after.json";
import delta from "../../../../../../contracts/fixtures/live/legion_delta.json";
import snapshot from "../../../../../../contracts/fixtures/live/legion_snapshot.json";
import type { DeliveryLiveDelta, DeliveryLiveSnapshot } from "../../../api/types";
import { applyDelta, applyRevs } from "./applyDelta";

test("the server's delta applied to its snapshot is the snapshot a page subscribing afterwards gets", () => {
  const held = snapshot as DeliveryLiveSnapshot;
  const next = after as DeliveryLiveSnapshot;
  const change = delta as DeliveryLiveDelta;
  const { computed_at: _applied, ...applied } = applyDelta(
    held.body,
    change
  ) as LegionBoardResponse;
  const { computed_at: _next, ...expected } = next.body as LegionBoardResponse;
  expect(applied).toEqual(expected);
  expect(applyRevs(held.revs, change.revs)).toEqual(next.revs);
});
