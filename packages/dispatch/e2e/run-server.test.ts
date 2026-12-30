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
  probe?: { readonly exit: number; readonly diagnostic: string }
) {
  const root = scratch();
  const binary = join(root, "dispatch");
  writeFileSync(
    join(root, "settings"),
    JSON.stringify({ settings: settings.map((name) => ({ name })) })
  );
  writeFileSync(join(root, "probe-exit"), String(probe?.exit ?? 0));
  writeFileSync(join(root, "probe-error"), probe?.diagnostic ?? "");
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
env -0 > "$root/environment"
printf serving > "$root/serving"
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
  const environment: Record<string, string> = {};
  if (existsSync(join(root, "environment"))) {
    for (const entry of readFileSync(join(root, "environment"), "utf8").split("\0")) {
      const equal = entry.indexOf("=");
      if (equal !== -1) environment[entry.slice(0, equal)] = entry.slice(equal + 1);
    }
  }
  return {
    binary,
    code,
    environment,
    probed: existsSync(join(root, "probed")),
    served: existsSync(join(root, "serving")),
    stderr,
    stdout,
  };
}

const local = { DISPATCH_E2E_EMBEDDER: "1" };
const hooks = ["DISPATCH_TEST_HOOKS", "DISPATCH_TEST_EMBEDDER_OFF", "DISPATCH_TEST_SETTLE_DELAY"];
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

test("with the fake embedder, the server holds the fixture's AWS values and none of the caller's", async () => {
  const result = await launch([], {
    AWS_ACCESS_KEY_ID: "caller-key",
    AWS_ENDPOINT_URL_BEDROCK_RUNTIME: "https://bedrock.example",
    AWS_SESSION_TOKEN: "caller-token",
    AWS_PROFILE: "caller-profile",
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
  expect(result.environment.AWS_ACCESS_KEY_ID).toBe("e2e");
  expect(result.environment.AWS_ENDPOINT_URL_BEDROCK_RUNTIME).toBe("http://127.0.0.1:17005");
  expect(result.environment.AWS_SESSION_TOKEN).toBeUndefined();
  expect(result.environment.AWS_PROFILE).toBeUndefined();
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

test("a launch initializes the configured document delete flag file", async () => {
  const flag = join(scratch(), "delete-flag");
  writeFileSync(flag, "on");
  const result = await launch([], {
    ...local,
    DISPATCH_E2E_SERVER_DOCUMENT_DELETE_FILE: flag,
    DISPATCH_E2E_DOCUMENT_DELETE_MODE: "project:CORE",
  });
  expect(result.code, result.stderr).toBe(0);
  expect(result.environment.DISPATCH_DOCUMENT_DELETE_FILE).toBe(flag);
  expect(readFileSync(flag, "utf8")).toBe("project:CORE\n");
});

test("a launch with only an inherited reader flag path creates its own flag file", async () => {
  const root = scratch();
  const liveFlag = join(root, "live-flag");
  writeFileSync(liveFlag, "on\n");
  const result = await launch([], {
    ...local,
    DISPATCH_E2E_DOCUMENT_DELETE_FILE: liveFlag,
    DISPATCH_E2E_SERVER_TMPDIR: root,
  });
  expect(result.code, result.stderr).toBe(0);
  const flag = result.environment.DISPATCH_DOCUMENT_DELETE_FILE;
  expect(flag).toStartWith(`${root}/`);
  expect(flag).not.toBe(liveFlag);
  expect(readFileSync(flag, "utf8")).toBe("off\n");
  expect(readFileSync(liveFlag, "utf8")).toBe("on\n");
});

test("the known legacy unknown-settings response keeps runtime hook compatibility", async () => {
  const result = await launch([], {}, { exit: 2, diagnostic: legacy });
  expect(result.code).toBe(0);
  expect(result.environment.DISPATCH_TEST_HOOKS).toBe("1");
  expect(result.environment.DISPATCH_TEST_EMBEDDER_OFF).toBe("1");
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

test("a refused binary is not asked to migrate the database", async () => {
  const result = await launch([], { DISPATCH_E2E_MIGRATE_STEP: "1" });
  expect(result.code).toBe(2);
  expect(result.served).toBe(false);
});

test("the IAP test executable is never asked for its settings", async () => {
  const result = await launch([], {
    DISPATCH_E2E_IDENTITY: "iap",
    DISPATCH_E2E_IAP_AUDIENCE: "fixture-audience",
    DISPATCH_E2E_SIGNING_KEY: "fixture-key",
    DISPATCH_E2E_PROCESSES: "2",
    DISPATCH_E2E_PORT: "17000",
    DISPATCH_E2E_SERVER_PORT: "17001",
  });
  expect(result.code).toBe(0);
  expect(result.served).toBe(true);
  expect(result.probed).toBe(false);
});
