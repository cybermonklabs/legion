import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { heldArtifactAnswer } from "../../test/artifact-list";
import {
  AGENT_IDENTITY,
  cleanupAll,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  spawnDispatch,
  tempDir,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

const MESSAGE_ID = "00000000-0000-0000-0000-000000000001";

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
const picture = "dispatch://agent/ses-pic/artifact/shot-png@v1";
const png = Buffer.from("89504e470d0a1a0a0000000d49484452", "hex");
const launcher = "launcher-acp-session";
const hosts: [string, Record<string, string>, string][] = [
  [
    "Claude thread",
    { DISPATCH_HOST: "claude", CLAUDE_CODE_SESSION_ID: "claude-local" },
    "claude-local",
  ],
  [
    "Claude Envoy session",
    { DISPATCH_HOST: "claude", ENVOY_SESSION_ID: "envoy-local", CLAUDE_CODE_SESSION_ID: "other" },
    "envoy-local",
  ],
  ["Codex thread", { DISPATCH_HOST: "codex", CODEX_THREAD_ID: "codex-local" }, "codex-local"],
  [
    "registered Codex session",
    { DISPATCH_HOST: "codex", CODEX_THREAD_ID: "other", AGENT_SESSION_OMP_ID: "registered" },
    "registered",
  ],
  ["Oh My Pi", { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "pi-local" }, "pi-local"],
  ["launcher fallback", { DISPATCH_HOST: "claude" }, launcher],
];

describe("managed command routing", () => {
  for (const [name, host, native] of hosts) {
    test(`${name} keeps its ledger, subscriptions and picture history locally`, async () => {
      const dir = tempDir();
      const { socketPath } = launcherWithSession(dir, launcher);
      const shot = {
        id: "pic-1",
        issue_key: null,
        project: "",
        session_id: "ses-pic",
        slug: "shot-png",
        name: "shot.png",
        kind: "image",
        versions: [{ number: 1, mime: "image/png", size: png.length }],
      };
      const sessions: (string | null)[] = [];
      const interests: string[] = [];
      let downloads = 0;
      const server = Bun.serve({
        port: 0,
        hostname: "127.0.0.1",
        fetch(request) {
          const url = new URL(request.url);
          const path = url.pathname;
          if (path === `/api/v1/messages/${MESSAGE_ID}`) {
            sessions.push(url.searchParams.get("session"));
            return Response.json({
              message: {
                id: MESSAGE_ID,
                issue_key: null,
                author: { kind: "human", id: "h" },
                body: `![shot.png](${picture})`,
                target: null,
                in_reply_to: null,
                deliveries: [],
                created_at: "2026-10-08T00:00:00Z",
              },
              replies: [],
            });
          }
          const held = heldArtifactAnswer(new URL(request.url), [
            {
              id: "pic-1",
              session_id: "ses-pic",
              slug: "shot-png",
              name: "shot.png",
              kind: "image",
              versions: [{ number: 1, mime: "image/png", size: png.length }],
            },
          ]);
          if (held !== undefined) return held;
          if (path === "/api/v2/artifacts/pic-1/versions/1") {
            downloads++;
            return new Response(png, { headers: { "Content-Type": "image/png" } });
          }
          if (path === "/api/v2/issues/DSP-1/messages" && request.method === "POST")
            return Response.json(
              {
                id: "message-1",
                issue_key: "DSP-1",
                advice: {
                  issue_status: "in_progress",
                  session_writes_since_human: 0,
                  your_open_asks: [],
                },
              },
              { headers: { "Idempotency-Key": request.headers.get("Idempotency-Key") ?? "" } }
            );
          if (path.startsWith("/v1/interests/")) {
            interests.push(path);
            return Response.json({ session_id: native, machine_id: "m", dir: "/", topics: [] });
          }
          if (path === "/api/v1/whoami")
            return Response.json({ kind: "agent", session: null, sign_in_required: false });
          return new Response("unexpected request", { status: 404 });
        },
      });
      try {
        const env = {
          ...host,
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_URL: server.url.origin,
          DISPATCH_TOKEN: "test",
          ENVOY_URL: server.url.origin,
          ENVOY_TOKEN: "listener",
          HOME: dir,
          DISPATCH_STATE_DIR: dir,
          PATH: process.env["PATH"] ?? "",
        };
        const read = ["read", "--message", MESSAGE_ID];
        const first = await spawnDispatch(read, env);
        const second = await spawnDispatch(read, env);
        const write = await spawnDispatch(["message", "--issue", "DSP-1", "--body", "hello"], env);
        expect([first.code, second.code, write.code]).toEqual([0, 0, 0]);
        expect(sessions).toEqual([launcher, launcher]);
        expect(interests).toEqual([`/v1/interests/${native}`]);
        const local = join(dir, "sessions", native);
        expect(
          readFileSync(join(local, "results.jsonl"), "utf8")
            .trim()
            .split("\n")
            .map((line) => JSON.parse(line).tool)
        ).toEqual(["dispatch_read", "dispatch_read", "dispatch_message"]);
        if (native !== launcher) expect(existsSync(join(dir, "sessions", launcher))).toBe(false);
        expect(first.stdout).toContain("- picture: " + local + "/");
        expect(second.stdout).toContain("shown earlier this session");
        expect(downloads).toBe(1);
      } finally {
        await server.stop(true);
      }
    });
  }
});

test("Claude with no local id records a refusal under the launcher session", async () => {
  const dir = tempDir();
  const { socketPath } = launcherWithSession(dir, launcher);
  const refused = await spawnDispatch(
    ["ask", "--issue", "DSP-1", "--question", "x".repeat(1001), "--option", "A"],
    {
      DISPATCH_HOST: "claude",
      [LAUNCHER_SOCKET_VARIABLE]: socketPath,
      DISPATCH_URL: "http://127.0.0.1:1",
      DISPATCH_TOKEN: "test",
      HOME: dir,
      DISPATCH_STATE_DIR: dir,
      PATH: process.env["PATH"] ?? "",
    }
  );
  expect(refused.code).toBe(2);
  expect(refused.stdout).toContain("1001 UTF-16 units");
  const entry = JSON.parse(readFileSync(join(dir, "sessions", launcher, "results.jsonl"), "utf8"));
  expect(entry.tool).toBe("dispatch_ask");
  expect(entry.error).toBe(refused.stdout.trimEnd());
});
