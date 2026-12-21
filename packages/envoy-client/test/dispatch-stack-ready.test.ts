// packages/envoy-client/test/dispatch-stack-ready.test.ts
//
// The Dispatch stack's wait for its server to answer ends at the guard in force, the row's here,
// and names its fact with the tail of the server's log: the server migrates its database as it
// boots, so its time to serve is its host's and its database's speed, which no duration of the
// stack's own could know.

import { describe, expect, test } from "bun:test";
import { chmodSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  dispatchStackEnabled,
  startDispatchStack,
  useDispatchStackDirectory,
} from "./dispatch-stack";

// The row's own guard. Its wait ends 1000 ms before it, the shared wait's least margin, which holds
// the stand-in's stop and the database's forced drop that the start runs before it throws.
const GUARD_MS = 3_000;
const BOOT_LINE = "stand-in Dispatch: booting, and never serving";

const stackDirectory = useDispatchStackDirectory();
const standInDirectory = temporaryDirectory("dispatch-stand-in");

describe.skipIf(!dispatchStackEnabled)("the Dispatch stack's start", () => {
  test(
    "waits for its server to answer until the row's guard, then fails naming it with its log's tail",
    async () => {
      useRowGuard(GUARD_MS);
      // A server that logs one boot line and never answers. Its stop is SIGINT, which a process
      // started in the background of a non-interactive shell (a Bazel deadline's) inherits as
      // ignored, so Bun's own handler takes it, as the real server's Go handler would.
      const server = path.join(standInDirectory, "dispatch");
      writeFileSync(
        server,
        `#!/bin/sh\necho '${BOOT_LINE}'\nexec '${process.execPath}' -e 'process.on("SIGINT", () => process.exit(0)); setInterval(() => {}, 1_000_000)'\n`
      );
      chmodSync(server, 0o755);
      const failure = await startDispatchStack({ work: stackDirectory, server }).then(
        async (stack) => {
          await stack.stop();
          return new Error("the stand-in answered GET /api/v1");
        },
        (error: unknown) => error
      );
      expect(failure).toBeInstanceOf(Error);
      expect((failure as Error).message).toMatch(/^Dispatch was not ready by the guard in force: /);
      expect((failure as Error).message.endsWith(`: ${BOOT_LINE}`)).toBe(true);
    },
    GUARD_MS
  );
});
