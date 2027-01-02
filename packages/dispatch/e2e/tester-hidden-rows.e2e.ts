/** @stack real the issue is seeded in the server; the case cuts the live socket and refuses one read while every other read answers, and a control outside the rows is pressed while they are away. */
import type { Browser, BrowserContext, WebSocketRoute } from "@playwright/test";

import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  e2eAgentToken,
  editArtifact,
  getIssueDecisions,
  putIssueState,
  putStep,
  requestApproval,
  userHeaders,
} from "./api";
import { withIssuePage } from "./issue-page-option";
import { composerField } from "./issue-page-l";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

interface Seed {
  readonly plan: string;
  readonly spec: string;
  readonly issue: string;
  readonly threads: Readonly<
    Record<"ask" | "comment" | "handoff" | "message" | "open" | "tree", string>
  >;
}

const REQUIREMENT = "Each notice is stored for a week";
const TASK = "Write the store of the notices";
const CHECK = "The stored notice is read a week later.";
const QUESTION = "Does the log name the gate?";
const ASKED = "Should the store keep the photos?";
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
  const created = await createIssue({
    project: "CORE",
    spec: `:::requirement{#r1}\n${REQUIREMENT}\n:::\n`,
    title: "An issue that is read again",
  });
  const { key } = created;
  const specId = created.primary_artifact_id ?? "";
  const { artifact: plan } = await createIssueArtifact(key, {
    content: `How it is built.\n\n:::plan_task{#t1 serves="dispatch://${key}/spec#b-r1"}\n${TASK}\n:::\n\nThe store is a file.\n\n:::ask{#q1 urgency="med" multiple="false" state="open"}\n${ASKED}\n\n- Yes\n- No\n:::\n`,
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
  const open = await createAsk(key, {
    options: [{ label: "Yes" }, { label: "No" }],
    question: "Does the gate stay open?",
  });
  const placed = await fetch(new URL(`/api/v2/issues/${key}/asks`, baseUrl), {
    body: JSON.stringify({
      actor: { id: sessionIds.planner, kind: "session" },
      options: [{ label: "On leave" }, { label: "After a pause" }],
      question: "When does a row save?",
      under: `dispatch://${key}/comment/${comment}`,
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(placed.status, `STEP a question in the tree: ${await placed.clone().text()}`).toBe(201);
  const { id: inTree } = (await placed.json()) as { readonly id: string };
  const message = await createMessage(
    key,
    { body: "The log is long." },
    { actor: by, as: "agent" }
  );
  await createMessage(key, { body: "It is.", in_reply_to: message.id }, { login: "bob" });
  const quoted = await createComment(key, {
    anchor: { artifact: plan.id, quote: "The store is a file" },
    body: "Which file?",
  });
  await createComment(
    key,
    { body: "They are kept.", reply_to: comment },
    { actor: by, as: "agent" }
  );
  expect(quoted.anchor?.block_id ?? null, "STEP the comment is tied to a block").not.toBeNull();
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
  await createComment(key, { ask_id: open.id, body: "Which gate do you mean?" });
  await editArtifact(
    specId,
    {
      ops: [
        {
          after: "end",
          markdown: `## Decisions\n\n:::decision{#d-one shaped="dispatch://${key}/spec#b-r1"}\n### Keep the log in one file\n\nChosen so the reader finds it.\n:::\n\n:::decision{#d-two shaped="dispatch://${key}/spec#b-r1"}\n### Turn the log each week\n\nChosen so the file stays small.\n:::\n`,
          op: "insert",
        },
      ],
    },
    { actor: by, as: "agent" }
  );
  await expect
    .poll(
      async () =>
        ((await getIssueDecisions(key)).entries ?? []).filter((entry) => entry.waiting_review)
          .length,
      { message: "STEP both decisions wait for a review", timeout: 20_000 }
    )
    .toBe(2);
  await createComment(key, {
    anchor: { artifact: "spec", quote: "Chosen so the file stays small." },
    body: "Say how large it may grow.",
  });
  await requestApproval(specId, {}, { actor: by, as: "agent" });
  await putIssueState(key, {
    dismissed: [
      conversationItemId("comment", comment),
      conversationItemId("ask", ask.id),
      conversationItemId("message", message.id),
      conversationItemId("handoff", handoff.id),
    ].map(pinnedItemMarker),
    pinned: true,
    seq: 1,
  });
  return {
    issue: key,
    plan: plan.id,
    spec: specId,
    threads: {
      ask: ask.id,
      comment,
      handoff: handoff.id,
      message: message.id,
      open: open.id,
      tree: inTree,
    },
  };
}

test.use({ conversation: "rule" });

test.use({ conversation: "rule" });

async function server(page: Page) {
  const state = {
    asked: [] as string[],
    failing: undefined as string | undefined,
    nextOnly: false,
    status: 403,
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
  await page.route("**/api/**", (route) => {
    const { pathname, searchParams } = new URL(route.request().url());
    if (route.request().method() !== "GET") return route.fallback();
    state.asked.push(pathname);
    if (state.nextOnly ? !searchParams.has("before") : pathname !== state.failing)
      return route.fallback();
    state.tries += 1;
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

const place = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`;
  });

const SAYS = /Could(?:n't|n’t| not) /u;
const lines = (page: Page) =>
  page.evaluate(
    (says) =>
      (document.querySelector("main")?.innerText ?? "")
        .split("\n")
        .map((line) => line.trim())
        .filter((line) => new RegExp(says, "u").test(line)),
    SAYS.source
  );

const main = (page: Page) => page.locator("main");
const row = (page: Page, words: string) =>
  main(page).locator("[data-issue-body] [data-node-row]").filter({ hasText: words });

async function opened(
  browser: Browser,
  path: string,
  words: string,
  width: number
): Promise<{ context: BrowserContext; link: Awaited<ReturnType<typeof server>>; page: Page }> {
  const context = await asUser(browser, "alice", { viewport: { height: 1100, width } });
  await withIssuePage(context, "alice");
  const page = await context.newPage();
  const link = await server(page);
  await page.goto(path);
  await expect(
    page.getByText(words).filter({ visible: true }).first(),
    "STEP the page is drawn"
  ).toBeVisible({ timeout: 20_000 });
  await page.waitForTimeout(3000);
  return { context, link, page };
}

async function settle(page: Page, state: { readonly tries: number }): Promise<void> {
  const began = state.tries;
  const until = Date.now() + 40_000;
  let tries = began;
  let since = Date.now();
  while (Date.now() < until) {
    await page.waitForTimeout(250);
    if (state.tries !== tries) {
      tries = state.tries;
      since = Date.now();
    }
    if (tries > began && Date.now() - since > 5000) break;
  }
}

for (const width of [1500, 390] as const) {
  // SLOW(>=2s): one page and one refused next page of a list.
  test(`own hidden 2: Threads, "Show the next" refused at ${width} px: the loaded threads stay and the focus is on a control`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const seed = await seedTree();
    for (let at = 1; at <= 24; at += 1)
      await createComment(seed.issue, { body: `Thread number ${at} of the list.` });
    const { context, link, page } = await opened(
      browser,
      `/issues/${seed.issue}/threads`,
      "Thread number 24 of the list.",
      width
    );
    try {
      const more = main(page).getByRole("button", { name: /^Show the next/u });
      await expect(more, "STEP the list has a next page").toBeVisible();
      const drawn = () => main(page).locator("[data-thread-list] ol > li").count();
      const before = await drawn();
      link.state.nextOnly = true;
      await more.focus();
      await page.keyboard.press("Enter");
      await settle(page, link.state);
      const after = await drawn();
      const end = await place(page);
      console.log(
        `READ HID show next ${width}: rows ${before} > ${after} | ${end} | ${JSON.stringify(await lines(page))} | tries ${link.state.tries}`
      );
      expect(before, "STEP rows are drawn").toBeGreaterThan(15);
      expect(link.state.tries, "STEP the next page was refused").toBeGreaterThan(0);
      expect.soft(after, "the loaded threads stay").toBe(before);
      expect.soft(end, "the focus is off the page body").not.toBe("BODY");
      await link.cut();
      await page.waitForTimeout(8000);
      const later = await drawn();
      console.log(`READ HID show next ${width}, a later read of the first page: rows ${later}`);
      expect(later, "the loaded threads stay through a later good read").toBeGreaterThanOrEqual(
        before
      );
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): one page and one refused read.
  for (const view of ["conversation", "decisions", "dashboard"] as const)
    test(`own hidden 2: "Waiting on you" pressed in ${view} while the questions are refused, at ${width} px: the count stays and the focus is on a control`, async ({
      browser,
    }) => {
      test.setTimeout(120_000);
      const seed = await seedTree();
      const { context, link, page } = await opened(
        browser,
        `/issues/${seed.issue}/${view}`,
        view === "conversation" ? "Keep the photos too." : "Keep the log in one file",
        width
      );
      try {
        const count = page.getByTestId("issue-whose-turn");
        await expect(count, "STEP the head counts what waits").toBeVisible();
        const before = (await count.innerText()).trim();
        link.state.failing = `/api/v1/issues/${seed.issue}/asks`;
        await link.cut();
        await settle(page, link.state);
        const after = (await count.count()) === 0 ? "gone" : (await count.innerText()).trim();
        const said = await lines(page);
        let end = "not pressed";
        if (after !== "gone" && (await count.evaluate((element) => element.tagName)) === "BUTTON") {
          await count.focus();
          await page.keyboard.press("Enter");
          await page.waitForTimeout(3000);
          end = await place(page);
        }
        console.log(
          `READ HID waiting in ${view} ${width}: "${before}" > "${after}" | pressed: ${end} at ${new URL(page.url()).pathname.replace(seed.issue, "ISSUE")} | ${JSON.stringify(said)} > ${JSON.stringify(await lines(page))} | tries ${link.state.tries}`
        );
        expect(link.state.tries, "STEP the questions were refused").toBeGreaterThan(0);
        expect.soft(after, "the count in the head stays").toBe(before);
        expect(end, "the focus is on a control").not.toMatch(/^(?:BODY|not pressed)$/u);
      } finally {
        await context.close();
      }
    });
}

// SLOW(>=2s): one page and one refused read.
for (const [read, words] of [
  ["comments", "Keep the photos too."],
  ["asks", "Shall the log keep the photos?"],
] as const)
  test(`own hidden 2: a contents entry pressed while its row is hidden by refused ${read}, at 1500 px: the entry stays and the focus is on a control`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const seed = await seedTree();
    const { context, link, page } = await opened(
      browser,
      `/issues/${seed.issue}/conversation`,
      words,
      1500
    );
    try {
      const entry = page
        .getByTestId("issue-contents")
        .locator("[data-contents-entry]")
        .filter({ hasText: words.slice(0, 14) })
        .first();
      await expect(entry, "STEP the contents list names the row").toBeVisible();
      link.state.failing = `/api/v1/issues/${seed.issue}/${read}`;
      await link.cut();
      await settle(page, link.state);
      const stays = await entry.isVisible();
      const hidden = (await row(page, words).filter({ visible: true }).count()) === 0;
      const said = await lines(page);
      let end = "not pressed";
      if (stays) {
        await entry.focus();
        await page.keyboard.press("Enter");
        await page.waitForTimeout(3000);
        end = await place(page);
      }
      console.log(
        `READ HID contents ${read}: entry ${stays ? "stays" : "gone"}, row ${hidden ? "hidden" : "drawn"} | pressed: ${end} | ${JSON.stringify(said)} | tries ${link.state.tries}`
      );
      expect(link.state.tries, `STEP the ${read} were refused`).toBeGreaterThan(0);
      if (read === "comments") expect.soft(hidden, "the row is away").toBe(true);
      expect.soft(stays, "the entry stays").toBe(true);
      expect(end, "the focus is on a control").not.toMatch(/^(?:BODY|not pressed)$/u);
    } finally {
      await context.close();
    }
  });

// SLOW(>=2s): one page, one refused read and one send.
for (const width of [1500, 390] as const)
  test(`own hidden 2: a comment sent while the comments are refused brings no old row back, at ${width} px`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const seed = await seedTree();
    const { context, link, page } = await opened(
      browser,
      `/issues/${seed.issue}/conversation`,
      "Keep the photos too.",
      width
    );
    try {
      const old = row(page, "Keep the photos too.").filter({ visible: true });
      await expect(old.first(), "STEP the row is drawn").toBeVisible();
      link.state.failing = `/api/v1/issues/${seed.issue}/comments`;
      await link.cut();
      await settle(page, link.state);
      const away = (await old.count()) === 0;
      const said = await lines(page);
      const field = composerField(page).first();
      await field.click();
      await field.fill("A comment sent meanwhile.");
      const sent = page.waitForResponse(
        (answer) => answer.request().method() === "POST" && /comments/u.test(answer.url())
      );
      await field.press("Enter");
      const status = (await sent).status();
      const seen: string[] = [];
      for (let turn = 0; turn < 24; turn += 1) {
        await page.waitForTimeout(250);
        if ((await old.count()) > 0) seen.push(`${turn * 250} ms`);
      }
      const own = await main(page).getByText("A comment sent meanwhile.").count();
      const end = await place(page);
      console.log(
        `READ HID sent ${width}: ${status} | old row away ${away}, seen again at ${JSON.stringify(seen.slice(0, 3))} | own words drawn ${own} | ${end} | ${JSON.stringify(said)} > ${JSON.stringify(await lines(page))} | tries ${link.state.tries}`
      );
      expect(link.state.tries, "STEP the comments were refused").toBeGreaterThan(0);
      expect.soft(away, "the refused rows are away").toBe(true);
      expect.soft(seen, "no old row comes back").toEqual([]);
      expect.soft(await lines(page), "the error still stands").toEqual(said);
      expect(end, "the focus is off the page body").not.toBe("BODY");
    } finally {
      await context.close();
    }
  });

// SLOW(>=2s): one page and one refused read.
for (const width of [1500, 390] as const)
  test(`own hidden 2: Decisions keeps "Change requested" and shows no line while the comments or the spec's blocks are refused, at ${width} px`, async ({
    browser,
  }) => {
    test.setTimeout(180_000);
    const seed = await seedTree();
    for (const read of [
      `/api/v1/issues/${seed.issue}/comments`,
      `/api/v1/artifacts/${seed.spec}/blocks`,
    ]) {
      const { context, link, page } = await opened(
        browser,
        `/issues/${seed.issue}/decisions`,
        "Turn the log each week",
        width
      );
      try {
        const asks = () =>
          main(page).getByText("Change requested").filter({ visible: true }).count();
        const before = await asks();
        link.state.failing = read;
        if (read.endsWith("/blocks"))
          await editArtifact(
            seed.spec,
            {
              ops: [
                {
                  find: "Chosen so the reader finds it.",
                  op: "replace",
                  with: "Chosen so each reader finds it.",
                },
              ],
            },
            { as: "agent" }
          );
        else await link.cut();
        await settle(page, link.state);
        const after = await asks();
        const said = await lines(page);
        const name = read.replace(seed.issue, "ISSUE").replace(seed.spec, "SPEC");
        console.log(
          `READ HID decisions ${width} ${name}: "Change requested" ${before} > ${after} | ${JSON.stringify(said)} | tries ${link.state.tries}`
        );
        expect(before, "STEP the change is asked for").toBeGreaterThan(0);
        expect(link.state.tries, `STEP ${name} was refused`).toBeGreaterThan(0);
        expect.soft(after, `"Change requested" stays when ${name} is refused`).toBe(before);
        expect.soft(said, `no line when ${name} is refused`).toEqual([]);
      } finally {
        await context.close();
      }
    }
  });
