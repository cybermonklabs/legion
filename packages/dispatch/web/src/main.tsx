import "./zod-jitless";

import { notifyManager, QueryClientProvider } from "@tanstack/react-query";
import { lazy, StrictMode, Suspense } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { oneTaskNotifications } from "./api/notify-scheduler";
import { exposeQueryActivity, TEST_HOOKS } from "./api/query-activity";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./api/query-client";
import { installScopedReadTrace } from "./api/scoped-read-trace";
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

const notifications = oneTaskNotifications();
notifyManager.setScheduler(notifications);

const queryClient = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });

if (TEST_HOOKS) {
  exposeQueryActivity(queryClient, notifications.queued);
  installScopedReadTrace(queryClient);
}

const ScopedReadDiagnosticPage = lazy(() =>
  import("./api/scoped-read-diagnostic").then((diagnostic) => {
    diagnostic.installScopedReadDiagnostic(queryClient);
    return { default: diagnostic.default };
  })
);

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

installChunkFailureRecovery();

const firstRoute = routeAt(window.location.pathname);
void preloadRoute(firstRoute);
if (firstRoute?.markdown) void warmMarkdownRenderer().catch(() => undefined);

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
      {TEST_HOOKS && new URLSearchParams(location.search).has("i7396-scoped-observers") ? (
        <Suspense fallback={null}>
          <ScopedReadDiagnosticPage />
        </Suspense>
      ) : (
        <BrowserRouter>
          <DeploymentResilience />
          <ErrorBoundary region="Dispatch">
            <KeepNewIssuePage>
              <App />
            </KeepNewIssuePage>
          </ErrorBoundary>
        </BrowserRouter>
      )}
    </QueryClientProvider>
  </StrictMode>
);
