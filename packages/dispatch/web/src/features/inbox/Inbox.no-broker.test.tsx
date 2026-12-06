import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { focusManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { answerRequests } from "../../__tests__/network";
import { api, isRetryableQueryError } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { liveSocketFor } from "../../api/live-socket";
import type { Result } from "../../api/paths";
import { DispatchQueryClient, queryRetryDelay } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { Inbox } from "./Inbox";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A Dispatch with no secrets broker refuses the credential-request list `404 FEATURE_OFF`, an
// answer that holds until the page reloads or the event feed has a gap (the server reads its
// broker setting at boot), and which the client reads as `null`: no broker, not a failure. The
// QueryClient here is main.tsx's own. Every credential-list request after the ones a test queues
// is held open, so a refetch, had one started, would leave the list loading and the empty state
// off the screen.
const never = () => Promise.withResolvers<never>().promise;

/** What a Dispatch with no secrets broker answers on every credential route. */
function noBroker(): Response {
  return Response.json(
    { code: "FEATURE_OFF", error: "agent-secrets is not configured on this Dispatch" },
    { status: 404 }
  );
}

/** What `GET /api/v2/credential-requests` answers, one entry per request in order; a request
 *  past the last is held open. */
let credentialAnswers: (() => Response | Promise<Response>)[];

let whoAmI: Mock<typeof api.whoAmI>;
let getInbox: Mock<typeof api.getInbox>;
let getCredentialPending: Mock<typeof api.getCredentialPending>;
let getCredentialCapabilities: Mock<typeof api.getCredentialCapabilities>;
beforeEach(() => {
  window.localStorage.clear();
  whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  credentialAnswers = [noBroker];
  answerRequests(
    http.get("/api/v2/credential-requests", () => (credentialAnswers.shift() ?? never)())
  );
  // Counted, not answered: the client's own read goes to the route above.
  getCredentialPending = spyOn(api, "getCredentialPending");
  // A listed request names what the broker can still do; this Dispatch has none, so it offers
  // the machine-code page to nobody.
  getCredentialCapabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
});
afterEach(() => {
  whoAmI.mockRestore();
  getInbox.mockRestore();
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
  const inbox = Promise.withResolvers<[]>();
  getInbox.mockReturnValue(inbox.promise);
  const view = render(shell(productionQueryClient(), <Inbox />));
  try {
    await waitFor(() => expect(getCredentialPending).toHaveBeenCalledTimes(1));
    // The client reads the refusal as no broker rather than as a failure.
    expect(await getCredentialPending.mock.results[0]?.value).toBeNull();
    await act(async () => {
      await Promise.resolve();
    });
    inbox.resolve([]);
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
    expect(screen.queryByText("Couldn't load credential requests.")).not.toBeInTheDocument();
    expect(getCredentialPending).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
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
    // The refresh refetches the inbox list; once that has landed, any credential refetch it
    // started would already be on the wire.
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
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
    expect(getCredentialPending).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

function EventFeed(): null {
  useEventFeed();
  return null;
}

test("with no broker, a gap in the event feed asks the list again once, and a focus does not", async () => {
  const sockets = installFakeLiveSockets();
  // The server restarted with a broker: the second answer lists a request, and is held until the
  // whole-cache refresh the gap starts has run.
  const relisted = Promise.withResolvers<Result<"/api/v2/credential-requests", "get">>();
  credentialAnswers.push(async () => Response.json(await relisted.promise));
  const queryClient = productionQueryClient();
  const view = render(
    shell(
      queryClient,
      <>
        <EventFeed />
        <Inbox />
      </>
    )
  );
  try {
    expect(await screen.findByText("Nothing needs you")).toBeTruthy();
    act(() => sockets.latest().open());

    act(() => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(getCredentialPending).toHaveBeenCalledTimes(1);

    const watch = watchEmptyState();
    // Dispatch restarted: the socket closes (1012), the page's next one opens within the first
    // attempt's spread, and once Dispatch starts the feed on it, saying its replay does not cover
    // the gap, the page refreshes for the gap.
    act(() => sockets.latest().restart());
    await waitFor(() => expect(sockets.sockets).toHaveLength(2));
    act(() => sockets.latest().open());
    act(() => {
      const socket = sockets.latest();
      socket.receive({
        type: "events_start",
        sub: socket.subscribed("events").sub,
        since: "0",
        replay_complete: false,
      });
    });
    // The gap's refresh goes through the scheduler, which fetches a read at most once a second
    // (`api/query-refresh.ts`), and the page loaded the Inbox well under a second ago; each wait
    // gives that interval room.
    await waitFor(() => expect(getCredentialPending).toHaveBeenCalledTimes(2));
    // The gap's whole-cache refresh refetches the inbox list; the held answer is not asked a
    // third time, and nothing blinks while the second call is out.
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    await act(async () => {
      await Promise.resolve();
    });
    watch.stop();
    expect(watch.blinks).toBe(0);
    expect(getCredentialPending).toHaveBeenCalledTimes(2);

    await act(async () => {
      relisted.resolve({
        items: [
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
        ],
        limit: 50,
        offset: 0,
        total: 1,
      });
    });
    expect(await screen.findByRole("link", { name: /Secret request.*DEMO_API_KEY/s })).toBeTruthy();
    expect(screen.queryByText("Nothing needs you")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
  }
});
