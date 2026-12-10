// First: an ES module's imports evaluate in order, and the schemas of @legion/contracts are made
// when their modules evaluate, so Zod must be jitless before any of them runs (zod-jitless.ts).
import "./zod-jitless";

import { QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./api/query-client";
import { App } from "./app";
import { probeSharedDraftGuard } from "./features/conversation/shared-draft-guard";
import { KeepNewIssuePage } from "./features/issue-page/new-page-parameter";
import {
  DeploymentResilience,
  installChunkFailureRecovery,
} from "./features/shell/DeploymentResilience";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import { observeBrowserTimings } from "./lib/browser-timings";
import { loadRum, readRumConfig } from "./lib/rum";
import "./styles.css";

// Never two requests in flight for one read: an invalidation during a fetch fetches again once it
// settles; and a search that ran past the server's bound is sent again only when the reader asks,
// never on a window focus, a reconnect or a refresh of the live feed (`api/query-client.ts`).
const queryClient = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

// Before any box is drawn: whether this browser ends a box's run of typing at a write of another
// box, which decides whether boxes showing one ask's draft run the guard (`shared-draft-guard.ts`).
probeSharedDraftGuard();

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
