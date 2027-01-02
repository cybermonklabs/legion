/** @stack real the issue is seeded in the server; the case cuts the live socket and refuses one read while every other read answers. */
import type { WebSocketRoute } from "@playwright/test";

import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { withIssuePage } from "./issue-page-option";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  e2eAgentToken,
  putStep,
  userHeaders,
} from "./api";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

interface Seed {
  readonly issue: string;
  readonly threads: Readonly<Record<"ask" | "comment" | "handoff" | "message", string>>;
}

const REQUIREMENT = "Each notice is stored for a week";
const TASK = "Write the store of the notices";
const ANSWERED = "Does the log name the gate?";
const NEED = "The log keeps every photo.";

async function postIn(key: string, body: string): Promise<string> {
  const posted = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(posted.ok, `STEP a post in ${key}: ${await posted.clone().text()}`).toBe(true);
  return ((await posted.json()) as { readonly id: string }).id;
}

async function seedTree(): Promise<Seed> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({
    project: "CORE",
    spec: `:::requirement{#r1}\n${REQUIREMENT}\n:::\n`,
    title: "An issue that is read again",
  });
  await createIssueArtifact(key, {
    content: `How it is built.\n\n:::plan_task{#t1 serves="dispatch://${key}/spec#b-r1"}\n${TASK}\n:::\n`,
    name: "plan.md",
  });
  await createIssueArtifact(key, {
    content: "# Checks\n\nRead the log back after a restart.\n",
    name: "verification.md",
  });
  const comment = await postIn(key, "Keep the photos too.");
  const written = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: { id: sessionIds.planner, kind: "session" },
      ops: [
        {
          kind: "requirement",
          op: "create",
          text: NEED,
          under: `dispatch://${key}/comment/${comment}`,
        },
      ],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(written.status, `STEP a requirement in ${key}: ${await written.clone().text()}`).toBe(200);
  const by = {
    id: "own-author",
    kind: "session" as const,
    origin: { session_title: "The own author" },
  };
  const ask = await createAsk(key, { question: "Shall the log keep the photos?" });
  const answered = await createAsk(key, { question: ANSWERED });
  await answerAsk(answered.id, { expected_edited_at: null, selected: [], text: "Yes." });
  const message = await createMessage(
    key,
    { body: "The log is long." },
    { actor: by, as: "agent" }
  );
  await createMessage(key, { body: "It is.", in_reply_to: message.id }, { login: "bob" });
  const handoff = await createHandoff(
    key,
    "implement",
    { phase: "implement", summary: "The log is stored", verified: true },
    by
  );
  await putStep(key, crypto.randomUUID(), {
    agent: `legion-core-${key.toLowerCase()}-implementer`,
    ended_at: "2026-12-01T08:30:00Z",
    generation: 1,
    kind: "step",
    model: "anthropic/claude-opus-5",
    result: "passed",
    role: "implementer",
    started_at: "2026-12-01T08:00:00Z",
    step: 1,
    task: "docs",
    type: "implementation",
  });
  await setPendingCredentialRequests([
    {
      approve_url: "https://secrets.internal.example/approve/record-alice",
      approver: "alice",
      dispatch_scopes: null,
      identifiers: ["DEMO_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-alice",
      requested_at: new Date().toISOString(),
      session: { enrollment: null, request: null },
    },
  ]);
  return {
    issue: key,
    threads: { ask: ask.id, comment, handoff: handoff.id, message: message.id },
  };
}

test.use({ conversation: "rule" });

const SAYS = /Could(n't|n’t| not) |could not be read|may be old|may have changed|unavailable/u;

async function server(page: Page) {
  const state = {
    asked: [] as string[],
    delay: 0,
    failing: undefined as string | undefined,
    gate: undefined as Promise<void> | undefined,
    held: undefined as string | undefined,
    status: 500,
    tries: 0,
  };
  const sockets = new Set<WebSocketRoute>();
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    sockets.add(route);
    const upstream = route.connectToServer();
    route.onMessage((message) => upstream.send(message));
    upstream.onMessage((message) => {
      const text = String(message);
      if (!text.includes('"events_start"')) {
        route.send(message);
        return;
      }
      const frame = JSON.parse(text) as { replay_complete?: boolean };
      if (sockets.size > 0 && cuts > 0) frame.replay_complete = false;
      route.send(JSON.stringify(frame));
    });
    upstream.onClose(
      (code, reason) =>
        void route.close({
          ...(code === undefined ? {} : { code }),
          ...(reason === undefined ? {} : { reason }),
        })
    );
  });
  let cuts = 0;
  await page.route("**/api/**", async (route) => {
    const { pathname } = new URL(route.request().url());
    if (route.request().method() !== "GET") return route.fallback();
    state.asked.push(pathname);
    if (pathname === state.held) return Promise.resolve(state.gate).then(() => route.fallback());
    if (pathname !== state.failing) return route.fallback();
    state.tries += 1;
    if (state.delay > 0) await page.waitForTimeout(state.delay);
    return route.fulfill(
      state.status !== 500
        ? {
            json: { code: state.status === 403 ? "FORBIDDEN" : "GONE", error: "Not for you." },
            status: state.status,
          }
        : { json: { code: "INTERNAL", error: "internal" }, status: 500 }
    );
  });
  return {
    cut: async () => {
      cuts += 1;
      const open = [...sockets];
      sockets.clear();
      for (const route of open) await route.close({ code: 1012 });
    },
    state,
  };
}

const look = (page: Page) =>
  page.evaluate((says) => {
    const all = document.body.innerText
      .split("\n")
      .map((line) => line.trim())
      .filter((line) => line !== "");
    const lines = all.filter((line) => new RegExp(says, "u").test(line));
    return {
      all,
      length: (document.querySelector("main") as HTMLElement | null)?.innerText.length ?? 0,
      lines,
    };
  }, SAYS.source);

const short = (path: string, seed: Seed) =>
  path.replaceAll(seed.issue, "ISSUE").replaceAll(/[0-9a-f]{8}-[0-9a-f-]{27}/gu, "ID");

const active = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}`;
  });

const WORDS = {
  asks: ANSWERED,
  comments: "Keep the photos too.",
  messages: "The log is long.",
} as const;
type Read = keyof typeof WORDS;

const ORDERS = [
  "as the page opens",
  "with that row chosen",
  "with that row chosen while the read is out",
] as const;
type Order = (typeof ORDERS)[number];

const ROWS: readonly (readonly [string, Read, Order])[] = [
  ...(["comments", "messages", "asks"] as const).flatMap((read) =>
    ORDERS.map((order) => ["conversation", read, order] as const)
  ),
  ...ORDERS.map((order) => ["decisions", "asks", order] as const),
  ...(["comments", "messages", "asks"] as const).map(
    (read) => ["activity", read, "as the page opens"] as const
  ),
];

const has = (page: Page, where: string, words: string) =>
  page
    .locator(where)
    .first()
    .evaluate((node, said) => (node as HTMLElement).innerText.includes(said), words);

// SLOW(>=2s): one page with its margin, whose read is refused and later answered again.
for (const [view, read, order] of ROWS)
  test(`own unmarked reader 2: ${view}, the ${read} refused alone, ${order}: their rows go and an error says so`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const seed = await seedTree();
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
    await withIssuePage(context, "alice");
    try {
      const page = await context.newPage();
      const link = await server(page);
      const words = WORDS[read];
      await page.goto(`/issues/${seed.issue}/${view}`);
      const row = page.locator("main [data-node-row]").filter({ hasText: words }).first();
      const choose = async () => {
        await row.click({ position: { x: 40, y: 10 } });
        await page.waitForTimeout(700);
      };
      if (view === "activity")
        await expect
          .poll(async () => (await look(page)).length, { timeout: 20_000 })
          .toBeGreaterThan(60);
      else await expect(row, "STEP the row is drawn").toBeVisible({ timeout: 20_000 });
      await page.waitForTimeout(3_500);
      if (order === "with that row chosen") await choose();
      const before = await look(page);
      link.state.status = 403;
      link.state.failing = `/api/v1/issues/${seed.issue}/${read}`;
      if (order === "with that row chosen while the read is out") link.state.delay = 2_500;
      await link.cut();
      await expect
        .poll(() => link.state.tries, { message: "STEP the read is refused", timeout: 25_000 })
        .toBeGreaterThan(0);
      if (order === "with that row chosen while the read is out") await choose();
      for (let seen = 0, since = Date.now(), end = since + 30_000; Date.now() < end; ) {
        if (link.state.tries !== seen) {
          seen = link.state.tries;
          since = Date.now();
        }
        if (Date.now() - since > link.state.delay + 5_000) break;
        await page.waitForTimeout(250);
      }
      const after = await look(page);
      const lines = after.lines.filter((line) => !before.lines.includes(line));
      const main = await has(page, "main", words);
      const whole = await has(page, "body", words);
      link.state.failing = undefined;
      link.state.delay = 0;
      await link.cut();
      await page.waitForTimeout(9_000);
      const end = await look(page);
      const back = await has(page, view === "activity" ? "body" : "main", words);
      console.log(
        `READ unmarked ${view} ${read} ${order}: tries ${link.state.tries} | main ${main ? "KEEPS" : "gone"} | page ${whole ? "KEEPS" : "gone"} | ${JSON.stringify(lines)} | answered again: ${back ? "back" : "NOT BACK"}, ${JSON.stringify(end.lines.filter((line) => lines.includes(line)))}`
      );
      expect
        .soft(lines.join(" | "), "no part says that it shows old rows")
        .not.toMatch(/Showing what was last loaded/u);
      expect
        .soft(lines.join(" | "), "an error says that the read failed")
        .toMatch(/Could(?:n't|n’t| not) load/u);
      if (view !== "activity") expect.soft(main, "the view keeps the refused rows").toBe(false);
      expect.soft(back, "the rows are back once the read answers").toBe(true);
    } finally {
      await context.close();
    }
  });
