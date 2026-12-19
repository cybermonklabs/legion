// First: an ES module's imports evaluate in order, and the schemas of @legion/contracts are made
// when their modules evaluate, so Zod must be jitless before any of them runs (zod-jitless.ts).
import "./zod-jitless";

import { notifyManager, QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { oneTaskNotifications } from "./api/notify-scheduler";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./api/query-client";
import { App, preloadRouteChunk } from "./app";
import { KeepNewIssuePage } from "./features/issue-page/new-page-parameter";
import {
  DeploymentResilience,
  installChunkFailureRecovery,
} from "./features/shell/DeploymentResilience";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import { observeBrowserTimings } from "./lib/browser-timings";
import { loadRum, readRumConfig } from "./lib/rum";
import { preloadRouteAt } from "./route-table";
import "./styles.css";

// TanStack Query tells each query's observers in a timer of its own, so each can force a React
// commit; telling them in one later task lets React batch the updates (`api/notify-scheduler.ts`).
notifyManager.setScheduler(oneTaskNotifications());

// Never two requests in flight for one read: an invalidation during a fetch fetches again once it
// settles; and a search that ran past the server's bound is sent again only when the reader asks,
// never on a window focus, a reconnect or a refresh of the live feed (`api/query-client.ts`).
const queryClient = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

installChunkFailureRecovery();

// The chunk this address needs, started here rather than after the landing read answers: the
// download then overlaps that read's round trip, and the page's own reads follow the landing's
// answer instead of waiting on a chunk as well (`app.tsx`, `preloadRouteChunk`). It is started
// after the recovery above, so a chunk that fails to come down is reported as any other is. It
// starts the three held routes' chunks (`HELD_ROUTE_COMPONENTS`) and the chunks that page draws
// with; the page at this address, held or not, also loads through `preloadRouteAt`
// (`route-table.tsx`), beside the sign-in read, so a page whose code the browser holds draws in the
// shell's first render.
preloadRouteChunk(window.location.pathname);
void preloadRouteAt(window.location.pathname);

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
