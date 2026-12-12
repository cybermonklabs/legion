/** @stack real a page whose stored pending update the server refuses stops sending it, drops what
 *  builds on it, keeps its other edits and tells the person: the mounted document page restores
 *  each pending row in IndexedDB, Dispatch A judges it, and the page admits again and reloads, on
 *  two processes over one Postgres */
import { setTimeout as sleep } from "node:timers/promises";

import {
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createProject } from "./api";
import {
  admittedSocket,
  attachFrames,
  buildsOn,
  changeOf,
  clientDoc,
  contextOn,
  editorParagraphs,
  elementsNamed,
  lastFrameIndexThrough,
  lastSocket,
  paragraphText,
  parksOn,
  QUIET_MS,
  refusalCloses,
  refusalLogLines,
  routedPage,
  servingCommits,
  socketAnswers,
  statelessOn,
  storedMarkdown,
} from "./document-checks";
import { type ClientClockRange, carriesClocks, type DocumentFrame } from "./document-frames";
import {
  type DocumentTransport,
  documentEditor,
  editorMemory,
  lastFrameIndex,
  memoryHolds,
  type PendingEditRow,
  pendingEditRows,
  seedPendingEdits,
  updateHolds,
} from "./editor";
import { paragraphTexts, yjsStateOn } from "./process-hooks";
import { type Browser, expect, type Page, type TestInfo, test } from "./test";

/**
 * The document page's pending rows under the page-update check. Each row opens one document as
 * alice in a context pinned to Dispatch A, with the page's document sockets routed
 * (`documentTransport`) and its mounted editor exposed, and puts the edits of earlier pages of the
 * same browser into IndexedDB (`seedPendingEdits`) before the page admits, so the page's own
 * restore sends each row in an Update frame of its own. Every row's update is built in Node with
 * yjs from the document's stored state (`GET .../_test/yjs-state`), as the page that made it would
 * have.
 *
 * The document is pmdoc's `editor-frames-requirement` corpus file: a requirement holding a
 * paragraph, then the paragraphs `Before insertion.`, `Insertion slot.` and `After insertion.`.
 * It runs in two-process mode alone (`bun run e2e:multiprocess`): it reads Dispatch A's log
 * (`processLogLines`) and its rooms (`yjsStateOn`).
 */

const SEED = fixture("editor-frames-requirement").markdown;
const REQUIREMENT_BODY = "Edit the requirement body.";

/** The words each row of `caseOneRows` adds, so the stored text and the page say which landed. */
const WORDS = {
  a: " A was kept.",
  b: " B was refused.",
  c: " C was refused.",
  d: " D was kept.",
  listed: "A listed line.",
} as const;

/** The connection dot's name once the page admitted again after a refusal that dropped `dropped`
 *  of the person's edits: its state, then the refusal's notice (`web/src/features/doc/connection.ts`,
 *  `refusedNotice` and `connectionLabel`). */
function refusedLabel(dropped: number): string {
  const first = "Your last edit was not saved: it holds content this document does not take.";
  const later = dropped - 1;
  const rest =
    later === 0
      ? ""
      : later === 1
        ? " 1 later edit that builds on it was not saved."
        : ` ${later} later edits that build on it were not saved.`;
  return `connected · ${first}${rest}`;
}

/** The page's connection dot, whose name is its state and any pending-edit notice
 *  (`ConnectionDot.tsx`). */
function connectionStatus(page: Page) {
  return page.getByRole("status", { name: /^(connected|offline|Connecting to the document…)/u });
}

/** A Yjs client id for an earlier page of this browser, below 2^31 so the next one is too. */
function earlierClient(): number {
  return 0x100000 + Math.floor(Math.random() * 0x40000000);
}

/** `depth` arrays, one inside another, around `inner`. */
function nested(depth: number, inner: unknown): unknown {
  let value = inner;
  for (let level = 0; level < depth; level++) value = [value];
  return value;
}

/** The refusal message the server sends for `seed`, each refused client at its smallest refused
 *  clock. */
function refusalMessage(seed: readonly (readonly [number, number])[]): string {
  return `${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}${JSON.stringify(seed)}`;
}

/** The document `artifactId` as a fresh load of its stored history decodes it on Dispatch A. */
async function storedState(artifactId: string): Promise<Uint8Array> {
  const { stored } = await yjsStateOn("a", artifactId);
  if (stored === null) throw new Error(`document ${artifactId} has no stored history`);
  return stored;
}

/** A fresh issue of the corpus document, and its document's stored state. */
async function seededDocument(title: string) {
  const issue = await createIssue({ project: "REFUSE", spec: SEED, title });
  return {
    id: issue.primary_artifact_id,
    key: issue.key,
    state: await storedState(issue.primary_artifact_id),
  };
}

/** Puts each client's rows into the browser's store of unsent document edits, in order, and then
 *  opens the document. ProofDocument mounts no editor until its socket has synced (`onSynced`),
 *  and that sync's restore (`pending-sync.ts`, `admit`) is what reads the store, so the rows go in
 *  first, from a page on the dashboard's origin (`/healthz`), whose IndexedDB the document page
 *  shares. A routed page that waited for the editor with its socket held would wait for ever.
 *  Answers the rows' keys. */
async function openWithPendingRows(
  page: Page,
  document: { readonly id: string; readonly key: string },
  rows: readonly (readonly [client: number, updates: readonly Uint8Array[]])[]
): Promise<PendingEditRow["key"][]> {
  await page.goto("/healthz");
  const keys: PendingEditRow["key"][] = [];
  for (const [client, updates] of rows) {
    keys.push(...(await seedPendingEdits(page, document.id, client, updates)));
  }
  expect(
    (await pendingEditRows(page, document.id)).map((row) => row.key),
    "the store holds the seeded rows before the document opens"
  ).toEqual(keys);
  await page.goto(`/issues/${document.key}/spec`);
  return keys;
}

/** One pending row: the update and the clocks of its client it takes. */
interface Row {
  readonly update: Uint8Array;
  readonly range: ClientClockRange;
}

/** Five pending rows, built from `state`: A, an ordinary edit of client `x`; the invalid update, a
 *  bullet list inside the requirement, by `x` after A; B, `x`'s text in the list's item; C, `x`'s
 *  text in another block after B; and D, client `y`'s edit after all of them of a block that stood
 *  before the invalid update. */
function caseOneRows(state: Uint8Array, x: number, y: number) {
  const first = clientDoc(x, state);
  const a = changeOf(first, () => {
    const text = paragraphText(first, "Before insertion.");
    text.insert(text.length, WORDS.a);
  });
  const made: { listed?: Y.XmlText } = {};
  const invalid = changeOf(first, () => {
    const [requirement] = elementsNamed(first, "requirement");
    if (requirement === undefined) throw new Error("the corpus document holds no requirement");
    const list = new Y.XmlElement("bullet_list");
    requirement.insert(requirement.length, [list]);
    const item = new Y.XmlElement("list_item");
    list.insert(0, [item]);
    const paragraph = new Y.XmlElement("paragraph");
    item.insert(0, [paragraph]);
    const listed = new Y.XmlText();
    paragraph.insert(0, [listed]);
    listed.insert(0, WORDS.listed);
    made.listed = listed;
  });
  const b = changeOf(first, () => {
    const listed = made.listed;
    if (listed === undefined) throw new Error("the invalid update holds no list item text");
    listed.insert(listed.length, WORDS.b);
  });
  const c = changeOf(first, () => {
    const text = paragraphText(first, "Insertion slot.");
    text.insert(text.length, WORDS.c);
  });
  const second = clientDoc(y, Y.encodeStateAsUpdate(first));
  const d = changeOf(second, () => {
    const text = paragraphText(second, "After insertion.");
    text.insert(text.length, WORDS.d);
  });
  return { a, b, c, d, invalid };
}

/** The first paragraph of the document in document order, and its text. */
function firstParagraph(doc: Y.Doc): { paragraph: Y.XmlElement; text: Y.XmlText } {
  const [paragraph] = elementsNamed(doc, "paragraph");
  const text = paragraph?.get(0);
  if (paragraph === undefined || !(text instanceof Y.XmlText)) {
    throw new Error("the corpus document's first paragraph holds no text");
  }
  return { paragraph, text };
}

/** A pending row of client `x` past one of the read's nesting bounds, built from `state` as the Go
 *  row whose name starts with `kind` builds it (`checkedPageRefusalRows` in
 *  `cmd/dispatch/page_update_check_multiprocess_test.go`): a node attribute of 101 arrays around a
 *  scalar, which ygo's decoder cannot read; a node attribute nested 101 deep; a mark attribute
 *  nested 100 deep; a node 1,001 levels deep. For each refused kind, a dependent row of `x` after it
 *  builds on what it inserts. `refusedAt` is the smallest clock the server refuses: for the
 *  deep-node update, the 999 quotes and the paragraph stand within the depth bound, and the text,
 *  at level 1,001, is the first node past it.
 */
function depthRows(kind: "6" | "7" | "8" | "9", state: Uint8Array, x: number) {
  const doc = clientDoc(x, state);
  switch (kind) {
    case "6": {
      // A node attribute of 101 arrays around a scalar: ygo's decoder refuses it. yjs types an
      // element's attribute as a string unless told otherwise; a page may write any value.
      const row = changeOf(doc, () =>
        firstParagraph(doc).paragraph.setAttribute("nested", nested(101, "x") as string)
      );
      return { dependent: undefined, refusedAt: undefined, row };
    }
    case "7": {
      // A node attribute of 101 arrays whose innermost is empty: it decodes, and nests past the
      // read's bound of 100.
      const row = changeOf(doc, () =>
        firstParagraph(doc).paragraph.setAttribute("nested", nested(100, []) as string)
      );
      const dependent = changeOf(doc, () =>
        firstParagraph(doc).paragraph.setAttribute("nested", "replaced")
      );
      return { dependent, refusedAt: row.range.from, row };
    }
    case "8": {
      // A mark attribute nested 100 deep, past the read's bound of 99 for a mark.
      const row = changeOf(doc, () => {
        const { text } = firstParagraph(doc);
        text.format(0, text.length, {
          link: { href: "https://example.com", nested: nested(100, "x") },
        });
      });
      const dependent = changeOf(doc, () => firstParagraph(doc).text.insert(0, "Linked: "));
      return { dependent, refusedAt: row.range.from, row };
    }
    case "9": {
      // 999 quotes, one inside another, at the start of the document, a paragraph inside the last
      // at level 1,000 and its text at level 1,001, past MaxTreeDepth.
      const made: { deep?: Y.XmlText } = {};
      const row = changeOf(doc, () => {
        let parent: Y.XmlFragment | Y.XmlElement = doc.getXmlFragment("prosemirror");
        for (let level = 1; level <= 999; level++) {
          const quote = new Y.XmlElement("blockquote");
          parent.insert(0, [quote]);
          parent = quote;
        }
        const paragraph = new Y.XmlElement("paragraph");
        parent.insert(0, [paragraph]);
        const deep = new Y.XmlText();
        paragraph.insert(0, [deep]);
        deep.insert(0, "deep");
        made.deep = deep;
      });
      const dependent = changeOf(doc, () => {
        const deep = made.deep;
        if (deep === undefined) throw new Error("the deep chain holds no text");
        deep.insert(deep.length, " and deeper");
      });
      return { dependent, refusedAt: row.range.from + 1000, row };
    }
  }
}

/** The cause each refused case's log line names (`pmdoc`'s error, after the check's prefix). */
const CAUSES = {
  "1": "bullet_list",
  "7": "nests more than 100 arrays and objects",
  "8": "nests more than 99 arrays and objects",
  "9": "a node 1001 levels deep",
} as const;

/** Waits for the one refusal log line of `room` on Dispatch A and checks it names the room, a
 *  connection, the refused client and `cause`; answers it. */
async function refusalLogLine(room: string, client: number, cause: string): Promise<string> {
  let lines: string[] = [];
  await expect
    .poll(
      () => {
        lines = refusalLogLines("a", room);
        return lines.length;
      },
      { message: `Dispatch A logged the refusal in ${room}`, timeout: 15_000 }
    )
    .toBe(1);
  const [line] = lines;
  expect(line, "the line names the connection").toMatch(/ connection=\d+(?:\s|$)/u);
  expect(line, "the line names the refused Yjs client").toMatch(
    new RegExp(` client=${client}(?:\\s|$)`, "u")
  );
  expect(line, "the line names the cause").toContain(cause);
  expect(line, "the line carries the error").toMatch(/ error=\S/u);
  return line;
}

/** Checks that what the page holds in memory and in its pending store, and what it sends, keeps
 *  `kept` and none of `dropped`, for `QUIET_MS` after the frame numbered `after`, and that the
 *  page shows what Dispatch A's room holds. */
async function holdsWhatTheServerKept(
  page: Page,
  transport: DocumentTransport,
  artifactId: string,
  { after, dropped, kept }: { after: number; dropped: Row[]; kept: Row[] }
): Promise<void> {
  // The editor the refusal replaced held the dropped rows: only the editor of the admission
  // after it can pass this.
  await expect
    .poll(
      async () => {
        const memory = await editorMemory(page).catch(() => undefined);
        if (memory === undefined) return "no editor is mounted";
        const held = dropped.filter((row) => memoryHolds(memory, row.range));
        const missing = kept.filter((row) => !memoryHolds(memory, row.range));
        return held.length === 0 && missing.length === 0
          ? "as the server kept it"
          : { held, missing };
      },
      {
        message: "the page's memory holds what the server kept and nothing dropped",
        timeout: 30_000,
      }
    )
    .toBe("as the server kept it");
  const stored = await pendingEditRows(page, artifactId);
  for (const row of dropped) {
    expect(
      stored
        .filter((pending) => updateHolds(pending.update, row.range))
        .map((pending) => pending.key),
      `no pending row holds ${JSON.stringify(row.range)}`
    ).toEqual([]);
  }
  await expect
    .poll(
      async () => {
        const { live } = await yjsStateOn("a", artifactId);
        return live === null
          ? "no room"
          : JSON.stringify(await editorParagraphs(page)) === JSON.stringify(paragraphTexts(live));
      },
      { message: "the page shows what Dispatch A's room holds", timeout: 30_000 }
    )
    .toBe(true);
  // The page has settled on what the server kept; what it must not do now is send any of
  // the dropped rows again, which only a watch of this length shows.
  await sleep(QUIET_MS);
  for (const row of dropped) {
    expect(
      transport.clientSendCounts(row.range, after),
      `the page sent nothing of ${JSON.stringify(row.range)} in ${QUIET_MS / 1000} s`
    ).toEqual({ step2: 0, update: 0 });
  }
  const afterQuiet = await editorMemory(page);
  for (const row of dropped) expect(memoryHolds(afterQuiet, row.range)).toBe(false);
  const storedAfter = await pendingEditRows(page, artifactId);
  for (const row of dropped) {
    expect(storedAfter.some((pending) => updateHolds(pending.update, row.range))).toBe(false);
  }
}

/**
 * Runs the refusal of a pending row that puts a bullet list inside the requirement, with rows A,
 * B, C and D around it (`caseOneRows`). `update`: the restore sends each row in an Update frame of
 * its own and D's frame is held until the refusal. `step2`: the restore's five frames are held,
 * the socket is severed and the held frames dropped with it, so the reconnect's SyncStep2 carries
 * all five together.
 */
async function refusedRow(
  browser: Browser,
  testInfo: TestInfo,
  mode: "update" | "step2"
): Promise<void> {
  const document = await seededDocument(`A refused pending row in ${mode} frames`);
  const x = earlierClient();
  const y = x + 1;
  const rows = caseOneRows(document.state, x, y);
  const all = [rows.a, rows.invalid, rows.b, rows.c, rows.d];
  // The page's editor cannot build a requirement that holds a list, so once the invalid row is
  // restored it deletes the requirement (y-prosemirror's `createNodeFromYElement`). The page's
  // pending sync keeps that repair off the socket while the rows are unanswered: no frame the page
  // writes deletes the requirement, or a refusal would leave Dispatch A without it.
  const requirement = elementsNamed(clientDoc(x, document.state), "requirement")[0]?._item?.id;
  if (requirement === undefined) throw new Error("the corpus document holds no requirement");
  const deletesRequirement = (frame: DocumentFrame) =>
    frame.deletes.some(
      (range) =>
        range.client === requirement.client &&
        range.from <= requirement.clock &&
        requirement.clock < range.to
    );

  // Before anything is sent: B builds on the invalid update, A and D do not, and C is the
  // invalid update's client continuing after it in another block.
  expect(buildsOn(rows.b.update, rows.invalid.range), "B builds on the invalid update").toBe(true);
  expect(parksOn(document.state, [rows.a.update, rows.b.update]), "B waits for it").toBe(true);
  expect(buildsOn(rows.a.update, rows.invalid.range), "A builds on nothing new").toBe(false);
  expect(parksOn(document.state, [rows.a.update]), "A applies to the stored state").toBe(false);
  for (const range of [rows.invalid.range, rows.b.range, rows.c.range]) {
    expect(buildsOn(rows.d.update, range), "D builds on nothing the refusal drops").toBe(false);
  }
  expect(parksOn(document.state, [rows.d.update]), "D applies to the stored state").toBe(false);
  expect(rows.c.range.from, "C continues the invalid update's client after B").toBe(
    rows.b.range.to
  );
  expect(buildsOn(rows.c.update, rows.invalid.range), "C changes another block").toBe(false);
  expect(parksOn(document.state, [rows.a.update, rows.c.update]), "C waits for x's clocks").toBe(
    true
  );

  const context = await contextOn(browser, "a");
  try {
    const { page, transport } = await routedPage(context);
    const refused = () => refusalCloses(transport).length > 0;
    if (mode === "update") {
      transport.holdClientFrames((frame) => !refused() && carriesClocks(frame, rows.d.range));
    } else {
      transport.holdClientFrames(
        (frame) => frame.sync === "update" && all.some((row) => carriesClocks(frame, row.range))
      );
    }
    await openWithPendingRows(page, document, [
      [x, [rows.a.update, rows.invalid.update, rows.b.update, rows.c.update]],
      [y, [rows.d.update]],
    ]);

    let refusedSocket: number;
    if (mode === "update") {
      await expect
        .poll(() => refusalCloses(transport).length, {
          message: "Dispatch A refused",
          timeout: 30_000,
        })
        .toBe(1);
      refusedSocket = refusalCloses(transport)[0]?.socket ?? -1;
      // Each row went in an Update frame of its own, as the bytes it was stored as, once: D's
      // was held.
      for (const row of [rows.a, rows.invalid, rows.b, rows.c]) {
        const frames = transport
          .clientFrames()
          .filter((frame) => frame.socket === refusedSocket && carriesClocks(frame, row.range));
        expect(
          frames.map((frame) => frame.sync),
          `one Update of ${JSON.stringify(row.range)}`
        ).toEqual(["update"]);
        expect(Buffer.from(frames[0]?.update ?? []).equals(Buffer.from(row.update))).toBe(true);
      }
      const held = transport.heldClientFrames();
      expect(
        held.filter((frame) => carriesClocks(frame, rows.d.range)).map((frame) => frame.socket),
        "D's frame was held, unsent, through the refusal"
      ).toEqual([refusedSocket]);
      const answers = socketAnswers(transport, refusedSocket, held);
      const answerOf = (row: Row) =>
        answers.find(({ frame }) => carriesClocks(frame, row.range))?.status;
      expect(answerOf(rows.a), "the server applied A").toBe(1);
      expect(answerOf(rows.invalid), "the server answered the invalid update 0").toBe(0);
      const released = await transport.releaseClientFrames();
      expect(released.sent, "nothing held went out on the refused socket").toEqual([]);
      expect(released.dropped.some((frame) => carriesClocks(frame, rows.d.range))).toBe(true);
    } else {
      await expect
        .poll(() => transport.heldClientFrames().length, {
          message: "the restore sent each of the five rows, held",
          timeout: 30_000,
        })
        .toBe(5);
      for (const row of all) {
        expect(
          transport
            .heldClientFrames()
            .filter((frame) => carriesClocks(frame, row.range))
            .map((frame) => frame.sync),
          `one held Update of ${JSON.stringify(row.range)}`
        ).toEqual(["update"]);
      }
      transport.hold();
      await transport.sever();
      const released = await transport.releaseClientFrames();
      expect(released.sent, "the held rows went with the severed socket").toEqual([]);
      expect(released.dropped).toHaveLength(5);
      await transport.release();
      await expect
        .poll(() => refusalCloses(transport).length, {
          message: "Dispatch A refused",
          timeout: 30_000,
        })
        .toBe(1);
      refusedSocket = refusalCloses(transport)[0]?.socket ?? -1;
      const step2 = transport
        .clientFrames()
        .filter((frame) => frame.socket === refusedSocket && frame.sync === "step2");
      expect(step2, "the reconnect sent one SyncStep2").toHaveLength(1);
      for (const row of all) {
        expect(
          step2.some((frame) => carriesClocks(frame, row.range)),
          `the SyncStep2 carries ${JSON.stringify(row.range)}`
        ).toBe(true);
      }
      expect(
        step2.some(deletesRequirement),
        "the SyncStep2 carries no deletion of the requirement: the editor's repair is left out"
      ).toBe(false);
      const answers = socketAnswers(transport, refusedSocket);
      expect(
        answers.find(({ frame }) => frame.sync === "step2")?.status,
        "the server answered the SyncStep2 0"
      ).toBe(0);
    }
    const [close] = refusalCloses(transport);
    expect(close, "the close names the refusal").toEqual({
      by: "server",
      code: DOCUMENT_TOO_LARGE_CLOSE_CODE,
      reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
      socket: refusedSocket,
    });
    expect(statelessOn(transport, refusedSocket), "the refusal message names x's update").toEqual([
      refusalMessage([[x, rows.invalid.range.from]]),
    ]);
    const line = await refusalLogLine(document.id, x, CAUSES["1"]);

    // The page admits again by itself.
    const readmitted = await admittedSocket(transport, refusedSocket);
    const afterRefusal = lastFrameIndexThrough(transport, refusedSocket);
    await expect(connectionStatus(page)).toHaveAccessibleName(refusedLabel(3));
    await testInfo.attach(`${mode}-refusal-notice.png`, {
      body: await page.screenshot(),
      contentType: "image/png",
    });
    await expect
      .poll(() => storedMarkdown(document.id), { message: "A and D are stored", timeout: 30_000 })
      .toContain(WORDS.d.trim());
    const markdown = await storedMarkdown(document.id);
    expect(markdown).toContain(WORDS.a.trim());
    for (const words of [WORDS.b, WORDS.c, WORDS.listed])
      expect(markdown).not.toContain(words.trim());
    // The requirement the editor's repair deleted in the page stands on the server.
    expect(markdown).toContain(REQUIREMENT_BODY);
    expect(
      transport.clientFrames().filter(deletesRequirement),
      "no frame the page wrote deletes the requirement"
    ).toEqual([]);
    const dSends = transport.clientSendCounts(rows.d.range, afterRefusal);
    expect(
      dSends.update + dSends.step2,
      "D reached the server after the re-admission"
    ).toBeGreaterThan(0);
    await holdsWhatTheServerKept(page, transport, document.id, {
      after: afterRefusal,
      dropped: [rows.invalid, rows.b, rows.c],
      kept: [rows.a, rows.d],
    });

    // A reload restores nothing of the dropped rows and sends none of them either.
    const beforeReload = lastFrameIndex(transport);
    const socketBeforeReload = lastSocket(transport);
    await page.reload();
    await admittedSocket(transport, socketBeforeReload);
    await expect(connectionStatus(page)).toHaveAccessibleName("connected");
    await holdsWhatTheServerKept(page, transport, document.id, {
      after: beforeReload,
      dropped: [rows.invalid, rows.b, rows.c],
      kept: [rows.a, rows.d],
    });
    await testInfo.attach(`${mode}-after-reload.png`, {
      body: await page.screenshot(),
      contentType: "image/png",
    });
    expect(refusalCloses(transport), "no later admission met a refusal").toHaveLength(1);
    expect(refusalLogLines("a", document.id), "one refusal line, still").toEqual([line]);
    expect(readmitted).toBeGreaterThan(refusedSocket);
    await testInfo.attach(`${mode}-refusal.log`, { body: line, contentType: "text/plain" });
    await attachFrames(testInfo, mode, transport);
  } finally {
    await context.close();
  }
}

test.beforeEach(async () => {
  await createProject({ key: "REFUSE", name: "Refused updates" });
});

// SLOW(>=2s): two pages refused, each admitted again and reloaded, each watched for 30 s after both
// for any send of what it dropped.
test("a refused pending row and the rows built on it are dropped, the rest kept and sent, in Update frames and in a reconnect's SyncStep2", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  testInfo.annotations.push({
    description: JSON.stringify(await servingCommits()),
    type: "serving commits",
  });
  await Promise.all([
    refusedRow(browser, testInfo, "update"),
    refusedRow(browser, testInfo, "step2"),
  ]);
});

// SLOW(>=2s): two tabs, two refusals and a 30 s watch of both for any send of the refused row.
test("a second tab restores the first tab's stored refused row, sends it once, drops it and sends nothing more; the open tab receives nothing of it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const document = await seededDocument("A refused row restored by a second tab");
  const context = await contextOn(browser, "a");
  try {
    const first = await routedPage(context);
    await first.page.goto(`/issues/${document.key}/spec`);
    await expect(documentEditor(first.page)).toContainText(REQUIREMENT_BODY);
    await expect(connectionStatus(first.page)).toHaveAccessibleName("connected");
    await expect
      .poll(
        () =>
          editorMemory(first.page).then(
            () => true,
            () => false
          ),
        { message: "the first tab's editor is mounted" }
      )
      .toBe(true);
    const before = await editorMemory(first.page);
    const client = before.clientID;
    const from = before.state.get(client) ?? 0;
    // The first tab's own update stays unsent: its frame is held, its row stored. Its editor
    // cannot build a requirement that holds a list, so as it draws the edit its binding deletes
    // the requirement (y-prosemirror's `createNodeFromYElement`), in a transaction of deletions
    // alone. The tab's pending sync keeps that repair off the socket while the edit is unanswered
    // (`PendingSync.filterOutgoing`): sent, it would delete the requirement on Dispatch A and
    // leave the second tab's restored list in a deleted parent, which the check does not judge
    // (`page_update_check.go`, `membershipLocations.of`). The hold below covers any frame of the
    // edit's clocks or deletions all the same. Once Dispatch A refuses the first tab's update it
    // reads nothing more from that socket, so what is released behind it lands nowhere.
    first.transport.holdClientFrames((frame) =>
      [...frame.clocks, ...frame.deletes].some(
        (clocks) => clocks.client === client && clocks.to > from
      )
    );
    // The first tab's editor takes an invalid update, a list inside the requirement, into its
    // document as an edit of its own: the editor's schema draws no list in a requirement, so the
    // edit is made on the editor's Yjs document, which the page's pending sync records and its
    // provider sends.
    const to = await documentEditor(first.page).evaluate((dom, text) => {
      const handle = window.__dispatchEditorHandles?.get(dom);
      const state = handle?.view.state as unknown as
        | Record<string, { doc: Y.Doc; type: Y.XmlFragment } | undefined>
        | undefined;
      const sync = state?.["y-sync$"];
      if (sync === undefined) throw new Error("no editor document");
      const requirement = sync.type
        .toArray()
        .find((node) => (node as Y.XmlElement).nodeName === "requirement") as
        | Y.XmlElement
        | undefined;
      const paragraph = requirement?.get(0) as Y.XmlElement | undefined;
      const words = paragraph?.get(0) as Y.XmlText | undefined;
      if (requirement === undefined || paragraph === undefined || words === undefined) {
        throw new Error("the document holds no requirement paragraph");
      }
      // The page loads no yjs of the suite's: its own classes come from what its document holds.
      const Element = paragraph.constructor as new (name: string) => Y.XmlElement;
      const Text = words.constructor as new () => Y.XmlText;
      sync.doc.transact(() => {
        const list = new Element("bullet_list");
        requirement.insert(requirement.length, [list]);
        const item = new Element("list_item");
        list.insert(0, [item]);
        const line = new Element("paragraph");
        item.insert(0, [line]);
        const listed = new Text();
        line.insert(0, [listed]);
        listed.insert(0, text);
      });
      const structs = sync.doc.store.clients.get(sync.doc.clientID) ?? [];
      const last = structs.at(-1);
      return last === undefined ? 0 : last.id.clock + last.length;
    }, WORDS.listed);
    const range = { client, from, to };
    await expect
      .poll(
        async () =>
          (await pendingEditRows(first.page, document.id)).some(
            (row) => row.key[1] === client && updateHolds(row.update, range)
          ),
        { message: "the first tab stored its row" }
      )
      .toBe(true);
    expect(
      first.transport.heldClientFrames().some((frame) => carriesClocks(frame, range)),
      "the first tab's frame is held"
    ).toBe(true);

    const second = await routedPage(context);
    await second.page.goto(`/issues/${document.key}/spec`);
    await expect
      .poll(() => refusalCloses(second.transport).length, {
        message: "Dispatch A refused the second tab's restore of the row",
        timeout: 30_000,
      })
      .toBe(1);
    const refusedSocket = refusalCloses(second.transport)[0]?.socket ?? -1;
    expect(second.transport.clientSendCounts(range), "the second tab sent the row once").toEqual({
      step2: 0,
      update: 1,
    });
    expect(statelessOn(second.transport, refusedSocket)).toEqual([
      refusalMessage([[client, from]]),
    ]);
    const line = await refusalLogLine(document.id, client, CAUSES["1"]);
    await admittedSocket(second.transport, refusedSocket);
    const afterSecond = lastFrameIndex(second.transport);
    await expect(connectionStatus(second.page)).toHaveAccessibleName(refusedLabel(1));
    await testInfo.attach("second-tab-notice.png", {
      body: await second.page.screenshot(),
      contentType: "image/png",
    });
    await expect
      .poll(
        async () =>
          (await pendingEditRows(second.page, document.id)).some((row) =>
            updateHolds(row.update, range)
          ),
        { message: "the second tab dropped the row from the browser's store" }
      )
      .toBe(false);
    expect(
      first.transport.serverFrames().some((frame) => carriesClocks(frame, range)),
      "the open tab received nothing of the refused update"
    ).toBe(false);

    // The first tab's own frame goes out now on its socket, and is refused there too: no tab
    // sends the row a third time.
    const firstRefusals = refusalCloses(first.transport).length;
    const released = await first.transport.releaseClientFrames();
    expect(released.sent.some((frame) => carriesClocks(frame, range))).toBe(true);
    await expect
      .poll(() => refusalCloses(first.transport).length, { timeout: 30_000 })
      .toBe(firstRefusals + 1);
    const firstRefused = refusalCloses(first.transport).at(-1)?.socket ?? -1;
    await admittedSocket(first.transport, firstRefused);
    const afterFirst = lastFrameIndex(first.transport);
    await expect.poll(() => refusalLogLines("a", document.id).length, { timeout: 15_000 }).toBe(2);
    // Both tabs have handled the refusal; only a watch of this length shows that neither
    // tab sends the refused row a third time.
    await sleep(QUIET_MS);
    expect(second.transport.clientSendCounts(range, afterSecond), "the second tab, after").toEqual({
      step2: 0,
      update: 0,
    });
    expect(first.transport.clientSendCounts(range, afterFirst), "the first tab, after").toEqual({
      step2: 0,
      update: 0,
    });
    expect(second.transport.clientSendCounts(range).update, "the second tab sent it once").toBe(1);
    for (const tab of [first, second]) {
      expect(tab.transport.serverFrames().some((frame) => carriesClocks(frame, range))).toBe(false);
      const memory = await editorMemory(tab.page);
      expect(memoryHolds(memory, range), "the tab holds none of it").toBe(false);
    }
    expect(
      (await pendingEditRows(second.page, document.id)).some((row) =>
        updateHolds(row.update, range)
      )
    ).toBe(false);
    expect(await storedMarkdown(document.id)).not.toContain(WORDS.listed);
    expect(refusalCloses(second.transport)).toHaveLength(1);
    await testInfo.attach("second-tab-refusal.log", {
      body: refusalLogLines("a", document.id).join("\n"),
      contentType: "text/plain",
    });
    const lines = refusalLogLines("a", document.id);
    expect(lines[0], "the second tab's refusal is the first line").toBe(line);
    expect(
      new Set(lines.map((logged) => / connection=(\d+)/u.exec(logged)?.[1])).size,
      "each refusal names its own tab's connection"
    ).toBe(2);
    for (const logged of lines)
      expect(logged).toMatch(new RegExp(` client=${client}(?:\\s|$)`, "u"));
    await attachFrames(testInfo, "first-tab", first.transport);
    await attachFrames(testInfo, "second-tab", second.transport);
  } finally {
    await context.close();
  }
});

/** One depth case refused as one pending row with one dependent row after it: the refusal
 *  message, the close, the log line with its cause, the drop of both rows, and no send of either
 *  after the re-admission and after a reload. */
async function refusedDepthRow(
  browser: Browser,
  testInfo: TestInfo,
  kind: "7" | "8" | "9"
): Promise<void> {
  const document = await seededDocument(`Depth case ${kind} as a pending row`);
  const x = earlierClient();
  const { dependent, refusedAt, row } = depthRows(kind, document.state, x);
  if (dependent === undefined || refusedAt === undefined)
    throw new Error(`case ${kind} is refused`);
  expect(
    buildsOn(dependent.update, { ...row.range, from: refusedAt }),
    "the second row builds on it"
  ).toBe(true);
  const refused = { range: { ...row.range, from: refusedAt }, update: row.update };
  const context = await contextOn(browser, "a");
  try {
    const { page, transport } = await routedPage(context);
    await openWithPendingRows(page, document, [[x, [row.update, dependent.update]]]);
    await expect
      .poll(() => refusalCloses(transport).length, {
        message: `Dispatch A refused case ${kind}`,
        timeout: 60_000,
      })
      .toBe(1);
    const refusedSocket = refusalCloses(transport)[0]?.socket ?? -1;
    const sent = transport
      .clientFrames()
      .filter((frame) => frame.socket === refusedSocket && frame.sync === "update");
    expect(
      sent.some((frame) => Buffer.from(frame.update ?? []).equals(Buffer.from(row.update))),
      `the restore sent case ${kind} as it was stored`
    ).toBe(true);
    const answers = socketAnswers(transport, refusedSocket);
    expect(
      answers.find(({ frame }) => carriesClocks(frame, row.range))?.status,
      "the server answered it 0"
    ).toBe(0);
    expect(statelessOn(transport, refusedSocket)).toEqual([refusalMessage([[x, refusedAt]])]);
    const line = await refusalLogLine(document.id, x, CAUSES[kind]);
    const readmitted = await admittedSocket(transport, refusedSocket);
    const afterRefusal = lastFrameIndexThrough(transport, refusedSocket);
    await expect(connectionStatus(page)).toHaveAccessibleName(refusedLabel(2));
    await testInfo.attach(`case-${kind}-notice.png`, {
      body: await page.screenshot(),
      contentType: "image/png",
    });
    await holdsWhatTheServerKept(page, transport, document.id, {
      after: afterRefusal,
      dropped: [refused, dependent],
      kept: [],
    });
    const beforeReload = lastFrameIndex(transport);
    const socketBeforeReload = lastSocket(transport);
    await page.reload();
    await admittedSocket(transport, socketBeforeReload);
    await holdsWhatTheServerKept(page, transport, document.id, {
      after: beforeReload,
      dropped: [refused, dependent],
      kept: [],
    });
    expect(refusalCloses(transport)).toHaveLength(1);
    expect(refusalLogLines("a", document.id)).toEqual([line]);
    expect(readmitted).toBeGreaterThan(refusedSocket);
    await testInfo.attach(`case-${kind}-refusal.log`, { body: line, contentType: "text/plain" });
    await attachFrames(testInfo, `case-${kind}`, transport);
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): three documents refused at once, each admitted again and reloaded, each watched for
// 30 s after both.
test("a pending row past a depth bound (a node attribute nested 101 deep, a mark attribute nested 100 deep or a node 1,001 levels deep) is refused, and it and the row built on it are dropped and never sent again", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await Promise.all(
    (["7", "8", "9"] as const).map((kind) => refusedDepthRow(browser, testInfo, kind))
  );
});

// SLOW(>=2s): one document's row sent three times: by the restore, by a reconnect's SyncStep2 and
// by the restore after a reload.
test("a pending row the decoder cannot read (a node attribute of 101 arrays around a scalar) gets SyncStatus(0), no refusal message and no close, and is kept, through a reconnect and a reload", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  const document = await seededDocument("An unreadable node attribute as a pending row");
  const x = earlierClient();
  const { row } = depthRows("6", document.state, x);
  const context = await contextOn(browser, "a");
  try {
    const { page, transport } = await routedPage(context);
    const [key] = await openWithPendingRows(page, document, [[x, [row.update]]]);

    /** The status the server answered the last frame on `socket` that carries the row, once it
     *  has. */
    const answered = async (socket: number, sync: "update" | "step2") => {
      let status: number | undefined;
      await expect
        .poll(
          () => {
            status = socketAnswers(transport, socket)
              .filter(({ frame }) => frame.sync === sync && carriesClocks(frame, row.range))
              .at(-1)?.status;
            return status;
          },
          { message: `the server answered the row's ${sync} on socket ${socket}`, timeout: 30_000 }
        )
        .toBeDefined();
      return status;
    };
    /** The row is still the page's: in its store with the same bytes, and in the memory of its
     *  editor, once one is mounted: the provider can restore the row, and the server answer it,
     *  before the page mounts its editor. */
    const kept = async () => {
      const rows = await pendingEditRows(page, document.id);
      expect(
        rows.some((pending) => Buffer.from(pending.update).equals(Buffer.from(row.update))),
        "the store keeps the row's bytes"
      ).toBe(true);
      await expect
        .poll(
          async () => {
            const memory = await editorMemory(page).catch(() => undefined);
            return memory !== undefined && memoryHolds(memory, row.range);
          },
          { message: "the page's mounted editor keeps the row in its memory" }
        )
        .toBe(true);
    };

    const first = await admittedSocket(transport);
    expect(await answered(first, "update"), "the restore's Update: SyncStatus(0)").toBe(0);
    const sentFirst = transport
      .clientFrames()
      .filter((frame) => frame.socket === first && carriesClocks(frame, row.range));
    expect(sentFirst.map((frame) => frame.sync)).toEqual(["update"]);
    expect(Buffer.from(sentFirst[0]?.update ?? []).equals(Buffer.from(row.update))).toBe(true);
    await kept();

    // A reconnect sends what the server lacks in its SyncStep2: the row's same structs.
    await transport.sever();
    const reconnected = await admittedSocket(transport, first);
    expect(await answered(reconnected, "step2"), "the reconnect's SyncStep2: SyncStatus(0)").toBe(
      0
    );
    const step2 = transport
      .clientFrames()
      .find(
        (frame) =>
          frame.socket === reconnected && frame.sync === "step2" && carriesClocks(frame, row.range)
      );
    expect(step2, "the reconnect's SyncStep2 carries the row").toBeDefined();
    expect(
      sameStructs(step2?.update ?? new Uint8Array(), row.update, row.range),
      "the SyncStep2 carries the row's structs byte for byte"
    ).toBe(true);
    testInfo.annotations.push({
      description: String(Buffer.from(step2?.update ?? []).equals(Buffer.from(row.update))),
      type: "the reconnect's SyncStep2 payload equals the row's bytes",
    });
    await kept();

    // A reload restores the row and sends its stored bytes again.
    const socketBeforeReload = lastSocket(transport);
    await page.reload();
    const reloaded = await admittedSocket(transport, socketBeforeReload);
    expect(await answered(reloaded, "update"), "the reload's restore: SyncStatus(0)").toBe(0);
    const resent = transport
      .clientFrames()
      .filter((frame) => frame.socket === reloaded && carriesClocks(frame, row.range));
    expect(resent.map((frame) => frame.sync)).toEqual(["update"]);
    expect(Buffer.from(resent[0]?.update ?? []).equals(Buffer.from(row.update))).toBe(true);
    await kept();
    expect((await pendingEditRows(page, document.id)).map((pending) => pending.key)).toContainEqual(
      key
    );

    // The answer to an update the decoder cannot read: SyncStatus(0) above, and no refusal
    // message, no close and no refusal line.
    expect(refusalCloses(transport), "no close names a refusal").toEqual([]);
    expect(
      transport.closes().filter((close) => close.by === "server"),
      "the server closed no socket"
    ).toEqual([]);
    for (const socket of [first, reconnected, reloaded]) {
      expect(statelessOn(transport, socket), `no refusal message on socket ${socket}`).toEqual([]);
    }
    expect(refusalLogLines("a", document.id), "no refusal line").toEqual([]);
    await expect(page.getByRole("status", { name: /not saved/u })).toHaveCount(0);
    await testInfo.attach("case-6.png", {
      body: await page.screenshot(),
      contentType: "image/png",
    });
    await attachFrames(testInfo, "case-6", transport);
  } finally {
    await context.close();
  }
});

/** Whether `payload` holds each struct of `range` that `update` holds, the same item at the same
 *  clocks with the same origins, parent, key and content: the same edit, whichever update carries
 *  it. */
function sameStructs(payload: Uint8Array, update: Uint8Array, range: ClientClockRange): boolean {
  const structs = (bytes: Uint8Array) =>
    Y.decodeUpdate(bytes)
      .structs.filter(
        (struct): struct is Y.Item =>
          struct instanceof Y.Item &&
          struct.id.client === range.client &&
          struct.id.clock < range.to &&
          range.from < struct.id.clock + struct.length
      )
      .map((item) =>
        JSON.stringify({
          clock: item.id.clock,
          content: item.content.getContent(),
          length: item.length,
          origin: item.origin,
          parent: item.parent,
          parentSub: item.parentSub,
          rightOrigin: item.rightOrigin,
        })
      );
  const sent = structs(payload);
  return sent.length > 0 && JSON.stringify(sent) === JSON.stringify(structs(update));
}
