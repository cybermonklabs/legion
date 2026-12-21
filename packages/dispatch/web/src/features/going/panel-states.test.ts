import { expect, test } from "bun:test";

import { type PanelEvent, type PanelPlace, type PanelTransition, panelNext } from "./panel-states";

const rows: readonly (readonly [PanelPlace, PanelEvent, PanelTransition])[] = [
  ["closed", { kind: "mod_k" }, { place: "over" }],
  ["closed", { kind: "mod_shift_k" }, { place: "side" }],
  ["closed", { kind: "esc_empty", working: true }, { place: "closed" }],
  ["over", { kind: "mod_k" }, { place: "closed" }],
  ["over", { kind: "keep_at_side" }, { place: "side" }],
  ["over", { kind: "esc_full" }, { place: "closed" }],
  ["over", { kind: "esc_empty", working: true }, { place: "over", stopRun: true }],
  ["over", { kind: "esc_empty", working: false }, { place: "closed" }],
  ["over", { kind: "navigation" }, { place: "closed" }],
  ["over", { kind: "page_click" }, { place: "closed" }],
  ["side", { kind: "mod_k" }, { place: "over" }],
  ["side", { kind: "mod_shift_k" }, { place: "closed" }],
  ["side", { kind: "esc_empty", working: true }, { place: "side", stopRun: true }],
  ["side", { kind: "esc_empty", working: false }, { place: "side" }],
  ["side", { kind: "navigation" }, { place: "side" }],
  ["side", { kind: "page_click" }, { context: true, place: "side" }],
];

for (const [place, event, next] of rows) {
  test(`${place} on ${JSON.stringify(event)} becomes ${JSON.stringify(next)}`, () => {
    expect(panelNext(place, event)).toEqual(next);
  });
}

test("where the browser keeps Ctrl-Shift-K, Ctrl-K in the open bar docks the panel", () => {
  expect(panelNext("over", { kind: "mod_k" }, { sideByModK: true })).toEqual({ place: "side" });
  expect(panelNext("closed", { kind: "mod_k" }, { sideByModK: true })).toEqual({ place: "over" });
});
