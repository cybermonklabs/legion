import { expect, test } from "bun:test";

import { nextGiven, type PartWidths } from "./IssuePresets";

/**
 * The view row's fit (design part 5, root R2 and R18): where its controls do not fit its one
 * line, the Filter control takes its icon form first, then the one control's signal gives way,
 * then the Outline control's word, one at a time, read from the row's own width (`nextGiven`,
 * which the row runs each time it reads its laid-out widths). Each case settles a row of measured
 * widths as the row does, and reads how many parts gave way. The widths are the design's, by
 * touch, where a control in its icon form is a 36 px box: the Outline control 96 px with its word,
 * Spec's one control 146 px with its count, Verification's 221 px with its signal and 124 px
 * without, "Filter" 86 px and "Filter · Could not read" 192 px, 8 px between two controls; the
 * row is the window less the page's 14 px insets below 768 px. Spec's control without its count
 * is about 100 px, its word and its mark.
 */

/** One control of the row: its width drawn whole and, for a part that gives way, drawn small,
 *  with its place in the order the parts give way in (0 Filter, 1 the signal, 2 Outline). */
interface Control {
  readonly part?: number;
  readonly small?: number;
  readonly whole: number;
}

/** A row as the page measured it: how many parts gave way, and each part's widths it knows. */
interface Settled {
  readonly given: number;
  readonly known: readonly (PartWidths | undefined)[];
}

/** Settles `controls` in a row `room` px wide, from `from`: measures the row as drawn, asks
 *  `nextGiven`, and draws it again until the answer stays. */
function settle(
  room: number,
  controls: readonly Control[],
  from: Settled = { given: 0, known: [] }
): Settled {
  let { given } = from;
  const known = [...from.known];
  for (let pass = 0; pass < 8; pass += 1) {
    const drawnWidth = (control: Control) =>
      control.part !== undefined && control.part < given
        ? (control.small ?? control.whole)
        : control.whole;
    const needed =
      controls.reduce((sum, control) => sum + drawnWidth(control), 0) + 8 * (controls.length - 1);
    const parts = [0, 1, 2].map((at) => {
      const control = controls.find((one) => one.part === at);
      if (control === undefined) return undefined;
      known[at] =
        at < given
          ? { ...known[at], small: control.small }
          : { ...known[at], whole: control.whole };
      return known[at];
    });
    const next = nextGiven({ given, needed, parts, room });
    if (next === given) return { given, known };
    given = next;
  }
  throw new Error("the row did not settle");
}

const FILTER: Control = { part: 0, small: 36, whole: 86 };
const COULD_NOT_READ: Control = { part: 0, small: 36, whole: 192 };
const SPEC: Control = { part: 1, small: 100, whole: 146 };
const VIEW: Control = { part: 1, small: 124, whole: 221 };
const OUTLINE: Control = { part: 2, small: 36, whole: 96 };

// The preview at 76aa3845: Spec at 390 px with a state on dropped its count and kept Filter's
// words, where part 5 has Filter take its icon form first.
test("at 390 px with a state on Filter takes its icon form first, and Spec keeps its count", () => {
  // 96 + 146 + 36 and two gaps: 294 of the row's 362 px.
  expect(settle(362, [OUTLINE, SPEC, COULD_NOT_READ]).given).toBe(1);
  expect(settle(362, [OUTLINE, SPEC, FILTER]).given).toBe(0);
});

test("a signal gives way only where the row runs past beside Filter's icon", () => {
  // Verification's signal beside the icon is 369 px: it gives way too, to 272.
  expect(settle(362, [OUTLINE, VIEW, FILTER]).given).toBe(2);
  expect(settle(362, [OUTLINE, VIEW, COULD_NOT_READ]).given).toBe(2);
});

test("at 320 px Filter takes its icon form, and the Outline control keeps its word", () => {
  expect(settle(292, [OUTLINE, VIEW, FILTER]).given).toBe(2);
  expect(settle(292, [OUTLINE, VIEW, COULD_NOT_READ]).given).toBe(2);
});

test("only where even the icons leave it no room does the Outline control take its icon form", () => {
  // 272 px holds Outline 96, the bare control 124 and the icon 36 with their gaps exactly.
  expect(settle(272, [OUTLINE, VIEW, FILTER]).given).toBe(2);
  expect(settle(252, [OUTLINE, VIEW, FILTER]).given).toBe(3);
});

test("the design's own row, a view control of 146 px with no signal to give, takes Filter's icon at 390 px with a state on", () => {
  const view: Control = { whole: 146 };
  expect(settle(362, [OUTLINE, view, FILTER]).given).toBe(0);
  // Filter's words go first: 96 + 146 + 36 and two gaps, 294 px.
  expect(settle(362, [OUTLINE, view, COULD_NOT_READ]).given).toBe(1);
});

test("a wide row gives nothing way, and a row that grows takes each part back whole", () => {
  const keys: Control = { whole: 50 };
  expect(settle(733, [OUTLINE, VIEW, COULD_NOT_READ, keys]).given).toBe(0);
  const narrow = settle(252, [OUTLINE, VIEW, FILTER]);
  expect(narrow.given).toBe(3);
  expect(settle(1000, [OUTLINE, VIEW, FILTER], narrow).given).toBe(0);
  // At 362 px the Outline control's word comes back, and the signal does not fit beside it.
  expect(settle(362, [OUTLINE, VIEW, FILTER], narrow).given).toBe(2);
});

test("a row with no Outline control and no signal gives Filter's words way alone", () => {
  expect(settle(150, [{ whole: 100 }, FILTER]).given).toBe(1);
  expect(settle(200, [{ whole: 100 }, FILTER]).given).toBe(0);
});
