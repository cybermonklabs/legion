/** @stack real document transport, Chromium's input method over the DevTools protocol, and the
 *  browser's saved edits: input a page holds as its document's socket closes
 *  with 4409 or 4410, as it switches to the deleted-document page, as IndexedDB refuses its
 *  write, and as the page reloads, navigates away or its tab closes, each ending in a saved row,
 *  the document, or input the page shows as not saved */
import { setTimeout as sleep } from "node:timers/promises";

import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import { DOCUMENT_DELETED_CLOSE_CODE } from "@legion/contracts/dispatch-api-limits";
import type { Artifact } from "../web/src/api/types";
import { SAVE_BOUND_MS } from "../web/src/features/shell/save-before-reload";
import { baseUrl, createIssue, createIssueArtifact, createProject, dashboardOrigin } from "./api";
import { documentEditor, documentTransport, placeCaretAtEnd } from "./editor";
import {
  holdPersistence,
  holdTextReads,
  insertedText,
  keptEditsPanel,
  openWritable,
  originPage,
  recordDocumentSockets,
  type SavedEditDocument,
  storedRows,
  storedTree,
} from "./kept-edits";
import {
  appendIssueEvent,
  type DocumentApi,
  deleteDocument,
  restoreAnnounced,
} from "./safe-delete";
import { pageAssetPath, tabReloads } from "./shell";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** What each document holds before anything is typed into it. */
const SHOWS = "Written before the input.";

/** The one Dispatch process of this one-stack run, which every safe-delete hook goes to. */
const stack: DocumentApi = { process: "a" };

/** A document a row types into, with its issue's key and the document as its upload answered it:
 *  what the delete's event carries. */
interface FlushDocument extends SavedEditDocument {
  readonly artifact: Artifact;
  readonly key: string;
}

/** A document holding `SHOWS`, made through the API on an issue of its own. */
async function flushDocument(name: string): Promise<FlushDocument> {
  await createProject({ key: "FLUSH", name: "Flushed input" });
  const issue = await createIssue({ project: "FLUSH", title: name });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: `# ${name}\n\n${SHOWS}\n`,
    name,
  });
  return {
    artifact,
    id: artifact.id,
    key: issue.key,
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

/** The window flags a row of this file sets with `setPageHooks`: the editor's page hooks, which
 *  the editor's package declares and this package's types do not see, and this file's own. A flag
 *  name is checked here, since a misspelt one would set a flag no page reads. */
type PageHook =
  | "__dispatchAbortPagehideWrite"
  | "__dispatchHoldSocketSends"
  | "__dispatchUnloadFallbackOff"
  | "__holdEditWrites"
  | "__refuseEditWrites"
  | "__watchSavedClaims";

/** A set of `PageHook` flags, each set to true. */
type PageHooks = Readonly<Partial<Record<PageHook, true>>>;

/** Sets the window flags `flags` on `page` in one script (`PageHook`). */
async function setPageHooks(page: Page, flags: PageHooks): Promise<void> {
  await page.evaluate((set) => {
    Object.assign(window, set);
  }, flags);
}

/** The word an input method composes, and the character a row types in the same browser task as
 *  what ends the page's editor or the page. */
const COMPOSED = "かなの言葉";
const CHARACTER = "Ж";

/**
 * Opens an input-method composition of `COMPOSED` at the caret through Chromium's own input
 * method (`Input.imeSetComposition`), and leaves it open: the editor's page shows the word. In
 * Chromium the editor can read an open composition into a saved row before anything ends it, so
 * whether a row held the word before `ending` is recorded on the row (`composition read before
 * <ending>`), not assumed: where it did, the flush at `ending` had nothing left to save.
 */
async function openComposition(page: Page, id: string, ending = "the close"): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Input.imeSetComposition", {
    selectionEnd: COMPOSED.length,
    selectionStart: COMPOSED.length,
    text: COMPOSED,
  });
  await expect(documentEditor(page)).toContainText(COMPOSED);
  const read = insertedText(await storedRows(page, id)).includes(COMPOSED);
  test.info().annotations.push({
    description: read ? `yes: a row held the word before ${ending}` : "no",
    type: `composition read before ${ending}`,
  });
}

/** The two inputs a close meets: an open composition, and a character typed in the close's own
 *  task, each with the assertion that names it. */
const INPUTS = [
  {
    kind: "composition",
    saved: "the saved row holds the composed word",
    text: COMPOSED,
    type: undefined,
  },
  {
    kind: "character",
    saved: "the saved row holds the typed character",
    text: CHARACTER,
    type: CHARACTER,
  },
] as const;

/** Waits until a row the store of `page`'s origin holds of document `id` holds `text`. */
async function expectSavedRow(page: Page, id: string, text: string, message: string) {
  await expect
    .poll(async () => insertedText(await storedRows(page, id)), { message })
    .toContain(text);
}

/** How long `keptWithin` reads for an edit before it answers that it is in neither place: longer
 *  than a load's move of the kept input, its admission and its replay. */
const KEPT_WAIT_MS = 20_000;

/** Whether `text` reaches the document `id`'s `doc_updates` or a row the store of `page`'s origin
 *  holds of it within KEPT_WAIT_MS: a reading that fails on neither answer. A row the page replays
 *  goes once the room stores its edit, so either place counts. */
async function keptWithin(page: Page, id: string, text: string): Promise<boolean> {
  // Reads both places every 250 ms for KEPT_WAIT_MS: neither the store's rows nor doc_updates is
  // on the page, so no web-first assertion can wait for them.
  for (const deadline = Date.now() + KEPT_WAIT_MS; Date.now() < deadline; await sleep(250)) {
    const rows = await storedRows(page, id);
    if ((await storedTree(id)).includes(text) || insertedText(rows).includes(text)) return true;
  }
  return false;
}

const KEPT = "every typed character is in the document or a saved row";

/** One input a row made as its page went, as the page logged it in that task: where (the
 *  `pagehide`, or the Reload press), the text typed ("" for an open composition), the text the row
 *  looks for, whether the editor showed it right then, and, for a listener after the page's own,
 *  how many keys naming the document `localStorage` gained since that listener was added. */
interface LoggedInput {
  readonly at: string;
  readonly fallbackKeys?: number;
  readonly shown: boolean;
  readonly shows: string;
  readonly typed: string;
}

declare global {
  interface Window {
    /** The input `logUnloadInput`'s `pagehide` listener makes: `type` typed into the focused
     *  editor, where given, and `shows` looked for in it. */
    __unloadInput?: { readonly shows: string; readonly type?: string | undefined };
    __logInput?: (entry: LoggedInput) => void;
    /** Set by `afterPagehide`'s listener as it types, after the page's own listener has run. */
    __typedAfterPagehide?: boolean;
  }
}

/** The editor's root, as `editorAttributes` names it: a page script reads it without Playwright. */
const EDITOR_SELECTOR = '[role="textbox"][aria-label="Document editor"]';

/** The `localStorage` key of a row's input log: a key the page's own copy, which names its keys
 *  `dispatch.pending-edits.unload.v1:...`, neither writes nor moves. */
const INPUT_LOG_KEY = "e2e.unload-input-log";

/**
 * Has every load of `page` keep an input log (`__logInput`) and adds, before any script of the
 * page runs, a `pagehide` listener that runs before the page's own: where `window.__unloadInput`
 * holds input, it types `type` into the focused editor (`document.execCommand("insertText")`, the
 * input a key makes) and logs whether the editor shows `shows`. The log is written to the
 * origin's `localStorage` in the task that logs, which a reload, a navigation and a tab close
 * keep, where the DevTools protocol drops a binding called in an unload.
 */
async function logUnloadInput(page: Page): Promise<void> {
  await page.addInitScript(
    ({ key, selector }) => {
      window.__logInput = (entry) => {
        const log: unknown = JSON.parse(localStorage.getItem(key) ?? "[]");
        localStorage.setItem(key, JSON.stringify([...(Array.isArray(log) ? log : []), entry]));
      };
      window.addEventListener("pagehide", () => {
        const input = window.__unloadInput;
        if (input === undefined) return;
        window.__unloadInput = undefined;
        if (input.type !== undefined) document.execCommand("insertText", false, input.type);
        window.__logInput?.({
          at: "pagehide, before the page's listener",
          shown: document.querySelector(selector)?.textContent?.includes(input.shows) ?? false,
          shows: input.shows,
          typed: input.type ?? "",
        });
      });
    },
    { key: INPUT_LOG_KEY, selector: EDITOR_SELECTOR }
  );
}

/** The input log the pages of `page`'s origin kept (`logUnloadInput`), read in the origin's page
 *  (`originPage`), which a reload of `page` cannot end. */
async function inputLog(page: Page): Promise<LoggedInput[]> {
  return (await originPage(page)).evaluate(
    (key) => JSON.parse(localStorage.getItem(key) ?? "[]"),
    INPUT_LOG_KEY
  );
}

/**
 * Adds to `page` a `pagehide` listener after the page's own, which its document installed as it
 * opened: it types `type` into the focused editor, where given, and logs it with the keys naming
 * document `id` that `localStorage` gained since this call, which the page's `pagehide` copy
 * writes.
 */
async function afterPagehide(page: Page, id: string, type?: string): Promise<void> {
  await page.evaluate(
    ({ id, selector, type }) => {
      const naming = () => Object.keys(localStorage).filter((key) => key.includes(`:${id}:`));
      const before = new Set(naming());
      window.addEventListener("pagehide", () => {
        if (type !== undefined) {
          window.__typedAfterPagehide = true;
          document.execCommand("insertText", false, type);
        }
        window.__logInput?.({
          at: "pagehide, after the page's listener",
          fallbackKeys: naming().filter((key) => !before.has(key)).length,
          shown:
            type === undefined ||
            (document.querySelector(selector)?.textContent?.includes(type) ?? false),
          shows: type ?? "",
          typed: type ?? "",
        });
      });
    },
    { id, selector: EDITOR_SELECTOR, type }
  );
}

/** Checks, from the input log `page`'s origin kept, that a row's input really was in the editor
 *  as its page went: a control of the unload rows counts only where this holds. */
async function expectLoggedShown(page: Page, text: string): Promise<void> {
  expect(
    (await inputLog(page)).filter((entry) => entry.shows === text).map((entry) => entry.shown),
    "the input log shows the input in the editor before the unload"
  ).toContain(true);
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
  // and the page opens a fresh copy at the new count. The restore appends its artifact.restored, as
  // a real one does: a read of the page's own that met the delete is read again on it
  // (`restoreAnnounced`).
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
      await setPageHooks(page, { __dispatchHoldSocketSends: true });
      if (input.kind === "composition") await openComposition(page, document.id);
      else {
        await page.evaluate((text) => {
          window.__typeOnDocumentSocketClose = text;
        }, input.text);
      }
      const reads = await holdTextReads(page, document.id);
      await deleteDocument(stack, document.id);
      await expect
        .poll(async () => (await sockets())[0]?.closedWith, { message: "the page gets 4410" })
        .toBe(DOCUMENT_DELETED_CLOSE_CODE);
      // The hold is what keeps the page's read of the text from landing before the restore: a row
      // whose hold caught no read would check the panel after a sequence it never made.
      await expect
        .poll(reads.held, { message: "the page's read after the 4410 is held here" })
        .toBeGreaterThan(0);
      await expectSavedRow(page, document.id, input.text, input.saved);
      await restoreAnnounced(stack, document);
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

  // SLOW(>=2s): the page goes offline, the document is deleted, and the delete's event has the
  // issue page draw the deleted page in the editor's place.
  test(`safe delete: flush: an input-method composition or a character meets the switch to the deleted-document page and ends in a saved row the panel shows (${input.kind})`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const document = await flushDocument("Flush deleted page notes");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const transport = await documentTransport(page);
      await recordDocumentSockets(page);
      await openWritable(page, document);
      // Offline, with every reconnect held, so no socket of the page meets the delete's 4410: the
      // editor goes only because the issue's read, taken again for the delete's event, no longer
      // holds the document, and the deleted page is drawn in its place.
      transport.hold();
      await transport.sever();
      await caretInANewParagraph(page);
      if (input.kind === "composition") {
        await openComposition(page, document.id, "the switch");
      }
      await deleteDocument(stack, document.id);
      if (input.kind === "character") {
        // Typed in the task in which the delete's event reaches the page: the page reads the
        // issue again from that event and draws the deleted page in the editor's place, so the
        // event is the last input of the page the editor can take before it goes.
        await page.evaluate((text) => {
          window.__typeOnDocumentRemovedEvent = text;
        }, input.text);
      }
      await appendIssueEvent(document.key, "artifact.removed", { artifact: document.artifact });
      await expect(page.getByTestId("deleted-document")).toBeVisible();
      await expect(documentEditor(page)).toHaveCount(0);
      if (input.kind === "character") {
        expect(
          await page.evaluate(() => window.__typeOnDocumentRemovedEvent),
          "the character was typed as the delete's event reached the page"
        ).toBeUndefined();
      }
      await expectSavedRow(page, document.id, input.text, input.saved);
      await expect(
        entryWith(keptEditsPanel(page), input.text),
        "the panel shows the saved row"
      ).toBeVisible();
    } finally {
      await alice.close();
    }
  });
}

/** What the refused-save row types, as one run of keys: one entry of the input not saved. */
const REFUSED = "Refused by the store.";

declare global {
  interface Window {
    /** Each text a status of the page showed that says edits are saved in this browser, from the
     *  moment `__watchSavedClaims` is set. */
    __savedClaims?: string[];
    __watchSavedClaims?: boolean;
    /** While set, each row written to the store of saved edits aborts its transaction, and
     *  `__refusedWrites` counts it. */
    __refuseEditWrites?: boolean;
    __refusedWrites?: number;
  }
}

// SLOW(>=2s): IndexedDB refuses each write of a saved edit, the page types, and the document is
// deleted.
test("safe delete: flush: refused save: input IndexedDB refuses meets a 4410 close, shows as not saved and never as saved, and Copy text returns it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const notes = await flushDocument("Flush refused notes");
  const alice = await asUser(browser, "alice", {
    permissions: ["clipboard-read", "clipboard-write"],
  });
  try {
    const page = await alice.newPage();
    const sockets = await recordDocumentSockets(page);
    // Every status the page draws is read as it changes, so a claim that lasts one frame counts.
    await page.addInitScript(() => {
      const claims: string[] = [];
      window.__savedClaims = claims;
      new MutationObserver(() => {
        if (window.__watchSavedClaims !== true) return;
        for (const status of document.querySelectorAll('[role="status"]')) {
          for (const said of [status.textContent ?? "", status.getAttribute("aria-label") ?? ""]) {
            if (said.includes("saved in this browser")) claims.push(said);
          }
        }
      }).observe(document, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
    });
    // Chromium 156 answers `Storage.overrideQuotaForOrigin` and then changes neither the quota
    // `navigator.storage.estimate()` reports nor any IndexedDB write, in a Playwright context or a
    // persistent one, so IndexedDB is made to refuse the write here: the transaction of each row
    // the page adds aborts, as a store over its quota fails the commit.
    await refuseEditWritesWhileAsked(page);
    await openWritable(page, notes);
    await caretInANewParagraph(page);
    // The new paragraph is acknowledged before the store refuses, so the store holds no row of
    // the page's and every write from here is the typed text's.
    await expect
      .poll(async () => (await storedRows(page, notes.id)).length, {
        message: "the new paragraph's row is acknowledged",
      })
      .toBe(0);
    // Unsent, so no acknowledgement takes the input out of the page's unsaved input.
    await setPageHooks(page, {
      __dispatchHoldSocketSends: true,
      __refuseEditWrites: true,
      __watchSavedClaims: true,
    });
    await page.keyboard.type(REFUSED);
    await expect(documentEditor(page)).toContainText(REFUSED);
    await deleteDocument(stack, notes.id);
    await expect
      .poll(async () => (await sockets())[0]?.closedWith, { message: "the page gets 4410" })
      .toBe(DOCUMENT_DELETED_CLOSE_CODE);
    expect(
      await page.evaluate(() => window.__refusedWrites ?? 0),
      "IndexedDB refused the row's write"
    ).toBeGreaterThan(0);
    expect(
      insertedText(await storedRows(page, notes.id)),
      "the row's write was refused"
    ).not.toContain(REFUSED);
    const notSaved = page.getByRole("region", { name: "Edits not saved" });
    await expect(notSaved, "the page shows the input as not saved").toContainText(REFUSED);
    await notSaved.getByRole("button", { name: "Copy text" }).click();
    await expect
      .poll(() => page.evaluate(() => navigator.clipboard.readText()), {
        message: "Copy text returns the typed text",
      })
      .toBe(REFUSED);
    expect(
      await page.evaluate(() => window.__savedClaims ?? []),
      "the page never showed the input as saved"
    ).toEqual([]);
    await expect(entryWith(keptEditsPanel(page), REFUSED)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

/** Has every read of this build's live builds answer one build the page does not run, from before
 *  the page loads: a route added to a page that has already loaded answers no read it made first,
 *  and this page reads them as it starts. */
async function serveNextBuild(page: Page): Promise<void> {
  await page.route("**/api/v1/dashboard/builds", (route) =>
    route.fulfill({ json: { live: ["/assets/index-next.js"], serving: "/assets/index-next.js" } })
  );
}

/** Has the page check its build and offer its Reload (`deploymentChanged`, on a focus), with
 *  `serveNextBuild` already answering the read. */
async function offerReload(page: Page): Promise<void> {
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(page.getByRole("status", { name: "A new version is available" })).toBeVisible();
}

for (const input of INPUTS) {
  // SLOW(>=2s): the page offers its Reload, and the press reloads it once the store answers.
  test(`safe delete: flush: Reload button: an input-method composition or a character typed in the press's task is in the document or a saved row after the reload (${input.kind})`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    const notes = await flushDocument("Flush Reload button notes");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await serveNextBuild(page);
      await logUnloadInput(page);
      await openWritable(page, notes);
      await caretInANewParagraph(page);
      await setPageHooks(page, {
        __dispatchAbortPagehideWrite: true,
        __dispatchHoldSocketSends: true,
        __dispatchUnloadFallbackOff: true,
      });
      await offerReload(page);
      if (input.kind === "composition") await openComposition(page, notes.id, "the press");
      const reloaded = page.waitForEvent("load");
      // One script, so one task: the character goes in and the button's handler runs before the
      // editor's observer can read it, and a press from a script leaves the editor focused and a
      // composition open.
      await page.evaluate(
        ({ input, selector }) => {
          if (input.type !== undefined) document.execCommand("insertText", false, input.type);
          window.__logInput?.({
            at: "the Reload press",
            shown: document.querySelector(selector)?.textContent?.includes(input.shows) ?? false,
            shows: input.shows,
            typed: input.type ?? "",
          });
          const reload = Array.from(
            document.querySelectorAll<HTMLButtonElement>(
              'section[aria-label="A new version is available"] button'
            )
          ).find((button) => button.textContent === "Reload");
          reload?.click();
        },
        { input: { shows: input.text, type: input.type }, selector: EDITOR_SELECTOR }
      );
      await reloaded;
      await expectLoggedShown(page, input.text);
      expect(await keptWithin(page, notes.id, input.text), KEPT).toBe(true);
    } finally {
      await alice.close();
    }
  });
}

declare global {
  interface Window {
    /** While set, each transaction that adds a row to the store of saved edits stays open, so
     *  the row is not committed until the flag is cleared (`holdEditWrites`). */
    __holdEditWrites?: boolean;
  }
}

/** Keeps each write of a row to `page`'s store of saved edits from committing while
 *  `window.__holdEditWrites` is set: the transaction that adds the row asks the store for its
 *  count again each time the last ask answers, so it holds a request until the flag is cleared,
 *  and then commits. A page that goes while the flag is set loses the row with the transaction. */
async function holdEditWrites(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const add = IDBObjectStore.prototype.add;
    IDBObjectStore.prototype.add = function (this: IDBObjectStore, value, key) {
      const request = add.call(this, value, key);
      if (this.name === "edits" && window.__holdEditWrites === true) {
        const hold = (): void => {
          if (window.__holdEditWrites === true) this.count().onsuccess = hold;
        };
        request.addEventListener("success", hold);
      }
      return request;
    };
  });
}

/** The text the chunk-failure row types while the store's write of it is held. */
const CHUNK_FAILURE_TEXT = " typed before a chunk failed";

// A script or stylesheet of this build that fails to download once the app runs is the bundle's
// to answer (`installChunkFailureRecovery`): it reloads only once the open documents' input is a
// saved row, as every reload the page starts does. `web/index.html`'s inline script sees such a
// failure first, and hands it over rather than reload at once. The row holds the store's write of
// the typed text, so only a reload that waits for the save keeps it: nothing is sent, the write
// the page starts in `pagehide` aborts, and no `localStorage` copy is written.
// SLOW(>=2s): the write is held a second before the page may reload.
test("safe delete: flush: chunk failure: a chunk that fails to download while the page holds unsaved input reloads only once the input is a saved row", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const notes = await flushDocument("Flush chunk failure notes");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await holdEditWrites(page);
    await openWritable(page, notes);
    await caretInANewParagraph(page);
    // The new paragraph is acknowledged before the hold, so every held write is the typed text's.
    await expect
      .poll(async () => (await storedRows(page, notes.id)).length, {
        message: "the new paragraph's row is acknowledged",
      })
      .toBe(0);
    await setPageHooks(page, {
      __dispatchAbortPagehideWrite: true,
      __dispatchHoldSocketSends: true,
      __dispatchUnloadFallbackOff: true,
      __holdEditWrites: true,
    });
    await page.keyboard.type(CHUNK_FAILURE_TEXT);
    await expect(documentEditor(page)).toContainText(CHUNK_FAILURE_TEXT.trim());
    // The page's own navigations, counted as each is asked for rather than as its load ends: a
    // reload the page took but whose load a loaded machine has not finished is a reload all the
    // same, and a row that counted `load` events would read it as none.
    let navigations = 0;
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations += 1;
    });
    const reloaded = page.waitForEvent("load");
    // A modulepreload of an asset this build's server never had: the browser fails it as it fails
    // a chunk of a build a deploy replaced.
    // The window of a second in which nothing may reload opens once the failure has reached the
    // page, not when the row asks for it: the server's answer for the asset is what the page's
    // handlers read, and under load it can come after a second.
    const failed = page.waitForResponse((response) => /\/assets\/replaced-/u.test(response.url()));
    await page.evaluate(() => {
      const link = document.createElement("link");
      link.rel = "modulepreload";
      link.href = `/assets/replaced-${Date.now()}.js`;
      document.head.append(link);
    });
    await failed;
    // While the save is held the page must not reload. A reload that skips the save follows the
    // failed preload within milliseconds, and the held save keeps it back for up to 5 s, so a
    // second with no load shows the page waiting for the save, not a reload still on its way.
    await sleep(1_000);
    expect(navigations, "the page asks for no navigation while the save is held").toBe(0);
    await page.evaluate(() => {
      window.__holdEditWrites = false;
    });
    await reloaded;
    expect(navigations, "the save settled, and the page reloaded once").toBe(1);
    // The reload the recovery took counts against the tab's budget of three in five minutes.
    expect(await tabReloads(page), "the tab recorded the reload").toHaveLength(1);
    expect(await keptWithin(page, notes.id, CHUNK_FAILURE_TEXT.trim()), KEPT).toBe(true);
  } finally {
    await alice.close();
  }
});

// The control of the row above: the same failure on a page whose input is already a saved row
// reloads at once. A hand-off that swallowed the failure, or reloaded only after its bound, would
// pass the row above and fail here.
test("safe delete: flush: chunk failure: a chunk that fails to download while the page's input is saved reloads at once", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const notes = await flushDocument("Flush chunk failure control notes");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openWritable(page, notes);
    // The navigation the reload asks for, not the load that ends it: the row reads what the page
    // decided, which a loaded machine's slow load cannot hide.
    const reloading = page.waitForRequest(
      (request) => request.isNavigationRequest() && request.frame() === page.mainFrame(),
      // Under the page's own bound for the save (`SAVE_BOUND_MS`), so a hand-off that waited that
      // bound out and only then reloaded fails this row. The navigation starts milliseconds after
      // `location.reload()`, so this waits on no page load.
      { timeout: SAVE_BOUND_MS - 1_000 }
    );
    await page.evaluate(() => {
      const link = document.createElement("link");
      link.rel = "modulepreload";
      link.href = `/assets/replaced-${Date.now()}.js`;
      document.head.append(link);
    });
    await reloading;
  } finally {
    await alice.close();
  }
});

/** Has each IndexedDB write of a row `page` adds abort while `window.__refuseEditWrites` is set,
 *  as a store over its quota fails the commit, and counts each in `window.__refusedWrites`.
 *  Chromium 156 answers `Storage.overrideQuotaForOrigin` and then changes neither the quota
 *  `navigator.storage.estimate()` reports nor any IndexedDB write, in a Playwright context or a
 *  persistent one, so the refusal is made here. */
async function refuseEditWritesWhileAsked(page: Page): Promise<void> {
  await page.addInitScript(() => {
    for (const write of ["add", "put"] as const) {
      const original = IDBObjectStore.prototype[write];
      IDBObjectStore.prototype[write] = function (this: IDBObjectStore, value, key) {
        const request = original.call(this, value, key);
        if (this.name === "edits" && window.__refuseEditWrites === true) {
          this.transaction.abort();
          window.__refusedWrites = (window.__refusedWrites ?? 0) + 1;
        }
        return request;
      };
    }
  });
}

/** A page of another site, which the browser asks no server for: the row answers it itself. */
const ANOTHER_SITE = "http://another-site.test/";

/** How a row leaves the document's page and comes back to it: answers the page that shows it
 *  again, the same tab or a new one. */
const UNLOADS = [
  {
    kind: "browser reload",
    leave: async (page: Page): Promise<Page> => {
      await page.reload();
      return page;
    },
  },
  {
    kind: "navigation to another site and back",
    leave: async (page: Page): Promise<Page> => {
      await page.route(`${ANOTHER_SITE}**`, (route) =>
        route.fulfill({ body: "<p>Another site.</p>", contentType: "text/html" })
      );
      await page.goto(ANOTHER_SITE);
      await page.goBack();
      return page;
    },
  },
  {
    kind: "tab close and a new tab",
    leave: async (page: Page, document: SavedEditDocument): Promise<Page> => {
      const context = page.context();
      await page.close();
      const next = await context.newPage();
      await next.goto(document.path);
      return next;
    },
  },
] as const;

for (const unload of UNLOADS) {
  for (const input of INPUTS) {
    // SLOW(>=2s): the page goes with input it has not sent and comes back, and its next load
    // moves the input it kept as it went and sends it.
    test(`safe delete: flush: ${unload.kind}: an input-method composition or a character typed as the page goes is in the document or a saved row after it (${input.kind})`, async ({
      browser,
    }) => {
      test.setTimeout(120_000);
      const document = await flushDocument("Flush unload notes");
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        await logUnloadInput(page);
        await openWritable(page, document);
        await caretInANewParagraph(page);
        // Unsent, so only what the page keeps as it goes, its `pagehide` write and its
        // `localStorage` copy, both on as the build ships, can bring the input to its next load.
        await setPageHooks(page, { __dispatchHoldSocketSends: true });
        if (input.kind === "composition") {
          await openComposition(page, document.id, `the ${unload.kind}`);
        }
        // A character is typed in the unload's own `pagehide` task, before the page's listener
        // runs: the last moment a key reaches a page that goes.
        await page.evaluate(
          (input) => {
            window.__unloadInput = input;
          },
          { shows: input.text, type: input.type }
        );
        const shown = await unload.leave(page, document);
        await expectLoggedShown(shown, input.text);
        expect(await keptWithin(shown, document.id, input.text), KEPT).toBe(true);
      } finally {
        await alice.close();
      }
    });
  }
}

/** The character the unload-commit row types after the page's `pagehide` listener, and the one it
 *  types before it to read whether the build writes the `localStorage` copy. */
const PAGEHIDE_WRITE = "Щ";
const COPIED = "Ю";

/** The page hooks of the unload-commit row's two reloads: the first reads whether the IndexedDB
 *  write a page starts in `pagehide` commits, with the `localStorage` copy off; the second, as the
 *  build ships, whether the page writes that copy. */
const MEASURED_WRITE_HOOKS: PageHooks = { __dispatchUnloadFallbackOff: true };
const SHIPPED_HOOKS: PageHooks = {};

/** The `localStorage` key that counts each write of a saved edit a page starts once its
 *  `pagehide` has begun. */
const PAGEHIDE_WRITES_KEY = "e2e.pagehide-edit-writes";

// SLOW(>=2s): the page reloads twice with input it has not sent, and the first reload's write is
// read for up to KEPT_WAIT_MS.
test("safe delete: flush: unload commit: the run records whether Chromium commits a row's write the page starts in pagehide, and the page writes its localStorage copy as the build ships", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const document = await flushDocument("Flush unload commit notes");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await logUnloadInput(page);
    // Counted in `localStorage` in the task of each write, so the next load reads whether the
    // page started a write for what `afterPagehide` typed: a write that never started commits
    // nothing either.
    await page.addInitScript((key) => {
      for (const write of ["add", "put"] as const) {
        const original = IDBObjectStore.prototype[write];
        IDBObjectStore.prototype[write] = function (this: IDBObjectStore, value, at) {
          if (window.__typedAfterPagehide === true && this.name === "edits") {
            localStorage.setItem(key, String(Number(localStorage.getItem(key) ?? 0) + 1));
          }
          return original.call(this, value, at);
        };
      }
    }, PAGEHIDE_WRITES_KEY);
    await openWritable(page, document);
    await caretInANewParagraph(page);
    await setPageHooks(page, { __dispatchHoldSocketSends: true, ...MEASURED_WRITE_HOOKS });
    // Typed after the page's listener, so the write starts in `pagehide` while the page is
    // marked as hiding, the write `__dispatchAbortPagehideWrite` aborts, and no flush or copy of
    // the page's listener reaches it.
    await afterPagehide(page, document.id, PAGEHIDE_WRITE);
    await page.reload();
    await expectLoggedShown(page, PAGEHIDE_WRITE);
    expect(
      Number(await page.evaluate((key) => localStorage.getItem(key) ?? 0, PAGEHIDE_WRITES_KEY)),
      "the page started a row's write in pagehide"
    ).toBeGreaterThan(0);
    // The socket sent nothing and the copy was off, so the character can be in the document or
    // a row only through the IndexedDB write the page started in `pagehide`.
    const committed = await keptWithin(page, document.id, PAGEHIDE_WRITE);
    test.info().annotations.push({
      description: committed ? "yes" : "no",
      type: "Chromium committed the IndexedDB write the page started in pagehide",
    });

    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    await caretInANewParagraph(page);
    await setPageHooks(page, { __dispatchHoldSocketSends: true, ...SHIPPED_HOOKS });
    await page.evaluate((text) => {
      window.__unloadInput = { shows: text, type: text };
    }, COPIED);
    await afterPagehide(page, document.id);
    await page.reload();
    await expectLoggedShown(page, COPIED);
    const copies = (await inputLog(page)).find(
      (entry) => entry.fallbackKeys !== undefined && entry.typed === ""
    );
    const fallbackOn = (copies?.fallbackKeys ?? 0) > 0;
    test.info().annotations.push({
      description: `${fallbackOn ? "yes" : "no"}: ${copies?.fallbackKeys ?? 0} keys naming the document written in pagehide`,
      type: "the page writes the localStorage copy as the build ships",
    });
    expect(committed || fallbackOn, "the write is in IndexedDB, or the fallback is on").toBe(true);
    expect(await keptWithin(page, document.id, COPIED), KEPT).toBe(true);
  } finally {
    await alice.close();
  }
});

/** The text a row types in the tab that goes, one paragraph each. */
const KEPT_TEXT = ["kept one", "kept two", "kept three"];

// SLOW(>=2s): the going tab keeps its input in `localStorage` alone, and the reload of it and a
// second tab of the same document load together and both move that input into the store, which
// Dispatch holds for 45 s so the moved rows stay to be counted.
// Two tabs that load at once both list the input the going page kept. Each edit is the person's
// one edit: the store holds it once, whichever tab moves it, and the document holds it once
// (`@legion/proof-editor/unload-fallback`'s `moveUnloadFallback`).
test("safe delete: flush: two tabs of one document that load together with kept input store each edit once", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const document = await flushDocument("Flush two tabs notes");
  const alice = await asUser(browser, "alice");
  // When the row's store hold ends; 0 until it holds one.
  let heldUntil = 0;
  try {
    const going = await alice.newPage();
    await refuseEditWritesWhileAsked(going);
    await openWritable(going, document);
    await placeCaretAtEnd(documentEditor(going));
    await going.keyboard.press("Enter");
    await expect
      .poll(async () => (await storedRows(going, document.id)).length, {
        message: "the new paragraph is acknowledged",
      })
      .toBe(0);
    // Unsent, the store refuses each write, and the write the page starts in `pagehide` aborts:
    // only the page's `localStorage` copy keeps the input as the page goes.
    await setPageHooks(going, {
      __dispatchAbortPagehideWrite: true,
      __dispatchHoldSocketSends: true,
      __refuseEditWrites: true,
    });
    for (const [index, text] of KEPT_TEXT.entries()) {
      if (index > 0) await going.keyboard.press("Enter");
      await going.keyboard.type(text);
    }
    await expect(documentEditor(going)).toContainText(KEPT_TEXT.at(-1) ?? "");
    await expect
      .poll(() => going.evaluate(() => window.__refusedWrites ?? 0), {
        message: "the store refused the typed edits",
      })
      .toBeGreaterThan(0);

    // The two loads start their code together: the entry chunk of each is held until both asked.
    const entry = await pageAssetPath(
      /<script\b[^>]*\btype="module"[^>]*\bsrc="([^"]+)"/u,
      "module script",
      baseUrl
    );
    const waiting: (() => Promise<void>)[] = [];
    let released = false;
    await alice.route(
      (url) => url.pathname === entry,
      async (route) => {
        if (released) {
          await route.continue();
          return;
        }
        const go = Promise.withResolvers<void>();
        waiting.push(async () => {
          await route.continue();
          go.resolve();
        });
        if (waiting.length >= 2) {
          released = true;
          await Promise.all(waiting.map((release) => release()));
        }
        await go.promise;
      }
    );
    const second = await alice.newPage();
    // Dispatch holds every store of the document's edits from here, so the rows the two tabs move
    // and send are not acknowledged, and stay in the store to be counted, until it ends.
    const holdMs = 45_000;
    await holdPersistence(document.id, holdMs);
    const heldAt = Date.now();
    heldUntil = heldAt + holdMs;
    await Promise.all([going.reload(), second.goto(document.path)]);
    expect(waiting, "both loads asked for the entry chunk").toHaveLength(2);
    // Both loads have moved the kept input once the origin's `localStorage` holds none of it.
    await expect
      .poll(
        () =>
          going.evaluate(
            () =>
              Object.keys(localStorage).filter((key) =>
                key.startsWith("dispatch.pending-edits.unload.v1:")
              ).length
          ),
        { message: "the kept input left localStorage", timeout: 30_000 }
      )
      .toBe(0);
    const rows = await storedRows(going, document.id);
    expect(Date.now() - heldAt, "the rows were counted while Dispatch held the store").toBeLessThan(
      holdMs
    );
    const held = rows.map((row) => Buffer.from(Uint8Array.from(row.update)).toString("hex"));
    expect(
      held.filter((update, index) => held.indexOf(update) !== index),
      "no edit is held twice in the store"
    ).toEqual([]);
    for (const text of KEPT_TEXT) {
      expect(insertedText(rows).split(text).length - 1, `the store holds "${text}" once`).toBe(1);
    }

    // The hold ends: Dispatch stores what the tabs sent, and each tab shows the input once.
    for (const tab of [going, second]) {
      await expect(
        documentEditor(tab),
        "the tab draws its editor once Dispatch can answer"
      ).toContainText(SHOWS, { timeout: holdMs + 60_000 });
    }
    await expect
      .poll(async () => (await storedRows(going, document.id)).length, {
        message: "the rows go once Dispatch stores them",
        timeout: holdMs + 60_000,
      })
      .toBe(0);
    for (const tab of [going, second]) {
      const shown = (await documentEditor(tab).textContent()) ?? "";
      for (const text of KEPT_TEXT) {
        expect(shown.split(text).length - 1, `the editor shows "${text}" once`).toBe(1);
      }
    }
    expect(
      (await storedTree(document.id)).split(KEPT_TEXT[0] ?? "").length - 1,
      "the stored document holds the input once"
    ).toBe(1);
  } finally {
    const left = heldUntil - Date.now();
    if (left > 0) {
      // No request shortens a hold an append already waits out; wait past it so the next row's
      // reset does not meet a held append.
      await sleep(left + 2_000);
    }
    await alice.close();
  }
});
