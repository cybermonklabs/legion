/** Every page route of the router, from `ROUTES` in `web/src/route-data.ts`, which
 *  `web/src/app.tsx` maps over, each with the page component it renders: one row for each path of
 *  each page entry, which `e2e/__tests__/walk-routes.test.ts` holds to `ROUTES`. The review's route
 *  map (`e2e/review-routes.ts`) and the layout routes (`e2e/layout-routes.ts`) type their patterns
 *  as these paths, and `e2e/__tests__/review-routes.test.ts` holds the review to every row.
 *
 *  This module imports only `web/src/route-data.ts`, which imports nothing, so the bun tests and
 *  the visual review import it without Playwright or the app. */
import { ROUTES } from "../web/src/route-data";

/** One page route of the router: its `path` as `ROUTES` writes it, and the component it renders. */
export interface WalkRoute {
  readonly path: string;
  readonly page: string;
}

/** One row for each path of each entry of `ROUTES` but the redirect, which renders no page of its
 *  own. The live route renders nothing of its own either: a visit to it still loads the live
 *  view's chunk, which `MountedLiveViews` imports as the address brings that view up. */
export const walkRoutes = ROUTES.flatMap((route) =>
  "redirectTo" in route ? [] : route.paths.map((path) => ({ page: route.component, path }))
) satisfies readonly WalkRoute[];

/** Every path of the router, the redirect's included, as a union of its literal paths. */
export type WalkRoutePath = (typeof ROUTES)[number]["paths"][number];
