import { afterEach, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const KEY = "DEMO-1";
const SESSION = { id: "source-session", kind: "session", origin: { session_title: "Source" } };
const PERSON = { id: "alice", kind: "user" };
const QUESTION = "Q".repeat(1001);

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

const WHOLE = "?limit=200&offset=0";

function rows(items: object[]): object {
  return { items, limit: 200, offset: 0, total: items.length };
}

function json(body: unknown, status = 200): Response {
  return Response.json(body, { status });
}

async function copy(
  source: { asks?: object[]; comments?: object[]; firstAskLeaves?: boolean; reads?: object },
  failEdit = false
): Promise<{ calls: Call[]; tally: Tally }> {
  const dir = mkdtempSync(join(tmpdir(), "preview-copy-"));
  dirs.push(dir);
  const asks = source.asks ?? [];
  const reads: Record<string, unknown> = {
    [`/api/v2/projects${WHOLE}`]: rows([{ key: "DEMO", name: "Demo" }]),
    [`/api/v2/issues/${KEY}?include=children`]: {
      created_by: SESSION,
      key: KEY,
      primary_artifact_id: "spec",
      status: "triage",
      title: "Demo",
    },
    [`/api/v2/issues/${KEY}/artifacts${WHOLE}`]: rows([]),
    [`/api/v2/issues/${KEY}/comments${WHOLE}`]: rows(source.comments ?? []),
    ...source.reads,
  };
  writeFileSync(join(dir, "reads.json"), JSON.stringify(reads));
  writeFileSync(
    join(dir, "asks.json"),
    JSON.stringify({ asks, leaves: source.firstAskLeaves === true })
  );
  writeFileSync(
    join(dir, "read.mjs"),
    [
      "const [verb, flag, path, ...rest] = process.argv.slice(2);",
      'if (verb !== "api" || flag !== "--path" || rest.length > 0) process.exit(9);',
      'const reads = await Bun.file(new URL("reads.json", import.meta.url)).json();',
      'const url = new URL(path, "http://production");',
      `const asked = url.pathname === "/api/v2/issues/${KEY}/asks";`,
      'if (asked && url.search.startsWith("?include=thread&limit=20&offset=")) {',
      '  const file = new URL("asks.json", import.meta.url);',
      "  const { asks, leaves } = await Bun.file(file).json();",
      '  const offset = Number(url.searchParams.get("offset"));',
      "  const items = asks.slice(offset, offset + 20);",
      "  console.log(JSON.stringify({ items, limit: 20, offset, total: asks.length }));",
      "  if (leaves) await Bun.write(file, JSON.stringify({ asks: asks.slice(1), leaves: false }));",
      "  process.exit(0);",
      "}",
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
        case "POST /api/v2/projects":
        case `PATCH /api/v2/issues/${KEY}`:
        case "PUT /api/v2/comments/comment-copy/state":
        case "PUT /api/v2/asks/ask-copy/state":
          return json({});
        case "GET /api/v2/issues":
          return json(rows([]));
        case "POST /api/v2/issues":
          return json({ key: KEY });
        case `POST /api/v2/issues/${KEY}/asks`:
          if (String(body?.question).length > 1000) return json({ code: "CAP_EXCEEDED" }, 400);
          return json({ id: "ask-copy" }, 201);
        case "PATCH /api/v2/asks/ask-copy":
          return failEdit ? json({ code: "EDIT_FAILED" }, 500) : json({ id: "ask-copy" });
        case "GET /api/v2/asks/ask-copy":
          return json({
            answer: null,
            edited_at: null,
            multiple: false,
            options: [],
            question: QUESTION,
            thread: {},
            urgency: "med",
          });
        case `POST /api/v2/issues/${KEY}/comments`:
          return json({ id: "comment-copy" });
        case `GET /api/v2/issues/${KEY}/artifacts`:
          return json(rows([]));
        case `POST /api/v2/issues/${KEY}/artifacts`:
          return json({
            artifact: { id: "spec-copy", slug: "spec", version_count: 1 },
            version: { number: 1 },
          });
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

function endedAsk(kind: string) {
  return {
    ...longAsk,
    question: "Ship it?",
    resolution: { actor: SESSION, at: "2026-01-01T00:00:02Z", kind, reason: "Settled." },
    thread: {},
  };
}

test("an ask past the create limit opens cut to fit, then its writer edits in the whole question", async () => {
  const { calls, tally } = await copy({ asks: [longAsk] });
  const create = calls.find((c) => c.method === "POST" && c.path === `/api/v2/issues/${KEY}/asks`);
  const edit = calls.find((c) => c.method === "PATCH" && c.path === "/api/v2/asks/ask-copy");
  const opening = String(create?.body?.question);
  expect(opening.length).toBe(1000);
  expect(QUESTION.startsWith(opening.slice(0, -1))).toBe(true);
  expect(edit?.body?.question).toBe(QUESTION);
  expect(edit?.auth).toBe(create?.auth);
  expect(edit?.body?.actor).toEqual(create?.body?.actor);
  expect(create?.body?.actor).toEqual(SESSION);
  expect(
    calls.some((c) => c.path === "/api/v2/asks/ask-copy/state" && c.body?.state === "answered")
  ).toBe(true);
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

test("an ask that leaves the list between two pages takes no other ask out of the copy", async () => {
  const asks = Array.from({ length: 21 }, (_, index) => ({
    ...longAsk,
    id: `00000000-0000-4000-8000-${String(index).padStart(12, "0")}`,
    question: `Question ${index}`,
    thread: {},
  }));
  const { calls, tally } = await copy({ asks, firstAskLeaves: true });
  const opened = calls
    .filter((c) => c.method === "POST" && c.path === `/api/v2/issues/${KEY}/asks`)
    .map((c) => c.body?.question);
  expect(opened).toEqual(asks.slice(1).map(({ question }) => question));
  expect(tally.refused).toEqual([]);
});

test.each([
  ["resolved", "resolved"],
  ["retracted", "retracted"],
  ["withdrawn", "retracted"],
])("an ask that ended as %s ends in the copy as %s", async (kind, state) => {
  const { calls, tally } = await copy({ asks: [endedAsk(kind)] });
  const ends = calls.filter((c) => c.path === "/api/v2/asks/ask-copy/state");
  expect(ends.map((c) => c.body?.state)).toEqual([state]);
  expect(tally.copied).toMatchObject({ ask: 1, resolution: 1 });
  expect(tally.refused).toEqual([]);
});

test("an ask that ended with its document stays open in the copy, and the run lists its end as refused", async () => {
  const { calls, tally } = await copy({ asks: [endedAsk("document_deleted")] });
  expect(calls.some((c) => c.path === "/api/v2/asks/ask-copy/state")).toBe(false);
  expect(tally.copied.ask).toBe(1);
  expect(tally.copied.resolution).toBeUndefined();
  expect(tally.refused).toHaveLength(1);
  expect(tally.refused[0]).toContain("document_deleted");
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
  expect(
    calls.some(
      (c) =>
        c.method === "PUT" &&
        c.path === "/api/v2/comments/comment-copy/state" &&
        c.body?.state === "resolved"
    )
  ).toBe(true);
  expect(tally.copied).toMatchObject({ comment: 1, "comment resolution": 1 });
  expect(tally.refused).toEqual([]);
});

test("a document is copied as the author of its newest version", async () => {
  const spec = {
    created_at: "2026-01-01T00:00:01Z",
    created_by: PERSON,
    id: "spec",
    kind: "doc",
    name: "spec.md",
    slug: "spec",
  };
  const { calls, tally } = await copy({
    reads: {
      [`/api/v2/issues/${KEY}/artifacts${WHOLE}`]: rows([spec]),
      "/api/v2/artifacts/spec?include=text": { ...spec, markdown: "# Launch\n" },
      "/api/v2/artifacts/spec/versions?sort=-number&limit=1": rows([{ authors: [SESSION] }]),
    },
  });
  const upload = calls.find((c) => c.method === "POST" && c.path.endsWith("/artifacts"));
  expect(upload?.body).toMatchObject({ actor: SESSION, content: "# Launch\n", name: "spec.md" });
  expect(tally.copied).toMatchObject({ document: 1 });
  expect(tally.refused).toEqual([]);
});
