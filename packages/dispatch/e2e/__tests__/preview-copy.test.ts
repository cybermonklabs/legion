/** preview-copy.ts, run as its CLI against a recording `dispatch` first on PATH (production's
 *  GETs, from fixtures) and a recording preview listener. */
import { afterEach, beforeEach, expect, test } from "bun:test";
import { chmod, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Server } from "bun";

type Write = {
  method: string;
  path: string;
  body: Record<string, unknown> | undefined;
  cookie: string | null;
};

let dir: string;
let writes: Write[];
let preview: Server<undefined>;
let issues: number;

const fixtures: Record<string, unknown> = {
  "issues/INFRA-2": {
    key: "INFRA-2",
    title: "A public issue",
    status: "in_progress",
    priority: 1,
    created_by: { kind: "user", id: "owner@example.test" },
    children: [],
    primary_artifact_id: null,
    verification_artifact_id: null,
  },
  "issues/INFRA-2/comments": [
    {
      id: "11111111-1111-4111-8111-111111111111",
      body: "The owner's word.",
      author: { kind: "user", id: "owner@example.test" },
      created_at: "2026-01-01T00:00:01Z",
      visibility: "project",
    },
    {
      id: "22222222-2222-4222-8222-222222222222",
      body: "Only the author sees this.",
      author: { kind: "session", id: "s-1" },
      created_at: "2026-01-01T00:00:02Z",
      visibility: "author",
    },
    // A key of Tailscale's auth-key shape, put together here so the file holds none.
    {
      id: "33333333-3333-4333-8333-333333333333",
      body: `token ${["tskey", "auth", "kAbCdEfGh1CNTRL", "0123456789abcdef"].join("-")}`,
      author: { kind: "session", id: "s-1" },
      created_at: "2026-01-01T00:00:03Z",
      visibility: "project",
    },
  ],
  "issues/INFRA-2/asks?thread=1": [],
  "issues/INFRA-2/artifacts": [],
  "issues/INFRA-2/messages": [
    {
      message: {
        id: "44444444-4444-4444-8444-444444444444",
        body: "A message.",
        author: { kind: "session", id: "s-2", origin: { session_title: "agent" } },
        created_at: "2026-01-01T00:00:04Z",
      },
      replies: [],
    },
  ],
  projects: [{ key: "INFRA", name: "Infrastructure" }],
};

beforeEach(async () => {
  dir = await mkdtemp(join(tmpdir(), "preview-copy-"));
  writes = [];
  issues = 0;
  await writeFile(join(dir, "fixtures.json"), JSON.stringify(fixtures));
  // `dispatch api --path /api/v1/<path>`: the fixture at <path>, and each read recorded.
  await writeFile(
    join(dir, "dispatch"),
    `#!/usr/bin/env bash\npath=\${3#/api/v1/}\necho "$path" >> "${dir}/reads"\njq -e --arg p "$path" '.[$p] // error("no fixture")' "${dir}/fixtures.json"\n`
  );
  await chmod(join(dir, "dispatch"), 0o755);
  preview = Bun.serve({
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/auth/_dev/signin") {
        return new Response(null, {
          headers: {
            location: "/",
            "set-cookie": `dsession=${url.searchParams.get("login")}; Path=/`,
          },
          status: 302,
        });
      }
      const path = url.pathname.replace("/api/v1/", "") + url.search;
      const text = await request.text();
      if (request.method !== "GET")
        writes.push({
          body: text ? JSON.parse(text) : undefined,
          cookie: request.headers.get("cookie"),
          method: request.method,
          path,
        });
      if (request.method === "GET" && path === "projects") return Response.json([]);
      if (request.method === "GET" && path.startsWith("issues?project=INFRA"))
        return Response.json({ total: issues });
      if (request.method === "POST" && path === "issues")
        return Response.json({ key: `INFRA-${++issues}` });
      if (path === "issues/INFRA-2/messages") return Response.json({ message: { id: "m-copy" } });
      return Response.json({ id: `copy-${writes.length}` });
    },
  });
});

afterEach(async () => {
  preview.stop(true);
  await rm(dir, { force: true, recursive: true });
});

async function copy(scope: object): Promise<{ code: number; stdout: string; stderr: string }> {
  await writeFile(join(dir, "scope.json"), JSON.stringify(scope));
  const child = Bun.spawn(
    [
      "bun",
      join(import.meta.dir, "../preview/preview-copy.ts"),
      "--scope",
      join(dir, "scope.json"),
      "--preview",
      preview.url.href,
    ],
    {
      env: { ...process.env, PATH: `${dir}:${process.env.PATH}` },
      stderr: "pipe",
      stdout: "pipe",
    }
  );
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stderr, stdout };
}

const reads = () => readFile(join(dir, "reads"), "utf8").catch(() => "");

test("an issue of a project the scope does not name public stops the run before any read or write", async () => {
  const run = await copy({ issues: ["INFRA-2", "VLX-2"], public_projects: ["INFRA"] });
  expect(run.code).toBe(2);
  expect(run.stderr).toContain("VLX-2: its project VLX is not in public_projects");
  expect(await reads()).toBe("");
  expect(writes).toEqual([]);
});

test("the copy writes the issue at its key, as its people and sessions, and leaves out author-only and credential-shaped items", async () => {
  const run = await copy({ issues: ["INFRA-2"], public_projects: ["INFRA"] });
  expect(run.stderr).toBe("");
  expect(run.code).toBe(0);
  const posted = writes.filter((w) => w.method === "POST" && w.path === "issues");
  expect(posted.map((w) => w.body?.title)).toEqual([
    expect.stringContaining("Not in this copy"),
    "A public issue",
  ]);
  expect(posted[1].cookie).toBe("dsession=owner@example.test");
  const comments = writes.filter((w) => w.path === "issues/INFRA-2/comments");
  expect(comments.map((w) => w.body?.body)).toEqual(["The owner's word."]);
  expect(comments[0].cookie).toBe("dsession=owner@example.test");
  expect(JSON.stringify(writes)).not.toContain("tskey-");
  expect(JSON.stringify(writes)).not.toContain("Only the author sees this.");
  const message = writes.find((w) => w.path === "issues/INFRA-2/messages");
  expect(message?.body).toEqual({
    actor: { id: "s-2", kind: "session", origin: { session_title: "agent" } },
    body: "A message.",
  });
  const last = run.stdout.split("\n").find((line) => line.startsWith("PREVIEW-COPIED "));
  expect(last).toBeDefined();
  const summary = JSON.parse(last?.slice("PREVIEW-COPIED ".length) ?? "{}");
  expect(summary.issues["INFRA-2"].left_out).toEqual({
    "comment: author visibility": 1,
    "comment: credential shape": 1,
  });
  expect(summary.issues["INFRA-2"].refused).toEqual([]);
});
