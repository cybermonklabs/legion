/** The seven deep documents (`DEEP_DOCUMENTS`), each drawn on the three pages that draw a
 *  document, at a 1280 by 720 window: an issue's spec, which takes typing, version 1 of that
 *  spec, and a priority's description. Each row stores its document through the
 *  API and opens the page as a person does, so the page fetches the tree it draws. Then, each step
 *  under a deadline the row itself holds (`deadlineStep`, `e2e/nesting-layout.ts`), so a step
 *  that hangs fails alone and the row goes on:
 *
 *  0. what the page draws, the editor's own document and the server's stored tree each hold the
 *     corpus file's text blocks, heading levels and ordered container boundaries, with their
 *     text, their count and the deepest level. A difference stops the row before any geometry;
 *  1. the layout rule's instrument (`measureLayout`, `e2e/layout-measure.ts`) finds no breach;
 *  2. the chrome stands as it stands on the same page with a one-paragraph document, both read
 *     from the window's top-left corner with the same sidebar and margin state: the sidebar's
 *     column, and the comments column on a document's page or the priority's margin on a
 *     description's, by their left edge, top edge and width; the priority's margin as tall as its
 *     row; and the sidebar's sticky panel, and the comments column's on a document's page, whole,
 *     at the top of the page and again 720 px further down, or at its bottom, where the page
 *     scrolls (`chromeDifferences`, `e2e/nesting-layout.ts`);
 *  3. every text block that holds text and that the page draws, at every depth, has room at least
 *     as wide as twenty zeros of its own font: its content box where it is laid out as a block,
 *     and the width its text can wrap into on its first line where it is drawn inline
 *     (`TextBox`, `e2e/nesting-layout.ts`);
 *  4. each list, quote and typed-block level keeps the base's indent from the level that holds it
 *     where the base's indent and twenty zeros fit that level's content width, the zeros in the
 *     widest font among the text blocks the level holds at the head, its nested levels' included,
 *     and starts its content where its holder's starts where they do not (`levelVerdicts`; the
 *     base is `e2e/nesting-layout.ts`'s "THE BASE");
 *  5. on the editable page alone, a click at the end of the last block of the deepest level and
 *     the keys `zz` leave that block's text followed by `zz` in the drawing, in the editor's
 *     document and in its `getMarkdown()` read back by the headless engine, with every other block
 *     and the nesting unchanged. The editor keeps focus and a collapsed DOM selection at the
 *     model's intended position in that block, with the DOM range's own caret rectangle inside the
 *     visible column; steps 1 and 2 hold again.
 *
 *  The base must fail step 1 or step 3 for `list-nested-33-deep` and `quotes-nested-100-deep` on
 *  each page, which those rows hold, so the rows see the defect they hold the head against; the
 *  two documents with headings hold the head alone, and ask nothing of the base. Three control
 *  rows store a corpus file changed in one way and hold that step 0 refuses it in what the page
 *  draws, the editor's document and the server's stored tree before any geometry is read:
 *  `list-nested-33-deep` without its deepest level, `headings` with its h1 stored as an h2, and
 *  `blockquote` with its two sibling items merged into one item that holds both paragraphs.
 *  The drawn-shape control hides a required heading directly or through an ancestor, and keeps
 *  visible text in boxless and zero-width blocks, visible overrides below hidden ancestors and
 *  drawn empty blocks. The caret control types into `blockquote` on the editable page and holds
 *  that step 5 accepts its visible caret, and reports blur, a noncollapsed selection, a caret
 *  moved to another block, hidden caret text and a missing DOM range.
 *  The chrome control row draws `list-nested-33-deep` as a
 *  priority's description beside a one-paragraph one, holds that step 2 passes there and that the
 *  page scrolls, and holds that step 2 reports each of four changes made to that page in turn: the
 *  sidebar's column moved 2 px, the priority's margin 2 px shorter, the sidebar's sticky panel
 *  2 px shorter, and that panel scrolling with the page (`nudgeChrome`).
 *
 *  The two ask rows store four corpus documents as versions: `ask`, `ask-in-list-nested-8-deep`,
 *  `ask-in-list-nested-33-deep` and `ask-in-quotes-nested-60-deep`. Step 0 checks their full
 *  structural DOM and stored/editor trees, with the authored question also required to be drawn.
 *  Its paragraph must have twenty zeros of room. Step 1 must
 *  find no breach at all; the base's breaches are recorded beside the head's and excuse none.
 *  Taking out the nesting gates on the 33-deep list must make step 1 report the editor's
 *  page-scroll.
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
  structuralDOMShape,
  type TextBox,
  typeAtDeepestEnd,
  typedAtDeepest,
  VIEWS,
  type View,
  visit,
  WINDOW,
} from "./nesting-layout";
import { engineDocument } from "./read-back";
import { settledValue } from "./settled";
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

async function assertDrawnAskQuestion(editor: Locator, expected: DocumentShape): Promise<void> {
  const questions = expected.blocks.filter(({ path }) => path.endsWith("ask>paragraph"));
  expect(questions, "the corpus ask has one authored question").toHaveLength(1);
  const drawn = await drawnShape(editor);
  for (const question of questions) {
    expect(drawn.blocks, "the authored question's text is drawn").toContainEqual(question);
  }
}

/** Reads the base's drawing of the document `head` draws: on `head` itself with its nesting gates
 *  taken out and put back after, or on a page of the base's dist, which must draw the same document
 *  and hold no nesting gate. */
async function readBase(
  browser: Browser,
  base: BaseSource,
  head: Page,
  seeded: SeededView,
  expected: DocumentShape,
  source: "drawn" | "structural"
): Promise<BaseReading> {
  if (base.kind === "gates-removed") {
    if (source === "structural") {
      await assertDrawnAskQuestion(editorOf(head, seeded.view), expected);
    }
    const gates = await setNestingGates(head, "remove");
    try {
      const geometry = await readLevels(editorOf(head, seeded.view));
      // A read of the page `setNestingGates` laid out again, frames after it took the gates out.
      const layout = await head.evaluate(measureLayout, { column: false });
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
    if (source === "structural") await assertDrawnAskQuestion(editor, expected);
    const shape = source === "drawn" ? await drawnShape(editor) : await structuralDOMShape(editor);
    const drawn = shapeDifferences(
      source === "drawn" ? "the base's drawn page" : "the base's structural DOM",
      expected,
      shape
    );
    const gates = await setNestingGates(page.page, "count");
    const geometry = await readLevels(editor);
    // A read of the base's page once `awaitDrawn` read its drawing still.
    const layout = await page.page.evaluate(measureLayout, { column: false });
    const problems = [...drawn, ...gateProblems("the base's page", gates, 0)];
    return { gates, geometry, layout, narrow: narrowTexts(geometry), problems };
  } finally {
    await page.context.close();
  }
}

/** Step 0 keeps the full structural DOM of a closed ask independently of the model: the card
 *  renders its folded options elsewhere. Required deep documents have no folded content and
 *  must match the strict drawn shape instead. */
async function documentDifferences(
  page: Page,
  seeded: SeededView,
  expected: DocumentShape,
  source: "drawn" | "structural"
): Promise<string[]> {
  await visit(page, seeded.path);
  await awaitDrawn(page, seeded.view, DEADLINES.draw);
  const editor = editorOf(page, seeded.view);
  if (source === "structural") await assertDrawnAskQuestion(editor, expected);
  const shape = source === "drawn" ? await drawnShape(editor) : await structuralDOMShape(editor);
  const tree = await editorTree(editor);
  const stored = await seeded.stored();
  return [
    ...shapeDifferences(
      source === "drawn" ? "the drawn page" : "the structural DOM",
      expected,
      shape
    ),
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
      documentDifferences(page, seeded, expected, "drawn")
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
      () => page.evaluate(measureLayout, { column: false })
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
            `the ${text.layout} text block ${JSON.stringify(text.text)} at depth ${text.depth} ` +
            `has ${text.width.toFixed(2)} px of room, under the ${text.twenty.toFixed(2)} px of ` +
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
      () => readBase(browser, base, page, seeded, expected, "drawn")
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
      "step 5: typing at the end of the last block of the deepest level",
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
        const caret = await caretPlace(editor, { ...before, text: `${before.text}${TYPED}` });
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
      fail("step 5", caret.problems);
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
        const layout = await page.evaluate(measureLayout, { column: false });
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

const STEP_0_SOURCES = [
  "the drawn page",
  "the editor's document",
  "the server's stored tree",
] as const;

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
  for (const source of STEP_0_SOURCES) {
    const shallower =
      `step 0: ${source}: its deepest level is ${expected.deepest - 1} where the corpus ` +
      `file's is ${expected.deepest}`;
    expect(
      record.failures.some((failure) => failure.startsWith(shallower)),
      record.failures.join("\n")
    ).toBe(true);
  }
});

/** A sibling merge keeps every text block's path, text and level; only the structure sees it. */
const SHAPE_CONTROLS = [
  {
    blocksPart: true,
    corpus: ["heading 1", "heading 2", "heading 3"],
    document: "headings",
    pattern: /^# /m,
    replacement: "## ",
    stored: ["heading 2", "heading 2", "heading 3"],
    title: "a version stored with its h1 as an h2 fails step 0 before any geometry is read",
  },
  {
    blocksPart: false,
    corpus: [
      "open blockquote",
      "paragraph",
      "open bullet_list",
      "open list_item",
      "paragraph",
      "close list_item",
      "open list_item",
      "paragraph",
      "close list_item",
      "close bullet_list",
      "close blockquote",
    ],
    document: "blockquote",
    pattern: /^> - second item$/m,
    replacement: ">\n>   second item",
    stored: [
      "open blockquote",
      "paragraph",
      "open bullet_list",
      "open list_item",
      "paragraph",
      "paragraph",
      "close list_item",
      "close bullet_list",
      "close blockquote",
    ],
    title:
      "a version stored with two sibling items merged into one fails step 0 before any " +
      "geometry is read",
  },
] as const;

for (const control of SHAPE_CONTROLS) {
  // SLOW(>=2s): two documents stored through the API, one drawn on its page and read back.
  test(control.title, async ({ browser }, testInfo) => {
    test.setTimeout(ROW_BUDGET_MS);
    const entry = fixture(control.document);
    const expected = shapeOf(entry.pm_json);
    const markdown = entry.markdown.replace(control.pattern, control.replacement);
    const stored = shapeOf(engineDocument(markdown));
    expect(expected.structure, "the corpus file's structure").toEqual(control.corpus);
    expect(stored.structure, "the stored text's structure").toEqual(control.stored);
    expect(stored.blocks.map(({ text }) => text)).toEqual(expected.blocks.map(({ text }) => text));
    expect(stored.deepest).toBe(expected.deepest);
    expect(
      JSON.stringify(stored.blocks) !== JSON.stringify(expected.blocks),
      "whether the text blocks alone part the stored text from the corpus file"
    ).toBe(control.blocksPart);
    const record = await checkDeepView(browser, testInfo, {
      expected,
      markdown,
      name: control.title,
      view: "version",
    });
    expect(record.steps.map(({ step }) => step)).toEqual([REFERENCE_STEP, STEP_0]);
    expect(record.failures.filter((failure) => !failure.startsWith("step 0: "))).toEqual([]);
    for (const source of STEP_0_SOURCES) {
      expect(
        record.failures.some((failure) =>
          failure.startsWith(`step 0: ${source}: its structure differs`)
        ),
        record.failures.join("\n")
      ).toBe(true);
    }
  });
}

async function underStyle<Value>(
  page: Page,
  css: string,
  read: () => Promise<Value>
): Promise<Value> {
  const style = await page.addStyleTag({ content: css });
  try {
    await nextFrames(page);
    return await read();
  } finally {
    await style.evaluate((element) => {
      element.parentNode?.removeChild(element);
    });
    await nextFrames(page);
  }
}

const DRAWN_CONTROL_TITLE =
  "step 0 rejects hidden headings and keeps visible boxless, zero-width and empty blocks";

// SLOW(>=2s): two corpus documents stored through the API and drawn with visibility controls.
test(DRAWN_CONTROL_TITLE, async ({ browser }, testInfo) => {
  test.setTimeout(2 * DEADLINES.draw + 60_000);
  await seedProject();
  const { context, page } = await openLayoutPage(browser, WINDOW);
  const record: Record<string, unknown> = {};
  try {
    const entry = fixture("list-nested-33-deep-with-headings");
    const expected = shapeOf(entry.pm_json);
    const version = await seedView("version", entry.markdown, DRAWN_CONTROL_TITLE);
    await visit(page, version.path);
    await awaitDrawn(page, "version", DEADLINES.draw);
    const editor = editorOf(page, "version");
    expect(shapeDifferences("drawn", expected, await drawnShape(editor))).toEqual([]);
    expect(expected.blocks.filter(({ path }) => path.endsWith("heading 2"))).toHaveLength(1);
    await expect(editor.locator("h2")).toHaveCount(1);
    const controls = [
      {
        css: "h2 { display: none !important; }",
        rejects: true,
        state: { display: "none", hasBox: false, hasText: false },
        title: "display none",
      },
      {
        css: "h2 { visibility: hidden !important; }",
        rejects: true,
        state: { hasBox: true, hasText: true, visibility: "hidden" },
        title: "visibility hidden",
      },
      {
        css: "li:has(> h2) { display: none !important; }",
        rejects: true,
        state: { hasBox: false, hasText: false, parentDisplay: "none" },
        title: "display none ancestor",
      },
      {
        css: "li:has(> h2) { visibility: hidden !important; }",
        rejects: true,
        state: { hasBox: true, hasText: true, parentVisibility: "hidden", visibility: "hidden" },
        title: "visibility hidden ancestor",
      },
      {
        css: "h2 { content-visibility: hidden !important; }",
        rejects: true,
        state: { contentVisibility: "hidden", hasBox: true, hasText: true },
        title: "own content skipping",
      },
      {
        css: "li:has(> h2) { content-visibility: hidden !important; }",
        rejects: true,
        state: {
          hasText: true,
          native: { layout: false },
          parentContentVisibility: "hidden",
          parentHeight: 0,
        },
        title: "ancestor content skipping with retained text rectangles",
      },
      {
        css: ":is(li, h1, h2) { display: contents !important; }",
        rejects: false,
        state: { display: "contents", hasBox: false, hasText: true, parentDisplay: "contents" },
        title: "boxless blocks and ancestors",
      },
      {
        css: "h2 { width: 0px !important; }",
        rejects: false,
        state: { hasBox: true, hasText: true, width: 0 },
        title: "zero width",
      },
      {
        css:
          "li { visibility: hidden !important; } " +
          ".milkdown .editor :is(p, h1, h2) { visibility: visible !important; }",
        rejects: false,
        state: { hasBox: true, hasText: true, parentVisibility: "hidden", visibility: "visible" },
        title: "visible descendants of hidden ancestors",
      },
      {
        css:
          "li { visibility: hidden !important; } " +
          ".milkdown .editor :is(p, h1, h2) " +
          "{ display: contents !important; visibility: visible !important; }",
        rejects: false,
        state: {
          display: "contents",
          hasBox: false,
          hasText: true,
          parentVisibility: "hidden",
          visibility: "visible",
        },
        title: "boxless visible override below a hidden boxed ancestor",
      },
      {
        css: "h2 { position: relative !important; top: 200vh !important; }",
        rejects: false,
        state: { belowWindow: true, native: { layout: true } },
        title: "ordinary offscreen text",
      },
    ] as const;
    for (const control of controls) {
      await underStyle(page, `.milkdown .editor ${control.css}`, async () => {
        const state = await editor.locator("h2").evaluate((heading) => {
          const parent = heading.parentElement;
          if (parent === null) throw new Error("the heading has no parent");
          const options = {
            layout: { contentVisibilityAuto: false },
            visibility: { contentVisibilityAuto: false, visibilityProperty: true },
            auto: { contentVisibilityAuto: true, visibilityProperty: true },
          };
          const native = {
            layout: heading.checkVisibility(options.layout),
            visibility: heading.checkVisibility(options.visibility),
            auto: heading.checkVisibility(options.auto),
          };
          const range = document.createRange();
          range.selectNodeContents(heading);
          return {
            belowWindow: heading.getBoundingClientRect().top > window.innerHeight,
            contentVisibility: getComputedStyle(heading).contentVisibility,
            display: getComputedStyle(heading).display,
            hasBox: heading.getClientRects().length > 0,
            hasText: range.getClientRects().length > 0,
            native,
            options,
            parentContentVisibility: getComputedStyle(parent).contentVisibility,
            parentDisplay: getComputedStyle(parent).display,
            parentHeight: parent.getBoundingClientRect().height,
            parentVisibility: getComputedStyle(parent).visibility,
            visibility: getComputedStyle(heading).visibility,
            width: heading.getBoundingClientRect().width,
          };
        });
        expect(state, `${control.title} is injected`).toMatchObject(control.state);
        const drawn = await drawnShape(editor);
        const structural = await structuralDOMShape(editor);
        const problems = shapeDifferences("drawn", expected, drawn);
        record[control.title] = { drawn, problems, state, structural };
        await testInfo.attach(control.title, {
          body: await page.screenshot({ fullPage: true }),
          contentType: "image/png",
        });
        expect(problems.length > 0, `${control.title} changes the drawn shape`).toBe(
          control.rejects
        );
        expect(shapeDifferences("editor", expected, shapeOf(await editorTree(editor)))).toEqual([]);
        expect(shapeDifferences("structural DOM", expected, structural)).toEqual([]);
      });
      expect(shapeDifferences("restored", expected, await drawnShape(editor))).toEqual([]);
    }
    const stored = await version.stored();
    expect(stored).toBeDefined();
    expect(shapeDifferences("stored", expected, stored && shapeOf(stored))).toEqual([]);

    const emptyEntry = fixture("nested-empty-items");
    const emptyExpected = shapeOf(emptyEntry.pm_json);
    expect(emptyExpected.blocks.filter(({ text }) => text.length === 0).length).toBeGreaterThan(0);
    const emptyVersion = await seedView(
      "version",
      emptyEntry.markdown,
      `${DRAWN_CONTROL_TITLE} empty`
    );
    await visit(page, emptyVersion.path);
    await awaitDrawn(page, "version", DEADLINES.draw);
    const emptyStyle = ".milkdown .editor p { display: block !important; width: 0px !important; }";
    await underStyle(page, emptyStyle, async () => {
      // The injected rule fixes these boxes before this synchronous read.
      const emptyBoxes = await editor.evaluate((root) =>
        [...root.querySelectorAll("p")]
          .filter((paragraph) => paragraph.textContent === "")
          .map((paragraph) => ({
            rectangles: paragraph.getClientRects().length,
            visibility: getComputedStyle(paragraph).visibility,
            width: paragraph.getBoundingClientRect().width,
          }))
      );
      expect(emptyBoxes.length).toBeGreaterThan(0);
      for (const box of emptyBoxes) {
        expect(box.rectangles).toBeGreaterThan(0);
        expect(box.visibility).toBe("visible");
        expect(box.width).toBe(0);
      }
      const drawn = await drawnShape(editor);
      record.empty = { drawn, emptyBoxes };
      expect(shapeDifferences("drawn empty blocks", emptyExpected, drawn)).toEqual([]);
    });
    expect(
      shapeDifferences("restored empty blocks", emptyExpected, await drawnShape(editor))
    ).toEqual([]);
  } finally {
    await attachRecord(testInfo, DRAWN_CONTROL_TITLE, record);
    await context.close();
  }
});

const FOLD_CONTROL_TITLE = "step 0 rejects a real outliner fold without changing the document";

// SLOW(>=2s): a deep live document folded and unfolded through its own outline control.
test(FOLD_CONTROL_TITLE, async ({ browser }, testInfo) => {
  test.setTimeout(DEADLINES.draw + 60_000);
  await seedProject();
  const entry = fixture("list-nested-33-deep-with-headings");
  const expected = shapeOf(entry.pm_json);
  const seeded = await seedView("editable", entry.markdown, FOLD_CONTROL_TITLE);
  const { context, page } = await openLayoutPage(browser, WINDOW);
  const record: Record<string, unknown> = {};
  try {
    await visit(page, seeded.path);
    await awaitDrawn(page, "editable", DEADLINES.draw);
    const editor = editorOf(page, "editable");
    expect(shapeDifferences("unfolded", expected, await drawnShape(editor))).toEqual([]);
    const model = await editorTree(editor);
    const stored = await seeded.stored();
    const item = editor.locator("li").nth(31);
    const source = item.locator(":scope > p");
    await expect(source).toHaveText("level 32");
    await source.click();
    await source.hover();
    const id = await settledValue("source block ID", () => item.getAttribute("data-block-id"));
    if (!id) throw new Error("the fold target has no stable block ID");
    const controls = page.locator(".proof-outline-controls:visible");
    await expect(controls).toHaveAttribute("data-outline-block-id", id);
    await controls.getByRole("button", { name: "Fold block", exact: true }).click();
    const folded = item.locator(":scope > ul");
    await expect(folded).toHaveAttribute("hidden", "until-found");
    await expect(folded).toHaveAttribute("data-outline-hidden", "");
    await expect(source).toBeVisible();
    const native = await folded.evaluate((element) => {
      const heading = element.querySelector("h2");
      if (heading === null) throw new Error("the folded list has no required heading");
      const options = { contentVisibilityAuto: false, visibilityProperty: true };
      const visible = heading.checkVisibility(options);
      const range = document.createRange();
      range.selectNodeContents(heading);
      return {
        contentVisibility: getComputedStyle(element).contentVisibility,
        elementRectangles: heading.getClientRects().length,
        hidden: element.getAttribute("hidden"),
        options,
        outlineHidden: element.hasAttribute("data-outline-hidden"),
        textRectangles: range.getClientRects().length,
        visible,
      };
    });
    expect(native).toMatchObject({
      contentVisibility: "hidden",
      hidden: "until-found",
      outlineHidden: true,
      visible: false,
    });
    const drawn = await drawnShape(editor);
    record.folded = { drawn, native };
    await testInfo.attach("the product fold", {
      body: await page.screenshot({ fullPage: true }),
      contentType: "image/png",
    });
    expect(shapeDifferences("folded", expected, drawn)).not.toEqual([]);
    expect(shapeDifferences("structural", expected, await structuralDOMShape(editor))).toEqual([]);
    expect(await editorTree(editor)).toEqual(model);
    expect(await seeded.stored()).toEqual(stored);
    await expect(typeAtDeepestEnd(page, editor, "must not type")).rejects.toThrow();
    expect(await editorTree(editor)).toEqual(model);
    await source.hover();
    await expect(controls).toHaveAttribute("data-outline-block-id", id);
    await controls.getByRole("button", { name: "Unfold block", exact: true }).click();
    await expect(folded).not.toHaveAttribute("hidden");
    await expect
      .poll(async () => shapeDifferences("unfolded", expected, await drawnShape(editor)))
      .toEqual([]);
  } finally {
    await attachRecord(testInfo, FOLD_CONTROL_TITLE, record);
    await context.close();
  }
});

const CARET_CONTROL_TITLE = "step 5 rejects blur, a range and a moved DOM selection";

/** Where the page's selection stands against step 5's target, read without `caretPlace`, so each
 *  of the caret control's injected states is checked before the step judges it. */
interface SelectionState {
  readonly focused: boolean;
  readonly ranges: number;
  readonly collapsed: boolean;
  readonly inTarget: boolean;
  /** The editor's own selection is the page's: ProseMirror has read the injected selection. */
  readonly synced: boolean;
  readonly atTargetEnd: boolean;
  readonly atDocumentStart: boolean;
}

async function selectionState(editor: Locator, start: number): Promise<SelectionState> {
  return editor.evaluate((dom, start) => {
    const view = window.__dispatchEditorHandles?.get(dom)?.view;
    if (view === undefined) throw new Error("the editor has no test handle");
    const selection = window.getSelection();
    const anchor = selection?.anchorNode ?? null;
    const focus = selection?.focusNode ?? null;
    const block = view.nodeDOM(view.state.doc.resolve(start).before());
    const position = (node: Node | null, offset: number): number | null =>
      node !== null && view.dom.contains(node) ? view.posAtDOM(node, offset) : null;
    const model = view.state.selection;
    let first = 0;
    view.state.doc.descendants((node, pos) => {
      if (first === 0 && node.isTextblock) first = pos + 1;
      return first === 0;
    });
    return {
      atDocumentStart: model.empty && model.head === first,
      atTargetEnd: model.empty && model.head === view.state.doc.resolve(start).end(),
      collapsed: selection?.isCollapsed === true,
      focused: view.hasFocus(),
      inTarget:
        block instanceof Element &&
        anchor !== null &&
        focus !== null &&
        block.contains(anchor) &&
        block.contains(focus),
      ranges: selection?.rangeCount ?? 0,
      synced:
        position(anchor, selection?.anchorOffset ?? 0) === model.anchor &&
        position(focus, selection?.focusOffset ?? 0) === model.head,
    };
  }, start);
}

/** Puts the page's selection from `from` to `to` in the text of the `paragraph`th paragraph the
 *  editor draws, `to` counted back from the text's end where negative, through the DOM's own
 *  Selection API, as a pointer or an assistive tool sets it. */
async function selectInParagraph(
  editor: Locator,
  paragraph: number,
  from: number,
  to: number
): Promise<void> {
  await editor.evaluate(
    (dom, { from, paragraph, to }) => {
      const element = dom.querySelectorAll("p").item(paragraph);
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      let text: Text | null = null;
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        text = node as Text;
      }
      if (text === null) throw new Error(`paragraph ${paragraph} holds no text`);
      const end = to < 0 ? text.length + to + 1 : to;
      window.getSelection()?.setBaseAndExtent(text, Math.min(from, text.length), text, end);
    },
    { from, paragraph, to }
  );
}

// SLOW(>=2s): a corpus document drawn in its live editor and typed into through its room.
test(CARET_CONTROL_TITLE, async ({ browser }, testInfo) => {
  test.setTimeout(DEADLINES.draw + DEADLINES.type + 60_000);
  const entry = fixture("blockquote");
  await seedProject();
  const seeded = await seedView("editable", entry.markdown, CARET_CONTROL_TITLE);
  const { context, page } = await openLayoutPage(browser, WINDOW);
  const record: Record<string, unknown> = {};
  try {
    await visit(page, seeded.path);
    await awaitDrawn(page, "editable", DEADLINES.draw);
    const editor = editorOf(page, "editable");
    const before = await typeAtDeepestEnd(page, editor, TYPED);
    const target = { ...before, text: `${before.text}${TYPED}` };
    const typed = typedAtDeepest(shapeOf(entry.pm_json), TYPED);
    await expect
      .poll(async () => shapeDifferences("drawn", typed, await drawnShape(editor)))
      .toEqual([]);
    // The blockquote fixture draws its quote's paragraph, then the two items': the target is the
    // last paragraph, and the first item's paragraph is another block that is not the document's
    // first text position, which ProseMirror would read as the browser's own caret on a focus.
    const TARGET = 2;
    const OTHER = 1;
    const states: Record<string, SelectionState> = {};
    record.states = states;
    const settle = async (name: string, holds: (state: SelectionState) => boolean) => {
      await expect
        .poll(async () => {
          states[name] = await selectionState(editor, target.start);
          return holds(states[name]);
        }, `the selection reaches the ${name} state`)
        .toBe(true);
    };
    const clean = async (name: string) => {
      await selectInParagraph(editor, TARGET, Number.MAX_SAFE_INTEGER, -1);
      await settle(
        name,
        (state) =>
          state.focused &&
          state.ranges === 1 &&
          state.collapsed &&
          state.inTarget &&
          state.synced &&
          state.atTargetEnd
      );
      const reading = await caretPlace(editor, target);
      record[name] = reading;
      expect(reading.problems, `step 5 accepts the ${name} caret`).toEqual([]);
      expect(reading.inside, `the ${name} caret is in the visible column`).toBe(true);
    };

    await clean("clean");

    await editor.evaluate((dom) => window.__dispatchEditorHandles?.get(dom)?.view.dom.blur());
    await settle("blurred", (state) => !state.focused && state.atTargetEnd);
    const blurred = await caretPlace(editor, target);
    record.blurred = blurred;
    expect(blurred.problems, "step 5 rejects the blurred editor").not.toEqual([]);
    await editor.evaluate((dom) => window.__dispatchEditorHandles?.get(dom)?.view.focus());
    await clean("clean after blur");

    await selectInParagraph(editor, TARGET, 1, -1);
    await settle(
      "range",
      (state) =>
        state.focused && state.ranges === 1 && !state.collapsed && state.inTarget && state.synced
    );
    const range = await caretPlace(editor, target);
    record.range = range;
    expect(range.problems, "step 5 rejects a selection that is not collapsed").not.toEqual([]);
    await clean("clean after the range");

    await selectInParagraph(editor, OTHER, 2, 2);
    await settle(
      "moved",
      (state) =>
        state.focused &&
        state.ranges === 1 &&
        state.collapsed &&
        !state.inTarget &&
        state.synced &&
        !state.atDocumentStart
    );
    const moved = await caretPlace(editor, target);
    record.moved = moved;
    expect(moved.problems, "step 5 rejects a caret in another block").not.toEqual([]);
    await clean("clean after the moved caret");

    for (const [name, selector, css] of [
      ["undrawn", "blockquote li:last-child > p", "display: none"],
      ["invisible", "blockquote li:last-child > p", "visibility: hidden"],
      ["contents skipped", "blockquote li:last-child > p", "content-visibility: hidden"],
      ["ancestor skipped", "blockquote li:last-child", "content-visibility: hidden"],
    ] as const) {
      await underStyle(page, `.milkdown .editor ${selector} { ${css} !important; }`, async () => {
        await settle(
          name,
          (state) =>
            state.focused &&
            state.ranges === 1 &&
            state.collapsed &&
            state.inTarget &&
            state.synced &&
            state.atTargetEnd
        );
        const geometry = await editor.evaluate((dom, selector) => {
          const selection = window.getSelection();
          if (selection?.rangeCount !== 1) throw new Error("there is no selection range");
          const range = selection.getRangeAt(0);
          const element = range.startContainer.parentElement;
          if (element === null) throw new Error("the selection has no parent element");
          const hidden = dom.querySelector(selector);
          if (hidden === null) throw new Error("the hiding control has no target");
          const options = { contentVisibilityAuto: false, visibilityProperty: true };
          return {
            contentVisibility: getComputedStyle(hidden).contentVisibility,
            native: element.checkVisibility(options),
            options,
            rectangles: range.getClientRects().length,
            visibility: getComputedStyle(element).visibility,
          };
        }, selector);
        if (name === "undrawn") expect(geometry.rectangles).toBe(0);
        else if (name === "invisible") {
          expect(geometry.rectangles).toBeGreaterThan(0);
          expect(geometry.visibility).toBe("hidden");
        }
        if (name.endsWith("skipped")) expect(geometry.contentVisibility).toBe("hidden");
        const reading = await caretPlace(editor, target);
        record[name] = { geometry, reading };
        expect(reading.problems.length, `step 5 rejects the ${name} caret`).toBeGreaterThan(0);
        expect(reading.caret, "no visible caret rectangle is fabricated").toBeNull();
        expect(reading.inside).toBe(false);
        await expect(typeAtDeepestEnd(page, editor, "must not type")).rejects.toThrow();
        expect(
          shapeDifferences("unchanged target", typed, shapeOf(await editorTree(editor)))
        ).toEqual([]);
      });
      await clean(`clean after the ${name} caret`);
    }

    await editor.evaluate(() => window.getSelection()?.removeAllRanges());
    await settle("no range", (state) => state.ranges === 0);
    const missing = await caretPlace(editor, target);
    record.missing = missing;
    expect(missing.problems.length, "step 5 rejects a missing DOM range").toBeGreaterThan(0);
    expect(missing.caret).toBeNull();
    expect(missing.inside).toBe(false);
    await clean("clean after the missing range");
  } finally {
    await attachRecord(testInfo, CARET_CONTROL_TITLE, record);
    await context.close();
  }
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

/** How far two readings of one box may part and still be the same box. */
const SAME_PX = 1;

/** A corpus ask stored as a version. `room` says whether the box that holds the ask's frame has
 *  room for the frame's borders, its padding and twenty characters (`wide`) or not (`narrow`). */
interface AskDocument {
  readonly fixture: string;
  readonly name: string;
  readonly questionLevel: number;
  readonly room: "narrow" | "wide";
}

const ASK_ROWS: readonly { readonly asks: readonly AskDocument[]; readonly title: string }[] = [
  {
    asks: [
      {
        fixture: "ask",
        name: "an open ask at the top level",
        questionLevel: 1,
        room: "wide",
      },
      {
        fixture: "ask-in-list-nested-8-deep",
        name: "an open ask in an 8-deep list",
        questionLevel: 9,
        room: "wide",
      },
      {
        fixture: "ask-in-list-nested-33-deep",
        name: "an open ask in a 33-deep list",
        questionLevel: 34,
        room: "narrow",
      },
    ],
    title: "an open ask in a 33-deep list keeps twenty characters of room",
  },
  {
    asks: [
      {
        fixture: "ask-in-quotes-nested-60-deep",
        name: "an open ask in 60 nested quotes",
        questionLevel: 61,
        room: "narrow",
      },
    ],
    title: "an open ask in 60 nested quotes keeps twenty characters of room",
  },
];

/** A gate for the ask's frame that steps it back over its 4 px left border and 1 rem left padding
 *  alone, where the box that holds it leaves less than those and the room of its text, and keeps
 *  its 1 rem right padding and 1 px right border: its question then has 37 px less than the
 *  holder where the gate stays open, and 17 px less where it steps back. It reads the room the
 *  page's own gate reads, so it parts from that gate only at the frame's right side. */
const LEFT_ONLY_ASK_GATE =
  ".dispatch-doc .milkdown .editor .proof-typed-block-ask:not(:where(.not-prose, .not-prose *)) {" +
  " margin-left: clamp(calc(-4px - 1rem)," +
  " calc((100% - 4px - 1rem - var(--proof-nesting-room, 20ch)) * 1000), 0px)" +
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

/** Draws `ask` on `page` and reads it as this file's head comment says of the ask rows, each step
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
      documentDifferences(page, ask.seeded, ask.expected, "structural")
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
      () => page.evaluate(measureLayout, { column: false })
    );
    const step1: { base?: string[]; head?: string[] } = {};
    record.readings.step1 = step1;
    if (layout.ok) {
      step1.head = breachLines(layout.value);
      fail("step 1", step1.head);
    } else {
      fail("step 1", [layout.error]);
    }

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
      () => readBase(browser, base, page, ask.seeded, ask.expected, "structural")
    );
    if (baseReading.ok) {
      const { geometry, layout: baseLayout, problems } = baseReading.value;
      const baseAsk = readingOf(geometry);
      record.readings.base = baseAsk;
      // The base's breaches are evidence of what the head repairs, and excuse none of the head's.
      step1.base = breachLines(baseLayout);
      fail("the base", problems);
      if (ask.room === "wide") {
        fail(
          "the frame's geometry",
          head === undefined ? ["no reading of the head's ask"] : frameChanges(head, baseAsk)
        );
      }
    } else {
      fail("the base", [baseReading.error]);
    }

    if (ask.questionLevel === 34) {
      const ungated = await deadlineStep(
        record.steps,
        "step 1 with nesting gates removed",
        DEADLINES.layout,
        () =>
          readBase(browser, { kind: "gates-removed" }, page, ask.seeded, ask.expected, "structural")
      );
      if (ungated.ok) {
        fail("the removed nesting gates", ungated.value.problems);
        record.readings.withoutNestingGates = breachLines(ungated.value.layout);
        if (
          !ungated.value.layout.breaches.some(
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

    if (ask.room === "narrow") {
      const control = await deadlineStep(
        record.steps,
        "the left-only gate",
        DEADLINES.levels,
        async () => {
          // Leave the innermost list holder 12 px beyond twenty zeros: the real frame
          // fits, but keeping its 17 px right frame cannot. The earlier reads keep
          // the original holder width.
          const holder =
            ask.questionLevel === 34
              ? await page.addStyleTag({
                  content:
                    ".dispatch-doc .editor li:has(.proof-typed-block-ask)" +
                    ":not(:has(li .proof-typed-block-ask)) { max-inline-size: calc(20ch + 0.75rem); }",
                })
              : undefined;
          try {
            return {
              gated: await readWithLeftOnlyGate(page, editor),
              restored: await readLevels(editor),
            };
          } finally {
            await holder?.evaluate((node) => {
              node.parentNode?.removeChild(node);
            });
          }
        }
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

for (const { asks, title } of ASK_ROWS) {
  // SLOW(>=2s): corpus documents stored through the API, each drawn at the head and the base,
  // with narrow asks read again under a gate the row puts on the page.
  test(title, async ({ browser }, testInfo) => {
    // Each step ends at its own deadline; this budget includes their sum for each document and
    // the extra gates-removed reading, with room for the seeds and the page.
    const reads = DEADLINES.layout + 2 * DEADLINES.levels;
    test.setTimeout(
      asks.length * (DEADLINES.draw + reads + DEADLINES.base) + DEADLINES.layout + 60_000
    );
    const [corpusQuestion] = shapeOf(fixture("ask").pm_json).blocks;
    const base = baseSource();
    await seedProject();
    const { context, page } = await openLayoutPage(browser, WINDOW);
    const records: AskRecord[] = [];
    try {
      for (const ask of asks) {
        const entry = fixture(ask.fixture);
        const expected = shapeOf(entry.pm_json);
        const question = expected.blocks.find(({ level }) => level === ask.questionLevel);
        const found = { kinds: question?.path.split(">").slice(-2), text: question?.text };
        expect(found, `${ask.name}: the first text block at level ${ask.questionLevel}`).toEqual({
          kinds: ["ask", "paragraph"],
          text: corpusQuestion?.text,
        });
        const seeded = await seedView("version", entry.markdown, ask.name);
        const seededAsk = { ...ask, expected, question: question?.text ?? "", seeded };
        records.push(await checkAsk(browser, base, page, testInfo, seededAsk));
      }
    } finally {
      await attachRecord(testInfo, title, { base: baseName(base), records });
      await context.close();
    }
    const failures = records.flatMap((record) => record.failures);
    expect(failures, `the asks against ${baseName(base)}`).toEqual([]);
  });
}
