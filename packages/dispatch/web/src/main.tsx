import { QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./api/query-client";
import { App } from "./app";
// The document construction counters only tests read (`features/doc/document-counters.ts`),
// published on every page so a page that never loads a document reads 0, not a missing count.
import "./features/doc/document-counters";
import { KeepNewIssuePage } from "./features/issue-page/new-page-parameter";
import {
  DeploymentResilience,
  installChunkFailureRecovery,
} from "./features/shell/DeploymentResilience";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import "./styles.css";

// Never two requests in flight for one read: an invalidation during a fetch fetches again once it
// settles; and a search that ran past the server's bound is sent again only when the reader asks,
// never on a window focus, a reconnect or a refresh of the live feed (`api/query-client.ts`).
const queryClient = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

installChunkFailureRecovery();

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
