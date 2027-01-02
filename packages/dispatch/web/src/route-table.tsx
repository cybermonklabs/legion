import { memo, type ReactNode } from "react";
import { createRoutesFromElements, Route, useRoutes } from "react-router-dom";

import { LiveViewRoute } from "./features/agent-view/MountedLiveViews";
import { MachineLoginRoute } from "./features/credentials/MachineLoginRoute";
import { NotFoundPage } from "./features/shell/NotFoundPage";
import type { BrowserScreen } from "./lib/browser-timings";
import { ROUTES, type RouteId } from "./route-data";
import { LAZY_ROUTE_COMPONENTS, type RouteComponent } from "./route-loaders";
import { RouteRedirect } from "./route-redirect";

export const ROUTE_COMPONENTS: Record<RouteId, RouteComponent> = {
  answers: RouteRedirect,
  replies: RouteRedirect,
  delivery: RouteRedirect,
  machines: RouteRedirect,
  "agent-live": LiveViewRoute,
  "machine-login": MachineLoginRoute,
  "not-found": NotFoundPage,
  ...LAZY_ROUTE_COMPONENTS,
};

type ScreenHandle = { screen: BrowserScreen };

export const DASHBOARD_ROUTES = createRoutesFromElements(
  ROUTES.flatMap((route) => {
    const Page = ROUTE_COMPONENTS[route.id];
    const handle =
      "screen" in route ? ({ screen: route.screen } satisfies ScreenHandle) : undefined;
    return route.paths.map((path) => (
      <Route element={<Page route={route} />} handle={handle} key={path} path={path} />
    ));
  })
);

export const ShellRoutes = memo(function ShellRoutes(): ReactNode {
  return useRoutes(DASHBOARD_ROUTES);
});
