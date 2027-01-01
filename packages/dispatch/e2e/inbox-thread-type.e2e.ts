/** @stack real a thread row's type is the server's ask_type, and Mark all read by type is a server write */
import { setLiveSessions } from "./agents";
import { withAnswerCard } from "./answer-card-option";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getInbox,
  listMyReplies,
  patchIssue,
  requestApproval,
  reviewArtifact,
  uploadIssueFile,
  withOpenedAsk,
} from "./api";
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
import { modKey } from "./keyboard-palette";
import { commentField, openRefPicker } from "./ref-picker";
import { searchable, searchSession } from "./search";
import { expect, test } from "./test";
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

const DESKTOP = {
  colorScheme: "light",
  deviceScaleFactor: 2,
  viewport: { height: 900, width: 1440 },
} as const;

// SLOW(>=2s): six threads seeded through the server, then the Inbox and the answer panel pictured
test("pictures of the kind signs in the Inbox and the answer panel", async ({
  browser,
}, testInfo) => {
  const seeded = await seedEveryThreadType();
  const quasar = await createIssue({ project: "CORE", title: "Quasar log" });
  await searchable("quasar", "issue", quasar.key);
  const pulsar = await createIssue({ project: "CORE", title: "Pulsar catalogue" });
  await createIssueArtifact(pulsar.key, {
    content: "# Pulsar\n\nThe pulsar list.\n",
    name: "pulsar.md",
  });
  await uploadIssueFile(pulsar.key, {
    bytes: new Uint8Array(
      Buffer.from(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
        "base64"
      )
    ),
    contentType: "image/png",
    name: "diagram.png",
  });
  await uploadIssueFile(pulsar.key, {
    bytes: new Uint8Array(Buffer.from("PK")),
    contentType: "application/octet-stream",
    name: "counts.bin",
  });
  const note = await createComment(pulsar.key, { body: "Move the pulsar diagram." });
  const asked = await createAsk(pulsar.key, { question: "Who counts the pulsar?" }, searchSession);
  const said = await createMessage(pulsar.key, { body: "The pulsar is counted." }, searchSession);
  await searchable("pulsar", "comment", note.id);
  await searchable("pulsar", "ask", asked.id);
  await searchable("pulsar", "message", said.id);
  const alice = await asUser(browser, "alice", DESKTOP);
  await withAnswerCard(alice, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/?group=type");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(7);
    await page.locator(`[data-inbox-row="${seeded.question}"]`).first().click();
    await expect(page.locator("[data-ask-glyph]").first()).toBeVisible();
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    await testInfo.attach("inbox.png", {
      body: await page.screenshot({ animations: "disabled" }),
      contentType: "image/png",
    });
    await page.route("**/api/v1/going/capability", (route) =>
      route.fulfill({
        json: {
          answer: { configured: true, kind: "anthropic", model: "fixture" },
          decision: { configured: false },
        },
      })
    );
    await page.route("**/api/v2/going-requests", (route) =>
      route.fulfill({
        status: 201,
        json: {
          id: "919ab0e4-3578-4b86-aa7d-3b7ac98459d0",
          created_at: new Date().toISOString(),
        },
      })
    );
    await page.route("**/api/v2/going-requests/*/stream", (route) =>
      route.fulfill({
        body: `id: 1\nevent: text\ndata: ${JSON.stringify({ text: "The quasar log is ready. The mirror holds the last night's copy." })}\n\nid: 2\nevent: end\ndata: {"items":0}\n\n`,
        contentType: "text/event-stream",
      })
    );
    await page.goto("/projects/CORE/issues");
    await expect(page.getByRole("link", { name: /Quasar log/u })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press(`${await modKey(page)}+k`);
    const bar = page.getByRole("dialog", { name: "Search" });
    await bar.getByRole("combobox", { name: "Search" }).fill("quasar");
    const card = bar.getByTestId("going-answer");
    await expect(card).toHaveAttribute("data-state", "ended", { timeout: 15_000 });
    await expect(card.getByTestId("going-answer-mark")).toBeVisible();
    await testInfo.attach("answer.png", {
      body: await page.screenshot({ animations: "disabled" }),
      contentType: "image/png",
    });
    await bar.getByRole("combobox", { name: "Search" }).fill("pulsar");
    await expect(bar.getByRole("option", { name: /Who counts the pulsar/u })).toBeVisible();
    await testInfo.attach("search.png", {
      body: await page.screenshot({ animations: "disabled" }),
      contentType: "image/png",
    });
    await page.goto(`/issues/${pulsar.key}/conversation`);
    const list = await openRefPicker(commentField(page), "[[pulsar");
    await expect(list.getByRole("option")).not.toHaveCount(0);
    await expect(list.locator('[data-ref-kind="ask"]')).toBeVisible();
    await testInfo.attach("picker.png", {
      body: await page.screenshot({ animations: "disabled" }),
      contentType: "image/png",
    });
    await page.goto(`/issues/${pulsar.key}/artifacts`);
    await expect(page.getByTestId("artifact-counts-bin")).toBeVisible();
    await testInfo.attach("artifacts.png", {
      body: await page.screenshot({ animations: "disabled" }),
      contentType: "image/png",
    });
  } finally {
    await alice.close();
  }
});
