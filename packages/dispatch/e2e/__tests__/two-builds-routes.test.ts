import { expect, test } from "bun:test";

import { ROUTES, type RouteEntry } from "../../web/src/route-data";
import { type WalkRoutePath, walkRoutes } from "../two-builds-routes";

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
  // @ts-expect-error "/no-such-route" is no path of ROUTES.
  const unknown: WalkRoutePath = "/no-such-route";
  expect(walk.map((route) => route.path)).not.toContain(unknown);
});
