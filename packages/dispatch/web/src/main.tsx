// First: an ES module's imports evaluate in order, and the schemas of @legion/contracts are made
// when their modules evaluate, so Zod must be jitless before any of them runs (zod-jitless.ts).
import "./zod-jitless";

import { notifyManager, QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { oneTaskNotifications } from "./api/notify-scheduler";
import { exposeQueryActivity, TEST_HOOKS } from "./api/query-activity";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./api/query-client";
import { App } from "./app";
import { KeepNewIssuePage } from "./features/issue-page/new-page-parameter";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import {
  DeploymentResilience,
  installChunkFailureRecovery,
} from "./features/shell/DeploymentResilience";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import { observeBrowserTimings } from "./lib/browser-timings";
import { observeFirstLoadPresses } from "./lib/first-load";
import { observeResourceReads } from "./lib/read-observation";
import { loadRum, readRumConfig } from "./lib/rum";
import { preloadRoute, routeAt } from "./route-table";
import "./styles.css";

// TanStack Query tells each query's observers in a timer of its own, so each can force a React
// commit; telling them in one later task lets React batch the updates (`api/notify-scheduler.ts`).
const notifications = oneTaskNotifications();
notifyManager.setScheduler(notifications);

// Never two requests in flight for one read: an invalidation during a fetch fetches again once it
// settles; and a search that ran past the server's bound is sent again only when the reader asks,
// never on a window focus, a reconnect or a refresh of the live feed (`api/query-client.ts`).
const queryClient = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });

// The browser rows read when a load is done from the page's own activity
// (`expectQueriesSettled`, `e2e/traffic.ts`). Vite writes `TEST_HOOKS` in as `false` in every
// build but the test build (`DISPATCH_TEST_HOOKS=1`, `vite.config.ts`), which drops the branch.
if (TEST_HOOKS) {
  exposeQueryActivity(queryClient, notifications.queued);
}

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

installChunkFailureRecovery();

// The page at this address loads beside the sign-in read, after the chunk failure handler is in
// place, rather than once the shell first draws it: a page whose code the browser holds then draws
// in the shell's first render, with no loading view and no wait for React's retry throttle after
// one (`preloadRoute`, `route-table.tsx`). A page whose first screen draws Markdown starts the
// Markdown engine's load here too, so the engine downloads beside the page's own chunk and before
// its reads; a page that draws none downloads none of it. The shell starts it after a move inside
// the app (`app.tsx`).
const firstRoute = routeAt(window.location.pathname);
void preloadRoute(firstRoute);
if (firstRoute?.markdown) void warmMarkdownRenderer().catch(() => undefined);

// A first load's record is written whether or not RUM tracks, and starts at the press that
// opened its tab, so the page keeps its presses, and counts the answers its elements fetch,
// before it reads RUM's config.
observeFirstLoadPresses();
observeResourceReads();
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
