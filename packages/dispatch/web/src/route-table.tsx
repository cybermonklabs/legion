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

import { LiveViewRoute } from "./features/agent-view/MountedLiveViews";
import { MachineLoginRoute } from "./features/credentials/MachineLoginRoute";
import { NotFoundPage } from "./features/shell/NotFoundPage";
import { InboxPage } from "./inbox-page";
import { type HeldLazy, heldLazy } from "./lib/held-lazy";
import type { ROUTES, RouteEntry, RouteId } from "./route-data";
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
  answers: () => import("./features/answers/AnswersPage").then((module) => module.AnswersPage),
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

/** The ids of `HELD_ROUTE_COMPONENTS`. */
const HELD_ROUTE_IDS = [
  "issue",
  "project",
  "project-document",
] as const satisfies readonly LazyRouteId[];

type HeldRouteId = (typeof HELD_ROUTE_IDS)[number];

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

const LAZY_ROUTE_COMPONENTS = Object.fromEntries(
  (Object.keys(ROUTE_LOADERS) as LazyRouteId[])
    .filter((id) => !(id in HELD_ROUTE_COMPONENTS))
    .map((id): [LazyRouteId, RouteComponent] => [
      id,
      lazy(() => ROUTE_LOADERS[id]().then((component) => ({ default: component }))),
    ])
) as { [K in Exclude<LazyRouteId, HeldRouteId>]: RouteComponent };

/**
 * The component the router draws for each entry of ROUTES; tsc refuses an id with no component.
 * Each path of one entry draws this one component, so a change between two of its paths keeps
 * the page mounted.
 */
export const ROUTE_COMPONENTS: Record<RouteId, RouteComponent> = {
  inbox: InboxPage,
  replies: RouteRedirect,
  "agent-live": LiveViewRoute,
  "machine-login": MachineLoginRoute,
  "not-found": NotFoundPage,
  ...LAZY_ROUTE_COMPONENTS,
  ...HELD_ROUTE_COMPONENTS,
};
