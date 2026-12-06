import { expect, test } from "bun:test";
import { retriesUnderKey } from "@legion/contracts/dispatch-api-constants";
import { outage } from "@legion/contracts/http-status";

import { REFUSED_WRITE } from "../threads-design";

/**
 * How the browser rows of Threads' reviewed design force a refused send (dispatch://INFRA-6935,
 * content BOX-12, NEW-19, ST-12): with Dispatch's verdict, which the page's write store takes as
 * the refusal it is, so the box draws its refusal with Retry. An outage - a 5xx, a 408, a 429, a
 * key still in flight - is no refusal: the store sends the write again under its key until
 * Dispatch decides it (`web/src/features/writes/keyed-write.ts`, `writeUnderKey`, which asks the
 * same `retriesUnderKey`). A row that answered a send with a 500 saw it land on the attempt after,
 * or say "Sending…" for as long as it failed it, and never the refusal's line.
 */

test("the rows refuse a send with Dispatch's verdict, which the write store does not send again", () => {
  expect(REFUSED_WRITE.status).toBeGreaterThanOrEqual(400);
  expect(REFUSED_WRITE.status).toBeLessThan(500);
  expect(outage(REFUSED_WRITE.status), "the refusal is an outage").toBe(false);
  expect(
    retriesUnderKey(REFUSED_WRITE.status, REFUSED_WRITE.json.code),
    "the write store sends the refused write again under its key"
  ).toBe(false);
});
