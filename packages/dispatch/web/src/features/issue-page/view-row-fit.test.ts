import { expect, test } from "bun:test";

import { nextGiven, type PartWidths, type Yielding } from "./IssuePresets";

/**
 * The view row's fit (design part 5, root R2 and R18): where its controls do not fit its one
 * line, the Filter control takes its icon form first, then the one control's signal gives way,
 * then the Outline control's word, one at a time, and each comes back wherever it fits again,
 * read from the row's own width (`nextGiven`, which the row runs each time it reads its laid-out
 * widths). Each case settles a row of measured widths as the row does, and reads which parts gave
 * way. The widths are the design's, by touch, where a control in its icon form is a 36 px box:
 * the Outline control 96 px with its word, Spec's one control 146 px with its count,
 * Verification's 221 px with its signal and 124 px without, Decisions' 230 px with its signal's
 * room and 114 px without, "Filter" 86 px and "Filter · Could not read" 192 px, 8 px between two
 * controls; the row is the window less the page's 14 px insets below 768 px. Spec's control
 * without its count is about 100 px, its word and its mark.
 */

/** One control of the row: its width drawn whole and, for a part that gives way, drawn small,
 *  with the part it is (`YIELDING`'s, in the order the parts give way: Filter, the signal,
 *  Outline). */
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
const SPEC: Control = { part: "signal", small: 100, whole: 146 };
const VIEW: Control = { part: "signal", small: 124, whole: 221 };
const DECISIONS: Control = { part: "signal", small: 114, whole: 230 };
const OUTLINE: Control = { part: "outline", small: 36, whole: 96 };

// The preview at 76aa3845: Spec at 390 px with a state on dropped its count and kept Filter's
// words, where part 5 has Filter take its icon form first.
test("at 390 px with a state on Filter takes its icon form first, and Spec keeps its count", () => {
  // 96 + 146 + 36 and two gaps: 294 of the row's 362 px.
  expect(settle(362, [OUTLINE, SPEC, COULD_NOT_READ]).given).toEqual(["filter"]);
  expect(settle(362, [OUTLINE, SPEC, FILTER]).given).toEqual([]);
});

// The preview's third use at dae86557: at 390 px with no state on, Verification and Decisions
// drew Filter as its icon beside a one control whose signal had given way, with 46 px of the row
// empty, where Filter's words fit: 96 + 124 + 86 and two gaps are 322 of the row's 362 px.
test("at 390 px with no state on Filter keeps its words beside a one control whose signal gave way", () => {
  // Verification's signal fits beside neither Filter's words nor its icon (369 px), so it gives
  // way, and Filter's words come back beside the control without it.
  expect(settle(362, [OUTLINE, VIEW, FILTER]).given).toEqual(["signal"]);
  // Decisions' signal's room is 230 px: beside Filter's icon the row is 378 px.
  expect(settle(362, [OUTLINE, DECISIONS, FILTER]).given).toEqual(["signal"]);
  // A state's words that do not fit beside the bare control stay in the icon form: 428 px.
  expect(settle(362, [OUTLINE, VIEW, COULD_NOT_READ]).given).toEqual(["filter", "signal"]);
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
  // Filter's words do not fit beside the bare control either: 322 px of 292.
  expect(settle(292, [OUTLINE, VIEW, FILTER]).given).toEqual(["filter", "signal"]);
  expect(settle(292, [OUTLINE, VIEW, COULD_NOT_READ]).given).toEqual(["filter", "signal"]);
});

test("only where even the icons leave it no room does the Outline control take its icon form", () => {
  // 272 px holds Outline 96, the bare control 124 and the icon 36 with their gaps exactly.
  expect(settle(272, [OUTLINE, VIEW, FILTER]).given).toEqual(["filter", "signal"]);
  expect(settle(252, [OUTLINE, VIEW, FILTER]).given).toEqual(["filter", "signal", "outline"]);
});

test("the design's own row, a view control of 146 px with no signal to give, takes Filter's icon at 390 px with a state on", () => {
  const view: Control = { whole: 146 };
  expect(settle(362, [OUTLINE, view, FILTER]).given).toEqual([]);
  // Filter's words go first: 96 + 146 + 36 and two gaps, 294 px.
  expect(settle(362, [OUTLINE, view, COULD_NOT_READ]).given).toEqual(["filter"]);
});

test("a wide row gives nothing way, and a row that grows takes each part back whole", () => {
  const keys: Control = { whole: 50 };
  expect(settle(733, [OUTLINE, VIEW, COULD_NOT_READ, keys]).given).toEqual([]);
  const narrow = settle(252, [OUTLINE, VIEW, FILTER]);
  expect(narrow.given).toEqual(["filter", "signal", "outline"]);
  expect(settle(1000, [OUTLINE, VIEW, FILTER], narrow).given).toEqual([]);
  // At 362 px the Outline control's word comes back, then Filter's words, and the signal does
  // not fit beside them.
  expect(settle(362, [OUTLINE, VIEW, FILTER], narrow).given).toEqual(["signal"]);
});

test("a row with no Outline control and no signal gives Filter's words way alone", () => {
  expect(settle(150, [{ whole: 100 }, FILTER]).given).toEqual(["filter"]);
  expect(settle(200, [{ whole: 100 }, FILTER]).given).toEqual([]);
});

test("a part the row no longer draws gives no way", () => {
  // The Outline control goes where the Contents pane stands, and comes back drawn whole.
  const narrow = settle(252, [OUTLINE, VIEW, FILTER]);
  expect(settle(1000, [VIEW, FILTER], narrow).given).toEqual([]);
});
