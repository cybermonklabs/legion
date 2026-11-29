import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, Suspense, useEffect, useState } from "react";
import { Outlet, useLocation, useMatch } from "react-router-dom";

import type { Preloadable } from "../shell/preloadable";
import { bootWorkMayRun, holdFirstPaint } from "./firstPaint";

/**
 * The layout route, with no path, over a project's Evals tab's route (`/projects/:key/evals`):
 * the tab's page (its `<Outlet />`), drawn under a boundary of its own that shows `fallback` while
 * the page's code loads, and, from the moment the route matches, the views the tab's first render
 * opens (`holdFirstPaint`), so Dispatch reads them while the page's code loads and the tab mounts
 * rather than after (dispatch://INFRA-2918, T33). The boundary is why the hold starts then: a
 * route inside the boundary of the page's own lazy code would commit, and run its effects, only
 * once that code had loaded; this route draws its boundary below itself, so the page's load
 * suspends that boundary and not this route. Being a layout route keeps the tab's route one
 * `<Route>` of the page alone in app.tsx's router, as every other page's is. A route with no path
 * sees none of its child's params, so this one reads the project's key from the address. As it
 * goes, the page's boot work, which the page holds on the tab's address until the tab has drawn
 * every section (`holdBootWorkForTab`), may run (`bootWorkMayRun`).
 *
 * Where the route is told the page's code (`page`, which the router's lazy page loads through),
 * it draws `fallback` itself until that code has loaded, and the page from the render that
 * follows, in which the page's lazy code is in: the page never suspends the boundary. A page
 * suspended there would be drawn no sooner than 300 ms after the boundary's fallback showed, how
 * long React holds a boundary's retry back, unless something else rendered the route first. Where
 * the code had loaded by the route's first render, as on an address whose page the entry starts
 * loading as it starts (`preload`, main.tsx), the page draws in that render.
 */
export function EvalsTabRoute({
  fallback,
  page,
}: {
  fallback: ReactNode;
  page?: Preloadable<unknown>;
}): ReactNode {
  const queryClient = useQueryClient();
  const key = useMatch("/projects/:key/evals")?.params.key ?? "";
  const { search } = useLocation();
  useEffect(
    () => holdFirstPaint(queryClient, key, new URLSearchParams(search), Date.now()),
    [queryClient, key, search]
  );
  useEffect(() => bootWorkMayRun, []);
  // Whether the page's code has settled, loaded or refused: a refusal draws the page too, whose
  // lazy code throws it to the error boundary around, as it would have thrown it there anyway.
  const [settled, setSettled] = useState(() => page?.loaded() ?? true);
  useEffect(() => {
    if (settled || page === undefined) return;
    let mounted = true;
    const settle = (): void => {
      if (mounted) setSettled(true);
    };
    void page.load().then(settle, settle);
    return () => {
      mounted = false;
    };
  }, [page, settled]);
  if (!settled) return fallback;
  return (
    <Suspense fallback={fallback}>
      <Outlet />
    </Suspense>
  );
}
