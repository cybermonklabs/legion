import { expect } from "bun:test";
import { inline, runOn, storeTest } from "./store-fixture.test-helper";

storeTest("the literal fixture sends both integer bounds to the store", async () => {
  const rows = await runOn(
    "SELECT {from:Int64} AS lo, {to:Int64} AS hi FROM events.fixture",
    { "events.fixture": inline("n UInt8", ["(1)"]) },
    { from: 3_600_200, to: 3_600_550 }
  );
  expect(rows.map(({ lo, hi }) => [Number(lo), Number(hi)])).toEqual([[3_600_200, 3_600_550]]);
});
