export interface RouteEntry {
  readonly id: string;
  readonly paths: readonly string[];
  readonly module: string;
  readonly component: string;
  readonly load: "lazy" | "eager";
  readonly redirectTo?: string;
  readonly screen?: string;
  readonly markdown?: true;
  /** The route's page is behind this preview, so nothing of it loads before a reader turns it on. */
  readonly preview?: "issues.across";
}

export const ROUTES = [
  {
    id: "inbox",
    paths: ["/", "/credentials/*"],
    module: "inbox-page.tsx",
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
    redirectTo: "/?type=reply",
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
    module: "features/artifacts/AgentArtifactPage.tsx",
    component: "AgentArtifactPage",
    load: "lazy",
  },
  {
    id: "machines",
    paths: ["/machines"],
    module: "features/machines/MachinesPage.tsx",
    component: "MachinesPage",
    load: "lazy",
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
    id: "issues",
    paths: ["/issues"],
    module: "features/issues-across/IssuesAcrossPage.tsx",
    component: "IssuesAcrossPage",
    load: "lazy",
    preview: "issues.across",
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
    id: "not-found",
    paths: ["*"],
    module: "features/shell/NotFoundPage.tsx",
    component: "NotFoundPage",
    load: "eager",
  },
] as const satisfies readonly RouteEntry[];

export type RouteId = (typeof ROUTES)[number]["id"];
