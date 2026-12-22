import { expect, test } from "bun:test"
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { refusingOrigin } from "@legion/test-fixtures/refused-port"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("test-environment")

// Why a test process holds none of these: the header of `./no-outside-services-preload.ts`.
test("a test of this package started with a Legion pod's environment holds none of its broker, Dispatch, Envoy or NATS variables, and keeps its fixture inputs and every other variable", () => {
  const home = scratch()
  writeFileSync(join(home, "machine-token"), `${fixtureSecret("tok")}\n`)
  const origin = refusingOrigin()
  // The variables the probe starts with, each of which it reports if the test process still holds
  // it: a Legion pod's broker, Dispatch, Envoy and NATS variables; for each of the preload's four
  // families, an invented name that no list holds, so only the family rule removes it; two fixture
  // inputs; and names that stay beside those: the home directories, a name of no family, and a name
  // that holds a family's word but does not start with it.
  const environment = {
    DISPATCH_URL: origin,
    DISPATCH_TOKEN_BROKER: "1",
    AGENT_SECRETS_URL: origin,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: join(home, "machine-token"),
    AGENT_SECRETS_KEY_DIR: join(home, "keys"),
    AGENT_SECRETS_MACHINE_AUDIENCE: origin,
    AGENT_SECRETS_SESSION: "ses_pod",
    AGENT_SECRETS_PROJECTS: "INFRA",
    AGENT_SECRETS_POOL_AUDIENCE: origin,
    AGENT_SECRETS_POOL_ACCOUNT: "pool@example.invalid",
    AGENT_SECRETS_DEVICE_LOGIN_FILE: join(home, "device-login"),
    AGENT_SECRETS_SIGNIN_DIR: join(home, "signins"),
    AGENT_SECRETS_PERSON: "person@example.invalid",
    AGENT_SECRETS_SIGNIN_ISSUER: origin,
    AGENT_SECRETS_SIGNIN_CLIENT_ID: "client",
    AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: join(home, "client-secret"),
    AGENT_SECRETS_TRADE_ATTEMPT_MS: "50",
    ENVOY_URL: origin,
    NATS_NKEY_SEED: fixtureSecret("seed"),
    ACTIONS_ID_TOKEN_REQUEST_URL: origin,
    ACTIONS_ID_TOKEN_REQUEST_TOKEN: fixtureSecret("actions"),
    PERSON_SIGNIN_TRADE: "0",
    GCE_METADATA_HOST: new URL(origin).host,
    AGENT_SECRETS_UNLISTED: origin,
    DISPATCH_UNLISTED: origin,
    ENVOY_UNLISTED: origin,
    NATS_UNLISTED: origin,
    DISPATCH_TEST_DATABASE_URL: `postgres://${new URL(origin).host}/test`,
    DISPATCH_E2E_FIRST_ROLLOUT_COMMIT: "0".repeat(40),
    HOME: home,
    XDG_STATE_HOME: join(home, "state"),
    PROBE_UNRELATED: "kept",
    X_DISPATCH_Y: "kept",
  }
  const probe = Bun.spawnSync(
    [process.execPath, "test", "./tests/fixtures/dispatch-settings-probe.ts"],
    {
      cwd: join(import.meta.dir, ".."),
      env: {
        ...NO_TRANSPILER_CACHE,
        PATH: process.env["PATH"] ?? "",
        PROBE_NAMES: Object.keys(environment).join(","),
        ...environment,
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
    left: [
      "DISPATCH_TEST_DATABASE_URL",
      "DISPATCH_E2E_FIRST_ROLLOUT_COMMIT",
      "HOME",
      "XDG_STATE_HOME",
      "PROBE_UNRELATED",
      "X_DISPATCH_Y",
    ],
  })
})
