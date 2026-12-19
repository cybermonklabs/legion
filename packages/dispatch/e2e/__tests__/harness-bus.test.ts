import { expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";

import { stackBus } from "../harness-bus";

const makeDirectory = temporaryDirectories("harness-bus-");

// The harness reads the port from natsd's output, not from a socket. Keep the stand-in alive
// after it writes the logs so the start can end only at the caller's stop, not at a child exit.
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
  const log = join(options.dir, "natsd.log");
  const stop = new AbortController();
  let logSaidReady = false;
  let readsAfterReady = 0;
  const attempt = stackBus({
    ...options,
    readAfterCheck: () => {
      if (logSaidReady) readsAfterReady += 1;
    },
  })
    .start(0, options.dir, stop.signal)
    .then((bus) => bus.stop());
  let settled = false;
  const done = () => {
    settled = true;
  };
  attempt.then(done, done);
  // The watcher queues each chunk's write to natsd.log and hands that chunk's whole lines to the
  // start's `see` in one synchronous turn (`watchOutput`, e2e/local-instance-support.ts), and this
  // probe runs on the same thread, so once it reads the whole line the start has seen it. A start
  // that took "Server is ready" for its provisioned line answers the next read with the address
  // and resolves there, or has resolved already at a read before this probe saw the line.
  await until(`a read of the bus's address once ${log} said "Server is ready"`, () => {
    logSaidReady ||= existsSync(log) && readFileSync(log, "utf8").includes("Server is ready\n");
    return readsAfterReady > 0 || settled;
  });
  stop.abort();
  await expect(attempt).rejects.toThrow(
    /before stack 0's bus \(.*\) said "natsd: provisioned ENVOY_NOTIFICATIONS"/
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

test("a DISPATCH_E2E_BROKER_BIN_DIR with no natsd is refused, naming the Bazel target it stands for", async () => {
  const dir = makeDirectory();
  const attempt = stackBus({ dir, env: { DISPATCH_E2E_BROKER_BIN_DIR: dir } }).start(0, dir);
  await expect(attempt).rejects.toThrow(
    `DISPATCH_E2E_BROKER_BIN_DIR=${dir} holds no executable natsd. That variable names the ` +
      "directory of //packages/envoy:dispatch_e2e_binaries, which " +
      ".github/scripts/dispatch-browser-built-inputs.sh hands a Bazel browser target; unset it " +
      "to build natsd here."
  );
});
