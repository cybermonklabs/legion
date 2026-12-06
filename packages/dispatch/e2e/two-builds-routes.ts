/** What `two-builds.multiprocess.e2e.ts` walks: every route of the router in `web/src/app.tsx`,
 *  each with the page component it renders, and the lazily loaded pieces that are no route of
 *  their own. A page whose chunk no walked route loads is a chunk the walk never asks the other
 *  build's process for, so `e2e/__tests__/two-builds-routes.test.ts` holds this list to the
 *  router: every `lazy()` page and every `<Route>` of `app.tsx` must be here, and nothing else.
 *
 *  This module holds data and one function over a build's script text, and imports nothing, so the
 *  bun test can import it without Playwright. */

/** One `<Route>` of `app.tsx`: its `path` as the router writes it, and the component it renders. */
export interface WalkRoute {
  readonly path: string;
  readonly page: string;
}

export const walkRoutes = [
  { page: "InboxPage", path: "/" },
  { page: "AnswersPage", path: "/answers" },
  { page: "AgentsPage", path: "/agents" },
  { page: "LiveViewRoute", path: "/agents/workspace" },
  { page: "BroadcastsPage", path: "/agents/broadcasts" },
  { page: "BroadcastPage", path: "/agents/broadcasts/:id" },
  // The live route renders nothing of its own: the walk still loads the live view's chunk,
  // which `MountedLiveViews` imports as the address brings that view up.
  { page: "LiveViewRoute", path: "/agents/:sessionId/live" },
  { page: "AgentArtifactPage", path: "/agents/:sessionId/artifacts/:slug" },
  { page: "MachinesPage", path: "/machines" },
  { page: "MachinePage", path: "/machines/:machine" },
  { page: "IssuePage", path: "/issues/:key/*" },
  { page: "PrioritiesPage", path: "/priorities" },
  { page: "PriorityPage", path: "/priorities/:id" },
  { page: "ProjectPage", path: "/projects/:key" },
  { page: "ProjectPage", path: "/projects/:key/architecture" },
  { page: "ProjectPage", path: "/projects/:key/issues" },
  { page: "ProjectPage", path: "/projects/:key/documents" },
  { page: "ProjectPage", path: "/projects/:key/access" },
  { page: "DocumentPage", path: "/projects/:key/documents/:slug" },
  { page: "InboxPage", path: "/credentials/*" },
  { page: "MachineLoginRoute", path: "/credentials/machine" },
  { page: "SettingsPage", path: "/settings" },
  { page: "DeliveryPage", path: "/delivery" },
  { page: "PipelinePage", path: "/pipeline" },
  { page: "PersonPage", path: "/people/:login" },
  { page: "NotFoundPage", path: "*" },
] as const satisfies readonly WalkRoute[];

export type WalkRoutePath = (typeof walkRoutes)[number]["path"];

/** The walked routes that a build's router does not hold, read from `scripts`, the text of each
 *  script the build emitted: a route is held where a script names its path as a quoted string, as
 *  the router names it in `<Route path>` or through a path constant, which the minifier keeps as a
 *  string. A release holds no route added after it, and a tab of that release draws its not-found
 *  page at such an address (e2e/two-builds.multiprocess.e2e.ts). */
export function unroutedBy(scripts: readonly string[]): readonly WalkRoutePath[] {
  return walkRoutes
    .map((route) => route.path)
    .filter((path) => {
      const quoted = ['"', "'", "`"].map((quote) => `${quote}${path}${quote}`);
      return !scripts.some((script) => quoted.some((text) => script.includes(text)));
    });
}

/** The chunks a page loads only once it needs them, each named by what shows it has run. */
export const lazyPieces = {
  dashboard:
    "today's Dashboard tab, visible inside #issue-dashboard-panel (features/issue/IssuePage.tsx)",
  echarts: "the delivery timeline's chart, echarts (features/delivery/Timeline.tsx)",
  editor:
    "the document editor, @legion/proof-editor and its stylesheet (features/doc/editor.ts), " +
    "and the document's transport, @legion/proof-editor/transport: yjs, @hocuspocus/provider " +
    "and the pending-edit store (features/doc/connection.ts)",
  "headless-markdown":
    "the headless Markdown renderer, @legion/proof-editor/headless, which every page warms at " +
    "boot (features/refs/markdown-engine.ts)",
  "markdown-worker":
    "the Markdown parse worker (features/refs/markdown-parse.worker.ts), which a body longer " +
    "than markdownWorkerThreshold is parsed in rather than on the page's own thread " +
    "(features/refs/markdown-engine.ts)",
  mermaid:
    "the Mermaid renderer's Web Worker (features/refs/mermaid-render.worker.ts), which a body " +
    "holding a fenced `mermaid` block starts (features/refs/mermaid-diagrams.ts)",
} as const;

export type LazyPiece = keyof typeof lazyPieces;
