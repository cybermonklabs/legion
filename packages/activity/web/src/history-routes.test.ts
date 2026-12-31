import { expect, test } from "bun:test";
import { registerDom } from "../test/dom";

await registerDom("http://activity.test/");
// Load the page after DOM registration, as the other browser files do.
const { resolveSurface, surfaces } = await import("./history-routes");

test("the history build's routes show only the issue history page, also at /", () => {
  expect(surfaces.map((surface) => surface.path)).toEqual(["/history"]);
  expect(resolveSurface("/")?.path).toBe("/history");
  expect(resolveSurface("/history")?.label).toBe("Issue history");
  expect(resolveSurface("/timeline")).toBeUndefined();
});

test("the history page offers no Ask and reads no window or scope, as the history server runs no Ask", () => {
  expect(surfaces.map((surface) => [surface.ask, surface.selection])).toEqual([[false, false]]);
});
