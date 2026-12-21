import { expect, test } from "bun:test";

import {
  aimedMark,
  type Checkpoint,
  checkpointDifferences,
  endOf,
  expectElementEnd,
  judge,
  type OpenEvidence,
} from "../inbox-open-completion-page";

const PREFIX = "inbox-open:2:thread-1:";

/** An entry of the open's own element `element`, presented at `renderTime` and received at
 *  `arrival`, painted in view. */
function entry(element: number, renderTime: number, arrival: number) {
  return {
    arrival,
    element,
    identifier: `${PREFIX}${element}`,
    paintTime: renderTime - 4,
    rect: { height: 16, width: 200, x: 744, y: 250 + element * 10 },
    renderTime,
    tag: "p",
  };
}

/** The numbers of an open whose page read its clock for `press_to_mark_ms` at 1825, and whose
 *  record stamped the mark 2.3 ms later, at 1827.3: the press is the click at 1446, the
 *  pointerdown and mousedown before it, and its result ended on the paint at 1812, of element 10,
 *  whose holder kind is `holder`. The page's mark gives `duration_ms` as `durationMs`. */
function openOf(durationMs: number, holder: string | null = "markdown"): OpenEvidence {
  const shown = (element: number) => ({
    element,
    holder: element === 10 ? holder : "markdown",
    identifier: `${PREFIX}${element}`,
    inserted: 1518.9,
    kinds: [],
    tag: "p",
    textBox: false,
    whole: true,
    words: `Words of element ${element}`,
  });
  return {
    entries: [entry(7, 1536, 1537.9), entry(10, 1812, 1823.3)],
    inputs: [
      { at: 1445.9, type: "pointerdown" },
      { at: 1445.9, type: "mousedown" },
      { at: 1446, type: "click" },
    ],
    insertedAfterMark: 0,
    insertionMoments: 1,
    mark: {
      at: 1827.3,
      context: {
        duration_ms: durationMs,
        element_timing: "supported",
        press_to_mark_ms: 379,
        render_source: "element",
      },
      decision: {
        active: null,
        moment: 1827.6,
        naming: false,
        pending: false,
        prefix: PREFIX,
        scrollTop: 0,
        shown: [shown(7), shown(10)],
        sidewaysOut: [],
      },
      item: "reply:thread-1",
    },
    scrolls: [],
    tagWrites: [],
    target: {
      row: "reply:thread-1",
      scope: '[data-inbox-thread="thread-1"]',
      threadId: "thread-1",
    },
    words: [],
  };
}

// The page reads its clock for `press_to_mark_ms` before it calls the SDK whose `addAction` the
// record stamps, so `mark.at - press_to_mark_ms` can stand after the press by however long ran
// between the two reads.
test("the judge takes the press from the click before the mark's clock read, however long after it the record stamped the mark", () => {
  const judged = judge(openOf(366));
  expect(judged.press).toBe(1446);
  expect(endOf(judged.rule)).toBe(1812);
  expect(Math.abs((judged.markEnd ?? Number.NaN) - endOf(judged.rule))).toBe(0);
});

test("a mark whose duration_ms is 3 ms over the end rule's still differs from it by 3 ms", () => {
  const judged = judge(openOf(369));
  expect(judged.press).toBe(1446);
  expect(Math.abs((judged.markEnd ?? Number.NaN) - endOf(judged.rule))).toBe(3);
});

test("a mark whose end and press agree with the end rule passes the end check", () => {
  expect(() => expectElementEnd(openOf(366), "the open")).not.toThrow();
});

// The open before, left after its frame estimate, ends there when the press stops its watch: its
// mark comes after the press, under the pressed row, with its own press before the aim.
test("the aimed open's mark is its own, never the mark of the open before that lands after the press under the pressed row", () => {
  const row = "reply:thread-1";
  const from = { at: 588.5, inputs: 0, marks: 1, tagWrites: 0 };
  const mark = (at: number, pressToMark: number, item = row) => ({
    at,
    context: { press_to_mark_ms: pressToMark },
    decision: null,
    item,
  });
  const before = mark(602.6, 97);
  const other = mark(640, 51.1, "reply:thread-2");
  const own = mark(655, 66.1);
  expect(aimedMark([mark(500, 20), before, other, own], from, row)).toBe(own);
  expect(aimedMark([mark(500, 20), before, other], from, row)).toBeUndefined();
});

// A header is in no holder kind of the application, so an element counted at the mark that no
// kind names fails the end check, though the mark ended on its paint as the end rule reads it.
test("a mark that counts an element no holder kind names, as a header is, fails the end check", () => {
  expect(() => expectElementEnd(openOf(366, null), "the open")).toThrow(
    /elements counted at the mark that no holder kind of the application names/
  );
});

/** What the mark of `movedOpen` names of its credit: element 10, which entered view 364 ms after
 *  the press, in the frame of element 11's paint presented 366 ms after it. */
const CREDIT = { entered_ms: 364, id: "10", paint_id: "11", render_ms: 366 };

/** The open of `openOf(366)` whose element 10, put into the page at `inserted`, Chromium painted
 *  out of view at 1700 and the page's layout then moved into view: the record's watch saw it enter
 *  at 1810 in the frame sampled at 1805, in which element 11, outside the view, painted at
 *  `paintedAt` and was presented at 1812; where `moves` is false the record kept no watch.
 *  `inputs` adds the reader's acts, and the mark names `credit` in `moved_into_view`, or nothing
 *  where it is null. */
function movedOpen(
  moves: boolean,
  inputs: OpenEvidence["inputs"] = [],
  {
    credit = CREDIT,
    inserted = 1518.9,
    paintedAt = 1808,
  }: { credit?: typeof CREDIT | null; inserted?: number; paintedAt?: number } = {}
): OpenEvidence {
  const open = openOf(366);
  const mark = open.mark;
  if (mark?.decision == null) throw new Error("the open has no mark");
  return {
    ...open,
    entries: [
      entry(7, 1536, 1537.9),
      { ...entry(10, 1704, 1710), paintTime: 1700, rect: { height: 0, width: 0, x: 744, y: 950 } },
      { ...entry(11, 1812, 1823.3), paintTime: paintedAt },
    ],
    inputs: [...open.inputs, ...inputs],
    mark: {
      ...mark,
      context: { ...mark.context, ...(credit === null ? {} : { moved_into_view: [credit] }) },
      decision: {
        ...mark.decision,
        shown: mark.decision.shown.map((element) =>
          element.element === 10 ? { ...element, inserted } : element
        ),
      },
    },
    ...(moves
      ? { moves: { entered: [{ at: 1810, element: 10 }], frameSamples: [1790, 1805] } }
      : {}),
  };
}

test("the judge credits an element the page's layout moved into view only from the record's own watch, and never past a reader's act", () => {
  const credited = judge(movedOpen(true));
  expect(endOf(credited.rule)).toBe(1812);
  expect(credited.creditProblems).toEqual([]);
  expect(() => expectElementEnd(movedOpen(true), "the open")).not.toThrow();
  for (const open of [movedOpen(false), movedOpen(true, [{ at: 1807, type: "wheel" }])]) {
    expect(judge(open).rule).toEqual({
      missing: [{ element: 10, reason: "painted_out_of_view" }],
    });
  }
});

const OUT_OF_VIEW_AFTER_INSERTION =
  "10: the record holds no paint of it out of view after its latest insertion and before it entered view";
const NOT_IN_FRAME = "10: no entry of 11 was painted in the frame that moved it";

// Each credit the mark names is read from the record without the end rule, so a fault of the
// rule's own that both the mark and the judge's reading share is still caught.
test.each([
  {
    open: movedOpen(true, [], { inserted: 1702 }),
    problem: OUT_OF_VIEW_AFTER_INSERTION,
    record: "put into the page again after its paint out of view",
  },
  {
    open: movedOpen(true, [], { inserted: 1811 }),
    problem: OUT_OF_VIEW_AFTER_INSERTION,
    record: "put into the page again after it entered view",
  },
  {
    open: movedOpen(true, [], { credit: { ...CREDIT, entered_ms: 360 } }),
    problem:
      "10: its entering record or 11's paint stands elsewhere than its 360 ms and 366 ms put them",
    record: "entering view 4 ms after where the mark puts it",
  },
  {
    open: movedOpen(true, [], { paintedAt: 1804 }),
    problem: NOT_IN_FRAME,
    record: "whose credited paint came before the frame's sample",
  },
  {
    open: movedOpen(true, [], { paintedAt: 1811 }),
    problem: NOT_IN_FRAME,
    record: "whose credited paint came after its entering record",
  },
  {
    open: movedOpen(true, [{ at: 1807, type: "wheel" }]),
    problem: "10: a reader's act came between its paint out of view and its entering record",
    record: "moved in by a reader's wheel",
  },
  {
    open: movedOpen(false),
    problem: "10: the record kept no watch of moves into view",
    record: "whose page kept no watch",
  },
  {
    open: movedOpen(true, [], { credit: null }),
    problem: "10: the end rule credits it and the mark does not name it",
    record: "that the mark does not name",
  },
])(
  "a credit of an element $record is refuted by the record, and fails the end check",
  ({ open, problem }) => {
    expect(judge(open).creditProblems).toEqual([problem]);
    expect(() => expectElementEnd(open, "the open")).toThrow();
  }
);

/** Guard (c)'s checkpoint at the reselection holding `records`, `recordDraws`' form, and nothing
 *  else that differs. */
function reselection(records: readonly string[]): Checkpoint[] {
  return [
    {
      dom: "",
      focus: "none",
      holders: [],
      name: "the reselection",
      records,
      scroll: [],
      selection: "none",
    },
  ];
}

const write = (attribute: string) =>
  JSON.stringify({
    added: [],
    attribute,
    removed: [],
    target: "div class=dispatch-mermaid-preview in=reply-1",
    type: "attributes",
  });

test("guard (c) counts equal style writes on one element once, since how many a swap makes follows its frames", () => {
  const style = write("style");
  expect(checkpointDifferences(reselection([style, style]), reselection([style]))).toEqual([]);
  expect(checkpointDifferences(reselection([style]), reselection([]))).toHaveLength(1);
});

test("guard (c) counts every equal write of another attribute, so an armed run's second tag differs", () => {
  const tag = write("elementtiming");
  expect(checkpointDifferences(reselection([tag, tag]), reselection([tag]))).toHaveLength(1);
});
