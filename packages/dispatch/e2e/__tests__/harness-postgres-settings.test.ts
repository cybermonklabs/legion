/** The settings every server `e2e/harness-postgres.ts` starts takes from the run's shape
 *  (`serverSettings`): under `production` and `production-10x` no `shared_buffers=64MB` and no
 *  `max_parallel_workers_per_gather=0`, so Postgres's defaults apply to those two; on no shape and
 *  under `ci` both; and `jit=off`, the connection limit and every other setting under all four.
 *  The row gives the connections in `DISPATCH_E2E_PG_CONNECTIONS`, as a CI job's step does, so it
 *  runs no `go` and starts no server. */
import { expect, test } from "bun:test";

import { pgConnectionsVariable, serverSettings } from "../harness-postgres";
import { shapeVariable } from "../harness-shape";

/** The connections the row gives: the server's limit is these and Postgres's three superuser
 *  slots. */
const connections = 97;
/** The two settings sized for many small stacks, and either of them at any value. */
const smallStack = ["shared_buffers=64MB", "max_parallel_workers_per_gather=0"];
const eitherAtAnyValue = /^(shared_buffers|max_parallel_workers_per_gather)=/;

/** The settings a server of a run on `shape` starts with, on no shape where it is undefined. */
function startedWith(shape: string | undefined): Promise<string[]> {
  const named = shape === undefined ? {} : { [shapeVariable]: shape };
  return serverSettings({ [pgConnectionsVariable]: String(connections), ...named });
}

test("production and production-10x alone start without shared_buffers=64MB and max_parallel_workers_per_gather=0, and all four with jit=off and every other setting", async () => {
  const none = await startedWith(undefined);
  const ci = await startedWith("ci");
  const production = await startedWith("production");
  const tenfold = await startedWith("production-10x");

  expect(none[0], "the connection limit comes first").toBe(`max_connections=${connections + 3}`);
  for (const setting of [...smallStack, "jit=off"]) {
    expect(none, `no shape starts with ${setting}`).toContain(setting);
  }
  expect(ci, "ci starts as a run on no shape does").toEqual(none);

  const leftOut = none.filter((setting) => !smallStack.includes(setting));
  expect(leftOut, "each setting appears once").toHaveLength(none.length - smallStack.length);
  expect(production, "production starts with every setting but the two").toEqual(leftOut);
  expect(tenfold, "production-10x starts with every setting but the two").toEqual(leftOut);
  for (const started of [production, tenfold]) {
    expect(started).toContain("jit=off");
    expect(
      started.filter((setting) => eitherAtAnyValue.test(setting)),
      "neither of the two at any value, so Postgres's default applies"
    ).toEqual([]);
  }
});
