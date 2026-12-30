import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("harness-restart");
const directory = join(import.meta.dir, "..");
const pool = join(import.meta.dir, "harness-pool.ts");
const listeners = join(import.meta.dir, "harness-listeners.ts");
const childSeconds = 15;
const hooks = ["DISPATCH_TEST_HOOKS", "DISPATCH_TEST_EMBEDDER_OFF", "DISPATCH_TEST_SETTLE_DELAY"];

interface Serving {
  readonly binary: string;
  readonly pid: number;
  readonly port: number;
  readonly flag: string;
  readonly key: string;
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
            "flag": os.environ["DISPATCH_DOCUMENT_DELETE_FILE"],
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

async function runHarness(mode: "hookless" | "two-server" | "mismatch", scenario: string) {
  const root = scratch();
  const tmp = join(root, "tmp");
  mkdirSync(tmp);
  const settings = mode === "two-server" ? hooks : [];
  const original = serverBinary(join(root, "original"), settings);
  const alternate = serverBinary(join(root, "alternate"), settings);
  const driver = `
import assert from "node:assert/strict";
import { startStacks, stopStacks } from ${JSON.stringify(pool)};
import { readFileSync, writeFileSync } from "node:fs";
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
        DISPATCH_E2E_EMBEDDER: "1",
        DISPATCH_E2E_DOCUMENT_DELETE_MODE: mode === "two-server" ? "project:BOOT" : "off",
        DISPATCH_E2E_PROCESSES: mode === "two-server" ? "2" : "1",
        DISPATCH_E2E_REAL_BROKER: "0",
        DISPATCH_E2E_SERVER_BIN: original,
        ...(mode === "hookless" ? { DISPATCH_E2E_NO_TEST_HOOKS: "1" } : {}),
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
    const flag = stack.env.DISPATCH_E2E_DOCUMENT_DELETE_FILE;
    assert.equal(before.flag, flag);
    assert.equal(readFileSync(flag, "utf8").trim(), "off");
    writeFileSync(flag, "on");
    const stopped = await control("/stop/a");
    assert.equal(stopped.status, 204, stopped.body);
    assert.throws(() => process.kill(before.pid, 0), { code: "ESRCH" });
    const started = await control("/start/a");
    assert.equal(started.status, 204, started.body);
    assert.equal(readFileSync(flag, "utf8").trim(), "off");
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
    const flags = [stack.env.DISPATCH_E2E_DOCUMENT_DELETE_FILE_A, stack.env.DISPATCH_E2E_DOCUMENT_DELETE_FILE_B];
    assert.deepEqual([a.flag, b.flag], flags);
    assert.notEqual(a.flag, b.flag);
    assert.equal(stack.env.DISPATCH_E2E_DOCUMENT_DELETE_FILE, undefined);
    writeFileSync(a.flag, "on");
    writeFileSync(b.flag, "project:CORE");
    const replacement = await control("/start/b", { binary: alternate });
    assert.equal(replacement.status, 204, replacement.body);
    assert.equal(readFileSync(a.flag, "utf8").trim(), "on");
    assert.equal(readFileSync(b.flag, "utf8").trim(), "project:BOOT");
    const replaced = await health(stack.env.DISPATCH_E2E_PORT_B);
    const aAfterReplacement = await health(stack.env.DISPATCH_E2E_PORT_A);
    const proxied = await health(stack.env.DISPATCH_E2E_PORT, "b");
    writeFileSync(b.flag, "off");
    const restore = await control("/restore");
    assert.equal(restore.status, 204, restore.body);
    assert.equal(readFileSync(a.flag, "utf8").trim(), "on");
    assert.equal(readFileSync(b.flag, "utf8").trim(), "project:BOOT");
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

test("the default managed hook expectation refuses a hookless binary before it serves", async () => {
  const result = await runHarness("mismatch", "return { served: true };");
  expect(result.code, result.stderr).not.toBe(0);
  expect(result.originalInvocations).toEqual(["settings"]);
  expect(result.alternateInvocations).toEqual([]);
  expect(result.stderr).toContain(result.original);
  expect(result.stderr).toContain("DISPATCH_E2E_NO_TEST_HOOKS=1");
});
