import { expect, test } from "bun:test";
import { api } from "../api/client";
import { requestsThatReachedNetwork } from "./network";

// What this row claims is how the suite's network (`network.ts`) answers a read of several
// records (`GET /api/v1/reference-reads`): each member by its single read's api method, called as
// the read is sent, so a member whose method nothing answers still reaches the network and fails
// its test. The row sends its read through `api.getReferenceReads`, as a page's loader does
// (`features/refs/reference-reads-together.ts`).

test("a member whose single read nothing answers still reaches the network and is reported", async () => {
  // No spy answers `api.getAsk`, so the member's own read goes to `fetch`, where no handler
  // answers it and the network errors it. What the read of several then answers for that member
  // is that failure, which this row does not read.
  await api.getReferenceReads(["/api/v1/asks/ask-unmocked"]).catch(() => undefined);
  // Reading the report empties it, so the preload's `afterEach` then finds no request and does
  // not fail this row for the one asserted here.
  expect(requestsThatReachedNetwork()).toEqual(["GET /api/v1/asks/ask-unmocked"]);
});
