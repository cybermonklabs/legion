/**
 * The component the router draws for each RouteId of route-data.ts (`ROUTE_COMPONENTS`): an eager
 * entry's page is a static import, and a lazy entry's is a component over its loader in
 * `ROUTE_LOADERS`, the one dynamic import of that page. That component is a held lazy
 * (`heldLazy`) for the three pages a cold landing can need (`HELD_ROUTE_COMPONENTS`), and a
 * `lazy` component for every other. Vite splits a chunk at a dynamic import whose specifier is a
 * string literal, so each loader writes its module's path out: an import built from the entry's
 * `module` would make Vite glob the directory and change the chunks. A map over the ids makes
 * each lazy component from the loader of its own id, so two lazy routes can be swapped only in
 * `ROUTE_LOADERS`, where row T6 of route-table.test.ts catches it.
 */
import { type ComponentType, type FunctionComponent, lazy } from "react";
import { matchRoutes } from "react-router-dom";

import { LiveViewRoute } from "./features/agent-view/MountedLiveViews";
import { MachineLoginRoute } from "./features/credentials/MachineLoginRoute";
import { NotFoundPage } from "./features/shell/NotFoundPage";
import { InboxPage } from "./inbox-page";
import { type HeldLazy, heldLazy } from "./lib/held-lazy";
import { ROUTES, type RouteEntry, type RouteId } from "./route-data";
import { RouteRedirect } from "./route-redirect";

type LazyRouteId = Extract<(typeof ROUTES)[number], { readonly load: "lazy" }>["id"];

/**
 * A route's component; the router passes each its own entry as `route`. A page that reads the
 * entry takes `{ route }`, as RouteRedirect does. Any other page is a function component that
 * requires no prop and ignores it: tsc refuses `{ route }` to one whose props are all optional
 * and none of them `route`, as NotFoundPage's are (TS2559), so the second member holds it.
 */
type RouteComponent = ComponentType<{ route: RouteEntry }> | FunctionComponent;

/**
 * Each lazy entry's loader: the dynamic import of its `module`, resolving to its export
 * `component`, so Rollup still tree-shakes the module's other exports. tsc refuses a lazy id with
 * no loader and a loader for any other key.
 */
export const ROUTE_LOADERS = {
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
  delivery: () => import("./features/delivery/DeliveryPage").then((module) => module.DeliveryPage),
  pipeline: () => import("./features/delivery/PipelinePage").then((module) => module.PipelinePage),
  person: () => import("./features/people/PersonPage").then((module) => module.PersonPage),
} satisfies Record<LazyRouteId, () => Promise<RouteComponent>>;

const HELD_ROUTE_IDS = [
  "issue",
  "project",
  "project-document",
] as const satisfies readonly LazyRouteId[];

type HeldRouteId = (typeof HELD_ROUTE_IDS)[number];

/** The lazy routes that are not held: every lazy route but the three a cold landing can need. */
type PreloadedRouteId = Exclude<LazyRouteId, HeldRouteId>;

/** The three route chunks a cold landing can need, each loaded by one loader, its route's own in
 *  `ROUTE_LOADERS`: the router renders each page, and the entry's preload (`preloadRouteChunk` in
 *  `app.tsx`) starts the same page's `load`, so the chunk the entry starts cannot be another than
 *  the one the router renders, and a page whose chunk has arrived renders without suspending
 *  (`heldLazy`). The Inbox at `/` has no chunk of its own - the entry carries it (`InboxPage` in
 *  `inbox-page.tsx`) - so a landing there starts none. */
export const HELD_ROUTE_COMPONENTS = Object.fromEntries(
  HELD_ROUTE_IDS.map((id): [HeldRouteId, HeldLazy<{ route: RouteEntry }>] => [
    id,
    heldLazy(() => ROUTE_LOADERS[id]().then((component) => ({ default: component }))),
  ])
) as { [K in HeldRouteId]: HeldLazy<{ route: RouteEntry }> };

/** A lazy route's page as `lazy` loads it, and the one load of it, which `preload` may start
 *  before any render asks for the page. */
interface PreloadableRoute {
  readonly component: RouteComponent;
  readonly preload: () => Promise<RouteComponent>;
}

/**
 * A `lazy` component over `load`, whose load `preload` can start before any render asks for the
 * page, and which draws the page in the render that asks for it once that load has answered:
 * `lazy` reads a module its thenable answers inside `then` in that same render (React takes any
 * thenable there, react.dev/reference/react/lazy), so the page draws without suspending, with no
 * loading view and no wait for React's retry throttle after one. A render that asks before the
 * load has answered suspends, as `lazy` always does.
 */
export function preloadableLazy(load: () => Promise<RouteComponent>): PreloadableRoute {
  let loading: Promise<RouteComponent> | undefined;
  let loaded: RouteComponent | undefined;
  const preload = (): Promise<RouteComponent> => {
    if (loading === undefined) {
      loading = load();
      // A failed load is the render's to throw, through `lazy`, to the page's error boundary.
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
    // @types/react types the thenable as a Promise, though React calls only its `then`.
    return answered as unknown as Promise<{ default: RouteComponent }>;
  });
  return { component, preload };
}

/** Every lazy route but the held three, each preloadable (`preloadRouteAt`): a held route loads
 *  through `HELD_ROUTE_COMPONENTS`, whose `load` both the entry's `preloadRouteChunk` and
 *  `preloadRouteAt` start. */
const LAZY_ROUTES = Object.fromEntries(
  (Object.keys(ROUTE_LOADERS) as LazyRouteId[])
    .filter((id) => !(id in HELD_ROUTE_COMPONENTS))
    .map((id): [LazyRouteId, PreloadableRoute] => [id, preloadableLazy(() => ROUTE_LOADERS[id]())])
) as { [K in PreloadedRouteId]: PreloadableRoute };

const LAZY_ROUTE_COMPONENTS = Object.fromEntries(
  (Object.keys(LAZY_ROUTES) as PreloadedRouteId[]).map((id) => [id, LAZY_ROUTES[id].component])
) as { [K in PreloadedRouteId]: RouteComponent };

function isLazyRoute(id: string): id is PreloadedRouteId {
  return Object.hasOwn(LAZY_ROUTES, id);
}

function isHeldRoute(id: string): id is HeldRouteId {
  return Object.hasOwn(HELD_ROUTE_COMPONENTS, id);
}

/** Each path of each entry of ROUTES with its entry's id, for the router's own matcher. */
const ROUTE_PATHS = ROUTES.flatMap((entry) => entry.paths.map((path) => ({ id: entry.id, path })));

/**
 * Starts the load of the page the router draws at `pathname` when that page is a lazy entry's,
 * held or not, and answers it; undefined for an eager entry's page. Called before the app's first
 * render, the load runs beside the sign-in read, so a page whose code the browser holds has loaded
 * when the shell first draws it and draws in that render (`preloadableLazy`, `heldLazy`). For a
 * held route it starts the same `load` the entry's `preloadRouteChunk` starts, which costs no
 * second download.
 */
export function preloadRouteAt(pathname: string): Promise<RouteComponent> | undefined {
  const id = matchRoutes(ROUTE_PATHS, pathname)?.at(-1)?.route.id;
  if (id === undefined) return undefined;
  if (isHeldRoute(id)) return HELD_ROUTE_COMPONENTS[id].load().then((module) => module.default);
  return isLazyRoute(id) ? LAZY_ROUTES[id].preload() : undefined;
}

/**
 * The component the router draws for each entry of ROUTES; tsc refuses an id with no component.
 * Each path of one entry draws this one component, so a change between two of its paths keeps
 * the page mounted.
 */
export const ROUTE_COMPONENTS: Record<RouteId, RouteComponent> = {
  inbox: InboxPage,
  answers: RouteRedirect,
  replies: RouteRedirect,
  "agent-live": LiveViewRoute,
  "machine-login": MachineLoginRoute,
  "not-found": NotFoundPage,
  ...LAZY_ROUTE_COMPONENTS,
  ...HELD_ROUTE_COMPONENTS,
};
