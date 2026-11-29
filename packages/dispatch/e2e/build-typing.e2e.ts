// A word typed into a block the reader has just made, read back from the document the server
// stores. This file holds one row.
//
// The editor is built a batch of blocks at a time and the binding adopts what the batches made
// (`packages/proof-editor/src/progressive-build.ts`). The row opens a document long enough to
// take more than one batch, waits for the editor that build leaves, and has the reader make a
// block of their own: the Enter that makes it and the word typed straight on into it from
// there, which is where the browser itself can leave their caret in front of the first
// character (`packages/proof-editor/src/caret-after-typing.ts`). Every character after the first
// would then go in ahead of it, and the server would store the word with its first character
// moved to its end. The row holds the editor to storing the word as typed.
//
// The row reads the markdown the server holds and nothing else: the store is what the reader
// loses.
import { expect, test } from "@playwright/test";

import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor } from "./editor";
import { resetDatabase } from "./seed";
import { asUser } from "./users";

/** Every fact this row polls for lands in milliseconds once the write is on its way. */
const PROBE = { intervals: [50, 50, 100, 200, 500] };

/** How long a wait on this document's build may run before it reads as a hang. Sized for a
 *  build with nothing throttling the renderer: 120 short paragraphs (`BLOCKS`), built a batch
 *  at a time after the page's own load and draw. 30 s is half a row's own budget
 *  (`testTimeout`, e2e/playwright.config.ts), so a wait that runs it out fails by its own name
 *  inside the row rather than at the row's timeout. */
const BUILD_TIMEOUT_MS = 30_000;

/** The paragraph at `index` of the seeded document, each with words of its own so the row can
 *  name one and the markdown it is in can be compared whole. */
function paragraph(index: number): string {
  return `Paragraph ${index} of the ledger.`;
}

/** Blocks enough that the editor is built in more than one batch on any machine: the first
 *  takes eight blocks and none after it more than four times the one before (`nextBatch` in
 *  `packages/proof-editor/src/progressive-build.ts`), so 8, then 32 at the most, then the rest.
 *  They are every top-level block the document has; the issue's title is the page's, not the
 *  document's. */
const BLOCKS = 120;

const SPEC = `${Array.from({ length: BLOCKS }, (_, index) => paragraph(index)).join("\n\n")}\n`;

/** The document the server holds, once the word is in it. A read of the store, never of the
 *  editor: the store is what the reader loses. */
async function theServerHolds(artifactId: string, markdown: string): Promise<void> {
  await expect
    .poll(async () => (await getArtifactText(artifactId)).markdown, {
      ...PROBE,
      timeout: 30_000,
    })
    .toBe(markdown);
}

async function makeIssue() {
  await createProject({ key: "BUILD", name: "Build typing" });
  return createIssue({ project: "BUILD", spec: SPEC, title: "Typing into a build" });
}

const WORD = "Pangolin ";

test.beforeEach(async () => {
  await resetDatabase();
});

/** The seeded document with a block of `word` after paragraph `index`, which is what pressing
 *  Enter at the end of that paragraph and typing the word leaves behind. */
function withABlockAfter(index: number, word: string): string {
  return SPEC.replace(paragraph(index), `${paragraph(index)}\n\n${word}`);
}

/**
 * Has the page press Enter at the end of the block holding `quote` and type `word` into the
 * block that makes, the first character in the same task as the press and the rest a character
 * a frame, from the caret the editor is left holding.
 *
 * The press and the first character are one task on purpose. An empty block is drawn with a
 * placeholder break and the caret in it stands on the block rather than in any text, and
 * Chromium decides what to do with both as it inserts the first character: given a frame in
 * between it replaces the placeholder and leaves the caret after the character, and given none
 * it inserts the text in front of the placeholder it keeps and leaves the caret where it was,
 * in front of the character (`caret-after-typing.ts` in `@legion/proof-editor`). A reader hits
 * that second case by typing straight on from the Enter on a machine with no frame to spare,
 * which this row has the page do every time rather than wait for a run that happens to.
 */
async function theReaderMakesABlockAndTypes(
  page: Parameters<typeof documentEditor>[0],
  plan: { quote: string; word: string }
): Promise<void> {
  await page.evaluate((typing: { quote: string; word: string }) => {
    const editor = document.querySelector<HTMLElement>(
      '[role="textbox"][aria-label="Document editor"]'
    );
    if (editor === null) throw new Error("the page holds no editor");
    const block = [...editor.querySelectorAll<HTMLElement>("p")].find(
      (each) => each.textContent === typing.quote
    );
    const text = block?.firstChild ?? null;
    if (text === null) throw new Error(`the editor holds no block ${JSON.stringify(typing.quote)}`);
    editor.focus();
    const range = document.createRange();
    range.setStart(text, text.textContent?.length ?? 0);
    range.collapse(true);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
    editor.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", keyCode: 13 })
    );
    document.execCommand("insertText", false, typing.word.slice(0, 1));
    let typed = 1;
    const step = () => {
      if (typed >= typing.word.length) return;
      document.execCommand("insertText", false, typing.word[typed] ?? "");
      typed += 1;
      requestAnimationFrame(step);
    };
    requestAnimationFrame(step);
  }, plan);
}

// A block of the reader's own: the reader makes the block - the Enter that ends a paragraph and
// opens the next - and types the word into it from there, which is the one place the editor
// takes a character the browser can leave their caret in front of. The word is the whole of the
// block, so its first character is the block's first.
//
// The caret this row is about is Chromium's own, and no other engine the suite runs leaves one
// like it.
// SLOW(>=2s): a 120-block document, loaded and then typed into a character a frame.
test("a word typed into a block the reader has just made is stored as typed", async ({
  browser,
  browserName,
}) => {
  test.skip(
    browserName !== "chromium",
    "the caret a browser leaves in a block it has just drawn is Chromium's own"
  );
  const issue = await makeIssue();
  const alice = await asUser(browser, "alice");
  const word = WORD.trim();
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toBeVisible({ timeout: BUILD_TIMEOUT_MS });

    await theReaderMakesABlockAndTypes(page, { quote: paragraph(0), word });
    await expect
      .poll(() => documentEditor(page).textContent(), { ...PROBE, timeout: BUILD_TIMEOUT_MS })
      .toContain(word.slice(1));
    await theServerHolds(issue.primary_artifact_id, withABlockAfter(0, word));
  } finally {
    await alice.close();
  }
});
