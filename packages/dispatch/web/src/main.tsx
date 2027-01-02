import "./dp-probe";
import "./first-route";
import "./features/shell/hear-keys-first";

import { notifyManager, QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { BackgroundBudget } from "./api/background-budget";
import { oneTaskNotifications } from "./api/notify-scheduler";
import { exposeQueryActivity, TEST_HOOKS } from "./api/query-activity";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./api/query-client";
import { limitBackgroundReads } from "./api/read-purpose";
import { App } from "./app";
import { KeepIssueParameter, KeepNewIssuePage } from "./features/issue-page/new-page-parameter";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { CONVERSATION_TODAY, THREADS_TAB } from "./features/refs/page-routes";
import {
  DeploymentResilience,
  installChunkFailureRecovery,
} from "./features/shell/DeploymentResilience";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import { observeBrowserTimings } from "./lib/browser-timings";
import { observeFirstLoadPresses } from "./lib/first-load";
import { observeResourceReads } from "./lib/read-observation";
import { loadRum, readRumConfig } from "./lib/rum";
import { routeAt } from "./route-loaders";
import "./styles.css";

const notifications = oneTaskNotifications();
notifyManager.setScheduler(notifications);

limitBackgroundReads(new BackgroundBudget());

const queryClient = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });

if (TEST_HOOKS) {
  exposeQueryActivity(queryClient, notifications.queued);
}

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

installChunkFailureRecovery();

if (routeAt(window.location.pathname)?.markdown) void warmMarkdownRenderer().catch(() => undefined);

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
            <KeepIssueParameter {...THREADS_TAB}>
              <KeepIssueParameter {...CONVERSATION_TODAY}>
                <App />
              </KeepIssueParameter>
            </KeepIssueParameter>
          </KeepNewIssuePage>
        </ErrorBoundary>
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>
);
