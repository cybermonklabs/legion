import { expect, test } from "bun:test";

import {
  clampColumnWidth,
  DEFAULT_COLUMN_WIDTH,
  fitsTwoPanes,
  MIN_PANE_WIDTH,
  maxSplitColumnWidth,
  PANE_GAP,
  paneWidths,
  railInsetRoom,
  WORKSPACE_WIDTH_STEP,
} from "./workspace-width";

test("the column defaults to 240, moves by 24, and clamps from 200 to 480 pixels", () => {
  expect(clampColumnWidth(120)).toBe(200);
  expect(clampColumnWidth(999)).toBe(480);
  expect(clampColumnWidth(DEFAULT_COLUMN_WIDTH)).toBe(240);
  expect(clampColumnWidth(DEFAULT_COLUMN_WIDTH + WORKSPACE_WIDTH_STEP)).toBe(264);
});

test("splitting requires 804 pixels in the area and neither pane can be narrower than 390", () => {
  expect(fitsTwoPanes(807)).toBe(true);
  expect(fitsTwoPanes(804)).toBe(true);
  expect(fitsTwoPanes(803)).toBe(false);
  expect(fitsTwoPanes(647)).toBe(false);
  expect(paneWidths(804, 0.9)).toEqual({ left: MIN_PANE_WIDTH, right: MIN_PANE_WIDTH });
  const { left, right } = paneWidths(807, 0.5);
  expect(left).toBeGreaterThanOrEqual(MIN_PANE_WIDTH);
  expect(right).toBeGreaterThanOrEqual(MIN_PANE_WIDTH);
  expect(left + right + PANE_GAP).toBe(807);
  expect(paneWidths(1280, 0.7)).toEqual({ left: 866, right: 390 });
});

test("the column may use only the room left after two panes and their gap", () => {
  expect(maxSplitColumnWidth(807, 240 + PANE_GAP)).toBe(243);
  expect(maxSplitColumnWidth(804.375, 240 + PANE_GAP)).toBe(240.375);
  expect(maxSplitColumnWidth(1415, 240 + PANE_GAP)).toBe(480);
});

test("the minimum expanded column and the collapsed rail agree at the split boundary", () => {
  expect(maxSplitColumnWidth(803, 200 + PANE_GAP)).toBe(199);
  expect(maxSplitColumnWidth(804, 200 + PANE_GAP)).toBe(200);
  expect(maxSplitColumnWidth(971, railInsetRoom(4))).toBe(199);
  expect(maxSplitColumnWidth(972, railInsetRoom(4))).toBe(200);
  expect(maxSplitColumnWidth(958, railInsetRoom(5))).toBe(200);
});
