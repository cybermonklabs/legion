/** @stack real document transport, the browser's saved edits and a person's rebuild of a document
 *  whose stored history no longer loads: the document holds its text once when pages of the old
 *  history connect again, their unsent edits stay in the browser's list, a page opened after the
 *  rebuild edits as before, and the page names the saved version a rebuild started from */
import { setTimeout as sleep } from "node:timers/promises";

import {
  DOCUMENT_REBUILT_CLOSE_REASON,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
} from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";
import type { JSHandle } from "@playwright/test";

import {
  createProject,
  createProjectDocument,
  editArtifact,
  getArtifactText,
  getInbox,
  latestVersion,
  quiesceDocuments,
} from "./api";
import { carriesClocks } from "./document-frames";
import {
  connectedDot,
  type DocumentTransport,
  documentEditor,
  documentTexts,
  documentTransport,
  editorMemory,
  installEditorHandles,
  placeCaret,
  typeAtEnd,
} from "./editor";
import { nextFrames } from "./frames";
import { inboxPane, selectRow } from "./inbox-pane";
import {
  keptEditEntry,
  keptEditsPanel,
  keptKey,
  openedOffline,
  openKeptEditsFromInbox,
  openWritable,
  type SavedEditDocument,
  SHOWS,
  type StoredEditRow,
  savedEditDocument,
  seedRows,
  storedDocument,
  storedTree,
} from "./kept-edits";
import { sql } from "./psql";
import { newestVersionMarkdown } from "./safe-delete";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

const WATCH_MS = 3000;

const HISTORIES = ["its one update", "the second of its updates"] as const;
type Broken = (typeof HISTORIES)[number];

async function editTwice(id: string, heading: string): Promise<void> {
  for (const [find, words] of [
    [heading, `${heading}, once`],
    [`${heading}, once`, `${heading}, twice`],
  ] as const) {
    await editArtifact(id, { ops: [{ find, op: "replace", with: words }] }, { login: "alice" });
  }
  await expect
    .poll(() => newestVersionMarkdown(id), { message: "the second edit is in a saved version" })
    .toContain(`${heading}, twice`);
}

async function breakHistory(id: string, broken: Broken): Promise<void> {
  await quiesceDocuments();
  await sql(`delete from doc_settlements_pending where artifact_id = '${id}'`);
  if (broken === "its one update") {
    await sql(
      `delete from doc_updates where artifact_id = '${id}' and version <
         (select max(version) from doc_updates where artifact_id = '${id}')`,
      `update doc_updates set update = '\\xff'::bytea where artifact_id = '${id}'`
    );
    return;
  }
  const updates = await sql(`select count(*) from doc_updates where artifact_id = '${id}'`);
  expect(Number(updates), "the stored updates before the second breaks").toBeGreaterThanOrEqual(3);
  await sql(
    `update doc_updates set update = '\\xff'::bytea where artifact_id = '${id}' and version =
       (select version from doc_updates where artifact_id = '${id}' order by version offset 1 limit 1)`
  );
}

async function rebuild(page: Page, id: string): Promise<void> {
  const origin = new URL(page.url()).origin;
  const rebuilt = await page.request.post(`${origin}/api/v2/artifacts/${id}/rebuilds`, {
    data: {},
    headers: { "Content-Type": "application/json", Origin: origin },
  });
  expect(rebuilt.status(), await rebuilt.text()).toBe(200);
}

function rebuiltCloses(transport: DocumentTransport) {
  return transport
    .closes()
    .filter((close) => close.by === "server" && close.reason === DOCUMENT_REBUILT_CLOSE_REASON);
}

async function dialsAgain(transport: DocumentTransport): Promise<number> {
  const closed = Math.max(-1, ...transport.closes().map((close) => close.socket));
  let socket: number | undefined;
  await expect
    .poll(
      () => {
        socket = transport.clientFrames().find((frame) => frame.socket > closed)?.socket;
        return socket !== undefined;
      },
      { message: `the page dials again after socket ${closed}`, timeout: 15_000 }
    )
    .toBe(true);
  if (socket === undefined) throw new Error("the page dialed no socket");
  return socket;
}

function times(text: string): number {
  return text.split(SHOWS).length - 1;
}

async function shownTimes(page: Page): Promise<number> {
  const [text = ""] = await documentTexts(documentEditor(page));
  return times(text);
}

async function textTimes(id: string, pages: readonly Page[]) {
  return {
    markdown: times((await getArtifactText(id)).markdown),
    pages: await Promise.all(pages.map(shownTimes)),
    stored: times(await storedTree(id)),
  };
}

interface OldPage {
  readonly editor: JSHandle<Element>;
  readonly transport: DocumentTransport;
}

async function oldPage(page: Page, transport: DocumentTransport): Promise<OldPage> {
  return { editor: await documentEditor(page).evaluateHandle((dom): Element => dom), transport };
}

async function textStandsOnce(
  id: string,
  pages: readonly Page[],
  old: readonly OldPage[]
): Promise<void> {
  await expect
    .poll(
      async () => {
        const gone = await Promise.all(
          old.map(({ editor }) => editor.evaluate((dom) => !dom.isConnected))
        );
        const { markdown, pages: shown, stored } = await textTimes(id, pages);
        const counts = [markdown, stored, ...shown];
        return (
          counts.some((count) => count > 1) ||
          (gone.every(Boolean) &&
            counts.every((count) => count === 1) &&
            old.every(({ transport }) => rebuiltCloses(transport).length > 0) &&
            (await Promise.all(pages.map((page) => connectedDot(page).isVisible()))).every(Boolean))
        );
      },
      { message: "the pages of the old history connect again", timeout: 30_000 }
    )
    .toBe(true);
  for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
    expect(
      await textTimes(id, pages),
      "how often the document's text stands on the server and on each page"
    ).toEqual({ markdown: 1, pages: pages.map(() => 1), stored: 1 });
    await sleep(250);
  }
  for (const { transport } of old) {
    expect(rebuiltCloses(transport), "the server closed the open page as rebuilt").toHaveLength(1);
  }
}

function wholeCopy(id: string, document: Y.Doc, words: string): StoredEditRow {
  const fragment = document.getXmlFragment("prosemirror");
  document.transact(() => {
    const paragraph = new Y.XmlElement("paragraph");
    fragment.insert(fragment.length, [paragraph]);
    const text = new Y.XmlText();
    paragraph.insert(0, [text]);
    text.insert(0, words);
  });
  return {
    artifactId: keptKey(id),
    at: Date.now(),
    clientId: document.clientID,
    kind: "recovery",
    login: "alice",
    seq: 1,
    update: [...Y.encodeStateAsUpdate(document)],
  };
}

for (const broken of HISTORIES) {
  // SLOW(>=2s): four pages hold a document whose history breaks, and connect again after its rebuild
  test(`a document rebuilt after ${broken} broke holds its text once when four pages of the old history connect again`, async ({
    browser,
  }) => {
    const document = await savedEditDocument("Rebuilt notes");
    if (broken === "the second of its updates") await editTwice(document.id, "Rebuilt notes");
    const unsentText = "Typed and not sent.";
    const reloadedText = "Typed before the reload.";
    const copiedText = "Typed before the refusal.";
    const alice = await asUser(browser, "alice");
    try {
      const idle = await openedOffline(alice, document);
      const unsent = await openedOffline(alice, document);
      const reloaded = await openedOffline(alice, document);
      const copied = await openedOffline(alice, document);
      await unsent.type(unsentText);
      await reloaded.type(reloadedText);
      await seedRows(copied.page, [
        wholeCopy(document.id, await storedDocument(document.id), copiedText),
      ]);
      for (const { transport } of [idle, unsent]) await dialsAgain(transport);

      await breakHistory(document.id, broken);
      for (const { page } of [reloaded, copied]) {
        await page.reload();
        await expect(page.getByRole("button", { name: /^Rebuild/u })).toBeVisible();
      }
      const old = [idle, unsent, reloaded, copied];
      const pages = old.map(({ page }) => page);
      const loadTimes = () =>
        Promise.all(pages.map((page) => page.evaluate(() => performance.timeOrigin)));
      const loaded = await loadTimes();
      const opened = await Promise.all(
        [idle, unsent].map(({ page, transport }) => oldPage(page, transport))
      );

      await rebuild(idle.page, document.id);
      for (const { transport } of old) await transport.release();
      for (const { page } of [reloaded, copied]) {
        expect(
          await page.evaluate(() => {
            const { visibilityState } = window.document;
            window.dispatchEvent(new Event("focus"));
            return visibilityState;
          }),
          "the page was already visible when its window gained the focus"
        ).toBe("visible");
      }
      await textStandsOnce(document.id, pages, opened);

      const after = "Written after the rebuild.";
      await editArtifact(
        document.id,
        { ops: [{ find: SHOWS, op: "replace", with: `${SHOWS} ${after}` }] },
        { login: "alice" }
      );
      for (const page of pages) await expect(documentEditor(page)).toContainText(after);
      expect(await loadTimes(), "no page loaded again").toEqual(loaded);

      const { markdown } = await getArtifactText(document.id);
      for (const text of [unsentText, reloadedText, copiedText]) {
        expect(markdown).not.toContain(text);
      }
      const list = await openKeptEditsFromInbox(await alice.newPage(), document.id);
      await expect(keptEditEntry(list, unsentText)).toBeVisible();
      await expect(keptEditEntry(list, reloadedText)).toBeVisible();
      const copy = list.getByTestId("kept-edit").filter({ hasText: copiedText });
      await expect(copy).toHaveCount(1);
      await expect(copy).toContainText("This entry may hold the whole text of the document");
      await expect(copy.getByRole("button", { name: "Discard" })).toBeVisible();
      await expect(copy.getByRole("button", { name: "Apply to this document" })).toHaveCount(0);
    } finally {
      await alice.close();
    }
  });
}

for (const { quote, where } of [
  { quote: SHOWS, where: "at the end of a line" },
  { quote: "Written before", where: "inside a line" },
]) {
  // SLOW(>=2s): a page holds a cursor in a document whose history breaks, and connects again after its rebuild
  test(`a page whose cursor stood ${where} writes no key into the rebuilt document until the person clicks into it`, async ({
    browser,
  }) => {
    const document = await savedEditDocument("Rebuilt under a cursor");
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await installEditorHandles(page);
      const transport = await documentTransport(page);
      await openWritable(page, document);
      await placeCaret(page, "after", quote);
      await expect(documentEditor(page)).toBeFocused();
      transport.hold();
      await transport.sever();
      await breakHistory(document.id, "its one update");
      const opened = await oldPage(page, transport);
      await rebuild(page, document.id);
      await transport.release();
      await textStandsOnce(document.id, [page], [opened]);
      const { markdown } = await getArtifactText(document.id);

      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await nextFrames(page);
      await expect(documentEditor(page)).not.toBeFocused();
      await page.keyboard.type("c2 heldword");
      await expect(
        page.getByRole("status").filter({ hasText: "Click into the text to type on" })
      ).toBeVisible();
      await expect(page.locator("body")).not.toContainText("heldword");
      await expect(page.getByRole("dialog")).toHaveCount(0);
      await expect(
        page.getByRole("button", { name: /^Priority of .* No priority$/u })
      ).toBeVisible();
      expect((await getArtifactText(document.id)).markdown).toBe(markdown);

      await documentEditor(page).getByText(SHOWS).click();
      await page.keyboard.press("End");
      await page.keyboard.type(" Typed on.");
      await expect
        .poll(async () => (await getArtifactText(document.id)).markdown)
        .toBe(markdown.replace(SHOWS, `${SHOWS} Typed on.`));
    } finally {
      await alice.close();
    }
  });
}

async function editsAfterRebuild(
  context: BrowserContext,
  document: SavedEditDocument,
  round: string
): Promise<void> {
  const online = `Typed while connected, ${round}.`;
  const offline = `Typed while away, ${round}.`;
  const page = await context.newPage();
  const transport = await documentTransport(page);
  await openWritable(page, document);
  const stored = () => storedTree(document.id);
  if (document.shows === "") {
    await documentEditor(page).click();
    await page.keyboard.type(online);
  } else {
    await typeAtEnd(page, online);
  }
  await expect.poll(stored).toContain(online);
  transport.hold();
  await transport.sever();
  await typeAtEnd(page, offline);
  await transport.release();
  await expect.poll(stored, { timeout: 15_000 }).toContain(offline);
  await expect(connectedDot(page)).toBeVisible();
  expect(
    transport.closes().filter((close) => close.by === "server"),
    `the server closed no socket of the page opened after the rebuild, ${round}`
  ).toEqual([]);
  await page.close();
}

// SLOW(>=2s): three pages, each opened after a rebuild, edit connected, go offline, edit and return
test("a page opened after a rebuild edits, goes offline, edits and connects again, also after a second rebuild and where the new text is empty", async ({
  browser,
}) => {
  const document = await savedEditDocument("Fresh notes");
  const empty = {
    ...(await savedEditDocument("Emptied notes", { project: "EMPTIED" })),
    shows: "",
  };
  const alice = await asUser(browser, "alice");
  try {
    const emptied = await alice.newPage();
    await openWritable(emptied, empty);
    await documentEditor(emptied).click();
    await emptied.keyboard.press("ControlOrMeta+a");
    await emptied.keyboard.press("Backspace");
    await expect
      .poll(async () => (await newestVersionMarkdown(empty.id)).trim(), {
        message: "a saved version holds no text",
        timeout: 15_000,
      })
      .toBe("");
    await emptied.goto("/favicon.svg");
    for (const [target, round] of [
      [document, "after one rebuild"],
      [document, "after a second rebuild"],
      [empty, "with no text"],
    ] as const) {
      await breakHistory(target.id, "its one update");
      await rebuild(emptied, target.id);
      await editsAfterRebuild(alice, target, round);
    }
  } finally {
    await alice.close();
  }
});

declare global {
  interface Window {
    __pendingEditsFail?: boolean;
    __pendingEditsRead?: number;
  }
}

async function failPendingEditsLater(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const open = IDBDatabase.prototype.transaction;
    IDBDatabase.prototype.transaction = function (this: IDBDatabase, ...args) {
      if (this.name === "dispatch-pending-edits") {
        if (window.__pendingEditsFail === true) {
          throw new DOMException("the browser's store of edits fails", "UnknownError");
        }
        window.__pendingEditsRead = (window.__pendingEditsRead ?? 0) + 1;
      }
      return open.apply(this, args);
    };
  });
}

async function insertRefusedList(page: Page, words: string): Promise<void> {
  await documentEditor(page).evaluate((dom, words) => {
    const state = window.__dispatchEditorHandles?.get(dom)?.view.state as unknown as
      | Record<string, { doc: Y.Doc; type: Y.XmlFragment } | undefined>
      | undefined;
    const sync = state?.["y-sync$"];
    const paragraph = sync?.type
      .toArray()
      .find((node) => (node as Y.XmlElement).nodeName === "paragraph") as Y.XmlElement | undefined;
    const text = paragraph?.get(0) as Y.XmlText | undefined;
    if (sync === undefined || paragraph === undefined || text === undefined) {
      throw new Error("the document holds no paragraph with text");
    }
    const Element = paragraph.constructor as new (name: string) => Y.XmlElement;
    const Text = text.constructor as new () => Y.XmlText;
    sync.doc.transact(() => {
      const list = new Element("bullet_list");
      paragraph.insert(paragraph.length, [list]);
      const item = new Element("list_item");
      list.insert(0, [item]);
      const line = new Element("paragraph");
      item.insert(0, [line]);
      const listed = new Text();
      line.insert(0, [listed]);
      listed.insert(0, words);
    });
  }, words);
}

// SLOW(>=2s): a page whose store fails sends two edits, is refused, and connects after a rebuild
test("a copy of the old document that only the tab's memory holds is set aside after a rebuild, unsaved", async ({
  browser,
}) => {
  const document = await savedEditDocument("Memory notes");
  const taken = "Typed and good.";
  const refused = "A list in a paragraph.";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await installEditorHandles(page);
    await failPendingEditsLater(page);
    const transport = await documentTransport(page, { holding: true });
    await page.goto(document.path);
    await expect
      .poll(() => page.evaluate(() => window.__pendingEditsRead ?? 0), {
        message: "the page read its store of edits while the document loaded",
      })
      .toBeGreaterThan(0);
    await page.evaluate(() => {
      window.__pendingEditsFail = true;
    });
    await transport.release();
    await expect(documentEditor(page)).toContainText(SHOWS);
    await expect(connectedDot(page)).toBeVisible();
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
    const loaded = await page.evaluate(() => performance.timeOrigin);

    transport.holdClientFrames((frame) => frame.sync === "update");
    transport.hold();
    await transport.sever();
    const clocks = async () => {
      const { clientID, state } = await editorMemory(page);
      return { at: state.get(clientID) ?? 0, client: clientID };
    };
    const before = await clocks();
    await typeAtEnd(page, taken);
    const between = await clocks();
    await insertRefusedList(page, refused);
    const after = await clocks();
    const edits = [
      { client: before.client, from: before.at, to: between.at },
      { client: before.client, from: between.at, to: after.at },
    ];
    for (const edit of edits) expect(edit.to).toBeGreaterThan(edit.from);

    const socket = await dialsAgain(transport);
    await transport.release();
    transport.hold();
    await expect
      .poll(() => transport.closes().find((close) => close.socket === socket)?.code, {
        message: "the server refused the message that holds both edits",
        timeout: 15_000,
      })
      .toBe(DOCUMENT_TOO_LARGE_CLOSE_CODE);
    const held = new Set(transport.heldClientFrames().map((frame) => frame.index));
    const sent = transport
      .clientFrames()
      .filter((frame) => frame.socket === socket && !held.has(frame.index))
      .filter((frame) => edits.some((edit) => carriesClocks(frame, edit)));
    expect(
      sent.map((frame) => ({
        edits: edits.map((edit) => carriesClocks(frame, edit)),
        sync: frame.sync,
      })),
      "one message carried both edits"
    ).toEqual([{ edits: [true, true], sync: "step2" }]);
    await dialsAgain(transport);
    expect((await transport.releaseClientFrames()).sent, "no held edit went out").toEqual([]);

    await breakHistory(document.id, "its one update");
    await rebuild(page, document.id);
    await transport.release();
    await expect(connectedDot(page)).toBeVisible({ timeout: 30_000 });
    await textStandsOnce(document.id, [page], []);
    expect(await page.evaluate(() => performance.timeOrigin), "the page did not load again").toBe(
      loaded
    );

    await page.getByTestId("kept-edits-link").click();
    const list = keptEditsPanel(page);
    await expect(
      list.getByRole("heading", { name: "Saved edits that no longer fit this document" })
    ).toBeVisible();
    const entries = list.getByTestId("kept-edit");
    const copy = entries.filter({ hasText: taken });
    const refusal = entries.filter({ hasNotText: taken, hasText: refused });
    for (const entry of [copy, refusal]) {
      await expect(entry).toHaveCount(1);
      await expect(entry).toContainText("This edit is not saved.");
      await expect(entry.getByRole("button", { name: "Discard" })).toBeVisible();
    }
    await expect(copy.getByRole("button", { name: "Apply to this document" })).toHaveCount(0);
    expect((await getArtifactText(document.id)).markdown).not.toContain(taken);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a person rebuilds a document from its saved version on its own page
test("a page names the saved version that a rebuild started from and says that later edits are gone", async ({
  page,
}) => {
  const document = await savedEditDocument("Saved notes");
  await editTwice(document.id, "Saved notes");
  await breakHistory(document.id, "its one update");
  const saved = await latestVersion(document.id);
  expect(saved, "the version that the rebuild starts from").toBeGreaterThan(1);

  page.on("dialog", (dialog) => void dialog.accept());
  await page.goto(document.path);
  await page.getByRole("button", { name: /^Rebuild/u }).click();
  await expect(documentEditor(page)).toContainText(SHOWS);
  await expect(documentEditor(page)).toContainText("Saved notes, twice");
  await expect(
    page.getByText(
      `Dispatch rebuilt this document from version ${saved}, its latest saved version. Any edits made after that version are gone.`
    )
  ).toBeVisible();
});

// SLOW(>=2s): an Inbox pane is refused a document whose history broke and opens the rebuilt one
test("an Inbox pane that fell back to its question while its document could not load shows the rebuilt document when the window gets the focus", async ({
  browser,
}) => {
  const question = "Which window does the replay read?";
  await createProject({ key: "PANE", name: "Pane rebuild" });
  const decision = async (name: string, words: string) => {
    const block = `ask-${name}`;
    const { artifact } = await createProjectDocument("PANE", {
      content: `# Notes\n\n${words}\n\n:::ask{#${block} urgency="med" multiple="false" state="open"}\n${question}\n\n- The last hour\n- The last day\n:::\n`,
      name: `${name}.md`,
    });
    const askId = async () => (await getInbox()).find((row) => row.block_id === block)?.id ?? "";
    await expect.poll(askId, { message: "the Inbox lists the document's question" }).not.toBe("");
    return { askId: await askId(), id: artifact.id };
  };
  const broken = await decision("pane-notes", SHOWS);
  const other = await decision("other-notes", "Another document's text.");
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/?assignee=everyone");
    await selectRow(page, broken.askId);
    await expect(documentEditor(page)).toContainText(SHOWS);
    const loaded = await page.evaluate(() => performance.timeOrigin);
    await selectRow(page, other.askId);
    await expect(documentEditor(page)).toContainText("Another document's text.");

    await breakHistory(broken.id, "its one update");
    await selectRow(page, broken.askId);
    const failure = inboxPane(page)
      .getByRole("alert")
      .filter({ hasText: "Could not open pane-notes.md." });
    await expect(failure).toBeVisible();
    await expect(inboxPane(page)).toContainText(question);
    await expect(documentEditor(page)).toHaveCount(0);

    await rebuild(page, broken.id);
    await expect(failure).toBeVisible();
    await expect(documentEditor(page)).toHaveCount(0);
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));

    await expect(documentEditor(page)).toContainText(SHOWS);
    await expect(failure).toHaveCount(0);
    expect(await shownTimes(page)).toBe(1);
    expect(await page.evaluate(() => performance.timeOrigin), "the page did not load again").toBe(
      loaded
    );
  } finally {
    await alice.close();
  }
});
