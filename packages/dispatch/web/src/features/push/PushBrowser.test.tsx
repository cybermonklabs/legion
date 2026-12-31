import { expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { ApiError, api, createApiClient } from "../../api/client";
import { myInboxCountQuery } from "../../api/queries";
import type { InboxRow } from "../../api/types";
import { renderApp } from "../../app-sign-out-fixture";
import { pushDeviceQuery } from "./browser-push";
import { PushBrowser } from "./PushBrowser";

for (const signedIn of [true, false]) {
  test(`the moved page closes local notifications without reading the Inbox (signed in: ${signedIn})`, async () => {
    const close = mock(() => {});
    const getRegistration = mock(async () => ({ getNotifications: async () => [{ close }] }));
    const original = Object.getOwnPropertyDescriptor(navigator, "serviceWorker");
    Object.defineProperty(navigator, "serviceWorker", {
      configurable: true,
      value: { getRegistration },
    });
    const redirect = { former: true, origins: ["https://dispatch.example.test"] };
    const app = renderApp({
      whoAmI: async () => {
        if (!signedIn)
          throw new ApiError(401, { code: "AUTH_REQUIRED", error: "Sign in", ...redirect });
        return { event_head: "0", kind: "user", login: "alice", ...redirect };
      },
    });
    try {
      await screen.findByText("Dispatch moved");
      await waitFor(() => expect(close).toHaveBeenCalledTimes(1));
      expect(getRegistration).toHaveBeenCalledWith("/");
      expect(api.getInbox).not.toHaveBeenCalled();
    } finally {
      app.teardown();
      if (original) Object.defineProperty(navigator, "serviceWorker", original);
      else Reflect.deleteProperty(navigator, "serviceWorker");
    }
  });
}

test("a count that stays at one still closes the ask that stopped waiting", async () => {
  const first = { id: "first", waiting_on: "human", waiting_on_person: "alice" } as InboxRow;
  const second = { ...first, id: "second" };
  const closeFirst = mock(() => {});
  const closeSecond = mock(() => {});
  const notifications = [{ tag: "ask-first", close: closeFirst }];
  const registration = {
    getNotifications: async () => notifications.slice(),
  } as unknown as ServiceWorkerRegistration;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const device = pushDeviceQuery("alice").queryKey;
  const count = myInboxCountQuery().queryKey;
  const waitingOne = { asks_waiting: 1, by_type: {}, needs_you: 1, threads_unread: 0 };
  client.setQueryData(device, { registration, on: false, subscription: null });
  client.setQueryData(count, waitingOne, { updatedAt: 1 });
  const inbox = spyOn(api, "getInbox").mockResolvedValue([first]);
  const view = render(
    <QueryClientProvider client={client}>
      <PushBrowser login="alice" />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(inbox).toHaveBeenCalledTimes(1));
    expect(closeFirst).not.toHaveBeenCalled();
    notifications.push({ tag: "ask-second", close: closeSecond });
    inbox.mockResolvedValue([second]);
    await act(async () => {
      client.setQueryData(count, waitingOne, { updatedAt: 2 });
    });
    await waitFor(() => expect(closeFirst).toHaveBeenCalledTimes(1));
    expect(closeSecond).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    inbox.mockRestore();
    client.clear();
  }
});

test("an Inbox read cannot close a notification shown after that read started", async () => {
  const closeOld = mock(() => {});
  const closeNew = mock(() => {});
  const old = { tag: "ask-repeat", data: { as_of: "2026-01-01T00:00:00.000Z" }, close: closeOld };
  const fresh = { ...old, data: { as_of: "2026-01-01T00:00:02.000Z" }, close: closeNew };
  const read = mock(async () => [old]);
  const registration = { getNotifications: read } as unknown as ServiceWorkerRegistration;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(pushDeviceQuery("alice").queryKey, {
    registration,
    on: false,
    subscription: null,
  });
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 0,
    by_type: {},
    needs_you: 0,
    threads_unread: 0,
  });
  const answer = Promise.withResolvers<InboxRow[]>();
  const inbox = spyOn(api, "getInbox").mockImplementation(() => answer.promise);
  const view = render(
    <QueryClientProvider client={client}>
      <PushBrowser login="alice" />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(inbox).toHaveBeenCalledTimes(1));
    read.mockResolvedValue([fresh]);
    await act(async () => {
      answer.resolve([]);
    });
    expect(read).toHaveBeenCalledTimes(2);
    expect(closeOld).not.toHaveBeenCalled();
    expect(closeNew).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    inbox.mockRestore();
    client.clear();
  }
});

test("the notification of an ask far down a long Inbox stays while the ask waits on the reader", async () => {
  const closeWaiting = mock(() => {});
  const closeAnswered = mock(() => {});
  const registration = {
    getNotifications: async () => [
      { close: closeWaiting, tag: "ask-229" },
      { close: closeAnswered, tag: "ask-gone" },
    ],
  } as unknown as ServiceWorkerRegistration;
  const items = Array.from({ length: 230 }, (_, index) => [
    { ask: { id: String(index), waiting_on: "human", waiting_on_person: "alice" }, kind: "ask" },
    { kind: "thread", thread: { id: `thread-${index}` } },
  ]).flat();
  const paths: string[] = [];
  const served = createApiClient(async (input) => {
    paths.push(input.toString());
    return Response.json({ items }, { headers: { "Dispatch-As-Of": "2026-12-30T10:00:00Z" } });
  });
  const inbox = spyOn(api, "getInbox").mockImplementation(() => served.getInbox());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(pushDeviceQuery("alice").queryKey, {
    on: false,
    registration,
    subscription: null,
  });
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 230,
    by_type: {},
    needs_you: 460,
    threads_unread: 230,
  });
  const view = render(
    <QueryClientProvider client={client}>
      <PushBrowser login="alice" />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(closeAnswered).toHaveBeenCalledTimes(1));
    expect(closeWaiting).not.toHaveBeenCalled();
    expect(paths).toEqual(["/api/v2/me/inbox"]);
  } finally {
    view.unmount();
    inbox.mockRestore();
    client.clear();
  }
});
