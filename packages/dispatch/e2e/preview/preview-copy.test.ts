import { afterEach, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const KEY = "DEMO-1";
const SESSION = { id: "source-session", kind: "session", origin: { session_title: "Source" } };
const PERSON = { id: "alice", kind: "user" };
const QUESTION = "Q".repeat(1001);
const SPEC = {
  created_at: "2026-01-01T00:00:00Z",
  created_by: SESSION,
  id: "spec-id",
  kind: "doc",
  name: "spec.md",
  slug: "spec",
};
const PICTURE = { ...SPEC, id: "picture-id", kind: "image", name: "shot.png", slug: "shot-png" };

type Call = { method: string; path: string; body: Record<string, unknown> | null; auth: string };
type Tally = {
  copied: Record<string, number>;
  left_out: Record<string, number>;
  refused: string[];
};

type SourceSpec = { author: object; text: string };

const dirs: string[] = [];
afterEach(() => {
  for (const dir of dirs.splice(0)) rmSync(dir, { force: true, recursive: true });
});

function json(body: unknown, status = 200): Response {
  return Response.json(body, { status });
}

async function copy(
  source: { asks?: object[]; comments?: object[]; spec?: SourceSpec },
  failEdit = false
): Promise<{ calls: Call[]; tally: Tally }> {
  const dir = mkdtempSync(join(tmpdir(), "preview-copy-"));
  dirs.push(dir);
  const reads: Record<string, unknown> = {
    "/api/v1/projects": [{ key: "DEMO", name: "Demo" }],
    [`/api/v1/issues/${KEY}`]: {
      created_by: SESSION,
      key: KEY,
      primary_artifact_id: "spec-id",
      status: "triage",
      title: "Demo",
    },
    [`/api/v2/issues/${KEY}/artifacts?limit=200&offset=0`]: {
      items: source.spec === undefined ? [] : [SPEC, PICTURE],
      total: source.spec === undefined ? 0 : 2,
    },
    "/api/v2/artifacts/spec-id?include=text": { ...SPEC, markdown: source.spec?.text },
    "/api/v2/artifacts/spec-id/versions?limit=1&sort=-number": {
      items: [{ authors: [source.spec?.author], number: 2 }],
      total: 2,
    },
    [`/api/v1/issues/${KEY}/asks?thread=1`]: source.asks ?? [],
    [`/api/v1/issues/${KEY}/comments`]: source.comments ?? [],
  };
  writeFileSync(join(dir, "reads.json"), JSON.stringify(reads));
  writeFileSync(
    join(dir, "read.mjs"),
    [
      "const [verb, flag, path, ...rest] = process.argv.slice(2);",
      'if (verb !== "api" || flag !== "--path" || rest.length > 0) process.exit(9);',
      'const reads = await Bun.file(new URL("reads.json", import.meta.url)).json();',
      "if (!(path in reads)) process.exit(8);",
      "console.log(JSON.stringify(reads[path]));",
    ].join("\n")
  );
  writeFileSync(join(dir, "dispatch"), '#!/bin/sh\nexec "$BUN" "$READS/read.mjs" "$@"\n');
  chmodSync(join(dir, "dispatch"), 0o755);
  writeFileSync(
    join(dir, "scope.json"),
    JSON.stringify({ issues: [KEY], public_projects: ["DEMO"] })
  );

  const calls: Call[] = [];
  const server = Bun.serve({
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/auth/_dev/signin") {
        const login = url.searchParams.get("login");
        return new Response(null, {
          headers: { "Set-Cookie": `dsession=${login}.s.1; Path=/`, location: "/" },
          status: 302,
        });
      }
      const text = await request.text();
      const body = text === "" ? null : (JSON.parse(text) as Record<string, unknown>);
      const auth = request.headers.get("authorization") ?? request.headers.get("cookie") ?? "";
      calls.push({ auth, body, method: request.method, path: url.pathname });
      switch (`${request.method} ${url.pathname}`) {
        case "POST /api/v1/projects":
        case `PATCH /api/v1/issues/${KEY}`:
        case "POST /api/v1/comments/comment-copy/resolve":
        case "POST /api/v1/asks/ask-copy/answer":
          return json({});
        case "GET /api/v1/issues":
          return json([]);
        case "POST /api/v1/issues":
          return json({ key: KEY });
        case `GET /api/v1/issues/${KEY}/artifacts`:
          return json([]);
        case `POST /api/v1/issues/${KEY}/artifacts`:
          return json({ artifact: { id: "spec-copy", slug: "spec" } });
        case `POST /api/v1/issues/${KEY}/asks`:
          if (String(body?.question).length > 1000) return json({ code: "CAP_EXCEEDED" }, 400);
          return json({ id: "ask-copy" });
        case "PATCH /api/v1/asks/ask-copy":
          return failEdit ? json({ code: "EDIT_FAILED" }, 500) : json({ id: "ask-copy" });
        case "GET /api/v1/asks/ask-copy":
          return json({ ask: { answer: null, edited_at: null } });
        case `POST /api/v1/issues/${KEY}/comments`:
          return json({ id: "comment-copy" });
      }
      return json({ code: "NO_STAND_IN" }, 404);
    },
    port: 0,
  });
  try {
    const env: Record<string, string | undefined> = {
      ...process.env,
      BUN: process.execPath,
      PATH: `${dir}:${process.env.PATH}`,
      READS: dir,
    };
    delete env.DISPATCH_E2E_SIGNIN;
    const child = Bun.spawn(
      [
        process.execPath,
        join(import.meta.dir, "preview-copy.ts"),
        "--scope",
        join(dir, "scope.json"),
        "--preview",
        server.url.href,
      ],
      { env, stderr: "pipe", stdout: "pipe" }
    );
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    expect(code, stderr).toBe(0);
    const line = stdout.split("\n").find((l) => l.startsWith("PREVIEW-COPIED "));
    expect(line, stdout + stderr).toBeDefined();
    const copied = JSON.parse((line ?? "").slice("PREVIEW-COPIED ".length));
    return { calls, tally: copied.issues[KEY] as Tally };
  } finally {
    server.stop(true);
  }
}

const longAsk = {
  author: SESSION,
  created_at: "2026-01-01T00:00:01Z",
  id: "00000000-0000-4000-8000-000000000001",
  kind: "question",
  multiple: false,
  options: [{ description: "", label: "Yes" }],
  question: QUESTION,
  thread: {
    answers: [{ at: "2026-01-01T00:00:02Z", selected: ["Yes"], text: null, user: "alice" }],
  },
  urgency: "normal",
};

test("an ask past the create limit opens cut to fit, then its writer edits in the whole question", async () => {
  const { calls, tally } = await copy({ asks: [longAsk] });
  const create = calls.find((c) => c.method === "POST" && c.path === `/api/v1/issues/${KEY}/asks`);
  const edit = calls.find((c) => c.method === "PATCH" && c.path === "/api/v1/asks/ask-copy");
  const opening = String(create?.body?.question);
  expect(opening.length).toBe(1000);
  expect(QUESTION.startsWith(opening.slice(0, -1))).toBe(true);
  expect(edit?.body?.question).toBe(QUESTION);
  expect(edit?.auth).toBe(create?.auth);
  expect(edit?.body?.actor).toEqual(create?.body?.actor);
  expect(create?.body?.actor).toEqual(SESSION);
  expect(calls.some((c) => c.path === "/api/v1/asks/ask-copy/answer")).toBe(true);
  expect(tally.copied).toMatchObject({ answer: 1, ask: 1 });
  expect(tally.refused).toEqual([]);
});

test("an edit that fails after the create leaves the ask and its answer refused, not copied", async () => {
  const { tally } = await copy({ asks: [longAsk] }, true);
  expect(tally.copied.ask).toBeUndefined();
  expect(tally.copied.answer).toBeUndefined();
  expect(tally.refused).toHaveLength(2);
  expect(tally.refused[0]).toStartWith("ask 00000000 ");
  expect(tally.refused[0]).toContain("500 EDIT_FAILED");
  expect(tally.refused[1]).toStartWith("answer 00000000 ");
});

test("a resolved comment counts its resolution as copied", async () => {
  const comment = {
    author: PERSON,
    body: "Looks right.",
    created_at: "2026-01-01T00:00:01Z",
    id: "00000000-0000-4000-8000-000000000002",
    resolved: true,
    resolved_at: "2026-01-01T00:00:02Z",
    resolved_by: PERSON,
  };
  const { calls, tally } = await copy({ comments: [comment] });
  expect(calls.some((c) => c.path === "/api/v1/comments/comment-copy/resolve")).toBe(true);
  expect(tally.copied).toMatchObject({ comment: 1, "comment resolution": 1 });
  expect(tally.refused).toEqual([]);
});

test("the spec is copied with its text as the writer of its newest version, and a picture is left out", async () => {
  const { calls, tally } = await copy({ spec: { author: PERSON, text: "# The demo\n" } });
  const upload = calls.find(
    (c) => c.method === "POST" && c.path === `/api/v1/issues/${KEY}/artifacts`
  );
  expect(upload?.body).toEqual({ content: "# The demo\n", name: "spec.md" });
  expect(upload?.auth).toContain("dsession=alice.");
  expect(tally.copied).toMatchObject({ document: 1 });
  expect(tally.left_out).toEqual({ "artifact image": 1 });
  expect(tally.refused).toEqual([]);
});
