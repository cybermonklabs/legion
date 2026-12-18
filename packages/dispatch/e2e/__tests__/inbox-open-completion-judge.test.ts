import { expect, test } from "bun:test";

import { endOf, expectElementEnd, judge, type OpenEvidence } from "../inbox-open-completion-page";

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
        held: [],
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

// A header is in no holder kind of the application, so an element counted at the mark that no
// kind names fails the end check, though the mark ended on its paint as the end rule reads it.
test("a mark that counts an element no holder kind names, as a header is, fails the end check", () => {
  expect(() => expectElementEnd(openOf(366, null), "the open")).toThrow(
    /elements counted at the mark that no holder kind of the application names/
  );
});
