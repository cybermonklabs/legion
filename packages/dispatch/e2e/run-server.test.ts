import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("run-server");
const directory = join(import.meta.dir, "..");
const launcher = join(import.meta.dir, "run-server.sh");
const legacy =
  'envoy-dispatch: unknown subcommand "settings"; the subcommands are census, and envoy-dispatch with no argument serves';

async function launch(
  settings: readonly string[],
  inputs: Readonly<Record<string, string>> = {},
  probe?: { readonly exit: number; readonly diagnostic: string },
  stepExit = 0
) {
  const root = scratch();
  const binary = join(root, "dispatch");
  writeFileSync(
    join(root, "settings"),
    JSON.stringify({ settings: settings.map((name) => ({ name })) })
  );
  writeFileSync(join(root, "probe-exit"), String(probe?.exit ?? 0));
  writeFileSync(join(root, "probe-error"), probe?.diagnostic ?? "");
  writeFileSync(join(root, "step-exit"), String(stepExit));
  writeFileSync(
    binary,
    `#!/bin/bash
set -eu
root=$(dirname "$0")
if [ "\${1:-}" = settings ]; then
  printf probed > "$root/probed"
  cat "$root/probe-error" >&2
  if [ "$(cat "$root/probe-exit")" = 0 ]; then cat "$root/settings"; fi
  exit "$(cat "$root/probe-exit")"
fi
if [ "$*" = "migrate --help" ]; then
  env -0 > "$root/help-environment"
  exit "$(cat "$root/probe-exit")"
fi
env -0 > "$root/\${1:-serve}-environment"
printf '%s\\n' "\${1:-serve}" >> "$root/calls"
if [ "\${1:-}" = migrate ]; then exit "$(cat "$root/step-exit")"; fi
`,
    { mode: 0o755 }
  );
  const child = Bun.spawn(["timeout", "--kill-after=2s", "10s", "bash", launcher], {
    cwd: directory,
    env: {
      PATH: process.env.PATH,
      TMPDIR: process.env.TMPDIR,
      DATABASE_URL: "postgres://127.0.0.1/launcher_fixture",
      DISPATCH_E2E_SERVER_BIN: binary,
      DISPATCH_E2E_IAP_SERVER_BIN: binary,
      DISPATCH_E2E_PORT: "17001",
      FAKE_ENVOY_PORT: "17002",
      FAKE_GITHUB_PORT: "17003",
      FAKE_BROKER_PORT: "17004",
      ...inputs,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code === 124 || code === 137) throw new Error(`launcher did not end: ${stderr}`);
  const environmentOf = (call: "help" | "migrate" | "serve") => {
    const environment: Record<string, string> = {};
    const path = join(root, `${call}-environment`);
    if (!existsSync(path)) return environment;
    for (const entry of readFileSync(path, "utf8").split("\0")) {
      const equal = entry.indexOf("=");
      if (equal !== -1) environment[entry.slice(0, equal)] = entry.slice(equal + 1);
    }
    return environment;
  };
  const calls = existsSync(join(root, "calls"))
    ? readFileSync(join(root, "calls"), "utf8").trim().split("\n")
    : [];
  return {
    binary,
    calls,
    code,
    environment: environmentOf("serve"),
    helpEnvironment: environmentOf("help"),
    probed: existsSync(join(root, "probed")),
    served: calls.includes("serve"),
    stderr,
    stepEnvironment: environmentOf("migrate"),
    stdout,
  };
}

const local = { DISPATCH_E2E_EMBEDDER: "1" };
const hooks = ["DISPATCH_TEST_HOOKS", "DISPATCH_TEST_EMBEDDER_OFF", "DISPATCH_TEST_SETTLE_DELAY"];
const iapPair = {
  DISPATCH_E2E_IDENTITY: "iap",
  DISPATCH_E2E_IAP_AUDIENCE: "fixture-audience",
  DISPATCH_E2E_SIGNING_KEY: "fixture-key",
  DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:17008",
  DISPATCH_E2E_PROCESSES: "2",
  DISPATCH_E2E_PORT: "17000",
  DISPATCH_E2E_SERVER_PORT: "17001",
};
const testNames = (env: Readonly<Record<string, string>>) =>
  Object.keys(env)
    .filter((name) => name.startsWith("DISPATCH_TEST_"))
    .sort();

test("the final launch keeps only the test settings the binary lists", async () => {
  const result = await launch(["DISPATCH_TEST_EMBEDDER_OFF", "DISPATCH_TEST_SETTLE_DELAY"]);
  expect(result.code).toBe(0);
  expect(result.served).toBe(true);
  expect(testNames(result.environment)).toEqual([
    "DISPATCH_TEST_EMBEDDER_OFF",
    "DISPATCH_TEST_SETTLE_DELAY",
  ]);
  expect(result.environment.DISPATCH_TEST_EMBEDDER_OFF).toBe("1");
});

test("a hookless binary needs an explicit safe embedder mode before it serves", async () => {
  const result = await launch([], {
    AWS_REGION: "us-east-1",
    AWS_ACCESS_KEY_ID: "synthetic-key",
    AWS_SECRET_ACCESS_KEY: "synthetic-secret",
  });
  expect(result.code).toBe(2);
  expect(result.served).toBe(false);
  expect(result.stderr).toContain(result.binary);
  expect(result.stderr).toContain("DISPATCH_E2E_EMBEDDER");
});

test("a hookless local launch keeps its local embedder and unrelated AWS values", async () => {
  const result = await launch([], {
    ...local,
    AWS_REGION: "us-east-1",
    AWS_ACCESS_KEY_ID: "synthetic",
  });
  expect(result.code).toBe(0);
  expect(result.served).toBe(true);
  expect(testNames(result.environment)).toEqual([]);
  expect(result.environment.DISPATCH_DEV_SIGNIN).toBe("1");
  expect(result.environment.DISPATCH_DEV_EMBEDDER).toBe("1");
  expect(result.environment.AWS_ACCESS_KEY_ID).toBe("synthetic");
});

test("OIDC uses the fake embedder without enabling development sign-in", async () => {
  const result = await launch([], {
    DISPATCH_E2E_EMBEDDER: "fake",
    FAKE_EMBEDDER_PORT: "17005",
    DISPATCH_E2E_SIGNIN: "oidc",
    DISPATCH_E2E_SIGNIN_ISSUER_PORT: "17006",
    DISPATCH_E2E_SIGNIN_CLIENT_ID: "fixture-client",
    DISPATCH_E2E_SIGNIN_CLIENT_SECRET: "fixture-secret",
    DISPATCH_E2E_SIGNIN_GROUP: "fixture-group",
    DISPATCH_E2E_SIGNING_KEY: "fixture-key",
  });
  expect(result.code).toBe(0);
  expect(result.environment.AWS_ENDPOINT_URL_BEDROCK_RUNTIME).toBe("http://127.0.0.1:17005");
  expect(result.environment.DISPATCH_DEV_SIGNIN).toBeUndefined();
  expect(result.environment.DISPATCH_DEV_EMBEDDER).toBeUndefined();
});

test("an OIDC launch cannot turn the development embedder into a safe local mode", async () => {
  const result = await launch([], {
    ...local,
    DISPATCH_E2E_SIGNIN: "oidc",
    DISPATCH_E2E_SIGNIN_ISSUER_PORT: "17006",
    DISPATCH_E2E_SIGNIN_CLIENT_ID: "fixture-client",
    DISPATCH_E2E_SIGNIN_CLIENT_SECRET: "fixture-secret",
    DISPATCH_E2E_SIGNIN_GROUP: "fixture-group",
    DISPATCH_E2E_SIGNING_KEY: "fixture-key",
  });
  expect(result.code).toBe(2);
  expect(result.served).toBe(false);
});

test("a supported older settings table still receives its runtime hooks switch", async () => {
  const result = await launch(hooks, { DISPATCH_E2E_NO_TEST_HOOKS: "0" });
  expect(result.code).toBe(0);
  expect(result.environment.DISPATCH_TEST_HOOKS).toBe("1");
});

test("a managed hookless binary cannot serve under a hooks reset expectation", async () => {
  const result = await launch([], { ...local, DISPATCH_E2E_NO_TEST_HOOKS: "0" });
  expect(result.code).toBe(2);
  expect(result.served).toBe(false);
  expect(result.stderr).toContain("DISPATCH_E2E_NO_TEST_HOOKS=1");
});

test("a declared hookless reset mode admits a hookless binary", async () => {
  const result = await launch([], { ...local, DISPATCH_E2E_NO_TEST_HOOKS: "1" });
  expect(result.code).toBe(0);
  expect(result.served).toBe(true);
});

test("the known legacy unknown-settings response keeps runtime hook compatibility", async () => {
  const result = await launch([], {}, { exit: 2, diagnostic: legacy });
  expect(result.code).toBe(0);
  expect(result.environment.DISPATCH_TEST_HOOKS).toBe("1");
  expect(result.environment.DISPATCH_TEST_EMBEDDER_OFF).toBe("1");
});

test("a binary without the step starts alone", async () => {
  const result = await launch([], {}, { exit: 2, diagnostic: legacy });
  expect(result.code).toBe(0);
  expect(result.calls).toEqual(["serve"]);
  expect(result.environment.DISPATCH_MIGRATE_STEP).toBeUndefined();
});

test("the step makes the server's database ready before the server starts", async () => {
  const result = await launch([], local);
  expect(result.code).toBe(0);
  expect(result.calls).toEqual(["migrate", "serve"]);
  expect(result.stepEnvironment.DATABASE_URL).toBe("postgres://127.0.0.1/launcher_fixture");
  expect(result.stepEnvironment.DISPATCH_WEB_DIST).toBe(result.environment.DISPATCH_WEB_DIST);
  expect(result.environment.DISPATCH_MIGRATE_STEP).toBe("on");
});

test("the step gets the settings of the server", async () => {
  const result = await launch(hooks, local);
  expect(result.stepEnvironment.DISPATCH_TEST_SETTLE_DELAY).toBe(
    result.environment.DISPATCH_TEST_SETTLE_DELAY
  );
  expect(result.stepEnvironment.DISPATCH_SPEC_ROOTS).toBe(result.environment.DISPATCH_SPEC_ROOTS);
  expect(result.stepEnvironment.DISPATCH_SPEC_ROOTS).toBe("STE-1");
});

test("a step that fails serves nothing", async () => {
  const result = await launch([], local, undefined, 3);
  expect(result.code).toBe(3);
  expect(result.calls).toEqual(["migrate"]);
});

test("the IAP pair's step has the settings that make its test executable answer", async () => {
  const result = await launch([], iapPair);
  expect(result.code).toBe(0);
  expect(result.calls).toEqual(["migrate", "serve"]);
  for (const environment of [result.helpEnvironment, result.stepEnvironment]) {
    expect(environment).toMatchObject({
      DISPATCH_E2E_IAP_FIXTURE_SERVE: "1",
      DISPATCH_E2E_IAP_KEY_SET_URL: "http://127.0.0.1:17000/_iap/keys",
      GO_TEST_WRAP: "0",
    });
  }
});

for (const probe of [
  { exit: 127, diagnostic: "loader: a shared object is missing" },
  { exit: 139, diagnostic: "settings: the process crashed" },
  { exit: 2, diagnostic: "settings: configuration inspection failed" },
]) {
  test(`a genuine probe failure (${probe.exit}) never reaches serving`, async () => {
    const result = await launch([], local, probe);
    expect(result.code).toBe(2);
    expect(result.served).toBe(false);
    expect(result.stderr).toContain(probe.diagnostic);
    expect(result.stderr).toContain(result.binary);
  });
}

test("RUM's four settings are omitted together without the intake override", async () => {
  const result = await launch(["DISPATCH_TEST_EMBEDDER_OFF"], {
    DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:17008",
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_PORT: "17000",
    DISPATCH_E2E_SERVER_PORT: "17001",
    DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: "fixture-key",
    DISPATCH_E2E_RUM_FIXTURE: "1",
  });
  expect(result.code).toBe(0);
  expect(
    Object.keys(result.environment).filter((name) => name.startsWith("DISPATCH_RUM_"))
  ).toEqual([]);
  expect(result.environment.DISPATCH_TEST_RUM_INTAKE_ORIGIN).toBeUndefined();
});

test("a supported local RUM fixture and generated models keep their complete groups", async () => {
  const result = await launch(
    [
      ...hooks,
      "DISPATCH_TEST_RUM_INTAKE_ORIGIN",
      "DISPATCH_TEST_MODEL_URL",
      "DISPATCH_TEST_DEFINE_BOUND",
    ],
    {
      DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:17008",
      DISPATCH_E2E_PROCESSES: "2",
      DISPATCH_E2E_PORT: "17000",
      DISPATCH_E2E_SERVER_PORT: "17001",
      DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: "fixture-key",
      DISPATCH_E2E_RUM_FIXTURE: "1",
      DISPATCH_E2E_MODELS: "fake",
      FAKE_MODEL_PORT: "17007",
    }
  );
  expect(result.code).toBe(0);
  for (const name of [
    "DISPATCH_RUM_APPLICATION_ID",
    "DISPATCH_RUM_CLIENT_TOKEN",
    "DISPATCH_RUM_ENV",
    "DISPATCH_RUM_SITE",
  ]) {
    expect(result.environment[name]).toBeDefined();
  }
  expect(result.environment.DISPATCH_TEST_RUM_INTAKE_ORIGIN).toBe("http://127.0.0.1:17000");
  expect(result.environment.DISPATCH_TEST_MODEL_URL).toBe("http://127.0.0.1:17007");
  expect(result.environment.DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT).toBe(
    "stand-in-rewrite-define"
  );
  expect(result.environment.DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT).toBe("stand-in-command-bar");
});

test("dropping generated fake models preserves a complete caller-owned Rewrite model", async () => {
  const root = scratch();
  mkdirSync(join(root, "keys"));
  const key = join(root, "keys", "model");
  writeFileSync(key, "fixture-key");
  const rewrite = {
    DISPATCH_REWRITE_DEFINE_MODEL_KIND: "anthropic",
    DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: "http://127.0.0.1:17008",
    DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: "caller-rewrite",
    DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE: key,
    DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: "1000000",
  };
  const result = await launch([], {
    ...local,
    ...rewrite,
    DISPATCH_E2E_MODELS: "fake",
    FAKE_MODEL_PORT: "17007",
  });
  expect(result.code).toBe(0);
  expect(result.served).toBe(true);
  for (const [name, value] of Object.entries(rewrite)) expect(result.environment[name]).toBe(value);
  expect(
    Object.keys(result.environment).filter((name) => name.startsWith("DISPATCH_COMMAND_BAR_MODEL_"))
  ).toEqual([]);
  expect(result.environment.DISPATCH_TEST_MODEL_URL).toBeUndefined();
});

test("two processes on one database are refused without the bus between them", async () => {
  const pair = {
    DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: "fixture-key",
    DISPATCH_E2E_PORT: "17000",
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_SERVER_PORT: "17001",
  };
  const alone = await launch(hooks, pair);
  expect(alone.code).not.toBe(0);
  expect(alone.served).toBe(false);
  expect(alone.stderr).toContain("DISPATCH_E2E_NATS_URLS");
  const joined = await launch(hooks, { ...pair, DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:17008" });
  expect(joined.code).toBe(0);
  expect(joined.environment.NATS_URLS).toBe("nats://127.0.0.1:17008");
  expect(joined.environment.DISPATCH_NATS_DISABLED).toBeUndefined();
});

test("a refused binary is not asked to migrate the database", async () => {
  const result = await launch([]);
  expect(result.code).toBe(2);
  expect(result.calls).toEqual([]);
});

test("the IAP test executable is never asked for its settings", async () => {
  const result = await launch([], iapPair);
  expect(result.code).toBe(0);
  expect(result.served).toBe(true);
  expect(result.probed).toBe(false);
});
