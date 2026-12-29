/** @stack real a thread row's type is the server's ask_type, and Mark all read by type is a server write */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  dismissInbox,
  getInbox,
  listMyReplies,
  patchIssue,
  requestApproval,
  reviewArtifact,
  withOpenedAsk,
} from "./api";
import { controlRow } from "./filters";
import { typeFilterCount } from "./inbox-filter";
import { decisionBlock } from "./inbox-reading-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { bandHeadings } from "./inbox-view";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PROBE = { intervals: [50, 100, 200, 500] };

interface Seeded {
  readonly agent: string;
  readonly approval: string;
  readonly comment: string;
  readonly decision: string;
  readonly message: string;
  readonly question: string;
}

async function seedQuestionThread(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "Mirror window" });
  return replyRowId(
    await seedAskThread(issue.key, "Which window does the mirror replay?", "Noted.")
  );
}

async function seedApprovalThread(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "Window spec" });
  const { ask } = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The window draft." }, asSession())
  );
  await reviewArtifact(issue.primary_artifact_id, { state: "approved" }, { login: "alice" });
  await createComment(issue.key, { ask_id: ask.id, body: "Shipping the window." }, asSession());
  return replyRowId(ask.id);
}

async function seedDecisionThread(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "Mirror order" });
  await createIssueArtifact(issue.key, {
    content: decisionBlock("mirror-order", "Which mirror ships first?", ["East", "West"]).join(
      "\n"
    ),
    name: "order.md",
  });
  let askId: string | undefined;
  await expect
    .poll(async () => {
      askId = (await getInbox()).find((row) => row.block_id === "mirror-order")?.id;
      return askId !== undefined;
    }, PROBE)
    .toBe(true);
  if (askId === undefined) throw new Error("the decision block opened no ask");
  await answerAsk(askId, { expected_edited_at: null, selected: ["East"] }, { login: "alice" });
  await createComment(issue.key, { ask_id: askId, body: "East first, then." }, asSession());
  return replyRowId(askId);
}

async function seedEveryThreadType(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const question = await seedQuestionThread();
  const approval = await seedApprovalThread();
  const decision = await seedDecisionThread();
  const commentIssue = await createIssue({ project: "CORE", title: "Audit clock" });
  const comment = replyRowId(
    await seedCommentThread(commentIssue.key, "Please fix the flaky clock test.", "Done.")
  );
  await patchIssue(commentIssue.key, { status: "done" });
  const messageIssue = await createIssue({ project: "CORE", title: "Build status" });
  const message = replyRowId(
    await seedMessageThread(messageIssue.key, "Where is the nightly build?", "On the mirror.")
  );
  const agent = agentRowId(
    await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] })
  );
  await expect.poll(async () => (await unreadThreads()).length, PROBE).toBe(6);
  return { agent, approval, comment, decision, message, question };
}

async function unreadThreads(): Promise<string[]> {
  const page = await listMyReplies({ kind: ["reply", "agent"], state: "unread" });
  return (page.rows ?? [])
    .map((row) => (row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)))
    .sort();
}

async function expectEachType(
  page: Page,
  seeded: Seeded,
  where: string,
  bands: boolean
): Promise<void> {
  const labels: readonly (readonly [keyof Seeded, string])[] = [
    ["question", "Question"],
    ["decision", "Decision"],
    ["approval", "Approval"],
    ["comment", "Threads"],
    ["message", "Threads"],
    ["agent", "Threads"],
  ];
  for (const [name, label] of labels) {
    const icon = page.locator(`[data-inbox-row="${seeded[name]}"] [data-inbox-kind]`).first();
    await expect(icon, `${where}: the ${name} thread's row`).toHaveAttribute("aria-label", label);
    await expect(icon).toHaveAttribute("data-inbox-kind", name);
  }
  if (bands) {
    expect(await bandHeadings(page), `${where}: the Type bands`).toEqual([
      "Questions (1)",
      "Decisions (1)",
      "Approvals (1)",
      "Threads (3)",
    ]);
  }
  for (const [label, count] of [
    ["Question", 1],
    ["Decision", 1],
    ["Approval", 1],
    ["Threads", 3],
  ] as const) {
    expect(await typeFilterCount(page, label), `${where}: the Type filter's ${label}`).toBe(count);
  }
}

test("the Type filter groups comment, message and agent rows as Threads without merging ask types", async ({
  browser,
}) => {
  const seeded = await seedEveryThreadType();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/?group=type");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(6);
    await expectEachType(page, seeded, "the Inbox", true);

    for (const path of [
      "/replies",
      "/?type=reply",
      "/?type=comment",
      "/?type=message",
      "/?type=agent",
    ]) {
      await page.goto(path);
      const rows = page.locator("[data-inbox-row]");
      await expect(rows, path).toHaveCount(3);
      for (const id of [seeded.comment, seeded.message, seeded.agent]) {
        await expect(page.locator(`[data-inbox-row="${id}"]`), path).toBeVisible();
      }
    }

    const dismissed = await dismissInbox({
      dismiss_through: new Date().toISOString(),
      kind: ["reply", "agent"],
    });
    expect(dismissed.dismissed).toBe(6);
    await page.goto("/?show=dismissed&group=type");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(6);
    await expectEachType(page, seeded, "the Dismissed view", false);
  } finally {
    await alice.close();
  }
});

async function drawnBlank(mark: Locator): Promise<Buffer> {
  await mark.evaluate((element) => {
    const held = document.createElement("span");
    held.dataset.heldMark = "";
    held.hidden = true;
    held.append(...element.childNodes);
    element.replaceChildren(held);
  });
  try {
    return await mark.screenshot();
  } finally {
    await mark.evaluate((element) => {
      const held = element.querySelector(":scope > [data-held-mark]");
      if (held !== null) element.replaceChildren(...held.childNodes);
    });
  }
}

// SLOW(>=2s): six threads seeded through the server, and a second Chromium launched with no font.
test("each thread type's mark draws in a browser that has no font installed", async ({
  baseURL,
  browserName,
  channel,
  headless,
  launchOptions,
  playwright,
}, testInfo) => {
  const seeded = await seedEveryThreadType();
  const fonts = testInfo.outputPath("no-fonts");
  mkdirSync(join(fonts, "none"), { recursive: true });
  writeFileSync(
    join(fonts, "fonts.conf"),
    `<?xml version="1.0"?><fontconfig><dir>${join(fonts, "none")}</dir><cachedir>${join(fonts, "cache")}</cachedir></fontconfig>`
  );
  const {
    FONTCONFIG_PATH: _path,
    FONTCONFIG_SYSROOT: _sysroot,
    ...env
  } = launchOptions.env ?? process.env;
  const fontless = await playwright[browserName].launch({
    ...launchOptions,
    channel,
    env: { ...env, FONTCONFIG_FILE: join(fonts, "fonts.conf") },
    headless,
  });
  try {
    const alice = await asUser(fontless, "alice", { baseURL });
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/?group=type");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(6);
    await page.evaluate(async () => {
      const systemFontsOnly = new CSSStyleSheet();
      systemFontsOnly.replaceSync("*, ::before, ::after { font-family: sans-serif !important }");
      document.adoptedStyleSheets.push(systemFontsOnly);
      await document.fonts.ready;
    });
    await page.evaluate(() => {
      const probe = document.createElement("span");
      probe.dataset.fontProbe = "";
      probe.style.cssText =
        "position:fixed;left:0;top:0;padding:4px;font-size:24px;background:#fff";
      probe.textContent = "Mm?";
      document.body.append(probe);
    });
    const probe = page.locator("[data-font-probe]");
    writeFileSync(testInfo.outputPath("page.png"), await page.screenshot());
    const facts = await probe.evaluate((element) => ({
      family: getComputedStyle(element).fontFamily,
      box: element.getBoundingClientRect().toJSON(),
      over: document.elementsFromPoint(8, 8).map((e) => `${e.tagName}.${e.className}`),
      faces: [...document.fonts].map((f) => `${f.family} ${f.weight} ${f.status}`),
    }));
    const drawn = await probe.screenshot();
    const empty = await drawnBlank(probe);
    writeFileSync(testInfo.outputPath("drawn.png"), drawn);
    writeFileSync(testInfo.outputPath("empty.png"), empty);
    writeFileSync(testInfo.outputPath("facts.json"), JSON.stringify(facts, null, 1));
    console.log("FONT-FACTS", JSON.stringify(facts));
    expect(
      drawn.equals(empty),
      "this browser draws text, so it has a font"
    ).toBe(true);
    await probe.evaluate((element) => element.remove());
    const blank: string[] = [];
    for (const name of [
      "question",
      "decision",
      "approval",
      "comment",
      "message",
      "agent",
    ] as const) {
      const mark = page.locator(`[data-inbox-row="${seeded[name]}"] [data-inbox-kind]`).first();
      await expect(mark).toBeVisible();
      if ((await mark.screenshot()).equals(await drawnBlank(mark))) blank.push(name);
    }
    expect(blank, "the thread types whose mark draws nothing without a system font").toEqual([]);
  } finally {
    await fontless.close();
  }
});

async function pressMarkAll(page: Page): Promise<void> {
  await controlRow(page).getByRole("button", { exact: true, name: "More" }).click();
  await page
    .getByRole("menu", { name: "More" })
    .getByRole("menuitem", { exact: true, name: "Mark all read" })
    .click();
}

test("bulk actions under Threads leave the answered question's thread in the Inbox", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const question = await seedQuestionThread();
  const commentIssue = await createIssue({ project: "CORE", title: "Audit clock" });
  const comment = replyRowId(
    await seedCommentThread(commentIssue.key, "Please fix the flaky clock test.", "Done.")
  );
  const messageIssue = await createIssue({ project: "CORE", title: "Build status" });
  const message = replyRowId(
    await seedMessageThread(messageIssue.key, "Where is the nightly build?", "On the mirror.")
  );
  const agent = agentRowId(
    await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] })
  );
  await expect.poll(unreadThreads, PROBE).toEqual([agent, comment, message, question].sort());
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });

    await page.goto("/?type=reply");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    await pressMarkAll(page);
    await expect.poll(unreadThreads, PROBE).toEqual([question]);

    const rows = page.locator("[data-inbox-row]");
    await rows.first().getByRole("checkbox").check();
    const selection = page.getByRole("toolbar", { name: "Selected rows" });
    await selection.getByRole("button", { name: "Select all" }).click();
    await selection.getByRole("button", { name: "Dismiss selected threads" }).click();
    await expect(rows).toHaveCount(0);
    await expect
      .poll(async () => {
        const done = await listMyReplies({ kind: ["reply", "agent"], state: "dismissed" });
        return (done.rows ?? [])
          .map((row) =>
            row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
          )
          .sort();
      }, PROBE)
      .toEqual([agent, comment, message].sort());
    expect(await unreadThreads()).toEqual([question]);

    await page.goto("/?type=question");
    await expect(page.locator(`[data-inbox-row="${question}"]`)).toBeVisible();
  } finally {
    await alice.close();
  }
});
