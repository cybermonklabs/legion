/** @stack real a page whose stored pending update the server refuses stops sending it, sets aside
 *  what builds on it, keeps its other edits and tells the person: the mounted document page
 *  restores each pending row in IndexedDB, Dispatch A judges it, and the page admits again and
 *  reloads, on two processes over one Postgres */
import { setTimeout as sleep } from "node:timers/promises";

import { DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX } from "@legion/contracts/dispatch-api-limits";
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
import { paragraphTexts, yjsStateOn } from "./process-hooks";
import { resetDatabase } from "./reset";
import { type Browser, type BrowserContext, expect, type Page, type TestInfo, test } from "./test";

/**
 * The document page's pending rows under the page-update check. Each row opens one document as
 * alice in a context pinned to Dispatch A, with the page's document sockets routed
 * (`documentTransport`) and its mounted editor exposed, and puts the edits of earlier pages of the
 * same browser into IndexedDB (`seedPendingEdits`) before the page admits, so the page's own
 * restore sends each row in an Update frame of its own. A refused row and the rows built on it are
 * set aside: kept in the store, marked so that no page sends them, and listed in the kept-edits
 * panel. Every row's update is built in Node with yjs from the document's stored state
 * (`GET .../_test/yjs-state`), as the page that made it would have.
 *
 * The document is pmdoc's `editor-frames-requirement` corpus file: a requirement holding a
 * paragraph, then the paragraphs `Before insertion.`, `Insertion slot.` and `After insertion.`.
 * It runs in two-process mode alone (`bun run e2e:multiprocess`): it reads Dispatch A's log
 * (`processLogLines`) and its rooms (`yjsStateOn`).
 */

/** Where a page has settled after a refusal and must send nothing it set aside for `QUIET_MS`:
 *  after its re-admission and after its reload, then, on the page that is refused a second time,
 *  after the second re-admission, after the reload after it and after the Discard. */
type Stage = "admitted" | "reloaded" | "admitted again" | "reloaded again" | "discarded";

/** What a row's flow waits on at a stage: the end of that stage's window (`SharedQuiet`). */
type Quiet = (stage: Stage) => Promise<void>;

/** What a row's flow opens its browser context with: one pinned to Dispatch A, which the shared
 *  group's hook closes once it has kept what the row needs of it (`runRow`). */
type Open = () => Promise<BrowserContext>;

/** What a flow attaches through. The shared group's hook keeps each row's attachments until that
 *  row's own test attaches them (`runRow`, `replay`). */
type Attach = Pick<TestInfo, "attach">;

/** A promise and the call that resolves it, as `Promise.withResolvers` answers them. */
type Latch = { readonly promise: Promise<void>; readonly resolve: () => void };

/**
 * The windows the shared group's rows watch their pages in, one for each stage, which every flow
 * that reaches the stage shares. A stage's window starts once each flow expected there has reached
 * it, or has finished or failed before it, and lasts `QUIET_MS` of real time. A flow that reached
 * the stage earlier waits for the others and does nothing meanwhile, so each page is watched for at
 * least `QUIET_MS` after its own re-admission or reload, and its sends are counted to the window's
 * end (`sentInWindow`). A flow alone at a stage has a window of its own: the refused row's page
 * alone goes on to a second refusal and a Discard, each after the window before it. Every flow
 * reaches its stages in `Stage`'s order.
 */
class SharedQuiet {
  readonly #stages = new Map<
    Stage,
    { expected: Set<string>; begun: boolean; starts: Latch; ends: Latch }
  >();

  constructor(flows: Readonly<Record<string, readonly Stage[]>>) {
    for (const [flow, stages] of Object.entries(flows)) {
      for (const stage of stages) {
        let window = this.#stages.get(stage);
        if (window === undefined) {
          window = {
            begun: false,
            ends: Promise.withResolvers<void>(),
            expected: new Set(),
            starts: Promise.withResolvers<void>(),
          };
          this.#stages.set(stage, window);
        }
        window.expected.add(flow);
      }
    }
  }

  /** `flow` has reached `stage`: answers the start of the stage's window and its end. */
  arrive(flow: string, stage: Stage): { started: Promise<void>; ended: Promise<void> } {
    const window = this.#stages.get(stage);
    if (window === undefined || !window.expected.delete(flow)) {
      throw new Error(`${flow} has no window to wait for at ${stage}`);
    }
    this.#start(stage);
    return { ended: window.ends.promise, started: window.starts.promise };
  }

  /** `flow` has finished or failed: no window waits for it any longer. */
  leave(flow: string): void {
    for (const [stage, window] of this.#stages) {
      if (window.expected.delete(flow)) this.#start(stage);
    }
  }

  #start(stage: Stage): void {
    const window = this.#stages.get(stage);
    if (window === undefined || window.begun || window.expected.size > 0) return;
    window.begun = true;
    window.starts.resolve();
    // The stage's window, QUIET_MS of real time in which no page of the stage may send any row
    // it set aside: a span of the real clock is what the check counts a page's sends over.
    void sleep(QUIET_MS).then(() => window.ends.resolve());
  }
}

/**
 * A row's own time in the shared group, the bound its test gave its flows when it ran them alone.
 * It runs while one of the row's flows works or watches a window, and stands still while each of
 * the row's flows still running waits for another row's flow to reach a stage, so no row spends
 * its time on another's work. `expired` answers once the row has spent it all.
 *
 * At every moment one row's time runs: of the flows waiting at a stage, those at the earliest one
 * wait for a flow that is still working, or are in its window. The rows' bounds together are then
 * a bound on all their flows.
 */
class RowClock {
  readonly expired: Promise<void>;
  readonly #expire: () => void;
  #left: number;
  #since: number | undefined;
  #timer: ReturnType<typeof setTimeout> | undefined;
  #running = 0;
  #waiting = 0;

  constructor(bound: number) {
    const { promise, resolve } = Promise.withResolvers<void>();
    this.expired = promise;
    this.#expire = resolve;
    this.#left = bound;
  }

  /** A flow of the row has started (1) or settled (-1). */
  running(change: 1 | -1): void {
    this.#running += change;
    this.#tick();
  }

  /** A flow of the row has begun (1) or ended (-1) a wait for other flows to reach its stage. */
  waiting(change: 1 | -1): void {
    this.#waiting += change;
    this.#tick();
  }

  #tick(): void {
    const runs = this.#waiting < this.#running;
    if (runs && this.#since === undefined) {
      this.#since = performance.now();
      this.#timer = setTimeout(this.#expire, this.#left);
    } else if (!runs && this.#since !== undefined) {
      clearTimeout(this.#timer);
      this.#left -= performance.now() - this.#since;
      this.#since = undefined;
    }
  }
}

/** What `transport.clientSendCounts` counts of `range` after the frame numbered `after`, up to
 *  and with the frame numbered `through`: the last one before the page's window ended. */
function sentInWindow(
  transport: DocumentTransport,
  range: ClientClockRange,
  after: number,
  through: number
): { step2: number; update: number } {
  const all = transport.clientSendCounts(range, after);
  const later = transport.clientSendCounts(range, through);
  return { step2: all.step2 - later.step2, update: all.update - later.update };
}

const SEED = fixture("editor-frames-requirement").markdown;
const REQUIREMENT_BODY = "Edit the requirement body.";

/** The words each row of `caseOneRows` and the rows after it add, so the stored text, the page
 *  and the kept-edits panel say which landed and which were set aside. */
const WORDS = {
  a: " A was kept.",
  b: " B was refused.",
  c: " C was refused.",
  d: " D was kept.",
  e: "E was kept.",
  listed: "A listed line.",
  second: "A second listed line.",
} as const;

/** The connection dot's name once the page admitted again after a refusal that cost `dropped` of
 *  the person's edits, each kept in the browser: its state, then the refusal's notice
 *  (`web/src/features/doc/connection.ts`, `refusedNotice` and `connectionLabel`). */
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

/** The page's connection dot, whose name is its state and any pending-edit notice
 *  (`ConnectionDot.tsx`). */
function connectionStatus(page: Page) {
  return page.getByRole("status", { name: /^(connected|offline|Connecting to the document…)/u });
}

/** A Yjs client id for an earlier page of this browser, below 2^31 so the next one is too. */
function earlierClient(): number {
  return 0x100000 + Math.floor(Math.random() * 0x40000000);
}

/** A Yjs client id below 256, under each one a page draws (`random.uint32`) but about one in 16
 *  million, so the store, which restores rows in key order, restores its rows before a page's
 *  own. */
function firstClient(): number {
  return 1 + Math.floor(Math.random() * 255);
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
 *  Give the clients in ascending order, the store's. Answers the rows' keys. */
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

/** One pending row: the update, the clocks of its client it takes, and the text it inserts, which
 *  the server stores once it keeps the row and the kept-edits panel shows once it is set aside.
 *  `drawn` marks a row whose text the editor shows while the page holds it: a list inside a
 *  requirement or a paragraph, which the editor draws nowhere, is not. */
interface Row {
  readonly update: Uint8Array;
  readonly range: ClientClockRange;
  readonly words?: string;
  readonly drawn?: true;
}

/** The text of the paragraph of the first list item of the first bullet list `doc` holds. */
function listedText(doc: Y.Doc): Y.XmlText {
  const [list] = elementsNamed(doc, "bullet_list");
  const text = (list?.get(0) as Y.XmlElement | undefined)?.get(0);
  const words = text instanceof Y.XmlElement ? text.get(0) : undefined;
  if (!(words instanceof Y.XmlText)) throw new Error("the document holds no listed text");
  return words;
}

/** A bullet list of one item holding `words`, inserted at the end of `parent`'s children: what no
 *  requirement and no paragraph admits. */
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

/** Five pending rows, built from `state`: A, an ordinary edit of client `x`; the invalid update, a
 *  bullet list inside the requirement, by `x` after A; B, client `z`'s text in the list's item,
 *  made on what `x` had made through the invalid update; C, `x`'s text in another block after the
 *  invalid update; and D, client `y`'s edit after all of them of a block that stood before the
 *  invalid update. */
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

/** A second invalid pending row of client `w`, built from `state`: a bullet list inside the
 *  paragraph `Insertion slot.`, another block than the requirement. */
function secondInvalidRow(state: Uint8Array, w: number): Row {
  const doc = clientDoc(w, state);
  const row = changeOf(doc, () => {
    const paragraph = paragraphText(doc, "Insertion slot.").parent;
    if (!(paragraph instanceof Y.XmlElement)) throw new Error("the slot's text has no paragraph");
    insertList(paragraph, WORDS.second);
  });
  return { ...row, words: WORDS.second };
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
 *  nested 100 deep; a node 1,001 levels deep. For each refused kind, a dependent row of client
 *  `x + 1`, made on the row, builds on what it inserts, so only the page's refusal closure sets it
 *  aside. `refusedAt` is the smallest clock the server refuses: for the deep-node update, the 999
 *  quotes and the paragraph stand within the depth bound, and the text, at level 1,001, is the
 *  first node past it.
 */
function depthRows(kind: "6" | "7" | "8" | "9", state: Uint8Array, x: number) {
  const doc = clientDoc(x, state);
  const other = () => clientDoc(x + 1, Y.encodeStateAsUpdate(doc));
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
      const next = other();
      const dependent = changeOf(next, () =>
        firstParagraph(next).paragraph.setAttribute("nested", "replaced")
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
      const next = other();
      const dependent = changeOf(next, () => firstParagraph(next).text.insert(0, "Linked: "));
      return { dependent, refusedAt: row.range.from, row };
    }
    case "9": {
      // 999 quotes, one inside another, at the start of the document, a paragraph inside the last
      // at level 1,000 and its text at level 1,001, past MaxTreeDepth.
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
        // From the outermost quote, 998 steps down reach the last quote and one more its paragraph.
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

/** The cause each refused case's log line names (`pmdoc`'s error, after the check's prefix). */
const CAUSES = {
  "1": "bullet_list",
  "7": "nests more than 100 arrays and objects",
  "8": "nests more than 99 arrays and objects",
  "9": "a node 1001 levels deep",
} as const;

/** Waits for the `count`th refusal log line of `room` on Dispatch A and checks it names the room,
 *  a connection, the refused client and `cause`; answers it. */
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
  expect(line, "the line names the connection").toMatch(/ connection=\d+(?:\s|$)/u);
  expect(line, "the line names the refused Yjs client").toMatch(
    new RegExp(` client=${client}(?:\\s|$)`, "u")
  );
  expect(line, "the line names the cause").toContain(cause);
  expect(line, "the line carries the error").toMatch(/ error=\S/u);
  return line;
}

/** The refusal's close, as the page's transport acts on it: the server closes the socket with code
 *  4413 and reason `DOC_UPDATE_REFUSED`. */
function expectRefusalClose(transport: DocumentTransport, socket: number): void {
  expect(
    transport.closes().filter((close) => close.socket === socket),
    `the server closed socket ${socket} with the refusal's close`
  ).toEqual([{ by: "server", code: 4413, reason: "DOC_UPDATE_REFUSED", socket }]);
}

/** Checks that every row of `setAside` is in the page's store as a set-aside row: at least one
 *  stored row holds it, and each stored row that holds it is marked as one that parks. */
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

/** Opens the kept-edits panel of document `artifactId` from the Inbox's line in a new tab of
 *  `page`'s context, so the Inbox lists the document, and checks that an entry of it shows the
 *  text each row of `setAside` inserts; answers the tab and the panel. */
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

/** Checks that what the page holds in memory, in its document's text and in its pending store, and
 *  what it sends, keeps `kept` and sets aside each of `setAside`, from the frame numbered `after`
 *  to the end of its stage's window (`quiet`); that the server stores the text of each of `kept`;
 *  and that the page shows what Dispatch A's room holds. */
async function holdsWhatTheServerKept(
  page: Page,
  transport: DocumentTransport,
  artifactId: string,
  {
    after,
    kept,
    quiet,
    setAside,
  }: { after: number; kept: readonly Row[]; quiet: () => Promise<void>; setAside: readonly Row[] }
): Promise<void> {
  // The editor the refusal replaced held the set-aside rows: only the editor of the admission
  // after it can pass this.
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
  // The page has settled on what the server kept; what it must not do now is send any of
  // the set-aside rows, which only a watch of this length shows.
  await quiet();
  const through = lastFrameIndex(transport);
  for (const row of setAside) {
    expect(
      sentInWindow(transport, row.range, after, through),
      `the page sent nothing of ${JSON.stringify(row.range)} in ${QUIET_MS / 1000} s`
    ).toEqual({ step2: 0, update: 0 });
  }
  const afterQuiet = await editorMemory(page);
  for (const row of setAside) expect(memoryHolds(afterQuiet, row.range)).toBe(false);
  await storedSetAside(page, artifactId, setAside);
}

/**
 * Runs the refusal of a pending row that puts a bullet list inside the requirement, with rows A,
 * B, C and D around it (`caseOneRows`). `update`: the restore sends each row in an Update frame of
 * its own and D's frame is held until the refusal. `step2`: the restore's five frames are held, the
 * socket is severed and the held frames dropped with it, so the reconnect's SyncStep2 carries all
 * five together. The update mode goes on to a second refusal and a Discard
 * (`secondRefusalAndDiscard`).
 */
async function refusedRow(
  open: Open,
  testInfo: Attach,
  mode: "update" | "step2",
  quiet: Quiet
): Promise<void> {
  const document = await seededDocument(`A refused pending row in ${mode} frames`);
  const x = earlierClient();
  const y = x + 1;
  const z = x + 2;
  const rows = caseOneRows(document.state, x, y, z);
  const all = [rows.a, rows.invalid, rows.b, rows.c, rows.d];
  const setAside = [rows.invalid, rows.b, rows.c];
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

  // Before anything is sent: B, another client's edit, builds on the invalid update, A and D do
  // not, and C is the invalid update's client continuing after it in another block.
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

  const context = await open();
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
    // Stops holding the rows' frames, so the reconnect's go out; the held ones went with the
    // severed socket.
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

  // The page admits again by itself, says what the refusal cost and that it keeps it, and
  // offers its kept-edits panel.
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
    quiet: () => quiet("admitted"),
    setAside,
  });
  const markdown = await storedMarkdown(document.id);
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
  const readmittedPanel = await listedSetAside(page, document.id, setAside);
  await testInfo.attach(`${mode}-kept-edits.png`, {
    body: await readmittedPanel.tab.screenshot(),
    contentType: "image/png",
  });
  await readmittedPanel.tab.close();

  // A reload restores nothing of the set-aside rows and sends none of them either.
  const beforeReload = lastFrameIndex(transport);
  const socketBeforeReload = lastSocket(transport);
  await page.reload();
  await admittedSocket(transport, socketBeforeReload);
  await expect(connectionStatus(page)).toHaveAccessibleName("connected");
  await holdsWhatTheServerKept(page, transport, document.id, {
    after: beforeReload,
    kept: [rows.a, rows.d],
    quiet: () => quiet("reloaded"),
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
    await secondRefusalAndDiscard(page, transport, testInfo, document, { line, rows }, quiet);
  }
  await attachFrames(testInfo, mode, transport);
}

/**
 * After `refusedRow`'s first refusal, on the same page: an edit E, typed and held unsent, and a
 * second refusal, of another invalid row on another block, at the reload that restores E. E is held
 * through that refusal and reaches the server after it, and once the server has acknowledged it
 * the first refusal's rows are still set aside and listed. Last, the Discard of the panel's entry
 * that holds the refused update's text removes that entry's rows alone, and the page still sends
 * nothing it set aside.
 */
async function secondRefusalAndDiscard(
  page: Page,
  transport: DocumentTransport,
  testInfo: Attach,
  document: { readonly id: string },
  first: { readonly line: string; readonly rows: ReturnType<typeof caseOneRows> },
  quiet: Quiet
): Promise<void> {
  const { rows } = first;
  const firstSetAside = [rows.invalid, rows.b, rows.c];
  const memory = await editorMemory(page);
  const client = memory.clientID;
  const from = memory.state.get(client) ?? 0;
  const refusals = refusalCloses(transport).length;
  // E's frames are held until the second refusal's close, on this page and on the reloaded one,
  // so E is unsent through that refusal and the page sends it again only from its store.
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

  // w's row is restored before E's, so the held E comes after it on the reloaded page's socket.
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
    quiet: () => quiet("admitted again"),
    setAside,
  });
  expect(await storedMarkdown(document.id)).not.toContain(WORDS.second);

  // The server's acknowledgement of E leaves the first refusal's rows set aside and listed.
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
    quiet: () => quiet("reloaded again"),
    setAside,
  });
  expect(refusalCloses(transport), "no later admission met a refusal").toHaveLength(refusals + 1);
  expect(refusalLogLines("a", document.id), "two refusal lines").toEqual([first.line, line]);
  await testInfo.attach("second-refusal.log", { body: line, contentType: "text/plain" });

  // Discard of the entry that holds the refused update's text: the rows of x left in the store,
  // the invalid update's and C's, follow each other, so they are one entry (`kept-text.ts`,
  // `entriesOf`); B's and the second row's are entries of their own.
  const x = rows.invalid.range.client;
  const { panel, tab } = await listedSetAside(page, document.id, setAside);
  const entries = panel.getByTestId("kept-edit");
  const entry = entries.filter({ hasText: WORDS.listed });
  await expect(entry).toHaveCount(1);
  const discarded = await entry.textContent();
  const others = (await entries.allTextContents()).filter((text) => text !== discarded);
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
  // What the page must not do after the Discard is send a row it still sets aside, which only a
  // watch of this length shows.
  await quiet("discarded");
  const through = lastFrameIndex(transport);
  for (const row of setAside) {
    expect(
      sentInWindow(transport, row.range, beforeDiscard, through),
      `the page sent nothing of ${JSON.stringify(row.range)} after the Discard`
    ).toEqual({ step2: 0, update: 0 });
  }
}

/** Two tabs of one context and the refused row the first one stored: the second tab restores it,
 *  sends it once and sets it aside, then the first tab's own frame goes out and is refused on its
 *  socket too, and neither tab sends the row a third time through the stage's window. */
async function secondTabRow(open: Open, testInfo: Attach, quiet: Quiet): Promise<void> {
  const document = await seededDocument("A refused row restored by a second tab");
  const context = await open();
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
  expect(statelessOn(second.transport, refusedSocket)).toEqual([refusalMessage([[client, from]])]);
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
  await quiet("admitted");
  const secondThrough = lastFrameIndex(second.transport);
  const firstThrough = lastFrameIndex(first.transport);
  expect(
    sentInWindow(second.transport, range, afterSecond, secondThrough),
    "the second tab, after"
  ).toEqual({ step2: 0, update: 0 });
  expect(
    sentInWindow(first.transport, range, afterFirst, firstThrough),
    "the first tab, after"
  ).toEqual({ step2: 0, update: 0 });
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
  expect(
    new Set(lines.map((logged) => / connection=(\d+)/u.exec(logged)?.[1])).size,
    "each refusal names its own tab's connection"
  ).toBe(2);
  for (const logged of lines) expect(logged).toMatch(new RegExp(` client=${client}(?:\\s|$)`, "u"));
  await attachFrames(testInfo, "first-tab", first.transport);
  await attachFrames(testInfo, "second-tab", second.transport);
}

/** One depth case refused as one pending row with one dependent row of another client after it:
 *  the refusal message, the close, the log line with its cause, the set-aside of both rows, and no
 *  send of either after the re-admission and after a reload. */
async function refusedDepthRow(
  open: Open,
  testInfo: Attach,
  kind: "7" | "8" | "9",
  quiet: Quiet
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
  const context = await open();
  const { page, transport } = await routedPage(context);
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
    quiet: () => quiet("admitted"),
    setAside: [row, dependent],
  });
  const beforeReload = lastFrameIndex(transport);
  const socketBeforeReload = lastSocket(transport);
  await page.reload();
  await admittedSocket(transport, socketBeforeReload);
  await holdsWhatTheServerKept(page, transport, document.id, {
    after: beforeReload,
    kept: [],
    quiet: () => quiet("reloaded"),
    setAside: [row, dependent],
  });
  expect(refusalCloses(transport)).toHaveLength(1);
  expect(refusalLogLines("a", document.id)).toEqual([line]);
  await testInfo.attach(`case-${kind}-refusal.log`, { body: line, contentType: "text/plain" });
  await attachFrames(testInfo, `case-${kind}`, transport);
}

/** What a flow attaches beside a name: `TestInfo.attach`'s options. */
interface AttachOptions {
  body?: string | Buffer;
  contentType?: string;
  path?: string;
}

/** One row's flows as the shared group's hook ran them: what they attached and, for a row that
 *  failed, what Playwright keeps of a failed test's contexts (`keepFailure`); the contexts they
 *  opened; and the row's error: the first one a flow threw, or its running past its time. */
interface Outcome {
  readonly attachments: readonly (readonly [string, AttachOptions])[];
  readonly contexts: readonly BrowserContext[];
  readonly error?: { readonly thrown: unknown };
}

/** How long a flow of a row that has spent its time has to stop once its contexts are closed: a
 *  little over its longest wait that a closed page does not end, a 30 s poll of a socket's log. */
const STOP_MS = 35_000;

/** Keeps of a failed row's context what Playwright keeps of a failed test's context
 *  (playwright.config.ts's `screenshot` and `trace`), each written to the file `file` names: a
 *  screenshot of each of its pages, and the trace Playwright has recorded of it since it opened.
 *  Playwright records that trace for the test whose hook this is, so the chunk is stopped here and
 *  another started, which Playwright's own stop at the context's close takes. What could not be
 *  kept is noted instead. */
async function keepFailure(
  context: BrowserContext,
  file: (name: string) => string,
  attach: Attach["attach"]
): Promise<void> {
  for (const [index, page] of context.pages().entries()) {
    const path = file(`page-${index}.png`);
    await page.screenshot({ path, timeout: 5_000 }).then(
      () => attach("screenshot", { contentType: "image/png", path }),
      (error: unknown) => attach("screenshot not kept", { body: String(error) })
    );
  }
  const path = file("trace.zip");
  const unrecorded = await context.tracing.stopChunk({ path }).then(
    () => undefined,
    (error: unknown) => error
  );
  if (unrecorded !== undefined) {
    await attach("trace not kept", { body: String(unrecorded) });
    return;
  }
  await context.tracing.startChunk();
  await attach("trace", { contentType: "application/zip", path });
}

/**
 * Runs one row's flows at once, each under its own name in `quiet` and all within the row's own
 * time (`RowClock`), and keeps for the row's own test what they attach (`replay`). A flow that
 * fails leaves every window it had still to reach, so no other flow waits for it, and its contexts
 * are kept (`keepFailure`) and closed at once. Once the row's time is spent, each of its flows
 * still running is stopped the same way, its waits for a window cut short, and has `STOP_MS` to
 * settle. The other flows' contexts close once every flow has settled, kept first if the row
 * failed. `label` names the row's kept files under the hook's output directory.
 */
async function runRow(
  { browser, testInfo }: { browser: Browser; testInfo: TestInfo },
  quiet: SharedQuiet,
  { bound, label }: { bound: number; label: string },
  flows: Readonly<Record<string, (open: Open, testInfo: Attach, quiet: Quiet) => Promise<void>>>
): Promise<Outcome> {
  const attachments: (readonly [string, AttachOptions])[] = [];
  const kept: Attach = {
    attach: async (name, options = {}) => {
      attachments.push([name, options]);
    },
  };
  const clock = new RowClock(bound);
  const outOfTime = clock.expired.then(() => {
    throw new Error(`the row has spent its ${bound / 1000} s`);
  });
  // It ends the wait of a flow that is waiting for a window when the row's time is spent. The row
  // fails with `late` then, so no flow has to answer the rejection itself.
  void outOfTime.catch(() => undefined);
  const contexts: BrowserContext[] = [];
  const open = new Set<BrowserContext>();
  let failed = false;
  let failure: { thrown: unknown } | undefined;
  const late: string[] = [];

  const close = async (context: BrowserContext) => {
    if (!open.delete(context)) return;
    if (failed) {
      const at = `${label}-${contexts.indexOf(context)}`;
      await keepFailure(context, (name) => testInfo.outputPath(`${at}-${name}`), kept.attach);
    }
    await context.close();
  };

  await Promise.all(
    Object.entries(flows).map(async ([name, flow]) => {
      const own: BrowserContext[] = [];
      let reached: Stage | undefined;
      clock.running(1);
      const settled = flow(
        async () => {
          const context = await contextOn(browser, "a");
          contexts.push(context);
          own.push(context);
          open.add(context);
          return context;
        },
        kept,
        async (stage) => {
          const window = quiet.arrive(name, stage);
          reached = stage;
          clock.waiting(1);
          try {
            await Promise.race([window.started, outOfTime]);
          } finally {
            clock.waiting(-1);
          }
          await Promise.race([window.ended, outOfTime]);
        }
      ).then(
        () => ({ thrown: undefined, threw: false }),
        (thrown: unknown) => ({ thrown, threw: true })
      );
      try {
        const first = await Promise.race([settled, clock.expired.then(() => undefined)]);
        if (first === undefined) {
          failed = true;
          quiet.leave(name);
          for (const context of own) await close(context);
          // A bound, not a reading: a flow whose contexts are closed has stopped by then unless
          // something other than its page holds it, which the row's error then names.
          const bounded = sleep(STOP_MS).then(() => false);
          const stopped = await Promise.race([settled.then(() => true), bounded]);
          const where =
            reached === undefined
              ? "before its first window"
              : `after it reached the ${reached} window`;
          const still = stopped
            ? ""
            : `, still running ${STOP_MS / 1000} s after its contexts closed`;
          late.push(`${name} ${where}${still}`);
        } else if (first.threw) {
          failure ??= { thrown: first.thrown };
          failed = true;
          quiet.leave(name);
          for (const context of own) await close(context);
        }
      } finally {
        quiet.leave(name);
        clock.running(-1);
      }
    })
  );
  for (const context of contexts) await close(context);
  const error =
    failure ??
    (late.length === 0
      ? undefined
      : { thrown: new Error(`the row ran past its ${bound / 1000} s: ${late.join("; ")}`) });
  return error === undefined ? { attachments, contexts } : { attachments, contexts, error };
}

/** Attaches to the row's own test what its flows kept and fails it with their error; else checks
 *  that the hook closed in the worker's browser every context they opened. */
async function replay(outcome: Outcome, browser: Browser, testInfo: TestInfo): Promise<void> {
  for (const [name, options] of outcome.attachments) await testInfo.attach(name, options);
  if (outcome.error !== undefined) throw outcome.error.thrown;
  expect(
    browser.contexts().filter((context) => outcome.contexts.includes(context)),
    "the row's flows left no context open"
  ).toHaveLength(0);
}

// The three rows' pages run at once in the hook, each refused, admitted again and reloaded, and
// watched for 30 s in windows the rows share; the refused row's page goes on alone through a
// second refusal and a Discard, three windows more, one after another. The hook holds that time,
// and each row then reads its own outcome in milliseconds.
test.describe(() => {
  // The rows run in order in the worker that ran the hook, each on what the hook kept for it, and a
  // row that fails fails alone: Playwright runs the rows after it in a new worker, which runs the
  // hook again.
  test.describe.configure({ mode: "default" });
  test.use({
    // No reset before each row: the hook empties the database once, before every row's flows.
    // Playwright refuses a first argument that is not a destructuring pattern.
    // biome-ignore lint/correctness/noEmptyPattern: the override takes no fixture.
    freshDatabase: async ({}, use) => {
      await use(undefined);
    },
  });

  let refused: Outcome;
  let secondTab: Outcome;
  let depth: Outcome;

  test.beforeAll(async ({ browser }, testInfo) => {
    // Each row's own time is the timeout its test had when it ran its flows alone.
    const bounds = { depth: 240_000, refused: 540_000, secondTab: 180_000 };
    // At every moment one row's own time runs (`RowClock`), so the rows' bounds together bound
    // their flows. Each row may then take `STOP_MS` to stop its flows, and a minute holds the
    // reset and the screenshots and traces of a row that failed.
    test.setTimeout(bounds.depth + bounds.refused + bounds.secondTab + 3 * STOP_MS + 60_000);
    await resetDatabase();
    await createProject({ key: "REFUSE", name: "Refused updates" });
    const once = ["admitted", "reloaded"] as const;
    const quiet = new SharedQuiet({
      "case 7": once,
      "case 8": once,
      "case 9": once,
      "second tab": ["admitted"],
      step2: once,
      update: [...once, "admitted again", "reloaded again", "discarded"],
    });
    const hook = { browser, testInfo };
    [refused, secondTab, depth] = await Promise.all([
      runRow(
        hook,
        quiet,
        { bound: bounds.refused, label: "refused" },
        {
          step2: (open, attach, own) => refusedRow(open, attach, "step2", own),
          update: (open, attach, own) => refusedRow(open, attach, "update", own),
        }
      ),
      runRow(
        hook,
        quiet,
        { bound: bounds.secondTab, label: "second-tab" },
        { "second tab": secondTabRow }
      ),
      runRow(
        hook,
        quiet,
        { bound: bounds.depth, label: "depth" },
        {
          "case 7": (open, attach, own) => refusedDepthRow(open, attach, "7", own),
          "case 8": (open, attach, own) => refusedDepthRow(open, attach, "8", own),
          "case 9": (open, attach, own) => refusedDepthRow(open, attach, "9", own),
        }
      ),
    ]);
  });

  test("a refused pending row and the rows built on it are set aside and listed, the rest kept and sent, through a second refusal and a Discard", async ({
    browser,
  }, testInfo) => {
    testInfo.annotations.push({
      description: JSON.stringify(await servingCommits()),
      type: "serving commits",
    });
    await replay(refused, browser, testInfo);
  });

  test("a second tab restores the first tab's stored refused row, sends it once, sets it aside and sends nothing more; the open tab receives nothing of it", async ({
    browser,
  }, testInfo) => {
    await replay(secondTab, browser, testInfo);
  });

  test("a pending row past a depth bound (a node attribute nested 101 deep, a mark attribute nested 100 deep or a node 1,001 levels deep) is refused, and it and the row built on it are set aside and never sent again", async ({
    browser,
  }, testInfo) => {
    await replay(depth, browser, testInfo);
  });
});

// SLOW(>=2s): one document's row sent three times: by the restore, by a reconnect's SyncStep2 and
// by the restore after a reload.
test("a pending row the decoder cannot read (a node attribute of 101 arrays around a scalar) gets SyncStatus(0), no refusal message and no close, and is kept, through a reconnect and a reload", async ({
  browser,
}, testInfo) => {
  test.setTimeout(120_000);
  await createProject({ key: "REFUSE", name: "Refused updates" });
  const document = await seededDocument("An unreadable node attribute as a pending row");
  const x = earlierClient();
  const { row } = depthRows("6", document.state, x);
  const context = await contextOn(browser, "a");
  try {
    const { page, transport } = await routedPage(context);
    await openWithPendingRows(page, document, [[x, [row.update]]]);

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
    /** The row is still the page's: in its store with the same bytes and not set aside, and in the
     *  memory of its editor, once one is mounted: the provider can restore the row, and the server
     *  answer it, before the page mounts its editor. */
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

    // A reconnect sends what the server lacks in its SyncStep2: the row's same bytes.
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
