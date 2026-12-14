/** Job: Playwright starts no JetStream server, so these rows hold the harness's start of one
 *  (`stackBus`, `e2e/harness-bus.ts`) with a stand-in natsd: a natsd that is ready but has not
 *  provisioned the stream is not handed to a stack, and one that has is handed at the port it
 *  reported. */

import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { stackBus } from "../harness-bus";

const makeDirectory = temporaryDirectories("harness-bus-");

// The harness reads the port from natsd's output, not from a socket. Keep the stand-in alive
// after it writes the logs so a refusal must come from the startup bound, not a child exit.
function standInNatsd(provisioned: boolean) {
  const dir = makeDirectory();
  writeFileSync(
    join(dir, "natsd"),
    [
      "#!/bin/sh",
      '[ "$1" = -envoy-stream ] || exit 64',
      "echo 'Listening for client connections on 127.0.0.1:14222'",
      "echo 'Server is ready'",
      ...(provisioned ? ["echo 'natsd: provisioned ENVOY_NOTIFICATIONS'"] : []),
      "exec sleep 60\n",
    ].join("\n"),
    { mode: 0o755 }
  );
  return { dir, env: { DISPATCH_E2E_BROKER_BIN_DIR: dir } };
}

test("a natsd that is ready but has not provisioned is not handed to a stack", async () => {
  const options = standInNatsd(false);
  const attempt = stackBus({ ...options, readyMs: 1_500 })
    .start(0, options.dir)
    .then((bus) => bus.stop());
  await expect(attempt).rejects.toThrow(
    /did not say "natsd: provisioned ENVOY_NOTIFICATIONS" within 1\.5 s.*\n[\s\S]*Server is ready/
  );
});

test("a natsd that has provisioned is handed to a stack at its reported port", async () => {
  const options = standInNatsd(true);
  const bus = await stackBus(options).start(0, options.dir);
  try {
    expect(bus.url).toBe("nats://127.0.0.1:14222");
  } finally {
    await bus.stop();
  }
});
