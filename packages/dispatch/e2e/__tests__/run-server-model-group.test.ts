import { beforeAll, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// `e2e/run-server.sh` gives the server Rewrite and Define's model group, read before the script
// removes every inherited `DISPATCH_*` variable: a caller's own `DISPATCH_REWRITE_DEFINE_MODEL_*`
// group where the caller sets one, else the stand-in model's where `FAKE_MODEL_PORT` names it, and
// with the stand-in's a 10-second bound on a Define (`DISPATCH_TEST_DEFINE_BOUND`) unless the
// caller sets its own. A stand-in server binary prints what it got.
const runServer = fileURLToPath(new URL("../run-server.sh", import.meta.url));
// Resolved, since the script makes a relative key file absolute against bash's own $PWD, which a
// child given no PWD takes from getcwd().
const directory = temporaryDirectory("run-server-model-group", { real: true });
const binary = join(directory, "envoy-dispatch");
const printed = [
  "DISPATCH_REWRITE_DEFINE_MODEL_KIND",
  "DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT",
  "DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT",
  "DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE",
  "DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE",
  "DISPATCH_COMMAND_BAR_MODEL_KIND",
  "DISPATCH_COMMAND_BAR_MODEL_ENDPOINT",
  "DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT",
  "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE",
  "DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE",
  "DISPATCH_TEST_MODEL_URL",
  "DISPATCH_TEST_DEFINE_BOUND",
];
const noCardModel = {
  DISPATCH_COMMAND_BAR_MODEL_KIND: "unset",
  DISPATCH_COMMAND_BAR_MODEL_ENDPOINT: "unset",
  DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT: "unset",
  DISPATCH_COMMAND_BAR_MODEL_KEY_FILE: "unset",
  DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE: "unset",
};

beforeAll(() => {
  const lines = printed.map((name) => `echo "${name}=\${${name}-unset}"`);
  writeFileSync(binary, `#!/usr/bin/env bash\n${lines.join("\n")}\n`, { mode: 0o755 });
});

async function serverGroup(env: Record<string, string>): Promise<Record<string, string>> {
  const child = Bun.spawn(["bash", runServer], {
    cwd: directory,
    env: {
      PATH: process.env.PATH ?? "",
      HOME: directory,
      TMPDIR: tmpdir(),
      DATABASE_URL: "postgres://postgres@127.0.0.1:1/never-opened",
      DISPATCH_E2E_PORT: "8777",
      DISPATCH_E2E_SERVER_BIN: binary,
      FAKE_BROKER_PORT: "9024",
      FAKE_ENVOY_PORT: "9021",
      FAKE_GITHUB_PORT: "9022",
      ...env,
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(code, stderr).toBe(0);
  return Object.fromEntries(
    stdout
      .trim()
      .split("\n")
      .map((line) => [line.slice(0, line.indexOf("=")), line.slice(line.indexOf("=") + 1)])
  );
}

test("run-server.sh gives the server the stand-in's group where FAKE_MODEL_PORT names it, and no group where nothing does", async () => {
  const [standIn, ownBound, none] = await Promise.all([
    serverGroup({ FAKE_MODEL_PORT: "9030" }),
    serverGroup({ FAKE_MODEL_PORT: "9030", DISPATCH_TEST_DEFINE_BOUND: "3s" }),
    serverGroup({}),
  ]);
  expect(standIn).toEqual({
    ...noCardModel,
    DISPATCH_REWRITE_DEFINE_MODEL_KIND: "anthropic",
    DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: "unset",
    DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: "stand-in-rewrite-define",
    DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE: "unset",
    DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: "1000000",
    DISPATCH_TEST_MODEL_URL: "http://127.0.0.1:9030",
    DISPATCH_TEST_DEFINE_BOUND: "10s",
  });
  expect(ownBound).toMatchObject({ DISPATCH_TEST_DEFINE_BOUND: "3s" });
  expect(Object.values(none)).toEqual(printed.map(() => "unset"));
});

test("run-server.sh passes a caller's own group to the server in place of the stand-in's, its key file made absolute", async () => {
  const [own, withoutKind] = await Promise.all([
    serverGroup({
      FAKE_MODEL_PORT: "9030",
      DISPATCH_REWRITE_DEFINE_MODEL_KIND: "anthropic",
      DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: "http://model-gateway.example:4000",
      DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: "claude-opus-5-5",
      DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE: "keys/gateway",
      DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: "100000",
    }),
    serverGroup({
      FAKE_MODEL_PORT: "9030",
      DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: "http://model-gateway.example:4000",
    }),
  ]);
  expect(own).toEqual({
    ...noCardModel,
    DISPATCH_REWRITE_DEFINE_MODEL_KIND: "anthropic",
    DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: "http://model-gateway.example:4000",
    DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: "claude-opus-5-5",
    DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE: join(directory, "keys/gateway"),
    DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: "100000",
    DISPATCH_TEST_MODEL_URL: "unset",
    // A model of the caller's can take longer than the stand-in, so its server keeps its own bound.
    DISPATCH_TEST_DEFINE_BOUND: "unset",
  });
  // A setting of the group without its kind is no group of the caller's: the sweep removes it, and
  // the server gets the stand-in's group, which sets no endpoint.
  expect(withoutKind).toMatchObject({
    DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT: "unset",
    DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: "stand-in-rewrite-define",
  });
});

test("a real command bar never inherits the stand-in used for Rewrite and Define", async () => {
  const group = await serverGroup({
    FAKE_MODEL_PORT: "18472",
    DISPATCH_E2E_MODELS: "real",
    DISPATCH_COMMAND_BAR_MODEL_KIND: "anthropic",
    DISPATCH_COMMAND_BAR_MODEL_ENDPOINT: "https://model.example",
    DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT: "test-command-bar",
    DISPATCH_COMMAND_BAR_MODEL_KEY_FILE: "command-bar.key",
    DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE: "300000",
  });
  expect(group.DISPATCH_TEST_MODEL_URL).toBe("unset");
  expect(group.DISPATCH_REWRITE_DEFINE_MODEL_KIND).toBe("unset");
  expect(group.DISPATCH_TEST_DEFINE_BOUND).toBe("unset");
  expect(group.DISPATCH_COMMAND_BAR_MODEL_KIND).toBe("anthropic");
  expect(group.DISPATCH_COMMAND_BAR_MODEL_ENDPOINT).toBe("https://model.example");
  expect(group.DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT).toBe("test-command-bar");
  expect(group.DISPATCH_COMMAND_BAR_MODEL_KEY_FILE).toBe(join(directory, "command-bar.key"));
  expect(group.DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE).toBe("300000");
});

test("a fake command bar shares the stand-in without disabling Rewrite or Define", async () => {
  const group = await serverGroup({ DISPATCH_E2E_MODELS: "fake", FAKE_MODEL_PORT: "18472" });
  expect(group.DISPATCH_TEST_MODEL_URL).toBe("http://127.0.0.1:18472");
  expect(group.DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT).toBe("stand-in-rewrite-define");
  expect(group.DISPATCH_TEST_DEFINE_BOUND).toBe("10s");
  expect(group.DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT).toBe("stand-in-command-bar");
  expect(group.DISPATCH_COMMAND_BAR_MODEL_ENDPOINT).toBe("unset");
  expect(group.DISPATCH_COMMAND_BAR_MODEL_KEY_FILE).toBe("unset");
});
