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
  await createAsk(key, { question: "Shall the log keep the photos?" });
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
    threads: { ask: answered.id, comment, handoff: handoff.id, message: message.id },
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
    if (
      pathname.includes("/me/") ||
      !state.failing.some((each) =>
        each.startsWith("*") ? pathname.includes(each.slice(1)) : pathname === each
      )
    )
      return route.fallback();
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

type Kind = "ask" | "comment" | "message";

const LISTS: Readonly<Record<Kind, string>> = {
  ask: "asks",
  comment: "comments",
  message: "messages",
};

interface Case {
  readonly control: "edit" | "reply";
  readonly kind: Kind;
  readonly reads: "the list and the thread" | "the list alone";
  readonly saves: boolean;
  readonly status: 403 | 503;
  readonly width: number;
}

const both = { reads: "the list and the thread", saves: true, status: 403 } as const;
const CASES: readonly Case[] = [1440, 390].flatMap((width) => [
  { ...both, control: "edit", kind: "comment", width } as const,
  { ...both, control: "reply", kind: "comment", width } as const,
  { ...both, control: "reply", kind: "ask", width } as const,
  { ...both, control: "reply", kind: "message", width } as const,
  { ...both, control: "reply", kind: "comment", reads: "the list alone", width } as const,
  { ...both, control: "reply", kind: "comment", saves: false, width } as const,
  { ...both, control: "reply", kind: "comment", status: 503, width } as const,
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

// SLOW(>=2s): one page, one reply in the open thread, and reads of it that fail after that.
for (const { control, kind, reads, saves, status, width } of CASES)
  test(`own open thread 2: ${kind} at ${width} px, ${saves ? "a reply sent" : "nothing sent"}, the focus on ${control}, ${reads} answered ${status}: the focus is on a control or line that stays`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    const seed = await seedTree();
    const id = seed.threads[kind];
    const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
    await withIssuePage(context, "alice");
    try {
      const page = await context.newPage();
      const link = await server(page);
      await page.goto(`/issues/${seed.issue}/threads/${id}`);
      const record = page.locator("[data-thread-record]").first();
      await expect(record, "STEP the thread is open").toBeVisible({ timeout: 20_000 });
      await page.waitForTimeout(3_000);
      if (saves) {
        const field = record.getByRole("textbox").last();
        await field.fill("Yes, keep them.");
        const sent = page.waitForResponse(
          (answer) =>
            answer.request().method() === "POST" &&
            /\/(?:comments|messages)$/u.test(new URL(answer.url()).pathname)
        );
        await record.getByRole("button", { exact: true, name: "Send" }).last().press("Enter");
        expect((await sent).ok(), "STEP the reply is saved").toBe(true);
        await expect(
          record.getByText("Yes, keep them.").last(),
          "STEP the reply is drawn"
        ).toBeVisible();
        await page.waitForTimeout(1_500);
      }
      const own = record.locator(`[data-entry-${control}]`).last();
      await expect(own, "STEP the control is drawn").toBeVisible({ timeout: 10_000 });
      await own.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
      await page.waitForTimeout(300);
      const from = await place(page);
      const before = await look(page);
      link.state.status = status === 503 ? 500 : status;
      link.state.failing = [
        `/api/v1/issues/${seed.issue}/${LISTS[kind]}`,
        ...(reads === "the list alone" ? [] : [`*${id}`]),
      ];
      await link.cut();
      await expect
        .poll(() => link.state.tries, { message: "STEP a read fails", timeout: 25_000 })
        .toBeGreaterThan(0);
      for (let seen = 0, since = Date.now(), end = since + 30_000; Date.now() < end; ) {
        if (link.state.tries !== seen) {
          seen = link.state.tries;
          since = Date.now();
        }
        if (Date.now() - since > 5_000) break;
        await page.waitForTimeout(250);
      }
      const after = await look(page);
      const lines = after.lines.filter((line) => !before.lines.includes(line));
      const none = after.all.filter((line) => line.startsWith("This issue holds no thread"));
      const end = await place(page);
      const stands = await record.count();
      console.log(
        `READ thread ${kind} ${width} ${control} ${saves ? "sent" : "none"} ${reads} ${status}: ${from} > ${end} | thread ${stands > 0 ? "STAYS" : "gone"} | ${JSON.stringify([...lines, ...none])} | tries ${link.state.tries}`
      );
      if (status === 503)
        expect(end.split(" | ")[0], "the focus stays at no answer").toBe(from.split(" | ")[0]);
      else if (saves) expect(end, "the focus is off the page body").not.toBe("BODY");
      else
        expect(end, "nothing was sent, so no error takes the focus").not.toMatch(/^BUTTON Retry/u);
    } finally {
      await context.close();
    }
  });
