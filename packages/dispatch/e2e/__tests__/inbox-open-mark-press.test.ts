import { expect, test } from "bun:test";

import { MARK_PRESSED_SINCE_SCRIPT, markPressedSince } from "../inbox-open-press-record";

/** The aim a row took before its press, and the marks that came after that press: the mark of the
 *  open before, which the press stopped after its frame estimate, and the pressed open's own. */
const AIM = 588.5;
const BEFORE = { at: 602.6, context: { press_to_mark_ms: 97, render_source: "frame_bound" } };
const OWN = { at: 655, context: { press_to_mark_ms: 66.1, render_source: "element" } };

// The open before ends at its estimate when the press stops its watch, so its mark comes after the
// press, under the pressed row; only its own press, before the aim, tells it from the pressed one.
test("a mark is the pressed open's only where its own press stands at or after the aim, so the mark the open before sends after the press is not", () => {
  expect(markPressedSince(BEFORE.at, BEFORE.context, AIM)).toBe(false);
  expect(markPressedSince(OWN.at, OWN.context, AIM)).toBe(true);
});

test("a mark that names no press_to_mark_ms is no press's mark", () => {
  expect(markPressedSince(OWN.at, { render_source: "element" }, AIM)).toBe(false);
});

// Each harness runs the rule in its page from this script, which must carry it whole.
test("the page script installs the same rule", () => {
  const page = {} as { __markPressedSince?: typeof markPressedSince };
  new Function("window", MARK_PRESSED_SINCE_SCRIPT)(page);
  expect(page.__markPressedSince?.(BEFORE.at, BEFORE.context, AIM)).toBe(false);
  expect(page.__markPressedSince?.(OWN.at, OWN.context, AIM)).toBe(true);
});
