import { expect, test } from "bun:test";

import { type RowControl, rowFit } from "./row-fit";

/** The view row's toggles, then the three small controls at its end, in the row's fixed order. */
const TOGGLES = [
  "Dashboard",
  "Conversation",
  "Spec",
  "Verification",
  "Plan",
  "Decisions",
  "Threads",
  "Documents",
] as const;
const TOOLS = ["Version", "Filter", "Keys"] as const;
const ORDER = [...TOGGLES, ...TOOLS] as const;
type Name = (typeof ORDER)[number];

/** Each control's whole width, in px, as the row draws it at 1280 px with every count at four
 *  digits and the Spec view on: Threads with its count in its words, the filters each with theirs,
 *  and Filter closed. Together with their gaps they are 1401 px. */
const WIDTHS: Readonly<Record<Name, number>> = {
  Conversation: 120,
  Dashboard: 102,
  Decisions: 186,
  Documents: 104,
  Filter: 52,
  Keys: 50,
  Plan: 113,
  Spec: 87,
  Threads: 290,
  Verification: 181,
  Version: 78,
};

/** The gaps the row draws between its controls: 2 px between two toggles in the toolbar, and 8 px
 *  before each control at the row's end and before More. */
const TOGGLE_GAP = 2;
const ROW_GAP = 8;

/** More at the row's very end, after its gap. */
const MORE = { gap: ROW_GAP, width: 70 };

/** The words box while it is open, wider than the Filter control it opens from. */
const BOX = 160;

/** The row's controls in its order, each at its width in `WIDTHS` unless `widths` gives another,
 *  and pinned to the row where `pinned` names it. */
function controls(
  widths: Partial<Record<Name, number>> = {},
  pinned: readonly Name[] = []
): RowControl[] {
  return ORDER.map((name, index) => ({
    gap: index === 0 ? 0 : index < TOGGLES.length ? TOGGLE_GAP : ROW_GAP,
    pinned: pinned.includes(name),
    width: widths[name] ?? WIDTHS[name],
  }));
}

/** What the row draws in `room` px of `row`: the one control, or the controls it draws whole
 *  and those in More, each by name in the row's order. Fails where the row drawn runs past its
 *  end: each control at its whole width, the gap before each, and More where it is drawn. */
function drawn(
  room: number,
  row: readonly RowControl[]
): "the one control" | { readonly more: readonly Name[]; readonly row: readonly Name[] } {
  const fit = rowFit({ controls: row, more: MORE, room });
  if (fit.one) return "the one control";
  const kept = ORDER.filter((_, index) => !fit.moved.includes(index));
  const width =
    row.reduce(
      (sum, control, index) =>
        fit.moved.includes(index) ? sum : sum + control.width + (index === 0 ? 0 : control.gap),
      0
    ) + (fit.moved.length === 0 ? 0 : MORE.gap + MORE.width);
  expect(width, `the row drawn in ${room} px runs to ${width} px`).toBeLessThanOrEqual(room);
  return { more: ORDER.filter((_, index) => fit.moved.includes(index)), row: kept };
}

test("every control that fits stays on the row whole, and no More is drawn", () => {
  for (const room of [1920, 1440, 1401]) {
    expect(drawn(room, controls()), `${room} px`).toEqual({ more: [], row: [...ORDER] });
  }
});

test("the controls that do not fit move into More from the row's end, the row's order kept", () => {
  // A pixel short of the whole row: More takes its own room, so Filter goes as well as Keys.
  expect(drawn(1400, controls())).toEqual({
    more: ["Filter", "Keys"],
    row: [...TOGGLES, "Version"],
  });
  expect(drawn(1300, controls())).toEqual({ more: [...TOOLS], row: [...TOGGLES] });
  expect(drawn(1200, controls())).toEqual({
    more: ["Documents", ...TOOLS],
    row: TOGGLES.slice(0, -1),
  });
});

test("with the words box open, the box stands at the row's end before More, and the controls before it that then do not fit move into More", () => {
  // Closed, Filter goes into More with Version and Keys at 1300 px.
  expect(drawn(1300, controls())).toEqual({ more: [...TOOLS], row: [...TOGGLES] });
  // Open, the box stays, last on the row; Keys, after it in the order, goes first, and then the
  // controls before it from the row's end.
  expect(drawn(1300, controls({ Filter: BOX }, ["Filter"]))).toEqual({
    more: ["Threads", "Documents", "Version", "Keys"],
    row: [...TOGGLES.slice(0, -2), "Filter"],
  });
  // Where everything fits with the box open too, nothing moves and no More is drawn.
  expect(drawn(1600, controls({ Filter: BOX }, ["Filter"]))).toEqual({
    more: [],
    row: [...ORDER],
  });
});

test("where not even the row's first controls fit, the row is the one control", () => {
  // Dashboard and More just fit: the row is Dashboard alone and More.
  expect(drawn(180, controls())).toEqual({ more: ORDER.slice(1), row: ["Dashboard"] });
  expect(drawn(179, controls())).toBe("the one control");
  expect(drawn(0, controls())).toBe("the one control");
  // The open box stays on the row, so the room it takes is not Dashboard's.
  expect(drawn(300, controls({ Filter: BOX }, ["Filter"]))).toBe("the one control");
});

test("a count that arrives after the first draw and widens its control moves the controls from the row's end into More", () => {
  // At the first draw Threads draws its name alone: its count's read has not answered.
  expect(drawn(1300, controls({ Threads: 96 }))).toEqual({ more: [], row: [...ORDER] });
  // The count arrives, and Threads is 194 px wider: the fit runs again.
  expect(drawn(1300, controls())).toEqual({ more: [...TOOLS], row: [...TOGGLES] });
});

test("when the row widens the controls that now fit come back to the row in its order, and More goes when none is left in it", () => {
  const steps = [900, 1200, 1300, 1400, 1440].map((room) => [room, drawn(room, controls())]);
  expect(steps).toEqual([
    [900, { more: ["Threads", "Documents", ...TOOLS], row: TOGGLES.slice(0, -2) }],
    [1200, { more: ["Documents", ...TOOLS], row: TOGGLES.slice(0, -1) }],
    [1300, { more: [...TOOLS], row: [...TOGGLES] }],
    [1400, { more: ["Filter", "Keys"], row: [...TOGGLES, "Version"] }],
    [1440, { more: [], row: [...ORDER] }],
  ]);
});

test("when the words box shuts empty and left the row fits again without it", () => {
  // Open, the box takes 108 px more than its control: Documents, Version and Keys go into More.
  expect(drawn(1420, controls({ Filter: BOX }, ["Filter"]))).toEqual({
    more: ["Documents", "Version", "Keys"],
    row: [...TOGGLES.slice(0, -1), "Filter"],
  });
  // Shut, Filter is its small control again, pinned no more, and the whole row fits.
  expect(drawn(1420, controls())).toEqual({ more: [], row: [...ORDER] });
});
