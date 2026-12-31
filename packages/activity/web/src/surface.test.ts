import { expect, test } from "bun:test";
import { shownSurfaces } from "./surface";

const surfaces = [
  { path: "/", order: 0 },
  { path: "/history", order: 1, historyServer: true as const },
  { path: "/timeline", order: 10 },
  { path: "/other-history", order: 30, historyServer: true as const },
];
const paths = (shown: readonly { path: string }[]) => shown.map((surface) => surface.path);

test("the main build shows every surface but the history server's, in their order", () => {
  expect(paths(shownSurfaces(surfaces, false))).toEqual(["/", "/timeline"]);
});

test("the history build shows only the history server's surfaces, in their order", () => {
  expect(paths(shownSurfaces(surfaces, true))).toEqual(["/history", "/other-history"]);
});
