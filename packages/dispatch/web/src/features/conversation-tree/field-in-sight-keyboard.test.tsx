import { afterEach, beforeEach, expect, test } from "bun:test";

import { forgetThePhone, LINE, measureLines, phone } from "../../__tests__/field-in-sight-phone";

beforeEach(measureLines);

afterEach(forgetThePhone);

const END = 700;

test("a browser bar that shows with a hardware keyboard takes 50 px and moves nothing", async () => {
  const drawn = phone({ fieldTop: 600 });
  try {
    await drawn.keyboard(614);
    expect(drawn.moves()).toBe(0);
    expect(drawn.room()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a browser bar and a keyboard at once bring the caret above both", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(295);
    expect(drawn.page()).toBe(488 + LINE - 295);
  } finally {
    drawn.hook.unmount();
  }
});

test("a keyboard that comes in steps, each smaller than a bar, acts once the steps add up past a bar", async () => {
  const drawn = phone({ fieldTop: 600 });
  try {
    await drawn.keyboard(614);
    await drawn.keyboard(564);
    expect(drawn.moves()).toBe(0);
    await drawn.keyboard(500);
    expect(drawn.page()).toBe(600 + LINE - 500);
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(600 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("as on Android, a window that grows shorter in steps, each smaller than a bar, acts once the steps add up past a bar", async () => {
  const drawn = phone({ fieldTop: 600 });
  try {
    await drawn.windowKeyboard(614);
    await drawn.windowKeyboard(564);
    expect(drawn.moves()).toBe(0);
    await drawn.windowKeyboard(500);
    expect(drawn.caret().bottom).toBe(500);
  } finally {
    drawn.hook.unmount();
  }
});

test("a finger's scroll after the focus and before the keyboard is the reader's, and the keyboard does not pull the page back", async () => {
  const drawn = phone({ fieldTop: 1038 });
  try {
    await drawn.finger(550);
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(550);
    expect(drawn.moves()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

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

test("at the end of the page, as on an iPhone, the room the keyboard covers comes at the foot before the scroll, and the caret stands above the keyboard", async () => {
  const drawn = phone({ pageHeight: END });
  try {
    await drawn.keyboard(345);
    expect(drawn.room()).toBe(664 - 345);
    expect(drawn.caret().bottom).toBe(345);
  } finally {
    drawn.hook.unmount();
  }
});

test("the room stays while the focus leaves for a button and goes when the keyboard goes, and the page goes back only as far as its end asks", async () => {
  const drawn = phone({ pageHeight: END });
  try {
    await drawn.keyboard(345);
    await drawn.leave();
    expect(drawn.room()).toBe(664 - 345);
    expect(drawn.page()).toBe(488 + LINE - 345);
    await drawn.keyboard(664);
    expect(drawn.room()).toBe(0);
    expect(drawn.page()).toBe(END - 664);
  } finally {
    drawn.hook.unmount();
  }
});

test("when the window itself grows shorter, as on Android, no room is added", async () => {
  const drawn = phone({ pageHeight: END });
  try {
    await drawn.windowKeyboard(345);
    expect(drawn.room()).toBe(0);
    expect(drawn.caret().bottom).toBe(345);
  } finally {
    drawn.hook.unmount();
  }
});

test("at the end of the page, a visual viewport the browser has panned already is not scrolled again: the pan and a scroll do not add up", async () => {
  const drawn = phone({ pageHeight: END });
  try {
    await drawn.keyboard(345, 488 + LINE - 345);
    expect(drawn.moves()).toBe(0);
    expect(drawn.caret().bottom).toBe(345 + 488 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

for (const [where, pageHeight] of [
  ["in the middle of the page", 5000],
  ["at the end of the page", END],
] as const) {
  test(`${where}, a pan of the visual viewport after the fit looks again and moves the caret back into the room by the smallest scroll`, async () => {
    const drawn = phone({ pageHeight });
    try {
      await drawn.keyboard(300);
      expect(drawn.caret().bottom).toBe(300);
      await drawn.pan(330);
      expect(drawn.caret().top).toBe(330);
    } finally {
      drawn.hook.unmount();
    }
  });
}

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

test("a second field of the tree opened while the keyboard is up comes above the keyboard", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(345);
    const caret = await drawn.open(900);
    expect(caret().bottom).toBe(345);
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
