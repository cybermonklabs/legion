/** @stack real document transport, Chromium's input method and storage quota over the DevTools
 *  protocol, and the browser's saved edits: input a page holds as its document's socket closes
 *  with 4409 or 4410, as it switches to the deleted-document page, as IndexedDB refuses its
 *  write, and as the page reloads, navigates away or its tab closes, each ending in a saved row,
 *  the document, or input the page shows as not saved (verification c-flush) */
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import { DOCUMENT_DELETED_CLOSE_CODE } from "@legion/contracts/dispatch-api-limits";

import { createIssue, createIssueArtifact, createProject, dashboardOrigin } from "./api";
import { documentEditor, documentTransport, placeCaretAtEnd } from "./editor";
import { fakeGithubWebOrigin } from "./fake-github-helpers";
import {
  clearDeleteMark,
  holdTextReads,
  insertedText,
  keptEditsPanel,
  markDeleted,
  openWritable,
  recordDocumentSockets,
  type SavedEditDocument,
  storedRows,
  storedTree,
} from "./kept-edits";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** What each document holds before anything is typed into it. */
const SHOWS = "Written before the input.";

/** A document holding `SHOWS`, made through the API on an issue of its own. */
async function flushDocument(name: string): Promise<SavedEditDocument> {
  await createProject({ key: "FLUSH", name: "Flushed input" });
  const issue = await createIssue({ project: "FLUSH", title: name });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: `# ${name}\n\n${SHOWS}\n`,
    name,
  });
  return {
    id: artifact.id,
    path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
    shows: SHOWS,
  };
}

/** The panel's entry that shows `text` among its inserted text. */
function entryWith(panel: Locator, text: string): Locator {
  return panel.getByTestId("kept-edit").filter({ hasText: text });
}

/** Places the caret at the end of `page`'s editor, in a paragraph of its own, with the editor
 *  focused: where the input of each row goes. */
async function caretInANewParagraph(page: Page): Promise<void> {
  await placeCaretAtEnd(documentEditor(page));
  await page.keyboard.press("Enter");
}

/** The word an input method composes, and the character a row types in the same browser task as
 *  what ends the page's editor or the page. */
const COMPOSED = "かなの言葉";
const CHARACTER = "Ж";

/**
 * Opens an input-method composition of `COMPOSED` at the caret through Chromium's own input
 * method (`Input.imeSetComposition`), and leaves it open: the editor's page shows the word. In
 * Chromium the editor can read an open composition into a saved row before anything ends it, so
 * whether a row held the word before the close is recorded on the row (`composition read before
 * the close`), not assumed: where it did, the close's flush had nothing left to save.
 */
async function openComposition(page: Page, id: string): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.imeSetComposition", {
    selectionEnd: COMPOSED.length,
    selectionStart: COMPOSED.length,
    text: COMPOSED,
  });
  await expect(documentEditor(page)).toContainText(COMPOSED);
  const read = insertedText(await storedRows(page, id)).includes(COMPOSED);
  test.info().annotations.push({
    description: read ? "yes: a row held the word before the close" : "no",
    type: "composition read before the close",
  });
}

/** The two inputs a close meets: an open composition, and a character typed in the close's own
 *  task, each with the assertion that names it. */
const INPUTS = [
  { kind: "composition", saved: "the saved row holds the composed word", text: COMPOSED },
  { kind: "character", saved: "the saved row holds the typed character", text: CHARACTER },
] as const;

/** Waits until a row the store of `page`'s origin holds of document `id` holds `text`. */
async function expectSavedRow(page: Page, id: string, text: string, message: string) {
  await expect
    .poll(async () => insertedText(await storedRows(page, id)), { message })
    .toContain(text);
}

for (const input of INPUTS) {
  // SLOW(>=2s): the page's socket is cut, the stored document is made unreadable, and the reconnect
  // the server refuses with 4409 ends the editor.
  test(`safe delete: flush: an input-method composition or a character meets a 4409 close and ends in a saved row the panel shows (${input.kind})`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const document = await flushDocument("Flush 4409 notes");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const transport = await documentTransport(page);
      const sockets = await recordDocumentSockets(page);
      await openWritable(page, document);
      transport.hold();
      await transport.sever();
      await caretInANewParagraph(page);
      if (input.kind === "composition") await openComposition(page, document.id);
      const corrupted = await page.request.post(
        `/api/v1/artifacts/${document.id}/_test/outside-schema`,
        { headers: { Origin: dashboardOrigin } }
      );
      expect(corrupted.status()).toBe(204);
      if (input.kind === "character") {
        await page.evaluate((text) => {
          window.__typeOnDocumentSocketClose = text;
        }, input.text);
      }
      await transport.release();
      await expect
        .poll(async () => (await sockets()).map((socket) => socket.closedWith), {
          message: "the reconnect is closed with 4409",
        })
        .toContain(DOCUMENT_SCHEMA_CLOSE_CODE);
      await expect(
        page.getByText("A person decides whether to replace the document")
      ).toBeVisible();
      await expectSavedRow(page, document.id, input.text, input.saved);
      await page.goto(`/unsent-edits/${document.id}`);
      const panel = keptEditsPanel(page);
      await expect(
        panel.getByRole("heading", { name: "Saved edits of a document this page could not read" })
      ).toBeVisible();
      await expect(entryWith(panel, input.text), "the panel shows the saved row").toBeVisible();
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): the document is deleted and restored while the page's read of the text is held,
  // and the page opens a fresh copy at the new count.
  test(`safe delete: flush: an input-method composition or a character meets a 4410 close and ends in a saved row the panel shows (${input.kind})`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const document = await flushDocument("Flush 4410 notes");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const sockets = await recordDocumentSockets(page);
      await openWritable(page, document);
      await caretInANewParagraph(page);
      // The page's socket sends nothing from here, so the input reaches the 4410 unsent: an input
      // the room took and acknowledged would be in the document, and its row cleared, before the
      // close the row is about.
      await page.evaluate(() => {
        Object.assign(window, { __dispatchHoldSocketSends: true });
      });
      if (input.kind === "composition") await openComposition(page, document.id);
      else {
        await page.evaluate((text) => {
          window.__typeOnDocumentSocketClose = text;
        }, input.text);
      }
      const reads = await holdTextReads(page, document.id);
      await markDeleted(document.id);
      await expect
        .poll(async () => (await sockets())[0]?.closedWith, { message: "the page gets 4410" })
        .toBe(DOCUMENT_DELETED_CLOSE_CODE);
      await expectSavedRow(page, document.id, input.text, input.saved);
      await clearDeleteMark(document.id);
      await reads.release();
      await page.getByTestId("kept-edits-link").click();
      const panel = keptEditsPanel(page);
      await expect(
        panel.getByRole("heading", { name: "Saved before this document's last delete" })
      ).toBeVisible();
      await expect(entryWith(panel, input.text), "the panel shows the saved row").toBeVisible();
    } finally {
      await alice.close();
    }
  });
}
