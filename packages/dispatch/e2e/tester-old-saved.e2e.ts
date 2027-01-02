/** @stack real the issue is seeded in the server; the case cuts the live socket and refuses one read while every other read answers. */
import type { WebSocketRoute } from "@playwright/test";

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
  const { key } = await createIssue({
    project: "CORE",
    spec: `:::requirement{#r1}\n${REQUIREMENT}\n:::\n`,
    title: "An issue that is read again",
  });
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
  return {
    issue: key,
    plan: plan.id,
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
      (pathname.includes("/me/") && !state.failing.includes(pathname)) ||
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

interface Place {
  readonly control: (page: Page, seed: Seed) => Locator;
  readonly name: string;
  readonly path: (seed: Seed) => string;
  readonly reads: (seed: Seed) => readonly string[];
  readonly reach?: (page: Page) => Promise<void>;
}

const issueRead = (seed: Seed, read: string) => `/api/v1/issues/${seed.issue}/${read}`;

const PLACES: readonly Place[] = [
  {
    control: (page, seed) =>
      page
        .locator(`[data-tree-row="ask/${seed.threads.tree}"]`)
        .getByRole("radio")
        .filter({ visible: true })
        .first(),
    name: "the tree view, a question's answer form",
    path: (seed) => `/issues/${seed.issue}/conversation?conversation=tree`,
    reads: (seed) => [issueRead(seed, "asks")],
  },
  {
    control: (page) => page.locator("#issue-threads-panel [data-inbox-row] a:visible").first(),
    name: "Threads, a row that waits on the reader",
    path: (seed) => `/issues/${seed.issue}/threads?threads=1&section=waiting`,
    reads: () => ["/api/v1/me/replies"],
  },
  {
    control: (page, seed) =>
      page.locator(`[data-issue-threads-handoff="${seed.threads.handoff}"] button:visible`).first(),
    name: "Threads, an open handoff",
    path: (seed) =>
      `/issues/${seed.issue}/threads/${seed.threads.handoff}?threads=1&section=agents`,
    reads: (seed) => [issueRead(seed, "handoffs"), `/api/v1/handoffs/${seed.threads.handoff}`],
  },
  {
    control: (page) =>
      page
        .getByRole("button", { name: /references on block$/u })
        .filter({ visible: true })
        .first(),
    name: "the plan, a button for a block's references",
    path: (seed) => `/issues/${seed.issue}/plan`,
    reads: (seed) => [`/api/v1/artifacts/${seed.plan}/blocks`, `/api/v2/artifacts/${seed.plan}`],
  },
  {
    control: (page) =>
      page
        .locator('[data-dispatch-ask-block="q1"]')
        .getByRole("radio")
        .filter({ visible: true })
        .first(),
    name: "the plan, a question's answer form, with the tree view opened before",
    path: (seed) => `/issues/${seed.issue}/conversation?conversation=tree`,
    reach: async (page) => {
      await page.getByRole("tab", { name: /^Plan/u }).first().click();
      await expect(
        page.locator("main").getByText(ASKED).filter({ visible: true }).first()
      ).toBeVisible({
        timeout: 20_000,
      });
    },
    reads: (seed) => [issueRead(seed, "asks")],
  },
];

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

// SLOW(>=2s): one page, one save, and one refused read after it.
for (const { control, name, path, reach, reads } of PLACES)
  for (const width of [1440, 390] as const)
    test(`own old page 2: ${name}, at ${width} px, a save, the focus on it, then its read refused: the focus is not on the page body`, async ({
      browser,
    }) => {
      test.setTimeout(90_000);
      const seed = await seedTree();
      const context = await asUser(browser, "alice", { viewport: { height: 900, width } });
      try {
        const page = await context.newPage();
        const link = await server(page);
        await page.goto(path(seed));
        await page.waitForTimeout(4_000);
        await reach?.(page);
        const own = control(page, seed);
        await own.waitFor({ state: "visible", timeout: 20_000 }).catch(async () => {
          const rows = await page.evaluate(() =>
            [...document.querySelectorAll("[data-tree-row]")].map(
              (row) =>
                `${row.getAttribute("data-tree-row")?.slice(0, 12)} ${(row as HTMLElement).innerText.replace(/\s+/gu, " ").slice(0, 50)} radios ${row.querySelectorAll("[role=radio], input[type=radio]").length}`
            )
          );
          console.log(`READ old MISSING ${name} ${width}: ${JSON.stringify(rows)}`);
        });
        await expect(own, "STEP the control is drawn").toBeVisible({ timeout: 2_000 });
        const saved = page.waitForResponse((answer) => answer.request().method() === "PATCH");
        await page.getByRole("button", { exact: true, name: "Edit title" }).focus();
        await page.keyboard.press("1");
        await saved;
        await page.waitForTimeout(1_500);
        await own.evaluate((element) => (element as HTMLElement).focus({ preventScroll: true }));
        await page.waitForTimeout(300);
        const from = await place(page);
        const before = await look(page);
        const asked = [...new Set(link.state.asked)].filter((each) =>
          /asks|blocks|replies|handoffs/u.test(each)
        );
        link.state.status = 403;
        link.state.failing = [...reads(seed)];
        await link.cut();
        await expect
          .poll(() => link.state.tries, {
            message: `STEP the read is refused; read before: ${asked.join(" ")}`,
            timeout: 25_000,
          })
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
        const end = await place(page);
        const fresh = after.all.filter((line) => !before.all.includes(line)).slice(0, 4);
        console.log(
          `READ old ${name} ${width}: ${from} > ${end} | control ${(await own.isVisible()) ? "STAYS" : "gone"} | ${JSON.stringify(lines)} | new ${JSON.stringify(fresh.map((line) => line.slice(0, 60)))} | tries ${link.state.tries}`
        );
        expect(from, "STEP the control holds the focus").not.toBe("BODY");
        if (!(await own.isVisible()))
          expect
            .soft(
              after.all
                .filter((line) => !before.all.includes(line))
                .some((line) => /Could(?:n't|n’t| not) |is not on this issue/u.test(line)),
              "a line says why the control is gone"
            )
            .toBe(true);
        expect(end, "the focus is off the page body").not.toBe("BODY");
      } finally {
        await context.close();
      }
    });
