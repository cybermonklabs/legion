import { afterEach, beforeEach, expect, test } from "bun:test";

import { forgetThePhone, LINE, measureLines, phone } from "../../__tests__/field-in-sight-phone";

beforeEach(measureLines);

afterEach(forgetThePhone);

test("a finger still moving when the keyboard comes holds the fit, and a finger that scrolled nothing lets it act after", async () => {
  const drawn = phone();
  try {
    window.dispatchEvent(new Event("touchmove"));
    await drawn.keyboard(345);
    await drawn.finger(0);
    expect(drawn.page()).toBe(488 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("the tap that opens a second field is no scroll of the reader's, even when its finger trembles and the tree scrolls the field into view", async () => {
  const drawn = phone();
  try {
    window.dispatchEvent(new Event("touchmove"));
    const caret = await drawn.open(600);
    window.dispatchEvent(new Event("scroll"));
    await drawn.still();
    await drawn.keyboard(345);
    expect(caret().bottom).toBe(345);
  } finally {
    drawn.hook.unmount();
  }
});

test("a finger that scrolls while the keyboard comes is the reader's, and the fit does not move", async () => {
  const drawn = phone();
  try {
    window.dispatchEvent(new Event("touchmove"));
    await drawn.keyboard(345);
    await drawn.finger(30);
    await drawn.keyboard(300);
    expect(drawn.page()).toBe(30);
    expect(drawn.moves()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a scroll event of the visual viewport that is no pan, as after the fit's own move, moves nothing more", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(300);
    await drawn.pan(330);
    const moves = drawn.moves();
    await drawn.pan(330);
    await drawn.pan(330);
    expect(drawn.moves()).toBe(moves);
  } finally {
    drawn.hook.unmount();
  }
});

test("after the reader's own scroll, a pan of the visual viewport moves nothing", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(300);
    await drawn.finger(-20);
    const moves = drawn.moves();
    await drawn.pan(330);
    expect(drawn.moves()).toBe(moves);
  } finally {
    drawn.hook.unmount();
  }
});

test("a second field whose rows settle after the fit, before its first key, is looked at again when the tree's size changes", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(345);
    const caret = await drawn.open(900);
    expect(caret().bottom).toBe(345);
    await drawn.push(40);
    expect(caret().bottom).toBe(345);
  } finally {
    drawn.hook.unmount();
  }
});

test("once a key is typed in the field, a change of the tree's size moves nothing", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(345);
    await drawn.type();
    const moves = drawn.moves();
    await drawn.push(40);
    expect(drawn.moves()).toBe(moves);
  } finally {
    drawn.hook.unmount();
  }
});
