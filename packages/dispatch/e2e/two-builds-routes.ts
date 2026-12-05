/** What `two-builds.multiprocess.e2e.ts` walks: every route of the router in `web/src/app.tsx`,
 *  each with the page component it renders, and the lazily loaded pieces that are no route of
 *  their own. A page whose chunk no walked route loads is a chunk the walk never asks the other
 *  build's process for, so `e2e/__tests__/two-builds-routes.test.ts` holds this list to the
 *  router: every `lazy()` page and every `<Route>` of `app.tsx` must be here, and nothing else.
 *
 *  This module holds data only, so the bun test can import it without Playwright. */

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
  { page: "ProjectPage", path: "/projects/:key/evals" },
  { page: "ProjectPage", path: "/projects/:key/settings" },
  { page: "EvalsAcrossProjects", path: "/evals" },
  { page: "DocumentPage", path: "/projects/:key/documents/:slug" },
  { page: "InboxPage", path: "/credentials/*" },
  { page: "MachineLoginRoute", path: "/credentials/machine" },
  { page: "SettingsPage", path: "/settings" },
  { page: "DefaultProjectRedirect", path: "/delivery" },
  { page: "DefaultProjectRedirect", path: "/pipeline" },
  { page: "PersonPage", path: "/people/:login" },
  { page: "NotFoundPage", path: "*" },
] as const satisfies readonly WalkRoute[];

export type WalkRoutePath = (typeof walkRoutes)[number]["path"];

/** The chunks a page loads only once it needs them, each named by what shows it has run. */
export const lazyPieces = {
  dashboard:
    "today's Dashboard tab, visible inside #issue-dashboard-panel (features/issue/IssuePage.tsx)",
  "declared-charts":
    "the charts an eval declares (features/evals/DeclaredEval.tsx), which the Evals tab loads " +
    "once it draws an eval that declares charts in a section that draws its charts " +
    "(features/evals/EveryEval.tsx)",
  editor:
    "the document editor, @legion/proof-editor and its stylesheet (features/doc/editor.ts), " +
    "and the document's transport, @legion/proof-editor/transport: yjs, @hocuspocus/provider " +
    "and the pending-edit store (features/doc/connection.ts)",
  "eval-panel":
    "the number's panel (features/evals/EvalPanelDialog.tsx), with the rows behind the number " +
    "(features/evals/EvalRows.tsx) and its links (components/LinkList.tsx), which the Evals tab " +
    "loads once a reader opens a card's or a chart's title (features/evals/EvalPanel.tsx)",
  "headless-markdown":
    "the headless Markdown renderer, @legion/proof-editor/headless, which every page warms at " +
    "boot, except the Evals tab, which warms it once it has drawn every section " +
    "(features/refs/markdown-engine.ts, features/shell/boot-work.ts)",
  "issue-board":
    "a project's issue board (features/project/IssueBoard.tsx), which its Issues tab loads once " +
    "the reader picks Board over the list (features/project/ProjectPage.tsx)",
  "later-sections":
    "the Evals tab's sections below its target cards (features/evals/laterSections.tsx), which " +
    "the tab loads once it has committed its first render (features/evals/EvalsTab.tsx)",
  "markdown-worker":
    "the Markdown parse worker (features/refs/markdown-parse.worker.ts), which a body longer " +
    "than markdownWorkerThreshold is parsed in rather than on the page's own thread " +
    "(features/refs/markdown-engine.ts)",
  "merge-timeline":
    "the Evals tab's open merge timeline (features/evals/OpenTimeline.tsx) and the chart it " +
    "draws with, echarts (features/delivery/Timeline.tsx), which the tab loads once the reader " +
    "shows the timeline (features/evals/TimelineSection.tsx)",
  mermaid:
    "the Mermaid renderer's Web Worker (features/refs/mermaid-render.worker.ts), which a body " +
    "holding a fenced `mermaid` block starts (features/refs/mermaid-diagrams.ts)",
} as const;

export type LazyPiece = keyof typeof lazyPieces;
