import type { ComponentType, FunctionComponent } from "react";
import { matchRoutes } from "react-router-dom";

import { LiveViewRoute } from "./features/agent-view/MountedLiveViews";
import { MachineLoginRoute } from "./features/credentials/MachineLoginRoute";
import { NotFoundPage } from "./features/shell/NotFoundPage";
import { type PreloadableComponent, preloadableLazy } from "./lib/preloadable-lazy";
import { ROUTES, type RouteEntry, type RouteId } from "./route-data";
import { RouteRedirect } from "./route-redirect";

type LazyRouteId = Extract<(typeof ROUTES)[number], { readonly load: "lazy" }>["id"];

type RouteComponent = ComponentType<{ route: RouteEntry }> | FunctionComponent;

export const ROUTE_LOADERS = {
  inbox: () => import("./features/inbox/inbox-surface").then((module) => module.InboxPage),
  "unsent-edits": () =>
    import("./features/kept-edits/KeptEditsPage").then((module) => module.KeptEditsPage),
  agents: () => import("./features/agents/AgentsPage").then((module) => module.AgentsPage),
  broadcasts: () =>
    import("./features/agents/BroadcastsPage").then((module) => module.BroadcastsPage),
  broadcast: () => import("./features/agents/BroadcastPage").then((module) => module.BroadcastPage),
  "agent-artifact": () =>
    import("./features/artifacts/AgentArtifactPage").then((module) => module.AgentArtifactPage),
  machines: () => import("./features/machines/MachinesPage").then((module) => module.MachinesPage),
  machine: () => import("./features/machines/MachinePage").then((module) => module.MachinePage),
  issue: () => import("./features/issue-page/IssuePage").then((module) => module.IssuePage),
  priorities: () =>
    import("./features/priorities/PrioritiesPage").then((module) => module.PrioritiesPage),
  priority: () =>
    import("./features/priorities/PriorityPage").then((module) => module.PriorityPage),
  project: () => import("./features/project/ProjectPage").then((module) => module.ProjectPage),
  "project-document": () =>
    import("./features/document/DocumentPage").then((module) => module.DocumentPage),
  settings: () => import("./features/settings/SettingsPage").then((module) => module.SettingsPage),
  person: () => import("./features/people/PersonPage").then((module) => module.PersonPage),
} satisfies Record<LazyRouteId, () => Promise<RouteComponent>>;

type PreloadableRoute = PreloadableComponent<{ route: RouteEntry }>;

const LAZY_ROUTES = Object.fromEntries(
  (Object.keys(ROUTE_LOADERS) as LazyRouteId[]).map((id): [LazyRouteId, PreloadableRoute] => [
    id,
    preloadableLazy(() => ROUTE_LOADERS[id]()),
  ])
) as { [K in LazyRouteId]: PreloadableRoute };

const LAZY_ROUTE_COMPONENTS = Object.fromEntries(
  (Object.keys(LAZY_ROUTES) as LazyRouteId[]).map((id) => [id, LAZY_ROUTES[id].component])
) as { [K in LazyRouteId]: RouteComponent };

function isLazyRoute(id: string): id is LazyRouteId {
  return Object.hasOwn(LAZY_ROUTES, id);
}

const ROUTE_PATHS = ROUTES.flatMap((entry) =>
  entry.paths.map((path) => ({ id: entry.id, markdown: "markdown" in entry, path }))
);

export function routeAt(pathname: string): { id: string; markdown: boolean } | undefined {
  return matchRoutes(ROUTE_PATHS, pathname)?.at(-1)?.route;
}

export function preloadRoute(
  route: { id: string } | undefined
): Promise<RouteComponent> | undefined {
  return route !== undefined && isLazyRoute(route.id) ? LAZY_ROUTES[route.id].preload() : undefined;
}

export const ROUTE_COMPONENTS: Record<RouteId, RouteComponent> = {
  answers: RouteRedirect,
  replies: RouteRedirect,
  delivery: RouteRedirect,
  "agent-live": LiveViewRoute,
  "machine-login": MachineLoginRoute,
  "not-found": NotFoundPage,
  ...LAZY_ROUTE_COMPONENTS,
};
