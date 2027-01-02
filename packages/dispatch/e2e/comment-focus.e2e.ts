/** @stack real anchored comments persist through live editor and comment writes */
import { createIssue, createProject } from "./api";
import { barAction, documentEditor, openSpec, placeCaret, selectEditorText } from "./editor";
import { delayFrames } from "./frames";
import { closeDetails, detailsControl, marginShell } from "./issue-page";
import { commentWithBody } from "./margin-helpers";
import { expect, type Locator, type Page, test } from "./test";

const WIDE = { height: 900, width: 1440 };

const FOCUS_PARAGRAPHS = [
  ["The ledger keeps one clock for every mirror.", "clock"],
  ["Each mirror replays the ledger after a cold start.", "replays"],
  ["The lease returns to the ledger at noon.", "lease"],
] as const;

const [[, FIRST_WORD], [, SECOND_WORD], [, THIRD_WORD]] = FOCUS_PARAGRAPHS;

const DRAWER_VIEWPORT = { height: 768, width: 1024 };

async function seedCommentFocus(): Promise<{ artifactId: string; key: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `# Comment focus\n\n${FOCUS_PARAGRAPHS.map(([text]) => text).join("\n\n")}\n`,
    title: "Comment focus",
  });
  return { artifactId: issue.primary_artifact_id, key: issue.key };
}

function commentBox(page: Page): Locator {
  return marginShell(page).getByRole("form", { name: "Comment composer" });
}

async function expectCaretInBox(page: Page, word: string, message: string): Promise<void> {
  const box = commentBox(page);
  await expect(box.getByLabel("Comment"), message).toBeFocused();
  await expect(
    box.locator("blockquote:not([role='status'] blockquote)"),
    `${message}, under the quote of "${word}"`
  ).toHaveText(word);
}

async function commentByKey(page: Page, word: string, message: string): Promise<void> {
  await selectEditorText(page, word);
  await page.keyboard.press("Control+Alt+KeyM");
  await expectCaretInBox(page, word, message);
}

interface DocumentCaret {
  readonly end: number;
  readonly paragraph: string;
  readonly start: number;
}

function documentCaret(page: Page): Promise<DocumentCaret | null> {
  return documentEditor(page).evaluate((root) => {
    const selection = window.getSelection();
    if (!root.contains(document.activeElement) || selection === null || selection.rangeCount === 0)
      return null;
    const range = selection.getRangeAt(0);
    const node = range.startContainer;
    const paragraph = (node instanceof Element ? node : node.parentElement)?.closest("p");
    if (paragraph === null || paragraph === undefined || !root.contains(paragraph)) return null;
    const before = document.createRange();
    before.setStart(paragraph, 0);
    before.setEnd(node, range.startOffset);
    const start = before.toString().length;
    return { end: start + range.toString().length, paragraph: paragraph.textContent ?? "", start };
  });
}

async function expectCaretInDocument(page: Page, word: string, message: string): Promise<void> {
  await expect(documentEditor(page), `${message}: the editor has the focus`).toBeFocused();
  await expect
    .poll(
      async () => {
        const caret = await documentCaret(page);
        if (caret === null) return "no caret in the editor";
        const at = caret.paragraph.indexOf(word);
        return at >= 0 && caret.start >= at && caret.end <= at + word.length
          ? `inside "${word}"`
          : `at ${caret.start}-${caret.end} of "${caret.paragraph}"`;
      },
      { message: `${message}: the caret is inside "${word}"` }
    )
    .toBe(`inside "${word}"`);
}

const LATE_FRAME_MS = 300;

// SLOW(>=2s): the spec opened and connected, four comments started on it, and one of them sent.
test("k-comment-focus: at 1440x900 each new comment puts the caret in Details' box, with a box open and after Details was shut, and Escape and a send put it back in the commented word", async ({
  page,
}) => {
  const seed = await seedCommentFocus();
  const step = (text: string) => `k-comment-focus: at 1440x900, ${text}`;
  await page.setViewportSize(WIDE);
  await openSpec(page, seed.key, FOCUS_PARAGRAPHS[2][0]);

  await commentByKey(
    page,
    FIRST_WORD,
    step("Ctrl+Alt+M on the first word puts the caret in the box")
  );
  await commentByKey(
    page,
    SECOND_WORD,
    step("Ctrl+Alt+M on the second word with the box open puts the caret in the box again")
  );
  await placeCaret(page, "before", THIRD_WORD);
  await commentBox(page).getByLabel("Comment").focus();
  await page.keyboard.press("Escape");
  await expect(commentBox(page), step("Escape in the empty box closes it")).toHaveCount(0);
  await expectCaretInDocument(page, SECOND_WORD, step("Escape in the empty box"));

  await selectEditorText(page, THIRD_WORD);
  await barAction(page, "Comment");
  await expectCaretInBox(page, THIRD_WORD, step("the bar's Comment puts the caret in the box"));
  const body = "Why does the lease return at noon?";
  await page.keyboard.type(body);
  await page.keyboard.press("Control+Enter");
  await expect(commentBox(page), step("a sent comment closes the box")).toHaveCount(0);
  const sent = await commentWithBody(seed.key, seed.artifactId, body);
  expect(sent.anchor?.quote, step("the comment is sent on the third word")).toBe(THIRD_WORD);
  await expectCaretInDocument(page, THIRD_WORD, step("a sent comment"));

  await detailsControl(page).focus();
  await page.keyboard.press("Shift+M");
  await expect(marginShell(page), step("Shift+M shuts Details")).toBeHidden();
  await page.keyboard.press("Shift+M");
  await expect(marginShell(page), step("Shift+M opens Details")).toBeVisible();
  await commentByKey(
    page,
    FIRST_WORD,
    step("after Details was shut and opened, Ctrl+Alt+M puts the caret in the box")
  );
});

// SLOW(>=2s): holds animation frames while a real comment lands and the editor restores focus.
test("k-comment-focus: at 1440x900 a sent comment puts the caret back in the commented word while every frame of the page comes late", async ({
  page,
}) => {
  const seed = await seedCommentFocus();
  const step = (text: string) => `k-comment-focus: at 1440x900 with late frames, ${text}`;
  await page.setViewportSize(WIDE);
  await openSpec(page, seed.key, FOCUS_PARAGRAPHS[2][0]);

  await selectEditorText(page, THIRD_WORD);
  await barAction(page, "Comment");
  await expectCaretInBox(page, THIRD_WORD, step("the bar's Comment puts the caret in the box"));
  await page.keyboard.type("Why does the lease return at noon?");
  await delayFrames(page, LATE_FRAME_MS);
  await page.keyboard.press("Control+Enter");
  await expect(commentBox(page), step("a sent comment closes the box")).toHaveCount(0);
  await expectCaretInDocument(page, THIRD_WORD, step("a sent comment"));
});

// SLOW(>=2s): holds animation frames through a real send and Details closing over the page.
test("k-comment-focus: at 1024x768 a sent comment shuts Details and puts the caret back in the commented word while every frame of the page comes late", async ({
  page,
}) => {
  const seed = await seedCommentFocus();
  const step = (text: string) => `k-comment-focus: at 1024x768 with late frames, ${text}`;
  const details = marginShell(page);
  await page.setViewportSize(DRAWER_VIEWPORT);
  await openSpec(page, seed.key, FOCUS_PARAGRAPHS[2][0]);

  await commentByKey(
    page,
    THIRD_WORD,
    step("Ctrl+Alt+M on the third word puts the caret in the box")
  );
  await expect(details, step("the comment opens Details")).toBeVisible();
  await page.keyboard.type("Why does the lease return at noon?");
  await delayFrames(page, LATE_FRAME_MS);
  await page.keyboard.press("Control+Enter");
  await expect(details, step("a sent comment shuts Details")).toBeHidden();
  await expectCaretInDocument(page, THIRD_WORD, step("a sent comment"));
});

// SLOW(>=2s): the spec opened and connected where Details lies over the page, three comments
// started on it, Details opened and shut three times, and one comment sent.
test("k-comment-focus: at 1024x768, where Details lies over the page, each new comment puts the caret in the box, Escape over a kept draft asks Discard draft? and keeps Details open, and once the draft is discarded Escape in the empty box and a send shut Details and put the caret back in the commented word", async ({
  page,
}) => {
  const seed = await seedCommentFocus();
  const step = (text: string) => `k-comment-focus: at 1024x768, ${text}`;
  const details = marginShell(page);
  await page.setViewportSize(DRAWER_VIEWPORT);
  await openSpec(page, seed.key, FOCUS_PARAGRAPHS[2][0]);

  await commentByKey(
    page,
    FIRST_WORD,
    step("Ctrl+Alt+M on the first word puts the caret in the box")
  );
  await expect(details, step("the comment opens Details")).toBeVisible();
  const draft = "Half a thought";
  await page.keyboard.type(draft);
  await closeDetails(page);

  await commentByKey(
    page,
    SECOND_WORD,
    step("Ctrl+Alt+M on a word of another paragraph puts the caret in the box again")
  );
  await expect(details, step("the second comment opens Details")).toBeVisible();
  const box = commentBox(page);
  await expect(box.getByLabel("Comment"), step("the second comment's field is empty")).toHaveValue(
    ""
  );
  const offer = box.getByRole("status").filter({ hasText: `for other words: “${FIRST_WORD}”` });
  await expect(
    offer.locator("blockquote"),
    step("the first box's draft is kept beside the field")
  ).toHaveText(draft);
  await expect(
    box.getByRole("button", { name: "Use my draft" }),
    step("the kept draft has the press that takes it into the field")
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(
    details.getByRole("alert").filter({ hasText: "Discard draft?" }),
    step("Escape with the kept draft offered asks Discard draft?")
  ).toBeVisible();
  await expect(
    details,
    step("Escape with the kept draft offered keeps Details open")
  ).toBeVisible();
  await expect(box, step("Escape with the kept draft offered keeps the box")).toBeVisible();
  await box.getByRole("button", { name: "Discard my draft" }).press("Enter");
  await expect(offer, step("Discard my draft drops the kept draft")).toHaveCount(0);
  await expect
    .poll(() => box.evaluate((form) => form.contains(document.activeElement)), {
      message: step("the focus stays in the box once the kept draft is dropped"),
    })
    .toBe(true);
  await page.keyboard.press("Escape");
  await expect(details, step("Escape in the empty box shuts Details")).toBeHidden();
  await expect(commentBox(page), step("Escape in the empty box closes it")).toHaveCount(0);
  await expectCaretInDocument(page, SECOND_WORD, step("Escape in the empty box"));

  await commentByKey(
    page,
    THIRD_WORD,
    step("Ctrl+Alt+M on the third word puts the caret in the box")
  );
  const body = "Why does the lease return at noon?";
  await page.keyboard.type(body);
  await page.keyboard.press("Control+Enter");
  await expect(details, step("a sent comment shuts Details")).toBeHidden();
  const sent = await commentWithBody(seed.key, seed.artifactId, body);
  expect(sent.anchor?.quote, step("the comment is sent on the third word")).toBe(THIRD_WORD);
  await expectCaretInDocument(page, THIRD_WORD, step("a sent comment"));

  await selectEditorText(page, FIRST_WORD);
  await barAction(page, "Comment");
  await expectCaretInBox(page, FIRST_WORD, step("the selection bar opens and focuses Details"));
  await page.keyboard.press("Escape");
  await expect(details, step("Escape shuts Details opened by the selection bar")).toBeHidden();
  await expectCaretInDocument(
    page,
    FIRST_WORD,
    step("Escape after opening from the selection bar")
  );

  await selectEditorText(page, SECOND_WORD);
  await barAction(page, "Comment");
  await expectCaretInBox(page, SECOND_WORD, step("the selection bar focuses a new comment"));
  const secondBody = "What starts the replay?";
  await page.keyboard.type(secondBody);
  await page.keyboard.press("Control+Enter");
  await expect(details, step("sending shuts Details opened by the selection bar")).toBeHidden();
  const secondComment = await commentWithBody(seed.key, seed.artifactId, secondBody);
  expect(secondComment.anchor?.quote, step("the selection-bar comment anchors")).toBe(SECOND_WORD);
  await expectCaretInDocument(
    page,
    SECOND_WORD,
    step("sending after opening from the selection bar")
  );
});
