/** @stack real a page whose stored pending update the server refuses stops sending it, sets aside
 *  what builds on it, keeps its other edits and tells the person: the mounted document page
 *  restores each pending row in IndexedDB, Dispatch A judges it, and the page admits again and
 *  reloads, on two processes over one Postgres */
import { DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-limits";
import { Y } from "@legion/proof-editor/sync-wire";
import { wholeNumber } from "../scripts/dispatch-log-line";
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
  typeAtEnd,
  updateHolds,
} from "./editor";
import {
  keptEditsPanel,
  openKeptEditsFromInbox,
  type PendingEditRow,
  pendingEditRows,
  seedPendingEdits,
} from "./kept-edits";
import { processLogFields } from "./process-control";
import { paragraphTexts, yjsStateOn } from "./process-hooks";
import { type Browser, type BrowserContext, expect, type Page, type TestInfo, test } from "./test";

const SEED = fixture("editor-frames-requirement").markdown;
const REQUIREMENT_BODY = "Edit the requirement body.";

const WORDS = {
  a: " A was kept.",
  b: " B was refused.",
  c: " C was refused.",
  d: " D was kept.",
  e: "E was kept.",
  listed: "A listed line.",
  second: "A second listed line.",
} as const;

function refusedLabel(dropped: number): string {
  const first = "Your last edit was not saved: it holds content this document does not take.";
  const later = dropped - 1;
  const rest =
    later === 0
      ? ""
      : later === 1
        ? " 1 later edit that builds on it was not saved either."
        : ` ${later} later edits that build on it were not saved either.`;
  const kept =
    dropped === 1
      ? " It is kept in this browser."
      : dropped === 2
        ? " Both are kept in this browser."
        : " All are kept in this browser.";
  return `connected · ${first}${rest}${kept}`;
}

function connectionStatus(page: Page) {
  return page.getByRole("status", { name: /^(connected|offline|Connecting to the document…)/u });
}

function earlierClient(): number {
  return 0x100000 + Math.floor(Math.random() * 0x40000000);
}

function firstClient(): number {
  return 1 + Math.floor(Math.random() * 255);
}

function nested(depth: number, inner: unknown): unknown {
  let value = inner;
  for (let level = 0; level < depth; level++) value = [value];
  return value;
}

function refusalMessage(seed: readonly (readonly [number, number])[]): string {
  return `${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}${JSON.stringify(seed)}`;
}

async function storedState(artifactId: string): Promise<Uint8Array> {
  const { stored } = await yjsStateOn("a", artifactId);
  if (stored === null) throw new Error(`document ${artifactId} has no stored history`);
  return stored;
}

async function seededDocument(title: string) {
  const issue = await createIssue({ force: true, project: "REFUSE", spec: SEED, title });
  return {
    id: issue.primary_artifact_id,
    key: issue.key,
    state: await storedState(issue.primary_artifact_id),
  };
}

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

interface Row {
  readonly update: Uint8Array;
  readonly range: ClientClockRange;
  readonly words?: string;
  readonly drawn?: true;
}

function listedText(doc: Y.Doc): Y.XmlText {
  const [list] = elementsNamed(doc, "bullet_list");
  const text = (list?.get(0) as Y.XmlElement | undefined)?.get(0);
  const words = text instanceof Y.XmlElement ? text.get(0) : undefined;
  if (!(words instanceof Y.XmlText)) throw new Error("the document holds no listed text");
  return words;
}

function insertList(parent: Y.XmlElement, words: string): void {
  const list = new Y.XmlElement("bullet_list");
  parent.insert(parent.length, [list]);
  const item = new Y.XmlElement("list_item");
  list.insert(0, [item]);
  const paragraph = new Y.XmlElement("paragraph");
  item.insert(0, [paragraph]);
  const listed = new Y.XmlText();
  paragraph.insert(0, [listed]);
  listed.insert(0, words);
}

function caseOneRows(state: Uint8Array, x: number, y: number, z: number) {
  const first = clientDoc(x, state);
  const a = changeOf(first, () => {
    const text = paragraphText(first, "Before insertion.");
    text.insert(text.length, WORDS.a);
  });
  const invalid = changeOf(first, () => {
    const [requirement] = elementsNamed(first, "requirement");
    if (requirement === undefined) throw new Error("the corpus document holds no requirement");
    insertList(requirement, WORDS.listed);
  });
  const third = clientDoc(z, Y.encodeStateAsUpdate(first));
  const b = changeOf(third, () => {
    const listed = listedText(third);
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
  return {
    a: { ...a, words: WORDS.a.trim() },
    b: { ...b, words: WORDS.b.trim() },
    c: { ...c, drawn: true, words: WORDS.c.trim() },
    d: { ...d, words: WORDS.d.trim() },
    invalid: { ...invalid, words: WORDS.listed },
  };
}

function secondInvalidRow(state: Uint8Array, w: number): Row {
  const doc = clientDoc(w, state);
  const row = changeOf(doc, () => {
    const paragraph = paragraphText(doc, "Insertion slot.").parent;
    if (!(paragraph instanceof Y.XmlElement)) throw new Error("the slot's text has no paragraph");
    insertList(paragraph, WORDS.second);
  });
  return { ...row, words: WORDS.second };
}

function firstParagraph(doc: Y.Doc): { paragraph: Y.XmlElement; text: Y.XmlText } {
  const [paragraph] = elementsNamed(doc, "paragraph");
  const text = paragraph?.get(0);
  if (paragraph === undefined || !(text instanceof Y.XmlText)) {
    throw new Error("the corpus document's first paragraph holds no text");
  }
  return { paragraph, text };
}

function depthRows(kind: "6" | "7" | "8" | "9", state: Uint8Array, x: number) {
  const doc = clientDoc(x, state);
  const other = () => clientDoc(x + 1, Y.encodeStateAsUpdate(doc));
  switch (kind) {
    case "6": {
      const row = changeOf(doc, () =>
        firstParagraph(doc).paragraph.setAttribute("nested", nested(101, "x") as string)
      );
      return { dependent: undefined, refusedAt: undefined, row };
    }
    case "7": {
      const row = changeOf(doc, () =>
        firstParagraph(doc).paragraph.setAttribute("nested", nested(100, []) as string)
      );
      const next = other();
      const dependent = changeOf(next, () =>
        firstParagraph(next).paragraph.setAttribute("nested", "replaced")
      );
      return { dependent, refusedAt: row.range.from, row };
    }
    case "8": {
      const row = changeOf(doc, () => {
        const { text } = firstParagraph(doc);
        text.format(0, text.length, {
          link: { href: "https://example.com", nested: nested(100, "x") },
        });
      });
      const next = other();
      const dependent = changeOf(next, () => firstParagraph(next).text.insert(0, "Linked: "));
      return { dependent, refusedAt: row.range.from, row };
    }
    case "9": {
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
      });
      const next = other();
      const dependent = changeOf(next, () => {
        let node = next.getXmlFragment("prosemirror").get(0);
        for (let step = 0; step < 999; step++) node = (node as Y.XmlElement).get(0);
        const deep = (node as Y.XmlElement).get(0);
        if (!(deep instanceof Y.XmlText)) throw new Error("the deep chain holds no text");
        deep.insert(deep.length, " and deeper");
      });
      return { dependent, refusedAt: row.range.from + 1000, row };
    }
  }
}

const CAUSES = {
  "1": "bullet_list",
  "7": "nests more than 100 arrays and objects",
  "8": "nests more than 99 arrays and objects",
  "9": "a node 1001 levels deep",
} as const;

async function refusalLogLine(
  room: string,
  client: number,
  cause: string,
  count = 1
): Promise<string> {
  let lines: string[] = [];
  await expect
    .poll(
      () => {
        lines = refusalLogLines("a", room);
        return lines.length;
      },
      { message: `Dispatch A logged refusal ${count} in ${room}`, timeout: 15_000 }
    )
    .toBe(count);
  const line = lines.at(-1) ?? "";
  const fields = processLogFields(line);
  expect(wholeNumber(fields?.connection), "the line names the connection").toEqual(
    expect.any(Number)
  );
  expect(wholeNumber(fields?.client), "the line names the refused Yjs client").toBe(client);
  expect(line, "the line names the cause").toContain(cause);
  expect(fields?.error, "the line carries the error").toEqual(expect.stringMatching(/\S/u));
  return line;
}

function expectRefusalClose(transport: DocumentTransport, socket: number): void {
  expect(
    transport.closes().filter((close) => close.socket === socket),
    `the server closed socket ${socket} with the refusal's close`
  ).toEqual([{ by: "server", code: 4413, reason: "DOC_UPDATE_REFUSED", socket }]);
}

async function storedSetAside(
  page: Page,
  artifactId: string,
  setAside: readonly Pick<Row, "range">[]
) {
  const stored = await pendingEditRows(page, artifactId);
  for (const row of setAside) {
    const holding = stored.filter((pending) => updateHolds(pending.update, row.range));
    expect(holding.length, `a stored row holds ${JSON.stringify(row.range)}`).toBeGreaterThan(0);
    expect(
      holding.filter((pending) => pending.parked !== true).map((pending) => pending.key),
      `each row that holds ${JSON.stringify(row.range)} is set aside`
    ).toEqual([]);
  }
}

async function listedSetAside(page: Page, artifactId: string, setAside: readonly Row[]) {
  const tab = await page.context().newPage();
  const panel = await openKeptEditsFromInbox(tab, artifactId);
  for (const row of setAside) {
    if (row.words === undefined) continue;
    await expect(
      panel.getByTestId("kept-edit").filter({ hasText: row.words }),
      `the panel lists ${JSON.stringify(row.words)}`
    ).toHaveCount(1);
  }
  return { panel, tab };
}

async function clockedPage(
  context: BrowserContext
): Promise<{ readonly page: Page; readonly transport: DocumentTransport }> {
  const routed = await routedPage(context);
  await routed.page.clock.install();
  return routed;
}

async function runPageTimers(...pages: Page[]): Promise<void> {
  const contexts = new Set(pages.map((page) => page.context()));
  await Promise.all([...contexts].map((context) => context.clock.runFor(QUIET_MS)));
}

async function holdsWhatTheServerKept(
  page: Page,
  transport: DocumentTransport,
  artifactId: string,
  { after, kept, setAside }: { after: number; kept: readonly Row[]; setAside: readonly Row[] }
): Promise<void> {
  await expect
    .poll(
      async () => {
        const memory = await editorMemory(page).catch(() => undefined);
        if (memory === undefined) return "no editor is mounted";
        const held = setAside.filter((row) => memoryHolds(memory, row.range));
        const missing = kept.filter((row) => !memoryHolds(memory, row.range));
        return held.length === 0 && missing.length === 0
          ? "as the server kept it"
          : { held, missing };
      },
      {
        message: "the page's memory holds what the server kept and nothing set aside",
        timeout: 30_000,
      }
    )
    .toBe("as the server kept it");
  for (const row of setAside) {
    if (row.words === undefined || row.drawn !== true) continue;
    await expect(
      documentEditor(page),
      `the page's document holds none of ${JSON.stringify(row.words)}`
    ).not.toContainText(row.words);
  }
  for (const row of kept) {
    if (row.words === undefined) continue;
    await expect
      .poll(() => storedMarkdown(artifactId), {
        message: `the server stores ${JSON.stringify(row.words)}`,
        timeout: 30_000,
      })
      .toContain(row.words);
  }
  await storedSetAside(page, artifactId, setAside);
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
  await runPageTimers(page);
  for (const row of setAside) {
    expect(
      transport.clientSendCounts(row.range, after),
      `the page sent nothing of ${JSON.stringify(row.range)} in ${QUIET_MS / 1000} s`
    ).toEqual({ step2: 0, update: 0 });
  }
  const afterQuiet = await editorMemory(page);
  for (const row of setAside) expect(memoryHolds(afterQuiet, row.range)).toBe(false);
  await storedSetAside(page, artifactId, setAside);
}

async function refusedRow(
  browser: Browser,
  testInfo: TestInfo,
  mode: "update" | "step2"
): Promise<void> {
  const document = await seededDocument(`A refused pending row in ${mode} frames`);
  const x = earlierClient();
  const y = x + 1;
  const z = x + 2;
  const rows = caseOneRows(document.state, x, y, z);
  const all = [rows.a, rows.invalid, rows.b, rows.c, rows.d];
  const setAside = [rows.invalid, rows.b, rows.c];
  const requirement = elementsNamed(clientDoc(x, document.state), "requirement")[0]?._item?.id;
  if (requirement === undefined) throw new Error("the corpus document holds no requirement");
  const deletesRequirement = (frame: DocumentFrame) =>
    frame.deletes.some(
      (range) =>
        range.client === requirement.client &&
        range.from <= requirement.clock &&
        requirement.clock < range.to
    );

  expect(buildsOn(rows.b.update, rows.invalid.range), "B builds on the invalid update").toBe(true);
  expect(parksOn(document.state, [rows.a.update, rows.b.update]), "B waits for it").toBe(true);
  expect(buildsOn(rows.a.update, rows.invalid.range), "A builds on nothing new").toBe(false);
  expect(parksOn(document.state, [rows.a.update]), "A applies to the stored state").toBe(false);
  for (const row of setAside) {
    expect(buildsOn(rows.d.update, row.range), "D builds on nothing the refusal sets aside").toBe(
      false
    );
  }
  expect(parksOn(document.state, [rows.d.update]), "D applies to the stored state").toBe(false);
  expect(rows.c.range.from, "C continues the invalid update's client after it").toBe(
    rows.invalid.range.to
  );
  expect(buildsOn(rows.c.update, rows.invalid.range), "C changes another block").toBe(false);
  expect(parksOn(document.state, [rows.a.update, rows.c.update]), "C waits for x's clocks").toBe(
    true
  );

  const context = await contextOn(browser, "a");
  try {
    const { page, transport } = await clockedPage(context);
    const refused = () => refusalCloses(transport).length > 0;
    if (mode === "update") {
      transport.holdClientFrames((frame) => !refused() && carriesClocks(frame, rows.d.range));
    } else {
      transport.holdClientFrames(
        (frame) => frame.sync === "update" && all.some((row) => carriesClocks(frame, row.range))
      );
    }
    await openWithPendingRows(page, document, [
      [x, [rows.a.update, rows.invalid.update, rows.c.update]],
      [y, [rows.d.update]],
      [z, [rows.b.update]],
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
      await transport.releaseClientFrames();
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
    expectRefusalClose(transport, refusedSocket);
    expect(statelessOn(transport, refusedSocket), "the refusal message names x's update").toEqual([
      refusalMessage([[x, rows.invalid.range.from]]),
    ]);
    const line = await refusalLogLine(document.id, x, CAUSES["1"]);

    await admittedSocket(transport, refusedSocket);
    const afterRefusal = lastFrameIndexThrough(transport, refusedSocket);
    await expect(connectionStatus(page)).toHaveAccessibleName(refusedLabel(3));
    await expect(page.getByTestId("kept-edits-link")).toBeVisible();
    await testInfo.attach(`${mode}-refusal-notice.png`, {
      body: await page.screenshot(),
      contentType: "image/png",
    });
    await holdsWhatTheServerKept(page, transport, document.id, {
      after: afterRefusal,
      kept: [rows.a, rows.d],
      setAside,
    });
    const markdown = await storedMarkdown(document.id);
    for (const words of [WORDS.b, WORDS.c, WORDS.listed])
      expect(markdown).not.toContain(words.trim());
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
    const readmittedPanel = await listedSetAside(page, document.id, setAside);
    await testInfo.attach(`${mode}-kept-edits.png`, {
      body: await readmittedPanel.tab.screenshot(),
      contentType: "image/png",
    });
    await readmittedPanel.tab.close();

    const beforeReload = lastFrameIndex(transport);
    const socketBeforeReload = lastSocket(transport);
    await page.reload();
    await admittedSocket(transport, socketBeforeReload);
    await expect(connectionStatus(page)).toHaveAccessibleName("connected");
    await holdsWhatTheServerKept(page, transport, document.id, {
      after: beforeReload,
      kept: [rows.a, rows.d],
      setAside,
    });
    await (await listedSetAside(page, document.id, setAside)).tab.close();
    await testInfo.attach(`${mode}-after-reload.png`, {
      body: await page.screenshot(),
      contentType: "image/png",
    });
    expect(refusalCloses(transport), "no later admission met a refusal").toHaveLength(1);
    expect(refusalLogLines("a", document.id), "one refusal line, still").toEqual([line]);
    await testInfo.attach(`${mode}-refusal.log`, { body: line, contentType: "text/plain" });
    if (mode === "update") {
      await secondRefusalAndDiscard(page, transport, testInfo, document, { line, rows });
    }
    await attachFrames(testInfo, mode, transport);
  } finally {
    await context.close();
  }
}

async function secondRefusalAndDiscard(
  page: Page,
  transport: DocumentTransport,
  testInfo: TestInfo,
  document: { readonly id: string },
  first: { readonly line: string; readonly rows: ReturnType<typeof caseOneRows> }
): Promise<void> {
  const { rows } = first;
  const firstSetAside = [rows.invalid, rows.b, rows.c];
  const memory = await editorMemory(page);
  const client = memory.clientID;
  const from = memory.state.get(client) ?? 0;
  const refusals = refusalCloses(transport).length;
  transport.holdClientFrames(
    (frame) =>
      refusalCloses(transport).length === refusals &&
      [...frame.clocks, ...frame.deletes].some(
        (clocks) => clocks.client === client && clocks.to > from
      )
  );
  await typeAtEnd(page, WORDS.e);
  await expect(documentEditor(page)).toContainText(WORDS.e);
  let e: Row | undefined;
  await expect
    .poll(
      async () => {
        const to = (await editorMemory(page)).state.get(client) ?? from;
        const own = (await pendingEditRows(page, document.id)).filter(
          (row) => row.key[1] === client && row.kind === undefined
        );
        if (own.length === 0 || to === from) return false;
        const update = Y.mergeUpdates(own.map((row) => row.update));
        e = { range: { client, from, to }, update, words: WORDS.e };
        return updateHolds(update, { client, from: to - 1, to });
      },
      { message: "the store holds E" }
    )
    .toBe(true);
  if (e === undefined) throw new Error("E is stored");
  const typed = e;
  expect(
    transport.heldClientFrames().some((frame) => carriesClocks(frame, typed.range)),
    "E's frames are held, unsent"
  ).toBe(true);

  const w = firstClient();
  const second = secondInvalidRow(await storedState(document.id), w);
  expect(buildsOn(typed.update, second.range), "E builds on nothing of the second row").toBe(false);
  await seedPendingEdits(page, document.id, w, [second.update]);
  await page.reload();
  await expect
    .poll(() => refusalCloses(transport).length, {
      message: "Dispatch A refused the second invalid row",
      timeout: 30_000,
    })
    .toBe(refusals + 1);
  const refusedSocket = refusalCloses(transport).at(-1)?.socket ?? -1;
  expectRefusalClose(transport, refusedSocket);
  expect(
    socketAnswers(transport, refusedSocket).find(({ frame }) => carriesClocks(frame, second.range))
      ?.status,
    "the server answered w's update 0"
  ).toBe(0);
  expect(statelessOn(transport, refusedSocket), "the refusal message names w's update").toEqual([
    refusalMessage([[w, second.range.from]]),
  ]);
  const line = await refusalLogLine(document.id, w, CAUSES["1"], 2);
  await admittedSocket(transport, refusedSocket);
  const afterRefusal = lastFrameIndexThrough(transport, refusedSocket);
  await expect(connectionStatus(page)).toHaveAccessibleName(refusedLabel(1));
  await expect(page.getByTestId("kept-edits-link")).toBeVisible();
  await testInfo.attach("second-refusal-notice.png", {
    body: await page.screenshot(),
    contentType: "image/png",
  });
  const setAside = [...firstSetAside, second];
  const kept = [rows.a, rows.d, typed];
  await holdsWhatTheServerKept(page, transport, document.id, {
    after: afterRefusal,
    kept,
    setAside,
  });
  expect(await storedMarkdown(document.id)).not.toContain(WORDS.second);

  await expect
    .poll(
      async () =>
        (await pendingEditRows(page, document.id)).some(
          (row) => row.parked !== true && updateHolds(row.update, typed.range)
        ),
      { message: "the server's acknowledgement of E retired E's rows", timeout: 30_000 }
    )
    .toBe(false);
  await storedSetAside(page, document.id, firstSetAside);
  await (await listedSetAside(page, document.id, setAside)).tab.close();

  const beforeReload = lastFrameIndex(transport);
  const socketBeforeReload = lastSocket(transport);
  await page.reload();
  await admittedSocket(transport, socketBeforeReload);
  await expect(connectionStatus(page)).toHaveAccessibleName("connected");
  await holdsWhatTheServerKept(page, transport, document.id, {
    after: beforeReload,
    kept,
    setAside,
  });
  expect(refusalCloses(transport), "no later admission met a refusal").toHaveLength(refusals + 1);
  expect(refusalLogLines("a", document.id), "two refusal lines").toEqual([first.line, line]);
  await testInfo.attach("second-refusal.log", { body: line, contentType: "text/plain" });

  const x = rows.invalid.range.client;
  const { panel, tab } = await listedSetAside(page, document.id, setAside);
  const entries = panel.getByTestId("kept-edit");
  const entry = entries.filter({ hasText: WORDS.listed });
  await expect(entry).toHaveCount(1);
  await expect(entry.getByRole("button", { name: "Apply to this document" })).toBeVisible();
  const others = await entries.filter({ hasNotText: WORDS.listed }).allTextContents();
  const storedBefore = await pendingEditRows(page, document.id);
  const entryRows = storedBefore.filter((row) => row.key[1] === x);
  for (const row of [rows.invalid, rows.c]) {
    expect(
      entryRows.some((pending) => updateHolds(pending.update, row.range)),
      `the entry's rows hold ${JSON.stringify(row.range)}`
    ).toBe(true);
  }
  const beforeDiscard = lastFrameIndex(transport);
  await entry.getByRole("button", { exact: true, name: "Discard" }).click();
  await expect(entry).toHaveCount(0);
  await expect(
    keptEditsPanel(tab).getByTestId("kept-edit"),
    "every other entry stays listed"
  ).toHaveText(others);
  await testInfo.attach("after-discard.png", {
    body: await tab.screenshot(),
    contentType: "image/png",
  });
  await tab.close();
  expect(
    (await pendingEditRows(page, document.id)).map((row) => row.key),
    "Discard removed the entry's rows from the store, and only those"
  ).toEqual(storedBefore.filter((row) => row.key[1] !== x).map((row) => row.key));
  await storedSetAside(page, document.id, [rows.b, second]);
  await runPageTimers(page);
  for (const row of setAside) {
    expect(
      transport.clientSendCounts(row.range, beforeDiscard),
      `the page sent nothing of ${JSON.stringify(row.range)} after the Discard`
    ).toEqual({ step2: 0, update: 0 });
  }
}

test.beforeEach(async () => {
  await createProject({ key: "REFUSE", name: "Refused updates" });
});

// SLOW(>=2s): two pages refused, each admitted again and reloaded, one of them refused a second
test("a refused pending row and the rows built on it are set aside and listed, the rest kept and sent, through a second refusal and a Discard", async ({
  browser,
}, testInfo) => {
  test.setTimeout(540_000);
  testInfo.annotations.push({
    description: JSON.stringify(await servingCommits()),
    type: "serving commits",
  });
  await Promise.all([
    refusedRow(browser, testInfo, "update"),
    refusedRow(browser, testInfo, "step2"),
  ]);
});

// SLOW(>=2s): two tabs, two refusals, and both tabs' timers run 30 s on before their sends are read.
test("a second tab restores the first tab's stored refused row, sends it once, sets it aside and sends nothing more; the open tab receives nothing of it", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const document = await seededDocument("A refused row restored by a second tab");
  const context = await contextOn(browser, "a");
  try {
    const first = await clockedPage(context);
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
    first.transport.holdClientFrames((frame) =>
      [...frame.clocks, ...frame.deletes].some(
        (clocks) => clocks.client === client && clocks.to > from
      )
    );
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
          (await pendingEditRows(second.page, document.id)).some(
            (row) => row.parked === true && updateHolds(row.update, range)
          ),
        { message: "the second tab set the row aside in the browser's store" }
      )
      .toBe(true);
    await storedSetAside(second.page, document.id, [{ range }]);
    expect(
      first.transport.serverFrames().some((frame) => carriesClocks(frame, range)),
      "the open tab received nothing of the refused update"
    ).toBe(false);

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
    await runPageTimers(first.page, second.page);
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
    await storedSetAside(second.page, document.id, [{ range }]);
    expect(await storedMarkdown(document.id)).not.toContain(WORDS.listed);
    expect(refusalCloses(second.transport)).toHaveLength(1);
    await testInfo.attach("second-tab-refusal.log", {
      body: refusalLogLines("a", document.id).join("\n"),
      contentType: "text/plain",
    });
    const lines = refusalLogLines("a", document.id);
    expect(lines[0], "the second tab's refusal is the first line").toBe(line);
    const fields = lines.map((logged) => processLogFields(logged));
    const connections = fields.map((logged) => wholeNumber(logged?.connection));
    expect(connections, "each refusal names a connection").toEqual([
      expect.any(Number),
      expect.any(Number),
    ]);
    expect(new Set(connections).size, "each refusal names its own tab's connection").toBe(2);
    for (const logged of fields)
      expect(wholeNumber(logged?.client), "each refusal names the refused Yjs client").toBe(client);
    await attachFrames(testInfo, "first-tab", first.transport);
    await attachFrames(testInfo, "second-tab", second.transport);
  } finally {
    await context.close();
  }
});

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
  const context = await contextOn(browser, "a");
  try {
    const { page, transport } = await clockedPage(context);
    await openWithPendingRows(page, document, [
      [x, [row.update]],
      [x + 1, [dependent.update]],
    ]);
    await expect
      .poll(() => refusalCloses(transport).length, {
        message: `Dispatch A refused case ${kind}`,
        timeout: 60_000,
      })
      .toBe(1);
    const refusedSocket = refusalCloses(transport)[0]?.socket ?? -1;
    expectRefusalClose(transport, refusedSocket);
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
    await admittedSocket(transport, refusedSocket);
    const afterRefusal = lastFrameIndexThrough(transport, refusedSocket);
    await expect(connectionStatus(page)).toHaveAccessibleName(refusedLabel(2));
    await testInfo.attach(`case-${kind}-notice.png`, {
      body: await page.screenshot(),
      contentType: "image/png",
    });
    await holdsWhatTheServerKept(page, transport, document.id, {
      after: afterRefusal,
      kept: [],
      setAside: [row, dependent],
    });
    const beforeReload = lastFrameIndex(transport);
    const socketBeforeReload = lastSocket(transport);
    await page.reload();
    await admittedSocket(transport, socketBeforeReload);
    await holdsWhatTheServerKept(page, transport, document.id, {
      after: beforeReload,
      kept: [],
      setAside: [row, dependent],
    });
    expect(refusalCloses(transport)).toHaveLength(1);
    expect(refusalLogLines("a", document.id)).toEqual([line]);
    await testInfo.attach(`case-${kind}-refusal.log`, { body: line, contentType: "text/plain" });
    await attachFrames(testInfo, `case-${kind}`, transport);
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): three documents refused at once, each admitted again and reloaded, each page's
test("a pending row past a depth bound (a node attribute nested 101 deep, a mark attribute nested 100 deep or a node 1,001 levels deep) is refused, and it and the row built on it are set aside and never sent again", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await Promise.all(
    (["7", "8", "9"] as const).map((kind) => refusedDepthRow(browser, testInfo, kind))
  );
});

// SLOW(>=2s): one document's row sent three times: by the restore, by a reconnect's SyncStep2 and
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
    await openWithPendingRows(page, document, [[x, [row.update]]]);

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
    const kept = async () => {
      const rows = await pendingEditRows(page, document.id);
      expect(
        rows.some(
          (pending) =>
            pending.parked !== true && Buffer.from(pending.update).equals(Buffer.from(row.update))
        ),
        "the store keeps the row's bytes, pending"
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
      Buffer.from(step2?.update ?? []).equals(Buffer.from(row.update)),
      "the reconnect's SyncStep2 carries the row's bytes"
    ).toBe(true);
    await kept();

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
