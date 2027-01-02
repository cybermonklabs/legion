import { afterEach, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const KEY = "DEMO-1";
const SESSION = { id: "source-session", kind: "session", origin: { session_title: "Source" } };
const PERSON = { id: "alice", kind: "user" };
const QUESTION = "Q".repeat(1001);
const ISSUE = `/api/v2/issues/${KEY}?include=children&exclude=artifacts`;
const ISSUE_ROW = { created_by: SESSION, key: KEY, status: "triage", title: "Demo" };

type Call = { method: string; path: string; body: Record<string, unknown> | null; auth: string };
type Tally = {
  copied: Record<string, number>;
  left_out: Record<string, number>;
  refused: string[];
};

const dirs: string[] = [];
afterEach(() => {
  for (const dir of dirs.splice(0)) rmSync(dir, { force: true, recursive: true });
});

function json(body: unknown, status = 200): Response {
  return Response.json(body, { status });
}

async function copy(
  source: { asks?: object[]; comments?: object[]; reads?: Record<string, unknown> },
  failEdit = false
): Promise<{ calls: Call[]; code: number; stderr: string; tally: Tally }> {
  const dir = mkdtempSync(join(tmpdir(), "preview-copy-"));
  dirs.push(dir);
  const reads: Record<string, unknown> = {
    "/api/v2/projects": [{ key: "DEMO", name: "Demo" }],
    [ISSUE]: ISSUE_ROW,
    [`/api/v2/issues/${KEY}/artifacts`]: [],
    [`/api/v2/issues/${KEY}/asks?include=thread`]: source.asks ?? [],
    [`/api/v2/issues/${KEY}/comments`]: source.comments ?? [],
    ...source.reads,
  };
  writeFileSync(join(dir, "reads.json"), JSON.stringify(reads));
  writeFileSync(
    join(dir, "read.mjs"),
    [
      "const [verb, flag, path, ...rest] = process.argv.slice(2);",
      'if (verb !== "api" || flag !== "--path" || rest.length > 0) process.exit(9);',
      'const reads = await Bun.file(new URL("reads.json", import.meta.url)).json();',
      'const at = new URL(path, "http://dispatch");',
      'const limit = Number(at.searchParams.get("limit"));',
      'const offset = Number(at.searchParams.get("offset"));',
      'at.searchParams.delete("limit");',
      'at.searchParams.delete("offset");',
      "const found = reads[at.pathname + at.search];",
      "if (found === undefined) process.exit(8);",
      'const most = at.searchParams.get("include") === "thread" ? 20 : 200;',
      "if (Array.isArray(found) && !(limit >= 1 && limit <= most)) process.exit(7);",
      "const items = Array.isArray(found) && found.slice(offset, offset + limit);",
      "console.log(JSON.stringify(items ? { items, limit, offset, total: found.length } : found));",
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
        case `GET /api/v1/issues/${KEY}/artifacts`:
          return json([]);
        case `POST /api/v1/issues/${KEY}/artifacts`:
          return json({ artifact: { id: "document-copy", slug: "verification" } });
        case `GET /api/v1/issues/${KEY}/artifacts/verification/text`:
          return json({ markdown: VERIFICATION });
        case `POST /api/v1/issues/${KEY}/results`:
          return json({});
        case "POST /api/v1/issues":
          return json({ key: KEY });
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
    if (code !== 0)
      return { calls, code, stderr, tally: { copied: {}, left_out: {}, refused: [] } };
    const line = stdout.split("\n").find((l) => l.startsWith("PREVIEW-COPIED "));
    expect(line, stdout + stderr).toBeDefined();
    const copied = JSON.parse((line ?? "").slice("PREVIEW-COPIED ".length));
    return { calls, code, stderr, tally: copied.issues[KEY] as Tally };
  } finally {
    server.stop(true);
  }
}

const VERIFICATION = "# Alpha\n\nAlpha is checked.";
const verificationReads = {
  [ISSUE]: { ...ISSUE_ROW, children: [{ key: "DEMO-2" }], verification_artifact_id: "document" },
  [`/api/v2/issues/${KEY}/artifacts`]: [
    {
      created_at: "2026-01-01T00:00:01Z",
      created_by: SESSION,
      id: "document",
      kind: "doc",
      name: "Verification",
      slug: "verification",
    },
  ],
  [`/api/v2/issues/${KEY}/checks`]: [
    {
      block_id: "c-alpha",
      results: [
        {
          actor: SESSION,
          check_artifact_id: "document",
          check_block_id: "c-alpha",
          check_issue_key: KEY,
          commit_sha: "a".repeat(40),
          created_at: "2026-01-01T00:00:03Z",
          issue_key: KEY,
          verdict: "pass",
        },
      ],
    },
  ],
  "/api/v2/artifacts/document/versions?sort=-number": [
    { authors: [PERSON], number: 2 },
    { authors: [SESSION], number: 1 },
  ],
  "/api/v2/artifacts/document?include=blocks": {
    blocks: [
      { id: "b-title", type: "heading" },
      { id: "b-text", type: "paragraph" },
    ],
  },
  "/api/v2/artifacts/document?include=text": { markdown: VERIFICATION },
};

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

test("lists of more than one page are copied whole", async () => {
  const numbered = (n: number) => `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
  const asks = Array.from({ length: 21 }, (_, n) => ({
    ...longAsk,
    id: numbered(n),
    question: `Question ${n}?`,
    thread: { answers: [] },
  }));
  const comments = Array.from({ length: 201 }, (_, n) => ({
    author: PERSON,
    body: `Comment ${n}.`,
    created_at: "2026-01-01T00:00:03Z",
    id: numbered(1000 + n),
  }));
  const { calls, tally } = await copy({ asks, comments });
  expect(tally).toEqual({ copied: { ask: 21, comment: 201, issue: 1 }, left_out: {}, refused: [] });
  const sent = calls.filter((c) => c.path === `/api/v1/issues/${KEY}/comments`);
  expect(sent.map((c) => c.body?.body)).toEqual(comments.map((c) => c.body));
});

const COMMENTS = `/api/v2/issues/${KEY}/comments`;
const SECOND = `${COMMENTS}?page_token=second`;

test("a list that names its next page is followed to its end", async () => {
  const comment = (n: number) => ({
    author: PERSON,
    body: `Comment ${n}.`,
    created_at: "2026-01-01T00:00:03Z",
    id: `00000000-0000-4000-8000-00000000000${n}`,
  });
  const { tally } = await copy({
    reads: {
      [COMMENTS]: { items: [comment(1)], next: SECOND },
      [SECOND]: { items: [comment(2)], next: null },
    },
  });
  expect(tally.copied).toEqual({ comment: 2, issue: 1 });
});

test("a list whose next pages lead in a circle stops the copy before it writes", async () => {
  const { calls, code, stderr } = await copy({
    reads: { [COMMENTS]: { items: [], next: SECOND }, [SECOND]: { items: [], next: SECOND } },
  });
  expect(code).toBe(1);
  expect(stderr).toContain("names no next page of this list");
  expect(calls).toEqual([]);
});

test("a document is copied as its newest writer left it, with its checks and the place of a comment", async () => {
  const comment = {
    anchor: { artifact_id: "document", block_id: "b-text", quote: "Alpha" },
    author: PERSON,
    body: "Which one?",
    created_at: "2026-01-01T00:00:02Z",
    id: "00000000-0000-4000-8000-000000000003",
  };
  const { calls, tally } = await copy({ comments: [comment], reads: verificationReads });
  expect(tally).toEqual({
    copied: { comment: 1, document: 1, issue: 1, result: 1 },
    left_out: { children: 1 },
    refused: [],
  });
  const sent = (path: string) =>
    calls.find((c) => c.method === "POST" && c.path === `/api/v1/issues/${KEY}/${path}`);
  expect(sent("artifacts")?.body?.content).toBe(VERIFICATION);
  expect(sent("artifacts")?.auth).toContain("dsession=alice.");
  expect(sent("comments")?.body?.anchor).toEqual({
    artifact: "document-copy",
    occurrence: 1,
    quote: "Alpha",
  });
  expect(sent("results")?.body).toMatchObject({
    check: `dispatch://${KEY}/artifact/verification#b-c-alpha`,
    commit: "a".repeat(40),
    verdict: "pass",
  });
});

test("a document whose answer holds no text stops the copy before it writes", async () => {
  const { calls, code, stderr } = await copy({
    reads: { ...verificationReads, "/api/v2/artifacts/document?include=text": {} },
  });
  expect(code).toBe(1);
  expect(stderr).toContain("the answer holds no markdown");
  expect(calls).toEqual([]);
});

test("an ask whose answer holds no question stops the copy before it writes", async () => {
  const { calls, code, stderr } = await copy({ asks: [{ ...longAsk, question: undefined }] });
  expect(code).toBe(1);
  expect(stderr).toContain("the answer holds no question");
  expect(calls).toEqual([]);
});
