import { expect, test } from "bun:test";
import { TMUX_LAYOUT_MAX } from "@legion/contracts/dispatch-api-constants";

import tmux38 from "./fixtures/tmux-3.8-layout.json";
import releaseCaptures from "./fixtures/tmux-3.8-release-captures.json";
import { capturedLayout, capturedPanes } from "./tmux-capture-fixture";
import { parseTmuxLayout, type TmuxLayoutPane, type TmuxLayoutSplit } from "./tmux-layout";

const ONE_PANE = "b262,80x24,0,0,5";
const THREE_PANES_SMALL = "b05b,80x24,0,0[80x12,0,0,0,80x11,0,13{40x11,0,13,1,39x11,41,13,2}]";

const CAPTURED_PANES: readonly TmuxLayoutPane[] = [
  { height: 60, kind: "pane", paneId: "%0", width: 100, x: 0, y: 0 },
  { height: 60, kind: "pane", paneId: "%1", width: 99, x: 101, y: 0 },
];

const CAPTURED_WINDOW: TmuxLayoutSplit = {
  children: CAPTURED_PANES,
  height: 60,
  into: "columns",
  kind: "split",
  width: 200,
  x: 0,
  y: 0,
};

test("a window of one pane reads as that pane filling the window", () => {
  const pane: TmuxLayoutPane = { height: 24, kind: "pane", paneId: "%5", width: 80, x: 0, y: 0 };

  expect(parseTmuxLayout(ONE_PANE)).toEqual({ panes: [pane], root: pane });
});

test("a split window reads as its tree of boxes, each pane keeping tmux's `%` on its id", () => {
  const layout = parseTmuxLayout(THREE_PANES_SMALL);

  expect(layout?.root).toEqual({
    children: [
      { height: 12, kind: "pane", paneId: "%0", width: 80, x: 0, y: 0 },
      {
        children: [
          { height: 11, kind: "pane", paneId: "%1", width: 40, x: 0, y: 13 },
          { height: 11, kind: "pane", paneId: "%2", width: 39, x: 41, y: 13 },
        ],
        height: 11,
        into: "columns",
        kind: "split",
        width: 80,
        x: 0,
        y: 13,
      },
    ],
    height: 24,
    into: "rows",
    kind: "split",
    width: 80,
    x: 0,
    y: 0,
  });
  expect(layout?.panes.map((pane) => pane.paneId)).toEqual(["%0", "%1", "%2"]);
});

test("tmux 3.8's JSON layout of the same window reads as the same tree of boxes", () => {
  const layout = parseTmuxLayout(capturedLayout(tmux38));

  expect(layout?.root).toEqual(CAPTURED_WINDOW);
  expect(layout?.panes).toEqual(CAPTURED_PANES);
  expect(layout?.panes.map((pane) => pane.paneId)).toEqual(
    tmux38.panes.stdout.trimEnd().split("\n")
  );
});

test("a JSON split whose children sit one above the next reads as rows", () => {
  const capture = releaseCaptures["tiled-vertical"];
  const layout = parseTmuxLayout(capturedLayout(capture));

  expect(layout?.root).toEqual({
    children: [
      { height: 30, kind: "pane", paneId: "%0", width: 200, x: 0, y: 0 },
      { height: 29, kind: "pane", paneId: "%1", width: 200, x: 0, y: 31 },
    ],
    height: 60,
    into: "rows",
    kind: "split",
    width: 200,
    x: 0,
    y: 0,
  });
  expect(layout?.panes).toEqual(capturedPanes(capture).map(({ cell }) => cell));
});

test("tmux 3.8's JSON window_layout keeps every saved tiled pane while zoomed", () => {
  const layout = parseTmuxLayout(capturedLayout(releaseCaptures["zoomed-saved-tiled"]));

  expect(layout?.root).toEqual(CAPTURED_WINDOW);
  expect(layout?.panes).toEqual(CAPTURED_PANES);
});

test("an unbalanced bracket is no layout", () => {
  expect(parseTmuxLayout("b05b,80x24,0,0[80x12,0,0,0,80x11,0,13")).toBeUndefined();
  expect(parseTmuxLayout("b05b,80x24,0,0[80x12,0,0,0,80x11,0,13}")).toBeUndefined();
});

test("a cell that is neither a pane nor a split is no layout", () => {
  expect(parseTmuxLayout("b262,80x24,0,0")).toBeUndefined();
  expect(parseTmuxLayout("b262,80x24,0,0,")).toBeUndefined();
});

test("a size that is not a number is no layout", () => {
  expect(parseTmuxLayout("b262,80xtall,0,0,5")).toBeUndefined();
  expect(parseTmuxLayout("b262,eightyx24,0,0,5")).toBeUndefined();
});

test("the empty string is no layout", () => {
  expect(parseTmuxLayout("")).toBeUndefined();
});

test("a string without tmux's checksum, or with anything after the root cell, is no layout", () => {
  expect(parseTmuxLayout("80x24,0,0,5")).toBeUndefined();
  expect(parseTmuxLayout("b262,80x24,0,0,5]")).toBeUndefined();
});

function brokenJson(from: string, to: string): string {
  const layout = capturedLayout(tmux38);
  expect(layout.split(from)).toHaveLength(2);
  return layout.replace(from, to);
}

test("a JSON layout cut short, or with an extra closing brace, is no layout", () => {
  expect(parseTmuxLayout(capturedLayout(tmux38).slice(0, -1))).toBeUndefined();
  expect(parseTmuxLayout(`${capturedLayout(tmux38)}}`)).toBeUndefined();
});

test("a JSON layout of a version this reader was not measured from is no layout", () => {
  expect(parseTmuxLayout(brokenJson('"V":2', '"V":3'))).toBeUndefined();
  expect(parseTmuxLayout(brokenJson('"V":2,', ""))).toBeUndefined();
});

test("a JSON cell that is neither a pane nor a split is no layout", () => {
  expect(parseTmuxLayout(brokenJson('"t":"h"', '"t":"x"'))).toBeUndefined();
  expect(parseTmuxLayout(brokenJson('"t":"h"', '"t":"p","I":"%2"'))).toBeUndefined();
  expect(parseTmuxLayout(brokenJson('"I":"%1"', '"I":"1"'))).toBeUndefined();
  expect(
    parseTmuxLayout('{"V":2,"L":{"t":"h","w":200,"h":60,"x":0,"y":0,"c":[]}}')
  ).toBeUndefined();
});

test("a JSON size that is not a whole number of cells is no layout", () => {
  expect(parseTmuxLayout(brokenJson('"w":99', '"w":"99"'))).toBeUndefined();
  expect(parseTmuxLayout(brokenJson('"w":99', '"w":-99'))).toBeUndefined();
  expect(parseTmuxLayout(brokenJson('"w":99', '"w":99.5'))).toBeUndefined();
  expect(parseTmuxLayout(brokenJson('"x":101,', ""))).toBeUndefined();
});

test.each([
  ["positive mixed", capturedLayout(releaseCaptures["positive-mixed"])],
  ["nested", capturedLayout(releaseCaptures["nested-floats"])],
  ["multiple floats", capturedLayout(releaseCaptures["multiple-floats"])],
  ["negative offsets", capturedLayout(releaseCaptures["negative-offset"])],
  ["zoomed with float", capturedLayout(releaseCaptures["zoomed-with-float"])],
  ["floating root (synthetic)", capturedLayout(releaseCaptures["synthetic-floating-root"])],
  ["zero-z", brokenJson('"I":"%1"', '"I":"%1","z":0')],
  ["split with z (malformed mutation)", brokenJson('"t":"h"', '"t":"h","z":null')],
])("a JSON layout with floating cells is refused whole: %s", (_name, layout) => {
  expect(parseTmuxLayout(layout)).toBeUndefined();
});

function nested(levels: number): string {
  return `b262,${"80x24,0,0[".repeat(levels)}80x24,0,0,0${"]".repeat(levels)}`;
}

test("a layout past the cap the sender's own client holds to is no layout, however it nests", () => {
  const inside = nested(180);
  const past = nested(181);
  expect(inside.length).toBeLessThanOrEqual(TMUX_LAYOUT_MAX);
  expect(past.length).toBeGreaterThan(TMUX_LAYOUT_MAX);

  expect(parseTmuxLayout(inside)?.panes).toEqual([
    { height: 24, kind: "pane", paneId: "%0", width: 80, x: 0, y: 0 },
  ]);
  expect(parseTmuxLayout(past)).toBeUndefined();
});

function nestedJson(levels: number): string {
  const split = '{"t":"v","w":80,"h":24,"x":0,"y":0,"c":[';
  const pane = '{"t":"p","w":80,"h":24,"x":0,"y":0,"i":0,"I":"%0"}';
  return `{"V":2,"L":${split.repeat(levels)}${pane}${"]}".repeat(levels)}}`;
}

test("a JSON layout past the same cap is no layout either, however it nests", () => {
  const inside = nestedJson(46);
  const past = nestedJson(47);
  expect(inside.length).toBeLessThanOrEqual(TMUX_LAYOUT_MAX);
  expect(past.length).toBeGreaterThan(TMUX_LAYOUT_MAX);

  expect(parseTmuxLayout(inside)?.panes).toEqual([
    { height: 24, kind: "pane", paneId: "%0", width: 80, x: 0, y: 0 },
  ]);
  expect(parseTmuxLayout(past)).toBeUndefined();
});
