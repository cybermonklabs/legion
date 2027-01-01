import { ROUTES } from "../web/src/route-data";

export interface WalkRoute {
  readonly path: string;
  readonly page: string;
}

export const walkRoutes = ROUTES.flatMap((route) => {
  let page: string = route.component;
  if ("redirectTo" in route) {
    const destination = ROUTES.find((entry) =>
      entry.paths.some((pattern) => pattern === route.redirectTo.split("?")[0])
    );
    if (destination === undefined) throw new Error(`No destination page for ${route.id}`);
    page = destination.component;
  }
  return route.paths.map((path) => ({ page, path }));
}) satisfies readonly WalkRoute[];

export type WalkRoutePath = (typeof ROUTES)[number]["paths"][number];

export const lazyPieces = {
  "answer-card":
    "the search bar's answer card (features/search/GoingCard.tsx), which the bar shows above " +
    "its hits once a reader who turned the card on pauses on words that are no issue key and " +
    "no hit's title, on a Dispatch with an answer model (features/search/SearchPalette.tsx)",
  "code-highlighting":
    "the syntax highlighter's Web Worker (features/refs/code-highlighting.worker.ts), with its " +
    "engine, its two themes and the grammar of each language it is asked for, which a body " +
    "holding a fenced block of a known language starts (features/refs/code-highlighting.ts)",
  "conversation-tree":
    "the conversation tree and its rows, which the URL switch ?conversation=tree draws on the " +
    "issue's Conversation tab (features/conversation-tree/ConversationTreeTab.tsx, " +
    "features/conversation-tree/TreeRow.tsx, features/issue/IssuePage.tsx)",
  "conversation-tree-views":
    "the views of the conversation tree, which ?conversation=tree draws on the Spec, " +
    "Verification and Decisions views of an issue whose tree holds a requirement, and on its " +
    "Plan view once a step of the plan serves one " +
    "(features/conversation-tree/TreeViewTab.tsx, features/issue/IssuePage.tsx)",
  dashboard:
    "today's Dashboard tab, visible inside #issue-dashboard-panel (features/issue/IssuePage.tsx)",
  "delivery-list":
    "the historical Delivery page's List view and its two seeded PR rows (features/delivery/PRList.tsx), " +
    "selected only when the page dist emits a DeliveryPage entry",
  "delivery-timeline":
    "the historical Delivery timeline's heading and chart canvas, including ECharts " +
    "(features/delivery/Timeline.tsx), selected only when the page dist emits a DeliveryPage entry",
  editor:
    "the document editor, @legion/proof-editor and its stylesheet (features/doc/editor.ts), " +
    "and the document's transport, @legion/proof-editor/transport: yjs, @hocuspocus/provider " +
    "and the pending-edit store (features/doc/connection.ts)",
  "headless-markdown":
    "the headless Markdown renderer, @legion/proof-editor/headless, which every page warms at " +
    "boot (features/refs/markdown-engine.ts)",
  "issue-map":
    "the map of an issue tree, visible inside #issue-children-panel once its read has answered " +
    "(features/issue/ChildrenTab.tsx)",
  "issue-query-table":
    "the live issue table, which a standalone issue query draws inside a document " +
    "(features/doc/document-paragraphs.tsx, features/project/IssueQueryTable.tsx)",
  "issue-threads":
    "the issue's Threads tab, which the URL switch ?threads=1 turns on " +
    "(features/issue-threads/ThreadsTab.tsx, features/issue/IssuePage.tsx)",
  "markdown-worker":
    "the Markdown parse worker (features/refs/markdown-parse.worker.ts), which a body longer " +
    "than markdownWorkerThreshold is parsed in rather than on the page's own thread " +
    "(features/refs/markdown-engine.ts)",
  mermaid:
    "the Mermaid renderer's Web Worker (features/refs/mermaid-render.worker.ts), which a body " +
    "holding a fenced `mermaid` block starts (features/refs/mermaid-diagrams.ts)",
  "side-panel":
    "the command bar's side panel (features/going/panel/SidePanel.tsx), which a conversation's " +
    "page in the command bar's History loads as it opens, before the person continues the " +
    "conversation in the panel (features/going/history/HistoryPage.tsx)",
} as const;

export type LazyPiece = keyof typeof lazyPieces;
