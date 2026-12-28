/** @stack real each row stores its documents through the server's API and its page fetches the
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
import { type Browser, expect, type Locator, type Page, type TestInfo, test } from "./test";

const TYPED = "zz";

const REFERENCE_STEP = "the one-paragraph page's chrome";
const STEP_0 = "step 0: the page draws the stored document";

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

const ENGINE_MS = 30_000;

const ROW_BUDGET_MS = 12 * 60_000;

const BASE_FAILS: ReadonlySet<string> = new Set<(typeof DEEP_DOCUMENTS)[number]["name"]>([
  "list-nested-33-deep",
  "quotes-nested-100-deep",
]);

interface DeepView {
  readonly deepest: number;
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
    const layout = await page.page.evaluate(measureLayout, { column: false });
    const problems = [...drawn, ...gateProblems("the base's page", gates, 0)];
    return { gates, geometry, layout, narrow: narrowTexts(geometry), problems };
  } finally {
    await page.context.close();
  }
}

async function documentDifferences(
  page: Page,
  seeded: SeededView,
  expected: DocumentShape,
  source: "drawn" | "structural"
): Promise<string[]> {
  await visit(page, seeded.path);
  await awaitDrawn(page, seeded.view, 0);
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

async function checkDeepView(
  browser: Browser,
  testInfo: TestInfo,
  { deepest, name, view }: DeepView
): Promise<DeepViewRecord> {
  const { markdown, pm_json } = fixture(name);
  const expected = shapeOf(pm_json);
  expect(expected.deepest, `${name}'s deepest level`).toBe(deepest);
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
    test(title, async ({ browser }, testInfo) => {
      test.setTimeout(ROW_BUDGET_MS);
      const record = await checkDeepView(browser, testInfo, { deepest, name, view });
      expect(record.failures, `${name} on the ${view} page against ${record.base}`).toEqual([]);
    });
  }
}

const EMPTY_ITEMS_TITLE = "every empty item of nested-empty-items is drawn";

// SLOW(>=2s): a corpus document stored through the API and drawn on a page
test(EMPTY_ITEMS_TITLE, async ({ browser }) => {
  test.setTimeout(DEADLINES.draw + 60_000);
  await seedProject();
  const { context, page } = await openLayoutPage(browser, WINDOW);
  try {
    const { markdown, pm_json } = fixture("nested-empty-items");
    const version = await seedView("version", markdown, EMPTY_ITEMS_TITLE);
    expect(await documentDifferences(page, version, shapeOf(pm_json), "drawn")).toEqual([]);
  } finally {
    await context.close();
  }
});

const SAME_PX = 1;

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

const LEFT_ONLY_ASK_GATE =
  ".dispatch-doc .milkdown .editor .proof-typed-block-ask:not(:where(.not-prose, .not-prose *)) {" +
  " margin-left: clamp(calc(-4px - 1rem)," +
  " calc((100% - 4px - 1rem - var(--proof-nesting-room, 20ch)) * 1000), 0px)" +
  " !important; margin-right: 0px !important; padding-right: 1rem !important; }";

const LEFT_ONLY_ASK_GATE_ID = "deep-layout-left-only-ask-gate";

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
  test(title, async ({ browser }, testInfo) => {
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
