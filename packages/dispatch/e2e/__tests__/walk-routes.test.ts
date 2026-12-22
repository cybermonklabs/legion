import { expect, test } from "bun:test";

import { ROUTES, type RouteEntry } from "../../web/src/route-data";
import { type WalkRoutePath, walkRoutes } from "../walk-routes";

// The review's route map holds a row for each route of `walkRoutes`
// (e2e/__tests__/review-routes.test.ts), so a page of the router with no row in `walkRoutes` is a
// page the review can miss unseen. These rows hold `walkRoutes` to the router's own route list,
// `ROUTES` of web/src/route-data.ts, which app.tsx maps over: one row for every path, a redirect's
// with the page its destination renders. They import the list and read no source file.

/** Every entry of ROUTES read through the shape each satisfies, so `redirectTo`, which one entry
 *  has, reads as optional and the count is a number rather than the tuple's length. */
const entries: readonly RouteEntry[] = ROUTES;
const walk: readonly { readonly page: string; readonly path: string }[] = walkRoutes;

const walked = (route: { readonly page: string; readonly path: string }) =>
  `${route.page} at ${route.path}`;

test("H1: ROUTES and walkRoutes each hold rows", () => {
  expect(entries.length, "UNKNOWN: ROUTES holds no entry, so no route is checked").toBeGreaterThan(
    0
  );
  expect(
    walk.length,
    "UNKNOWN: walkRoutes holds no row, so the walk visits nothing"
  ).toBeGreaterThan(0);
});

test("H2: walkRoutes is one row for each path of ROUTES, with a redirect's destination page", () => {
  const pageRows = entries.flatMap((entry) => {
    const destination =
      entry.redirectTo === undefined
        ? entry
        : entries.find((page) => page.paths.includes(entry.redirectTo?.split("?")[0] ?? ""));
    expect(destination, `no page for ${entry.id}`).toBeDefined();
    return entry.paths.map((path) => walked({ page: destination?.component ?? "", path }));
  });
  expect(walk.map(walked).sort()).toEqual(pageRows.sort());
  expect(
    entries
      .filter((entry) => entry.redirectTo !== undefined)
      .flatMap((entry) => entry.paths)
      .sort()
  ).toEqual(["/answers", "/replies"]);
});

test("H3: every lazy entry's component is the page of a row of walkRoutes", () => {
  const pages = new Set(walk.map((route) => route.page));
  expect(
    entries
      .filter((entry) => entry.load === "lazy" && !pages.has(entry.component))
      .map((entry) => `${entry.id}: ${entry.component}`)
  ).toEqual([]);
});

test("H4: WalkRoutePath stays a union of the router's literal paths", () => {
  // tsc holds this row, which passes under bun: the line compiles, and the directive is then an
  // error, only where WalkRoutePath has widened to string.
  // @ts-expect-error "/no-such-route" is no path of ROUTES.
  const unknown: WalkRoutePath = "/no-such-route";
  expect(walk.map((route) => route.path)).not.toContain(unknown);
});
