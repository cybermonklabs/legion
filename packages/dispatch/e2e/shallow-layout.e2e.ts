/** @stack real each row stores its documents through the server's API, and each page fetches the
 *  version it draws from the server
 */
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { type PmdocFixture, pmdocFixtures } from "../web/src/__tests__/pmdoc-fixtures";
import { measureLayout } from "./layout-measure";
import {
  attachRecord,
  awaitEditor,
  awaitSeededAsks,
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
  type SeededVersion,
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

const LANES = 1;

const SEEDED_AT_ONCE = 12;

const WINDOWS: readonly Viewport[] = [WINDOW, PHONE];

const DRAW_MS = 30_000;

const DOCUMENT_MS = 180_000;

const PAIR_LOADS = 3;

interface Refusal {
  readonly code: string;
  readonly words?: string;
}

const POINTER_REFUSED: Refusal = { code: "INVALID_MARKDOWN", words: "block pointer refused:" };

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

const DRAWN_AT_BOTH_WINDOWS = [
  "ask",
  "ask-answered",
  "ask-taking-several-answers",
  "editor-frames-decision",
  "editor-frames-plain",
  "editor-frames-plan_role",
  "editor-frames-reading",
  "editor-frames-requirement",
  "email-autolinks-in-a-spec",
  "emphasis",
  "emphasis-beside-another-marker",
  "emphasis-rule-of-three",
  "empty-footnote-definitions-in-quoted-items",
  "empty-items-holding-the-next-line",
  "empty-items-in-a-quote-after-indented-code",
  "escaped-block-markers",
  "escapes",
  "explicit-url-space",
  "explicit-url-title",
  "fence-in-a-quote-unclosed-over-a-tab-line",
  "fence-indented-in-a-quote-over-shorter-whitespace-lines",
  "fence-indented-over-shorter-whitespace-lines",
  "fenced-code-whitespace-lines-short-of-the-fence-indent",
  "generated-indented-code-g21-g9305-round6",
  "generated-indented-code-g22-g6373-round6",
  "generated-indented-code-g22-g6776-round6",
  "item-callout-code-ending-in-a-short-whitespace-line",
  "item-callout-holding-two-paragraphs-after-an-empty-item",
  "item-callout-holding-two-paragraphs-beside-an-unreferenced-definition",
  "item-callout-paragraph-ending-in-a-blank-line",
  "item-callout-quote-ending-in-a-blank-line",
  "item-callouts-holding-an-unclosed-fence-before-a-lazy-line",
  "item-definition-callout-opening-with-a-blank-line",
  "item-fence-before-a-callout-after-blank-lines",
  "item-nested-callouts-ending-in-a-blank-line",
  "item-unclosed-callout-code-ending-in-a-short-whitespace-line",
  "items-spaced-around-callouts-holding-an-unclosed-fence",
  "lazy-lines-holding-only-an-html-tag",
  "link-addresses-after-a-bracket-no-link-opens",
  "link-delimiters",
  "links",
  "links-after-an-address-written-in-full",
  "links-followed-by-a-word-or-an-email",
  "list-item-code-blank-lines",
  "list-item-headings-with-hard-breaks",
  "list-item-opening-with-a-code-block-after-words",
  "ordered-list-prefixes",
  "quoted-callouts-holding-an-unclosed-fence",
  "quoted-definition-fences-over-two-blank-lines",
  "task-after-empty-blank-line",
  "task-after-empty-box-only",
  "task-after-empty-browser-code",
  "task-after-empty-browser-table",
  "task-after-empty-escaped",
  "task-after-empty-full-item",
  "task-after-empty-link",
  "task-after-empty-ordered",
  "task-after-empty-paragraph",
  "task-after-empty-tab",
  "task-after-empty-upper",
  "task-after-empty-words",
  "task-emptied-browser",
  "task-emptied-go",
  "task-eof-both",
  "task-eof-both-nl",
  "task-eof-space",
  "task-eof-tab",
  "task-eof-tab-nl",
  "task-escaped-box",
  "task-form-noblank-empty-first-item-then-words-checked",
  "task-form-noblank-ordered-start-2-checked",
  "task-form-noblank-ordered-start-2-unchecked",
  "task-literal-box-checked-ordered-list",
  "task-literal-box-checked-quote",
  "task-literal-box-checked-rule",
  "task-literal-box-go",
  "task-literal-box-unchecked-bullet-list",
  "task-literal-box-unchecked-callout",
  "task-literal-box-unchecked-footnote-definition",
  "task-literal-box-unchecked-heading",
  "task-literal-box-unchecked-ordered-list",
  "task-literal-box-unchecked-rule",
  "task-markers",
  "tasks",
  "twice-quoted-item-callout-fence-ending-in-a-blank-line",
  "typed-block-definitions-before-a-lone-tag-line",
  "typed-block-in-a-quote-ending-in-blank-lines",
  "typed-block-items-before-a-container",
  "typed-block-opening-a-list-item-then-blank-lines",
  "typed-block-with-a-server-attribute",
  "typed-blocks-of-every-type",
  "unclosed-fences-before-the-next-block",
  "witness-L-plain-callout-siblings",
  "witness-L-plain-none-siblings",
  "witness-L-plain-ordered-list-only",
];

const anchorNames = new Set(DRAWN_AT_BOTH_WINDOWS);
const corpusParts = SHALLOW.filter(({ name }) => anchorNames.has(name)).map((entry) => [entry]);
if (
  anchorNames.size === 0 ||
  anchorNames.size !== DRAWN_AT_BOTH_WINDOWS.length ||
  corpusParts.length !== anchorNames.size
) {
  throw new Error("the shallow corpus anchors must be distinct shallow corpus documents");
}
const otherDocuments = SHALLOW.filter(({ name }) => !anchorNames.has(name)).sort(
  (a, b) => b.markdown.length - a.markdown.length
);
const partCount = corpusParts.length;
for (let first = 0; first < otherDocuments.length; first += partCount) {
  const reversed = (first / partCount) % 2 !== 0;
  for (const [part, documents] of corpusParts.entries()) {
    const entry = otherDocuments[first + (reversed ? partCount - 1 - part : part)];
    if (entry !== undefined) documents.push(entry);
  }
}

type Control = "parted" | "held" | "draws no list or quote" | "not run";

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

async function checkLoad(
  page: Page,
  viewport: Viewport,
  reading: ShallowReading,
  side: "base" | "head",
  seen: Set<number>
): Promise<void> {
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

type Seeded = { readonly version: SeededVersion } | { readonly error: unknown };

function seedDocument(entry: PmdocFixture): Promise<Seeded> {
  return seedView("version", entry.markdown, entry.name, {
    waitForOpenAsk: entry.name === "task-before-ask-reconciliation-control",
  }).then(
    (version) => ({ version }),
    (error: unknown) => ({ error })
  );
}

async function readCorpus(
  browser: Browser,
  base: BaseSource,
  documents: readonly PmdocFixture[],
  steps: StepRecord[]
): Promise<ShallowReading[]> {
  const byDocument: ShallowReading[][] = [];
  const lanes = await Promise.all(
    Array.from({ length: Math.min(LANES, documents.length) }, async () => ({
      pages: await openPages(browser, base),
    }))
  );
  try {
    for (let first = 0; first < documents.length; first += SEEDED_AT_ONCE) {
      const batch = await Promise.all(
        documents.slice(first, first + SEEDED_AT_ONCE).map(async (entry, offset) => ({
          entry,
          index: first + offset,
          seeded: await seedDocument(entry),
        }))
      );
      const queue = batch.values();
      const read = await Promise.allSettled(
        lanes.map(async (lane) => {
          for (const { entry, index, seeded } of queue) {
            const windows = WINDOWS.map((viewport) => ({
              reading: readingOf(entry.name, viewport),
              viewport,
            }));
            byDocument[index] = windows.map(({ reading }) => reading);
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
            const { base: basePage, head } = lane.pages;
            const outcome = await deadlineStep(steps, entry.name, DOCUMENT_MS, async () => {
              const stored = await version.stored();
              await awaitSeededAsks(version, stored, DRAW_MS);
              return compareDocument(
                head.page,
                basePage?.page,
                { ...version, stored: async () => stored },
                windows,
                entry.name === "empty" && entry.markdown.length === 0
              );
            });
            if (!outcome.ok) {
              for (const { reading } of windows) reading.problems.push(outcome.error);
              await head.context.close();
              await basePage?.context.close();
              lane.pages = await openPages(browser, base);
            }
          }
        })
      );
      for (const lane of read) if (lane.status === "rejected") throw lane.reason;
    }
  } finally {
    for (const { pages } of lanes) {
      await pages.head.context.close();
      await pages.base?.context.close();
    }
  }
  return byDocument.flat();
}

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

for (const [part, documents] of corpusParts.entries()) {
  const title = `corpus documents that fit their column draw where the base does, part ${part + 1}`;
  // SLOW(>=2s): each corpus document opened at each viewport at the base and at kept viewports at
  test(title, async ({ browser }, testInfo) => {
    test.setTimeout(documents.length * DOCUMENT_MS + 120_000);
    expect(SHALLOW.length, "the corpus documents but the deep ones").toBe(
      pmdocFixtures.length - DEEP_DOCUMENTS.length
    );
    expect(documents.length, `the documents of part ${part + 1}`).toBeGreaterThan(0);
    const base = baseSource();
    await seedProject();
    const steps: StepRecord[] = [];
    const readings = await readCorpus(browser, base, documents, steps);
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
