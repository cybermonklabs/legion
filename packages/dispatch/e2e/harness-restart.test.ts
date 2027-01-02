import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { procStat } from "./harness-reaper";

const scratch = temporaryDirectories("harness-restart");
const directory = join(import.meta.dir, "..");
const pool = join(import.meta.dir, "harness-pool.ts");
const suiteTeardown = join(import.meta.dir, "global-teardown.ts");
const harnessStart = join(import.meta.dir, "harness-start.ts");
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
import threading

root = pathlib.Path(__file__).resolve().parent
held = socket.socket(fileno=int(os.environ["DISPATCH_LISTEN_FD"]))
held.setblocking(True)
port = held.getsockname()[1]
released = threading.Event()

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path in ("/held", "/release"):
            if self.path == "/release":
                released.set()
            released.wait()
            self.send_response(200)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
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

server = http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler, bind_and_activate=False)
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

test("a stop signals a server only once it has answered each request the proxy handed to it", async () => {
  const result = await runHarness(
    "two-server",
    `
    const b = await health(stack.env.DISPATCH_E2E_PORT_B);
    const proxy = "http://127.0.0.1:" + stack.env.DISPATCH_E2E_PORT;
    const held = fetch(proxy + "/held", { headers: { "X-Dispatch-E2E-Process": "b" } });
    const log = async () => (await fetch(proxy + "/_proxy/requests")).json();
    while (!(await log()).some(({ path }) => path === "/held"));
    const stop = control("/stop/b");
    while ((await health(stack.env.DISPATCH_E2E_PORT, "b")).pid === b.pid);
    fetch("http://127.0.0.1:" + stack.env.DISPATCH_E2E_PORT_B + "/release").catch(() => undefined);
    const answer = await held;
    const stopped = await stop;
    assert.equal(stopped.status, 204, stopped.body);
    assert.throws(() => process.kill(b.pid, 0), { code: "ESRCH" });
    return { status: answer.status, body: await answer.text() };
    `
  );
  expect(result.code, result.stderr).toBe(0);
  expect(JSON.parse(result.stdout)).toEqual({ body: "", status: 200 });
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

test("a harness's stop ends with the last output of its servers in their logs", async () => {
  const root = scratch();
  const logDir = join(root, "logs");
  const server = `
trap 'head -c 4194304 /dev/zero | tr "\\0" x; echo; echo "the last line"; exit 0' TERM
echo "port 1"
while :; do sleep 0.1; done
`;
  const driver = `
import { closeSync, fstatSync, openSync, readSync } from "node:fs";
import { startHarness } from ${JSON.stringify(harnessStart)};
const harness = await startHarness({
  logDir: ${JSON.stringify(logDir)},
  listeners: [{
    key: "dispatch", name: "the talkative server", id: "talkative", deployed: false,
    argv: ["bash", "-c", ${JSON.stringify(server)}],
    report: (line) => (line === "port 1" ? 1 : undefined),
  }],
});
await harness.stop();
const log = openSync(${JSON.stringify(join(logDir, "talkative.log"))}, "r");
const { size } = fstatSync(log);
const end = Buffer.alloc(Math.min(size, 15));
readSync(log, end, 0, end.length, size - end.length);
closeSync(log);
console.log(JSON.stringify(end.toString()));
process.exit(0);
`;
  const child = Bun.spawn(
    ["timeout", "--kill-after=5s", `${childSeconds}s`, process.execPath, "-e", driver],
    { cwd: directory, stdout: "pipe", stderr: "inherit" }
  );
  const [code, stdout] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  expect(code).toBe(0);
  expect(JSON.parse(stdout)).toBe("\nthe last line\n");
}, 20_000);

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
    // The reaper's list on disk as reapRunDir left it, and as the reaper reads it.
    readonly registered?: { readonly key: string; readonly commands?: string[][] }[];
    readonly listed?: { readonly key: string; readonly commands?: string[][] }[];
  };
  // How the harness process ended, and the servers still running after the reaper ended, by PID.
  readonly ended: { readonly code: number | null; readonly signal: string | null };
  readonly alive: number[];
  readonly seen: string;
}

interface HeldRun {
  // The clear keeps the logs, and DISPATCH_E2E_KEEP_LOGS=1 is set from the start, as a run that
  // keeps its logs runs.
  readonly keepLogs: boolean;
  // The clear's removal of worker-0's bus store fails.
  readonly storeFails?: true;
  // Each write of the reaper's list fails from just before the stop: list.json.next is a directory.
  readonly listUnwritable?: true;
  // The harness process gets SIGKILL once the stack is up, so no stop and no clear run.
  readonly killed?: true;
}

// The reaper's entry for the run directory of a run whose logs may stay (reapRunDir): it removes
// each stack's data and bus store, and nothing else.
function dataAndStores(root: string): string[] {
  const names = ["(", "-name", "pgdata", "-o", "-name", "nats-store", ")"];
  return [
    "find",
    root,
    "-mindepth",
    "2",
    "-maxdepth",
    "2",
    ...names,
    "-exec",
    "rm",
    "-rf",
    "--",
    "{}",
    "+",
  ];
}

// SLOW(>=2s): a real PostgreSQL, from initdb, and the real reaper after it. A harness process
// starts one stack's Postgres as the pool does (the template, then a copy of it in worker-0), gives
// worker-0 a bus store, and then, unless it is killed, fails the stack's stop before pg_ctl runs,
// clears the run directory as a stop does (clearRunDirectory) and leaves the rest to the reaper.
// The harness process is a child of runPoolScript's, so a SIGKILL of it ends no test process. The
// reaper writes to the same stderr, so runPoolScript returns once the reaper has ended. After
// `check`, a server the reaper left running is stopped by its exact PID and start time.
async function withHeldPostgres(how: HeldRun, check: (run: HeldPostgres) => void): Promise<void> {
  const bin = process.env.PGBIN;
  if (bin === undefined || bin === "") {
    throw new Error("PGBIN must name the PostgreSQL binaries; the postgresql_server tool sets it");
  }
  const harness = `
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync, writeSync } from "node:fs";
import { join } from "node:path";
import * as pool from ${JSON.stringify(pool)};
import { stackPostgres } from ${JSON.stringify(postgresModule)};
import { procStat, reaperStarted } from ${JSON.stringify(reaperModule)};
const how = ${JSON.stringify(how)};
const tmp = process.env.TMPDIR;
await reaperStarted();
const root = mkdtempSync(join(tmp, "pg-"));
pool.reapRunDir(root, 1);
const lists = readdirSync(tmp).filter((entry) => entry.startsWith("dispatch-e2e-reaper-"));
if (lists.length !== 1) throw new Error("expected one reaper list in " + tmp + ": " + lists);
const list = join(tmp, lists[0], "list.json");
const listed = () =>
  JSON.parse(readFileSync(list, "utf8")).map(([key, { commands }]) => ({ commands, key }));
const messages = (error) =>
  error instanceof AggregateError ? error.errors.flatMap(messages) : [error.message];
const postgres = stackPostgres({
  dir: root,
  env: { DISPATCH_E2E_PG_BIN: process.env.PGBIN, DISPATCH_E2E_PG_CONNECTIONS: "10" },
  run: String(process.pid),
});
const stack = join(root, "worker-0");
const record = { registered: listed(), root, servers: [] };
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
  if (how.killed) {
    record.listed = listed();
    writeSync(1, JSON.stringify(record) + "\\n");
    process.kill(process.pid, "SIGKILL");
  }
  if (how.listUnwritable) mkdirSync(list + ".next");
  const remove = (path) => {
    if (how.storeFails && path === join(stack, "nats-store")) {
      throw new Error("planted: the bus store could not be removed");
    }
    rmSync(path, { force: true, recursive: true });
  };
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
      () => pool.clearRunDirectory(root, how.keepLogs, remove)
    );
    record.stop = { rejected: false };
  } catch (error) {
    record.stop = { messages: messages(error), rejected: true };
  }
  record.afterStop = {
    dataKept: existsSync(join(stack, "pgdata", "postmaster.pid")),
    logsKept: record.logs.filter((entry) => existsSync(join(root, entry))),
    storeRemoved: !existsSync(join(stack, "nats-store")),
    templateDataRemoved: !existsSync(join(root, "template", "pgdata")),
  };
  record.listed = listed();
} finally {
  writeSync(1, JSON.stringify(record) + "\\n");
}
`;
  const result = await runPoolScript(
    `
const harness = Bun.spawnSync([process.execPath, "-e", ${JSON.stringify(harness)}], {
  env: process.env,
  stderr: "inherit",
  stdout: "pipe",
});
const printed = harness.stdout.toString().trim().split("\\n").at(-1) || "{}";
console.log(JSON.stringify({ code: harness.exitCode, record: JSON.parse(printed), signal: harness.signalCode ?? null }));
`,
    {
      env: { PGBIN: bin, ...(how.keepLogs ? { DISPATCH_E2E_KEEP_LOGS: "1" } : {}) },
      seconds: 50,
    }
  );
  const printed = JSON.parse(result.stdout.trim().split("\n").at(-1) ?? "{}") as {
    readonly code?: number | null;
    readonly signal?: string | null;
    readonly record?: HeldPostgres["record"];
  };
  const record = printed.record ?? {};
  const servers = record.servers ?? [];
  try {
    check({
      alive: servers.filter((server) => !serverGone(server)).map(({ pid }) => pid),
      ended: { code: printed.code ?? null, signal: printed.signal ?? null },
      record,
      result,
      seen: `${JSON.stringify(printed)}\n${result.stderr}`,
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
  await withHeldPostgres({ keepLogs: false }, ({ alive, ended, record, result, seen }) => {
    expect(result.code, seen).toBe(0);
    expect(ended, seen).toEqual({ code: 0, signal: null });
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
  await withHeldPostgres({ keepLogs: true }, ({ alive, ended, record, result, seen }) => {
    expect(result.code, seen).toBe(0);
    expect(ended, seen).toEqual({ code: 0, signal: null });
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

test("with its logs kept, a failed stop, a failed removal of the bus store and a reaper list that cannot be written lose no failure and no log", async () => {
  await withHeldPostgres(
    { keepLogs: true, listUnwritable: true, storeFails: true },
    ({ alive, ended, record, result, seen }) => {
      expect(result.code, seen).toBe(0);
      expect(ended, seen).toEqual({ code: 0, signal: null });
      expect(record.servers, seen).toHaveLength(1);
      const root = record.root ?? "";
      const data = join(root, "worker-0", "pgdata");
      const store = join(root, "worker-0", "nats-store");
      const held = `Postgres ${data}`;
      // Every log is still on disk after the reaper, which stopped the server with no failure and
      // then removed the data and the store.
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
      expect(alive, seen).toEqual([]);
      expect(result.stderr, seen).not.toContain(`e2e/reaper.ts: ${held}:`);
      expect(result.stderr, seen).not.toContain(`e2e/reaper.ts: directory ${root}:`);
      expect(existsSync(data), seen).toBe(false);
      expect(existsSync(store), seen).toBe(false);
      // Every failure reaches the caller: the stop's first, then each path the clear left, then
      // the reaper list it could not write.
      expect(record.stop?.rejected, seen).toBe(true);
      const messages = record.stop?.messages ?? [];
      expect(messages, seen).toHaveLength(4);
      expect(messages[0], seen).toBe(
        "stack 0: the stop of its database failed: planted: the database stop failed before pg_ctl ran"
      );
      expect(messages[1], seen).toBe(
        `${data} stays on disk: the reaper still needs it for "${held}"`
      );
      expect(messages[2], seen).toBe(
        `the removal of ${store} failed, so the reaper keeps it: planted: the bus store could not be removed`
      );
      expect(messages[3], seen).toStartWith(
        `the reaper's list was not written for ${root}: EISDIR`
      );
      // The list on disk is still the one reapRunDir wrote, which removes no log, and the reaper
      // ran it after its stop of the server.
      expect(
        record.registered?.map(({ key }) => key),
        seen
      ).toEqual([`directory ${root}`]);
      expect(record.registered?.[0]?.commands, seen).toEqual([dataAndStores(root)]);
      expect(
        record.listed?.map(({ key }) => key),
        seen
      ).toEqual([`directory ${root}`, held]);
      expect(record.listed?.[0]?.commands, seen).toEqual([dataAndStores(root)]);
      const summary = /ran (\d+) commands, for (\d+) entries \((.*)\)\n/.exec(result.stderr);
      expect(summary?.slice(1), seen).toEqual(["2", "2", `directory ${root}, ${held}`]);
      expect(record.afterStop, seen).toEqual({
        dataKept: true,
        logsKept: record.logs ?? [],
        storeRemoved: false,
        templateDataRemoved: true,
      });
    }
  );
});

test("a one-stack run with its logs kept that is killed before its stop leaves the reaper a plan that removes no log", async () => {
  await withHeldPostgres(
    { keepLogs: true, killed: true },
    ({ alive, ended, record, result, seen }) => {
      expect(result.code, seen).toBe(0);
      expect(ended, seen).toEqual({ code: null, signal: "SIGKILL" });
      expect(record.servers, seen).toHaveLength(1);
      const root = record.root ?? "";
      const data = join(root, "worker-0", "pgdata");
      const held = `Postgres ${data}`;
      // Every log is still on disk after the reaper, which stopped the server with no failure and
      // then removed the data and the store.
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
      expect(alive, seen).toEqual([]);
      expect(result.stderr, seen).not.toContain(`e2e/reaper.ts: ${held}:`);
      expect(result.stderr, seen).not.toContain(`e2e/reaper.ts: directory ${root}:`);
      expect(existsSync(data), seen).toBe(false);
      expect(existsSync(join(root, "worker-0", "nats-store")), seen).toBe(false);
      expect(existsSync(join(root, "template", "pgdata")), seen).toBe(false);
      // From its registration on, the plan for the run directory removes only the data and the
      // store, and the reaper ran it after its stop of the server.
      expect(record.registered?.[0]?.commands, seen).toEqual([dataAndStores(root)]);
      expect(
        record.listed?.map(({ key }) => key),
        seen
      ).toEqual([`directory ${root}`, held]);
      expect(record.listed?.[0]?.commands, seen).toEqual([dataAndStores(root)]);
      const summary = /ran (\d+) commands, for (\d+) entries \((.*)\)\n/.exec(result.stderr);
      expect(summary?.slice(1), seen).toEqual(["2", "2", `directory ${root}, ${held}`]);
    }
  );
});
