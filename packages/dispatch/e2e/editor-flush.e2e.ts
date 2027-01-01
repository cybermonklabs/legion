/** @stack real document transport, Chromium's input method over the DevTools protocol, and the
 *  browser's saved edits: input a page holds as its document's socket closes
 *  with 4409 or 4410, as it switches to the deleted-document page, as IndexedDB refuses its
 *  write, and as the page reloads, navigates away or its tab closes, each ending in a saved row,
 *  the document, or input the page shows as not saved */
import { setTimeout as sleep } from "node:timers/promises";

import { SAVE_BOUND_MS } from "../web/src/features/shell/save-before-reload";
import { baseUrl, createIssue, createIssueArtifact, createProject, dashboardOrigin } from "./api";
import { documentEditor, documentTransport, placeCaretAtEnd } from "./editor";
import { serveNextBuild } from "./foot-floats";
import { untilRoutesSeeRequests } from "./held-press";
import {
  answerOf,
  holdDocumentInventory,
  holdPersistence,
  holdTextReads,
  insertedText,
  keptEditsPanel,
  openWritable,
  originPage,
  recordDocumentSockets,
  releasePersistenceHold,
  type SavedEditDocument,
  storedRows,
  storedTree,
} from "./kept-edits";
import {
  type DocumentApi,
  deleteWrittenDocument,
  restoreWrittenDocument,
  setDocumentDeleteFlag,
} from "./safe-delete";
import { pageAssetPath, tabReloads } from "./shell";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const SHOWS = "Written before the input.";

const stack: DocumentApi = { process: "a" };

test.beforeEach(() => setDocumentDeleteFlag(stack.process, "on"));
test.afterEach(() => setDocumentDeleteFlag(stack.process, "off"));

interface FlushDocument extends SavedEditDocument {
  readonly key: string;
}

async function flushDocument(name: string): Promise<FlushDocument> {
  await createProject({ key: "FLUSH", name: "Flushed input" });
  const issue = await createIssue({ project: "FLUSH", title: name });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: `# ${name}\n\n${SHOWS}\n`,
    name,
  });
  return {
    id: artifact.id,
    key: issue.key,
    path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
    shows: SHOWS,
  };
}

function entryWith(panel: Locator, text: string): Locator {
  return panel.getByTestId("kept-edit").filter({ hasText: text });
}

async function caretInANewParagraph(page: Page): Promise<void> {
  await placeCaretAtEnd(documentEditor(page));
  await page.keyboard.press("Enter");
}

type PageHook =
  | "__dispatchAbortPagehideWrite"
  | "__dispatchHoldSocketSends"
  | "__dispatchUnloadFallbackOff"
  | "__holdEditWrites"
  | "__refuseEditWrites"
  | "__watchSavedClaims";

type PageHooks = Readonly<Partial<Record<PageHook, true>>>;

async function setPageHooks(page: Page, flags: PageHooks): Promise<void> {
  await page.evaluate((set) => {
    Object.assign(window, set);
  }, flags);
}

const COMPOSED = "かなの言葉";
const CHARACTER = "Ж";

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

async function expectSavedRow(page: Page, id: string, text: string, message: string) {
  await expect
    .poll(async () => insertedText(await storedRows(page, id)), { message })
    .toContain(text);
}

const KEPT_WAIT_MS = 20_000;

async function keptWithin(page: Page, id: string, text: string): Promise<boolean> {
  for (const deadline = Date.now() + KEPT_WAIT_MS; Date.now() < deadline; await sleep(250)) {
    const rows = await storedRows(page, id);
    if ((await storedTree(id)).includes(text) || insertedText(rows).includes(text)) return true;
  }
  return false;
}

const KEPT = "every typed character is in the document or a saved row";

interface LoggedInput {
  readonly at: string;
  readonly fallbackKeys?: number;
  readonly shown: boolean;
  readonly shows: string;
  readonly typed: string;
}

declare global {
  interface Window {
    __unloadInput?: { readonly shows: string; readonly type?: string | undefined };
    __logInput?: (entry: LoggedInput) => void;
    __typedAfterPagehide?: boolean;
  }
}

const EDITOR_SELECTOR = '[role="textbox"][aria-label="Document editor"]';

const INPUT_LOG_KEY = "e2e.unload-input-log";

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

async function inputLog(page: Page): Promise<LoggedInput[]> {
  return (await originPage(page)).evaluate(
    (key) => JSON.parse(localStorage.getItem(key) ?? "[]"),
    INPUT_LOG_KEY
  );
}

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

async function expectLoggedShown(page: Page, text: string): Promise<void> {
  expect(
    (await inputLog(page)).filter((entry) => entry.shows === text).map((entry) => entry.shown),
    "the input log shows the input in the editor before the unload"
  ).toContain(true);
}

for (const input of INPUTS) {
  // SLOW(>=2s): the page's socket is cut, the stored document is made unreadable, and the reconnect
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
        .toContain(4409);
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
      await setPageHooks(page, { __dispatchHoldSocketSends: true });
      if (input.kind === "composition") await openComposition(page, document.id);
      else {
        await page.evaluate((text) => {
          window.__typeOnDocumentSocketClose = text;
        }, input.text);
      }
      const inventory = await holdDocumentInventory(page, document);
      const reads = await holdTextReads(page, document.id);
      await untilRoutesSeeRequests(page);
      await deleteWrittenDocument(stack, document.id);
      await expect
        .poll(async () => (await sockets())[0]?.closedWith, { message: "the page gets 4410" })
        .toBe(4410);
      await expect
        .poll(reads.held, { message: "the page's read after the 4410 is held here" })
        .toBeGreaterThan(0);
      await expectSavedRow(page, document.id, input.text, input.saved);
      await restoreWrittenDocument(stack, document.id);
      await reads.release();
      await inventory.release();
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
      transport.hold();
      await transport.sever();
      await caretInANewParagraph(page);
      if (input.kind === "composition") {
        await openComposition(page, document.id, "the switch");
      }
      if (input.kind === "character") {
        await page.evaluate((text) => {
          window.__typeOnDocumentRemovedEvent = text;
        }, input.text);
      }
      await deleteWrittenDocument(stack, document.id);
      await expect(page.getByTestId("deleted-document")).toBeVisible();
      await expect(documentEditor(page)).toHaveCount(0);
      const text = await page.request.get(`/api/v1/artifacts/${document.id}/text`);
      expect((await answerOf(text)).code, "the deleted document's text read").toBe(
        "410 ARTIFACT_DELETED"
      );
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

const REFUSED = "Refused by the store.";

declare global {
  interface Window {
    __savedClaims?: string[];
    __watchSavedClaims?: boolean;
    __refuseEditWrites?: boolean;
    __refusedWrites?: number;
  }
}

// SLOW(>=2s): IndexedDB refuses each write of a saved edit, the page types, and the document is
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
    await refuseEditWritesWhileAsked(page);
    await openWritable(page, notes);
    await caretInANewParagraph(page);
    await expect
      .poll(async () => (await storedRows(page, notes.id)).length, {
        message: "the new paragraph's row is acknowledged",
      })
      .toBe(0);
    await setPageHooks(page, {
      __dispatchHoldSocketSends: true,
      __refuseEditWrites: true,
      __watchSavedClaims: true,
    });
    await page.keyboard.type(REFUSED);
    await expect(documentEditor(page)).toContainText(REFUSED);
    const inventory = await holdDocumentInventory(page, notes);
    await deleteWrittenDocument(stack, notes.id);
    await expect
      .poll(async () => (await sockets())[0]?.closedWith, { message: "the page gets 4410" })
      .toBe(4410);
    await inventory.release();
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
    __holdEditWrites?: boolean;
  }
}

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

const CHUNK_FAILURE_TEXT = " typed before a chunk failed";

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
    let navigations = 0;
    page.on("request", (request) => {
      if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations += 1;
    });
    const reloaded = page.waitForEvent("load");
    const failed = page.waitForResponse((response) => /\/assets\/replaced-/u.test(response.url()));
    await page.evaluate(() => {
      const link = document.createElement("link");
      link.rel = "modulepreload";
      link.href = `/assets/replaced-${Date.now()}.js`;
      document.head.append(link);
    });
    await failed;
    await sleep(1_000);
    expect(navigations, "the page asks for no navigation while the save is held").toBe(0);
    await page.evaluate(() => {
      window.__holdEditWrites = false;
    });
    await reloaded;
    expect(navigations, "the save settled, and the page reloaded once").toBe(1);
    expect(await tabReloads(page), "the tab recorded the reload").toHaveLength(1);
    expect(await keptWithin(page, notes.id, CHUNK_FAILURE_TEXT.trim()), KEPT).toBe(true);
  } finally {
    await alice.close();
  }
});

test("safe delete: flush: chunk failure: a chunk that fails to download while the page's input is saved reloads at once", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const notes = await flushDocument("Flush chunk failure control notes");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openWritable(page, notes);
    const reloading = page.waitForRequest(
      (request) => request.isNavigationRequest() && request.frame() === page.mainFrame(),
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

const ANOTHER_SITE = "http://another-site.test/";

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
        await setPageHooks(page, { __dispatchHoldSocketSends: true });
        if (input.kind === "composition") {
          await openComposition(page, document.id, `the ${unload.kind}`);
        }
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

const PAGEHIDE_WRITE = "Щ";
const COPIED = "Ю";

const MEASURED_WRITE_HOOKS: PageHooks = { __dispatchUnloadFallbackOff: true };
const SHIPPED_HOOKS: PageHooks = {};

const PAGEHIDE_WRITES_KEY = "e2e.pagehide-edit-writes";

// SLOW(>=2s): the page reloads twice with input it has not sent, and the first reload's write is
test("safe delete: flush: unload commit: the run records whether Chromium commits a row's write the page starts in pagehide, and the page writes its localStorage copy as the build ships", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const document = await flushDocument("Flush unload commit notes");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await logUnloadInput(page);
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
    await afterPagehide(page, document.id, PAGEHIDE_WRITE);
    await page.reload();
    await expectLoggedShown(page, PAGEHIDE_WRITE);
    expect(
      Number(await page.evaluate((key) => localStorage.getItem(key) ?? 0, PAGEHIDE_WRITES_KEY)),
      "the page started a row's write in pagehide"
    ).toBeGreaterThan(0);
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

const KEPT_TEXT = ["kept one", "kept two", "kept three"];

// SLOW(>=2s): the going tab keeps its input in `localStorage` alone, and the reload of it and a
test("safe delete: flush: two tabs of one document that load together with kept input store each edit once", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const document = await flushDocument("Flush two tabs notes");
  const alice = await asUser(browser, "alice");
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
    const readSockets = [await recordDocumentSockets(going), await recordDocumentSockets(second)];
    const socketPath = `/ws/doc/${document.id}`;
    const holdMs = 45_000;
    await holdPersistence(document.id, holdMs);
    const heldAt = Date.now();
    try {
      await Promise.all([going.reload(), second.goto(document.path)]);
      expect(waiting, "both loads asked for the entry chunk").toHaveLength(2);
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
      await expect
        .poll(
          async () =>
            await Promise.all(
              readSockets.map(async (read) =>
                (await read()).some(({ url }) => new URL(url, baseUrl).pathname === socketPath)
              )
            ),
          {
            message: "both tabs reach the document socket while Dispatch holds the store",
            timeout: 30_000,
          }
        )
        .toEqual([true, true]);
      const rows = await storedRows(going, document.id);
      expect(
        Date.now() - heldAt,
        "the rows were counted while Dispatch held the store"
      ).toBeLessThan(holdMs);
      const held = rows.map((row) => Buffer.from(Uint8Array.from(row.update)).toString("hex"));
      expect(
        held.filter((update, index) => held.indexOf(update) !== index),
        "no edit is held twice in the store"
      ).toEqual([]);
      for (const text of KEPT_TEXT) {
        expect(insertedText(rows).split(text).length - 1, `the store holds "${text}" once`).toBe(1);
      }
      await expect
        .poll(
          async () => {
            const sockets = (await Promise.all(readSockets.map((read) => read()))).flat();
            return sockets.some(
              ({ url, sentUpdates }) =>
                new URL(url, baseUrl).pathname === socketPath &&
                sentUpdates.some((update) => held.includes(update))
            );
          },
          { message: "an adopted edit is sent to the held room", timeout: 30_000 }
        )
        .toBe(true);
      expect(Date.now() - heldAt, "replay began while Dispatch held the store").toBeLessThan(
        holdMs
      );
    } finally {
      await releasePersistenceHold(document.id);
    }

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
    await alice.close();
  }
});
