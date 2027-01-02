/** @stack real the issue is seeded in the server; the case cuts the live socket and refuses one read while every other read answers, and compares the whole page before and after. */
import type { WebSocketRoute } from "@playwright/test";

import { conversationItemId, eventItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  e2eAgentToken,
  editArtifact,
  getIssue,
  getIssueDecisions,
  getIssueEvents,
  patchIssue,
  putIssueState,
  putStep,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { issueCheckIn, moveCheckInClock, recordReminder, turnOnCheckIn } from "./check-ins";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { inboxPane, selectRow } from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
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
  const daemon = {
    actor: { id: "legion-daemon:CORE", kind: "session" as const },
    as: "agent" as const,
  };
  const moved = await createMessage(key, { body: "The daemon moved the claim." }, daemon);
  await createMessage(
    key,
    { body: "The new session holds it.", in_reply_to: moved.id },
    { actor: by, as: "agent" }
  );
  await createComment(key, { body: "The daemon placed a note." }, daemon);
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
  const priority = await createPriority({ owner: "alice", title: "Keep each notice" });
  const { advances_revision } = await getIssue(key);
  await patchIssue(key, { advances: [priority.id], advances_revision });
  const filed = (await getIssueEvents(key)).find(({ type }) => type.startsWith("artifact."));
  if (filed === undefined) throw new Error("STEP no event of a filed document");
  await putIssueState(key, {
    dismissed: [
      eventItemId(filed),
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

/** A comment thread of the Inbox with a check-in that is on and one recorded reminder. */
async function remindedThread(): Promise<string> {
  await setLiveSessions([THREAD_SESSION]);
  const issue = await createIssue({ project: "CORE", title: "Calendar release" });
  const thread = await seedCommentThread(issue.key, "What is ready?", "The checks are running.");
  await turnOnCheckIn("alice", issue.key, thread, THREAD_SESSION.session_id);
  const on = (await issueCheckIn(issue.key)).check_in;
  if (on === null) throw new Error("STEP no check-in");
  await moveCheckInClock(on.interval_hours * 3600 + 60);
  const recorded = await recordReminder(issue.key, THREAD_SESSION.session_id, on.id);
  if (!recorded.ok) throw new Error(`STEP no reminder: ${recorded.status} ${recorded.code}`);
  return thread;
}

/** A request for two documents, the first of them approved before at version 1 and changed since. */
async function requestOfTwo(): Promise<string> {
  const planner = {
    actor: { id: sessionIds.planner, kind: "session" as const },
    as: "agent" as const,
  };
  const issue = await createIssue({
    project: "CORE",
    spec: "The ledger moves in May.\n\nThe old store stays for a week.\n",
    title: "Ledger move",
  });
  const spec = issue.primary_artifact_id;
  await createIssueArtifact(
    issue.key,
    { content: "# Checks\n\nThe ledger reads each lease once.\n", name: "verification.md" },
    planner
  );
  const first = withOpenedAsk(await requestApproval(spec, { summary: "The first plan." }, planner));
  await answerAsk(first.ask.id, {
    expected_edited_at: first.ask.edited_at,
    selected: ["Approve"],
  });
  await editArtifact(
    spec,
    { ops: [{ find: "in May", op: "replace", with: "in the month of June" }] },
    planner
  );
  const again = withOpenedAsk(
    await requestApproval(
      spec,
      { include_verification: true, summary: "The plan with a later month." },
      planner
    )
  );
  return again.ask.id;
}

test.afterEach(async () => moveCheckInClock(0));

test.use({ conversation: "rule" });

test.use({ conversation: "rule" });

async function server(page: Page) {
  const state = {
    asked: [] as string[],
    failing: undefined as string | undefined,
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
    const { pathname: path, searchParams } = new URL(route.request().url());
    if (route.request().method() !== "GET") return route.fallback();
    const part = searchParams.getAll("include").join("+");
    const pathname = path.endsWith("/me/inbox")
      ? `${path}?${searchParams}`.replace(/\?$/u, "")
      : part !== "" && /\/issues\/[^/]+$/u.test(path)
        ? `${path}?include=${part}`
        : path;
    state.asked.push(pathname);
    if (pathname !== state.failing) return route.fallback();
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

/** Each text and each control that the page draws, with the part of the page that it is in. */
const shot = (page: Page) =>
  page.evaluate(() => {
    const clean = (words: string) =>
      words
        .replace(/\s+/gu, " ")
        .replace(
          /(?<![\d.])(?:just now|\d+ ?(?:sec|min|seconds?|minutes?|hours?|s|m|h|d)(?: ago)?\b)|\bnow\b/gu,
          "T"
        )
        .trim();
    const partOf = (element: Element) => {
      if (element.closest('[data-testid="issue-history"]') !== null) return "view";
      if (element.closest("[data-issue-header]") !== null) return "head";
      if (element.closest("[data-details]") !== null) return "details";
      const aside = element.closest("aside, [data-margin-sheet]");
      if (aside !== null) return `aside ${aside.getAttribute("aria-label") ?? ""}`.trim();
      if (element.closest("[data-sidebar], nav") !== null) return "navigation";
      if (element.closest("[role=tabpanel], [data-issue-body]") !== null) return "view";
      if (element.closest("main") === null) return "shell";
      return document.querySelector("[data-issue-page]") === null ? "head" : "view";
    };
    const seen = (element: Element) =>
      element.checkVisibility({ opacityProperty: false, visibilityProperty: true });
    const found: string[] = [];
    const blocks = new Map<Element, string>();
    const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    for (let node = walk.nextNode(); node !== null; node = walk.nextNode()) {
      const parent = node.parentElement;
      if (parent === null || parent.closest("script, style, template") !== null) continue;
      if ((node.textContent ?? "").trim() === "" || !seen(parent)) continue;
      let block: Element = parent;
      while (
        block.parentElement !== null &&
        block !== document.body &&
        getComputedStyle(block).display.startsWith("inline")
      )
        block = block.parentElement;
      blocks.set(block, `${blocks.get(block) ?? ""}${node.textContent}`);
    }
    for (const [block, words] of blocks) found.push(`${partOf(block)} | text | ${clean(words)}`);
    for (const control of document.querySelectorAll<HTMLElement>(
      "button, a[href], input, textarea, select, summary, [role=button], [role=radio], [role=tab], [role=menuitem], [role=option], [role=treeitem], [contenteditable=true]"
    )) {
      if (!seen(control)) continue;
      const held =
        control.matches(":disabled") || control.getAttribute("aria-disabled") === "true"
          ? " (held)"
          : "";
      const name = clean(
        control.getAttribute("aria-label") ??
          (control.innerText ||
            control.getAttribute("placeholder") ||
            ("labels" in control ? [...((control.labels ?? []) as Iterable<HTMLElement>)] : [])
              .map((label) => label.innerText)
              .join(" ") ||
            `a ${control.getAttribute("type") ?? "box"} without a name`)
      );
      found.push(
        `${partOf(control)} | ${control.getAttribute("role") ?? control.tagName.toLowerCase()} | ${name.slice(0, 90)}${held}`
      );
    }
    return found;
  });

/** What `after` has less often than `before`. */
function lessIn(before: readonly string[], after: readonly string[]): string[] {
  const left = new Map<string, number>();
  for (const each of after) left.set(each, (left.get(each) ?? 0) + 1);
  return before.filter((each) => {
    const count = left.get(each) ?? 0;
    left.set(each, count - 1);
    return count <= 0;
  });
}

const settledShot = async (page: Page) => {
  let last = await shot(page);
  for (let turn = 0; turn < 12; turn += 1) {
    await page.waitForTimeout(900);
    const next = await shot(page);
    if (lessIn(last, next).length + lessIn(next, last).length === 0) return next;
    last = next;
  }
  return last;
};

const short = (path: string, seed: Seed) =>
  path
    .replaceAll(seed.issue, "ISSUE")
    .replaceAll(seed.plan, "PLAN")
    .replaceAll(/[0-9a-f]{8}-[0-9a-f-]{27}/gu, "ID");

interface Inbox {
  readonly reminded: string;
  readonly request: string;
}

interface Opened {
  readonly inbox?: (inbox: Inbox) => string;
  readonly name: string;
  readonly outline?: true;
  readonly path: (seed: Seed) => string;
  readonly tab?: RegExp;
  readonly step?: (page: Page) => Promise<void>;
  readonly words: RegExp | string;
}

const NEW = (view: string, words: string, rest = view): Opened => ({
  name: `new-${view}`,
  outline: true,
  path: (seed) => `/issues/${seed.issue}/${rest.replace("COMMENT", seed.threads.comment)}`,
  words,
});
const TREE = (seed: Seed) => `/issues/${seed.issue}/conversation?conversation=tree`;
const OLD = (name: string, tab: RegExp, words: string): Opened => ({
  name: `old-${name}`,
  path: TREE,
  tab,
  words,
});

const PARTS: Record<string, readonly Opened[]> = {
  inbox: [
    {
      inbox: ({ reminded }) => replyRowId(reminded),
      name: "inbox-thread",
      path: () => "/",
      words: "The checks are running.",
    },
    {
      inbox: ({ reminded }) => replyRowId(reminded),
      name: "inbox-check-ins",
      path: () => "/?type=check-in",
      words: "The checks are running.",
    },
  ],
  "inbox request": [
    {
      inbox: ({ request }) => request,
      name: "inbox-request",
      path: () => "/",
      words: /month of June/u,
    },
    {
      inbox: ({ request }) => request,
      name: "inbox-request-second",
      path: () => "/",
      step: async (page) =>
        inboxPane(page)
          .getByRole("tab", { name: /verification\.md/u })
          .first()
          .click(),
      words: "The ledger reads each lease once.",
    },
  ],
  margin: [
    {
      name: "margin-pinned",
      path: TREE,
      tab: /^Spec/u,
      step: async (page) => page.getByRole("tab", { exact: true, name: "Pinned" }).first().click(),
      words: "Keep the photos too.",
    },
    {
      name: "old-reply",
      path: (seed) => `/issues/${seed.issue}/conversation`,
      step: async (page) =>
        page
          .getByRole("list", { name: "Conversation turns" })
          .locator(":scope > li")
          .filter({ has: page.getByText("The log is long.", { exact: true }) })
          .getByRole("button", { name: "Reply" })
          .first()
          .click(),
      words: "Replying to",
    },
  ],
  "new 1": [
    NEW("conversation", "Keep the photos too."),
    NEW("spec", REQUIREMENT),
    NEW("plan", TASK),
  ],
  "new 2": [
    NEW("verification", CHECK),
    NEW("decisions", "Keep the log in one file"),
    NEW("dashboard", "Keep the log in one file"),
  ],
  "new 3": [
    NEW("threads", "Keep the photos too."),
    NEW("thread-open", "They are kept.", "threads/COMMENT"),
    NEW("activity", "The daemon moved the claim."),
  ],
  "old 1": [
    { name: "old-tree", path: TREE, words: "Keep the photos too." },
    OLD("spec", /^Spec/u, REQUIREMENT),
    OLD("plan", /^Plan/u, TASK),
  ],
  "old 2": [
    OLD("verification", /^Verification/u, CHECK),
    OLD("decisions", /^Decisions/u, "Keep the log in one file"),
    OLD("dashboard", /^Dashboard/u, "Keep the log in one file"),
    OLD("activity", /^Activity/u, "updated the issue"),
  ],
  "old 3": [
    {
      name: "old-conversation",
      path: (seed) => `/issues/${seed.issue}/conversation`,
      words: "Keep the photos too.",
    },
    {
      name: "old-threads",
      path: (seed) => `/issues/${seed.issue}/threads?threads=1&section=all`,
      words: "Keep the photos too.",
    },
    {
      name: "old-thread-open",
      path: (seed) => `/issues/${seed.issue}/threads/${seed.threads.comment}?threads=1&section=all`,
      words: "They are kept.",
    },
  ],
};

/** Who the reader is: without it there is no page to compare. */
const SHELL = /\/whoami$/u;

// SLOW(>=2s): one issue, then each page is opened once for each read that it repeats.
for (const [part, pages] of Object.entries(PARTS))
  test(`own outside 8: ${part}, each read with no answer, refused, with no answer again, then answered`, async ({
    browser,
  }) => {
    test.setTimeout(3_000_000);
    const seed = await seedTree();
    const inbox = part.startsWith("inbox")
      ? { reminded: await remindedThread(), request: await requestOfTwo() }
      : undefined;
    const stopped: string[] = [];
    for (const each of pages) {
      const open = async () => {
        const context = await asUser(browser, "alice", { viewport: { height: 1100, width: 1500 } });
        if (each.outline) await withIssuePage(context, "alice");
        const page = await context.newPage();
        const link = await server(page);
        await page.goto(each.path(seed));
        if (each.inbox !== undefined && inbox !== undefined)
          await selectRow(page, each.inbox(inbox));
        if (each.tab !== undefined) {
          await page
            .locator("main")
            .getByText("Keep the photos too.")
            .filter({ visible: true })
            .first()
            .waitFor({ timeout: 20_000 });
          await page.getByRole("tab", { name: each.tab }).first().click();
        }
        if (each.step !== undefined) {
          await page.waitForTimeout(2000);
          await each
            .step(page)
            .catch((error) =>
              console.log(`READ ${each.name}: NO STEP ${String(error).slice(0, 250)}`)
            );
        }
        await page
          .getByText(each.words)
          .filter({ visible: true })
          .first()
          .waitFor({ timeout: 20_000 })
          .catch(() => console.log(`READ ${each.name}: NOT READY`));
        await page.waitForTimeout(2500);
        return { context, link, page };
      };
      try {
        const first = await open();
        const at = first.link.state.asked.length;
        const plain = await settledShot(first.page);
        await first.link.cut();
        await first.page.waitForTimeout(9000);
        const loaded = new Set(first.link.state.asked.slice(0, at));
        const again = [...new Set(first.link.state.asked.slice(at))].filter(
          (path) => loaded.has(path) && !SHELL.test(path) && path !== `/api/v1/issues/${seed.issue}`
        );
        const quiet = await settledShot(first.page);
        const parts = new Map<string, number>();
        for (const line of plain) {
          const name = line.split(" | ")[0] ?? "";
          parts.set(name, (parts.get(name) ?? 0) + 1);
        }
        console.log(
          `READ PAGE ${each.name}: ${JSON.stringify([...parts])} | reads ${JSON.stringify(again.map((path) => short(path, seed)))}`
        );
        console.log(
          `READ PAGE ${each.name} with nothing refused | less ${JSON.stringify(lessIn(plain, quiet))} | more ${JSON.stringify(lessIn(quiet, plain))}`
        );
        console.log(
          `READ PAGE ${each.name} head ${JSON.stringify(plain.filter((line) => /^(?:head|details|aside)/u.test(line)).map((line) => line.slice(0, 70)))}`
        );
        await first.context.close();
        for (let from = 0; from < again.length; from += 5) {
          await Promise.all(
            again.slice(from, from + 5).map(async (failing) => {
              const { context, link, page } = await open();
              const settle = async () => {
                const began = link.state.tries;
                const until = Date.now() + 40_000;
                let tries = began;
                let since = Date.now();
                while (Date.now() < until) {
                  await page.waitForTimeout(250);
                  if (link.state.tries !== tries) {
                    tries = link.state.tries;
                    since = Date.now();
                  }
                  if (tries > began && Date.now() - since > 5000) break;
                }
                return await settledShot(page);
              };
              const before = await settledShot(page);
              const name = `${each.name} | ${short(failing, seed)}`;
              link.state.failing = failing;
              link.state.status = 500;
              await link.cut();
              const unanswered = await settle();
              const unread = link.state.tries;
              console.log(
                `READ OUT ${name} | no answer ${unread} | less ${JSON.stringify(lessIn(before, unanswered))} | more ${JSON.stringify(lessIn(unanswered, before))}`
              );
              link.state.status = 403;
              await link.cut();
              const refused = await settle();
              const tries = link.state.tries;
              console.log(
                `READ OUT ${name} | refused ${tries - unread} | less ${JSON.stringify(lessIn(before, refused))} | more ${JSON.stringify(lessIn(refused, before))}`
              );
              link.state.status = 500;
              await link.cut();
              const silent = await settle();
              console.log(
                `READ OUT ${name} | then 500 ${link.state.tries - tries} | less ${JSON.stringify(lessIn(refused, silent))} | more ${JSON.stringify(lessIn(silent, refused))}`
              );
              link.state.failing = undefined;
              const asked = link.state.asked.length;
              await link.cut();
              let again = false;
              for (const until = Date.now() + 30_000; !again && Date.now() < until; ) {
                await page.waitForTimeout(250);
                again = link.state.asked.slice(asked).includes(failing);
              }
              if (!again) console.log(`READ OUT ${name} | not asked again within 30 s`);
              const answeredAt = Date.now();
              let end = await settledShot(page);
              while (
                Date.now() - answeredAt < 25_000 &&
                (lessIn(before, end).length > 0 || lessIn(end, before).length > 0)
              ) {
                await page.waitForTimeout(500);
                end = await settledShot(page);
              }
              console.log(
                `READ OUT ${name} | answered ${Date.now() - answeredAt} | less ${JSON.stringify(lessIn(before, end))} | more ${JSON.stringify(lessIn(end, before))}`
              );
              await context.close();
            })
          );
        }
      } catch (error) {
        console.log(`READ ${each.name}: STOPPED ${String(error).slice(0, 300)}`);
        stopped.push(each.name);
      }
    }
    expect(stopped, "STEP each page was read").toEqual([]);
  });
