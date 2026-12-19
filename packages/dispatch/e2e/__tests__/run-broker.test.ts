/** Where the real broker's three binaries come from: e2e/run-broker.sh execs broker and
 *  dev-oidc-issuer, and e2e/real-broker.ts runs requestseed, out of the directory
 *  DISPATCH_E2E_BROKER_BIN_DIR names when it is set (a Bazel browser target sets it to
 *  //packages/envoy:dispatch_e2e_binaries in its runfiles, through
 *  .github/scripts/dispatch-browser-built-inputs.sh), and out of the build under
 *  packages/envoy/out/dispatch-e2e-broker otherwise. */
import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

import { shellQuote } from "@legion/envoy-client/shell-quote";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { requestseedPath } from "../real-broker";

const makeDirectory = temporaryDirectories("run-broker-");
const e2e = join(import.meta.dir, "..");

/** A copy of run-broker.sh in a tree of its own, beside the shell split it sources, so the
 *  directory it makes for its builds (packages/envoy/out/dispatch-e2e-broker) is the tree's and
 *  not this checkout's. Returns the copy's path. */
function brokerTree(): string {
  const root = makeDirectory();
  mkdirSync(join(root, "packages", "dispatch", "e2e"), { recursive: true });
  mkdirSync(join(root, "packages", "envoy", "scripts", "lib"), { recursive: true });
  const script = join(root, "packages", "dispatch", "e2e", "run-broker.sh");
  copyFileSync(join(e2e, "run-broker.sh"), script);
  copyFileSync(
    join(e2e, "..", "..", "envoy", "scripts", "lib", "pg-url.sh"),
    join(root, "packages", "envoy", "scripts", "lib", "pg-url.sh")
  );
  return script;
}

/** A directory holding `bin/`, with a stand-in for each of `names` that writes the path it was
 *  run by and its arguments, one to a line, to `record` beside `bin/`, and exits 0. */
function standIns(names: readonly string[]): string {
  const dir = makeDirectory();
  mkdirSync(join(dir, "bin"));
  for (const name of names) {
    writeFileSync(
      join(dir, "bin", name),
      `#!/bin/sh\nprintf '%s\\n' "$0" "$@" >${shellQuote(join(dir, "record"))}\n`,
      { mode: 0o755 }
    );
  }
  return dir;
}

/** `run-broker.sh issuer`, a copy from `brokerTree`, started in `cwd` with
 *  DISPATCH_E2E_BROKER_BIN_DIR set to `binDir`. */
function startIssuer(cwd: string, binDir: string) {
  const run = Bun.spawnSync(["bash", brokerTree(), "issuer"], {
    cwd,
    env: {
      PATH: process.env.PATH ?? "",
      DATABASE_URL: "postgres://tester@127.0.0.1:5999/dispatch",
      DISPATCH_E2E_BROKER_BIN_DIR: binDir,
    },
  });
  return { exitCode: run.exitCode, stderr: run.stderr.toString() };
}

/** What a stand-in of `standIns(...)` in `dir` wrote, or null where none ran. */
function recorded(dir: string): string[] | null {
  const record = join(dir, "record");
  return existsSync(record) ? readFileSync(record, "utf8").split("\n").slice(0, -1) : null;
}

test("run-broker.sh execs the issuer out of the directory DISPATCH_E2E_BROKER_BIN_DIR names", () => {
  const dir = standIns(["broker", "dev-oidc-issuer", "requestseed"]);
  const run = startIssuer(dir, join(dir, "bin"));
  expect(run).toEqual({ exitCode: 0, stderr: "" });
  const record = recorded(dir);
  expect(record?.[0]).toBe(join(dir, "bin", "dev-oidc-issuer"));
  expect(record?.slice(-2)).toEqual(["--sign-in-as", "alice@example.com"]);
});

test("run-broker.sh takes a relative DISPATCH_E2E_BROKER_BIN_DIR against the directory it starts in", () => {
  const dir = standIns(["broker", "dev-oidc-issuer", "requestseed"]);
  expect(startIssuer(dir, "bin")).toEqual({ exitCode: 0, stderr: "" });
  expect(recorded(dir)?.[0]).toBe(join(dir, "bin", "dev-oidc-issuer"));
});

test("run-broker.sh refuses a DISPATCH_E2E_BROKER_BIN_DIR that holds no requestseed, naming it", () => {
  const dir = standIns(["broker", "dev-oidc-issuer"]);
  const run = startIssuer(dir, join(dir, "bin"));
  expect(run.exitCode).toBe(2);
  expect(run.stderr).toContain(
    `DISPATCH_E2E_BROKER_BIN_DIR=${join(dir, "bin")} holds no executable requestseed`
  );
  expect(recorded(dir)).toBeNull();
});

test("real-broker.ts runs requestseed out of DISPATCH_E2E_BROKER_BIN_DIR when it is set", () => {
  expect(requestseedPath({ DISPATCH_E2E_BROKER_BIN_DIR: "/opt/dispatch-e2e" })).toBe(
    "/opt/dispatch-e2e/requestseed"
  );
  expect(requestseedPath({ DISPATCH_E2E_BROKER_BIN_DIR: "bin" })).toBe(
    resolve("bin", "requestseed")
  );
});

test("real-broker.ts runs the requestseed run-broker.sh builds when DISPATCH_E2E_BROKER_BIN_DIR is unset", () => {
  const built = join(import.meta.dir, "..", "..", "..", "envoy", "out", "dispatch-e2e-broker");
  expect(requestseedPath({})).toBe(join(built, "requestseed"));
  expect(requestseedPath({ DISPATCH_E2E_BROKER_BIN_DIR: "" })).toBe(join(built, "requestseed"));
});
