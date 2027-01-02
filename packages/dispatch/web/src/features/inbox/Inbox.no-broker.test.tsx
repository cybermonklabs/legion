import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { CredentialPendingResponse } from "@legion/contracts";
import { focusManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { api, isRetryableQueryError } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { liveSocketFor } from "../../api/live-socket";
import { DispatchQueryClient, queryRetryDelay } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { Inbox } from "./Inbox";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const never = () => Promise.withResolvers<never>().promise;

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
  getCredentialPending = spyOn(api, "getCredentialPending")
    .mockResolvedValueOnce(null)
    .mockImplementation(never);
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

function watchEmptyState(): { blinks: number; stop: () => void } {
  const record = { blinks: 0, stop: () => observer.disconnect() };
  const observer = new MutationObserver(() => {
    if (screen.queryByText("Nothing is waiting on you") === null) record.blinks += 1;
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
    await act(async () => {
      await Promise.resolve();
    });
    inbox.resolve([]);
    expect(await screen.findByText("Nothing is waiting on you")).toBeTruthy();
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
    expect(await screen.findByText("Nothing is waiting on you")).toBeTruthy();
    const watch = watchEmptyState();

    act(() => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    await act(async () => {
      await Promise.resolve();
    });
    act(() => refreshQueries(queryClient));
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    await act(async () => {
      await Promise.resolve();
    });
    watch.stop();
    expect(watch.blinks).toBe(0);

    view.rerender(shell(queryClient, null));
    view.rerender(shell(queryClient, <Inbox />));
    expect(screen.getByText("Nothing is waiting on you")).toBeTruthy();
    await act(async () => {
      await Promise.resolve();
    });
    expect(screen.getByText("Nothing is waiting on you")).toBeTruthy();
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
  const relisted = Promise.withResolvers<CredentialPendingResponse>();
  getCredentialPending.mockReturnValueOnce(relisted.promise);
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
    expect(await screen.findByText("Nothing is waiting on you")).toBeTruthy();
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
    await waitFor(() => expect(getCredentialPending).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(getInbox).toHaveBeenCalledTimes(2));
    await act(async () => {
      await Promise.resolve();
    });
    watch.stop();
    expect(watch.blinks).toBe(0);
    expect(getCredentialPending).toHaveBeenCalledTimes(2);

    await act(async () => {
      relisted.resolve({
        pending: [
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
      });
    });
    expect(await screen.findByRole("link", { name: /Secret request.*DEMO_API_KEY/s })).toBeTruthy();
    expect(screen.queryByText("Nothing is waiting on you")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
  }
});
