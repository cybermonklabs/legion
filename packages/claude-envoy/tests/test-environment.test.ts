import { expect, test } from "bun:test"
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("test-environment")

// A Legion pod runs `bun test` with its own Dispatch behind the secrets broker. A session a test
// starts in-process resolves Dispatch from that environment, so a test process that keeps it trades
// a credential at the pod's real broker under the test's session name.
test("a test of this package started with a Legion pod's environment holds none of its broker, Dispatch, Envoy or NATS variables, and keeps its test database", () => {
  const home = scratch()
  writeFileSync(join(home, "machine-token"), "a pod's token\n")
  writeFileSync(join(home, "envoy.json"), "{}\n")
  const pod = {
    DISPATCH_URL: "http://127.0.0.1:9",
    DISPATCH_TOKEN_BROKER: "1",
    AGENT_SECRETS_URL: "http://127.0.0.1:9",
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: join(home, "machine-token"),
    ENVOY_CONFIG_FILE: join(home, "envoy.json"),
    ENVOY_URL: "http://127.0.0.1:9",
    NATS_NKEY_SEED: "a pod's seed",
    DISPATCH_TEST_DATABASE_URL: "postgres://127.0.0.1:9/test",
  }
  const probe = Bun.spawnSync(
    [process.execPath, "test", "./tests/fixtures/dispatch-settings-probe.ts"],
    {
      cwd: join(import.meta.dir, ".."),
      env: {
        ...NO_TRANSPILER_CACHE,
        PATH: process.env["PATH"] ?? "",
        HOME: home,
        PROBE_NAMES: Object.keys(pod).join(","),
        ...pod,
      },
    },
  )
  expect(probe.exitCode, probe.stderr.toString()).toBe(0)
  const printed = probe.stdout
    .toString()
    .split("\n")
    .find((line) => line.startsWith('{"enabled"'))
  expect(JSON.parse(printed ?? "null")).toEqual({
    enabled: false,
    left: ["DISPATCH_TEST_DATABASE_URL"],
  })
})
