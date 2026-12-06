import { QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router-dom";

import { keepPageSession } from "./api/agent-session";
import { adoptLiveBoot } from "./api/live-socket";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "./api/query-client";
import { App, preloadProjectPage } from "./app";
import { holdBootWorkForTab, holdTabFrames } from "./features/evals/firstPaint";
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
// never on a window focus, a reconnect or a refresh of the live feed (`api/query-client.ts`).
const queryClient = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });

const root = document.getElementById("root");
if (root === null) {
  throw new Error("Dispatch could not find its root element.");
}

installChunkFailureRecovery();
// On an address of a project's Evals tab, the page's code starts loading now, beside the sign-in
// check, so the tab's route draws the page in the shell's first render rather than a fallback for
// it (`features/shell/preloadable.ts`).
const tabProject = evalsTabProject(window.location.pathname);
if (tabProject !== null) preloadProjectPage();
// An agent's browser may name the session its writes are made as on the address it opens the
// dashboard at (`?session=`), which the first move inside the app leaves behind.
keepPageSession(window.location.search);
// On an address of the Evals tab, the boot work the shell asks for as it first commits waits for
// the tab: the headless Markdown renderer's chunks until the tab has drawn every section, and the
// shell's later parts and reads (`features/shell/later-work.ts`) until its first screen has
// painted. Nothing on the tab's first screen reads any of it, and its work on the main thread
// would hold the tab's first paint back. The page's live socket keeps the Legion and experiment
// evals views' frames unread for the same time (`holdTabFrames`), so it holds them before it takes
// the head's socket over, whose frames are read as it does.
if (tabProject !== null) {
  holdBootWorkForTab();
  holdTabFrames(queryClient, tabProject);
}
// The live socket the page's head opened for the Evals tab's first views, where it opened one
// (`api/live-boot.ts`), is the page's from here on, with every frame that has arrived on it, before
// anything subscribes: the tab's queries take the head's subscriptions over.
adoptLiveBoot(queryClient);
if (tabProject !== null) holdLaterShellReads(queryClient);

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
