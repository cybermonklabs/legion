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
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

interface Seed {
  readonly plan: string;
  readonly issue: string;
  readonly threads: Readonly<Record<"ask" | "comment" | "handoff" | "message", string>>;
}

const REQUIREMENT = "Each notice is stored for a week";
const TASK = "Write the store of the notices";
const CHECK = "The stored notice is read a week later.";
const QUESTION = "Does the log name the gate?";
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
  const { artifact: plan } = await createIssueArtifact(key, {
    content: `How it is built.\n\n:::plan_task{#t1 serves="dispatch://${key}/spec#b-r1"}\n${TASK}\n:::\n`,
    name: "plan.md",
  });
  await createIssueArtifact(key, {
    content: `# Checks\n\nRead the log back after a restart.\n\n:::check{#c1 serves="dispatch://${key}/spec#b-r1" surface="browser" run="bun run e2e"}\n${CHECK}\n:::\n`,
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
  const answered = await createAsk(key, { question: QUESTION });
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
    plan: plan.id,
    threads: { ask: ask.id, comment, handoff: handoff.id, message: message.id },
  };
}

test.use({ conversation: "rule" });

const SAYS = /Could(n't|n’t| not) |could not be read|may be old|may have changed|unavailable/u;

async function server(page: Page) {
  const state = {
    asked: [] as string[],
    delay: 0,
    failing: [] as string[],
    gate: undefined as Promise<void> | undefined,
    held: undefined as string | undefined,
    refused: [] as string[],
    since: 0,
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
    if (!state.failing.includes(pathname)) return route.fallback();
    state.tries += 1;
    state.refused.push(
      `${Date.now() - state.since} ${pathname.split("/").at(-1)}${new URL(route.request().url()).search}`
    );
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

interface Filled {
  readonly read:
    | "asks"
    | "blocks"
    | "comments"
    | "coverage"
    | "handoffs"
    | "messages"
    | "results"
    | "steps";
  readonly row: (page: Page) => Locator;
  readonly view: string;
}

const node = (words: RegExp | string) => (page: Page) =>
  page.locator("main [data-node-row]").filter({ hasText: words }).first();
const threadRow = (words: string) => (page: Page) =>
  page.locator("[data-thread-row]").filter({ hasText: words }).first();
const entry = (words: RegExp | string) => (page: Page) =>
  page.locator("[data-history-entry]").filter({ hasText: words }).first();

const COMMENT = "Keep the photos too.";
const MESSAGE = "The log is long.";

const FILLED: readonly Filled[] = [
  { read: "comments", row: node(COMMENT), view: "conversation" },
  { read: "messages", row: node(MESSAGE), view: "conversation" },
  { read: "asks", row: node(QUESTION), view: "conversation" },
  { read: "coverage", row: node(REQUIREMENT), view: "spec" },
  { read: "blocks", row: node(TASK), view: "plan" },
  {
    read: "steps",
    row: (page) =>
      page
        .locator("main")
        .getByText(/Started Dec/u)
        .first(),
    view: "plan",
  },
  {
    read: "results",
    row: (page) => page.locator("main").getByText(CHECK).first(),
    view: "verification",
  },
  { read: "comments", row: threadRow(COMMENT), view: "threads" },
  { read: "messages", row: threadRow(MESSAGE), view: "threads" },
  { read: "asks", row: threadRow(QUESTION), view: "threads" },
  { read: "comments", row: entry(COMMENT), view: "activity" },
  { read: "messages", row: entry(MESSAGE), view: "activity" },
  { read: "asks", row: entry(QUESTION), view: "activity" },
  { read: "handoffs", row: entry(/handoff|handed/iu), view: "activity" },
  { read: "steps", row: entry(/implementer/iu), view: "activity" },
  { read: "asks", row: node(QUESTION), view: "decisions" },
];

const pathOf = (seed: Seed, read: Filled["read"]) =>
  read === "blocks" ? `/api/v2/artifacts/${seed.plan}` : `/api/v1/issues/${seed.issue}/${read}`;

type Case = {
  readonly also?: Filled["read"];
  readonly saves: boolean;
  readonly width: number;
};

const TOGETHER: Readonly<Record<string, readonly [Filled["read"], Filled["read"]]>> = {
  activity: ["comments", "steps"],
  conversation: ["comments", "messages"],
  plan: ["blocks", "steps"],
  threads: ["comments", "asks"],
};

const CASES: readonly (readonly [Filled, Case])[] = FILLED.flatMap((filled) => [
  ...[1440, 390].map((width) => [filled, { saves: true, width }] as const),
  [filled, { saves: false, width: 1440 }] as const,
  ...(TOGETHER[filled.view]?.[0] === filled.read
    ? [1440, 390].map(
        (width) => [filled, { also: TOGETHER[filled.view]?.[1], saves: true, width }] as const
      )
    : []),
]);

const place = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (!(own instanceof HTMLElement) || own === document.body) return "BODY";
    let said = "";
    for (
      let box: HTMLElement | null = own, up = 0;
      box !== null && up < 4;
      box = box.parentElement, up += 1
    )
      if (/Could(?:n't|n’t| not) /u.test(box.innerText)) {
        said = box.innerText.replace(/\s+/gu, " ").slice(0, 60);
        break;
      }
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.innerText).trim().replace(/\s+/gu, " ").slice(0, 40)} | beside: ${said}`;
  });

const SETS: readonly (readonly Filled["read"][])[] = [
  ["comments"],
  ["comments", "asks"],
  ["comments", "messages"],
  ["asks", "messages"],
  ["comments", "asks", "messages"],
];

// SLOW(>=2s): one page, one save, and a timeline of fifteen seconds after the refusals.
for (const reads of SETS)
  test(`own threads together: the ${reads.join(", ")} refused: the rows go and an error says so`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    const seed = await seedTree();
    const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
    await withIssuePage(context, "alice");
    try {
      const page = await context.newPage();
      const link = await server(page);
      await page.goto(`/issues/${seed.issue}/threads`);
      const own = threadRow(COMMENT)(page);
      await expect(own, "STEP the row is drawn").toBeVisible({ timeout: 20_000 });
      await page.waitForTimeout(3_000);
      const saved = page.waitForResponse((answer) => answer.request().method() === "PATCH");
      await page.getByRole("button", { exact: true, name: "Edit title" }).focus();
      await page.keyboard.press("1");
      await saved;
      await page.waitForTimeout(1_500);
      await own.focus();
      link.state.status = 403;
      link.state.since = Date.now();
      link.state.failing = reads.map((each) => pathOf(seed, each));
      await link.cut();
      const steps: string[] = [];
      for (let step = 0; step < 30; step += 1) {
        await page.waitForTimeout(500);
        const now = await look(page);
        const rows = await page.locator("[data-thread-row]").count();
        const said = now.lines.filter((line) => line.startsWith("Could")).length;
        const words = `rows ${rows} errors ${said} ${(await place(page)).slice(0, 24)}`;
        if (!steps.at(-1)?.endsWith(words)) steps.push(`${Date.now() - link.state.since} ${words}`);
      }
      console.log(`READ together ${reads.join("+")}: ${steps.join(" > ")}`);
      console.log(`READ together ${reads.join("+")} refused: ${link.state.refused.join(" ; ")}`);
      expect.soft(await own.isVisible(), "a refused list keeps its row").toBe(false);
      expect((await look(page)).lines.join(" | ")).toMatch(/Could not load the threads/u);
    } finally {
      await context.close();
    }
  });
