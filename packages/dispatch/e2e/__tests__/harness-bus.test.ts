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
