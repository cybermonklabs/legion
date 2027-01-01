import { afterEach, expect, test } from "bun:test";
import { createServer } from "node:http";
import { join } from "node:path";
import { brokerStandIns } from "./broker-stand-ins";
import {
  AGENT_IDENTITY,
  cleanupAll,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  tempDir,
  trackServer,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

const DISPATCH_ENTRY = join(import.meta.dir, "../../bin/dispatch.ts");
const MESSAGE_ID = "00000000-0000-0000-0000-000000000001";

async function spawnDispatch(
  args: string[],
  env: Record<string, string>
): Promise<{ code: number; stdout: string; stderr: string }> {
  const child = Bun.spawn([process.execPath, DISPATCH_ENTRY, ...args], {
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code: code ?? 1, stdout, stderr };
}

function launcherWithSession(dir: string, session: string) {
  return mockLauncherSocket(dir, (kind) => {
    if (kind === "agent") {
      return {
        id: "",
        state: "ok",
        ...AGENT_IDENTITY,
        session,
        saved: dir,
      };
    }
    return { id: "", state: "ok", ...AGENT_IDENTITY, saved: dir };
  });
}

const hosts: [string, Record<string, string>][] = [
  ["Claude Code inherited Envoy id", { DISPATCH_HOST: "claude", ENVOY_SESSION_ID: "stale-envoy" }],
  [
    "Claude Code native session",
    { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: "stale-claude" },
  ],
  ["Codex child thread", { DISPATCH_HOST: "codex", CODEX_THREAD_ID: "stale-codex" }],
  [
    "Codex registered session",
    {
      DISPATCH_HOST: "codex",
      CODEX_THREAD_ID: "stale-thread",
      AGENT_SESSION_OMP_ID: "stale-registration",
    },
  ],
  ["Oh My Pi", { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "stale-pi" }],
  ["no host", {}],
  ["another program", { DISPATCH_HOST: "other" }],
  ["Claude Code without a local session", { DISPATCH_HOST: "claude" }],
  ["Codex without a local thread", { DISPATCH_HOST: "codex" }],
];

async function readMessage(dir: string, extra: Record<string, string>) {
  const received: string[] = [];
  const server = createServer((req, res) => {
    received.push(req.url ?? "");
    if (req.url === "/api/v1/whoami") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ kind: "agent", session: null, sign_in_required: false }));
      return;
    }
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(
      JSON.stringify({
        message: {
          id: MESSAGE_ID,
          issue_key: null,
          body: "answer",
          blocks: [],
          author: { kind: "session", id: "s" },
          created_at: "2026-01-01T00:00:00Z",
        },
      })
    );
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  trackServer(server);
  const addr = server.address();
  if (!addr || typeof addr === "string") throw new Error("missing HTTP address");
  const result = await spawnDispatch(["read", "--message", MESSAGE_ID], {
    ...extra,
    DISPATCH_URL: `http://127.0.0.1:${addr.port}`,
    DISPATCH_TOKEN: "tok",
    HOME: dir,
    PATH: process.env["PATH"] ?? "",
  });
  return { ...result, received };
}

for (const [name, host] of hosts) {
  test(`a managed read uses the launcher session with ${name}`, async () => {
    const dir = tempDir();
    const { socketPath } = launcherWithSession(dir, "launcher-session");
    const { code, received } = await readMessage(dir, {
      ...host,
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    });
    expect(received).toEqual([
      "/api/v1/whoami",
      `/api/v1/messages/${MESSAGE_ID}?session=launcher-session`,
    ]);
    expect(code).toBe(0);
  });
}

test("standalone Claude Code keeps the native session", async () => {
  const { code, received } = await readMessage(tempDir(), {
    DISPATCH_HOST: "claude",
    CLAUDE_CODE_SESSION_ID: "native-session",
    DISPATCH_SESSION_ID: "another",
  });
  expect(received).toEqual([
    "/api/v1/whoami",
    `/api/v1/messages/${MESSAGE_ID}?session=native-session`,
  ]);
  expect(code).toBe(0);
});

test("a missing managed socket blocks a read even with a local login and session", async () => {
  const dir = tempDir();
  const { code, received, stdout, stderr } = await readMessage(dir, {
    DISPATCH_HOST: "claude",
    ENVOY_SESSION_ID: "stale",
    [LAUNCHER_SOCKET_VARIABLE]: join(dir, "missing.sock"),
  });
  expect(code).not.toBe(0);
  expect(stdout + stderr).toContain("launcher identity failed");
  expect(received).toEqual([]);
});

const { podEnvironment } = brokerStandIns("managed-proxy");

for (const [name, host, managed, expected] of [
  [
    "a native child",
    { DISPATCH_HOST: "codex", CODEX_THREAD_ID: "native" },
    true,
    "launcher-session",
  ],
  ["another program", { DISPATCH_HOST: "other" }, true, "launcher-session"],
  ["a terminal", { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: "native" }, false, "native"],
] as const) {
  test(`proxy dry run selects the Dispatch session for ${name}`, async () => {
    const dir = tempDir();
    const result = await spawnDispatch(
      ["proxy", "--dry-run", "--socket", join(dir, "proxy.sock"), "--", "true"],
      {
        ...podEnvironment("http://127.0.0.1:1", "http://127.0.0.1:2"),
        DISPATCH_STATE_DIR: dir,
        DISPATCH_TOKEN_BROKER: "1",
        ...host,
        ...(managed
          ? { [LAUNCHER_SOCKET_VARIABLE]: launcherWithSession(dir, expected).socketPath }
          : {}),
      }
    );
    expect(result.code).toBe(0);
    expect(result.stdout.split("\n")).toContain(`Session: ${expected}`);
  });
}

test("the proxy refuses a missing launcher even with a native session", async () => {
  const dir = tempDir();
  const result = await spawnDispatch(
    ["proxy", "--dry-run", "--socket", join(dir, "proxy.sock"), "--", "true"],
    {
      ...podEnvironment("http://127.0.0.1:1", "http://127.0.0.1:2"),
      DISPATCH_STATE_DIR: dir,
      DISPATCH_TOKEN_BROKER: "1",
      DISPATCH_HOST: "claude",
      CLAUDE_CODE_SESSION_ID: "native",
      [LAUNCHER_SOCKET_VARIABLE]: join(dir, "missing.sock"),
    }
  );
  expect(result.code).not.toBe(0);
  expect(result.stderr).toContain("launcher identity failed");
  expect(result.stdout).toBe("");
});
