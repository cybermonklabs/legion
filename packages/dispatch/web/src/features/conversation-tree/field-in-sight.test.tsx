import { afterEach, beforeEach, expect, test } from "bun:test";

import { forgetThePhone, LINE, measureLines, phone } from "../../__tests__/field-in-sight-phone";

beforeEach(measureLines);

afterEach(forgetThePhone);

test("as on an iPhone, only the visual viewport shrinks under a tree field: the page scrolls just far enough that the caret stands above the keyboard", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(488 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("the caret's line comes into sight, not the foot of a taller field", async () => {
  const drawn = phone({ fieldHeight: 4 * LINE, fieldTop: 430 });
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(430 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("a caret already in sight above the keyboard is not moved", async () => {
  const drawn = phone({ fieldTop: 100 });
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a caret the browser already brought into a visual viewport it moved down is not moved again", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(345, 200);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a room that grows moves nothing, even with the caret below it", async () => {
  const drawn = phone({ fieldTop: 700, room: 345 });
  try {
    await drawn.keyboard(500);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("after the reader's own finger scroll, a keyboard that grows taller moves nothing", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(500);
    expect(drawn.page()).toBe(488 + LINE - 500);
    await drawn.finger(-10);
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(488 + LINE - 500 - 10);
  } finally {
    drawn.hook.unmount();
  }
});

test("after the reader's own scroll and the keyboard put away, a second tap on the same field brings its caret above the keyboard again", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(500);
    await drawn.finger(-10);
    await drawn.keyboard(664);
    await drawn.tapTheField();
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(488 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("after the reader's own scroll and the keyboard put away, the next field opened in the tree comes above the keyboard", async () => {
  const drawn = phone();
  try {
    await drawn.keyboard(500);
    await drawn.finger(-10);
    await drawn.keyboard(664);
    await drawn.open(600);
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(600 + LINE - 345);
  } finally {
    drawn.hook.unmount();
  }
});

test("a field outside the tree is left to its own page", async () => {
  const drawn = phone({ inTree: false });
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a page that does not scroll is not moved, so a page that holds its header in place keeps it there", async () => {
  const drawn = phone({ pageHeight: 664 });
  try {
    await drawn.keyboard(345);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});

test("a tree in a box that scrolls on its own moves that box, not the page", async () => {
  const drawn = phone({ pane: true });
  try {
    await drawn.keyboard(345);
    expect(drawn.inside()).toBe(488 + LINE - 345);
    expect(drawn.page()).toBe(0);
  } finally {
    drawn.hook.unmount();
  }
});
