/** Every Markdown document of the pmdoc corpus but the five deep ones (`DEEP_DOCUMENTS`), stored
 *  as an issue's spec and drawn on the page of its version 1, at a 1280 by 720 window and at a 390
 *  by 844 window, at the base (`e2e/nesting-layout.ts`, "THE BASE") and at the head.
 *
 *  At each window a document is kept where the base draws it within the layout rule
 *  (`measureLayout`, `e2e/layout-measure.ts`) with twenty zeros of room for every text block that
 *  holds text, which are steps 1 and 3 of `e2e/deep-layout.e2e.ts`; every other document is left
 *  out, and the row records why. Each block of a kept document must draw at the head within 1 px
 *  of the box the base draws it in. A control holds that comparison able to fail: the head's page
 *  with every list's and quote's indent moved by 2 px must part from the base on each kept
 *  document that draws a list item or a quote's block.
 *
 *  The documents are split over `PARTS` rows by their place in the corpus's sorted order, so the
 *  legs of the lane share them. Each document at each window runs under a deadline the row holds
 *  (`deadlineStep`), and a document that misses it is a failure and leaves the next document
 *  pages of its own.
 *  Each row attaches its record: for each document and window, whether it was kept and why not, its
 *  block count, each difference and the control's outcome, and the counts kept and left out.
 *
 *  @stack real each row stores its documents through the server's API, and each page fetches the
 *  version it draws from the server
 */
import { type PmdocFixture, pmdocFixtures } from "../web/src/__tests__/pmdoc-fixtures";

import { measureLayout } from "./layout-measure";
import {
  attachRecord,
  awaitDrawn,
  type BaseSource,
  type BlockReading,
  baseName,
  baseSource,
  boxDifferences,
  breachLines,
  DEEP_DOCUMENTS,
  deadlineStep,
  editorOf,
  editorState,
  type LayoutPage,
  NESTING_GATE_RULES,
  narrowTexts,
  nudgeIndents,
  openLayoutPage,
  PHONE,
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

const WINDOWS: readonly Viewport[] = [WINDOW, PHONE];

/** How long a page may take to draw a version and hold its blocks still. */
const DRAW_MS = 30_000;

/** The deadline of one document at one window: the base's page, the head's, and the control. */
const DOCUMENT_MS = 90_000;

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

/** Draws `version` at the base, keeps or leaves it out by steps 1 and 3 of the deep rows, and for
 *  a kept one compares every block's box at the head with the base's and runs the 2 px control.
 *  The base is `base`, a page of the base's dist, or `head` itself with its nesting gates taken out
 *  and put back after. Fills `reading` as it goes. */
async function compareDocument(
  head: Page,
  base: Page | undefined,
  version: SeededView,
  reading: ShallowReading
): Promise<void> {
  const stored = await version.stored().catch(() => undefined);
  if (stored === undefined) {
    reading.reasons.push("the server answers no tree for its version");
    return;
  }
  const signature = JSON.stringify(treeSignature(stored));
  const basePage = base ?? head;
  const baseEditor = editorOf(basePage, "version");
  await visit(basePage, version.path);
  const drawn = await awaitDrawn(basePage, "version", DRAW_MS).then(
    () => undefined,
    (error: unknown) => (error instanceof Error ? error.message : String(error))
  );
  if (drawn !== undefined) {
    reading.reasons.push(`the base draws no version of it: ${drawn}`);
    return;
  }
  if (JSON.stringify(treeSignature((await editorState(baseEditor)).tree)) !== signature) {
    reading.reasons.push("the base draws a tree other than the one the server stores");
    return;
  }
  const gates = await setNestingGates(basePage, base === undefined ? "remove" : "count");
  let baseBlocks: BlockReading;
  try {
    if (base === undefined && gates.count !== NESTING_GATE_RULES) {
      reading.problems.push(
        `this build's page holds ${gates.count} nesting gates where it should hold ` +
          `${NESTING_GATE_RULES}: ${gates.selectors.join(" | ")}`
      );
    }
    if (base !== undefined && gates.count !== 0) {
      reading.problems.push(
        `the base's page holds ${gates.count} nesting gates, so it is no base: ` +
          gates.selectors.join(" | ")
      );
    }
    baseBlocks = await settledBlocks(baseEditor, DRAW_MS);
    const geometry = await readLevels(baseEditor);
    // A read of the base's page once `settledBlocks` read its blocks still for a quarter second.
    const layout = await basePage.evaluate(measureLayout);
    reading.reasons.push(
      ...breachLines(layout).map((line) => `the layout rule: ${line}`),
      ...narrowTexts(geometry).map(
        (text) =>
          `the text block ${JSON.stringify(text.text)} has ${text.width.toFixed(2)} px of room, ` +
          `under the ${text.twenty.toFixed(2)} px of twenty zeros`
      )
    );
  } finally {
    if (base === undefined) await setNestingGates(head, "restore");
  }
  if (reading.reasons.length > 0) return;
  reading.kept = true;

  const headEditor = editorOf(head, "version");
  if (base !== undefined) {
    await visit(head, version.path);
    await awaitDrawn(head, "version", DRAW_MS);
    if (JSON.stringify(treeSignature((await editorState(headEditor)).tree)) !== signature) {
      reading.problems.push("the head draws a tree other than the one the server stores");
    }
    const headGates = await setNestingGates(head, "count");
    if (headGates.count !== NESTING_GATE_RULES) {
      reading.problems.push(
        `the head's page holds ${headGates.count} nesting gates where it should hold ` +
          `${NESTING_GATE_RULES}: ${headGates.selectors.join(" | ")}`
      );
    }
  }
  const headBlocks = await settledBlocks(headEditor, DRAW_MS);
  reading.blocks = headBlocks.boxes.length;
  reading.differences = boxDifferences(headBlocks.boxes, baseBlocks.boxes);
  if (!headBlocks.nested) {
    reading.control = "draws no list or quote";
    return;
  }
  await nudgeIndents(head, true);
  try {
    const nudged = await settledBlocks(headEditor, DRAW_MS);
    reading.control =
      boxDifferences(nudged.boxes, baseBlocks.boxes).length > 0 ? "parted" : "held";
  } finally {
    await nudgeIndents(head, false);
  }
}

/** The pages one window's documents are read on: the head's, and the base dist's where the base is
 *  another build. */
async function openPages(
  browser: Browser,
  window: Viewport,
  base: BaseSource
): Promise<{ readonly base?: LayoutPage; readonly head: LayoutPage }> {
  const head = await openLayoutPage(browser, window);
  if (base.kind !== "build") return { head };
  return { base: await openLayoutPage(browser, window, base.dist), head };
}

for (let part = 0; part < PARTS; part += 1) {
  const documents = SHALLOW.filter((_, index) => index % PARTS === part);
  const title = `corpus documents that fit their column draw where the base does, part ${part + 1}`;
  // SLOW(>=2s): a part of the corpus stored through the API and each document drawn at two
  // windows, at the base and at the head, every block's box read and the 2 px control run.
  test(title, async ({ browser }, testInfo) => {
    // Each document at each window ends at its own deadline (`DOCUMENT_MS`); this budget is their
    // sum, with room for the seeds and the pages.
    test.setTimeout(documents.length * WINDOWS.length * DOCUMENT_MS + 120_000);
    expect(SHALLOW.length, "the corpus documents but the deep ones").toBe(
      pmdocFixtures.length - DEEP_DOCUMENTS.length
    );
    expect(documents.length, `the documents of part ${part + 1}`).toBeGreaterThan(0);
    const base = baseSource();
    await seedProject();
    const readings: ShallowReading[] = [];
    const steps: StepRecord[] = [];
    const seeded: { readonly entry: PmdocFixture; readonly version: SeededView }[] = [];
    for (const entry of documents) {
      const stored = await seedView("version", entry.markdown, entry.name).then(
        (version) => ({ version }),
        (error: unknown) => ({ error: error instanceof Error ? error.message : String(error) })
      );
      if ("version" in stored) {
        seeded.push({ entry, version: stored.version });
      } else {
        for (const window of WINDOWS) {
          readings.push(
            readingOf(entry.name, window, [`the server stores no version of it: ${stored.error}`])
          );
        }
      }
    }
    for (const window of WINDOWS) {
      let pages = await openPages(browser, window, base);
      try {
        for (const { entry, version } of seeded) {
          const reading = readingOf(entry.name, window, []);
          readings.push(reading);
          const { base: basePage, head } = pages;
          const outcome = await deadlineStep(
            steps,
            `${entry.name} at ${reading.window}`,
            DOCUMENT_MS,
            () => compareDocument(head.page, basePage?.page, version, reading)
          );
          if (!outcome.ok) {
            reading.problems.push(outcome.error);
            // A document that missed its deadline may still be running on these pages, so the
            // next document gets pages of its own.
            await head.context.close();
            await basePage?.context.close();
            pages = await openPages(browser, window, base);
          }
        }
      } finally {
        await pages.head.context.close();
        await pages.base?.context.close();
      }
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
