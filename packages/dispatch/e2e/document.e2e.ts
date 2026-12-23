/** @stack real collaboration, uploads, marks, and the live connection dot */
import {
  createProject,
  createProjectDocument,
  getArtifact,
  getAsk,
  getProjectArtifact,
} from "./api";
import {
  barAction,
  connectedDot,
  countDocumentSockets,
  documentEditor,
  markSpan,
  openVersions,
  selectEditorText,
} from "./editor";
import { askCard as inboxAskCard, inboxRow } from "./inbox-pane";
import { navigateInApp } from "./sends";
import { expect, type Page, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

// SLOW(>=2s): two browser contexts, two mounted editors on one live document, the reload the
test("documentCollaborationLive", async ({ browser }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const aliceSockets = countDocumentSockets(alicePage);
    await alicePage.goto("/projects/CORE/documents");
    await alicePage.getByRole("button", { name: "New document" }).click();
    await alicePage.getByRole("textbox", { name: "Title" }).fill("Design notes");
    await alicePage.getByRole("button", { name: "Create" }).click();
    await expect(alicePage).toHaveURL("/projects/CORE/documents/design-notes");

    const artifact = await getProjectArtifact("CORE", "design-notes");
    const bobPage = await bob.newPage();
    await bobPage.goto("/projects/CORE/documents/design-notes");
    await expect(alicePage.getByRole("heading", { name: "Design notes" })).toBeVisible();
    await expect(bobPage.getByRole("heading", { name: "Design notes" })).toBeVisible();
    await expect(documentEditor(alicePage)).toBeAttached();
    await expect(documentEditor(bobPage)).toBeAttached();
    await expect(documentEditor(alicePage)).toHaveText("");
    await expect(documentEditor(bobPage)).toHaveText("");
    await expect(connectedDot(alicePage)).toHaveText("connected");
    await expect(connectedDot(bobPage)).toHaveText("connected");

    await documentEditor(alicePage).click();
    await alicePage.keyboard.type("Alice wrote this.");
    await expect(documentEditor(bobPage)).toContainText("Alice wrote this.");
    await alicePage.reload();
    await expect.poll(aliceSockets).toBe(2);
    await expect(documentEditor(alicePage)).toBeAttached();
    await expect(documentEditor(alicePage)).toContainText("Alice wrote this.");
    const versionOptions = (await openVersions(alicePage)).getByRole("option");
    await expect
      .poll(async () => {
        const [current, options] = await Promise.all([
          getArtifact(artifact.id),
          versionOptions.count(),
        ]);
        const versions = (current.versions ?? []).length;
        return versions > 1 && options === versions + 1
          ? "one option per settled version, and one for the live document"
          : `${options} options for ${versions} settled versions`;
      })
      .toBe("one option per settled version, and one for the live document");
    await alicePage.keyboard.press("Escape");
    await alicePage.screenshot({
      path: testInfo.outputPath("project-document-live.png"),
      fullPage: true,
    });
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("picking a file on the Documents tab uploads it at once and lists it", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    let uploads = 0;
    page.on("request", (request) => {
      if (
        request.method() === "POST" &&
        request.url().endsWith("/api/v1/projects/CORE/artifacts")
      ) {
        uploads += 1;
      }
    });
    await page.goto("/projects/CORE/documents");
    await expect(page.getByRole("button", { name: "New document" })).toBeVisible();

    await page.getByLabel("Upload artifact").setInputFiles({
      buffer: Buffer.from("# Review notes\n\nPicked, not staged.\n"),
      mimeType: "text/markdown",
      name: "review-notes.md",
    });
    await expect(page.getByRole("link", { name: "review-notes.md", exact: true })).toBeVisible();
    expect(uploads).toBe(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two browser contexts, two mounted editors on one live document, a comment, a
test("comment, suggest, and ask anchor marks on a project document; accept edits the text; the ask flows through the Inbox", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" }, { login: "bob" });
  const created = await createProjectDocument("CORE", {
    content: "# Design notes\n\nComment target.\n\nSuggestion target.\n\nAsk target.\n",
    name: "Design notes",
  });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  const path = "/projects/CORE/documents/design-notes";

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([alicePage.goto(path), bobPage.goto(path)]);
    await expect(documentEditor(alicePage)).toContainText("Comment target.");
    await expect(documentEditor(bobPage)).toContainText("Comment target.");

    await selectEditorText(alicePage, "Comment target");
    await barAction(alicePage, "Comment");
    const commentComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await commentComposer.getByLabel("Comment").fill("This needs an explanation.");
    await commentComposer.getByRole("button", { exact: true, name: "Send" }).click();
    const commentCard = alicePage.locator("[data-margin-item]", {
      hasText: "This needs an explanation.",
    });
    await expect(commentCard).toBeVisible();
    await expect(
      documentEditor(alicePage).locator("span[data-proof][data-id]", { hasText: "Comment target" })
    ).toBeVisible();
    await expect(
      documentEditor(bobPage).locator("span[data-proof][data-id]", { hasText: "Comment target" })
    ).toBeVisible();
    await selectEditorText(alicePage, "Suggestion target");
    await barAction(alicePage, "Suggest");
    const suggestionComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await suggestionComposer.getByLabel("Replacement").fill("Accepted text");
    await suggestionComposer.getByRole("button", { exact: true, name: "Send" }).click();
    const suggestionCard = alicePage
      .locator("[data-margin-item]", {
        has: alicePage.locator("ins", { hasText: "Accepted text" }),
      })
      .last();
    await expect(suggestionCard).toBeVisible();
    await expect(suggestionCard).toHaveAttribute("aria-expanded", "false");
    await suggestionCard.getByRole("button", { name: "Accept suggestion" }).click();
    await expect(documentEditor(alicePage)).toContainText("Accepted text");
    await expect(documentEditor(bobPage)).toContainText("Accepted text");
    await expect
      .poll(() =>
        getArtifact(created.artifact.id).then((artifact) =>
          (artifact.versions ?? []).some(({ named }) => named)
        )
      )
      .toBe(true);

    await selectEditorText(alicePage, "Ask target");
    await barAction(alicePage, "Ask");
    const askComposer = alicePage.getByRole("form", { name: "Comment composer" });
    await askComposer.getByLabel("Question").fill("Should we publish this?");
    await askComposer.locator('button[type="submit"]').click();
    const askCard = alicePage.locator("[data-margin-item]", { hasText: "Should we publish this?" });
    await expect(askCard).toBeVisible();
    // The card's locator requires `data-margin-item`, so the card the wait above saw holds it:
    // this read is never null and the check below only narrows the type.
    const askId = await askCard.getAttribute("data-margin-item");
    if (askId === null) {
      throw new Error("Document ask did not receive a margin id.");
    }
    const ask = await getAsk(askId);
    if (ask.ask.anchor === null) {
      throw new Error("Document ask did not retain its anchor.");
    }
    await expect(markSpan(bobPage, ask.ask.anchor.mark_id)).toContainText(ask.ask.anchor.quote);
    await navigateInApp(bobPage, "/");
    const inboxDocumentRow = inboxRow(bobPage, askId);
    await expect(inboxDocumentRow.getByRole("link", { name: /CORE.*Design notes/ })).toBeVisible();
    const inboxAsk = await inboxAskCard(bobPage, askId);
    await inboxAsk.getByLabel("Your answer").fill("Yes, publish it.");
    await inboxAsk.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect
      .poll(() => getAsk(askId))
      .toMatchObject({
        ask: { answer: { text: "Yes, publish it.", user: "bob" }, state: "answered" },
      });
    await expect(inboxDocumentRow).toHaveCount(0);
    await navigateInApp(bobPage, path);
    await expect(bobPage.getByText("Yes, publish it.")).toBeVisible();
    await bobPage.screenshot({
      path: testInfo.outputPath("project-document-margin.png"),
      fullPage: true,
    });
  } finally {
    await bob.close();
    await alice.close();
  }
});

async function expectDotBeside(page: Page, neighbour: string): Promise<void> {
  const header = page.getByTestId("artifact-header");
  const dot = connectedDot(header);
  await expect(dot).toHaveText("connected");
  const button = header.getByRole("button", { name: neighbour });
  await expect(button).toBeVisible();
  await expect(dot).toBeVisible();
  await expect(header).toBeVisible();
  // The waits above drew the button, the dot and the card, and a drawn element has a box.
  const beside = await button.boundingBox();
  // The dot was waited for above, so its box is there as the button's is.
  const dotBox = await dot.boundingBox();
  // The card was waited for above, so its box is there as the button's is.
  const card = await header.boundingBox();
  if (beside === null || dotBox === null || card === null) {
    throw new Error("the version actions are not visible");
  }
  const dotMiddle = dotBox.y + dotBox.height / 2;
  expect(dotMiddle).toBeGreaterThan(beside.y);
  expect(dotMiddle).toBeLessThan(beside.y + beside.height);
  expect(dotBox.x).toBeGreaterThan(beside.x + beside.width);
  expect(dotBox.x + dotBox.width).toBeLessThanOrEqual(card.x + card.width);
}

test("a document's connection dot stays on the line with its version actions", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProjectDocument("CORE", {
    content: "# Ask blocks design\n\nThe ask is a node.\n",
    name: "ask-blocks-design.md",
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto("/projects/CORE/documents/ask-blocks-design-md");
    await expectDotBeside(page, "Name version");
  } finally {
    await context.close();
  }
});

test("a document's connection dot stays beside its version actions on a narrow screen @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProjectDocument("CORE", {
    content: "# Ask blocks design\n\nThe ask is a node.\n",
    name: "ask-blocks-design.md",
  });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const path = "/projects/CORE/documents/ask-blocks-design-md";
  try {
    await page.goto(path);
    await expectDotBeside(page, "Name version");
    await page.setViewportSize({ height: 800, width: 320 });
    await expectDotBeside(page, "Name version");
    await page.goto(`${path}?version=1`);
    await expectDotBeside(page, "Diff vs current");
  } finally {
    await context.close();
  }
});

test("a document's whole title wraps at every width, whether prose or one unbroken word @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const title200 = "Dispatch cuts off titles that are far too long. ".repeat(5).slice(0, 200);
  const prose = await createProjectDocument("CORE", { content: "# Body\n", name: title200 });
  expect(prose.artifact.name).toHaveLength(200);
  const title100 = "supercalifragilisticexpialidocious".repeat(3).slice(0, 100);
  expect(title100).toHaveLength(100);
  expect(title100).not.toContain(" ");
  const oneWord = await createProjectDocument("CORE", { content: "# Body\n", name: title100 });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    for (const doc of [prose, oneWord]) {
      await page.goto(`/projects/CORE/documents/${doc.artifact.slug}`);
      const heading = page.getByTestId("artifact-header").getByRole("heading", { level: 2 });
      await expect(heading).toHaveText(doc.artifact.name);
      await assertWhole(heading);
      await assertPageFits(page);
      await page.screenshot({
        path: testInfo.outputPath(`document-title-${doc.artifact.slug}-whole.png`),
        fullPage: true,
      });
    }
  } finally {
    await context.close();
  }
});
