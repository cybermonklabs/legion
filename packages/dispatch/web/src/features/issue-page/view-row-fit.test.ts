import { expect, test } from "bun:test";

import { nextGiven, type PartWidths, type Yielding } from "./IssuePresets";

/**
 * The view row's fit (design part 5, root R2 and R18): where its controls do not fit its one
 * line, the Filter control takes its icon form first, then the Outline control's word, one at a
 * time, and each comes back wherever it fits again, read from the row's own width (`nextGiven`,
 * which the row runs each time it reads its laid-out widths). A view control is its name and its
 * count and nothing more (root R2, version 194), so it gives way to nothing: it is a width the
 * row has to hold. Each case settles a row of measured widths as the row does, and reads which
 * parts gave way. The widths are about the design's, by touch, where a control in its icon form
 * is a 36 px box: the Outline control 96 px with its word, a view control 24 px of padding, its
 * name, 6 px, a two-digit count of 15 px and the mark after 8 px (Spec 101 px, Decisions 131,
 * Verification 143), "Filter" 86 px and "Filter · Could not read" 192 px, 8 px between two
 * controls; the row is the window less the page's 14 px insets below 768 px.
 */

/** One control of the row: its width drawn whole and, for a part that gives way, drawn small,
 *  with the part it is (`YIELDING`'s, in the order the parts give way: Filter, Outline). */
interface Control {
  readonly part?: Yielding;
  readonly small?: number;
  readonly whole: number;
}

/** A row as the page measured it: which parts gave way, and each part's widths it knows. */
interface Settled {
  readonly given: readonly Yielding[];
  readonly known: Readonly<Partial<Record<Yielding, PartWidths>>>;
}

/** Settles `controls` in a row `room` px wide, from `from`: measures the row as drawn, asks
 *  `nextGiven`, and draws it again until the answer stays. */
function settle(
  room: number,
  controls: readonly Control[],
  from: Settled = { given: [], known: {} }
): Settled {
  let { given } = from;
  const known: Partial<Record<Yielding, PartWidths>> = { ...from.known };
  for (let pass = 0; pass < 8; pass += 1) {
    const drawnWidth = (control: Control) =>
      control.part !== undefined && given.includes(control.part)
        ? (control.small ?? control.whole)
        : control.whole;
    const needed =
      controls.reduce((sum, control) => sum + drawnWidth(control), 0) + 8 * (controls.length - 1);
    const parts: Partial<Record<Yielding, PartWidths>> = {};
    for (const { part, small, whole } of controls) {
      if (part === undefined) continue;
      known[part] = given.includes(part) ? { ...known[part], small } : { ...known[part], whole };
      parts[part] = known[part];
    }
    const next = nextGiven({ given, needed, parts, room });
    if (next === given) return { given, known };
    given = next;
  }
  throw new Error("the row did not settle");
}

const FILTER: Control = { part: "filter", small: 36, whole: 86 };
const COULD_NOT_READ: Control = { part: "filter", small: 36, whole: 192 };
const OUTLINE: Control = { part: "outline", small: 36, whole: 96 };
const SPEC: Control = { whole: 101 };
const DECISIONS: Control = { whole: 131 };
const VERIFICATION: Control = { whole: 143 };

// The preview at 76aa3845: Spec at 390 px with a state on dropped its count and kept Filter's
// words, where part 5 has Filter take its icon form first.
test("at 390 px with a state on Filter takes its icon form first, and the view control keeps its count", () => {
  // 96 + 143 + 36 and two gaps: 291 of the row's 362 px.
  expect(settle(362, [OUTLINE, VERIFICATION, COULD_NOT_READ]).given).toEqual(["filter"]);
  expect(settle(362, [OUTLINE, VERIFICATION, FILTER]).given).toEqual([]);
});

// The preview's third use at dae86557: at 390 px with no state on, Verification and Decisions
// drew Filter as its icon beside a one control whose signal had given way, with 46 px of the row
// empty. With no signal to give way every view control fits beside Filter's words: Verification,
// the widest after Conversation, makes 96 + 143 + 86 and two gaps, 341 of the row's 362 px.
test("at 390 px with no state on Filter keeps its words beside each view control", () => {
  for (const view of [SPEC, DECISIONS, VERIFICATION]) {
    expect(settle(362, [OUTLINE, view, FILTER]).given).toEqual([]);
  }
  // A state's words that do not fit beside the control stay in the icon form: 96 + 143 + 192.
  expect(settle(362, [OUTLINE, VERIFICATION, COULD_NOT_READ]).given).toEqual(["filter"]);
});

// The preview's third use at dae86557: Spec at 390 px kept Filter's icon form once its state went
// off and "All" was chosen, where "Filter" fits, until a reload. A part that changes what it holds
// is measured again (`useGivingWay`'s keys), so its words' width is not known until it is drawn
// whole for them.
test("at 390 px Filter takes its words back once its state goes off", () => {
  const on = settle(362, [OUTLINE, SPEC, COULD_NOT_READ]);
  expect(on.given).toEqual(["filter"]);
  const off = { given: on.given, known: { ...on.known, filter: undefined } };
  expect(settle(362, [OUTLINE, SPEC, FILTER], off).given).toEqual([]);
});

test("at 320 px Filter takes its icon form, and the Outline control keeps its word", () => {
  // Filter's words do not fit beside the control: 341 px of 292.
  expect(settle(292, [OUTLINE, VERIFICATION, FILTER]).given).toEqual(["filter"]);
  expect(settle(292, [OUTLINE, VERIFICATION, COULD_NOT_READ]).given).toEqual(["filter"]);
});

test("only where Filter's icon beside the Outline control's word leaves no room does the Outline control take its icon form", () => {
  // 291 px holds Outline 96, the control 143 and the icon 36 with their gaps exactly.
  expect(settle(291, [OUTLINE, VERIFICATION, FILTER]).given).toEqual(["filter"]);
  // One px less, and the Outline control's icon makes room for Filter's words again: 36 + 143 +
  // 86 and two gaps are 281 px.
  expect(settle(290, [OUTLINE, VERIFICATION, FILTER]).given).toEqual(["outline"]);
  expect(settle(252, [OUTLINE, VERIFICATION, FILTER]).given).toEqual(["filter", "outline"]);
});

test("a wide row gives nothing way, and a row that grows takes each part back whole", () => {
  const keys: Control = { whole: 50 };
  expect(settle(733, [OUTLINE, VERIFICATION, COULD_NOT_READ, keys]).given).toEqual([]);
  const narrow = settle(252, [OUTLINE, VERIFICATION, FILTER]);
  expect(narrow.given).toEqual(["filter", "outline"]);
  expect(settle(1000, [OUTLINE, VERIFICATION, FILTER], narrow).given).toEqual([]);
  // At 362 px the Outline control's word comes back, then Filter's words: both fit beside the
  // control.
  expect(settle(362, [OUTLINE, VERIFICATION, FILTER], narrow).given).toEqual([]);
  // At 300 px the Outline control's word comes back and Filter's words do not.
  expect(settle(300, [OUTLINE, VERIFICATION, FILTER], narrow).given).toEqual(["filter"]);
});

test("a row with no Outline control gives Filter's words way alone", () => {
  expect(settle(150, [{ whole: 100 }, FILTER]).given).toEqual(["filter"]);
  expect(settle(200, [{ whole: 100 }, FILTER]).given).toEqual([]);
});

test("a part the row no longer draws gives no way", () => {
  // The Outline control goes where the Contents pane stands, and comes back drawn whole.
  const narrow = settle(252, [OUTLINE, VERIFICATION, FILTER]);
  expect(settle(1000, [VERIFICATION, FILTER], narrow).given).toEqual([]);
});
