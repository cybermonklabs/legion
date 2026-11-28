import { QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { keepPageSession } from "./api/agent-session";
import { adoptLiveBoot } from "./api/live-socket";
import { DispatchQueryClient, queryRetry, queryRetryDelay } from "./api/query-client";
import { App } from "./app";
import { holdBootWorkForTab } from "./features/evals/firstPaint";
import { evalsTabProject } from "./features/evals/firstPaintViews";
import { KeepNewIssuePage } from "./features/issue-page/new-page-parameter";
import {
  DeploymentResilience,
  installChunkFailureRecovery,
} from "./features/shell/DeploymentResilience";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import "./styles.css";

// Never two requests in flight for one read: an invalidation during a fetch fetches again once it
// settles; and a search that ran past the server's bound is sent again only when the reader asks,
// never on the focus below, a reconnect or a refresh of the live feed (`api/query-client.ts`).
const queryClient = new DispatchQueryClient({
  defaultOptions: {
    queries: {
      // Two quick retries for a transient failure, none for a 401, and the sign-in check's
      // EVENT_HEAD_UNAVAILABLE for as long as it lasts (`queryRetry`), each after the wait a
      // server refusing excess load asks for (`Retry-After`, `queryRetryDelay`), or 500 ms.
      retry: queryRetry,
      retryDelay: queryRetryDelay,
      // The live socket's event feed is the source of freshness; a stale query still gets
      // invalidated the moment a relevant event arrives. This just avoids an unconditional
      // refetch-on-mount for data the feed keeps current.
      refetchOnWindowFocus: true,
      staleTime: 30_000,
    },
  },
});

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

installChunkFailureRecovery();
// An agent's browser may name the session its writes are made as on the address it opens the
// dashboard at (`?session=`), which the first move inside the app leaves behind.
keepPageSession(window.location.search);
// The live socket the page's head opened for the Evals tab's first views, where it opened one
// (`api/live-boot.ts`), is the page's from here on, with every frame that has arrived on it, before
// anything subscribes: the tab's queries take the head's subscriptions over.
adoptLiveBoot(queryClient);
// On an address of the Evals tab, the boot work the shell asks for as it first commits (the
// headless Markdown renderer's chunks) waits until the tab has drawn every section: nothing on its
// first screen reads it, and its evaluation would hold the tab's first paint back.
if (evalsTabProject(window.location.pathname) !== null) holdBootWorkForTab();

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
