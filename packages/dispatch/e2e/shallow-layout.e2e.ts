/** Every Markdown document of the pmdoc corpus but the seven deep ones (`DEEP_DOCUMENTS`, which
 *  also names the two documents made from deep ones with headings, so they are left out here),
 *  stored as an issue's spec and opened on the page of its version 1 at both a 1280 by 720 window
 *  and a 390 by 844 window, at the base (`e2e/nesting-layout.ts`, "THE BASE") and at the head.
 *
 *  At each window a document is kept where the base draws it within the layout rule
 *  (`measureLayout`, `e2e/layout-measure.ts`) with twenty zeros of room for every text block that
 *  holds text, which are steps 1 and 3 of `e2e/deep-layout.e2e.ts`: step 3 reads only text the
 *  page draws, and an inline text block's room on its line (`TextBox`). A block the page does not
 *  draw, such as an ask's options its card folds, still counts in every block's box and in the
 *  tree the page must draw. Every other document is left out, and the row records why. Each block
 *  of a kept document must draw at the head within 1 px of the box the base draws it in. A control
 *  holds that comparison able to fail: the head's page with every list's and quote's indent moved
 *  by 2 px must part from the base on each kept document that draws a list item or a quote's
 *  block.
 *
 *  A document is left out only for what the base draws, or where the server refuses one of the
 *  texts `REFUSED_TEXTS` names, which neither build can then draw. Every other fault fails the
 *  row, with another build as the base or without one: a failure to store the document, a failed
 *  read of the tree the server stores for it, a page that draws no version of it, and a head that
 *  draws another tree than the server stores.
 *
 *  Each page opens the document afresh at each window, sized to that window before it loads
 *  (`drawVersion`), and records the size and the time origin of every document it loads, so a
 *  reading at a window of a document loaded at another size, or loaded for an earlier window,
 *  fails the row (`checkLoad`). After each load the row waits once for the document's blocks to
 *  hold still (`settledBlocks`). A read after a change of the page's styles, the nesting gates
 *  taken out or the control's 2 px put on, is one read after the frames that follow the change:
 *  `getBoundingClientRect` lays the page out before it answers. In the default mode the settled
 *  read is the head's, and the base's is read on the same page with the gates taken out; after
 *  the base's read and the control's, the head's blocks are read once more, and a pair whose two
 *  reads of the head part is read again on a fresh load (`compareOnHead`). With another build as
 *  the base, the head's page opens the document only at the windows where the base keeps it, in
 *  the order the base's page did.
 *
 *  The documents are split over `PARTS` rows by their place in the corpus's sorted order, so the
 *  legs of the lane share them. Each document runs under a deadline the row holds for both windows
 *  (`deadlineStep`), and a document that misses it is a failure and leaves the next document pages
 *  of its own.
 *  Each row attaches its record: for each document and window, whether it was kept and why not, its
 *  block count, each difference and the control's outcome, and the counts kept and left out.
 *
 *  A part's own documents may hold no list or quote the base keeps at a window, so the control row
 *  holds the 2 px control to the whole corpus: it reads the documents whose tree holds a list or a
 *  quote, in the corpus's order and as a part does, until at each window the control has parted a
 *  kept document from the base, and fails where the corpus runs out first. The boxless control
 *  holds that step 3 passes over `ask`'s folded options, still reports its question drawn 0 px
 *  wide, and reads it drawn through a `display: contents` paragraph. The task control holds that
 *  `tasks` is kept as drawn and that step 3 reports its inline paragraphs where a box beside them
 *  leaves their line short of twenty zeros in an item that is wide enough. The load control holds
 *  that `checkLoad` refuses a page loaded at 1280 by 720 and then resized to 390 by 844.
 *  The independent-base control covers the real-base branch the head-as-base mode cannot: a
 *  fitting base's different source tree must not hide a 2 px change of the head's geometry.
 *
 *  @stack real each row stores its documents through the server's API, and each page fetches the
 *  version it draws from the server
 */
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { fixture, type PmdocFixture, pmdocFixtures } from "../web/src/__tests__/pmdoc-fixtures";

import { createAsk } from "./api";
import { nextFrames } from "./frames";
import { measureLayout } from "./layout-measure";
import {
  attachRecord,
  awaitEditor,
  type BaseSource,
  type BlockReading,
  baseName,
  baseSource,
  boxDifferences,
  breachLines,
  DEEP_DOCUMENTS,
  deadlineStep,
  editorOf,
  editorTree,
  gateProblems,
  type LayoutPage,
  NESTING_GATE_RULES,
  narrowTexts,
  nudgeIndents,
  ONE_PARAGRAPH,
  openLayoutPage,
  PHONE,
  readBlocks,
  readLevels,
  type SeededView,
  type StepRecord,
  seedProject,
  seedView,
  setNestingGates,
  settledBlocks,
  treeSignature,
  type Viewport,
  visit,
  WINDOW,
} from "./nesting-layout";
import { type Browser, expect, type Page, type TestInfo, test } from "./test";

const DEEP_NAMES: readonly string[] = DEEP_DOCUMENTS.map(({ name }) => name);
const SHALLOW = pmdocFixtures.filter(({ name }) => !DEEP_NAMES.includes(name));

/** How many rows share the documents. */
const PARTS = 12;

/** The windows a document is read at, in order, each on a page that loads it at that window. */
const WINDOWS: readonly Viewport[] = [WINDOW, PHONE];

/** How long a page may take to draw a version, and to hold its blocks still at a window. */
const DRAW_MS = 30_000;

/** The deadline of one document at both windows: the base's page, the head's, and the control. */
const DOCUMENT_MS = 180_000;

/** How many loads of a document at one window the default mode reads a pair of the head's and the
 *  base's blocks on before it gives up: the first, and one more for each pair whose head moved
 *  under it (`compareOnHead`). */
const PAIR_LOADS = 3;

/** A refusal the shallow rows expect: the code the server answers 400 with and, where that code
 *  covers more than one fault, the start of the server's words for this one. */
interface Refusal {
  readonly code: string;
  readonly words?: string;
}

/** `INVALID_MARKDOWN` for a typed block whose pointer names no document (pmdoc's ErrBlockPointer). */
const POINTER_REFUSED: Refusal = { code: "INVALID_MARKDOWN", words: "block pointer refused:" };

/** The corpus documents whose text the server refuses (`POST /api/v1/issues` answers 400), each
 *  with the refusal it answers: a raw NUL, an ask block whose options have no question, and a typed
 *  block whose pointer names no document. Neither build can draw such a document, so it is left
 *  out; a refusal of any other document, under another code or in other words, fails the row. */
const REFUSED_TEXTS: Readonly<Record<string, Refusal>> = {
  "ask-opening-with-a-list": { code: "INVALID_ASK_BLOCK" },
  "byte-order-mark-before-a-nul-and-crlf-line-endings": { code: "NUL_CHARACTER" },
  "footnote-definition-ask-opening-with-a-list": { code: "INVALID_ASK_BLOCK" },
  "nul-characters": { code: "NUL_CHARACTER" },
  "nul-in-a-directive-attribute": { code: "NUL_CHARACTER" },
  "nul-in-a-fence-info-string": { code: "NUL_CHARACTER" },
  "nul-in-a-link-destination": { code: "NUL_CHARACTER" },
  "nul-in-an-image": { code: "NUL_CHARACTER" },
  "requirements-tasks-and-checks": POINTER_REFUSED,
  "task-form-typed-check": POINTER_REFUSED,
  "task-form-typed-plan_task": POINTER_REFUSED,
};

/** What the 2 px control found on a document: the head's blocks parted from the base's, they did
 *  not, the document draws no list item or quote's block to move, or the control did not run. */
type Control = "parted" | "held" | "draws no list or quote" | "not run";

/** The time origin distinguishes loads; the size is captured before page scripts can resize it. */
interface PageLoad {
  readonly height: number;
  readonly timeOrigin: number;
  readonly width: number;
}

declare global {
  interface Window {
    __dispatchShallowLoad?: PageLoad;
  }
}

/** One document at one window. `reasons` are why the base leaves it out; `problems` are faults of
 *  the run itself, each of which fails the row. */
interface ShallowReading {
  readonly name: string;
  readonly window: string;
  kept: boolean;
  readonly loads: Partial<Record<"base" | "head", PageLoad>>;
  readonly reasons: string[];
  readonly problems: string[];
  blocks: number;
  differences: string[];
  control: Control;
}

/** One window of a document: its size, and the reading the row fills there. */
interface AtWindow {
  readonly viewport: Viewport;
  readonly reading: ShallowReading;
}

function windowName(viewport: Viewport): string {
  return `${viewport.width}x${viewport.height}`;
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function readingOf(name: string, window: Viewport): ShallowReading {
  return {
    blocks: 0,
    control: "not run",
    differences: [],
    kept: false,
    loads: {},
    name,
    problems: [],
    reasons: [],
    window: windowName(window),
  };
}

/** The server's refusal of the document `name`'s text behind `error`, its code and its words,
 *  where it answered 400 with the refusal `REFUSED_TEXTS` holds for that document; undefined for
 *  any other failure. `request` (`e2e/api.ts`) words a refusal `<method> <path> failed: <status>
 *  <body>`. */
function textRefusal(error: unknown, name: string): string | undefined {
  const expected = REFUSED_TEXTS[name];
  if (expected === undefined) return undefined;
  const status = " failed: 400 ";
  const message = errorText(error);
  const at = message.indexOf(status);
  if (at < 0) return undefined;
  let body: unknown;
  try {
    body = JSON.parse(message.slice(at + status.length));
  } catch {
    return undefined;
  }
  if (typeof body !== "object" || body === null) return undefined;
  const { code, error: words } = body as { readonly code?: unknown; readonly error?: unknown };
  if (code !== expected.code) return undefined;
  if (expected.words !== undefined && !String(words).startsWith(expected.words)) return undefined;
  return `${code}: ${String(words)}`;
}

async function drawVersion(page: Page, path: string, viewport: Viewport): Promise<void> {
  await page.setViewportSize(viewport);
  await visit(page, path);
  await awaitEditor(page, "version", DRAW_MS);
}

/** The load record exposes a desktop load followed by a phone resize, or a reused document. */
async function checkLoad(
  page: Page,
  viewport: Viewport,
  reading: ShallowReading,
  side: "base" | "head",
  seen: Set<number>
): Promise<void> {
  // The init script fixes this load-time record before page scripts; waiting cannot change it.
  const load = await page.evaluate(() => window.__dispatchShallowLoad);
  if (load === undefined) {
    reading.problems.push(`the ${side} has no load-time viewport record`);
    return;
  }
  reading.loads[side] = load;
  if (load.width !== viewport.width || load.height !== viewport.height) {
    reading.problems.push(
      `the ${side} loaded at ${load.width}x${load.height}, not ${windowName(viewport)}`
    );
  }
  if (seen.has(load.timeOrigin)) {
    reading.problems.push(`the ${side} reused a document load at ${windowName(viewport)}`);
  }
  seen.add(load.timeOrigin);
}

/** Why the base's page, as it stands, leaves its document out: each breach of the layout rule,
 *  and each text block with less room than twenty zeros of its font. One read of each, on a page
 *  that has settled, or taken a change of its styles and the frames after it. */
async function baseReasons(page: Page): Promise<string[]> {
  const geometry = await readLevels(editorOf(page, "version"));
  const layout = await page.evaluate(measureLayout, { column: false });
  return [
    ...breachLines(layout).map((line) => `the layout rule: ${line}`),
    ...narrowTexts(geometry).map(
      (text) =>
        `the text block ${JSON.stringify(text.text)} has ${text.width.toFixed(2)} px of room, ` +
        `under the ${text.twenty.toFixed(2)} px of twenty zeros`
    ),
  ];
}

/** Scratch: run between the head's settled read and the base's read. */
let beforeBaseRead: ((page: Page) => Promise<void>) | undefined;

/** The base's blocks in the default mode: the head's own page, read once with its nesting gates
 *  taken out, which are put back after. Records why the base leaves the document out, and a gate
 *  count other than this build's. */
async function blocksWithoutGates(page: Page, reading: ShallowReading): Promise<BlockReading> {
  await beforeBaseRead?.(page);
  const gates = await setNestingGates(page, "remove");
  try {
    reading.problems.push(...gateProblems("this build's page", gates, NESTING_GATE_RULES));
    const blocks = await readBlocks(editorOf(page, "version"));
    reading.reasons.push(...(await baseReasons(page)));
    return blocks;
  } finally {
    await setNestingGates(page, "restore");
  }
}

/** Holds `head`, the head's blocks read on `page` at one window, to `base`, the base's at that
 *  window, and runs the 2 px control on `page` there. */
async function compareHead(
  page: Page,
  head: BlockReading,
  base: BlockReading,
  reading: ShallowReading
): Promise<void> {
  reading.blocks = head.boxes.length;
  reading.differences = boxDifferences(head.boxes, base.boxes);
  if (!head.nested) {
    reading.control = "draws no list or quote";
    return;
  }
  await nudgeIndents(page, true);
  try {
    const nudged = await readBlocks(editorOf(page, "version"));
    reading.control = boxDifferences(nudged.boxes, base.boxes).length > 0 ? "parted" : "held";
  } finally {
    await nudgeIndents(page, false);
  }
}

/** The default mode at one window: `version` drawn on the head's `page`, its blocks read once they
 *  hold still, read again with the nesting gates taken out as the base's, the 2 px control run,
 *  and the head's blocks read once more. Where that last read parts from the first, something
 *  other than the gates moved the page between the head's read and the base's, such as the turn
 *  chip the issue's header draws once a settlement of the document opens its ask, so that pair
 *  compares nothing: the page is loaded afresh and the pair read again, at most `PAIR_LOADS`
 *  times. A fresh load rather than another settle, so no pair is read over a page that an earlier
 *  pair's change of its styles left behind. Fills `at`'s reading from the one pair it keeps;
 *  `drawsStored` tells whether a page draws the tree the server stores. */
async function compareOnHead(
  page: Page,
  version: SeededView,
  at: AtWindow,
  loads: Set<number>,
  drawsStored: (page: Page) => Promise<boolean>
): Promise<void> {
  const { reading, viewport } = at;
  const editor = editorOf(page, "version");
  for (let load = 0; load < PAIR_LOADS; load += 1) {
    const drawn = await drawVersion(page, version.path, viewport).then(() => undefined, errorText);
    if (drawn !== undefined) {
      reading.problems.push(`the head draws no version of it: ${drawn}`);
      return;
    }
    await checkLoad(page, viewport, reading, "head", loads);
    const settled = await settledBlocks(editor, DRAW_MS);
    if (!(await drawsStored(page))) {
      reading.problems.push("the head draws a tree other than the one the server stores");
      return;
    }
    const pair = readingOf(reading.name, viewport);
    const base = await blocksWithoutGates(page, pair);
    if (pair.reasons.length === 0) await compareHead(page, settled, base, pair);
    const again = await readBlocks(editor);
    if (boxDifferences(again.boxes, settled.boxes).length > 0) continue;
    reading.problems.push(...pair.problems);
    reading.reasons.push(...pair.reasons);
    reading.kept = pair.reasons.length === 0;
    reading.blocks = pair.blocks;
    reading.differences = pair.differences;
    reading.control = pair.control;
    return;
  }
  reading.problems.push(
    `the head's blocks moved between its reads before and after the base's on each of ` +
      `${PAIR_LOADS} loads, so no pair of reads compares it`
  );
}

/** Draws `version` on the base's page and reads it at each window in turn, keeps or leaves it out
 *  at each by steps 1 and 3 of the deep rows, and where it keeps it compares every block's box at
 *  the head with the base's and runs the 2 px control. The base is `base`, a page of the base's
 *  dist, or `head` itself with its nesting gates taken out and put back after (`compareOnHead`).
 *  An `empty` document has no tree for the server to store. Fills each window's reading as it
 *  goes. */
async function compareDocument(
  head: Page,
  base: Page | undefined,
  version: SeededView,
  windows: readonly AtWindow[],
  empty: boolean
): Promise<void> {
  const leaveOut = (reason: string): void => {
    for (const { reading } of windows) reading.reasons.push(reason);
  };
  const fault = (problem: string): void => {
    for (const { reading } of windows) reading.problems.push(problem);
  };
  let stored: DocumentJSON | undefined;
  try {
    stored = await version.stored();
  } catch (error) {
    fault(`the read of the tree the server stores for its version failed: ${errorText(error)}`);
    return;
  }
  if (stored === undefined) {
    if (empty)
      leaveOut("it holds no text, so the server stores no tree and the base draws no block");
    else fault("the server answers no tree for its version");
    return;
  }
  const signature = JSON.stringify(treeSignature(stored));
  const drawsStored = async (page: Page): Promise<boolean> =>
    JSON.stringify(treeSignature(await editorTree(editorOf(page, "version")))) === signature;
  if (base === undefined) {
    const loads = new Set<number>();
    for (const at of windows) await compareOnHead(head, version, at, loads, drawsStored);
    return;
  }
  const baseLoads = new Set<number>();
  const kept = new Map<AtWindow, BlockReading>();
  for (const at of windows) {
    const { reading, viewport } = at;
    const drawn = await drawVersion(base, version.path, viewport).then(() => undefined, errorText);
    if (drawn !== undefined) {
      reading.problems.push(`the base draws no version of it: ${drawn}`);
      continue;
    }
    await checkLoad(base, viewport, reading, "base", baseLoads);
    const settled = await settledBlocks(editorOf(base, "version"), DRAW_MS);
    const gates = await setNestingGates(base, "count");
    reading.problems.push(...gateProblems("the base's page", gates, 0));
    reading.reasons.push(...(await baseReasons(base)));
    if (reading.reasons.length > 0) continue;
    reading.kept = true;
    kept.set(at, settled);
  }
  const headLoads = new Set<number>();
  for (const [at, baseBlocks] of kept) {
    const { reading, viewport } = at;
    const drawn = await drawVersion(head, version.path, viewport).then(() => undefined, errorText);
    if (drawn !== undefined) {
      reading.problems.push(`the head draws no version of it: ${drawn}`);
      continue;
    }
    await checkLoad(head, viewport, reading, "head", headLoads);
    const headBlocks = await settledBlocks(editorOf(head, "version"), DRAW_MS);
    if (!(await drawsStored(head))) {
      reading.problems.push("the head draws a tree other than the one the server stores");
    }
    const gates = await setNestingGates(head, "count");
    reading.problems.push(...gateProblems("the head's page", gates, NESTING_GATE_RULES));
    await compareHead(head, headBlocks, baseBlocks, reading);
  }
}

/** The pages the documents are read on, opened at the first window, each recording every load
 *  (`PageLoad`): the head's, and the base dist's where the base is another build. */
async function openPages(
  browser: Browser,
  base: BaseSource
): Promise<{ readonly base?: LayoutPage; readonly head: LayoutPage }> {
  const head = await openLayoutPage(browser, WINDOW);
  const other =
    base.kind === "build" ? await openLayoutPage(browser, WINDOW, base.dist) : undefined;
  for (const layout of [head, other]) {
    await layout?.page.addInitScript(() => {
      window.__dispatchShallowLoad = {
        height: window.innerHeight,
        timeOrigin: performance.timeOrigin,
        width: window.innerWidth,
      };
    });
  }
  return other === undefined ? { head } : { base: other, head };
}

/** Stores each of `documents` in turn as a version and reads it at each window
 *  (`compareDocument`), each document under its own deadline, until `enough` holds of the readings
 *  so far, and answers them. A document whose text the server refuses (`textRefusal`) is left out;
 *  any other failure to store one is a problem. */
async function readCorpus(
  browser: Browser,
  base: BaseSource,
  documents: readonly PmdocFixture[],
  steps: StepRecord[],
  enough: (readings: readonly ShallowReading[]) => boolean
): Promise<ShallowReading[]> {
  const readings: ShallowReading[] = [];
  let pages = await openPages(browser, base);
  try {
    for (const entry of documents) {
      if (enough(readings)) break;
      const windows = WINDOWS.map((viewport) => ({
        reading: readingOf(entry.name, viewport),
        viewport,
      }));
      readings.push(...windows.map(({ reading }) => reading));
      const seeded = await seedView("version", entry.markdown, entry.name).then(
        (version) => ({ version }),
        (error: unknown) => ({ error })
      );
      if (!("version" in seeded)) {
        const refusal = textRefusal(seeded.error, entry.name);
        const unstored = `the server stores no version of it: ${errorText(seeded.error)}`;
        for (const { reading } of windows) {
          if (refusal === undefined) reading.problems.push(unstored);
          else reading.reasons.push(`the server refuses its text: ${refusal}`);
        }
        continue;
      }
      const { version } = seeded;
      const { base: basePage, head } = pages;
      const outcome = await deadlineStep(steps, entry.name, DOCUMENT_MS, () =>
        compareDocument(
          head.page,
          basePage?.page,
          version,
          windows,
          entry.name === "empty" && entry.markdown.length === 0
        )
      );
      if (!outcome.ok) {
        for (const { reading } of windows) reading.problems.push(outcome.error);
        // A document that missed its deadline may still be running on these pages, so the next
        // document gets pages of its own.
        await head.context.close();
        await basePage?.context.close();
        pages = await openPages(browser, base);
      }
    }
  } finally {
    await pages.head.context.close();
    await pages.base?.context.close();
  }
  return readings;
}

/** Attaches the record of `readings` as `title`: for each document and window whether it was kept
 *  and why not, and the counts kept and left out at each window, which it also writes as the row's
 *  annotation and answers. */
async function attachReadings(
  testInfo: TestInfo,
  title: string,
  base: BaseSource,
  readings: readonly ShallowReading[],
  steps: readonly StepRecord[]
): Promise<{ readonly kept: number; readonly left: number; readonly window: string }[]> {
  const kept = readings.filter((reading) => reading.kept);
  const left = readings.filter((reading) => !reading.kept);
  const counts = WINDOWS.map((viewport) => {
    const window = windowName(viewport);
    return {
      kept: kept.filter((reading) => reading.window === window).length,
      left: left.filter((reading) => reading.window === window).length,
      window,
    };
  });
  await attachRecord(testInfo, title, {
    base: baseName(base),
    counts,
    kept: kept.map(({ blocks, control, name, window }) => ({ blocks, control, name, window })),
    left: left.map(({ name, problems, reasons, window }) => ({ name, problems, reasons, window })),
    readings,
    steps,
  });
  testInfo.annotations.push({
    description: counts
      .map(({ kept: held, left: out, window }) => `${window}: ${held} kept, ${out} left out`)
      .join("; "),
    type: `against ${baseName(base)}`,
  });
  return counts;
}

/** What fails a row in `readings`: each problem, each difference of a kept document from the
 *  base, and each kept document whose 2 px control moved none of its blocks. */
function readingFailures(readings: readonly ShallowReading[]): string[] {
  const kept = readings.filter((reading) => reading.kept);
  return [
    ...readings.flatMap(({ name, problems, window }) =>
      problems.map((problem) => `${name} at ${window}: ${problem}`)
    ),
    ...kept.flatMap(({ differences, name, window }) =>
      differences.map((difference) => `${name} at ${window}: ${difference}`)
    ),
    ...kept
      .filter(({ control }) => control === "held")
      .map(
        ({ name, window }) =>
          `${name} at ${window}: the 2 px control moved none of its blocks, so the ` +
          "comparison could not have seen a change of its indents"
      ),
  ];
}

for (let part = 0; part < PARTS; part += 1) {
  const documents = SHALLOW.filter((_, index) => index % PARTS === part);
  const title = `corpus documents that fit their column draw where the base does, part ${part + 1}`;
  // SLOW(>=2s): each corpus document opened at each viewport at the base and at kept viewports at
  // the head, every block's box compared and the 2 px control run.
  test(title, async ({ browser }, testInfo) => {
    // Each document ends at its own deadline (`DOCUMENT_MS`); this budget is their sum, with room
    // for the seeds and the pages.
    test.setTimeout(documents.length * DOCUMENT_MS + 120_000);
    expect(SHALLOW.length, "the corpus documents but the deep ones").toBe(
      pmdocFixtures.length - DEEP_DOCUMENTS.length
    );
    expect(documents.length, `the documents of part ${part + 1}`).toBeGreaterThan(0);
    const base = baseSource();
    await seedProject();
    const steps: StepRecord[] = [];
    const readings = await readCorpus(browser, base, documents, steps, () => false);
    const counts = await attachReadings(
      testInfo,
      `shallow corpus documents, part ${part + 1}`,
      base,
      readings,
      steps
    );
    const failures = [
      ...readingFailures(readings),
      ...counts
        .filter((count) => count.kept === 0)
        .map(
          ({ window }) =>
            `the base keeps no document of this part at ${window}, so the part compares nothing`
        ),
    ];
    expect(failures, `part ${part + 1} against ${baseName(base)}`).toEqual([]);
  });
}

function holdsListOrQuote(node: DocumentJSON): boolean {
  return (
    node.type === "bullet_list" ||
    node.type === "ordered_list" ||
    node.type === "blockquote" ||
    (node.content ?? []).some(holdsListOrQuote)
  );
}

/** The shallow corpus documents whose tree holds a list or a quote, in the corpus's order: the
 *  documents the 2 px control can move. */
const NESTING = SHALLOW.filter(({ pm_json }) => holdsListOrQuote(pm_json));

/** The windows at which `readings` keep a document whose 2 px control parted it from the base. */
function partedWindows(readings: readonly ShallowReading[]): Set<string> {
  const parted = readings.filter(({ control, kept }) => kept && control === "parted");
  return new Set(parted.map(({ window }) => window));
}

const CONTROL_TITLE =
  "the 2 px control parts a kept corpus document that draws a list or a quote from the base at " +
  "each window";

// SLOW(>=2s): corpus documents stored through the API, each drawn at the base and at the head and
// read at two windows with the 2 px control run, until the control has parted one at each window.
test(CONTROL_TITLE, async ({ browser }, testInfo) => {
  // Each document ends at its own deadline (`DOCUMENT_MS`); this budget is their sum, with room
  // for the seeds and the pages.
  test.setTimeout(NESTING.length * DOCUMENT_MS + 120_000);
  expect(NESTING.length, "the corpus documents that hold a list or a quote").toBeGreaterThan(0);
  const base = baseSource();
  await seedProject();
  const steps: StepRecord[] = [];
  const readings = await readCorpus(
    browser,
    base,
    NESTING,
    steps,
    (sofar) => partedWindows(sofar).size === WINDOWS.length
  );
  await attachReadings(testInfo, CONTROL_TITLE, base, readings, steps);
  const parted = partedWindows(readings);
  const missing = WINDOWS.map(windowName).filter((window) => !parted.has(window));
  const failures = [
    ...readingFailures(readings),
    ...missing.map(
      (window) =>
        "the corpus ran out before the 2 px control parted a kept document that draws a list " +
        `or a quote from the base at ${window}, so no row is shown able to see a change of ` +
        "its indents there"
    ),
  ];
  expect(failures, `the 2 px control against ${baseName(base)}`).toEqual([]);
});

/** `read`'s answer with `css` put over the page's rules in a style sheet of the row's own, which
 *  is taken off after. Putting it on waits for the frames that lay the page out again; a read
 *  after it is off lays the page out itself. */
async function underStyle<Value>(
  page: Page,
  css: string,
  read: () => Promise<Value>
): Promise<Value> {
  const id = "shallow-layout-control-style";
  await page.evaluate(
    ({ css, id }) => {
      const style = document.createElement("style");
      style.id = id;
      style.textContent = css;
      document.head.append(style);
    },
    { css, id }
  );
  try {
    await nextFrames(page);
    return await read();
  } finally {
    await page.evaluate((id) => document.getElementById(id)?.remove(), id);
  }
}

const BOXLESS_CONTROL_TITLE =
  "step 3 passes over text the page does not draw and reports text it draws 0 px wide";

const QUESTION = "Which transport should we expose?";

const ZERO_WIDTH_TEXT = ".milkdown .editor p { width: 0px !important; }";

const TEXT_WITHOUT_BOX = ".milkdown .editor p { display: contents !important; }";

// SLOW(>=2s): a corpus ask stored through the API, drawn on its version page and read four times.
test(BOXLESS_CONTROL_TITLE, async ({ browser }, testInfo) => {
  test.setTimeout(DRAW_MS + 60_000);
  await seedProject();
  const version = await seedView("version", fixture("ask").markdown, BOXLESS_CONTROL_TITLE);
  const { context, page } = await openLayoutPage(browser, WINDOW);
  const editor = editorOf(page, "version");
  const record: Record<string, unknown> = {};
  try {
    await drawVersion(page, version.path, WINDOW);
    await settledBlocks(editor, DRAW_MS);
    // What decides the control's scope: the ask's card folds its options, so the page draws
    // nothing of their paragraphs.
    const undrawn = await editor.evaluate((root) =>
      [...root.querySelectorAll("p")]
        .filter((paragraph) => {
          const range = document.createRange();
          range.selectNodeContents(paragraph);
          return range.getClientRects().length === 0;
        })
        .map((paragraph) => paragraph.textContent ?? "")
    );
    record.undrawn = undrawn;
    expect(undrawn).toEqual(["REST: Matches the existing platform", "gRPC: Adds streaming"]);
    const drawn = await readLevels(editor);
    record.drawn = drawn.texts;
    expect(drawn.texts.map(({ layout, text }) => ({ layout, text }))).toEqual([
      { layout: "block", text: QUESTION },
    ]);
    const reasons = await baseReasons(page);
    record.reasons = reasons;
    expect(reasons, "the base's reasons for the ask as drawn").toEqual([]);

    const zeroWidth = await underStyle(page, ZERO_WIDTH_TEXT, () => baseReasons(page));
    record.zeroWidth = zeroWidth;
    expect(
      zeroWidth.some((reason) =>
        reason.startsWith(`the text block ${JSON.stringify(QUESTION)} has 0.00 px of room`)
      ),
      zeroWidth.join("\n")
    ).toBe(true);

    const contents = await underStyle(page, TEXT_WITHOUT_BOX, async () => ({
      blocks: await readBlocks(editor),
      geometry: await readLevels(editor),
    }));
    record.contents = contents;
    expect(contents.geometry.texts.map(({ layout, text }) => ({ layout, text }))).toEqual([
      { layout: "inline", text: QUESTION },
    ]);
    expect(narrowTexts(contents.geometry), "the question drawn without a box of its own").toEqual(
      []
    );
    const baseParagraphs = contents.blocks.boxes.filter(([type]) => type === "paragraph");
    expect(baseParagraphs.map((box) => box[5])).toEqual([true, false, false]);
    const hiddenReadings: Record<string, unknown> = {};
    record.hidden = hiddenReadings;
    for (const [property, value] of [
      ["display", "none"],
      ["visibility", "hidden"],
      ["content-visibility", "hidden"],
    ] as const) {
      const hidden = await underStyle(
        page,
        `.milkdown .editor p { ${property}: ${value} !important; }`,
        async () => {
          const native = await editor
            .locator("p")
            .filter({ hasText: QUESTION })
            .evaluate((paragraph, property) => {
              const options = { contentVisibilityAuto: false, visibilityProperty: true };
              const visible = paragraph.checkVisibility(options);
              const range = document.createRange();
              range.selectNodeContents(paragraph);
              return {
                elementRectangles: paragraph.getClientRects().length,
                options,
                property: getComputedStyle(paragraph).getPropertyValue(property),
                textRectangles: range.getClientRects().length,
                visible,
              };
            }, property);
          return { blocks: await readBlocks(editor), geometry: await readLevels(editor), native };
        }
      );
      hiddenReadings[property] = hidden;
      expect(hidden.native.property, "the hiding property holds").toBe(value);
      if (property === "visibility") expect(hidden.native.textRectangles).toBeGreaterThan(0);
      const hiddenParagraphs = hidden.blocks.boxes.filter(([type]) => type === "paragraph");
      expect(hiddenParagraphs.map((box) => box[5])).toEqual([false, false, false]);
      expect(boxDifferences(hiddenParagraphs, baseParagraphs)).not.toEqual([]);
      expect(hidden.geometry.texts).toEqual([]);
      expect(hidden.geometry.levels.map(({ twenty }) => twenty)).toEqual(
        drawn.levels.map(({ twenty }) => twenty)
      );
      if (property === "display") {
        expect(baseParagraphs.map((box) => box.slice(0, 5))).toEqual(
          hiddenParagraphs.map((box) => box.slice(0, 5))
        );
      }
    }
  } finally {
    await attachRecord(testInfo, BOXLESS_CONTROL_TITLE, record);
    await context.close();
  }
});

const TASK_CONTROL_TITLE =
  "step 3 reports a task's inline paragraph whose line a box beside it leaves short of twenty " +
  "zeros in an item wide enough for them";

/** The task's checkbox floated to the end of its item's line, taking all of it but 140 px: room
 *  for the task's word, which so stays beside it, and less than twenty zeros of its font. */
const TASK_LINE_TAKEN =
  ".milkdown li.proof-task-item > .proof-task-checkbox" +
  " { float: right !important; width: calc(100% - 140px) !important; }";

// SLOW(>=2s): a corpus task list stored through the API, drawn on its version page and read three
// times.
test(TASK_CONTROL_TITLE, async ({ browser }, testInfo) => {
  test.setTimeout(DRAW_MS + 60_000);
  await seedProject();
  const version = await seedView("version", fixture("tasks").markdown, TASK_CONTROL_TITLE);
  const { context, page } = await openLayoutPage(browser, WINDOW);
  const editor = editorOf(page, "version");
  const record: Record<string, unknown> = {};
  try {
    await drawVersion(page, version.path, WINDOW);
    await settledBlocks(editor, DRAW_MS);
    const drawn = await readLevels(editor);
    record.drawn = drawn;
    expect(drawn.texts.map(({ layout, text }) => ({ layout, text }))).toEqual([
      { layout: "inline", text: "unchecked" },
      { layout: "inline", text: "checked" },
    ]);
    const reasons = await baseReasons(page);
    record.reasons = reasons;
    expect(reasons, "the base's reasons for the tasks as drawn").toEqual([]);

    const taken = await underStyle(page, TASK_LINE_TAKEN, async () => ({
      geometry: await readLevels(editor),
      reasons: await baseReasons(page),
    }));
    record.taken = taken;
    // What decides the control's scope: each item keeps room for twenty zeros, so only the line
    // its paragraph is drawn on can leave the paragraph short.
    expect(
      taken.geometry.levels.filter(({ twenty, width }) => width < twenty),
      "the items under the control's style"
    ).toEqual([]);
    expect(narrowTexts(taken.geometry).map(({ text }) => text)).toEqual(["unchecked", "checked"]);
    for (const text of ["unchecked", "checked"]) {
      expect(
        taken.reasons.some((reason) =>
          reason.startsWith(`the text block ${JSON.stringify(text)} has `)
        ),
        taken.reasons.join("\n")
      ).toBe(true);
    }
    for (const [property, value] of [
      ["visibility", "hidden"],
      ["opacity", "0"],
    ] as const) {
      const hidden = await underStyle(
        page,
        `${TASK_LINE_TAKEN}\n` +
          `.milkdown .proof-task-checkbox { ${property}: ${value} !important; }`,
        async () => ({
          geometry: await readLevels(editor),
          native: await editor.locator(".proof-task-checkbox").evaluateAll(
            (checkboxes, property) =>
              checkboxes.map((checkbox) => ({
                property: getComputedStyle(checkbox).getPropertyValue(property),
                width: checkbox.getBoundingClientRect().width,
              })),
            property
          ),
        })
      );
      record[`blocker ${property}`] = hidden;
      expect(hidden.native).toHaveLength(2);
      for (const blocker of hidden.native) {
        expect(blocker.property).toBe(value);
        expect(blocker.width).toBeGreaterThan(0);
      }
      expect(hidden.geometry.levels.filter(({ twenty, width }) => width < twenty)).toEqual([]);
      expect(narrowTexts(hidden.geometry).map(({ text }) => text)).toEqual([
        "unchecked",
        "checked",
      ]);
    }
    const boxed = await underStyle(
      page,
      ".milkdown li.proof-task-item > p { display: inline-block; width: 20px; }",
      () => readLevels(editor)
    );
    record.boxed = boxed;
    expect(narrowTexts(boxed).map(({ text }) => text)).toEqual(["unchecked", "checked"]);
  } finally {
    await attachRecord(testInfo, TASK_CONTROL_TITLE, record);
    await context.close();
  }
});

const LOAD_CONTROL_TITLE = "a page loaded at 1280x720 and resized to 390x844 is no load at 390x844";

// SLOW(>=2s): a one-paragraph document stored through the API and drawn on its version page twice.
test(LOAD_CONTROL_TITLE, async ({ browser }, testInfo) => {
  test.setTimeout(2 * DRAW_MS + 60_000);
  await seedProject();
  const version = await seedView("version", fixture(ONE_PARAGRAPH).markdown, LOAD_CONTROL_TITLE);
  const { head } = await openPages(browser, { kind: "gates-removed" });
  const { page } = head;
  const seen = new Set<number>();
  const readings: ShallowReading[] = [];
  const loadProblems = async (viewport: Viewport): Promise<string[]> => {
    const reading = readingOf(LOAD_CONTROL_TITLE, viewport);
    readings.push(reading);
    await checkLoad(page, viewport, reading, "head", seen);
    return reading.problems;
  };
  try {
    await drawVersion(page, version.path, PHONE);
    expect(await loadProblems(PHONE), "a page loaded at the phone's window").toEqual([]);
    await drawVersion(page, version.path, WINDOW);
    expect(await loadProblems(WINDOW), "a page loaded at the desktop window").toEqual([]);
    await page.setViewportSize(PHONE);
    await nextFrames(page);
    expect(await loadProblems(PHONE), "the desktop load resized to the phone's window").toEqual([
      "the head loaded at 1280x720, not 390x844",
      "the head reused a document load at 390x844",
    ]);
  } finally {
    await attachRecord(testInfo, LOAD_CONTROL_TITLE, readings);
    await head.context.close();
  }
});

const REAL_BASE_TITLE =
  "a fitting real base with a different source tree still exposes a 2 px head geometry change";

// SLOW(>=2s): a stored corpus version loaded afresh on two independent pages before and after a
// 2 px change, with the real base-selection and block-comparison path run on each pair of loads.
test(REAL_BASE_TITLE, async ({ browser }, testInfo) => {
  test.setTimeout(2 * DOCUMENT_MS + 60_000);
  await seedProject();
  const entry = fixture(ONE_PARAGRAPH);
  const version = await seedView("version", entry.markdown, REAL_BASE_TITLE);
  const pages: LayoutPage[] = [];
  const readings: ShallowReading[] = [];
  const steps: StepRecord[] = [];
  const preparations: unknown[] = [];
  const record: Record<string, unknown> = {
    base: "an independent current-build page without nesting gates",
    fixture: entry.name,
    preparations,
    readings,
    steps,
  };
  try {
    const stored = await version.stored();
    if (stored === undefined) throw new Error("the server stores no tree for emphasis");
    const storedSignature = treeSignature(stored);
    record.storedSignature = storedSignature;
    const { head } = await openPages(browser, { kind: "gates-removed" });
    pages.push(head);
    const { head: base } = await openPages(browser, { kind: "gates-removed" });
    pages.push(base);
    const versionRequest = "**/api/v1/artifacts/*/versions/1";
    await base.page.route(versionRequest, async (route) => {
      const response = await route.fetch();
      expect(response.ok(), "the real version response").toBe(true);
      const body = (await response.json()) as { readonly markdown_tree: DocumentJSON };
      expect(treeSignature(body.markdown_tree), "the unmodified version response").toEqual(
        storedSignature
      );
      await route.fulfill({
        json: {
          ...body,
          markdown_tree: {
            ...body.markdown_tree,
            content: body.markdown_tree.content?.map((block) => ({
              ...block,
              content: block.content?.map((inline) =>
                inline.type === "text" && inline.text === "strong"
                  ? { ...inline, text: "STRONG" }
                  : inline
              ),
            })),
          },
        },
        response,
      });
    });
    let shifted = false;
    await head.page.route(versionRequest, async (route) => {
      if (shifted) {
        await head.page.addStyleTag({
          content: ".milkdown .editor > p { transform: translateX(2px) !important; }",
        });
      }
      await route.continue();
    });
    for (const move of [false, true]) {
      shifted = move;
      const stage = move ? "shifted" : "baseline";
      // The editor's CSS loads lazily. Playwright runs this handler once, before the first locator
      // call that finds the editor showing. awaitEditor's `editor.evaluate` comes after the editor
      // shows, so each fresh base is gate-free before compareDocument settles its blocks.
      await base.page.addLocatorHandler(
        editorOf(base.page, "version"),
        async () => {
          const gates = await setNestingGates(base.page, "remove");
          preparations.push({
            gates,
            load: await base.page.evaluate(() => window.__dispatchShallowLoad),
            stage,
          });
          expect(gates.count, "the gates removed from the current-build base").toBe(
            NESTING_GATE_RULES
          );
        },
        { noWaitAfter: true, times: 1 }
      );
      const reading = readingOf(entry.name, WINDOW);
      readings.push(reading);
      const outcome = await deadlineStep(steps, stage, DOCUMENT_MS, () =>
        compareDocument(head.page, base.page, version, [{ reading, viewport: WINDOW }], false)
      );
      if (!outcome.ok) reading.problems.push(outcome.error);
      expect(reading.problems, stage).toEqual([]);
      const observation = {
        base: {
          blocks: await readBlocks(editorOf(base.page, "version")),
          gates: await setNestingGates(base.page, "count"),
          reasons: await baseReasons(base.page),
          signature: treeSignature(await editorTree(editorOf(base.page, "version"))),
        },
        head:
          reading.loads.head === undefined
            ? undefined
            : {
                blocks: await readBlocks(editorOf(head.page, "version")),
                gates: await setNestingGates(head.page, "count"),
                signature: treeSignature(await editorTree(editorOf(head.page, "version"))),
              },
        failures: readingFailures([reading]),
        reading,
      };
      record[stage] = observation;
      expect(observation.base.gates.count, stage).toBe(0);
      expect(observation.base.signature, stage).toContain("2 text STRONG");
      expect(observation.base.signature, stage).not.toEqual(storedSignature);
      expect(observation.base.reasons, "the base passes layout and twenty-zero room").toEqual([]);
      expect(reading.kept, `${stage}: ${reading.reasons.join("\n")}`).toBe(true);
      expect(reading.reasons, stage).toEqual([]);
      expect(reading.blocks, stage).toBe(1);
      expect(reading.control, stage).toBe("draws no list or quote");
      expect(observation.head?.signature, "head integrity is unchanged").toEqual(storedSignature);
      expect(observation.head?.gates.count, stage).toBe(NESTING_GATE_RULES);
      expect(
        observation.base.blocks.boxes.map(([type, , , , , drawn]) => ({ drawn, type }))
      ).toEqual([{ drawn: true, type: "paragraph" }]);
      expect(observation.head?.blocks.boxes).toHaveLength(1);
      const baseBox = observation.base.blocks.boxes[0];
      const headBox = observation.head?.blocks.boxes[0];
      if (baseBox === undefined || headBox === undefined)
        throw new Error("a paragraph box is missing");
      expect(headBox[0], stage).toBe("paragraph");
      expect(headBox[1] - baseBox[1], "the native horizontal displacement").toBe(move ? 2 : 0);
      expect(headBox.slice(2), "only the paragraph's left edge changes").toEqual(baseBox.slice(2));
      expect(reading.differences, stage).toHaveLength(move ? 1 : 0);
      expect(observation.failures, stage).toHaveLength(move ? 1 : 0);
    }
    expect(readings[1]?.loads.base?.timeOrigin).not.toBe(readings[0]?.loads.base?.timeOrigin);
    expect(readings[1]?.loads.head?.timeOrigin).not.toBe(readings[0]?.loads.head?.timeOrigin);
  } finally {
    try {
      await attachRecord(testInfo, REAL_BASE_TITLE, record);
    } finally {
      await Promise.all(pages.map(({ context }) => context.close()));
    }
  }
});

const FORCED_CHIP_TITLE = "scratch: the turn chip drawn between the head's read and the base's";

const FORCED_ASKER = {
  actor: { id: "e2e-shallow-layout-agent", kind: "session" as const },
  as: "agent" as const,
};

// SLOW(>=2s): a corpus task list stored through the API, drawn on its version page and compared
// with an ask opened between the head's read and the base's.
test(FORCED_CHIP_TITLE, async ({ browser }, testInfo) => {
  test.setTimeout(DOCUMENT_MS + 60_000);
  await seedProject();
  const entry = fixture("tasks");
  const version = await seedView("version", entry.markdown, entry.name);
  const key = /^\/issues\/([^/]+)\//.exec(version.path)?.[1];
  if (key === undefined) throw new Error(`no issue key in ${version.path}`);
  const { head } = await openPages(browser, { kind: "gates-removed" });
  const reading = readingOf(entry.name, WINDOW);
  const forced: unknown[] = [];
  beforeBaseRead = async (page) => {
    if (forced.length > 0) return;
    const chip = page.getByTestId("issue-whose-turn");
    await expect(chip, "no turn chip before the forced ask").toHaveCount(0);
    const before = await readBlocks(editorOf(page, "version"));
    const ask = await createAsk(
      key,
      { question: "Is the chip drawn between the reads?" },
      FORCED_ASKER
    );
    await expect(chip).toBeVisible({ timeout: DRAW_MS });
    await nextFrames(page);
    const after = await readBlocks(editorOf(page, "version"));
    forced.push({
      after: after.boxes,
      ask: ask.id,
      before: before.boxes,
      chip: await chip.textContent(),
    });
  };
  try {
    await compareDocument(head.page, undefined, version, [{ reading, viewport: WINDOW }], false);
  } finally {
    beforeBaseRead = undefined;
    await attachRecord(testInfo, FORCED_CHIP_TITLE, { forced, reading });
    await head.context.close();
  }
  expect(forced, "the ask opened between the head's read and the base's").toHaveLength(1);
  expect(reading.kept, reading.reasons.join("\n")).toBe(true);
  expect(readingFailures([reading]), "the pair read over the forced chip").toEqual([]);
});
