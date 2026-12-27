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
  compose:
    "New Message's form (features/inbox/ComposeDialogBody.tsx), which the Inbox fetches at the " +
    "reader's first act on it and the dialog that New message opens shows " +
    "(features/inbox/ComposeDialog.tsx)",
  dashboard:
    "today's Dashboard tab, visible inside #issue-dashboard-panel (features/issue/IssuePage.tsx)",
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
  "markdown-worker":
    "the Markdown parse worker (features/refs/markdown-parse.worker.ts), which a body longer " +
    "than markdownWorkerThreshold is parsed in rather than on the page's own thread " +
    "(features/refs/markdown-engine.ts)",
  mermaid:
    "the Mermaid renderer's Web Worker (features/refs/mermaid-render.worker.ts), which a body " +
    "holding a fenced `mermaid` block starts (features/refs/mermaid-diagrams.ts)",
  "pr-list":
    "the historical delivery list (features/delivery/PRList.tsx), which a build retaining " +
    "Delivery opens when the reader switches from Timeline to List, whether statically or " +
    "lazily imported (features/delivery/DeliveryPage.tsx)",
} as const;

export type LazyPiece = keyof typeof lazyPieces;

export function lazyPiecesFor(historicalDelivery: boolean): readonly LazyPiece[] {
  return (Object.keys(lazyPieces) as LazyPiece[]).filter(
    (piece) => piece !== "pr-list" || historicalDelivery
  );
}
