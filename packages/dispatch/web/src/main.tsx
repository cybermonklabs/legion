import { QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { keepPageSession } from "./api/agent-session";
import { adoptLiveBoot } from "./api/live-socket";
import { DispatchQueryClient, queryRetry, queryRetryDelay } from "./api/query-client";
import { App, preloadProjectPage } from "./app";
import { holdBootWorkForTab } from "./features/evals/firstPaint";
import { evalsTabProject } from "./features/evals/firstPaintViews";
import { KeepNewIssuePage } from "./features/issue-page/new-page-parameter";
import {
  DeploymentResilience,
  installChunkFailureRecovery,
} from "./features/shell/DeploymentResilience";
import { ErrorBoundary } from "./features/shell/ErrorBoundary";
import { holdLaterShellReads } from "./features/shell/later-work";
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
// On an address of a project's Evals tab, the page's code starts loading now, beside the sign-in
// check, so the tab's route draws the page in the shell's first render rather than a fallback for
// it (`features/shell/preloadable.ts`).
const onEvalsTab = evalsTabProject(window.location.pathname) !== null;
if (onEvalsTab) preloadProjectPage();
// An agent's browser may name the session its writes are made as on the address it opens the
// dashboard at (`?session=`), which the first move inside the app leaves behind.
keepPageSession(window.location.search);
// The live socket the page's head opened for the Evals tab's first views, where it opened one
// (`api/live-boot.ts`), is the page's from here on, with every frame that has arrived on it, before
// anything subscribes: the tab's queries take the head's subscriptions over.
adoptLiveBoot(queryClient);
// On an address of the Evals tab, the boot work the shell asks for as it first commits waits for
// the tab: the headless Markdown renderer's chunks until the tab has drawn every section, and the
// shell's later parts and reads (`features/shell/later-work.ts`) until its first screen has
// painted. Nothing on the tab's first screen reads any of it, and its work on the main thread
// would hold the tab's first paint back.
if (onEvalsTab) {
  holdBootWorkForTab();
  holdLaterShellReads(queryClient);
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
