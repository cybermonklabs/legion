/** e2e/preview/preview-copy.ts, run as its CLI against a recording `dispatch` first on PATH
 *  (production's GETs, from fixtures) and a recording preview listener that answers each write
 *  as Dispatch does, with the row it wrote. */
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
  authorization: string | null;
};

let dir: string;
let writes: Write[];
let preview: Server<undefined>;
let issues: number;
let signIns: string[];

const copiedAnswerAsk = "55555555-5555-4555-8555-000000000001";
const copiedDeclineAsk = "55555555-5555-4555-8555-000000000002";
const copiedFilteredAsk = "55555555-5555-4555-8555-000000000003";

/** A key of Tailscale's auth-key shape, put together here so the file holds none. */
const canary = ["tskey", "auth", "kAbCdEfGh1CNTRL", "0123456789abcdef"].join("-");
const owner = "owner@example.test";
/** The session cookie the fake preview's dev sign-in gives `login`, in the server's form. */
const cookieOf = (login: string) =>
  `dsession=2.${Buffer.from(login).toString("base64url")}.0.0.mac`;

const fixtures: Record<string, unknown> = {
  "issues/INFRA-2": {
    children: [],
    created_by: { id: owner, kind: "user" },
    key: "INFRA-2",
    primary_artifact_id: null,
    priority: 1,
    status: "in_progress",
    title: "A public issue",
    verification_artifact_id: null,
  },
  "issues/INFRA-2/comments": [
    {
      author: { id: owner, kind: "user" },
      body: "The owner's word.",
      created_at: "2026-01-01T00:00:01Z",
      id: "11111111-1111-4111-8111-111111111111",
      visibility: "project",
    },
    {
      author: { id: "s-1", kind: "session" },
      body: "Only the author sees this.",
      created_at: "2026-01-01T00:00:02Z",
      id: "22222222-2222-4222-8222-222222222222",
      visibility: "author",
    },
    {
      author: { id: "s-1", kind: "session" },
      body: `token ${canary}`,
      created_at: "2026-01-01T00:00:03Z",
      id: "33333333-3333-4333-8333-333333333333",
      visibility: "project",
    },
    {
      author: { id: "s-1", kind: "session" },
      body: `logs:\n${canary}`,
      created_at: "2026-01-01T00:00:03.5Z",
      id: "77777777-7777-4777-8777-777777777777",
      visibility: "project",
    },
  ],
  "issues/INFRA-2/asks?thread=1": [
    {
      author: { id: "s-1", kind: "session" },
      created_at: "2026-01-01T00:00:05Z",
      id: "55555555-5555-4555-8555-555555555555",
      kind: "question",
      multiple: false,
      options: [{ description: `paste ${canary} here`, label: "A" }],
      question: "Which way?",
      thread: { answers: [] },
      urgency: "normal",
    },
  ],
  "issues/INFRA-2/artifacts": [],
  "issues/INFRA-2/messages": [
    {
      message: {
        author: { id: "s-2", kind: "session", origin: { session_title: "agent" } },
        body: "A message.",
        created_at: "2026-01-01T00:00:04Z",
        id: "44444444-4444-4444-8444-444444444444",
      },
      replies: [],
    },
    // A key at the start of a line inside a code block: JSON writes the newline before it as `\n`.
    {
      message: {
        author: { id: "s-2", kind: "session" },
        body: `the key:\n\`\`\`\n${canary}\n\`\`\``,
        created_at: "2026-01-01T00:00:06Z",
        id: "66666666-6666-4666-8666-666666666666",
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
  signIns = [];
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
        const login = url.searchParams.get("login") ?? "";
        signIns.push(login);
        return new Response(null, {
          headers: { location: "/", "set-cookie": `${cookieOf(login)}; Path=/; HttpOnly` },
          status: 302,
        });
      }
      const path = url.pathname.replace("/api/v1/", "") + url.search;
      const text = await request.text();
      if (request.method === "GET" && path === "issues?project=INFRA")
        return Response.json(Array.from({ length: issues }, (_, i) => ({ key: `INFRA-${i + 1}` })));
      writes.push({
        body: text ? JSON.parse(text) : undefined,
        authorization: request.headers.get("authorization"),
        cookie: request.headers.get("cookie"),
        method: request.method,
        path,
      });
      if (request.method === "POST" && path === "issues")
        return Response.json({ key: `INFRA-${++issues}` });
      if (request.method === "POST" && path === "issues/INFRA-2/asks") {
        const ids: Record<string, string> = {
          "Which option now?": copiedAnswerAsk,
          "Can you answer?": copiedDeclineAsk,
          "Can you share that?": copiedFilteredAsk,
        };
        return Response.json({ asked_of: owner, id: ids[JSON.parse(text).question] });
      }
      if (/^asks\/[^/]+\/_test\/decision-history$/.test(path)) {
        return new Response(null, { status: 204 });
      }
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
  // A deployed run's E2E_AGENT_TOKEN, which the copy must drop: e2e/api.ts would send it in place
  // of the harness's `e2e-token`.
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
      env: {
        ...process.env,
        E2E_AGENT_TOKEN: "deployed-token",
        PATH: `${dir}:${process.env.PATH}`,
      },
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

test("the copy writes the issue at its key, as its people and sessions, and sends no author-only or credential-shaped write", async () => {
  const run = await copy({ issues: ["INFRA-2"], public_projects: ["INFRA"] });
  expect(run.stderr).toBe("");
  expect(run.code).toBe(0);
  const posted = writes.filter((w) => w.method === "POST" && w.path === "issues");
  expect(posted.map((w) => w.body?.title)).toEqual([
    expect.stringContaining("Not in this copy"),
    "A public issue",
  ]);
  expect(posted[1].cookie).toBe(cookieOf(owner));
  const comments = writes.filter((w) => w.path === "issues/INFRA-2/comments");
  expect(comments.map((w) => w.body?.body)).toEqual(["The owner's word."]);
  expect(comments[0].cookie).toBe(cookieOf(owner));
  expect(writes.filter((w) => w.path === "issues/INFRA-2/asks")).toEqual([]);
  expect(JSON.stringify(writes)).not.toContain("tskey-");
  expect(JSON.stringify(writes)).not.toContain("Only the author sees this.");
  const message = writes.find((w) => w.path === "issues/INFRA-2/messages");
  expect(message?.body).toEqual({
    actor: { id: "s-2", kind: "session", origin: { session_title: "agent" } },
    body: "A message.",
  });
  expect(message?.authorization).toBe("Bearer e2e-token");
  const last = run.stdout.split("\n").find((line) => line.startsWith("PREVIEW-COPIED "));
  expect(last).toBeDefined();
  const summary = JSON.parse(last?.slice("PREVIEW-COPIED ".length) ?? "{}");
  expect(summary.issues["INFRA-2"].copied).toEqual({ comment: 1, issue: 1, message: 1 });
  expect(summary.issues["INFRA-2"].left_out).toEqual({
    "ask: credential shape": 1,
    "comment: author visibility": 1,
    "comment: credential shape": 2,
    "message: credential shape": 1,
  });
  expect(summary.issues["INFRA-2"].refused).toEqual([]);
});

test("the copy replays answers, replacements and declines as recorded, without making the authors addressees", async () => {
  const first = {
    act: { scopes: ["person"], session: "historical-session", session_proven: true },
    at: "2026-01-01T00:00:07.12Z",
    selected: ["A"],
    text: null,
    user: "earlier-author@example.test",
  };
  const replacement = {
    at: "2026-01-01T00:00:07.123456Z",
    selected: ["B"],
    text: "Reconsidered.",
    user: "replacement-author@example.test",
  };
  const decline = {
    actor: { id: "earlier-decliner@example.test", kind: "user" },
    at: "2026-01-01T00:00:08Z",
    dispatch_words: "The person chose not to answer this question.",
    kind: "declined",
    reason: "Please ask someone else.",
  };
  const question = {
    asked_of: owner,
    author: { id: "s-1", kind: "session" },
    created_at: "2026-01-01T00:00:05Z",
    kind: "question",
    multiple: false,
    options: [{ label: "A" }, { label: "B" }],
    urgency: "normal",
  };
  await writeFile(
    join(dir, "fixtures.json"),
    JSON.stringify({
      ...fixtures,
      "issues/INFRA-2/asks?thread=1": [
        {
          ...question,
          answer: replacement,
          id: "00000000-0000-4000-8000-000000000001",
          question: "Which option now?",
          thread: {
            answers: [{ ...first, id: "read-only-display-id" }, replacement],
          },
        },
        {
          ...question,
          id: "00000000-0000-4000-8000-000000000002",
          question: "Can you answer?",
          resolution: decline,
          thread: { answers: [] },
        },
        {
          ...question,
          id: "00000000-0000-4000-8000-000000000003",
          question: "Can you share that?",
          thread: { answers: [{ ...first, user: canary }] },
        },
      ],
    })
  );
  const result = await copy({ issues: ["INFRA-2"], public_projects: ["INFRA"] });
  expect(result.code).toBe(0);
  expect(result.stderr).toBe("");
  expect(writes.filter((w) => w.path === "issues/INFRA-2/asks")).toHaveLength(3);
  expect(writes.filter((w) => w.path.startsWith("asks/"))).toEqual([
    {
      authorization: "Bearer e2e-token",
      body: { answer: first },
      cookie: null,
      method: "POST",
      path: `asks/${copiedAnswerAsk}/_test/decision-history`,
    },
    {
      authorization: "Bearer e2e-token",
      body: { answer: replacement },
      cookie: null,
      method: "POST",
      path: `asks/${copiedAnswerAsk}/_test/decision-history`,
    },
    {
      authorization: "Bearer e2e-token",
      body: { resolution: decline },
      cookie: null,
      method: "POST",
      path: `asks/${copiedDeclineAsk}/_test/decision-history`,
    },
  ]);
  expect(signIns).not.toContain(first.user);
  expect(signIns).not.toContain(replacement.user);
  expect(signIns).not.toContain(decline.actor.id);
  expect(result.stdout).toContain('"answer: credential shape":1');
  expect(result.stdout).toContain('"refused":[]');
});
