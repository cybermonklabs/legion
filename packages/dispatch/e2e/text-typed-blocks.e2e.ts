/** @stack real the live document editor, including typing a new option */
import type { IssueDetails } from "../web/src/api/types";

import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactText,
  getIssue,
  patchIssue,
} from "./api";
import { expectTextOnlyDecisions, seedDecisionBody } from "./decision-bodies";
import { documentEditor, indexedBlockAsk, openWithCaret } from "./editor";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-text-blocks-agent", kind: "session" as const },
  as: "agent" as const,
};

async function openCommentThread(page: Page, commentId: string): Promise<Locator> {
  const turn = page
    .getByRole("list", { name: "Conversation turns" })
    .locator(`:scope > li[data-turn="comment:${commentId}"]`);
  await turn.getByRole("button", { name: "Expand thread" }).click();
  await expect(turn.getByRole("button", { name: "Collapse thread" })).toBeVisible();
  return turn;
}

test("a comment's callout shows the document's header with its kind and title", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Callout in a comment" });
  const comment = await createComment(
    issue.key,
    { body: ':::callout{kind="warning" title="Read this"}\nBody text.\n:::\n' },
    agent
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openCommentThread(page, comment.id);
    const callout = thread.locator('section[data-proof-block-type="callout"]');
    await expect(
      callout.locator("[data-proof-block-content]").getByText("Body text.", { exact: true })
    ).toBeVisible();

    const header = callout.locator("[data-proof-block-summary]");
    await expect(header).toBeVisible();
    await expect(callout.locator("[data-proof-block-name]")).toHaveText("callout");

    const badge = callout.locator("[data-proof-block-badge]");
    await expect(badge).toBeVisible();
    await expect(badge).toHaveText("warning");
    expect(await badge.evaluate((element) => getComputedStyle(element).backgroundColor)).not.toBe(
      "rgba(0, 0, 0, 0)"
    );

    const title = callout.locator("[data-proof-block-title]");
    await expect(title).toHaveText("Read this");
    await expect(title).toBeVisible();
    expect((await title.boundingBox())?.width).toBeGreaterThan(0);
    await expect(title).toHaveCSS("font-size", "14px");
    await expect(title).toHaveCSS("line-height", "20px");
    expect((await badge.boundingBox())?.height, "the badge's height").toBe(20);

    expect((await header.boundingBox())?.height).toBeLessThanOrEqual(40);

    await expect(thread.locator("[data-dispatch-ask-text-only]")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

async function replyUnderDocumentDecision(
  browser: Browser,
  title: string,
  body: string
): Promise<{ alice: BrowserContext; decision: Locator; thread: Locator }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nContext.\n",
    title,
  });
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown:
            ':::ask{#storage urgency="high" multiple="false" state="open"}\nWhich engine?\n\n- Postgres: reuse\n- SQLite: one file\n:::\n',
          op: "insert",
        },
      ],
    },
    { as: "agent" }
  );
  let storage: NonNullable<IssueDetails["open_asks"]>[number] | undefined;
  await expect
    .poll(async () => {
      [storage] = (await getIssue(issue.key)).open_asks ?? [];
      return storage;
    })
    .toBeDefined();
  if (storage === undefined) {
    throw new Error("the storage decision was not indexed");
  }
  await seedDecisionBody({ askId: storage.id, author: agent.actor, body, issueKey: issue.key });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const decision = documentEditor(page).locator('[data-dispatch-ask-block="storage"]');
    return { alice, decision, thread: decision.getByTestId(`thread-${storage.id}`) };
  } catch (error) {
    await alice.close();
    throw error;
  }
}

test("a reply under a document's decision keeps the lists of the typed blocks it holds", async ({
  browser,
}) => {
  const { alice, decision, thread } = await replyUnderDocumentDecision(
    browser,
    "Reply under a decision",
    ':::callout{kind="warning" title="Steps first"}\n- step one\n- step two\n:::\n\n' +
      ":::ask\nBroken inner?\n\n- Fine: ok\n- : blank\n:::\n"
  );

  try {
    await expect(thread.getByText("Broken inner?", { exact: true })).toBeVisible();

    await expect(thread.getByText("step one", { exact: true })).toBeVisible();
    await expect(thread.getByText("step two", { exact: true })).toBeVisible();
    await expect(thread.getByText("Fine: ok", { exact: true })).toBeVisible();

    await expectTextOnlyDecisions(thread, 1);
    await expect(decision.locator("[data-dispatch-ask-text-only]")).toHaveCount(1);
    const hosted = decision.locator("article[data-testid^=ask-]");
    await expect(hosted.getByRole("radio")).toHaveCount(3);
    await hosted.getByRole("radio", { name: "Postgres reuse" }).check();
    await expect(hosted.getByRole("button", { exact: true, name: "Answer" })).toBeEnabled();
  } finally {
    await alice.close();
  }
});

test("a decision in a reply under a document's decision sits flush in its card", async ({
  browser,
}) => {
  const { alice, thread } = await replyUnderDocumentDecision(
    browser,
    "Nested decision in a reply",
    ":::ask\nNested question?\n\n- A: a\n- B: b\n:::\n\n" +
      ":::ask\nBroken nested?\n\n- Fine: ok\n- : blank\n:::\n"
  );

  try {
    const nested = thread.locator('section[data-proof-block-type="ask"]');

    const wellFormedQuestion = nested
      .filter({ hasText: "Nested question?" })
      .locator(":scope > [data-proof-block-content] > :first-child");
    await expect(wellFormedQuestion).toHaveText("Nested question?");
    await expect(wellFormedQuestion).toBeVisible();
    await expect(wellFormedQuestion).toHaveCSS("margin-top", "0px");

    const brokenHole = nested
      .filter({ hasText: "Broken nested?" })
      .locator(":scope > [data-proof-block-content]");
    const brokenQuestion = brokenHole.locator(":scope > :first-child");
    await expect(brokenQuestion).toHaveText("Broken nested?");
    await expect(brokenQuestion).toBeVisible();
    await expect(brokenQuestion).toHaveCSS("margin-top", "0px");
    const brokenList = brokenHole.locator(":scope > :last-child");
    await expect(brokenList).toHaveJSProperty("tagName", "UL");
    await expect(brokenList).toBeVisible();
    await expect(brokenList).toHaveCSS("margin-bottom", "0px");
  } finally {
    await alice.close();
  }
});

test("a malformed decision's blank option shows no bullet in a body or a read-only document", async ({
  browser,
}) => {
  const source = ':::ask{#blank urgency="high"}\nWhich one?\n\n- A: first\n-\n:::\n';
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "## Specification\n\nContext.\n",
    title: "Blank option",
  });
  const created = await createIssueArtifact(
    issue.key,
    { content: source, name: "blank.md" },
    { as: "agent" }
  );
  const commentId = await seedDecisionBody({
    author: agent.actor,
    body: source,
    issueKey: issue.key,
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await openCommentThread(page, commentId);
    const bodyDecision = thread.locator('section[data-proof-block-type="ask"]');
    await expect(bodyDecision).toHaveAttribute("data-dispatch-ask-malformed", "true");
    await expect(
      bodyDecision.locator("[data-proof-block-content] li").filter({ hasText: "A: first" })
    ).toBeVisible();
    const bodyItems = bodyDecision.locator("[data-proof-block-content] > ul > li");
    await expect(bodyItems).toHaveCount(2);
    await expect(bodyItems.nth(1)).toHaveCSS("display", "none");

    await expectTextOnlyDecisions(thread, 1);

    await page.goto(`/issues/${issue.key}/artifacts/${created.artifact.slug}`);
    const docDecision = documentEditor(page).locator('[data-dispatch-ask-block="blank"]');
    await expect(docDecision).toHaveAttribute("data-dispatch-ask-malformed", "true");
    const docItems = docDecision.locator("[data-proof-block-content] > ul > li");
    await expect(docItems).toHaveCount(2);
    await expect(docItems.filter({ hasText: "A: first" })).toBeVisible();
    const docBlank = docItems.nth(1);
    await expect(docBlank).toHaveText("");
    await expect(docBlank).toHaveCSS("display", "list-item");
    await expect(docDecision.locator("[data-dispatch-ask-text-only]")).toHaveCount(0);

    await page.goto(`/issues/${issue.key}/artifacts/${created.artifact.slug}?v=1`);
    const versionView = page.getByTestId("version-view");
    await expect(versionView.locator('.dispatch-doc[data-read-only="true"]')).toBeVisible();
    const readOnlyDecision = versionView.locator('[data-dispatch-ask-block="blank"]');
    await expect(readOnlyDecision).toHaveAttribute("data-dispatch-ask-malformed", "true");
    const readOnlyItems = readOnlyDecision.locator("[data-proof-block-content] > ul > li");
    await expect(readOnlyItems).toHaveCount(2);
    await expect(readOnlyItems.filter({ hasText: "A: first" })).toBeVisible();
    await expect(readOnlyItems.nth(1)).toHaveText("");
    await expect(readOnlyItems.nth(1)).toHaveCSS("display", "none");
    const answer = readOnlyDecision.getByRole("button", { exact: true, name: "Answer" });
    await expect(readOnlyDecision.getByRole("radio")).toHaveCount(0);
    await expect(answer).toHaveCount(0);
    await expect(readOnlyDecision.locator("[data-dispatch-ask-text-only]")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a document's own decision block draws no line about opening an ask, live, saved or closed", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec:
      "## Specification\n\nContext.\n\n" +
      ':::ask{#storage urgency="high" multiple="false" state="open"}\n' +
      "Which engine?\n\n- Postgres: reuse\n- SQLite: one file\n:::\n",
    title: "Decision in a document",
  });
  await indexedBlockAsk(issue.key, "storage");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const live = documentEditor(page).locator('[data-dispatch-ask-block="storage"]');
    const hosted = live.locator("article[data-testid^=ask-]");
    await expect(hosted).toBeVisible();

    await expect(hosted.getByRole("radio")).toHaveCount(3);
    await hosted.getByRole("radio", { name: "Postgres reuse" }).check();
    await expect(hosted.getByRole("button", { exact: true, name: "Answer" })).toBeEnabled();
    await expect(live.locator("[data-dispatch-ask-text-only]")).toHaveCount(0);

    await page.goto(`/issues/${issue.key}/artifacts/spec?v=1`);
    const saved = page.getByTestId("version-view").locator('[data-dispatch-ask-block="storage"]');
    await expect(saved.locator('ul[aria-label="Options"] > li')).toHaveCount(2);
    await expect(saved.getByRole("radio")).toHaveCount(0);
    await expect(saved.getByRole("button", { exact: true, name: "Answer" })).toHaveCount(0);
    await expect(saved.locator("[data-dispatch-ask-text-only]")).toHaveCount(0);

    await patchIssue(issue.key, { status: "done" }, { login: "bob" });
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByText("This issue is closed.", { exact: true })).toBeVisible();
    const closed = documentEditor(page).locator('[data-dispatch-ask-block="storage"]');
    await expect(closed.locator('ul[aria-label="Options"] > li')).toHaveCount(2);
    await expect(closed.getByRole("radio")).toHaveCount(0);
    await expect(closed.getByRole("button", { exact: true, name: "Answer" })).toHaveCount(0);
    await expect(closed.locator("[data-dispatch-ask-text-only]")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("typing a new option into a decision with no options stores it as a typed option", async ({
  browser,
}) => {
  const { alice, issue, page } = await openWithCaret(
    browser,
    "Typed option",
    "Intro.\n\n:::ask{#a1}\nWhich one?\n:::\n\nAfter.\n",
    "Which one?",
    "end"
  );
  try {
    await page.keyboard.press("Enter");
    await page.keyboard.type("- ");
    await page.keyboard.type("Option A");

    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toMatch(/\nWhich one\?\n\n- Option A\n:::\n/);
  } finally {
    await alice.close();
  }
});
