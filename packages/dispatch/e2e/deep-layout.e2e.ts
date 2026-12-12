/** The five deepest documents of the pmdoc corpus (`DEEP_DOCUMENTS`), each drawn on the three
 *  pages that draw a document, at a 1280 by 720 window: an issue's spec, which takes typing,
 *  version 1 of that spec, and a priority's description. Each row stores its document through the
 *  API and opens the page as a person does, so the page fetches the tree it draws. Then, each step
 *  under a deadline the row itself holds (`deadlineStep`, `e2e/nesting-layout.ts`), so a step
 *  that hangs fails alone and the row goes on:
 *
 *  0. what the page draws, the editor's own document and the server's stored tree each hold the
 *     corpus file's text blocks, with their kinds, their text, their count and the deepest level.
 *     A row whose document differs stops here, before it reads any geometry;
 *  1. the layout rule's instrument (`measureLayout`, `e2e/layout-measure.ts`) finds no breach;
 *  2. the chrome stands as it stands on the same page with a one-paragraph document, both read
 *     from the window's top-left corner with the same sidebar and margin state: the sidebar's
 *     column, and the comments column on a document's page or the priority's margin on a
 *     description's, by their left edge, top edge and width; the priority's margin as tall as its
 *     row; and the sidebar's sticky panel, and the comments column's on a document's page, whole,
 *     at the top of the page and again 720 px further down, or at its bottom, where the page
 *     scrolls (`chromeDifferences`, `e2e/nesting-layout.ts`);
 *  3. every text block that holds text, at every depth, has a content box at least as wide as
 *     twenty zeros of its own font;
 *  4. each list, quote and typed-block level keeps the base's indent from the level that holds it
 *     where the base's indent and twenty zeros fit that level's content width, and starts its
 *     content where its holder's starts where they do not (`levelVerdicts`; the base is
 *     `e2e/nesting-layout.ts`'s "THE BASE");
 *  5. on the editable page alone, a click at the end of the deepest block and the keys `zz` leave
 *     that block's text followed by `zz` in the drawing, in the editor's document and in its
 *     `getMarkdown()` read back by the headless engine, with every other block and the nesting
 *     unchanged and the caret inside the part of the column the window shows; steps 1 and 2 then
 *     hold again.
 *
 *  The base must fail step 1 or step 3 for `list-nested-33-deep` and `quotes-nested-100-deep` on
 *  each page, which those rows hold, so the rows see the defect they hold the head against. The
 *  control row stores `list-nested-33-deep` with its deepest level taken off and holds that step 0
 *  refuses it before any geometry is read. The chrome control row draws `list-nested-33-deep` as a
 *  priority's description beside a one-paragraph one, holds that step 2 passes there and that the
 *  page scrolls, and holds that step 2 reports each of four changes made to that page in turn: the
 *  sidebar's column moved 2 px, the priority's margin 2 px shorter, the sidebar's sticky panel
 *  2 px shorter, and that panel scrolling with the page (`nudgeChrome`).
 *
 *  The ask row stores four documents as versions, each the corpus's open ask (`ask`): at the top
 *  level, in the deepest item of the first 8 and of all 33 levels of `list-nested-33-deep`, and
 *  inside 60 nested quotes. Each must pass step 0, and its question paragraph must have twenty
 *  zeros of room. Step 1 permits only an unchanged clipped ask card inside `#review-margin` that
 *  the base also shows; the editor's page-scroll and every other breach always fail. Taking out
 *  the nesting gates on the 33-deep list must make step 1 report the editor's page-scroll.
 *  At the top level and in the 8-deep list, where the box that holds the ask's frame has room for
 *  the frame's borders, its padding and twenty characters, the frame keeps the base's geometry: its
 *  content starts where the base's does and its question is as wide. In the 33-deep list and the
 *  60 quotes, a gate that steps the frame back over its left border and padding alone and keeps
 *  its right padding and border (`LEFT_ONLY_ASK_GATE`), put over the page's own rules, must leave
 *  the question short of twenty zeros, so the row can see such a gate.
 *
 *  Each row attaches what steps 0 to 4 read with its steps' outcomes, and a screenshot of the page,
 *  and on the editable page another after typing.
 *
 *  @stack real each row stores its documents through the server's API and its page fetches the
 *  tree it draws from the server, and the typing goes through the document's live room
 */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";

import { nextFrames } from "./frames";
import { type LayoutReading, measureLayout } from "./layout-measure";
import {
  attachRecord,
  attachScreenshot,
  awaitDrawn,
  type BaseSource,
  baseName,
  baseSource,
  breachLines,
  type ChromeNudge,
  caretPlace,
  chromeDifferences,
  DEEP_DOCUMENTS,
  type DocumentShape,
  deadlineStep,
  drawnShape,
  editorOf,
  editorState,
  editorTree,
  engineDocumentWithin,
  type GateCount,
  type Geometry,
  gateProblems,
  levelVerdicts,
  NESTING_GATE_RULES,
  narrowTexts,
  nudgeChrome,
  ONE_PARAGRAPH,
  openLayoutPage,
  readChrome,
  readLevels,
  type SeededView,
  type StepRecord,
  seedProject,
  seedView,
  setNestingGates,
  shapeDifferences,
  shapeOf,
  type TextBox,
  typeAtDeepestEnd,
  typedAtDeepest,
  VIEWS,
  type View,
  visit,
  WINDOW,
} from "./nesting-layout";
import { engineDocument } from "./read-back";
import { type Browser, expect, type Locator, type Page, type TestInfo, test } from "./test";

/** What step 5 types at the end of the deepest block. */
const TYPED = "zz";

const REFERENCE_STEP = "the one-paragraph page's chrome";
const STEP_0 = "step 0: the page draws the stored document";

/** Each step's deadline, in milliseconds. */
const DEADLINES = {
  base: 150_000,
  chrome: 15_000,
  draw: 90_000,
  gates: 5_000,
  layout: 30_000,
  levels: 30_000,
  type: 90_000,
  verdict: 5_000,
} as const;

/** How long step 5 lets the headless engine read back `getMarkdown()`: well inside the step's
 *  deadline, so an engine that hangs fails the step with its own error and is killed. */
const ENGINE_MS = 30_000;

/** A row's budget: the sum of its steps' deadlines, with room for its seeds, its contexts and its
 *  attachments. */
const ROW_BUDGET_MS = 12 * 60_000;

/** The documents the base must fail step 1 or step 3 for. */
const BASE_FAILS: ReadonlySet<string> = new Set<(typeof DEEP_DOCUMENTS)[number]["name"]>([
  "list-nested-33-deep",
  "quotes-nested-100-deep",
]);

/** A document for one page: its name in the records, the markdown stored, and the shape the page
 *  must draw. */
interface DeepView {
  readonly expected: DocumentShape;
  readonly markdown: string;
  readonly name: string;
  readonly view: View;
}

interface DeepViewRecord {
  readonly base: string;
  readonly failures: string[];
  readonly name: string;
  readonly readings: Record<string, unknown>;
  readonly steps: StepRecord[];
  readonly view: View;
}

/** What the base reads of the document: its levels and text blocks, the layout rule's reading,
 *  its text blocks without twenty characters of room, its nesting gates, and what is wrong with
 *  it as a base. */
interface BaseReading {
  readonly gates: GateCount;
  readonly geometry: Geometry;
  readonly layout: LayoutReading;
  readonly narrow: readonly TextBox[];
  readonly problems: readonly string[];
}

/** Reads the base's drawing of the document `head` draws: on `head` itself with its nesting gates
 *  taken out and put back after, or on a page of the base's dist, which must draw the same document
 *  and hold no nesting gate. */
async function readBase(
  browser: Browser,
  base: BaseSource,
  head: Page,
  seeded: SeededView,
  expected: DocumentShape
): Promise<BaseReading> {
  if (base.kind === "gates-removed") {
    const gates = await setNestingGates(head, "remove");
    try {
      const geometry = await readLevels(editorOf(head, seeded.view));
      // A read of the page `setNestingGates` laid out again, frames after it took the gates out.
      const layout = await head.evaluate(measureLayout);
      const problems = gateProblems("this build's page", gates, NESTING_GATE_RULES);
      return { gates, geometry, layout, narrow: narrowTexts(geometry), problems };
    } finally {
      await setNestingGates(head, "restore");
    }
  }
  const page = await openLayoutPage(browser, WINDOW, base.dist);
  try {
    await visit(page.page, seeded.path);
    await awaitDrawn(page.page, seeded.view, DEADLINES.draw);
    const editor = editorOf(page.page, seeded.view);
    const drawn = shapeDifferences("the base's drawn page", expected, await drawnShape(editor));
    const gates = await setNestingGates(page.page, "count");
    const geometry = await readLevels(editor);
    // A read of the base's page once `awaitDrawn` read its drawing still.
    const layout = await page.page.evaluate(measureLayout);
    const problems = [...drawn, ...gateProblems("the base's page", gates, 0)];
    return { gates, geometry, layout, narrow: narrowTexts(geometry), problems };
  } finally {
    await page.context.close();
  }
}

/** Step 0: opens `seeded`'s page, waits for its drawing to hold still, and answers how what the
 *  page draws, the editor's own document and the server's stored tree each part from `expected`. */
async function drawnDifferences(
  page: Page,
  seeded: SeededView,
  expected: DocumentShape
): Promise<string[]> {
  await visit(page, seeded.path);
  await awaitDrawn(page, seeded.view, DEADLINES.draw);
  const editor = editorOf(page, seeded.view);
  const drawn = await drawnShape(editor);
  const tree = await editorTree(editor);
  const stored = await seeded.stored();
  return [
    ...shapeDifferences("the drawn page", expected, drawn),
    ...shapeDifferences("the editor's document", expected, shapeOf(tree)),
    ...shapeDifferences(
      "the server's stored tree",
      expected,
      stored === undefined ? undefined : shapeOf(stored)
    ),
  ];
}

/** Stores `markdown` for `view` beside a one-paragraph document, draws both on their page at the
 *  head and runs the steps of this file's head comment, and answers the record, which it also
 *  attaches with a screenshot of the page. */
async function checkDeepView(
  browser: Browser,
  testInfo: TestInfo,
  { expected, markdown, name, view }: DeepView
): Promise<DeepViewRecord> {
  const base = baseSource();
  const record: DeepViewRecord = {
    base: baseName(base),
    failures: [],
    name,
    readings: {},
    steps: [],
    view,
  };
  const fail = (step: string, problems: readonly string[]): void => {
    for (const problem of problems) record.failures.push(`${step}: ${problem}`);
  };
  const title = `${name} on the ${view} page`;
  const reference = fixture(ONE_PARAGRAPH);
  expect(shapeOf(reference.pm_json).blocks, `${ONE_PARAGRAPH} is one paragraph`).toHaveLength(1);
  await seedProject();
  const referenceSeed = await seedView(view, reference.markdown, `${name} beside one paragraph`);
  const seeded = await seedView(view, markdown, name);
  const head = await openLayoutPage(browser, WINDOW);
  const { page } = head;
  const editor = editorOf(page, view);
  try {
    const referenceChrome = await deadlineStep(
      record.steps,
      REFERENCE_STEP,
      DEADLINES.draw,
      async () => {
        await visit(page, referenceSeed.path);
        await awaitDrawn(page, view, DEADLINES.draw);
        return readChrome(page);
      }
    );
    if (!referenceChrome.ok) fail(REFERENCE_STEP, [referenceChrome.error]);

    const step0 = await deadlineStep(record.steps, STEP_0, DEADLINES.draw, () =>
      drawnDifferences(page, seeded, expected)
    );
    const differences = step0.ok ? step0.value : [step0.error];
    record.readings.step0 = {
      differences,
      expected: { deepest: expected.deepest, textBlocks: expected.blocks.length },
    };
    if (differences.length > 0) {
      fail("step 0", differences);
      return record;
    }

    const layout = await deadlineStep(
      record.steps,
      "step 1: the layout rule",
      DEADLINES.layout,
      () => page.evaluate(measureLayout)
    );
    if (layout.ok) {
      record.readings.step1 = layout.value;
      fail("step 1", breachLines(layout.value));
    } else {
      fail("step 1", [layout.error]);
    }

    const chrome = await deadlineStep(record.steps, "step 2: the chrome", DEADLINES.chrome, () =>
      readChrome(page)
    );
    if (chrome.ok && referenceChrome.ok) {
      const moved = chromeDifferences(view, referenceChrome.value, chrome.value);
      record.readings.step2 = { moved, now: chrome.value, oneParagraph: referenceChrome.value };
      fail("step 2", moved);
    } else {
      fail("step 2", [chrome.ok ? "no reading of the one-paragraph page's chrome" : chrome.error]);
    }

    const levels = await deadlineStep(
      record.steps,
      "step 3: twenty characters of room for every text block",
      DEADLINES.levels,
      () => readLevels(editor)
    );
    if (levels.ok) {
      const narrow = narrowTexts(levels.value);
      record.readings.step3 = {
        narrow,
        rootWidth: levels.value.rootWidth,
        texts: levels.value.texts,
      };
      fail(
        "step 3",
        narrow.map(
          (text) =>
            `the text block ${JSON.stringify(text.text)} at depth ${text.depth} is ` +
            `${text.width.toFixed(2)} px wide, under the ${text.twenty.toFixed(2)} px of ` +
            "twenty zeros"
        )
      );
    } else {
      fail("step 3", [levels.error]);
    }

    // In the default mode `readBase` holds the head to its gate count as it takes the gates out.
    if (base.kind === "build") {
      const gates = await deadlineStep(
        record.steps,
        "the head's nesting gates",
        DEADLINES.gates,
        () => setNestingGates(page, "count")
      );
      fail(
        "the head's nesting gates",
        gates.ok ? gateProblems("the head's page", gates.value, NESTING_GATE_RULES) : [gates.error]
      );
    }

    const baseReading = await deadlineStep(
      record.steps,
      `the base's levels (${record.base})`,
      DEADLINES.base,
      () => readBase(browser, base, page, seeded, expected)
    );
    if (baseReading.ok) {
      const {
        gates: baseGates,
        geometry,
        layout: baseLayout,
        narrow,
        problems,
      } = baseReading.value;
      record.readings.base = {
        breaches: breachLines(baseLayout),
        gates: baseGates,
        levels: geometry.levels,
        narrow,
      };
      fail("the base", problems);
      if (BASE_FAILS.has(name) && baseLayout.breaches.length === 0 && narrow.length === 0) {
        fail("the base", [
          "it keeps the layout rule and twenty characters of room for every text block, so this " +
            "row cannot see the defect it holds the head against",
        ]);
      }
    } else {
      fail("the base", [baseReading.error]);
    }

    const verdicts = await deadlineStep(
      record.steps,
      "step 4: each level's indent",
      DEADLINES.verdict,
      async () => {
        if (!levels.ok || !baseReading.ok) {
          throw new Error("no reading of the head's or the base's levels");
        }
        return levelVerdicts(levels.value, baseReading.value.geometry);
      }
    );
    if (verdicts.ok) {
      record.readings.step4 = {
        head: levels.ok ? levels.value.levels : [],
        verdicts: verdicts.value.verdicts,
      };
      fail("step 4", verdicts.value.problems);
    } else {
      fail("step 4", [verdicts.error]);
    }

    if (view !== "editable") return record;

    await attachScreenshot(page, testInfo, `${title} before typing`).catch((error: unknown) => {
      fail("the screenshot before typing", [String(error)]);
    });
    const typedShape = typedAtDeepest(expected, TYPED);
    const typing = await deadlineStep(
      record.steps,
      "step 5: typing at the end of the deepest block",
      DEADLINES.type,
      async () => {
        const before = await typeAtDeepestEnd(page, editor, TYPED);
        // Each read sets `drawn` to how the drawn page parts from the typed shape, or to why the
        // page could not be read, so where no read matches in time the step fails on the last.
        let drawn = ["the drawn page: no read of its shape ran"];
        await expect
          .poll(
            async () => {
              drawn = await drawnShape(editor).then(
                (shape) => shapeDifferences("the drawn page", typedShape, shape),
                (error: unknown) => [
                  "the drawn page: a read of its shape failed: " +
                    (error instanceof Error ? error.message : String(error)),
                ]
              );
              return drawn;
            },
            { message: "the typed text never reached the drawn page", timeout: 15_000 }
          )
          .toEqual([])
          .catch(() => undefined);
        const state = await editorState(editor);
        const caret = await caretPlace(editor);
        const readBack = await engineDocumentWithin(state.markdown, ENGINE_MS);
        return {
          before,
          caret,
          differences: [
            ...drawn,
            ...shapeDifferences("the editor's document", typedShape, shapeOf(state.tree)),
            ...shapeDifferences(
              "getMarkdown() read back by the headless engine",
              typedShape,
              shapeOf(readBack)
            ),
          ],
          markdown: state.markdown,
        };
      }
    );
    if (typing.ok) {
      const { before, caret, differences: typed } = typing.value;
      record.readings.step5 = typing.value;
      if (before.depth !== expected.deepest) {
        fail("step 5", [
          `the click went to the text block ${JSON.stringify(before.text)} at depth ` +
            `${before.depth}, where the deepest is at depth ${expected.deepest}`,
        ]);
      }
      fail("step 5", typed);
      if (!caret.inside) {
        fail("step 5", [
          `the caret stands at ${JSON.stringify(caret.caret)}, outside the part of the column ` +
            `the window shows, ${JSON.stringify(caret.column)}`,
        ]);
      }
    } else {
      fail("step 5", [typing.error]);
    }

    const again = await deadlineStep(
      record.steps,
      "steps 1 and 2 after typing",
      DEADLINES.layout,
      async () => {
        // The layout rule reads the page where the typing left it. Step 2 reads from the window's
        // top-left corner and puts the window back, so the screenshot after typing shows the caret.
        const layout = await page.evaluate(measureLayout);
        return { chrome: await readChrome(page), layout };
      }
    );
    if (again.ok) {
      record.readings.afterTyping = again.value;
      fail("step 1 after typing", breachLines(again.value.layout));
      fail(
        "step 2 after typing",
        referenceChrome.ok
          ? chromeDifferences(view, referenceChrome.value, again.value.chrome)
          : ["no reading of the one-paragraph page's chrome"]
      );
    } else {
      fail("steps 1 and 2 after typing", [again.error]);
    }
    return record;
  } finally {
    await attachScreenshot(
      page,
      testInfo,
      view === "editable" && record.readings.step5 !== undefined
        ? `${title} after typing`
        : `${title} as drawn`
    ).catch((error: unknown) => {
      fail("the screenshot", [String(error)]);
    });
    await attachRecord(testInfo, title, record);
    await head.context.close();
  }
}

for (const { deepest, name } of DEEP_DOCUMENTS) {
  for (const view of VIEWS) {
    const title = `${name} on the ${view} page keeps the page in place and its text room to read`;
    // SLOW(>=2s): a deep document and a one-paragraph one stored through the API, both drawn on
    // their page at the head, the deep one again at the base, and every step of the check read.
    test(title, async ({ browser }, testInfo) => {
      // Each step ends at its own deadline (`DEADLINES`), so a row that hangs fails its steps one
      // by one rather than at this budget, which is their sum with room for the seeds.
      test.setTimeout(ROW_BUDGET_MS);
      const entry = fixture(name);
      const expected = shapeOf(entry.pm_json);
      expect(expected.deepest, `${name}'s deepest level`).toBe(deepest);
      const record = await checkDeepView(browser, testInfo, {
        expected,
        markdown: entry.markdown,
        name,
        view,
      });
      expect(record.failures, `${name} on the ${view} page against ${record.base}`).toEqual([]);
    });
  }
}

const CONTROL_TITLE =
  "a version stored without its deepest level fails step 0 before any geometry is read";

// SLOW(>=2s): two documents stored through the API, one drawn on its page and read back.
test(CONTROL_TITLE, async ({ browser }, testInfo) => {
  // The row reads the one-paragraph page and step 0 alone, each under its own deadline.
  test.setTimeout(ROW_BUDGET_MS);
  const entry = fixture("list-nested-33-deep");
  const lines = entry.markdown.trimEnd().split("\n");
  const control = `${lines.slice(0, -1).join("\n")}\n`;
  const expected = shapeOf(entry.pm_json);
  // The control is the corpus file with its last line, the deepest item, taken off, as the
  // browser's own engine reads it.
  expect(shapeOf(engineDocument(control)).deepest, "the control's deepest level").toBe(
    expected.deepest - 1
  );
  const record = await checkDeepView(browser, testInfo, {
    expected,
    markdown: control,
    name: "list-nested-33-deep without its deepest level",
    view: "version",
  });
  expect(record.steps.map(({ step }) => step)).toEqual([REFERENCE_STEP, STEP_0]);
  expect(record.failures.length).toBeGreaterThan(0);
  expect(record.failures.filter((failure) => !failure.startsWith("step 0: "))).toEqual([]);
  const shallower = `deepest level is ${expected.deepest - 1} where the corpus file's is `;
  expect(
    record.failures.some((failure) => failure.includes(`${shallower}${expected.deepest}`)),
    record.failures.join("\n")
  ).toBe(true);
});

const CHROME_CONTROL_TITLE =
  "step 2 reports a column moved 2 px, a margin or panel 2 px shorter, and a panel that scrolls";

/** The document the chrome control draws: its page scrolls down at the window, so a sticky panel
 *  that scrolls with the page leaves its place. */
const CHROME_CONTROL_DOCUMENT = "list-nested-33-deep";

/** The changes the chrome control makes to its page, each with the start of the line of step 2
 *  that must report it. */
const CHROME_NUDGES: readonly { readonly nudge: ChromeNudge; readonly reported: string }[] = [
  { nudge: "column moved", reported: "sidebar: left " },
  { nudge: "margin shorter", reported: "priorityMargin: height " },
  { nudge: "panel shorter", reported: "sidebarPanel: height " },
  { nudge: "panel scrolls", reported: "sidebarPanel after a " },
];

// SLOW(>=2s): two priorities stored through the API, both drawn on their page, and the chrome read
// around each of four changes of it.
test(CHROME_CONTROL_TITLE, async ({ browser }, testInfo) => {
  // Two pages' draws, each ending at its own deadline, with room for the seeds and the reads.
  test.setTimeout(2 * DEADLINES.draw + 60_000);
  const view: View = "description";
  const referenceSeed = await seedView(
    view,
    fixture(ONE_PARAGRAPH).markdown,
    "the chrome control beside one paragraph"
  );
  const seeded = await seedView(view, fixture(CHROME_CONTROL_DOCUMENT).markdown, "chrome control");
  const { context, page } = await openLayoutPage(browser, WINDOW);
  const record: Record<string, unknown> = {};
  try {
    await visit(page, referenceSeed.path);
    await awaitDrawn(page, view, DEADLINES.draw);
    const oneParagraph = await readChrome(page);
    record.oneParagraph = oneParagraph;
    await visit(page, seeded.path);
    await awaitDrawn(page, view, DEADLINES.draw);
    const drawn = await readChrome(page);
    record.drawn = drawn;
    // What decides the control's scope: step 2 holds on the page as drawn, and the page scrolls
    // down, so step 2 reads its sticky panels a second time.
    expect(chromeDifferences(view, oneParagraph, drawn), "step 2 on the page as drawn").toEqual([]);
    expect(drawn.scrolled, "step 2's read of the sticky panels after a scroll").not.toBeNull();
    const failures: string[] = [];
    const controls: { readonly nudge: ChromeNudge; readonly lines: readonly string[] }[] = [];
    record.controls = controls;
    for (const { nudge, reported } of CHROME_NUDGES) {
      await nudgeChrome(page, nudge);
      try {
        const lines = chromeDifferences(view, oneParagraph, await readChrome(page));
        controls.push({ lines, nudge });
        if (!lines.some((line) => line.startsWith(reported))) {
          failures.push(`${nudge}: step 2 reports no line that starts "${reported}"`);
        }
      } finally {
        await nudgeChrome(page, null);
      }
    }
    const restored = chromeDifferences(view, oneParagraph, await readChrome(page));
    record.restored = restored;
    expect(failures, JSON.stringify(controls)).toEqual([]);
    expect(restored, "step 2 once every change is taken off").toEqual([]);
  } finally {
    await attachRecord(testInfo, CHROME_CONTROL_TITLE, record);
    await context.close();
  }
});

const ASK_TITLE =
  "an open ask's question keeps twenty zeros of room at the top level, in an 8-deep list, in a " +
  "33-deep list and in 60 nested quotes";

/** How far two readings of one box may part and still be the same box. */
const SAME_PX = 1;

/** The corpus's open ask stored as a version: its name in the record, its markdown, the level its
 *  question stands at, and whether the box that holds its frame has room for the frame's borders,
 *  its padding and twenty characters (`wide`) or not (`narrow`). */
interface AskDocument {
  readonly markdown: string;
  readonly name: string;
  readonly questionLevel: number;
  readonly room: "narrow" | "wide";
}

/** `ask` in the deepest item of the first `depth` levels of `list-nested-33-deep`: its lines after
 *  a blank line, indented to where that item's text starts. */
function askInList(ask: string, depth: number): string {
  const items = fixture("list-nested-33-deep").markdown.trimEnd().split("\n").slice(0, depth);
  const indent = " ".repeat((items.at(-1) ?? "").indexOf("- ") + 2);
  const lines = ask.trimEnd().split("\n");
  const indented = lines.map((line) => (line === "" ? "" : `${indent}${line}`));
  return `${[...items, "", ...indented].join("\n")}\n`;
}

/** `ask` inside `depth` nested quotes. */
function askInQuotes(ask: string, depth: number): string {
  const prefix = "> ".repeat(depth);
  const lines = ask.trimEnd().split("\n");
  return `${lines.map((line) => `${prefix}${line}`.trimEnd()).join("\n")}\n`;
}

function askDocuments(): AskDocument[] {
  const ask = fixture("ask").markdown;
  return [
    { markdown: ask, name: "an open ask at the top level", questionLevel: 1, room: "wide" },
    {
      markdown: askInList(ask, 8),
      name: "an open ask in an 8-deep list",
      questionLevel: 9,
      room: "wide",
    },
    {
      markdown: askInList(ask, 33),
      name: "an open ask in a 33-deep list",
      questionLevel: 34,
      room: "narrow",
    },
    {
      markdown: askInQuotes(ask, 60),
      name: "an open ask in 60 nested quotes",
      questionLevel: 61,
      room: "narrow",
    },
  ];
}

/** A gate for the ask's frame that steps it back over its 4 px left border and 1 rem left padding
 *  alone, where the box that holds it leaves less than those and twenty characters, and keeps its
 *  1 rem right padding and 1 px right border: its question then has 37 px less than the holder
 *  where the gate stays open, and 17 px less where it steps back. */
const LEFT_ONLY_ASK_GATE =
  ".dispatch-doc .milkdown .editor .proof-typed-block-ask:not(:where(.not-prose, .not-prose *)) {" +
  " margin-left: clamp(calc(-4px - 1rem), calc((100% - 4px - 1rem - 20ch) * 1000), 0px)" +
  " !important; margin-right: 0px !important; padding-right: 1rem !important; }";

const LEFT_ONLY_ASK_GATE_ID = "deep-layout-left-only-ask-gate";

/** `editor`'s levels under `LEFT_ONLY_ASK_GATE`, which a style sheet of the row's own puts over
 *  the page's rules and takes off after. Putting it on waits for the frames that lay the page out
 *  again; a read after it is off lays the page out itself (`readLevels`). */
async function readWithLeftOnlyGate(page: Page, editor: Locator): Promise<Geometry> {
  await page.evaluate(
    ({ css, id }) => {
      const style = document.createElement("style");
      style.id = id;
      style.textContent = css;
      document.head.append(style);
    },
    { css: LEFT_ONLY_ASK_GATE, id: LEFT_ONLY_ASK_GATE_ID }
  );
  try {
    await nextFrames(page);
    return await readLevels(editor);
  } finally {
    await page.evaluate((id) => document.getElementById(id)?.remove(), LEFT_ONLY_ASK_GATE_ID);
  }
}

/** The ask in one reading of the levels: the text blocks at its question's level that hold the
 *  question, those of them narrower than twenty zeros of their font (`narrowTexts`), and its
 *  content hole's level at that depth. */
interface AskReading {
  readonly content: readonly Geometry["levels"][number][];
  readonly narrow: readonly TextBox[];
  readonly question: readonly TextBox[];
}

function askReading(geometry: Geometry, question: string, level: number): AskReading {
  const boxes = geometry.texts.filter(
    (text) => text.depth === level && question.startsWith(text.text)
  );
  return {
    content: geometry.levels.filter((one) => one.kind === "typed" && one.depth === level),
    narrow: narrowTexts(geometry).filter((text) => boxes.includes(text)),
    question: boxes,
  };
}

/** What is wrong with the room `reading` gives the question: no one text block holds it, or that
 *  block is narrower than twenty zeros of its font. */
function questionProblems(reading: AskReading): string[] {
  if (reading.question.length !== 1) {
    return [`${reading.question.length} text blocks hold the question, where one should`];
  }
  return reading.narrow.map(
    (text) =>
      `the question ${JSON.stringify(text.text)} has ${text.width.toFixed(2)} px of room, under ` +
      `the ${text.twenty.toFixed(2)} px of twenty zeros`
  );
}

/** How the head's frame parts from the base's where the box that holds it has room for it: where
 *  its content starts in that box, and how wide its question is. */
function frameChanges(head: AskReading, base: AskReading): string[] {
  const [content] = head.content;
  const [baseContent] = base.content;
  const [question] = head.question;
  const [baseQuestion] = base.question;
  if (content === undefined || baseContent === undefined || baseQuestion === undefined) {
    return [
      `the head draws ${head.content.length} content holes of the ask, and the base ` +
        `${base.content.length} with ${base.question.length} text blocks that hold the question`,
    ];
  }
  const changes: string[] = [];
  if (Math.abs(content.offset - baseContent.offset) > SAME_PX) {
    changes.push(
      `its content starts ${content.offset.toFixed(2)} px into the box that holds it, where the ` +
        `base's starts ${baseContent.offset.toFixed(2)} px in`
    );
  }
  if (question !== undefined && Math.abs(question.width - baseQuestion.width) > SAME_PX) {
    changes.push(
      `its question is ${question.width.toFixed(2)} px wide, where the base's is ` +
        `${baseQuestion.width.toFixed(2)} px`
    );
  }
  return changes;
}

/** What is wrong with `gated`, the ask in a narrow holder read under `LEFT_ONLY_ASK_GATE`: its
 *  question must be one text block, short of twenty zeros. */
function leftOnlyGateProblems(gated: AskReading): string[] {
  const [question, ...more] = gated.question;
  if (question === undefined || more.length > 0) {
    return [`${gated.question.length} text blocks hold the question under it, where one should`];
  }
  if (gated.narrow.length > 0) return [];
  return [
    `it leaves the question ${question.width.toFixed(2)} px of room, no less than the ` +
      `${question.twenty.toFixed(2)} px of twenty zeros, so the row could not see a frame that ` +
      "keeps its right padding and border",
  ];
}

/** The review margin's ask card has a pre-existing clip, repaired separately. Only that same
 *  card clipped by that same margin, with unchanged geometry, is outside this row's verdict. */
function breachesBeyond(head: LayoutReading, base: LayoutReading): LayoutReading {
  const knownClips = base.breaches.filter(
    ({ kind, locator, detail }) =>
      kind === "clipped" &&
      /^\[data-testid="ask-[a-f0-9-]+"\]$/.test(locator) &&
      detail.includes("aside#review-margin")
  );
  return {
    ...head,
    breaches: head.breaches.filter(
      (breach) =>
        !knownClips.some(
          (known) =>
            breach.kind === known.kind &&
            breach.locator === known.locator &&
            breach.detail === known.detail
        )
    ),
  };
}

/** An ask of the ask row with the shape the browser's own engine reads of it, its question's
 *  text, and where it is stored. */
interface SeededAsk extends AskDocument {
  readonly expected: DocumentShape;
  readonly question: string;
  readonly seeded: SeededView;
}

interface AskRecord {
  readonly failures: string[];
  readonly name: string;
  readonly readings: Record<string, unknown>;
  readonly steps: StepRecord[];
}

/** Draws `ask` on `page` and reads it as this file's head comment says of the ask row, each step
 *  under its own deadline, and answers the record. */
async function checkAsk(
  browser: Browser,
  base: BaseSource,
  page: Page,
  testInfo: TestInfo,
  ask: SeededAsk
): Promise<AskRecord> {
  const record: AskRecord = { failures: [], name: ask.name, readings: {}, steps: [] };
  const fail = (step: string, problems: readonly string[]): void => {
    for (const problem of problems) record.failures.push(`${ask.name}: ${step}: ${problem}`);
  };
  const editor = editorOf(page, ask.seeded.view);
  const readingOf = (geometry: Geometry): AskReading =>
    askReading(geometry, ask.question, ask.questionLevel);
  try {
    const step0 = await deadlineStep(record.steps, STEP_0, DEADLINES.draw, () =>
      drawnDifferences(page, ask.seeded, ask.expected)
    );
    const differences = step0.ok ? step0.value : [step0.error];
    record.readings.step0 = differences;
    if (differences.length > 0) {
      fail("step 0", differences);
      return record;
    }

    const layout = await deadlineStep(
      record.steps,
      "step 1: the layout rule",
      DEADLINES.layout,
      () => page.evaluate(measureLayout)
    );
    if (!layout.ok) fail("step 1", [layout.error]);

    const room = await deadlineStep(record.steps, "the question's room", DEADLINES.levels, () =>
      readLevels(editor)
    );
    let head: AskReading | undefined;
    if (room.ok) {
      head = readingOf(room.value);
      record.readings.question = head;
      fail("the question's room", questionProblems(head));
    } else {
      fail("the question's room", [room.error]);
    }

    const baseReading = await deadlineStep(
      record.steps,
      `the base (${baseName(base)})`,
      DEADLINES.base,
      () => readBase(browser, base, page, ask.seeded, ask.expected)
    );
    if (baseReading.ok) {
      const { geometry, layout: baseLayout, problems } = baseReading.value;
      const baseAsk = readingOf(geometry);
      record.readings.base = baseAsk;
      fail("the base", problems);
      if (layout.ok) {
        record.readings.step1 = { base: breachLines(baseLayout), head: breachLines(layout.value) };
        fail("step 1", breachLines(breachesBeyond(layout.value, baseLayout)));
      }
      if (ask.room === "wide") {
        fail(
          "the frame's geometry",
          head === undefined ? ["no reading of the head's ask"] : frameChanges(head, baseAsk)
        );
      }
      if (ask.questionLevel === 34) {
        const ungated = await deadlineStep(
          record.steps,
          "step 1 with nesting gates removed",
          DEADLINES.layout,
          () => readBase(browser, { kind: "gates-removed" }, page, ask.seeded, ask.expected)
        );
        if (ungated.ok) {
          fail("the removed nesting gates", ungated.value.problems);
          const reported = breachesBeyond(ungated.value.layout, baseLayout);
          record.readings.withoutNestingGates = breachLines(reported);
          if (
            !reported.breaches.some(
              ({ kind, locator }) =>
                kind === "page-scroll" && locator === '[aria-label="Document editor"]'
            )
          ) {
            fail("step 1 control", [
              "removing the nesting gates did not report the editor's page-scroll",
            ]);
          }
        } else {
          fail("step 1 control", [ungated.error]);
        }
      }
    } else {
      fail("the base", [baseReading.error]);
    }

    if (ask.room === "narrow") {
      const control = await deadlineStep(
        record.steps,
        "the left-only gate",
        DEADLINES.levels,
        async () => ({
          gated: await readWithLeftOnlyGate(page, editor),
          restored: await readLevels(editor),
        })
      );
      if (control.ok) {
        const gated = readingOf(control.value.gated);
        const restored = readingOf(control.value.restored);
        record.readings.leftOnlyGate = { gated, restored };
        fail("the left-only gate", leftOnlyGateProblems(gated));
        fail("the left-only gate taken off", questionProblems(restored));
      } else {
        fail("the left-only gate", [control.error]);
      }
    }
    return record;
  } finally {
    await attachScreenshot(page, testInfo, ask.name).catch((error: unknown) => {
      fail("the screenshot", [String(error)]);
    });
  }
}

// SLOW(>=2s): four documents stored through the API, each drawn on its page at the head and read
// again at the base, and two of them read once more under a gate the row puts on the page.
test(ASK_TITLE, async ({ browser }, testInfo) => {
  const asks = askDocuments();
  // Each step ends at its own deadline (`DEADLINES`, `ENGINE_MS`); this budget includes their sum
  // for each document and the extra gates-removed reading, with room for the seeds and the page.
  const reads = DEADLINES.layout + 2 * DEADLINES.levels;
  test.setTimeout(
    asks.length * (ENGINE_MS + DEADLINES.draw + reads + DEADLINES.base) + DEADLINES.layout + 60_000
  );
  const [corpusQuestion] = shapeOf(fixture("ask").pm_json).blocks;
  const base = baseSource();
  await seedProject();
  const { context, page } = await openLayoutPage(browser, WINDOW);
  const records: AskRecord[] = [];
  try {
    for (const ask of asks) {
      const expected = shapeOf(await engineDocumentWithin(ask.markdown, ENGINE_MS));
      const question = expected.blocks.find(({ level }) => level === ask.questionLevel);
      // What decides the row's scope: the browser's own engine reads the corpus ask's question at
      // the level the document puts it, inside the ask.
      const found = { kinds: question?.path.split(">").slice(-2), text: question?.text };
      expect(found, `${ask.name}: the first text block at level ${ask.questionLevel}`).toEqual({
        kinds: ["ask", "paragraph"],
        text: corpusQuestion?.text,
      });
      const seeded = await seedView("version", ask.markdown, ask.name);
      const seededAsk = { ...ask, expected, question: question?.text ?? "", seeded };
      records.push(await checkAsk(browser, base, page, testInfo, seededAsk));
    }
  } finally {
    await attachRecord(testInfo, ASK_TITLE, { base: baseName(base), records });
    await context.close();
  }
  const failures = records.flatMap((record) => record.failures);
  expect(failures, `the asks against ${baseName(base)}`).toEqual([]);
});
