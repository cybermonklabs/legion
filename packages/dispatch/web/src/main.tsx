// First: an ES module's imports evaluate in order, and the schemas of @legion/contracts are made
// when their modules evaluate, so Zod must be jitless before any of them runs (zod-jitless.ts).
import "./zod-jitless";

import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { configureDesign } from "@legion/design/config";
import { foldAnchor, OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";
import { REQUEST_DEADLINE_MS } from "./api/client";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./api/query-client";
import { App } from "./app";
import { KeepNewIssuePage } from "./features/issue-page/new-page-parameter";
import { refPreviewCardContains, refPreviewOpenedIn } from "./features/refs/ref-preview-card";
import {
  DeploymentResilience,
  installChunkFailureRecovery,
} from "./features/shell/DeploymentResilience";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import { selectionBarKeys } from "./features/threads/quote-reply";
import { SEND_DEADLINE_MS } from "./features/writes/keyed-write";
import { observeBrowserTimings } from "./lib/browser-timings";
import { loadRum, readRumConfig } from "./lib/rum";
import "./styles.css";

configureDesign({
  actionBounds: { sendMs: SEND_DEADLINE_MS, requestMs: REQUEST_DEADLINE_MS },
  searchMaxLength: SEARCH_QUERY_MAX,
  hoverCard: { contains: refPreviewCardContains, openedIn: refPreviewOpenedIn },
  selectionKeys: selectionBarKeys,
  folds: { anchor: foldAnchor, hiddenAttribute: OUTLINE_HIDDEN_ATTR },
});

// Never two requests in flight for one read: an invalidation during a fetch fetches again once it
// settles; and a search that ran past the server's bound is sent again only when the reader asks,
// never on a window focus, a reconnect or a refresh of the live feed (`api/query-client.ts`).
const queryClient = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

installChunkFailureRecovery();

const rumConfig = readRumConfig(document.getElementById("dispatch-rum-config"));
if (rumConfig !== undefined) {
  observeBrowserTimings();
  loadRum(rumConfig);
}

createRoot(root).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <DeploymentResilience />
        <ErrorBoundary region="Dispatch">
          <KeepNewIssuePage>
            <App />
          </KeepNewIssuePage>
        </ErrorBoundary>
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>
);
