import { afterEach, beforeEach, expect, test } from "bun:test";

import {
  forgetThePhone,
  LINE,
  measureLines,
  onThePhone as on,
} from "../../__tests__/field-in-sight-phone";

beforeEach(measureLines);

afterEach(forgetThePhone);

const FULL = 664;

const END = 700;

for (const [where, pageHeight] of [
  ["in the middle of the page", 5000],
  ["at the end of the page", END],
] as const) {
  test(`${where}, a field that takes the focus with no keyboard moves nothing, even with its caret under the window's foot`, () =>
    on({ fieldTop: 650, pageHeight }, async (drawn) => {
      await drawn.still();
      expect(drawn.moves()).toBe(0);
      expect(drawn.room()).toBe(0);
    }));

  for (const kind of ["visual viewport", "window"] as const) {
    const shrink = kind === "window" ? "windowKeyboard" : "keyboard";
    const covered = kind === "window" ? 0 : FULL - 345;

    test(`${where}, a browser bar 50 px high over the ${kind} with a hardware keyboard moves nothing and adds no room`, () =>
      on({ fieldTop: 600, pageHeight }, async (drawn) => {
        await drawn[shrink](614);
        expect(drawn.moves()).toBe(0);
        expect(drawn.room()).toBe(0);
      }));

    test(`${where}, a keyboard that shrinks the ${kind} in one step brings the caret to its top before the first key`, () =>
      on({ pageHeight }, async (drawn) => {
        await drawn[shrink](345);
        expect(drawn.caret().bottom).toBe(345);
        expect(drawn.room()).toBe(covered);
      }));

    test(`${where}, a keyboard that shrinks the ${kind} in steps, each smaller than a bar, acts once the steps add up past a bar`, () =>
      on({ fieldTop: 600, pageHeight }, async (drawn) => {
        await drawn[shrink](614);
        await drawn[shrink](564);
        expect(drawn.moves()).toBe(0);
        await drawn[shrink](500);
        expect(drawn.caret().bottom).toBe(500);
        await drawn[shrink](345);
        expect(drawn.caret().bottom).toBe(345);
        expect(drawn.room()).toBe(covered);
      }));

    test(`${where}, a tap on a button above a keyboard that shrinks the ${kind} keeps the room, and once the keyboard goes no room stays and the page goes back only as far as its end asks`, () =>
      on({ pageHeight }, async (drawn) => {
        await drawn[shrink](345);
        await drawn.leave();
        expect(drawn.room()).toBe(covered);
        expect(drawn.page()).toBe(488 + LINE - 345);
        await drawn[shrink](FULL);
        expect(drawn.room()).toBe(0);
        expect(drawn.page()).toBe(Math.min(488 + LINE - 345, pageHeight - FULL));
      }));
  }

  test(`${where}, a browser bar and a keyboard at once bring the caret above both`, () =>
    on({ pageHeight }, async (drawn) => {
      await drawn.keyboard(295);
      expect(drawn.caret().bottom).toBe(295);
    }));

  test(`${where}, a visual viewport the browser panned to the caret as the keyboard came is not scrolled again: the pan and a scroll do not add up`, () =>
    on({ pageHeight }, async (drawn) => {
      await drawn.keyboard(345, 488 + LINE - 345);
      expect(drawn.moves()).toBe(0);
      expect(drawn.caret().bottom).toBe(488 + LINE);
    }));

  test(`${where}, a pan of the visual viewport after the fit looks again and moves the caret back into the room by the smallest scroll`, () =>
    on({ pageHeight }, async (drawn) => {
      await drawn.keyboard(300);
      expect(drawn.caret().bottom).toBe(300);
      await drawn.pan(330);
      expect(drawn.caret().top).toBe(330);
    }));

  test(`${where}, a finger's scroll after the focus and before the keyboard is the reader's, and the keyboard does not pull the page back`, () =>
    on({ fieldTop: 600, pageHeight }, async (drawn) => {
      await drawn.finger(END - FULL);
      await drawn.keyboard(345);
      expect(drawn.page()).toBe(END - FULL);
      expect(drawn.moves()).toBe(0);
    }));

  test(`${where}, a pinch that magnifies the page with no keyboard moves nothing and gives no room`, () =>
    on({ pageHeight }, async (drawn) => {
      const page = drawn.page();
      await drawn.pinch(1.56, 120);
      await drawn.pinch(3, 300);
      expect(drawn.moves()).toBe(0);
      expect(drawn.page()).toBe(page);
      expect(drawn.room()).toBe(0);
      await drawn.pinch(1);
      expect(drawn.moves()).toBe(0);
    }));

  test(`${where}, the keyboard over a magnified page brings the caret above it, with the room the keyboard covers`, () =>
    on({ pageHeight }, async (drawn) => {
      await drawn.pinch(1.5);
      await drawn.tapTheField();
      await drawn.keyboard(345);
      expect(drawn.caret().bottom).toBe(230);
      expect(drawn.room()).toBe(FULL - 345);
    }));

  test(`${where}, the next field opened while the keyboard is up comes above the keyboard before its first key`, () =>
    on({ pageHeight }, async (drawn) => {
      await drawn.keyboard(345);
      const caret = await drawn.open(640);
      expect(caret().bottom).toBe(345);
    }));
}
