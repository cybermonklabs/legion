import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { procStat } from "./harness-reaper";

const scratch = temporaryDirectories("harness-restart");
const directory = join(import.meta.dir, "..");
const pool = join(import.meta.dir, "harness-pool.ts");
const suiteTeardown = join(import.meta.dir, "global-teardown.ts");
const postgresModule = join(import.meta.dir, "harness-postgres.ts");
const reaperModule = join(import.meta.dir, "harness-reaper.ts");
const listeners = join(import.meta.dir, "harness-listeners.ts");
const childSeconds = 15;
const hooks = ["DISPATCH_TEST_HOOKS", "DISPATCH_TEST_EMBEDDER_OFF", "DISPATCH_TEST_SETTLE_DELAY"];

interface Serving {
  readonly binary: string;
  readonly pid: number;
  readonly port: number;
  readonly key: string;
  readonly bus: string;
}

function serverBinary(root: string, settings: readonly string[]): string {
  mkdirSync(root);
  writeFileSync(
    join(root, "settings.json"),
    JSON.stringify({ settings: settings.map((name) => ({ name })) })
  );
  writeFileSync(
    join(root, "server.py"),
    `import http.server
import json
import os
import pathlib
import socket
import sys

root = pathlib.Path(__file__).resolve().parent
held = socket.socket(fileno=int(os.environ["DISPATCH_LISTEN_FD"]))
held.setblocking(True)
port = held.getsockname()[1]

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/healthz":
            self.send_error(404)
            return
        body = json.dumps({
            "binary": str(root / "dispatch"),
            "pid": os.getpid(),
            "port": port,
            "key": os.environ.get("DISPATCH_DEV_SIGNIN_SHARED_KEY", ""),
            "bus": os.environ.get("NATS_URLS", ""),
        }).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, format, *args):
        pass

server = http.server.HTTPServer(("127.0.0.1", port), Handler, bind_and_activate=False)
server.socket.close()
server.socket = held
print(f'time=2026-01-01T00:00:00Z level=INFO msg="dispatch: listening" addr=127.0.0.1:{port}', file=sys.stderr, flush=True)
server.serve_forever()
`
  );
  const binary = join(root, "dispatch");
  writeFileSync(
    binary,
    `#!/bin/bash
set -eu
root=\${0%/*}
printf '%s\\n' "\${1:-serve}" >> "$root/invoked"
if [ "\${1:-}" = settings ]; then exec cat "$root/settings.json"; fi
exec python3 -S "$root/server.py"
`,
    { mode: 0o755 }
  );
  return binary;
}

const busUrl = "nats://127.0.0.1:4222";

function busDirectory(root: string): string {
  mkdirSync(root);
  writeFileSync(
    join(root, "natsd"),
    `#!/bin/bash
echo "Listening for client connections on ${busUrl.slice("nats://".length)}"
echo "natsd: provisioned ENVOY_NOTIFICATIONS"
exec sleep infinity
`,
    { mode: 0o755 }
  );
  return root;
}

async function runHarness(
  mode: "hookless" | "two-server" | "mismatch",
  scenario: string,
  extra: { readonly pool?: string; readonly env?: Readonly<Record<string, string>> } = {}
) {
  const root = scratch();
  const tmp = join(root, "tmp");
  mkdirSync(tmp);
  const settings = mode === "two-server" ? hooks : [];
  const original = serverBinary(join(root, "original"), settings);
  const alternate = serverBinary(join(root, "alternate"), settings);
  const driver = `
import assert from "node:assert/strict";
import { startStacks, stopStacks } from ${JSON.stringify(pool)};
import { harnessListeners } from ${JSON.stringify(listeners)};
const dependencies = Array.from({ length: 2 }, () => Bun.serve({
  hostname: "127.0.0.1", port: 0,
  fetch: () => new Response(null, { status: 404 }),
}));
process.env.FAKE_ENVOY_PORT = String(dependencies[0].port);
process.env.FAKE_GITHUB_PORT = String(dependencies[1].port);
const original = ${JSON.stringify(original)};
const alternate = ${JSON.stringify(alternate)};
const health = async (port, target) => {
  const response = await fetch("http://127.0.0.1:" + port + "/healthz", {
    headers: target === undefined ? {} : { "X-Dispatch-E2E-Process": target },
  });
  assert.equal(response.status, 200, await response.clone().text());
  return response.json();
};
try {
  const [stack] = await startStacks(1, {
    listeners: harnessListeners.filter(({ key }) => key.startsWith("dispatch")),
    ${extra.pool ?? ""}
  });
  const control = async (path, body) => {
    const response = await fetch("http://127.0.0.1:" + stack.env.DISPATCH_E2E_CONTROL_PORT + path, {
      method: "POST",
      ...(body === undefined ? {} : {
        body: JSON.stringify(body), headers: { "Content-Type": "application/json" },
      }),
    });
    return { status: response.status, body: await response.text() };
  };
  const result = await (async () => { ${scenario} })();
  console.log(JSON.stringify(result));
} catch (error) {
  console.error(error);
  process.exitCode = 1;
} finally {
  await stopStacks(false);
  for (const dependency of dependencies) dependency.stop(true);
}
`;
  const child = Bun.spawn(
    ["timeout", "--kill-after=5s", `${childSeconds}s`, process.execPath, "-e", driver],
    {
      cwd: directory,
      env: {
        HOME: process.env.HOME,
        PATH: `${dirname(process.execPath)}:${process.env.PATH ?? "/usr/bin:/bin"}`,
        TMPDIR: tmp,
        DATABASE_URL: "postgres://127.0.0.1:1/unused_launcher_fixture",
        DISPATCH_E2E_AGENT_SECRETS_URL: "",
        DISPATCH_E2E_BROKER_BIN_DIR: busDirectory(join(root, "bus")),
        DISPATCH_E2E_EMBEDDER: "1",
        DISPATCH_E2E_PROCESSES: mode === "two-server" ? "2" : "1",
        DISPATCH_E2E_REAL_BROKER: "0",
        DISPATCH_E2E_SERVER_BIN: original,
        ...(mode === "hookless" ? { DISPATCH_E2E_NO_TEST_HOOKS: "1" } : {}),
        ...extra.env,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code === 124 || code === 137) throw new Error(`harness restart child did not end: ${stderr}`);
  const invocations = (binary: string) => {
    const path = join(dirname(binary), "invoked");
    return existsSync(path) ? readFileSync(path, "utf8").trim().split("\n") : [];
  };
  return {
    alternate,
    alternateInvocations: invocations(alternate),
    code,
    original,
    originalInvocations: invocations(original),
    stderr,
    stdout,
  };
}

test("a one-server binary override is refused without stopping the original or running the alternate", async () => {
  const result = await runHarness(
    "hookless",
    `
    const before = await health(stack.env.DISPATCH_E2E_PORT);
    const response = await control("/start/a", { binary: alternate });
    const after = await health(stack.env.DISPATCH_E2E_PORT);
    return { before, response, after };
    `
  );
  expect(result.code, result.stderr).toBe(0);
  const record = JSON.parse(result.stdout) as {
    before: Serving;
    response: { status: number };
    after: Serving;
  };
  expect(record.response.status).toBe(400);
  expect(record.before.binary).toBe(result.original);
  expect(record.after).toEqual(record.before);
  expect(result.alternateInvocations).toEqual([]);
});

test("an ordinary one-server stop and start changes its PID while retaining its port and signing key", async () => {
  const result = await runHarness(
    "hookless",
    `
    const before = await health(stack.env.DISPATCH_E2E_PORT);
    const stopped = await control("/stop/a");
    assert.equal(stopped.status, 204, stopped.body);
    assert.throws(() => process.kill(before.pid, 0), { code: "ESRCH" });
    const started = await control("/start/a");
    assert.equal(started.status, 204, started.body);
    return { before, after: await health(stack.env.DISPATCH_E2E_PORT) };
    `
  );
  expect(result.code, result.stderr).toBe(0);
  const record = JSON.parse(result.stdout) as { before: Serving; after: Serving };
  expect(record.before.binary).toBe(result.original);
  expect(record.before.key).not.toBe("");
  expect(record.after.pid).not.toBe(record.before.pid);
  expect(record.after).toEqual({ ...record.before, pid: record.after.pid });
  expect(result.originalInvocations).toEqual(["settings", "serve", "settings", "serve"]);
  expect(result.alternateInvocations).toEqual([]);
});

test("two-server B replacement and restore keep A running and preserve B's held port", async () => {
  const result = await runHarness(
    "two-server",
    `
    const a = await health(stack.env.DISPATCH_E2E_PORT_A);
    const b = await health(stack.env.DISPATCH_E2E_PORT_B);
    const replacement = await control("/start/b", { binary: alternate });
    assert.equal(replacement.status, 204, replacement.body);
    const replaced = await health(stack.env.DISPATCH_E2E_PORT_B);
    const aAfterReplacement = await health(stack.env.DISPATCH_E2E_PORT_A);
    const proxied = await health(stack.env.DISPATCH_E2E_PORT, "b");
    const restore = await control("/restore");
    assert.equal(restore.status, 204, restore.body);
    return {
      a, b, replaced, aAfterReplacement, proxied,
      restored: await health(stack.env.DISPATCH_E2E_PORT_B),
      aAfterRestore: await health(stack.env.DISPATCH_E2E_PORT_A),
      proxiedAfterRestore: await health(stack.env.DISPATCH_E2E_PORT, "b"),
    };
    `
  );
  expect(result.code, result.stderr).toBe(0);
  const record = JSON.parse(result.stdout) as {
    a: Serving;
    b: Serving;
    replaced: Serving;
    aAfterReplacement: Serving;
    proxied: Serving;
    restored: Serving;
    aAfterRestore: Serving;
    proxiedAfterRestore: Serving;
  };
  expect(record.a.binary).toBe(result.original);
  expect(record.b.binary).toBe(result.original);
  expect(record.a.pid).not.toBe(record.b.pid);
  expect([record.a.bus, record.b.bus]).toEqual([busUrl, busUrl]);
  expect(record.b.key).not.toBe("");
  expect(record.replaced.pid).not.toBe(record.b.pid);
  expect(record.replaced).toEqual({
    ...record.b,
    binary: result.alternate,
    pid: record.replaced.pid,
  });
  expect(record.proxied).toEqual(record.replaced);
  expect(record.aAfterReplacement).toEqual(record.a);
  expect(record.restored.pid).not.toBe(record.b.pid);
  expect(record.restored.pid).not.toBe(record.replaced.pid);
  expect(record.restored).toEqual({ ...record.b, pid: record.restored.pid });
  expect(record.aAfterRestore).toEqual(record.a);
  expect(record.proxiedAfterRestore).toEqual(record.restored);
  expect(result.alternateInvocations).toEqual(["settings", "serve"]);
});

test("only a stack started for one case takes the terminal-case reset, and then refuses every control", async () => {
  const manual = await runHarness(
    "two-server",
    `
    const refused = await control("/restore-terminal/b");
    const restore = await control("/restore");
    return { refused, restore };
    `,
    { env: { DISPATCH_E2E_TERMINAL_CASE: "1" } }
  );
  expect(manual.code, manual.stderr).toBe(0);
  const refused = JSON.parse(manual.stdout) as Record<
    "refused" | "restore",
    { status: number; body: string }
  >;
  expect(refused.refused.status).toBe(500);
  expect(refused.refused.body).toContain("this stack was not started for one case");
  expect(refused.restore.status).toBe(204);

  const terminal = await runHarness(
    "two-server",
    `
    const b = await health(stack.env.DISPATCH_E2E_PORT_B);
    const stopped = await control("/stop/b");
    const ended = await control("/restore-terminal/b");
    const a = await health(stack.env.DISPATCH_E2E_PORT_A);
    let bServes = true;
    try { process.kill(b.pid, 0); } catch { bServes = false; }
    return {
      a, bServes, ended, stopped,
      later: [await control("/restore"), await control("/start/b"), await control("/stop/a")],
    };
    `,
    { pool: "terminalCase: true," }
  );
  expect(terminal.code, terminal.stderr).toBe(0);
  const record = JSON.parse(terminal.stdout) as {
    a: Serving;
    bServes: boolean;
    ended: { status: number; body: string };
    stopped: { status: number; body: string };
    later: { status: number; body: string }[];
  };
  expect(record.stopped.status).toBe(204);
  expect(record.ended.status).toBe(204);
  expect(record.bServes).toBe(false);
  expect(record.a.binary).toBe(terminal.original);
  expect(record.later.map(({ status }) => status)).toEqual([500, 500, 500]);
  for (const { body } of record.later) expect(body).toContain("terminal case ended");
  expect(terminal.originalInvocations.filter((call) => call === "serve")).toHaveLength(2);
});

test("the default managed hook expectation refuses a hookless binary before it serves", async () => {
  const result = await runHarness("mismatch", "return { served: true };");
  expect(result.code, result.stderr).not.toBe(0);
  expect(result.originalInvocations).toEqual(["settings"]);
  expect(result.alternateInvocations).toEqual([]);
  expect(result.stderr).toContain(result.original);
  expect(result.stderr).toContain("DISPATCH_E2E_NO_TEST_HOOKS=1");
});

async function runPoolScript(
  script: string,
  options: { readonly env?: Record<string, string>; readonly seconds?: number } = {}
): Promise<{ code: number; stdout: string; stderr: string }> {
  const root = scratch();
  const tmp = join(root, "tmp");
  mkdirSync(tmp);
  const child = Bun.spawn(
    [
      "timeout",
      "--kill-after=5s",
      `${options.seconds ?? childSeconds}s`,
      process.execPath,
      "-e",
      `import * as pool from ${JSON.stringify(pool)};\nimport * as suite from ${JSON.stringify(suiteTeardown)};\n${script}`,
    ],
    {
      cwd: directory,
      env: {
        HOME: process.env.HOME,
        PATH: `${dirname(process.execPath)}:${process.env.PATH ?? "/usr/bin:/bin"}`,
        TMPDIR: tmp,
        DATABASE_URL: "postgres://127.0.0.1:1/unused_launcher_fixture",
        ...options.env,
      },
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code === 124 || code === 137) throw new Error(`stack stop child did not end: ${stderr}`);
  return { code, stderr, stdout };
}

test("a stack stop runs every stop and the directory cleanup, and throws each failure", async () => {
  const result = await runPoolScript(`
const stopOf = async (failing) => {
  const attempted = [];
  const part = (name) => async () => {
    attempted.push(name);
    if (failing.includes(name)) throw new Error("planted " + name + " stop failure");
  };
  let cleared = 0;
  const stack = {
    index: 3,
    control: { close: part("control") },
    harness: { stop: part("harness") },
    bus: { stop: part("bus") },
    database: { stop: part("database") },
  };
  try {
    await pool.stopRunningStacks([stack], false, () => { cleared += 1; });
    return { attempted: attempted.sort(), cleared, rejected: false };
  } catch (error) {
    return {
      aggregate: error instanceof AggregateError,
      attempted: attempted.sort(),
      cleared,
      errors: (error.errors ?? []).map((each) => each.message),
      message: error.message,
      rejected: true,
    };
  }
};
console.log(JSON.stringify({
  all: await stopOf(["control", "harness", "bus", "database"]),
  bus: await stopOf(["bus"]),
  none: await stopOf([]),
}));
`);
  expect(result.code, result.stderr).toBe(0);
  const record = JSON.parse(result.stdout) as Record<
    "all" | "bus" | "none",
    {
      readonly aggregate?: boolean;
      readonly attempted: string[];
      readonly cleared: number;
      readonly errors?: string[];
      readonly message?: string;
      readonly rejected: boolean;
    }
  >;
  const every = ["bus", "control", "database", "harness"];
  const failed = [
    "stack 3: the stop of its control server failed: planted control stop failure",
    "stack 3: the stop of its harness failed: planted harness stop failure",
    "stack 3: the stop of its message bus failed: planted bus stop failure",
    "stack 3: the stop of its database failed: planted database stop failure",
  ];
  expect(record.all).toMatchObject({
    aggregate: true,
    attempted: every,
    cleared: 1,
    errors: failed,
  });
  for (const message of failed) expect(record.all.message).toContain(message);
  expect(record.bus).toMatchObject({
    aggregate: false,
    attempted: every,
    cleared: 1,
    message: failed[2],
    rejected: true,
  });
  expect(record.none).toEqual({ attempted: every, cleared: 1, rejected: false });
});

test("the suite's teardown removes its Chromium library after a failed stack stop, and throws both, the stop first", async () => {
  const result = await runPoolScript(`
const outcome = async (stopFails, removalFails) => {
  const ran = [];
  try {
    await suite.tearDownSuite(
      async () => {
        ran.push("stop");
        if (stopFails) throw new Error("planted stack stop failure");
      },
      () => {
        ran.push("removal");
        if (removalFails) throw new Error("planted library removal failure");
      }
    );
    return { ran, rejected: false };
  } catch (error) {
    return {
      aggregate: error instanceof AggregateError,
      messages: (error instanceof AggregateError ? error.errors : [error]).map((each) => each.message),
      ran,
      rejected: true,
    };
  }
};
console.log(JSON.stringify({
  both: await outcome(true, true),
  none: await outcome(false, false),
  removal: await outcome(false, true),
  stop: await outcome(true, false),
}));
`);
  expect(result.code, result.stderr).toBe(0);
  const record = JSON.parse(result.stdout) as Record<
    "both" | "none" | "removal" | "stop",
    {
      readonly aggregate?: boolean;
      readonly messages?: string[];
      readonly ran: string[];
      readonly rejected: boolean;
    }
  >;
  const stopFailed = "the stop of the Dispatch test stacks failed: planted stack stop failure";
  const removalFailed =
    "the removal of the Chromium netlink library failed: planted library removal failure";
  expect(record.both).toEqual({
    aggregate: true,
    messages: [stopFailed, removalFailed],
    ran: ["stop", "removal"],
    rejected: true,
  });
  expect(record.stop).toEqual({
    aggregate: false,
    messages: [stopFailed],
    ran: ["stop", "removal"],
    rejected: true,
  });
  expect(record.removal).toEqual({
    aggregate: false,
    messages: [removalFailed],
    ran: ["stop", "removal"],
    rejected: true,
  });
  expect(record.none).toEqual({ ran: ["stop", "removal"], rejected: false });
});

test("a run directory that rmSync cannot clear fails the stack stop and stays with the reaper", async () => {
  const result = await runPoolScript(`
import { existsSync, mkdirSync, mkdtempSync } from "node:fs";
import { join } from "node:path";
const root = mkdtempSync(join(process.env.TMPDIR, "run-"));
const kept = join(root, "worker-0", "pgdata");
mkdirSync(kept, { recursive: true });
// rmSync refuses a path that holds a NUL byte.
const unremovable = join(root, "worker-1", "pgdata\\0");
// What the reaper's entry for root would remove after each clear: the paths it left.
const watched = [];
const watch = (directory, left) => watched.push({ directory, left });
const clear = (paths) => {
  try {
    pool.clearDirectory(root, paths, undefined, watch);
    return { rejected: false };
  } catch (error) {
    return { message: error.message, rejected: true };
  }
};
const failing = clear([unremovable, kept]);
const failingRemoved = !existsSync(kept);
const watchedAfterFailure = [...watched];
mkdirSync(kept, { recursive: true });
let stop;
try {
  await pool.stopRunningStacks(
    [{ index: 0, database: { stop: async () => { throw new Error("planted database stop failure"); } } }],
    false,
    () => pool.clearDirectory(root, [unremovable], undefined, watch)
  );
  stop = { rejected: false };
} catch (error) {
  stop = {
    aggregate: error instanceof AggregateError,
    messages: (error instanceof AggregateError ? error.errors : [error]).map((each) => each.message),
    rejected: true,
  };
}
const watchedAfterStop = watched.slice(watchedAfterFailure.length);
const passing = clear([kept]);
console.log(JSON.stringify({
  failing, failingRemoved, passing, passingRemoved: !existsSync(kept), root, stop, unremovable,
  watched, watchedAfterFailure, watchedAfterStop,
}));
`);
  expect(result.code, result.stderr).toBe(0);
  const record = JSON.parse(result.stdout) as {
    readonly failing: { readonly message?: string; readonly rejected: boolean };
    readonly failingRemoved: boolean;
    readonly passing: { readonly rejected: boolean };
    readonly passingRemoved: boolean;
    readonly root: string;
    readonly unremovable: string;
    readonly watched: { readonly directory: string; readonly left: string[] }[];
    readonly watchedAfterFailure: { readonly directory: string; readonly left: string[] }[];
    readonly watchedAfterStop: { readonly directory: string; readonly left: string[] }[];
    readonly stop: {
      readonly aggregate?: boolean;
      readonly messages?: string[];
      readonly rejected: boolean;
    };
  };
  // The failed removal fails the clear, the other path is still removed, and the reaper keeps
  // only the path that was left.
  expect(record.failing.rejected).toBe(true);
  expect(record.failing.message).toContain("failed, so the reaper keeps it");
  expect(record.failingRemoved).toBe(true);
  expect(record.watchedAfterFailure).toEqual([
    { directory: record.root, left: [record.unremovable] },
  ]);
  // In a stack stop it comes after the stops' own failures.
  expect(record.stop.rejected).toBe(true);
  expect(record.stop.aggregate).toBe(true);
  expect(record.stop.messages).toHaveLength(2);
  expect(record.stop.messages?.[0]).toBe(
    "stack 0: the stop of its database failed: planted database stop failure"
  );
  expect(record.stop.messages?.[1]).toContain("failed, so the reaper keeps it");
  expect(record.watchedAfterStop).toEqual([{ directory: record.root, left: [record.unremovable] }]);
  // A clear that removes everything leaves the reaper nothing of root.
  expect(record.passing.rejected).toBe(false);
  expect(record.passingRemoved).toBe(true);
  expect(record.watched.at(-1)).toEqual({ directory: record.root, left: [] });
});

// pg_ctl daemonizes the postmaster, so it is no child of this process and its end is no event to
// await: whether it is gone is read from its /proc entry, by PID and start time.
function serverGone({ pid, start }: { readonly pid: number; readonly start?: string }): boolean {
  const seen = procStat(pid);
  return seen === undefined || seen.ended || seen.start !== start;
}

interface HeldPostgres {
  readonly result: { readonly code: number; readonly stdout: string; readonly stderr: string };
  readonly record: {
    readonly root?: string;
    readonly servers?: { readonly pid: number; readonly start?: string }[];
    readonly logs?: string[];
    readonly stop?: { readonly messages?: string[]; readonly rejected: boolean };
    readonly afterStop?: {
      readonly dataKept: boolean;
      readonly logsKept: string[];
      readonly storeRemoved: boolean;
      readonly templateDataRemoved: boolean;
    };
    readonly listed?: { readonly key: string; readonly commands?: string[][] }[];
  };
  // The servers still running after the reaper ended, by PID.
  readonly alive: number[];
  readonly seen: string;
}

// SLOW(>=2s): a real PostgreSQL, from initdb, and the real reaper after it. Starts one stack's
// Postgres as the pool does (the template, then a copy of it in worker-0), gives worker-0 a bus
// store, fails the stack's stop before pg_ctl runs, clears the run directory as a stop does with
// its logs kept or not (clearRunDirectory), and leaves the rest to the reaper, as a killed run
// would. The reaper writes to the script's stderr, so runPoolScript returns once it has ended.
// After `check`, a server the reaper left running is stopped by its exact PID and start time.
async function withHeldPostgres(
  keepLogs: boolean,
  check: (run: HeldPostgres) => void
): Promise<void> {
  const bin = process.env.PGBIN;
  if (bin === undefined || bin === "") {
    throw new Error("PGBIN must name the PostgreSQL binaries; the postgresql_server tool sets it");
  }
  const result = await runPoolScript(
    `
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { stackPostgres } from ${JSON.stringify(postgresModule)};
import { procStat, reaperStarted } from ${JSON.stringify(reaperModule)};
const tmp = process.env.TMPDIR;
await reaperStarted();
const root = mkdtempSync(join(tmp, "pg-"));
pool.reapRunDir(root, 1);
const postgres = stackPostgres({
  dir: root,
  env: { DISPATCH_E2E_PG_BIN: process.env.PGBIN, DISPATCH_E2E_PG_CONNECTIONS: "10" },
  run: String(process.pid),
});
const stack = join(root, "worker-0");
const record = { root, servers: [] };
try {
  await postgres.start(0);
  const pid = Number(readFileSync(join(stack, "pgdata", "postmaster.pid"), "utf8").split("\\n")[0]);
  record.servers.push({ pid, start: procStat(pid)?.start });
  mkdirSync(join(stack, "nats-store"));
  writeFileSync(join(stack, "nats-store", "stream"), "");
  // The logs a keep-logs clear keeps: each .log file outside the data and store directories.
  record.logs = readdirSync(root, { recursive: true })
    .filter((entry) => entry.endsWith(".log"))
    .filter((entry) => !entry.split("/").some((part) => part === "pgdata" || part === "nats-store"))
    .sort();
  try {
    await pool.stopRunningStacks(
      [
        {
          index: 0,
          database: {
            stop: async () => {
              throw new Error("planted: the database stop failed before pg_ctl ran");
            },
          },
        },
      ],
      false,
      () => pool.clearRunDirectory(root, ${JSON.stringify(keepLogs)})
    );
    record.stop = { rejected: false };
  } catch (error) {
    record.stop = {
      messages: (error instanceof AggregateError ? error.errors : [error]).map((each) => each.message),
      rejected: true,
    };
  }
  record.afterStop = {
    dataKept: existsSync(join(stack, "pgdata", "postmaster.pid")),
    logsKept: record.logs.filter((entry) => existsSync(join(root, entry))),
    storeRemoved: !existsSync(join(stack, "nats-store")),
    templateDataRemoved: !existsSync(join(root, "template", "pgdata")),
  };
  // The reaper's own list, which it reads once this process is gone.
  const lists = readdirSync(tmp).filter((entry) => entry.startsWith("dispatch-e2e-reaper-"));
  if (lists.length !== 1) throw new Error("expected one reaper list in " + tmp + ": " + lists);
  const entries = JSON.parse(readFileSync(join(tmp, lists[0], "list.json"), "utf8"));
  record.listed = entries.map(([key, { commands }]) => ({ commands, key }));
} finally {
  console.log(JSON.stringify(record));
}
`,
    { env: { PGBIN: bin }, seconds: 50 }
  );
  const record = JSON.parse(
    result.stdout.trim().split("\n").at(-1) ?? "{}"
  ) as HeldPostgres["record"];
  const servers = record.servers ?? [];
  try {
    check({
      alive: servers.filter((server) => !serverGone(server)).map(({ pid }) => pid),
      record,
      result,
      seen: `${JSON.stringify(record)}\n${result.stderr}`,
    });
  } finally {
    for (const server of servers) {
      for (const signal of ["SIGQUIT", "SIGKILL"] as const) {
        if (serverGone(server)) break;
        process.kill(server.pid, signal);
        const until = Date.now() + 10_000;
        while (!serverGone(server) && Date.now() < until) await Bun.sleep(50);
      }
    }
    if (record.root !== undefined) rmSync(record.root, { force: true, recursive: true });
  }
}

test("a Postgres whose stop failed keeps its data for the reaper, whose own stop of it then succeeds, and the reaper removes the discarded run directory", async () => {
  await withHeldPostgres(false, ({ alive, record, result, seen }) => {
    expect(result.code, seen).toBe(0);
    expect(record.servers, seen).toHaveLength(1);
    const root = record.root ?? "";
    const held = `Postgres ${join(root, "worker-0", "pgdata")}`;
    // The reaper's stop of the server ran with no failure, and the server is gone.
    expect(result.stderr, seen).not.toContain(`e2e/reaper.ts: ${held}:`);
    expect(alive, seen).toEqual([]);
    // It stopped the server before it removed what the clear left: the whole run directory.
    const summary = /ran (\d+) commands, for (\d+) entries \((.*)\)\n/.exec(result.stderr);
    expect(summary?.slice(1), seen).toEqual(["2", "2", `directory ${root}, ${held}`]);
    expect(
      record.listed?.map(({ key }) => key),
      seen
    ).toEqual([`directory ${root}`, held]);
    expect(record.listed?.[0]?.commands, seen).toEqual([["rm", "-rf", "--", root]]);
    expect(existsSync(root), seen).toBe(false);
    // Until the reaper the data stayed, and the rest of the run directory went.
    expect(record.afterStop?.dataKept, seen).toBe(true);
    expect(record.afterStop?.storeRemoved, seen).toBe(true);
    expect(record.afterStop?.templateDataRemoved, seen).toBe(true);
    expect(record.afterStop?.logsKept, seen).toEqual([]);
    // The stop's failure comes first, then the path that stayed.
    expect(record.stop?.messages, seen).toHaveLength(2);
    expect(record.stop?.messages?.[0], seen).toBe(
      "stack 0: the stop of its database failed: planted: the database stop failed before pg_ctl ran"
    );
    expect(record.stop?.messages?.[1], seen).toContain("the reaper still needs it");
  });
});

test("with its logs kept, a Postgres whose stop failed keeps its data for the reaper, which stops it and then removes only the data, not the logs", async () => {
  await withHeldPostgres(true, ({ alive, record, result, seen }) => {
    expect(result.code, seen).toBe(0);
    expect(record.servers, seen).toHaveLength(1);
    const root = record.root ?? "";
    const data = join(root, "worker-0", "pgdata");
    const held = `Postgres ${data}`;
    // The reaper's stop of the server ran with no failure, and the server is gone.
    expect(result.stderr, seen).not.toContain(`e2e/reaper.ts: ${held}:`);
    expect(alive, seen).toEqual([]);
    // After the reaper every log the keep-logs clear kept is still on disk, and the data and the
    // store are gone.
    expect(record.logs, seen).toEqual([
      "template/pg_ctl.log",
      "template/postgres.log",
      "worker-0/pg_ctl.log",
      "worker-0/postgres.log",
    ]);
    expect(
      record.logs?.filter((entry) => !existsSync(join(root, entry))),
      seen
    ).toEqual([]);
    expect(existsSync(data), seen).toBe(false);
    expect(existsSync(join(root, "worker-0", "nats-store")), seen).toBe(false);
    // The reaper's entry for the run directory removed only what the clear left, after the stop.
    const summary = /ran (\d+) commands, for (\d+) entries \((.*)\)\n/.exec(result.stderr);
    expect(summary?.slice(1), seen).toEqual(["2", "2", `directory ${root}, ${held}`]);
    expect(
      record.listed?.map(({ key }) => key),
      seen
    ).toEqual([`directory ${root}`, held]);
    expect(record.listed?.[0]?.commands, seen).toEqual([["rm", "-rf", "--", data]]);
    // Until the reaper the data stayed, and the clear removed the store and the template's data.
    expect(record.afterStop?.dataKept, seen).toBe(true);
    expect(record.afterStop?.storeRemoved, seen).toBe(true);
    expect(record.afterStop?.templateDataRemoved, seen).toBe(true);
    expect(record.afterStop?.logsKept, seen).toEqual(record.logs);
    // The stop's failure comes first, then the path that stayed.
    expect(record.stop?.messages, seen).toHaveLength(2);
    expect(record.stop?.messages?.[0], seen).toBe(
      "stack 0: the stop of its database failed: planted: the database stop failed before pg_ctl ran"
    );
    expect(record.stop?.messages?.[1], seen).toContain("the reaper still needs it");
  });
});
