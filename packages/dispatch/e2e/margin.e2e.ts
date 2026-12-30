/** @stack real two contexts, live document marks, suggestion accepts */
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import {
  acceptSuggestion,
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
  getArtifactText,
  getAsk,
  getIssue,
  listComments,
  listIssueAsks,
  putIssueState,
} from "./api";
import {
  actionBar,
  barAction,
  composer,
  connectedDot,
  conversationFilter,
  deleteEditorText,
  documentEditor,
  documentTransport,
  expectMark,
  marginCard,
  markSpan,
  needsYouCards,
  openMarginCard,
  selectEditorText,
  setSheet,
} from "./editor";
import { nextFrames } from "./frames";
import { seedReviewList } from "./issue-layout-seed";
import { modKey } from "./keyboard-palette";
import { commentWithBody } from "./margin-helpers";
import { setCommentAuthorService } from "./seed";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequest, expectNothingLater, watchLoad } from "./traffic";
import { asUser } from "./users";

const session = {
  actor: { kind: "session" as const, id: "e2e-margin", origin: { tmux: "dispatch:1.4" } },
  as: "agent" as const,
};
const initialMarkdown = "The quick brown fox";

async function expandedConversationThread(page: Page, rootId: string): Promise<Locator> {
  const turn = page.locator(`[data-turn="comment:${rootId}"]`);
  await turn.getByRole("button", { name: "Expand thread" }).click();
  return turn;
}

test("the Spec margin reads its thread and replies without downloading unanchored comments", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Margin reads",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Visible margin thread",
  });
  await createComment(issue.key, { body: "Visible margin reply", reply_to: root.id });
  for (let index = 0; index < 12; index += 1) {
    await createComment(issue.key, {
      body: `Unanchored comment ${index}\n\n${"This comment belongs in Conversation. ".repeat(256)}`,
    });
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const path = `/api/v1/issues/${issue.key}/comments`;
    const reads: URL[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && url.pathname === path) reads.push(url);
    });
    const [answer] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().method() === "GET" && new URL(response.url()).pathname === path
      ),
      page.goto(`/issues/${issue.key}/spec`),
    ]);
    expect(answer.ok()).toBe(true);
    const card = marginCard(page, root.id);
    await expect(card.getByText("Visible margin thread", { exact: true })).toBeVisible();
    await expect(card.getByRole("button", { expanded: false })).toHaveCount(1);
    await openMarginCard(page, root.id);
    await expect(card.getByText("Visible margin reply", { exact: true })).toBeVisible();
    const bytes = (await answer.body()).length;
    console.log(`Spec margin: ${reads.length} comment reads, ${bytes} decoded body bytes`);
    expect(reads.map((url) => url.searchParams.get("artifact"))).toEqual([
      issue.primary_artifact_id,
    ]);
    expect(bytes).toBeLessThan(50_000);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two browser contexts, three document loads and three composer round trips.
test("the selection bar comments, suggests, and asks on marks that both users see", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Review the spec",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    await expect(documentEditor(alicePage)).toContainText(initialMarkdown);
    await expect(documentEditor(bobPage)).toContainText(initialMarkdown);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await selectEditorText(alicePage, "brown");
    await expect(actionBar(alicePage).getByRole("button")).toHaveText([
      "Comment",
      "Suggest",
      "Ask",
      "Define",
    ]);
    await barAction(alicePage, "Comment");
    const cancelledComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await expect(cancelledComposer).toContainText("brown");
    await alicePage.keyboard.press("Escape");
    await expect(documentEditor(alicePage).locator("span[data-proof][data-id]")).toHaveCount(0);
    await expect(documentEditor(bobPage).locator("span[data-proof][data-id]")).toHaveCount(0);

    await selectEditorText(alicePage, "brown");
    await barAction(alicePage, "Comment");
    const commentComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await commentComposer.getByLabel("Comment").fill("why?");
    await commentComposer.getByRole("button", { exact: true, name: "Send" }).click();
    const comment = await commentWithBody(issue.key, artifactId, "why?");
    if (comment.anchor === null) {
      throw new Error("The selection-bar comment has no anchor.");
    }
    expect(typeof comment.anchor.mark_id).toBe("string");
    expect(comment.anchor.quote).toBe("brown");
    await Promise.all([
      expectMark(alicePage, comment.anchor.mark_id, "brown"),
      expectMark(bobPage, comment.anchor.mark_id, "brown"),
    ]);
    await Promise.all([
      navigateInApp(alicePage, `/issues/${issue.key}/conversation`),
      navigateInApp(bobPage, `/issues/${issue.key}/conversation`),
    ]);
    await Promise.all([
      expect(alicePage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText("brown"),
      expect(bobPage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText("brown"),
      expect(alicePage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText("why?"),
      expect(bobPage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText("why?"),
    ]);
    await alicePage.goto(`/issues/${issue.key}/comments/${comment.id}`);
    await expect(alicePage).toHaveURL(`/issues/${issue.key}/spec?comment=${comment.id}`);
    await alicePage.goto(`/issues/${issue.key}/spec`);
    await navigateInApp(bobPage, `/issues/${issue.key}/spec`);
    await expect(documentEditor(alicePage)).toContainText(initialMarkdown);

    await selectEditorText(alicePage, "quick");
    await barAction(alicePage, "Suggest");
    const suggestionComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await suggestionComposer.getByLabel("Replacement").fill("red");
    await suggestionComposer.getByRole("button", { exact: true, name: "Send" }).click();
    const suggestion = await commentWithBody(issue.key, artifactId, "Suggested replacement.");
    if (suggestion.anchor === null) {
      throw new Error("The selection-bar suggestion has no anchor.");
    }
    expect(suggestion.anchor.quote).toBe("quick");
    await Promise.all([
      expectMark(alicePage, suggestion.anchor.mark_id, "quick"),
      expectMark(bobPage, suggestion.anchor.mark_id, "quick"),
    ]);

    await selectEditorText(alicePage, "fox");
    await barAction(alicePage, "Ask");
    const askComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await askComposer.getByLabel("Question").fill("Why fox?");
    await askComposer.locator('button[type="submit"]').click();
    const askCard = needsYouCards(alicePage).filter({ hasText: "Why fox?" });
    await expect(askCard).toBeVisible();
    const askId = await askCard.getAttribute("data-margin-item");
    if (askId === null) {
      throw new Error("The selection-bar ask has no margin id.");
    }
    const ask = await getAsk(askId);
    if (ask.ask.anchor === null) {
      throw new Error("The selection-bar ask has no anchor.");
    }
    expect(ask.ask.anchor.quote).toBe("fox");
    await Promise.all([
      expectMark(alicePage, ask.ask.anchor.mark_id, "fox"),
      expectMark(bobPage, ask.ask.anchor.mark_id, "fox"),
    ]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("a bar Comment focuses its composer from the margin's rail and from its Pinned tab", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: initialMarkdown, title: "Focus" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText(initialMarkdown);
    await expect(connectedDot(page)).toHaveText("connected");
    const form = page.getByRole("form", { name: "Comment composer" });

    await page.getByRole("button", { name: "Hide margin" }).click();
    await expect(page.getByTestId("margin-rail")).toBeVisible();
    await selectEditorText(page, "brown");
    await barAction(page, "Comment");
    await expect(page.getByTestId("margin-rail")).toHaveCount(0);
    await expect(form.getByLabel("Comment")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(form).toHaveCount(0);

    await page.getByRole("tab", { name: "Pinned" }).click();
    await selectEditorText(page, "fox");
    await barAction(page, "Comment");
    await expect(page.getByRole("tab", { name: "Comments" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(form.getByLabel("Comment")).toBeFocused();
  } finally {
    await alice.close();
  }
});

test("an agent's quote-anchored comment and ask render as highlights in open editors", async ({
  browser,
}) => {
  await createProject({ key: "AGENT", name: "Agent marks" });
  const issue = await createIssue({
    project: "AGENT",
    spec: initialMarkdown,
    title: "Agent marks",
  });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    const comment = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "brown" }, body: "agent comment" },
      session
    );
    const ask = await createAsk(
      issue.key,
      { anchor: { artifact: "spec", quote: "fox" }, question: "agent ask" },
      session
    );
    if (comment.anchor === null || ask.anchor === null) {
      throw new Error("The agent-created review items have no anchors.");
    }
    await Promise.all([
      expectMark(alicePage, comment.anchor.mark_id, "brown"),
      expectMark(bobPage, comment.anchor.mark_id, "brown"),
      expectMark(alicePage, ask.anchor.mark_id, "fox"),
      expectMark(bobPage, ask.anchor.mark_id, "fox"),
    ]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("highlights follow edits in the other browser and preserve their anchor state", async ({
  browser,
}) => {
  await createProject({ key: "FOLLOW", name: "Following highlights" });
  const issue = await createIssue({
    project: "FOLLOW",
    spec: initialMarkdown,
    title: "Follow edits",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    const aliceEditor = documentEditor(alicePage);
    const bobEditor = documentEditor(bobPage);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");
    const brown = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "brown" }, body: "brown note" },
      session
    );
    const fox = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "fox" }, body: "fox note" },
      session
    );
    if (brown.anchor === null || fox.anchor === null) {
      throw new Error("The following-highlight comments have no anchors.");
    }
    await Promise.all([
      expectMark(alicePage, brown.anchor.mark_id, "brown"),
      expectMark(bobPage, brown.anchor.mark_id, "brown"),
      expectMark(alicePage, fox.anchor.mark_id, "fox"),
      expectMark(bobPage, fox.anchor.mark_id, "fox"),
    ]);

    await aliceEditor.click();
    await alicePage.keyboard.press("Control+Home");
    await alicePage.keyboard.type("Note: ");
    await expect(bobEditor).toContainText("Note:");
    await expectMark(bobPage, brown.anchor.mark_id, "brown");
    await expect
      .poll(() =>
        listComments(issue.key, artifactId).then((items) =>
          items.find((item) => item.id === brown.id)
        )
      )
      .toMatchObject({ anchor: { orphaned: false, quote: "brown" } });

    await deleteEditorText(alicePage, "fox");
    await expect(bobEditor).not.toContainText("fox");
    await expect
      .poll(() =>
        listComments(issue.key, artifactId).then((items) =>
          items.find((item) => item.id === fox.id)
        )
      )
      .toMatchObject({ anchor: { orphaned: true, version: 1 } });
    await navigateInApp(bobPage, `/issues/${issue.key}/conversation`);
    const orphanedTurn = bobPage.locator(`li[data-turn="comment:${fox.id}"]`);
    await orphanedTurn.getByRole("button", { name: "Expand thread" }).click();
    await expect(orphanedTurn).toContainText("Text changed.");
    await orphanedTurn.getByRole("link", { name: "View original text" }).click();
    const versionView = bobPage.getByRole("region", { name: "Document version 1" });
    await expect(versionView.locator(`[data-id="${fox.id}"]`)).toHaveText("fox");
  } finally {
    await bob.close();
    await alice.close();
  }
});

// SLOW(>=2s): two browser contexts, two suggestion sends and the accept and reject round trips.
test("accepting a suggestion changes the text in both browsers and names a version; rejecting leaves the text", async ({
  browser,
}) => {
  await createProject({ key: "SUG", name: "Suggestions" });
  const issue = await createIssue({
    project: "SUG",
    spec: initialMarkdown,
    title: "Suggestion actions",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/spec`),
      bobPage.goto(`/issues/${issue.key}/spec`),
    ]);
    const aliceEditor = documentEditor(alicePage);
    const bobEditor = documentEditor(bobPage);
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await selectEditorText(bobPage, "brown");
    await barAction(bobPage, "Suggest");
    const acceptComposer = bobPage.getByRole("form", { name: "Comment composer" });
    await acceptComposer.getByLabel("Replacement").fill("red");
    await acceptComposer.getByRole("button", { exact: true, name: "Send" }).click();
    const accepted = await commentWithBody(issue.key, artifactId, "Suggested replacement.");
    if (accepted.anchor === null) {
      throw new Error("The accepted suggestion has no anchor.");
    }

    await navigateInApp(alicePage, `/issues/${issue.key}/conversation`);
    await alicePage
      .locator(`[data-turn="comment:${accepted.id}"]`)
      .getByTestId(`margin-comment-${accepted.id}`)
      .getByRole("button", { name: "Accept suggestion" })
      .click();
    await expect(
      alicePage
        .locator(`[data-turn="comment:${accepted.id}"]`)
        .getByTestId(`margin-comment-${accepted.id}`)
        .getByRole("button", { name: "Accept suggestion" })
    ).toHaveCount(0);
    await conversationFilter(alicePage, "Open").click();
    await expect(alicePage.locator(`[data-turn="comment:${accepted.id}"]`)).toHaveCount(0);
    await conversationFilter(alicePage, "Closed").click();
    await expect(
      alicePage
        .locator(`[data-turn="comment:${accepted.id}"]`)
        .getByTestId(`margin-comment-${accepted.id}`)
        .getByRole("button", { name: "Reopen" })
    ).toHaveCount(0);
    await navigateInApp(alicePage, `/issues/${issue.key}/spec`);
    await Promise.all([
      expect(aliceEditor).toContainText("The quick red fox"),
      expect(bobEditor).toContainText("The quick red fox"),
    ]);
    await Promise.all([
      expect(markSpan(alicePage, accepted.anchor.mark_id)).toHaveCount(0),
      expect(markSpan(bobPage, accepted.anchor.mark_id)).toHaveCount(0),
    ]);
    await expect
      .poll(() =>
        getArtifact(artifactId).then(({ versions }) =>
          (versions ?? []).some((version) => version.named)
        )
      )
      .toBe(true);

    await selectEditorText(bobPage, "quick");
    await barAction(bobPage, "Suggest");
    const rejectComposer = bobPage.getByRole("form", { name: "Comment composer" });
    await rejectComposer.getByLabel("Replacement").fill("slow");
    const submitSuggestion = rejectComposer.getByRole("button", { exact: true, name: "Send" });
    await submitSuggestion.click();
    await expect
      .poll(() =>
        listComments(issue.key, artifactId).then((items) =>
          items.find((item) => item.suggestion?.replace_with === "slow")
        )
      )
      .toBeDefined();
    const rejected = (await listComments(issue.key, artifactId)).find(
      (item) => item.suggestion?.replace_with === "slow"
    );
    if (rejected === undefined || rejected.anchor === null) {
      throw new Error("The rejected suggestion was not created with an anchor.");
    }

    await alicePage.goto(`/issues/${issue.key}/conversation`);
    const rejectButton = alicePage
      .locator(`[data-turn="comment:${rejected.id}"]`)
      .getByTestId(`margin-comment-${rejected.id}`)
      .getByRole("button", { name: "Reject suggestion" });
    const [response] = await Promise.all([
      alicePage.waitForResponse(
        (response) =>
          response.url().endsWith(`/comments/${rejected.id}/reject`) &&
          response.request().method() === "POST"
      ),
      rejectButton.click(),
    ]);
    expect(response.ok()).toBe(true);
    await navigateInApp(alicePage, `/issues/${issue.key}/spec`);
    await Promise.all([
      expect(aliceEditor).toContainText("The quick red fox"),
      expect(bobEditor).toContainText("The quick red fox"),
      expect(markSpan(alicePage, rejected.anchor.mark_id)).toHaveCount(0),
      expect(markSpan(bobPage, rejected.anchor.mark_id)).toHaveCount(0),
    ]);
    await expect
      .poll(() =>
        listComments(issue.key, artifactId).then((items) =>
          items.find((item) => item.id === rejected.id)
        )
      )
      .toMatchObject({ resolved: true, suggestion: { accepted: false } });
  } finally {
    await bob.close();
    await alice.close();
  }
});

// SLOW(>=2s): both viewers are the claim, so the row pays two browser contexts and a Conversation
test("anchored and unanchored comments reach Conversation for both viewers", async ({
  browser,
}) => {
  await createProject({ key: "COMMENT", name: "Issue comments" });
  const issue = await createIssue({
    project: "COMMENT",
    spec: initialMarkdown,
    title: "No selection needed",
  });
  const anchored = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, body: "anchored first" },
    session
  );
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/conversation`),
      bobPage.goto(`/issues/${issue.key}/conversation`),
    ]);
    await Promise.all([
      expect(alicePage.locator(`[data-turn="comment:${anchored.id}"]`)).toContainText(
        "anchored first"
      ),
      expect(bobPage.locator(`[data-turn="comment:${anchored.id}"]`)).toContainText(
        "anchored first"
      ),
      expect(
        alicePage.getByTestId("margin-sheet").locator(`[data-margin-item="${anchored.id}"]`)
      ).toContainText("anchored first"),
      expect(
        bobPage.getByTestId("margin-sheet").locator(`[data-margin-item="${anchored.id}"]`)
      ).toContainText("anchored first"),
    ]);

    const comment = await createComment(issue.key, { body: "General remark" }, session);
    expect(comment.anchor).toBeNull();
    await Promise.all([
      expect(alicePage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText(
        "General remark"
      ),
      expect(bobPage.locator(`[data-turn="comment:${comment.id}"]`)).toContainText(
        "General remark"
      ),
    ]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("a document mark opens its thread in the margin and stays on the document", async ({
  browser,
}) => {
  await createProject({ key: "FOCUS", name: "Focus marks" });
  const issue = await createIssue({
    project: "FOCUS",
    spec: initialMarkdown,
    title: "Focus marks",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    const comment = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "brown" }, body: "focus this" },
      session
    );
    if (comment.anchor === null) {
      throw new Error("The focus comment has no anchor.");
    }
    const span = markSpan(page, comment.anchor.mark_id);
    await expectMark(page, comment.anchor.mark_id, "brown");
    await span.click();
    const card = marginCard(page, comment.id);
    await expect(card).toHaveAttribute("aria-current", "true");
    await expect(card).toContainText("focus this");
    await expect(card).toContainText("brown");
    await expect(card).toBeInViewport();
    await expect(
      page.getByTestId("margin-sheet").getByRole("tab", { name: "Comments" })
    ).toHaveAttribute("aria-selected", "true");
    await expect(page).toHaveURL(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");

    await page.goto(`/issues/${issue.key}/comments/${comment.id}`);
    await expect(page).toHaveURL(`/issues/${issue.key}/spec?comment=${comment.id}`);
    const deepLinked = page.getByTestId("margin-sheet").getByTestId(`margin-comment-${comment.id}`);
    await expect(deepLinked).toHaveAttribute("aria-current", "true");
    await expect(deepLinked).toContainText("focus this");
  } finally {
    await alice.close();
  }
});

test("a Conversation reply to an agent's anchored comment carries no anchor and stays in one thread", async ({
  browser,
}) => {
  await createProject({ key: "REPLY", name: "Anchored replies" });
  const issue = await createIssue({
    project: "REPLY",
    spec: initialMarkdown,
    title: "Reply threads",
  });
  const root = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, body: "agent root" },
    session
  );
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/conversation`),
      bobPage.goto(`/issues/${issue.key}/conversation`),
    ]);
    const aliceThread = await expandedConversationThread(alicePage, root.id);
    const composer = aliceThread.getByRole("form", { name: "Comment composer" });
    await composer.getByRole("textbox", { name: "Reply" }).fill("ok");
    await composer.getByRole("button", { name: "Send" }).click();
    const reply = await commentWithBody(issue.key, undefined, "ok");
    expect(reply.reply_to).toBe(root.id);
    expect(reply.anchor).toBeNull();
    const bobThread = await expandedConversationThread(bobPage, root.id);
    await Promise.all([
      expect(aliceThread).toContainText("ok"),
      expect(bobThread).toContainText("ok"),
    ]);
    await Promise.all([
      expect(aliceThread.getByText("ok").locator("..")).toHaveCSS("margin-left", "0px"),
      expect(bobThread.getByText("ok").locator("..")).toHaveCSS("margin-left", "0px"),
    ]);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("margin ask composer sends option choices that the inbox records as a selected answer", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "ASK", name: "Ask options" });
  const issue = await createIssue({
    project: "ASK",
    spec: initialMarkdown,
    title: "Choose a direction",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Spec" }).click();
    await selectEditorText(page, "brown");
    await barAction(page, "Ask");

    const composer = page.getByRole("form", { name: "Comment composer" });
    await composer.getByLabel("Question").fill("Which direction should we take?");
    await composer.getByRole("button", { name: "High" }).click();
    await composer.getByLabel("Allow multiple").check();
    await composer.getByLabel("Option 1 label").fill("Ship");
    await composer.getByLabel("Option 1 description").fill("Proceed this week");
    await composer.getByRole("button", { name: "Add option" }).click();
    await composer.getByLabel("Option 2 label").fill("Hold");
    await page.screenshot({
      path: testInfo.outputPath("ask-composer-options.png"),
      fullPage: true,
    });
    await composer.getByRole("button", { exact: true, name: "Ask" }).last().click();

    const createdCard = needsYouCards(page).filter({
      hasText: "Which direction should we take?",
    });
    await expect(createdCard).toHaveAttribute("data-margin-item", /./);
    const askId = await createdCard.getAttribute("data-margin-item");
    if (askId === null) {
      throw new Error("The created ask has no margin id.");
    }
    await expect
      .poll(() => getAsk(askId))
      .toMatchObject({
        ask: {
          multiple: true,
          options: [{ description: "Proceed this week", label: "Ship" }, { label: "Hold" }],
          urgency: "high",
        },
      });

    await navigateInApp(page, "/");
    const inboxCard = page.getByTestId(`ask-${askId}`);
    await inboxCard.getByRole("checkbox", { name: "Ship" }).check();
    await inboxCard.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => getAsk(askId))
      .toMatchObject({
        ask: { answer: { selected: ["Ship"], user: "alice" }, state: "answered" },
      });
  } finally {
    await alice.close();
  }
});

test("a viewer who opens the issue after an anchored ask is answered sees it in the margin", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "SEES", name: "Sees answered asks" });
  const issue = await createIssue({
    project: "SEES",
    spec: initialMarkdown,
    title: "Answered ask visibility",
  });
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "brown" },
      question: "Why brown?",
    },
    session
  );
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    await alicePage.goto(`/issues/${issue.key}`);
    await alicePage.getByRole("tab", { name: "Spec" }).click();
    const aliceCard = marginCard(alicePage, ask.id);
    await expect(aliceCard).toContainText("brown");
    await aliceCard.getByLabel("Your answer").fill("Because it is precise.");
    await aliceCard.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect.poll(() => getAsk(ask.id)).toMatchObject({ ask: { state: "answered" } });

    const bobPage = await bob.newPage();
    await bobPage.goto(`/issues/${issue.key}`);
    await bobPage.getByRole("tab", { name: "Spec" }).click();
    const bobCard = marginCard(bobPage, ask.id);
    await expect(bobCard).toBeVisible();
    await expect(bobCard).toContainText("brown");
    await expect(bobCard).toContainText("Why brown?");
    await expect(bobCard).toContainText("Answered by alice");
    await expect(bobCard).toContainText("Because it is precise.");
    const timestamps = bobCard.locator("time");
    await expect(timestamps).toHaveCount(2);
    for (const timestamp of await timestamps.all()) {
      await expect(timestamp).toHaveAttribute("datetime", /.+/);
    }
    await bobPage.screenshot({
      path: testInfo.outputPath("fresh-viewer-answered-anchored-ask.png"),
      fullPage: true,
    });
  } finally {
    await alice.close();
    await bob.close();
  }
});

test("on Dashboard the margin shows the document's answered ask without reading every ask", async ({
  browser,
}) => {
  await createProject({ key: "DASH", name: "Dashboard margin" });
  const issue = await createIssue({
    project: "DASH",
    spec: initialMarkdown,
    title: "Answered ask on Dashboard",
  });
  const ask = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, question: "Why brown?" },
    session
  );
  await answerAsk(
    ask.id,
    { expected_edited_at: null, selected: [], text: "Because it is precise." },
    { login: "alice" }
  );
  const bob = await asUser(browser, "bob");

  try {
    const page = await bob.newPage();
    const traffic = await watchLoad(page);
    const everyAsk = () =>
      traffic.requests.filter(({ method, path }) => {
        const url = new URL(path, "http://dispatch.test");
        return (
          method === "GET" &&
          url.pathname === `/api/v1/issues/${issue.key}/asks` &&
          url.searchParams.get("state") === "all" &&
          !url.searchParams.has("document")
        );
      });
    await page.goto(`/issues/${issue.key}`);
    const dashboard = page.getByRole("tab", { exact: true, name: "Dashboard" });
    await dashboard.click();
    await expect(dashboard).toHaveAttribute("aria-selected", "true");
    const margin = page.getByRole("complementary", { name: "Review margin" });
    const card = marginCard(page, ask.id);
    await expect(card).toContainText("Why brown?");
    await expect(card).toContainText("Answered by alice");
    await expect(card).toContainText("Because it is precise.");
    await expectNothingLater(page, traffic, async () => {
      await margin.getByRole("tab", { name: "Comments" }).click();
      await expect(card).toContainText("Answered by alice");
    });
    expect(everyAsk(), "Comments read every ask on Dashboard").toEqual([]);
  } finally {
    await bob.close();
  }
});

const firstMarginQuestion = "Which detail leads the report?";

const marginQuestions = [
  {
    quote: "quick",
    question: firstMarginQuestion,
    options: [{ label: "Start with the finding" }, { label: "Start with the method" }],
  },
  { quote: "brown", question: "Who confirms the result?" },
  { quote: "quick", question: "Which example belongs in the report?" },
  { quote: "brown", question: "What source supports the example?" },
  { quote: "brown", question: "When should we review the result?" },
];
const answeredElsewhere = "Who wrote the first report?";

async function seedMarginAskReads(overflowing = false) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Margin ask reads",
  });
  const shown = overflowing ? marginQuestions : marginQuestions.slice(0, 2);
  for (const { options, question, quote } of shown) {
    await createAsk(issue.key, { anchor: { artifact: "spec", quote }, options, question }, session);
  }
  const other = await createAsk(issue.key, { question: answeredElsewhere }, session);
  await answerAsk(other.id, { expected_edited_at: null, selected: [], text: "The review team." });
  return { issue, questions: [...shown.map(({ question }) => question), answeredElsewhere] };
}

async function openMarginAskReads(
  page: Page,
  issueKey: string,
  artifactId: string | undefined | null
) {
  if (artifactId === null || artifactId === undefined) {
    throw new Error("The issue has no Spec document.");
  }
  const path = `/api/v1/issues/${encodeURIComponent(issueKey)}/asks`;
  const traffic = await watchLoad(page);
  const askQuery = ({ method, path: address }: Pick<ApiRequest, "method" | "path">) => {
    const [pathname, query] = address.split("?", 2);
    return method === "GET" && pathname === path ? new URLSearchParams(query) : null;
  };
  const readsEveryAsk = (request: Pick<ApiRequest, "method" | "path">) => {
    const query = askQuery(request);
    return query !== null && !query.has("document") && (query.get("state") ?? "all") === "all";
  };
  const reads = () => traffic.requests.filter(readsEveryAsk).map(({ path }) => path);
  const attachAskReads = async (stage: string) => {
    const paths = traffic.requests.filter((request) => askQuery(request) !== null);
    await test.info().attach(stage, {
      body: JSON.stringify(paths.map(({ method, path }) => ({ method, path }))),
      contentType: "application/json",
    });
  };
  const expectNoWholeRead = async (
    message: string,
    drawn: () => Promise<unknown>,
    earlierWholeReads = 0
  ) => {
    try {
      await expectNothingLater(page, traffic, drawn);
    } finally {
      await attachAskReads(message);
    }
    expect(reads(), message).toHaveLength(earlierWholeReads);
  };
  const narrowStart = async () => {
    await expectNoWholeRead("whole-issue reads before opening anything", async () => {
      await expect(documentEditor(page)).toBeVisible();
      await expect(connectedDot(page)).toHaveText("connected");
    });
    expect(
      traffic.requests.find((request) => {
        const query = askQuery(request);
        return (
          query?.get("state") === "all" &&
          query.get("document") === artifactId &&
          query.get("include_issue_open") === "1"
        );
      }),
      "the browser read the Spec's asks"
    ).toBeDefined();
  };
  const expectWholeRead = async (questions: readonly string[], open: () => Promise<void>) => {
    try {
      const [response] = await Promise.all([
        page.waitForResponse(
          (response) => {
            const url = new URL(response.url());
            return (
              response.request().method() === "GET" &&
              url.pathname === path &&
              url.search === "?state=all"
            );
          },
          { timeout: 5_000 }
        ),
        expectNothingLater(page, traffic, open),
      ]);
      expect(response.status()).toBe(200);
      const asks: unknown = await response.json();
      expect(asks).toHaveLength(questions.length);
      expect(asks).toEqual(
        expect.arrayContaining(questions.map((question) => expect.objectContaining({ question })))
      );
      expect(reads(), "whole-issue reads after opening Pinned").toHaveLength(1);
    } finally {
      await attachAskReads("asks after opening Pinned");
    }
  };
  await page.goto(`/issues/${issueKey}/spec`);
  await narrowStart();
  return { expectNoWholeRead, expectWholeRead, narrowStart, traffic };
}

test.describe("margin ask reads", () => {
  // SLOW(>=2s): Seed real asks, connect a live document and settle the sheet's automatic focus.
  test("a phone composer takes focus without reading every ask @phone-only", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 1024 });
    const { issue } = await seedMarginAskReads();
    const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
    await expect(
      page.getByRole("button", { name: "Open review panel (2 open asks)" })
    ).toBeVisible();
    await selectEditorText(page, "fox");
    await barAction(page, "Comment");
    await capture.expectNoWholeRead("automatic phone focus read the issue's asks", async () => {
      const panel = page.getByRole("dialog", { name: "Review panel" });
      const form = panel.getByRole("form", { name: "Comment composer" });
      await expect(form.locator("blockquote")).toHaveText("fox");
      await expect(form.getByRole("textbox", { name: "Comment" })).toBeFocused();
    });
  });

  // SLOW(>=2s): Open a real document mark straight into its thread and reveal the list.
  test("returning from a phone thread shows the scoped list @phone-only", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 1024 });
    const { issue } = await seedMarginAskReads();
    const comment = await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "fox" }, body: "Review the last word." },
      session
    );
    if (comment.anchor === null) throw new Error("The thread has no document mark.");
    const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
    const thread = page.getByRole("dialog", { name: "Thread" });
    const panel = page.getByRole("dialog", { name: "Review panel" });
    const comments = panel.getByRole("tab", { name: "Comments" });

    await expectMark(page, comment.anchor.mark_id, "fox");
    await markSpan(page, comment.anchor.mark_id).click();
    await capture.expectNoWholeRead("opening one phone thread read the issue's asks", async () => {
      await expect(thread.getByText("Review the last word.", { exact: true })).toBeVisible();
      await expect(comments).toHaveCount(0);
    });
    await capture.expectNoWholeRead("Back from a phone thread read the issue's asks", async () => {
      await thread.getByRole("button", { name: "Back" }).click();
      await expect(thread).toHaveCount(0);
      await expect(comments).toBeVisible();
      await expect(panel.getByText(firstMarginQuestion, { exact: true })).toBeVisible();
    });
  });

  // SLOW(>=2s): Seed an overflowing margin and settle its scroll after opening a live composer.
  test("opening a desktop composer scrolls to it without reading every ask", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 600 });
    const { issue } = await seedMarginAskReads(true);
    const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
    const margin = page.getByRole("complementary", { name: "Review margin" });
    await expect(margin.getByText("Which detail leads the report?", { exact: true })).toBeVisible();
    await expect(
      margin.getByText("When should we review the result?", { exact: true })
    ).toBeVisible();
    await expect
      .poll(() => margin.evaluate((box) => box.scrollHeight - box.clientHeight))
      .toBeGreaterThan(0);
    expect(await margin.evaluate((box) => box.scrollTop)).toBe(0);

    await selectEditorText(page, "fox");
    await barAction(page, "Comment");
    await page.mouse.move(0, 0);
    await capture.expectNoWholeRead("the app's desktop scroll read the issue's asks", async () => {
      const form = composer(page);
      await expect(form.locator("blockquote")).toHaveText("fox");
      await expect(form.getByRole("textbox", { name: "Comment" })).toBeFocused();
      await expect.poll(() => margin.evaluate((box) => box.scrollTop)).toBeGreaterThan(0);
    });
  });

  // SLOW(>=2s): Seed real decisions and asks, connect a live document, then open and fill Change.
  test("a decision's Change opens and accepts text without reading every ask", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 1100 });
    const { key } = await seedReviewList();
    const issue = await getIssue(key);
    expect(await listIssueAsks(key)).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ question: "At which width does the identity block condense?" }),
        expect.objectContaining({ question: "Does the foot stay folded?" }),
      ])
    );
    const capture = await openMarginAskReads(page, key, issue.primary_artifact_id);
    const margin = page.getByRole("complementary", { name: "Review margin" });
    const card = margin.getByRole("article", { name: "Decision: Tie the first statement" });
    const change = card.getByRole("button", { exact: true, name: "Change" });
    await change.evaluate((button) => button.focus({ preventScroll: true }));
    await expect(change).toBeFocused();
    await page.keyboard.press("Enter");
    const form = card.getByRole("form", { name: "Change Tie the first statement" });
    const field = form.getByRole("textbox", { name: "Your change" });
    const words = "Tie this decision to the second statement.";
    await field.fill(words);
    await page.mouse.move(0, 0);
    await capture.expectNoWholeRead(
      "using the decision's Change read the issue's asks",
      async () => {
        await expect(change).toHaveAttribute("aria-expanded", "true");
        await expect(form.getByTestId("decision-quote")).toContainText("Shapes");
        await expect(field).toHaveValue(words);
        await expect(form.getByRole("button", { name: "Send change" })).toBeEnabled();
      }
    );
  });

  // SLOW(>=2s): Reload a live document to get the standalone draft from a cold query cache.
  test("discarding a standalone margin draft does not read every ask", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    const { issue } = await seedMarginAskReads();
    const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
    await selectEditorText(page, "fox");
    await barAction(page, "Comment");
    const field = composer(page).getByRole("textbox", { name: "Comment" });
    const words = "Unsaved notes for this report.";
    await field.fill(words);
    await expectNothingLater(page, capture.traffic, () => expect(field).toHaveValue(words));
    await page.mouse.move(0, 0);
    capture.traffic.reset();
    await page.reload();
    await capture.narrowStart();

    const margin = page.getByRole("complementary", { name: "Review margin" });
    const draft = margin.getByRole("status").filter({ hasText: words });
    const discard = margin.getByRole("button", { exact: true, name: "Discard my draft" });
    await expect(composer(page)).toHaveCount(0);
    await expect(draft).toContainText("fox");
    await expect(discard).toBeInViewport();
    await discard.click();
    await page.mouse.move(0, 0);
    await capture.expectNoWholeRead("discarding one draft read the issue's asks", async () => {
      await expect(draft).toHaveCount(0);
      await expect(discard).toHaveCount(0);
    });
  });

  for (const openWith of ["rail button", "keyboard shortcut", "command palette"] as const) {
    // SLOW(>=2s): Seed real asks, then settle the reopened margin and its document reads.
    test(`opening the desktop margin with the ${openWith} stays scoped`, async ({ page }) => {
      await page.setViewportSize({ width: 1440, height: 900 });
      const { issue } = await seedMarginAskReads();
      const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
      const open = page.getByRole("button", { exact: true, name: "Show margin" });
      await page.keyboard.press("Shift+M");
      await capture.expectNoWholeRead("collapsing the margin warmed the whole-issue cache", () =>
        expect(open).toBeVisible()
      );

      await capture.expectNoWholeRead(`the ${openWith} read the issue's asks`, async () => {
        if (openWith === "keyboard shortcut") {
          await page.keyboard.press("Shift+M");
        } else if (openWith === "command palette") {
          await page.keyboard.press(`${await modKey(page)}+k`);
          const palette = page.getByRole("dialog", { name: "Search" });
          await palette.getByRole("option", { name: "Toggle margin" }).click();
          await expect(palette).toHaveCount(0);
        } else {
          await open.click();
        }
        await expect(page.getByTestId("margin-rail")).toHaveCount(0);
        const margin = page.getByRole("complementary", { name: "Review margin" });
        await expect(margin.getByText(firstMarginQuestion, { exact: true })).toBeVisible();
        await expect(margin.getByText("Who confirms the result?", { exact: true })).toBeVisible();
      });
    });
  }

  // SLOW(>=2s): Put adjacent radio options across the fold, then let the browser move focus.
  test("changing a radio option with an arrow key stays scoped", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 600 });
    const { issue } = await seedMarginAskReads(true);
    const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
    const margin = page.getByRole("complementary", { name: "Review margin" });
    const first = margin.getByRole("radio", { name: "Start with the finding" });
    const next = margin.getByRole("radio", { name: "Start with the method" });
    await first.evaluate((radio) => {
      const list = radio.closest<HTMLElement>("[data-margin-sheet]");
      if (list === null) throw new Error("The radio is outside the margin.");
      list.scrollTop +=
        radio.getBoundingClientRect().bottom - list.getBoundingClientRect().bottom + 8;
      radio.focus({ preventScroll: true });
    });
    await capture.expectNoWholeRead(
      "positioning the radio warmed the whole-issue cache",
      async () => {
        await expect(first).toBeInViewport();
        await expect(first).toBeFocused();
        await expect(next).not.toBeInViewport();
      }
    );
    const before = await margin.evaluate((list) => list.scrollTop);

    await page.keyboard.press("ArrowDown");
    await capture.expectNoWholeRead("an arrow key on one ask read the issue's asks", async () => {
      await expect(next).toBeChecked();
      await expect(next).toBeFocused();
      await expect.poll(() => margin.evaluate((list) => list.scrollTop)).toBeGreaterThan(before);
    });
  });

  // SLOW(>=2s): Seed a scrollable list and settle both the browser movement and any request.
  test("scrolling the desktop list stays scoped", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 600 });
    const { issue } = await seedMarginAskReads(true);
    const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
    const margin = page.getByRole("complementary", { name: "Review margin" });
    await expect
      .poll(() => margin.evaluate((box) => box.scrollHeight - box.clientHeight))
      .toBeGreaterThan(0);
    const card = margin
      .getByRole("article")
      .filter({ hasText: "When should we review the result?" });
    await expect(card).toBeInViewport();
    await card.evaluate((element) => element.focus({ preventScroll: true }));
    await capture.expectNoWholeRead("focusing one ask warmed the whole-issue cache", () =>
      expect(card).toBeFocused()
    );
    expect(await margin.evaluate((box) => box.scrollTop)).toBe(0);

    await capture.expectNoWholeRead("paging the desktop list read the issue's asks", async () => {
      await page.keyboard.press("PageDown");
      await expect.poll(() => margin.evaluate((box) => box.scrollTop)).toBeGreaterThan(0);
    });
  });

  // SLOW(>=2s): PageDown scrolls the margin after a click on its nonfocusable heading.
  test("paging after clicking the margin heading stays scoped", async ({ page }) => {
    await page.setViewportSize({ width: 1440, height: 600 });
    const { issue } = await seedMarginAskReads(true);
    const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
    const margin = page.getByRole("complementary", { name: "Review margin" });
    await expect
      .poll(() => margin.evaluate((list) => list.scrollHeight - list.clientHeight))
      .toBeGreaterThan(0);
    await margin.getByRole("heading", { name: "Needs you" }).click();
    await capture.expectNoWholeRead("clicking the heading warmed the whole-issue cache", () =>
      expect(page.locator("body")).toBeFocused()
    );
    expect(await margin.evaluate((list) => list.scrollTop)).toBe(0);

    await capture.expectNoWholeRead("paging from the heading read the issue's asks", async () => {
      await page.keyboard.press("PageDown");
      await expect.poll(() => margin.evaluate((list) => list.scrollTop)).toBeGreaterThan(0);
    });
  });

  // SLOW(>=2s): Create and answer an ask in a second document before opening the live Spec.
  test("Pinned reads every ask and shows a pinned answered ask from another document", async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    const { issue, questions } = await seedMarginAskReads();
    const { artifact: notes } = await createIssueArtifact(issue.key, {
      content: initialMarkdown,
      name: "notes.md",
    });
    const foreign = await createAsk(
      issue.key,
      {
        anchor: { artifact: notes.slug, quote: "brown" },
        question: "Who signed off on the notes?",
      },
      session
    );
    await answerAsk(foreign.id, {
      expected_edited_at: null,
      selected: [],
      text: "Bob signed off.",
    });
    const { ask } = await getAsk(foreign.id);
    expect(ask.state).toBe("answered");
    expect(ask.anchor?.artifact_id).toBe(notes.id);
    expect(notes.id).not.toBe(issue.primary_artifact_id);
    await putIssueState(issue.key, {
      dismissed: [pinnedItemMarker(conversationItemId("ask", foreign.id))],
    });

    const capture = await openMarginAskReads(page, issue.key, issue.primary_artifact_id);
    const margin = page.getByRole("complementary", { name: "Review margin" });
    await capture.expectNoWholeRead("Comments fetched the pinned ask", async () => {
      await margin.getByRole("tab", { name: "Comments" }).click();
      await expect(margin.getByText(firstMarginQuestion, { exact: true })).toBeVisible();
      await expect(margin.getByText(foreign.question, { exact: true })).toHaveCount(0);
    });
    await capture.expectWholeRead([...questions, foreign.question], async () => {
      const pinned = margin.getByRole("tab", { name: "Pinned" });
      await pinned.click();
      await expect(pinned).toHaveAttribute("aria-selected", "true");
      const card = margin.getByRole("article").filter({ hasText: foreign.question });
      await expect(card).toBeVisible();
      await expect(card.getByRole("button", { name: "Unpin" })).toBeVisible();
    });
    await capture.expectNoWholeRead(
      "Comments refreshed the whole issue after leaving Pinned",
      async () => {
        await margin.getByRole("tab", { name: "Comments" }).click();
        const pending = await createAsk(
          issue.key,
          { question: "Who revises the summary?" },
          session
        );
        await expect(needsYouCards(page).getByTestId(`ask-${pending.id}`)).toBeVisible();
        await expect(margin.getByText(foreign.question, { exact: true })).toHaveCount(0);
      },
      1
    );
  });
});

test("long option labels and descriptions wrap inside the margin ask card @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: initialMarkdown,
    title: "Severity table shape",
  });
  const matrix =
    "one table per model: a row per published result, a column per selected scorer, cells the score with its confidence interval";
  const perResult =
    "one small table per published result (rows = selected scorers, columns = the models in that engagement)";
  const unbroken =
    "Supercalifragilisticexpialidocious_unbroken_identifier_that_is_very_long_indeed";
  const ask = await createAsk(
    issue.key,
    {
      options: [
        {
          description:
            "Wrong grain: a publish is per engagement and a scorer setting is per engagement, so a per-model table repeats the same selection on every row and hides which engagement chose it.",
          label: matrix,
        },
        {
          description:
            "Cheapest; every new engagement needs an engineer to add its scorers, and the page grows one table per published result.",
          label: perResult,
        },
        { label: unbroken },
      ],
      question:
        "Slice 2, decision 5 — the endpoint report's severity table shape. Recommendation: the matrix — the selection is small by construction.",
    },
    session
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await setSheet(page, testInfo.project.name, true);
    const card = needsYouCards(page).getByTestId(`ask-${ask.id}`);
    await expect(card).toContainText("severity table shape");
    await expect(card.getByLabel("Ask a question back")).toBeVisible();
    await page.screenshot({
      path: testInfo.outputPath(`margin-long-options-${testInfo.project.name}.png`),
    });

    const options = card.getByRole("group", { name: "Answer options" });
    await expect(options.getByRole("radio")).toHaveCount(4);
    await expect(card).toBeVisible();
    const cardBox = await card.boundingBox();
    if (cardBox === null) throw new Error("the ask card has no layout box");
    const rows = await options.locator("label").all();
    expect(rows).toHaveLength(4);
    for (const row of rows) {
      const [box, textBox] = await Promise.all([
        row.boundingBox(),
        row.locator("> span").boundingBox(),
      ]);
      if (box === null || textBox === null) throw new Error("an option row has no layout box");
      expect(box.x + box.width).toBeLessThanOrEqual(cardBox.x + cardBox.width);
      expect(textBox.x + textBox.width).toBeLessThanOrEqual(box.x + box.width);
      expect(box.height).toBeLessThanOrEqual(Math.max(44, textBox.height + 26));
    }
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
    ).toBe(true);

    await options.getByRole("radio", { name: /one small table per published result/ }).check();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => getAsk(ask.id))
      .toMatchObject({
        ask: { answer: { selected: [perResult], user: "alice" }, state: "answered" },
      });
  } finally {
    await alice.close();
  }
});

test("a comment a verified service token wrote names its service account in the margin", async ({
  browser,
}) => {
  await createProject({ key: "SVC", name: "Service" });
  const issue = await createIssue({
    project: "SVC",
    spec: "Rotate the projected token.",
    title: "Service-token attribution",
  });
  const comment = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "projected token" }, body: "Rotated it." },
    {
      actor: {
        id: "legion-worker-session",
        kind: "session",
        origin: { session_title: "Implementer" },
      },
      as: "agent",
    }
  );
  await setCommentAuthorService(comment.id, "system:serviceaccount:legion:legion-worker");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(marginCard(page, comment.id).getByRole("button", { expanded: false })).toHaveCount(
      1
    );
    const thread = await openMarginCard(page, comment.id);
    await expect(thread).toContainText("Implementer (as legion/legion-worker)");
  } finally {
    await alice.close();
  }
});

for (const [pressed, quotes, enterOpensOther] of [
  ["the only comment's card", ["projected token"], false],
  [
    "the newest comment's card, which the document's order moves,",
    ["projected token", "new key"],
    false,
  ],
  [
    "the newest comment's card, while Enter opens the other card,",
    ["projected token", "new key"],
    true,
  ],
] as const) {
  // SLOW(>=2s): the document is held back until the card is pressed, then drawn in full
  test(`a press on ${pressed} opens it when the document arrives before the press ends${enterOpensOther ? " @webkit" : ""}`, async ({
    browser,
  }) => {
    await createProject({ key: "PRS", name: "Press" });
    const issue = await createIssue({
      project: "PRS",
      spec: "Rotate the projected token.\n\nPublish the new key.",
      title: "Press a card while the document loads",
    });
    const alice = await asUser(browser, "alice");

    try {
      const page = await alice.newPage();
      const cards: Locator[] = [];
      for (const quote of quotes) {
        const comment = await createComment(issue.key, {
          anchor: { artifact: "spec", quote },
          body: `About the ${quote}.`,
        });
        cards.push(marginCard(page, comment.id));
      }
      const card = cards.at(-1);
      if (card === undefined) throw new Error("no comment was made");
      const transport = await documentTransport(page, { holding: true });
      await page.goto(`/issues/${issue.key}/spec`);
      for (const each of cards) await expect(each).toBeVisible();
      const topOf = async (each: Locator) => (await each.boundingBox())?.y ?? Number.NaN;
      const before = await card.boundingBox();
      if (before === null) throw new Error("the card has no layout box");
      for (const each of cards) expect(await topOf(each)).toBeGreaterThanOrEqual(before.y);
      await page.mouse.move(before.x + before.width / 2, before.y + before.height / 2);
      await page.mouse.down();
      const other = cards[0];
      if (enterOpensOther && other !== undefined) {
        await other.getByRole("button", { expanded: false }).focus();
        await page.keyboard.press("Enter");
        await expect(other, "Enter opened the other card").toHaveAttribute("aria-expanded", "true");
      }
      await transport.release();
      await expect(page.locator(".ProseMirror")).toContainText("Publish the new key.");
      await expect(connectedDot(page)).toHaveText("connected");
      await nextFrames(page);
      await page.mouse.up();
      await expect(card).toHaveAttribute("aria-expanded", "true");
      await expect
        .poll(() => topOf(card), { message: "the card has left the place where it was pressed" })
        .toBeGreaterThan(before.y + before.height);
      for (const each of cards) expect(await topOf(each)).toBeLessThanOrEqual(await topOf(card));
    } finally {
      await alice.close();
    }
  });
}

test("a browser reconnecting after an accept keeps the accepted text", async ({ browser }) => {
  await createProject({ key: "RCN", name: "Reconnect" });
  const issue = await createIssue({ project: "RCN", spec: initialMarkdown, title: "Reconnect" });
  const suggestion = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "red" },
  });
  if (suggestion.anchor === null) {
    throw new Error("the suggestion has no anchor");
  }
  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    const transport = await documentTransport(page);
    await page.clock.install();
    await page.goto(`/issues/${issue.key}/spec`);
    const connected = connectedDot(page);
    await expect(connected).toHaveText("connected");
    await expect(markSpan(page, suggestion.anchor.mark_id)).not.toHaveCount(0);

    transport.hold();
    await transport.sever();
    await expect(connected).toHaveCount(0);
    await acceptSuggestion(suggestion.id, { login: "alice" });
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toBe("The quick red fox\n");

    await transport.release();
    await page.clock.fastForward(RECONNECT_SPREAD_MS);
    await expect(connected).toHaveText("connected");
    await expect(documentEditor(page)).toHaveText("The quick red fox");
  } finally {
    await bob.close();
  }
});
