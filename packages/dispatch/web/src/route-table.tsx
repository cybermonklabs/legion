import { type ComponentType, type FunctionComponent, lazy } from "react";
import { matchRoutes } from "react-router-dom";

import { LiveViewRoute } from "./features/agent-view/MountedLiveViews";
import { MachineLoginRoute } from "./features/credentials/MachineLoginRoute";
import { NotFoundPage } from "./features/shell/NotFoundPage";
import { previewStoredOn, type UserPreference } from "./features/shell/userPreference";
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
  issues: () =>
    import("./features/issues-across/IssuesAcrossPage").then((module) => module.IssuesAcrossPage),
  priorities: () =>
    import("./features/priorities/PrioritiesPage").then((module) => module.PrioritiesPage),
  priority: () =>
    import("./features/priorities/PriorityPage").then((module) => module.PriorityPage),
  project: () => import("./features/project/ProjectPage").then((module) => module.ProjectPage),
  "project-document": () =>
    import("./features/document/DocumentPage").then((module) => module.DocumentPage),
  settings: () => import("./features/settings/SettingsPage").then((module) => module.SettingsPage),
  delivery: () => import("./features/delivery/DeliveryPage").then((module) => module.DeliveryPage),
  person: () => import("./features/people/PersonPage").then((module) => module.PersonPage),
} satisfies Record<LazyRouteId, () => Promise<RouteComponent>>;

interface PreloadableRoute {
  readonly component: RouteComponent;
  readonly preload: () => Promise<RouteComponent>;
}

export function preloadableLazy(load: () => Promise<RouteComponent>): PreloadableRoute {
  let loading: Promise<RouteComponent> | undefined;
  let loaded: RouteComponent | undefined;
  const preload = (): Promise<RouteComponent> => {
    if (loading === undefined) {
      loading = load();
      loading.then(
        (page) => {
          loaded = page;
        },
        () => undefined
      );
    }
    return loading;
  };
  const component = lazy(() => {
    const page = loaded;
    if (page === undefined) return preload().then((module) => ({ default: module }));
    const answered = {
      // biome-ignore lint/suspicious/noThenProperty: a thenable is what `lazy` reads, and one that answers inside `then` is what lets it draw the loaded page in the same render.
      then: (onLoaded: (module: { default: RouteComponent }) => void) =>
        onLoaded({ default: page }),
    };
    return answered as unknown as Promise<{ default: RouteComponent }>;
  });
  return { component, preload };
}

const LAZY_ROUTES = Object.fromEntries(
  (Object.keys(ROUTE_LOADERS) as LazyRouteId[]).map((id): [LazyRouteId, PreloadableRoute] => [
    id,
    preloadableLazy(() => ROUTE_LOADERS[id]()),
  ])
) as { [K in LazyRouteId]: PreloadableRoute };

const LAZY_ROUTE_COMPONENTS = Object.fromEntries(
  (Object.keys(LAZY_ROUTES) as LazyRouteId[]).map((id) => [id, LAZY_ROUTES[id].component])
) as { [K in LazyRouteId]: RouteComponent };

const ROUTE_PREVIEWS = new Map<string, UserPreference>(
  ROUTES.flatMap((entry) => ("preview" in entry ? [[entry.id, entry.preview] as const] : []))
);

function previewHoldsOpen(id: string): boolean {
  const preview = ROUTE_PREVIEWS.get(id);
  return preview === undefined || previewStoredOn(preview);
}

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
  if (route === undefined || !isLazyRoute(route.id) || !previewHoldsOpen(route.id)) {
    return undefined;
  }
  return LAZY_ROUTES[route.id].preload();
}

export const ROUTE_COMPONENTS: Record<RouteId, RouteComponent> = {
  answers: RouteRedirect,
  replies: RouteRedirect,
  "agent-live": LiveViewRoute,
  "machine-login": MachineLoginRoute,
  "not-found": NotFoundPage,
  ...LAZY_ROUTE_COMPONENTS,
};
