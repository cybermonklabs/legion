import type * as appRoutePaths from "./lib/app-route-paths";

export interface RouteEntry {
  readonly id: string;
  readonly paths: readonly string[];
  readonly module: string;
  readonly component: string;
  readonly load: "lazy" | "eager";
  readonly redirectTo?: string;
  readonly screen?: string;
  readonly markdown?: true;
}

export const ROUTES = [
  {
    id: "inbox",
    paths: ["/", "/credentials/*"],
    module: "features/inbox/inbox-page.tsx",
    component: "InboxPage",
    load: "lazy",
    markdown: true,
    screen: "inbox",
  },
  {
    id: "answers",
    paths: ["/answers"],
    module: "route-redirect.tsx",
    component: "RouteRedirect",
    load: "eager",
    redirectTo: "/?show=done",
    screen: "inbox",
  },
  {
    id: "unsent-edits",
    paths: ["/unsent-edits", "/unsent-edits/:artifactId"],
    module: "features/kept-edits/KeptEditsPage.tsx",
    component: "KeptEditsPage",
    load: "lazy",
  },
  {
    id: "replies",
    paths: ["/replies"],
    module: "route-redirect.tsx",
    component: "RouteRedirect",
    load: "eager",
    redirectTo: "/?type=check-in%2Creply",
    screen: "inbox",
  },
  {
    id: "agents",
    paths: ["/agents"],
    module: "features/agents/AgentsPage.tsx",
    component: "AgentsPage",
    load: "lazy",
  },
  {
    id: "broadcasts",
    paths: ["/agents/broadcasts"],
    module: "features/agents/BroadcastsPage.tsx",
    component: "BroadcastsPage",
    load: "lazy",
    markdown: true,
  },
  {
    id: "broadcast",
    paths: ["/agents/broadcasts/:id"],
    module: "features/agents/BroadcastPage.tsx",
    component: "BroadcastPage",
    load: "lazy",
    markdown: true,
  },
  {
    id: "agent-live",
    paths: ["/agents/:sessionId/live", "/agents/workspace"],
    module: "features/agent-view/MountedLiveViews.tsx",
    component: "LiveViewRoute",
    load: "eager",
    markdown: true,
    screen: "live",
  },
  {
    id: "agent-artifact",
    paths: ["/agents/:sessionId/artifacts/:slug"],
    module: "features/document/AgentFilePage.tsx",
    component: "AgentFilePage",
    load: "lazy",
  },
  {
    id: "machines",
    paths: ["/machines"],
    module: "route-redirect.tsx",
    component: "RouteRedirect",
    load: "eager",
    redirectTo: "/agents?by=machine",
  },
  {
    id: "machine",
    paths: ["/machines/:machine"],
    module: "features/machines/MachinePage.tsx",
    component: "MachinePage",
    load: "lazy",
  },
  {
    id: "issue",
    paths: ["/issues/:key/*"],
    module: "features/issue-page/IssuePage.tsx",
    component: "IssuePage",
    load: "lazy",
    markdown: true,
    screen: "issue",
  },
  {
    id: "priorities",
    paths: ["/priorities"],
    module: "features/priorities/PrioritiesPage.tsx",
    component: "PrioritiesPage",
    load: "lazy",
    markdown: true,
  },
  {
    id: "priority",
    paths: ["/priorities/:id"],
    module: "features/priorities/PriorityPage.tsx",
    component: "PriorityPage",
    load: "lazy",
  },
  {
    id: "project",
    paths: [
      "/projects/:key",
      "/projects/:key/architecture",
      "/projects/:key/issues",
      "/projects/:key/documents",
      "/projects/:key/finished",
      "/projects/:key/access",
      "/projects/:key/delivery",
      "/projects/:key/pipeline",
    ],
    module: "features/project/ProjectPage.tsx",
    component: "ProjectPage",
    load: "lazy",
  },
  {
    id: "project-document",
    paths: ["/projects/:key/documents/:slug"],
    module: "features/document/DocumentPage.tsx",
    component: "DocumentPage",
    load: "lazy",
    markdown: true,
  },
  {
    id: "machine-login",
    paths: ["/credentials/machine"],
    module: "features/credentials/MachineLoginRoute.tsx",
    component: "MachineLoginRoute",
    load: "eager",
  },
  {
    id: "settings",
    paths: ["/settings"],
    module: "features/settings/SettingsPage.tsx",
    component: "SettingsPage",
    load: "lazy",
  },
  {
    id: "delivery",
    paths: ["/delivery"],
    module: "route-redirect.tsx",
    component: "RouteRedirect",
    load: "eager",
    redirectTo: "/",
    screen: "inbox",
  },
  {
    id: "person",
    paths: ["/people/:login"],
    module: "features/people/PersonPage.tsx",
    component: "PersonPage",
    load: "lazy",
    markdown: true,
  },
  {
    id: "activity-issue",
    paths: ["/activity/issues/:key"],
    module: "features/activity-detail/ActivityIssuePage.tsx",
    component: "ActivityIssuePage",
    load: "lazy",
  },
  {
    id: "activity-session",
    paths: ["/activity/sessions/:id"],
    module: "features/activity-detail/ActivitySessionPage.tsx",
    component: "ActivitySessionPage",
    load: "lazy",
  },
  {
    id: "activity",
    paths: ["/activity"],
    module: "features/activity-open/ActivityOpenPage.tsx",
    component: "ActivityOpenPage",
    load: "lazy",
  },
  {
    id: "not-found",
    paths: ["*"],
    module: "features/shell/NotFoundPage.tsx",
    component: "NotFoundPage",
    load: "eager",
  },
] as const satisfies readonly RouteEntry[];

export type RouteId = (typeof ROUTES)[number]["id"];

/** Each path of ROUTES. */
export type RoutePath = (typeof ROUTES)[number]["paths"][number];

// Each path constant of lib/app-route-paths.ts is a path of ROUTES, so a renamed route path fails the
// typecheck here, and the error names the constant. The check is here, not on each constant, because
// no file below web/src imports this one (rule app-shell-on-top).
type PathsOfRoutes<Constants extends Readonly<Record<string, RoutePath>>> = Constants;
export type AppRoutePaths = PathsOfRoutes<typeof appRoutePaths>;

/** The page a path of the route draws: its component, or for a redirect the component of the route it sends its reader to. */
export function routePage(route: RouteEntry): string {
  if (route.redirectTo === undefined) return route.component;
  const target = route.redirectTo.split("?")[0];
  const destination = (ROUTES as readonly RouteEntry[]).find((entry) =>
    entry.paths.includes(target)
  );
  if (destination === undefined) throw new Error(`No destination page for ${route.id}`);
  return destination.component;
}
