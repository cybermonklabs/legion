import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { focusManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import {
  type ServedListViews,
  installFakeLiveSockets,
  serveListViews,
} from "../../__tests__/live-socket-harness";
import { api } from "../../__tests__/shared-api";
import { isRetryableQueryError } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { liveSocketFor } from "../../api/live-socket";
import { DispatchQueryClient, queryRetryDelay } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { useCredentialRequestsView } from "../credentials/pending";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { Inbox } from "./Inbox";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A Dispatch with no secrets broker answers the credential requests' view with `pending: null`,
// an answer that holds until the server restarts with a broker configured (it reads its broker
// setting at boot), which the view's resume on the next socket then says. The QueryClient here is
// main.tsx's own. Nothing reads the route the view replaces (`GET /api/v1/credential-requests`):
// a read of it is held open, so one would leave the list loading and the empty state off the
// screen.
let views: ServedListViews;
let whoAmI: Mock<typeof api.whoAmI>;
let getCredentialPending: Mock<typeof api.getCredentialPending>;
let getCredentialCapabilities: Mock<typeof api.getCredentialCapabilities>;
beforeEach(() => {
  window.localStorage.clear();
  views = serveListViews();
  views.credentials.serve(null);
  whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  getCredentialPending = spyOn(api, "getCredentialPending").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  // A listed request names what the broker can still do; this Dispatch has none, so it offers
  // the machine-code page to nobody.
  getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
});
afterEach(() => {
  views.restore();
  whoAmI.mockRestore();
  getCredentialPending.mockRestore();
  getCredentialCapabilities.mockRestore();
  focusManager.setFocused(undefined);
});

function productionQueryClient(): QueryClient {
  return new DispatchQueryClient({
    defaultOptions: {
      queries: {
        refetchOnWindowFocus: true,
        retry: (failureCount, error) => failureCount < 2 && isRetryableQueryError(error),
        retryDelay: queryRetryDelay,
        staleTime: 30_000,
      },
    },
  });
}

function shell(queryClient: QueryClient, children: ReactNode) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
}

/** Records every DOM change after which "Nothing needs you" is no longer on the page. */
function watchEmptyState(): { blinks: number; stop: () => void } {
  const record = { blinks: 0, stop: () => observer.disconnect() };
  const observer = new MutationObserver(() => {
    if (screen.queryByText("Nothing needs you") === null) record.blinks += 1;
  });
  observer.observe(document.body, { characterData: true, childList: true, subtree: true });
  return record;
}

test("a Dispatch with no broker is asked once per load, even when that answer beats the inbox list", async () => {
  views.inbox.hold();
  const queryClient = productionQueryClient();
  const view = render(shell(queryClient, <Inbox />));
  try {
    await waitFor(() => expect(views.credentials.frames()).toBe(1));
    await act(async () => {
      await Promise.resolve();
    });
    await views.inbox.release();
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
    expect(screen.queryByText("Couldn't load credential requests.")).not.toBeInTheDocument();
    expect(views.credentials.subscribes()).toHaveLength(1);
    expect(getCredentialPending).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
  }
});

test("with no broker, a focus, a stream refresh and a return to the Inbox neither ask again nor hide the empty state", async () => {
  const queryClient = productionQueryClient();
  const view = render(shell(queryClient, <Inbox />));
  try {
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
    const watch = watchEmptyState();

    act(() => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => refreshQueries(queryClient));
    await act(async () => {
      await Promise.resolve();
    });
    watch.stop();
    expect(watch.blinks).toBe(0);

    // Leaving the Inbox and coming back mounts a new reader of the same answer.
    view.rerender(shell(queryClient, null));
    view.rerender(shell(queryClient, <Inbox />));
    expect(screen.getByText("Nothing needs you")).toBeTruthy();
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.getByText("Nothing needs you")).toBeTruthy();
    expect(views.credentials.subscribes()).toHaveLength(1);
    expect(getCredentialPending).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
  }
});

/** The shell's two holds the case needs: the event feed, and the credential requests' view. */
function Shell(): null {
  useEventFeed();
  useCredentialRequestsView();
  return null;
}

test("with no broker, a restart that brings one lists its requests from the view's resume, and a focus asks nothing", async () => {
  const queryClient = productionQueryClient();
  const view = render(
    shell(
      queryClient,
      <>
        <Shell />
        <Inbox />
      </>
    )
  );
  try {
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();

    act(() => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(views.credentials.subscribes()).toHaveLength(1);

    // Dispatch restarted with a broker configured, which lists a request: the socket closes
    // (1012), the page's next one opens, and the view's resume there is answered with the list.
    views.credentials.serve([
      {
        approve_url: "https://secrets.example.com/approve/record-1",
        dispatch_scopes: null,
        identifiers: ["DEMO_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-1",
        requested_at: new Date().toISOString(),
        session: { enrollment: null, request: null },
      },
    ]);
    act(() => views.sockets.latest().restart());
    await waitFor(() => expect(views.sockets.sockets).toHaveLength(2));
    expect(await screen.findByRole("link", { name: /Secret request.*DEMO_API_KEY/s })).toBeTruthy();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
    const [, resumed] = views.credentials.subscribes();
    expect(resumed?.resume, "the view's own resume, not a new subscribe").toBeDefined();
    expect(getCredentialPending).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
  }
});
