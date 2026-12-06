import { describe, expect, test } from "bun:test";
import { isValidElement } from "react";
import { Navigate } from "react-router-dom";

import { DASHBOARD_ROUTES } from "../../web/src/app";
import * as lazyPages from "../../web/src/app-lazy-pages";
import { type WalkRoute, walkRoutes } from "../two-builds-routes";

// The two-builds walk (e2e/two-builds.multiprocess.e2e.ts) asks the other build's process for
// exactly the chunks the routes it visits load, so a page app.tsx adds without a row in
// e2e/two-builds-routes.ts is a page whose chunk a rolling release can fail to serve unseen.
const lazyNames = new Map<unknown, string>(
  Object.entries(lazyPages).map(([name, page]) => [page, name])
);

describe("the two-builds walk's route list", () => {
  test("covers every lazy dashboard page", () => {
    const mounted = new Set<unknown>(
      DASHBOARD_ROUTES.map(({ element }) => (isValidElement(element) ? element.type : undefined))
    );
    const unmounted = [...lazyNames].filter(([page]) => !mounted.has(page));
    expect(unmounted.map(([, name]) => name)).toEqual([]);
  });

  test("has the legacy Replies redirect as the router's only redirect", () => {
    const redirects = DASHBOARD_ROUTES.filter(
      ({ element }) => isValidElement(element) && element.type === Navigate
    );
    expect(redirects.map(({ path }) => path)).toEqual(["/replies"]);
  });

  test("is exactly app.tsx's router: every route, each with the page it renders", () => {
    // A redirect is walked too, as `Navigate`: the walk loads the page it lands on.
    const routerRoutes = DASHBOARD_ROUTES.map<WalkRoute>(({ children, element, path }) => {
      if (path === undefined || children !== undefined || !isValidElement(element)) {
        throw new Error(`Expected a leaf dashboard route with an element at ${path}`);
      }
      const component = element.type;
      const page =
        component === Navigate
          ? "Navigate"
          : (lazyNames.get(component) ??
            (typeof component === "function" ? component.name : undefined));
      if (!page) throw new Error(`No page component name for ${path}`);
      return { page, path };
    });
    const expectedRoutes: WalkRoute[] = [...walkRoutes];
    for (const routes of [routerRoutes, expectedRoutes]) {
      expect(new Set(routes.map(({ path }) => path)).size).toBe(routes.length);
      routes.sort((left, right) => left.path.localeCompare(right.path));
    }
    expect(routerRoutes).toEqual(expectedRoutes);
  });
});
