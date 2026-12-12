/** Every Markdown document of the pmdoc corpus but the five deep ones (`DEEP_DOCUMENTS`), stored
 *  as an issue's spec and drawn on the page of its version 1 at a 1280 by 720 window, then read
 *  again on that page once the window is resized to 390 by 844, at the base
 *  (`e2e/nesting-layout.ts`, "THE BASE") and at the head.
 *
 *  At each window a document is kept where the base draws it within the layout rule
 *  (`measureLayout`, `e2e/layout-measure.ts`) with twenty zeros of room for every text block that
 *  holds text, which are steps 1 and 3 of `e2e/deep-layout.e2e.ts`; every other document is left
 *  out, and the row records why. Each block of a kept document must draw at the head within 1 px
 *  of the box the base draws it in. A control holds that comparison able to fail: the head's page
 *  with every list's and quote's indent moved by 2 px must part from the base on each kept
 *  document that draws a list item or a quote's block.
 *
 *  Each page opens a document once and reads it at both windows. At each window the row waits
 *  once for the document's blocks to hold still (`settledBlocks`), after the draw and after the
 *  resize. A read after a change of the page's styles, the nesting gates taken out or the
 *  control's 2 px put on, is one read after the frames that follow the change:
 *  `getBoundingClientRect` lays the page out before it answers. In the default mode the settled
 *  read is the head's, and the base's is read on the same page with the gates taken out. With
 *  another build as the base, the head's page is opened only where the base keeps the document at
 *  a window, and goes through the windows in the order the base's page did.
 *
 *  The documents are split over `PARTS` rows by their place in the corpus's sorted order, so the
 *  legs of the lane share them. Each document runs under a deadline the row holds for both windows
 *  (`deadlineStep`), and a document that misses it is a failure and leaves the next document pages
 *  of its own.
 *  Each row attaches its record: for each document and window, whether it was kept and why not, its
 *  block count, each difference and the control's outcome, and the counts kept and left out.
 *
 *  @stack real each row stores its documents through the server's API, and each page fetches the
 *  version it draws from the server
 */
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { type PmdocFixture, pmdocFixtures } from "../web/src/__tests__/pmdoc-fixtures";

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
import { type Browser, expect, type Page, test } from "./test";

const DEEP_NAMES: readonly string[] = DEEP_DOCUMENTS.map(({ name }) => name);
const SHALLOW = pmdocFixtures.filter(({ name }) => !DEEP_NAMES.includes(name));

/** How many rows share the documents. */
const PARTS = 12;

/** The windows a document is read at, in order: drawn at the first, then resized to the next. */
const WINDOWS: readonly Viewport[] = [WINDOW, PHONE];

/** How long a page may take to draw a version, and to hold its blocks still at a window. */
const DRAW_MS = 30_000;

/** The deadline of one document at both windows: the base's page, the head's, and the control. */
const DOCUMENT_MS = 180_000;

/** What the 2 px control found on a document: the head's blocks parted from the base's, they did
 *  not, the document draws no list item or quote's block to move, or the control did not run. */
type Control = "parted" | "held" | "draws no list or quote" | "not run";

/** One document at one window. `reasons` are why the base leaves it out; `problems` are faults of
 *  the run itself, each of which fails the row. */
interface ShallowReading {
  readonly name: string;
  readonly window: string;
  kept: boolean;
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

/** A document stored as a version, and the tree the server stores for it, fetched once for both
 *  windows. */
interface SeededDocument {
  readonly entry: PmdocFixture;
  readonly tree: Promise<DocumentJSON | undefined>;
  readonly version: SeededView;
}

function readingOf(name: string, window: Viewport, reasons: string[]): ShallowReading {
  return {
    blocks: 0,
    control: "not run",
    differences: [],
    kept: false,
    name,
    problems: [],
    reasons,
    window: `${window.width}x${window.height}`,
  };
}

function sizedAt(page: Page, viewport: Viewport): boolean {
  const now = page.viewportSize();
  return now?.width === viewport.width && now.height === viewport.height;
}

/** Opens `path` on `page` at the first window and waits for its editor. The settle at the first
 *  window (`settleAt`) waits for what the editor draws. */
async function drawVersion(page: Page, path: string): Promise<void> {
  if (!sizedAt(page, WINDOW)) await page.setViewportSize(WINDOW);
  await visit(page, path);
  await awaitEditor(page, "version", DRAW_MS);
}

/** `page`'s blocks at `viewport`, resized to it where it stands at another window, once two reads
 *  a quarter of a second apart agree: the one wait for a page at a window. */
async function settleAt(page: Page, viewport: Viewport): Promise<BlockReading> {
  if (!sizedAt(page, viewport)) {
    await page.setViewportSize(viewport);
    // The page's own answer to the resize, such as a media query's listener, runs in these frames.
    await nextFrames(page);
  }
  return settledBlocks(editorOf(page, "version"), DRAW_MS);
}

/** Why the base's page, as it stands, leaves its document out: each breach of the layout rule,
 *  and each text block with less room than twenty zeros of its font. One read of each, on a page
 *  that has settled, or taken a change of its styles and the frames after it. */
async function baseReasons(page: Page): Promise<string[]> {
  const geometry = await readLevels(editorOf(page, "version"));
  const layout = await page.evaluate(measureLayout);
  return [
    ...breachLines(layout).map((line) => `the layout rule: ${line}`),
    ...narrowTexts(geometry).map(
      (text) =>
        `the text block ${JSON.stringify(text.text)} has ${text.width.toFixed(2)} px of room, ` +
        `under the ${text.twenty.toFixed(2)} px of twenty zeros`
    ),
  ];
}

/** The base's blocks in the default mode: the head's own page, read once with its nesting gates
 *  taken out, which are put back after. Records why the base leaves the document out, and a gate
 *  count other than this build's. */
async function blocksWithoutGates(page: Page, reading: ShallowReading): Promise<BlockReading> {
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

/** Draws `seed`'s version on the base's page and reads it at each window in turn, keeps or leaves
 *  it out at each by steps 1 and 3 of the deep rows, and where it keeps it compares every block's
 *  box at the head with the base's and runs the 2 px control. The base is `base`, a page of the
 *  base's dist, or `head` itself with its nesting gates taken out and put back after. Fills each
 *  window's reading as it goes. */
async function compareDocument(
  head: Page,
  base: Page | undefined,
  { tree, version }: SeededDocument,
  windows: readonly AtWindow[]
): Promise<void> {
  const leaveOut = (reason: string): void => {
    for (const { reading } of windows) reading.reasons.push(reason);
  };
  const stored = await tree;
  if (stored === undefined) {
    leaveOut("the server answers no tree for its version");
    return;
  }
  const signature = JSON.stringify(treeSignature(stored));
  const drawsStored = async (page: Page): Promise<boolean> =>
    JSON.stringify(treeSignature(await editorTree(editorOf(page, "version")))) === signature;
  const basePage = base ?? head;
  const drawn = await drawVersion(basePage, version.path).then(
    () => undefined,
    (error: unknown) => (error instanceof Error ? error.message : String(error))
  );
  if (drawn !== undefined) {
    leaveOut(`the base draws no version of it: ${drawn}`);
    return;
  }
  // With another build as the base, its blocks at each window that keeps the document, which the
  // head's page is held to after.
  const kept = new Map<AtWindow, BlockReading>();
  for (const [index, at] of windows.entries()) {
    const { reading } = at;
    // In the default mode this is the head's drawing, the page as this build draws it.
    const settled = await settleAt(basePage, at.viewport);
    if (index === 0) {
      if (!(await drawsStored(basePage))) {
        leaveOut("the base draws a tree other than the one the server stores");
        return;
      }
      if (base !== undefined) {
        const gates = await setNestingGates(base, "count");
        reading.problems.push(...gateProblems("the base's page", gates, 0));
      }
    }
    const baseBlocks = base === undefined ? await blocksWithoutGates(head, reading) : settled;
    if (base !== undefined) reading.reasons.push(...(await baseReasons(base)));
    if (reading.reasons.length > 0) continue;
    reading.kept = true;
    if (base === undefined) await compareHead(head, settled, baseBlocks, reading);
    else kept.set(at, baseBlocks);
  }
  if (kept.size === 0) return;
  // The head's page goes through the windows the base's page did, in the same order, up to the
  // last that keeps the document, and is held to the base at each that keeps it.
  await drawVersion(head, version.path);
  for (const [index, at] of windows.entries()) {
    const headBlocks = await settleAt(head, at.viewport);
    if (index === 0) {
      if (!(await drawsStored(head))) {
        at.reading.problems.push("the head draws a tree other than the one the server stores");
      }
      const gates = await setNestingGates(head, "count");
      at.reading.problems.push(...gateProblems("the head's page", gates, NESTING_GATE_RULES));
    }
    const baseBlocks = kept.get(at);
    if (baseBlocks !== undefined) {
      await compareHead(head, headBlocks, baseBlocks, at.reading);
      kept.delete(at);
    }
    if (kept.size === 0) return;
  }
}

/** The pages the documents are read on, opened at the first window: the head's, and the base
 *  dist's where the base is another build. */
async function openPages(
  browser: Browser,
  base: BaseSource
): Promise<{ readonly base?: LayoutPage; readonly head: LayoutPage }> {
  const head = await openLayoutPage(browser, WINDOW);
  if (base.kind !== "build") return { head };
  return { base: await openLayoutPage(browser, WINDOW, base.dist), head };
}

for (let part = 0; part < PARTS; part += 1) {
  const documents = SHALLOW.filter((_, index) => index % PARTS === part);
  const title = `corpus documents that fit their column draw where the base does, part ${part + 1}`;
  // SLOW(>=2s): a part of the corpus stored through the API, each document drawn once at the base
  // and at most once at the head and read at two windows, every block's box read and the 2 px
  // control run.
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
    const readings: ShallowReading[] = [];
    const steps: StepRecord[] = [];
    const seeded: SeededDocument[] = [];
    for (const entry of documents) {
      const stored = await seedView("version", entry.markdown, entry.name).then(
        (version) => ({ version }),
        (error: unknown) => ({ error: error instanceof Error ? error.message : String(error) })
      );
      if ("version" in stored) {
        // A failed fetch leaves the document out at each window, inside the document's deadline.
        const tree = stored.version.stored().catch(() => undefined);
        seeded.push({ entry, tree, version: stored.version });
      } else {
        for (const window of WINDOWS) {
          readings.push(
            readingOf(entry.name, window, [`the server stores no version of it: ${stored.error}`])
          );
        }
      }
    }
    let pages = await openPages(browser, base);
    try {
      for (const seed of seeded) {
        const windows = WINDOWS.map((viewport) => ({
          reading: readingOf(seed.entry.name, viewport, []),
          viewport,
        }));
        readings.push(...windows.map(({ reading }) => reading));
        const { base: basePage, head } = pages;
        const outcome = await deadlineStep(steps, seed.entry.name, DOCUMENT_MS, () =>
          compareDocument(head.page, basePage?.page, seed, windows)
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

    const kept = readings.filter((reading) => reading.kept);
    const left = readings.filter((reading) => !reading.kept);
    const counts = WINDOWS.map((window) => {
      const name = `${window.width}x${window.height}`;
      return {
        kept: kept.filter((reading) => reading.window === name).length,
        left: left.filter((reading) => reading.window === name).length,
        window: name,
      };
    });
    await attachRecord(testInfo, `shallow corpus documents, part ${part + 1}`, {
      base: baseName(base),
      counts,
      kept: kept.map(({ blocks, control, name, window }) => ({ blocks, control, name, window })),
      left: left.map(({ name, reasons, window }) => ({ name, reasons, window })),
      readings,
      steps,
    });
    testInfo.annotations.push({
      description: counts
        .map(({ kept: held, left: out, window }) => `${window}: ${held} kept, ${out} left out`)
        .join("; "),
      type: `against ${baseName(base)}`,
    });

    const failures = [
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
