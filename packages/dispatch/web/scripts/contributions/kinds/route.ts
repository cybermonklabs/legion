// Routes are not contribution files yet: they stay in ROUTES (web/src/route-data.ts) until the move to
// React Router's framework mode (INFRA-8425). This kind finds no contribution file, and adds a line
// to `--print-sets` for each path of each route, with the page it draws, as
// e2e/two-builds-routes.ts's walkRoutes gives it.

import { ROUTES, routePage } from "../../../src/route-data";
import type { ContributionKind } from "../kind";

export const kind: ContributionKind = {
  name: "route",
  reads: ["web/src/route-data.ts"],
  sets: async () =>
    ROUTES.flatMap((route) => route.paths.map((path) => `route ${path} ${routePage(route)}`)),
};
