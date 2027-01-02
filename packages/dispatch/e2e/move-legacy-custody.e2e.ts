/** @stack real Dispatch document transport and Chromium same-tab reload */
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import { DOCUMENT_REBUILT_CLOSE_REASON } from "@legion/contracts/dispatch-api-limits";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import type { JSHandle } from "@playwright/test";
import { createEncoder, toUint8Array, writeVarString, writeVarUint } from "lib0/encoding";

import type { EditorHandle } from "../web/src/features/doc/editor";

import { baseUrl, createIssue, createProject, editArtifact, getArtifactText } from "./api";
import { type DocumentFrame, documentFrame } from "./document-frames";
import {
  blockId,
  connectedDot,
  documentEditor,
  documentTexts,
  editorMemory,
  installEditorHandles,
  mountedEditorHandle,
  paste,
  placeCaret,
} from "./editor";
import { nextFrames } from "./frames";
import {
  entryChunkOf,
  harnessProcessCount,
  processPinCookie,
  webDistOf,
} from "./harness-processes";
import { harnessSignIn } from "./harness-signin";
import {
  insertedText,
  openWritable,
  type SavedEditDocument,
  type StoredEditRow,
  storedRows,
} from "./kept-edits";
import { stopProcess } from "./process-control";
import { sql } from "./psql";
import { newestVersionMarkdown } from "./safe-delete";
import { type Browser, expect, type Page, test, type WebSocketRoute } from "./test";
import { asUser, signIn } from "./users";
import { artifactLiteral, readStored } from "./witness/shadow";
import { holdDocumentLock, receivedWhileHeld } from "./witness/store-gate";

const NEIGHBOR = "The lantern stays";
const ORIGINAL = " cobalt";
const AFTER_DROP = " ember";
const COMMITTED = "春の灯";
const PASTE_COMPOSITION = "秋の灯";
const PASTED = " saffron";
const OLD_UNDO = " marble";
const NEW_UNDO = " quartz";
const DECISION = "Keep the lantern lit?";
const decisionMarkdown =
  ':::ask{#lantern-decision urgency="med" multiple="false" state="open"}\nKeep the lantern lit?\n\n- Yes\n:::\n';

const initial = "A stone sinks.\n\nThe kite flew\n\nThe lantern stays\n";
const moved = "The kite flew\n\nA stone sinks.\n\nThe lantern stays\n";
const movedWithUndo = "The kite flew\n\nA stone sinks.\n\nThe lantern stays marble\n";
const rebuiltClose = { code: DOCUMENT_SCHEMA_CLOSE_CODE, reason: DOCUMENT_REBUILT_CLOSE_REASON };
const ROUTED_REFUSAL = process.env.MOVE_CUSTODY_ROUTED_REFUSAL === "1";

interface SocketClose {
  readonly socket: number;
  readonly code: number | undefined;
  readonly reason: string | undefined;
}

interface RebuildTransport {
  readonly frames: readonly DocumentFrame[];
  holdOriginal(): void;
  refuseOriginal(row: StoredEditRow): void;
  holdNextPositive(socket: number): void;
  releasePositive(): void;
  close(socket: number, ending: { code: number; reason: string }): Promise<void>;
}

function collectedOriginal(frame: DocumentFrame, row: StoredEditRow): boolean {
  if (frame.sync !== "step2" || frame.update === undefined) return false;
  const authored = Y.decodeUpdate(Uint8Array.from(row.update)).structs.filter(
    (item) =>
      item.id.client === row.clientId &&
      item instanceof Y.Item &&
      item.content instanceof Y.ContentString
  );
  const reconnect = Y.decodeUpdate(frame.update).structs;
  return (
    authored.length > 0 &&
    authored.every((item) =>
      reconnect.some(
        (span) =>
          span instanceof Y.GC &&
          span.id.client === item.id.client &&
          span.id.clock <= item.id.clock &&
          span.id.clock + span.length >= item.id.clock + item.length
      )
    )
  );
}

async function routeDocument(page: Page, id: string, custody = false): Promise<RebuildTransport> {
  const sockets: WebSocketRoute[] = [];
  const closes: SocketClose[] = [];
  const frames: DocumentFrame[] = [];
  let holdOriginal = false;
  let refuseRow: StoredEditRow | undefined;
  let holdPositiveOn: number | undefined;
  let positive: (() => void) | undefined;
  await page.routeWebSocket(
    (url) => url.pathname === `/ws/doc/${id}`,
    (route) => {
      const socket = sockets.push(route) - 1;
      const server = route.connectToServer();
      let closed = false;
      route.onClose((code, reason) => {
        closed = true;
        closes.push({ code, reason, socket });
        void server.close({ code: 1000 });
      });
      server.onClose((code, reason) => {
        if (!closed) void route.close({ code, reason });
      });
      route.onMessage((message) => {
        const frame = documentFrame(message, "page", frames.length, socket);
        frames.push(frame);
        const refuseOnThisSocket = custody ? socket > 0 : socket === 1;
        if (refuseOnThisSocket) {
          if (!custody && (refuseRow === undefined || frame.sync === "update")) return;
          if (
            refuseRow !== undefined &&
            collectedOriginal(frame, refuseRow) &&
            (!custody || ROUTED_REFUSAL)
          ) {
            const reply = createEncoder();
            writeVarString(reply, id);
            writeVarUint(reply, MessageType.SyncStatus);
            writeVarUint(reply, 0);
            const bytes = Buffer.from(toUint8Array(reply));
            frames.push(documentFrame(bytes, "server", frames.length, socket));
            route.send(bytes);
            return;
          }
        }
        if (socket === 0 && holdOriginal && frame.update !== undefined) return;
        server.send(message);
      });
      server.onMessage((message) => {
        if (closed || (!custody && socket === 1 && refuseRow === undefined)) return;
        frames.push(documentFrame(message, "server", frames.length, socket));
        if (holdPositiveOn === socket && frames.at(-1)?.status === 1) {
          holdPositiveOn = undefined;
          positive = () => route.send(message);
          return;
        }
        route.send(message);
      });
    }
  );
  return {
    frames,
    holdOriginal: () => {
      holdOriginal = true;
    },
    refuseOriginal(row) {
      refuseRow = row;
    },
    holdNextPositive(socket) {
      holdPositiveOn = socket;
    },
    releasePositive() {
      if (positive === undefined) throw new Error("no held positive reply");
      positive();
      positive = undefined;
    },
    close: async (socket: number, ending: { code: number; reason: string }) => {
      const route = sockets[socket];
      if (route === undefined) throw new Error(`Document socket ${socket} has not opened`);
      await route.close(ending);
      await expect
        .poll(
          () =>
            closes.filter(
              (close) =>
                close.socket === socket && (close.code !== undefined || close.reason !== undefined)
            ),
          "Playwright delivered the named close on the selected socket"
        )
        .toEqual([{ ...ending, socket }]);
    },
  };
}

async function expectMarkdown(id: string, markdown: string, message: string) {
  await expect.poll(async () => (await getArtifactText(id)).markdown, { message }).toBe(markdown);
}

async function expectSavedMarkdown(id: string, markdown: string) {
  await expect
    .poll(() => newestVersionMarkdown(id), {
      message: "Postgres stores the exact Markdown once the edits settle",
      timeout: 30_000,
    })
    .toBe(markdown.trimEnd());
  await expectMarkdown(id, markdown, "Dispatch reads the exact saved Markdown");
}

async function paragraphs(page: Page, words: readonly string[], neighborId: string) {
  const rows = documentEditor(page).locator(":scope > p");
  await expect.poll(() => documentTexts(rows)).toEqual(words);
  await expect(rows.last()).toHaveAttribute("data-block-id", neighborId);
}

interface RebuildCase {
  readonly clientID: number;
  readonly ids: readonly string[];
  readonly document: SavedEditDocument;
  readonly editor: JSHandle<EditorHandle>;
  readonly neighborId: string;
  readonly wire: RebuildTransport;
}

async function openCase(
  page: Page,
  { decision = false, custody = false }: { decision?: boolean; custody?: boolean } = {}
): Promise<RebuildCase> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "A stone sinks.\n",
    title: "Lantern notes",
  });
  const id = issue.primary_artifact_id;
  await editArtifact(
    id,
    { ops: [{ after: "end", markdown: "The kite flew\n\nThe lantern stays\n", op: "insert" }] },
    { as: "agent" }
  );
  await expectMarkdown(id, initial, "Dispatch has the three seeded paragraphs");
  const neighborId = await blockId(id, NEIGHBOR);
  const ids = [await blockId(id, "The kite flew"), await blockId(id, "A stone sinks."), neighborId];
  if (decision) {
    await editArtifact(
      id,
      { ops: [{ after: "end", markdown: decisionMarkdown, op: "insert" }] },
      { as: "agent" }
    );
  }
  const document = { id, path: `/issues/${issue.key}/spec`, shows: NEIGHBOR };
  await signIn(page.context(), "alice");
  await page.clock.install();
  await installEditorHandles(page);
  const wire = await routeDocument(page, id, custody);
  await openWritable(page, document);
  await paragraphs(page, ["A stone sinks.", "The kite flew", NEIGHBOR], neighborId);
  const editor = await mountedEditorHandle(page);
  const { clientID } = await editorMemory(page);
  return { clientID, document, editor, ids, neighborId, wire };
}

async function moveOtherParagraph(
  browser: Browser,
  run: RebuildCase,
  serverMarkdown: string,
  decision = false
) {
  const bob = await asUser(browser, "bob");
  try {
    const mover = await bob.newPage();
    await openWritable(mover, run.document);
    await placeCaret(mover, "before", "The kite flew");
    const move = await mover.evaluate(() =>
      navigator.userAgent.includes("Mac") ? "Meta+Shift+ArrowUp" : "Alt+Shift+ArrowUp"
    );
    await mover.keyboard.press(move);
    if (decision) {
      await expectParagraphMarkdown(run.document.id, serverMarkdown);
    } else {
      await expectMarkdown(run.document.id, serverMarkdown, "Bob's outline move reaches Dispatch");
    }
  } finally {
    await bob.close();
  }
}

async function moveThroughEditApi(run: RebuildCase, serverMarkdown: string) {
  const [kite, stone] = run.ids;
  if (kite === undefined || stone === undefined)
    throw new Error("the case has no seeded block IDs");
  await editArtifact(
    run.document.id,
    { ops: [{ before: `block:${stone}`, block: kite, op: "move" }] },
    { as: "agent" }
  );
  await expectMarkdown(
    run.document.id,
    serverMarkdown,
    "the edit API's recorded block move reaches Dispatch"
  );
}

function carriesOriginal(frame: DocumentFrame, row: StoredEditRow): boolean {
  return frame.update !== undefined && Buffer.from(row.update).equals(frame.update);
}

async function originalRow(page: Page, run: RebuildCase, after = NEIGHBOR): Promise<StoredEditRow> {
  const before = await storedRows(page, run.document.id);
  expect(before, "there is no earlier pending edit for this document").toEqual([]);
  await page.bringToFront();
  await placeCaret(page, "after", after);
  run.wire.holdOriginal();
  await page.keyboard.insertText(ORIGINAL);
  let original: StoredEditRow | undefined;
  await expect
    .poll(async () => {
      original = (await storedRows(page, run.document.id)).find(
        (row) => row.clientId === run.clientID && insertedText([row]) === ORIGINAL
      );
      return original !== undefined;
    }, "the original edit is already in this browser's IndexedDB")
    .toBe(true);
  if (original === undefined) throw new Error("the browser did not store its original edit");
  const row = original;
  expect(row.parked, "the original row can be replayed").not.toBe(true);
  await expect
    .poll(
      () =>
        run.wire.frames.filter(
          (frame) =>
            frame.socket === 0 &&
            frame.from === "page" &&
            frame.sync === "update" &&
            carriesOriginal(frame, row)
        ),
      "the first socket offered the exact bytes held in IndexedDB"
    )
    .toHaveLength(1);
  return row;
}

async function disconnect(page: Page, run: RebuildCase, original: StoredEditRow) {
  await run.wire.close(0, { code: 1012, reason: "transport blip" });
  await expect
    .poll(
      () =>
        run.wire.frames.some(
          (frame) => frame.socket === 1 && frame.from === "page" && frame.sync === "step1"
        ),
      "the disconnected provider dials again and requests sync"
    )
    .toBe(true);
  expect(await run.editor.evaluate(({ view }) => view.dom.isConnected)).toBe(true);
  expect(
    (await editorMemory(page)).clientID,
    "the ordinary retry still uses the old document"
  ).toBe(run.clientID);
  await expect(documentEditor(page)).toBeEditable();
  expect(
    await storedRows(page, run.document.id),
    "the original bytes after the ordinary disconnect"
  ).toContainEqual(original);
}

async function expectRemounted(page: Page, run: RebuildCase, row: StoredEditRow) {
  await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");
  const replayed = () =>
    run.wire.frames.filter(
      (frame) =>
        frame.socket > 1 &&
        frame.from === "page" &&
        frame.sync === "update" &&
        carriesOriginal(frame, row)
    );
  await expect
    .poll(replayed, "the new connection sends the original IndexedDB bytes")
    .toHaveLength(1);
  const [sent] = replayed();
  if (sent === undefined) throw new Error("the new connection did not replay the original bytes");
  const serverFrames = run.wire.frames.filter(
    (frame) => frame.socket === sent.socket && frame.from === "server"
  );
  expect(
    serverFrames.some((frame) => frame.auth?.kind === 2 && frame.auth.scope === "read-write"),
    "Dispatch admits the new socket that replays the saved row"
  ).toBe(true);
  expect(
    serverFrames.some((frame) => frame.sync === "step2"),
    "Dispatch sends its sync state to the same new socket"
  ).toBe(true);
  expect((await editorMemory(page)).clientID, "the new editor uses a new Yjs document").not.toBe(
    run.clientID
  );
  await expect
    .poll(() => storedRows(page, run.document.id), {
      message: "successful replay clears pending edits from IndexedDB",
    })
    .toEqual([]);
  await expect(connectedDot(page)).toHaveText("connected");
  expect(replayed(), "settled replay sent the original bytes once").toHaveLength(1);
}

async function expectOldEditorGone(run: RebuildCase) {
  await expect
    .poll(
      () =>
        run.editor.evaluate(({ view }) => ({
          connected: view.dom.isConnected,
          destroyed: view.isDestroyed,
        })),
      "the rebuilt close tears down the original editor"
    )
    .toEqual({ connected: false, destroyed: true });
}

interface InputReading {
  readonly composing: boolean;
  readonly dom: string;
  readonly ends: readonly { data: string; trusted: boolean }[];
  readonly starts: readonly boolean[];
  readonly pastes: readonly { composing: boolean; prevented: boolean; text: string }[];
  readonly yjs: string;
}

async function watchInput(run: RebuildCase) {
  const witness = await run.editor.evaluateHandle(({ view }) => {
    const ends: { data: string; trusted: boolean }[] = [];
    const starts: boolean[] = [];
    const pastes: { composing: boolean; event: ClipboardEvent; text: string }[] = [];
    view.dom.addEventListener(
      "compositionstart",
      (event) => {
        starts.push(event.isTrusted);
      },
      true
    );
    view.dom.addEventListener(
      "compositionend",
      (event) => {
        ends.push({ data: event.data, trusted: event.isTrusted });
      },
      true
    );
    view.dom.addEventListener(
      "paste",
      (event) => {
        pastes.push({
          composing: view.composing,
          event,
          text: event.clipboardData?.getData("text/plain") ?? "",
        });
      },
      true
    );
    const states = view.state as unknown as Record<string, { doc?: Y.Doc } | undefined>;
    const doc = states["y-sync$"]?.doc;
    if (doc === undefined) throw new Error("the editor has no Yjs document");
    return () => ({
      composing: view.composing,
      dom: view.dom.textContent ?? "",
      ends,
      starts,
      pastes: pastes.map(({ composing, event, text }) => ({
        composing,
        prevented: event.defaultPrevented,
        text,
      })),
      yjs: doc.getXmlFragment("prosemirror").toString(),
    });
  });
  return () => witness.evaluate((read) => read());
}

interface BrowserClock {
  pauseAt(time: number): Promise<void>;
  resume(): void;
}

function pauseOriginalTab(page: Page) {
  return page.evaluate(async () => {
    const { __pwClock } = globalThis as unknown as { __pwClock: { controller: BrowserClock } };
    await __pwClock.controller.pauseAt(Date.now() + 1_000);
  });
}

function resumeOriginalTab(page: Page) {
  return page.evaluate(() => {
    const { __pwClock } = globalThis as unknown as { __pwClock: { controller: BrowserClock } };
    __pwClock.controller.resume();
  });
}

function holdCompositionRead(run: RebuildCase) {
  return run.editor.evaluateHandle(({ view }) => {
    const { domObserver } = view as unknown as {
      domObserver: { flush(): void; forceFlush(always?: boolean): void };
    };
    const { flush, forceFlush } = domObserver;
    const release = () => {
      domObserver.flush = flush;
      domObserver.forceFlush = forceFlush;
    };
    domObserver.flush = () => {};
    domObserver.forceFlush = (always) => {
      if (always === true) release();
      forceFlush.call(domObserver, always);
    };
    return release;
  });
}

async function withNativeInput(
  page: Page,
  run: RebuildCase,
  kind: "composition" | "paste",
  act: (read: () => Promise<InputReading>, commit: string) => Promise<void>,
  { after = NEIGHBOR + ORIGINAL, reload = false } = {}
) {
  await page.bringToFront();
  await placeCaret(page, "after", after);
  await nextFrames(page);
  const read = await watchInput(run);
  const cdp = await page.context().newCDPSession(page);
  await pauseOriginalTab(page);
  const held = kind === "composition" ? await holdCompositionRead(run) : undefined;
  let replaced = false;
  try {
    const preedit = kind === "composition" ? "仮の灯" : PASTE_COMPOSITION;
    const commit = kind === "composition" ? COMMITTED : PASTE_COMPOSITION;
    await cdp.send("Input.imeSetComposition", {
      selectionEnd: preedit.length,
      selectionStart: preedit.length,
      text: preedit,
    });
    const started = await read();
    expect(started.composing, "Chromium opened a composition in the original editor").toBe(true);
    expect(started.starts, "the old editor received Chromium's trusted compositionstart").toEqual([
      true,
    ]);
    expect(started.dom).toContain(preedit);
    expect(started.dom).not.toContain(COMMITTED);
    if (kind === "paste") {
      await paste(page, { html: "", text: PASTED });
      const queued = await read();
      expect(queued.pastes, "the editor accepted this paste during the real composition").toEqual([
        { composing: true, prevented: true, text: PASTED },
      ]);
      expect(queued.dom, "the deferred paste has not changed the DOM").not.toContain(PASTED.trim());
      expect(queued.yjs, "the deferred paste has not entered Yjs").not.toContain(PASTED.trim());
    }
    await cdp.send("Input.insertText", { text: commit });
    const ending = await read();
    expect(
      ending.ends.map((event) => event.data),
      "the browser ended the composition with the committed text"
    ).toEqual([commit]);
    test.info().annotations.push({
      type: "compositionend event trust",
      description: JSON.stringify(ending.ends.map((event) => event.trusted)),
    });
    expect(ending.composing).toBe(false);
    expect(ending.dom, "the composed text is already in the DOM before recovery").toContain(commit);
    if (kind === "paste") {
      expect(
        ending.yjs,
        "the paste still waits after compositionend and before recovery"
      ).not.toContain(PASTED.trim());
    } else {
      expect(
        ending.yjs,
        "the composition ended in the DOM before the editor has read it"
      ).not.toContain(commit);
    }
    await act(read, commit);
    replaced = reload;
  } finally {
    await cdp.detach();
    if (!replaced) {
      await held?.evaluate((release) => release());
      await resumeOriginalTab(page);
    }
  }
}

test.use({ signedIn: false });

test.beforeAll(() => {
  expect(process.env.PLAYWRIGHT_BASE_URL, "Use the per-run Dispatch stack").toBeFalsy();
  expect(harnessSignIn, "Use the local test identity").toBe("dev");
});

for (const kind of ["composition", "paste"] as const) {
  // SLOW(>=2s): two real editors move a paragraph, then a document connection is replaced and the replay settles.
  test(`legacy rebuilt close saves ${kind === "composition" ? "a just-ended Chromium composition" : "a deferred paste"} once`, async ({
    browser,
    page,
  }) => {
    test.setTimeout(90_000);
    const run = await openCase(page);
    const row = await originalRow(page, run);
    await moveOtherParagraph(browser, run, moved);
    await paragraphs(
      page,
      ["The kite flew", "A stone sinks.", "The lantern stays cobalt"],
      run.neighborId
    );
    await disconnect(page, run, row);
    await withNativeInput(page, run, kind, async () => {
      await run.wire.close(1, rebuiltClose);
      await expectOldEditorGone(run);
    });
    await expectRemounted(page, run, row);
    const markdown =
      kind === "composition"
        ? "The kite flew\n\nA stone sinks.\n\nThe lantern stays cobalt春の灯\n"
        : "The kite flew\n\nA stone sinks.\n\nThe lantern stays cobalt秋の灯saffron\n";
    await expectSavedMarkdown(run.document.id, markdown);
    await expectMovedIds(page, run);
  });
}

// SLOW(>=2s): independently checks the frozen editor's ordinary paste result against the stored text.
test("ordinary paste applies the same clipboard text without the leading space", async ({
  page,
}) => {
  const run = await openCase(page);
  await placeCaret(page, "after", NEIGHBOR);
  await page.keyboard.insertText(ORIGINAL + PASTE_COMPOSITION);
  await paste(page, { html: "", text: PASTED });
  await expectSavedMarkdown(
    run.document.id,
    "A stone sinks.\n\nThe kite flew\n\nThe lantern stays cobalt秋の灯saffron\n"
  );
});

// SLOW(>=2s): the old editor proves Undo, then the rebuilt editor replays the offline edit and settles it.
test("legacy rebuilt close saves letters typed after disconnect once and resets old Undo", async ({
  browser,
  page,
}) => {
  test.setTimeout(120_000);
  const run = await openCase(page);
  const { id } = run.document;
  const withUndo = "A stone sinks.\n\nThe kite flew\n\nThe lantern stays marble\n";
  await placeCaret(page, "after", NEIGHBOR);
  await page.keyboard.insertText(OLD_UNDO);
  await expectMarkdown(id, withUndo, "the old editor's ordinary edit reaches Dispatch");
  await page.keyboard.press("ControlOrMeta+z");
  await expectMarkdown(id, initial, "Undo removes the ordinary edit in the old editor");
  await page.keyboard.press("ControlOrMeta+Shift+z");
  await expectMarkdown(id, withUndo, "Redo puts the ordinary edit back on the old Undo stack");
  await expect.poll(() => storedRows(page, id)).toEqual([]);

  const row = await originalRow(page, run, NEIGHBOR + OLD_UNDO);
  await moveOtherParagraph(browser, run, movedWithUndo);
  await paragraphs(
    page,
    ["The kite flew", "A stone sinks.", "The lantern stays marble cobalt"],
    run.neighborId
  );
  await disconnect(page, run, row);
  await page.bringToFront();
  await placeCaret(page, "after", "The lantern stays marble cobalt");
  await page.keyboard.type(AFTER_DROP);
  await paragraphs(
    page,
    ["The kite flew", "A stone sinks.", "The lantern stays marble cobalt ember"],
    run.neighborId
  );
  await expect
    .poll(async () => {
      const rows = (await storedRows(page, id))
        .filter((pending) => pending.clientId === row.clientId && pending.seq > row.seq)
        .sort((left, right) => left.seq - right.seq);
      return insertedText(rows);
    }, "the offline letters reach IndexedDB while the retry is held")
    .toBe(AFTER_DROP);
  await expectMarkdown(id, movedWithUndo, "Dispatch has received neither of the held inputs");
  await run.wire.close(1, rebuiltClose);
  await expectOldEditorGone(run);
  await expectRemounted(page, run, row);
  const expected = "The kite flew\n\nA stone sinks.\n\nThe lantern stays marble cobalt ember\n";
  await expectSavedMarkdown(id, expected);
  await expectMovedIds(page, run);

  await placeCaret(page, "after", "The lantern stays marble cobalt ember");
  await page.keyboard.press("ControlOrMeta+z");
  await nextFrames(page);
  await paragraphs(
    page,
    ["The kite flew", "A stone sinks.", "The lantern stays marble cobalt ember"],
    run.neighborId
  );
  await expectMarkdown(id, expected, "Undo after remount leaves the old ordinary edit in Dispatch");
  await page.keyboard.insertText(NEW_UNDO);
  await expectMarkdown(
    id,
    "The kite flew\n\nA stone sinks.\n\nThe lantern stays marble cobalt ember quartz\n",
    "a new edit reaches Dispatch"
  );
  await page.keyboard.press("ControlOrMeta+z");
  await expectMarkdown(
    id,
    expected,
    "the same Undo shortcut removes a new edit in the reopened editor"
  );
  await expectSavedMarkdown(id, expected);
});

async function expectParagraphMarkdown(id: string, expected: string) {
  await expect
    .poll(async () => {
      const { markdown } = await getArtifactText(id);
      const paragraphs = markdown.split("\n\n").slice(0, 3).join("\n\n");
      return paragraphs.endsWith("\n") ? paragraphs : `${paragraphs}\n`;
    }, "Dispatch stores the first three paragraphs in the moved order")
    .toBe(expected);
}

async function expectMovedIds(page: Page, run: RebuildCase) {
  await expect
    .poll(() =>
      documentEditor(page)
        .locator(":scope > p")
        .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-block-id")))
    )
    .toEqual(run.ids);
}

async function watchSecondConnection(page: Page, id: string) {
  const frames: DocumentFrame[] = [];
  await page.context().routeWebSocket(
    (url) => url.pathname === `/ws/doc/${id}`,
    (route) => {
      const server = route.connectToServer();
      route.onMessage((message) => {
        frames.push(documentFrame(message, "page", frames.length, 0));
        server.send(message);
      });
      server.onMessage((message) => {
        frames.push(documentFrame(message, "server", frames.length, 0));
        route.send(message);
      });
    }
  );
  return frames;
}

async function openThroughDecisionLink(page: Page) {
  const link = page
    .getByRole("navigation", { name: "Open decisions" })
    .getByRole("link", { name: DECISION });
  await expect(link).toBeVisible();
  const [opened] = await Promise.all([
    page.context().waitForEvent("page"),
    link.click({ force: true, modifiers: ["ControlOrMeta"] }),
  ]);
  await expect(opened).toHaveURL(/#b-lantern-decision$/u);
  return opened;
}

async function expectOldEditorMounted(page: Page, run: RebuildCase) {
  expect(
    await run.editor.evaluate(({ view }) => ({
      connected: view.dom.isConnected,
      destroyed: view.isDestroyed,
    }))
  ).toEqual({ connected: true, destroyed: false });
  expect((await editorMemory(page)).clientID).toBe(run.clientID);
}

async function expectRawReply(frames: readonly DocumentFrame[], row: StoredEditRow) {
  const replay = () =>
    frames.filter(
      (frame) => frame.from === "page" && frame.sync === "update" && carriesOriginal(frame, row)
    );
  await expect
    .poll(replay, "the second browser connection offers the original IndexedDB bytes")
    .toHaveLength(1);
  expect(
    frames.some((frame) => frame.from === "server" && frame.auth?.scope === "read-write")
  ).toBe(true);
  expect(frames.some((frame) => frame.from === "server" && frame.sync === "step2")).toBe(true);
  return replay;
}

async function expectCollectedRefusal(page: Page, run: RebuildCase, raw: StoredEditRow) {
  await expect
    .poll(() => {
      const matching = run.wire.frames.find(
        (frame) => frame.socket === 1 && frame.from === "page" && collectedOriginal(frame, raw)
      );
      return matching === undefined ? undefined : run.wire.frames[matching.index + 1]?.status;
    }, "the retry covers the original text's clocks with collected content and gets a refusal")
    .toBe(0);
  await expect.poll(() => storedRows(page, run.document.id)).toContainEqual(raw);
  expect(
    run.wire.frames.filter((frame) => frame.socket === 1 && carriesOriginal(frame, raw))
  ).toEqual([]);
  await expectOldEditorMounted(page, run);
}

// SLOW(>=2s): the real moved-away text is replayed by the replacement editor after refusal.
test("old tab rebuilt close offers the collected edit from a replacement editor", async ({
  browser,
  page,
}) => {
  const run = await openCase(page);
  const raw = await originalRow(page, run, "The kite flew");
  run.wire.refuseOriginal(raw);
  await moveOtherParagraph(browser, run, moved);
  await paragraphs(page, ["The kite flew", "A stone sinks.", NEIGHBOR], run.neighborId);
  await expectMovedIds(page, run);
  await disconnect(page, run, raw);
  await expectCollectedRefusal(page, run, raw);
  await run.wire.close(1, rebuiltClose);
  await expectOldEditorGone(run);
  await expectRemounted(page, run, raw);
  await expectMovedIds(page, run);
  await expectSavedMarkdown(run.document.id, moved);
});

for (const method of ["modified link", "direct second connection"] as const) {
  // SLOW(>=2s): Real Dispatch, a move in a second Chromium editor, and an old-tab socket reconnect.
  test(`old tab ${method} offers the collected edit while keeping unrelated Undo`, async ({
    browser,
    page,
  }) => {
    test.setTimeout(90_000);
    const decision = method === "modified link";
    const run = await openCase(page, { decision });
    const { id } = run.document;
    await placeCaret(page, "after", NEIGHBOR);
    await page.keyboard.insertText(OLD_UNDO);
    await expectParagraphMarkdown(
      id,
      "A stone sinks.\n\nThe kite flew\n\nThe lantern stays marble\n"
    );
    await expect.poll(() => storedRows(page, id)).toEqual([]);
    const raw = await originalRow(page, run, "The kite flew");
    run.wire.refuseOriginal(raw);
    await moveOtherParagraph(browser, run, movedWithUndo, true);
    await paragraphs(
      page,
      ["The kite flew", "A stone sinks.", NEIGHBOR + OLD_UNDO],
      run.neighborId
    );
    await expectMovedIds(page, run);
    await disconnect(page, run, raw);
    await expectCollectedRefusal(page, run, raw);
    await expectParagraphMarkdown(id, movedWithUndo);

    const frames = await watchSecondConnection(page, id);
    const second = decision ? await openThroughDecisionLink(page) : await page.context().newPage();
    try {
      if (!decision) await second.goto(run.document.path);
      await expect(documentEditor(second)).toBeEditable();
      await expect(connectedDot(second)).toHaveText("connected");
      const replay = await expectRawReply(frames, raw);
      await paragraphs(
        second,
        ["The kite flew", "A stone sinks.", NEIGHBOR + OLD_UNDO],
        run.neighborId
      );
      await expectMovedIds(second, run);
      await expectParagraphMarkdown(id, movedWithUndo);
      await expectOldEditorMounted(page, run);
      await page.bringToFront();
      await placeCaret(page, "after", NEIGHBOR + OLD_UNDO);
      await page.keyboard.press("ControlOrMeta+z");
      await paragraphs(page, ["The kite flew", "A stone sinks.", NEIGHBOR], run.neighborId);
      await expectMovedIds(page, run);
      expect(replay(), "the exact original bytes were offered once").toHaveLength(1);
    } finally {
      await second.close();
    }
  });
}

for (const { kind, method } of [
  { kind: "composition", method: "modified link" },
  { kind: "paste", method: "modified link" },
  { kind: "composition", method: "direct second connection" },
  { kind: "paste", method: "direct second connection" },
] as const) {
  // SLOW(>=2s): native Chromium input crosses live-document navigation in a second tab.
  test(`old tab ${method} observes a queued ${kind} when another connection opens`, async ({
    browser,
    page,
  }) => {
    test.setTimeout(90_000);
    const decision = method === "modified link";
    const run = await openCase(page, { decision });
    const row = await originalRow(page, run);
    await moveOtherParagraph(browser, run, moved, true);
    await paragraphs(
      page,
      ["The kite flew", "A stone sinks.", NEIGHBOR + ORIGINAL],
      run.neighborId
    );
    await disconnect(page, run, row);
    const frames = await watchSecondConnection(page, run.document.id);
    await withNativeInput(page, run, kind, async (read, commit) => {
      const before = await read();
      const second = decision
        ? await openThroughDecisionLink(page)
        : await page.context().newPage();
      try {
        if (!decision) await second.goto(run.document.path);
        await expect(connectedDot(second)).toHaveText("connected");
        await expect(documentEditor(second)).toBeEditable();
        await expectRawReply(frames, row);
        await expect(documentEditor(second)).toContainText(NEIGHBOR + ORIGINAL);
        await expect
          .poll(async () => (await getArtifactText(run.document.id)).markdown)
          .toContain(NEIGHBOR + ORIGINAL);
        await expect
          .poll(
            async () =>
              (await storedRows(page, run.document.id)).some(
                ({ clientId, seq }) => clientId === row.clientId && seq === row.seq
              ),
            "the server has acknowledged replay of the previously stored row"
          )
          .toBe(false);
        await expectMovedIds(second, run);
        const after = await read();
        const secondText = (await documentEditor(second).textContent()) ?? "";
        const { markdown } = await getArtifactText(run.document.id);
        test.info().annotations.push({
          type: `${method} at replay`,
          description: JSON.stringify({
            compositionBefore: before.yjs.includes(commit),
            compositionAtReplay: after.yjs.includes(commit),
            compositionInSecond: secondText.includes(commit),
            compositionStored: markdown.includes(commit),
            pasteBefore: before.yjs.includes(PASTED.trim()),
            pasteAtReplay: after.yjs.includes(PASTED.trim()),
            pasteInSecond: secondText.includes(PASTED.trim()),
            pasteStored: markdown.includes(PASTED.trim()),
          }),
        });
        await expectOldEditorMounted(page, run);
        expect(after.dom).toContain(commit);
      } finally {
        await second.close();
      }
    });
  });
}

const banner = (page: Page) => page.getByRole("status", { name: "A new version is available" });
const builds = (url: URL) => url.pathname === "/api/v2/dashboard-builds";
const entry = (page: Page) =>
  page.locator('script[type=module][src^="/assets/"]').getAttribute("src");

function report(type: string, result: unknown) {
  const description = JSON.stringify(result);
  console.log(`${type} ${description}`);
  test.info().annotations.push({ type, description });
}

async function focusBuildCheck(page: Page) {
  // The first focus after opening the doc may have used the 60-second allowance.
  await page.clock.setSystemTime(await page.evaluate(() => Date.now() + 120_000));
  const answered = page.waitForResponse((response) => builds(new URL(response.url())));
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  const response = await answered;
  expect(response.status()).toBe(200);
  const result = (await response.json()) as { items: { entry: string }[] };
  await nextFrames(page);
  return result.items.map((row) => row.entry).sort();
}

async function holdMovedEdit(browser: Browser, page: Page, nextProcess?: "b") {
  const run = await openCase(page);
  const { id } = run.document;
  const beforeMove = "A stone sinks.\n\nThe kite flew\n\nThe lantern stays marble\n";
  await placeCaret(page, "after", NEIGHBOR);
  await page.keyboard.insertText(OLD_UNDO);
  await expectSavedMarkdown(id, beforeMove);
  await page.keyboard.press("ControlOrMeta+z");
  await expectSavedMarkdown(id, initial);
  await page.keyboard.press("ControlOrMeta+Shift+z");
  await expectSavedMarkdown(id, beforeMove);
  await expect.poll(() => storedRows(page, id)).toEqual([]);

  const row = await originalRow(page, run, "The kite flew");
  run.wire.refuseOriginal(row);
  await moveOtherParagraph(browser, run, movedWithUndo);
  await paragraphs(page, ["The kite flew", "A stone sinks.", NEIGHBOR + OLD_UNDO], run.neighborId);
  if (nextProcess !== undefined) {
    await page.context().addCookies([{ name: processPinCookie, url: baseUrl, value: nextProcess }]);
  }
  await disconnect(page, run, row);
  await expectCollectedRefusal(page, run, row);
  await expectSavedMarkdown(id, movedWithUndo);
  return { run, row };
}

async function verifyReload(page: Page, run: RebuildCase, row: StoredEditRow, expected: string) {
  const id = run.document.id;
  await expectRemounted(page, run, row);
  await expectSavedMarkdown(id, expected);
  await expectMovedIds(page, run);
  const last = expected.trimEnd().split("\n\n").at(-1);
  if (last === undefined) throw new Error("missing neighboring text");
  await placeCaret(page, "after", last);
  await page.keyboard.press("ControlOrMeta+z");
  await nextFrames(page);
  await paragraphs(page, ["The kite flew", "A stone sinks.", last], run.neighborId);
  await expectSavedMarkdown(id, expected);
  await page.keyboard.insertText(NEW_UNDO);
  await expectSavedMarkdown(id, `${expected.trimEnd()}${NEW_UNDO}\n`);
  await page.keyboard.press("ControlOrMeta+z");
  await expectSavedMarkdown(id, expected);
  report("real reload", {
    entry: await entry(page),
    rawBeforeDisconnect: 1,
    collectedRefusal: 0,
    rawOnRefusedSocket: 0,
    rawAfterReload: run.wire.frames.filter(
      (frame) => frame.socket > 1 && frame.from === "page" && carriesOriginal(frame, row)
    ).length,
    pendingAfterReplay: (await storedRows(page, id)).length,
    durableMarkdown: await newestVersionMarkdown(id),
    heldIdsAndOrder: run.ids.length,
    unrelatedUndoBefore: true,
    unrelatedUndoAfter: false,
    newUndoAfter: true,
  });
}

test("reload evidence: a real successor build offers Reload and replays the refused edit", async ({
  browser,
  page,
}) => {
  test.skip(harnessProcessCount !== 2, "The per-run stack must have two processes");
  test.setTimeout(150_000);
  const originalEntry = entryChunkOf(webDistOf("a"));
  const successorEntry = entryChunkOf(webDistOf("b"));
  expect(successorEntry).not.toBe(originalEntry);
  await page.context().addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
  const { run, row } = await holdMovedEdit(browser, page, "b");
  expect(await entry(page)).toBe(originalEntry);
  const rolling = await focusBuildCheck(page);
  expect(rolling).toEqual([originalEntry, successorEntry].sort());
  await expect(banner(page)).toHaveCount(0);
  report("real build registry while both serve", { rolling, notice: false });

  await stopProcess("a");
  expect(await focusBuildCheck(page)).toEqual([successorEntry]);
  await expect(banner(page)).toBeVisible();
  await expectOldEditorMounted(page, run);
  await expect.poll(() => storedRows(page, run.document.id)).toContainEqual(row);
  report("real build registry after retirement", {
    entries: [successorEntry],
    notice: true,
    originalEntry,
  });
  const loaded = page.waitForEvent("load");
  await banner(page).getByRole("button", { exact: true, name: "Reload" }).click();
  await loaded;
  expect(await entry(page)).toBe(successorEntry);
  await verifyReload(page, run, row, movedWithUndo);
});

async function liveEventControl(page: Page) {
  const subscribers: { route: WebSocketRoute; sub: string; since: string }[] = [];
  await page.routeWebSocket(
    (url) => url.pathname === "/ws/live",
    (route) => {
      const server = route.connectToServer();
      server.onMessage((message) => {
        route.send(message);
        const frame = JSON.parse(String(message)) as {
          type?: string;
          sub?: string;
          since?: string;
        };
        if (
          frame.type === "events_start" &&
          typeof frame.sub === "string" &&
          typeof frame.since === "string"
        ) {
          subscribers.push({ route, sub: frame.sub, since: frame.since });
        }
      });
    }
  );
  return async () => {
    await expect
      .poll(() => subscribers.length, "the real server starts the browser's live event feed")
      .toBeGreaterThan(0);
    const subscribed = subscribers.at(-1);
    if (subscribed === undefined) throw new Error("no live event feed");
    await expect(banner(page)).toHaveCount(0);
    subscribed.route.send(
      JSON.stringify({
        type: "event",
        sub: subscribed.sub,
        id: subscribed.since,
        event: { type: "witness.unknown", issue_key: null, payload: {} },
      })
    );
    await expect(banner(page)).toBeVisible();
  };
}

for (const method of ["banner", "browser"] as const) {
  for (const kind of ["composition", "paste"] as const) {
    test(`reload evidence: same build ${method} reload with queued ${kind}`, async ({
      browser,
      page,
    }) => {
      test.skip(harnessProcessCount !== 1, "The same-build control uses one server");
      test.setTimeout(120_000);
      const announce = await liveEventControl(page);
      const { run, row } = await holdMovedEdit(browser, page);
      const originalEntry = await entry(page);
      expect(await focusBuildCheck(page)).toEqual([originalEntry]);
      await expect(banner(page)).toHaveCount(0);
      if (method === "banner") {
        await announce();
        expect(await focusBuildCheck(page)).toEqual([originalEntry]);
        await expect(banner(page)).toBeVisible();
      }
      report("same build before reload", {
        entry: originalEntry,
        notice: method === "banner",
        event: method === "banner" ? "witness.unknown" : null,
      });
      await withNativeInput(
        page,
        run,
        kind,
        async () => {
          if (method === "banner") {
            const loaded = page.waitForEvent("load");
            await banner(page).getByRole("button", { exact: true, name: "Reload" }).click();
            // The old clock is paused only to hold the composition. Give the Reload save its bound.
            await page.clock.runFor(5_100).catch((error: unknown) => {
              if (!String(error).includes("Execution context was destroyed")) throw error;
            });
            await loaded;
          } else {
            await page.reload();
          }
        },
        { after: NEIGHBOR + OLD_UNDO, reload: true }
      );
      expect(await entry(page)).toBe(originalEntry);
      await verifyReload(
        page,
        run,
        row,
        `${movedWithUndo.trimEnd()}${kind === "composition" ? COMMITTED : PASTE_COMPOSITION + PASTED.trim()}\n`
      );
    });
  }
}

function statusesOn(frames: readonly DocumentFrame[], socket: number) {
  return frames.flatMap((frame) =>
    frame.from === "server" && frame.socket === socket && frame.status !== undefined
      ? [frame.status]
      : []
  );
}

async function demandRefusal(page: Page, run: RebuildCase, row: StoredEditRow, socket: number) {
  await expect
    .poll(
      () =>
        run.wire.frames.filter(
          (frame) =>
            frame.from === "page" && frame.socket === socket && collectedOriginal(frame, row)
        ),
      `socket ${socket} sent a combined reconnect with only the original character identifiers`
    )
    .toHaveLength(1);
  await expect
    .poll(() => statusesOn(run.wire.frames, socket), `socket ${socket} refuses that reconnect`)
    .toEqual([0]);
  await expect(connectedDot(page)).toHaveText("connected");
  await expectOldEditorMounted(page, run);
  expect(
    await storedRows(page, run.document.id),
    "the exact original browser copy survives"
  ).toEqual([row]);
  expect(
    run.wire.frames.filter(
      (frame) => frame.from === "page" && frame.socket === socket && carriesOriginal(frame, row)
    )
  ).toEqual([]);
}

const minusPeriod = "The kite flew\n\nA stone sinks\n\nThe lantern stays marble\n";
const repairedAfterDelete = "The kite flew cobalt\n\nA stone sinks\n\nThe lantern stays marble\n";

async function repeatWithLaterEdit(browser: Browser, page: Page) {
  const run = await openCase(page, { custody: true });
  const { id } = run.document;
  await placeCaret(page, "after", NEIGHBOR);
  await page.keyboard.insertText(OLD_UNDO);
  const withUndo = "A stone sinks.\n\nThe kite flew\n\nThe lantern stays marble\n";
  await expectSavedMarkdown(id, withUndo);
  await page.keyboard.press("ControlOrMeta+z");
  await expectSavedMarkdown(id, initial);
  await page.keyboard.press("ControlOrMeta+Shift+z");
  await expectSavedMarkdown(id, withUndo);
  await expect.poll(() => storedRows(page, id)).toEqual([]);
  const row = await originalRow(page, run, "The kite flew");
  run.wire.refuseOriginal(row);
  if (ROUTED_REFUSAL) await moveOtherParagraph(browser, run, movedWithUndo);
  else await moveThroughEditApi(run, movedWithUndo);
  await paragraphs(page, ["The kite flew", "A stone sinks.", NEIGHBOR + OLD_UNDO], run.neighborId);
  await disconnect(page, run, row);
  await demandRefusal(page, run, row, 1);

  await run.wire.close(1, { code: 1012, reason: "second transport blip" });
  await demandRefusal(page, run, row, 2);
  await placeCaret(page, "after", "A stone sinks.");
  run.wire.holdNextPositive(2);
  await page.keyboard.press("Backspace");
  const laterFrames = () =>
    run.wire.frames.filter(
      (frame) => frame.from === "page" && frame.socket === 2 && frame.sync === "update"
    );
  await expect.poll(laterFrames, "the old tab sends one standalone deletion").toHaveLength(1);
  const [later] = laterFrames();
  if (later?.update === undefined) throw new Error("missing standalone deletion bytes");
  expect(
    Y.decodeUpdate(later.update).structs,
    "deleting a saved period needs no new original text clocks"
  ).toEqual([]);
  expect(later.deletes.some((clock) => clock.to - clock.from === 1)).toBe(true);
  await expect.poll(() => statusesOn(run.wire.frames, 2)).toEqual([0, 1]);
  await expectSavedMarkdown(id, minusPeriod);
  const held = await storedRows(page, id);
  expect(held).toHaveLength(2);
  expect(held).toContainEqual(row);
  expect(
    held.some((candidate) => candidate.seq > row.seq && carriesOriginal(later, candidate))
  ).toBe(true);
  run.wire.releasePositive();
  await expect.poll(() => storedRows(page, id)).toEqual([row]);

  await run.wire.close(2, { code: 1012, reason: "third transport blip" });
  await demandRefusal(page, run, row, 3);
  await expectSavedMarkdown(id, minusPeriod);
  await expectMovedIds(page, run);
  report("old tab custody", {
    refused: [1, 2, 3].map((socket) => statusesOn(run.wire.frames, socket)[0]),
    refusalWasRouted: ROUTED_REFUSAL,
    mover: ROUTED_REFUSAL ? "browser outline key in a second page" : "edit API block move",
    laterRealReceipt: statusesOn(run.wire.frames, 2)[1],
    rowsBeforeLaterReply: held.length,
    rowsAfterLaterReply: [row.seq],
    sameEditor: true,
  });
  return { run, row };
}

// SLOW(>=2s): two editors, three reconnects, a separate durable edit, and its exact receipt.
test("old custody: repeated refusals preserve the original browser copy and a later standalone receipt clears only its own edit", async ({
  browser,
  page,
}) => {
  test.setTimeout(100_000);
  await repeatWithLaterEdit(browser, page);
});

async function holdReplacementReplay(page: Page, id: string, row: StoredEditRow) {
  const frames: DocumentFrame[] = [];
  let sendOriginal: (() => void) | undefined;
  let sendReply: (() => void) | undefined;
  let forwarded = false;
  await page.routeWebSocket(
    (url) => url.pathname === `/ws/doc/${id}`,
    (route) => {
      const server = route.connectToServer();
      route.onMessage((message) => {
        const frame = documentFrame(message, "page", frames.length, 0);
        frames.push(frame);
        if (frame.sync === "update" && carriesOriginal(frame, row)) {
          if (sendOriginal !== undefined || forwarded)
            throw new Error("replacement offered the exact saved edit twice");
          sendOriginal = () => {
            forwarded = true;
            server.send(message);
          };
          return;
        }
        server.send(message);
      });
      server.onMessage((message) => {
        const frame = documentFrame(message, "server", frames.length, 0);
        frames.push(frame);
        if (forwarded && frame.status === 1) {
          if (sendReply !== undefined)
            throw new Error("replacement got two positive replies after replay");
          sendReply = () => route.send(message);
          return;
        }
        route.send(message);
      });
    }
  );
  return {
    frames,
    offered: () => sendOriginal !== undefined,
    responded: () => sendReply !== undefined,
    send() {
      if (sendOriginal === undefined) throw new Error("replacement did not offer the saved edit");
      sendOriginal();
    },
    acknowledge() {
      if (sendReply === undefined) throw new Error("server did not acknowledge the saved edit");
      sendReply();
    },
  };
}

async function storedParagraphs(id: string) {
  const { doc, tree, pending, rows } = await readStored(id);
  try {
    expect(rows.length, "the durable read contains Yjs updates").toBeGreaterThan(0);
    expect(pending, "the durable document integrates every update it contains").toBe(false);
    return (tree.content ?? []).map((node) => [
      node.attrs?.blockId,
      (node.content ?? []).map(({ text }) => text ?? "").join(""),
    ]);
  } finally {
    doc.destroy();
  }
}

async function rowsWithOriginal(id: string, row: StoredEditRow): Promise<number> {
  const original = Y.decodeUpdate(Uint8Array.from(row.update)).structs.filter(
    (item) =>
      item.id.client === row.clientId &&
      item instanceof Y.Item &&
      item.content instanceof Y.ContentString
  );
  expect(original).toHaveLength(1);
  const [authored] = original;
  if (!(authored instanceof Y.Item) || !(authored.content instanceof Y.ContentString)) {
    throw new Error("the saved row does not contain the original text item");
  }
  expect(authored.content.str).toBe(ORIGINAL);
  const saved = await sql(
    `select encode(update, 'hex') from doc_updates where artifact_id = ${artifactLiteral(id)}`
  );
  const rows = saved.split("\n").filter(Boolean);
  expect(rows.length, "PostgreSQL returns the document's actual update rows").toBeGreaterThan(0);
  return rows.filter((update) =>
    Y.decodeUpdate(Buffer.from(update, "hex")).structs.some(
      (item) =>
        item instanceof Y.Item &&
        item.content instanceof Y.ContentString &&
        item.id.client === authored.id.client &&
        item.id.clock === authored.id.clock &&
        item.content.str === ORIGINAL
    )
  ).length;
}

// SLOW(>=2s): holds the real document append lock across the raw replay and checks durable text and its receipt.
test("old custody: real repair saves the missing words once before replying and leaves original unrelated Undo", async ({
  browser,
  page,
}) => {
  test.setTimeout(120_000);
  const { run, row } = await repeatWithLaterEdit(browser, page);
  const { id } = run.document;
  const replacement = await page.context().newPage();
  try {
    const replay = await holdReplacementReplay(replacement, id, row);
    await openWritable(replacement, run.document);
    await expect
      .poll(replay.offered, "a second writable connection offers exactly the original bytes")
      .toBe(true);
    const gate = await holdDocumentLock(id, Date.now() + 30_000);
    try {
      replay.send();
      expect(
        await receivedWhileHeld(
          id,
          1,
          {
            message: "the exact replay is waiting for the document append lock",
            timeout: 10_000,
          },
          replay.responded
        )
      ).toBe(false);
      expect(await storedParagraphs(id)).toEqual([
        [run.ids[0], "The kite flew"],
        [run.ids[1], "A stone sinks"],
        [run.ids[2], NEIGHBOR + OLD_UNDO],
      ]);
      expect(await rowsWithOriginal(id, row)).toBe(0);
      expect(
        (await storedRows(page, id)).some((entry) =>
          Buffer.from(entry.update).equals(Buffer.from(row.update))
        )
      ).toBe(true);
      await gate.commit();
    } finally {
      await gate.close();
    }
    await expect
      .poll(replay.responded, "the real server replies positively after saving the replay")
      .toBe(true);
    expect(
      await storedParagraphs(id),
      "durable Yjs holds the repair when the socket replies"
    ).toEqual([
      [run.ids[0], "The kite flew cobalt"],
      [run.ids[1], "A stone sinks"],
      [run.ids[2], NEIGHBOR + OLD_UNDO],
    ]);
    expect(
      await rowsWithOriginal(id, row),
      "PostgreSQL holds the author’s original character IDs and words in one update row"
    ).toBe(1);
    await expectSavedMarkdown(id, repairedAfterDelete);
    expect(
      (await storedRows(page, id)).some((entry) =>
        Buffer.from(entry.update).equals(Buffer.from(row.update))
      )
    ).toBe(true);
    replay.acknowledge();
    await expect.poll(() => storedRows(page, id)).toEqual([]);
    await paragraphs(
      page,
      ["The kite flew cobalt", "A stone sinks", NEIGHBOR + OLD_UNDO],
      run.neighborId
    );
    await paragraphs(
      replacement,
      ["The kite flew cobalt", "A stone sinks", NEIGHBOR + OLD_UNDO],
      run.neighborId
    );
    await expectMovedIds(page, run);
    await expectMovedIds(replacement, run);
    await expectOldEditorMounted(page, run);
    await page.bringToFront();
    await placeCaret(page, "after", "A stone sinks");
    await page.keyboard.press("ControlOrMeta+z");
    await expectSavedMarkdown(
      id,
      repairedAfterDelete.replace("A stone sinks\n", "A stone sinks.\n")
    );
    await page.keyboard.press("ControlOrMeta+z");
    await expectSavedMarkdown(
      id,
      repairedAfterDelete
        .replace("A stone sinks\n", "A stone sinks.\n")
        .replace(NEIGHBOR + OLD_UNDO, NEIGHBOR)
    );
    expect(
      replay.frames.filter((frame) => frame.from === "page" && carriesOriginal(frame, row))
    ).toHaveLength(1);
  } finally {
    await replacement.close();
  }
});
