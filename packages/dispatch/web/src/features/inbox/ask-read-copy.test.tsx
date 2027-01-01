import { afterEach, beforeAll, beforeEach, expect, type Mock, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import type { Ask, AskRead } from "../../api/types";
import { ConversationPin } from "../issue-threads/ThreadActions";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AskCard } from "./AskCard";
import { installAskCardApiMocks, openAsk, thread } from "./ask-card-fixture";
import { askReadPending, HeldAskContext, offerAskRead, useAskReadLanding } from "./ask-read-copy";
import { useAskWrites } from "./ask-writes";
import { useAskSubmitGuard } from "./second-press";

installAskCardApiMocks();
pressEachControlAtItsOwnPlace();
beforeAll(warmMarkdownRenderer);

const KEY = askThreadQuery("ask-1").queryKey;

function newClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
}

function readOf(ask: Ask): AskRead {
  return thread(ask, []);
}

function fetchRead(client: QueryClient, answer: () => Promise<AskRead>) {
  return client.fetchQuery({ ...askThreadQuery("ask-1"), queryFn: answer });
}

let sent: WriteRequest[] = [];
let send: Mock<typeof api.send>;

beforeEach(() => {
  sent = [];
  send = spyOn(api, "send").mockImplementation(((request: WriteRequest) => {
    sent.push(request);
    return new Promise(() => {});
  }) as typeof api.send);
});

afterEach(() => {
  send.mockRestore();
});

test("a listed question answers the pane's read until its own read lands, and the read is still made", async () => {
  const client = newClient();
  const listed = readOf(openAsk());
  offerAskRead(client, listed, 10);
  expect(client.getQueryData(KEY)).toEqual(listed);
  expect(askReadPending(client, "ask-1")).toBe(true);
  expect(client.getQueryState(KEY)?.isInvalidated).toBe(true);
  const own = readOf(openAsk());
  await fetchRead(client, async () => own);
  expect(client.getQueryData(KEY)).toEqual(own);
  expect(askReadPending(client, "ask-1")).toBe(false);
});

test("an older list never replaces a newer read or a newer list", async () => {
  const client = newClient();
  const read = readOf(openAsk({ question: "The pane's own read." }));
  client.setQueryData(KEY, read);
  offerAskRead(client, readOf(openAsk({ question: "An older list." })), 10);
  expect(client.getQueryData(KEY)).toEqual(read);
  expect(askReadPending(client, "ask-1")).toBe(false);

  const fresh = newClient();
  const newer = readOf(openAsk({ question: "The newer list." }));
  offerAskRead(fresh, newer, 20);
  offerAskRead(fresh, readOf(openAsk({ question: "The older list." })), 10);
  expect(fresh.getQueryData(KEY)).toEqual(newer);
  const newest = readOf(openAsk({ question: "The newest list." }));
  offerAskRead(fresh, newest, 30);
  expect(fresh.getQueryData(KEY)).toEqual(newest);
  expect(askReadPending(fresh, "ask-1")).toBe(true);
});

test("a read that brings another version counts one changed landing, and the same version none", async () => {
  const client = newClient();
  const landing = renderHook(() => useAskReadLanding(client, "ask-1"));
  offerAskRead(client, readOf(openAsk()), 10);
  await act(() => fetchRead(client, async () => readOf(openAsk())));
  expect(landing.result.current).toBe(0);
  landing.unmount();
  const changed = newClient();
  const changedLanding = renderHook(() => useAskReadLanding(changed, "ask-1"));
  offerAskRead(changed, readOf(openAsk()), 10);
  await act(() =>
    fetchRead(changed, async () => readOf(openAsk({ options: [{ label: "Hold" }] })))
  );
  expect(changedLanding.result.current).toBe(1);
  changedLanding.unmount();
});

test("a read refused with 404 takes the copy away, so the pane shows its failed read", async () => {
  const client = newClient();
  offerAskRead(client, readOf(openAsk()), 10);
  await fetchRead(client, () => Promise.reject(new ApiError(404, { error: "gone" }))).catch(
    () => undefined
  );
  expect(client.getQueryData(KEY)).toBeUndefined();
  expect(client.getQueryState(KEY)?.status).toBe("error");
  expect(askReadPending(client, "ask-1")).toBe(false);
});

test("a patch of the copy does not end the wait, and the lookup's own read does", () => {
  const client = newClient();
  offerAskRead(client, readOf(openAsk()), 10);
  client.setQueryData(KEY, readOf(openAsk({ question: "Patched." })));
  expect(askReadPending(client, "ask-1")).toBe(true);
  const looked = readOf(openAsk({ question: "Looked up." }));
  offerAskRead(client, looked);
  expect(client.getQueryData(KEY)).toEqual(looked);
  expect(askReadPending(client, "ask-1")).toBe(false);
});

function withClient(client: QueryClient, held?: string) {
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <HeldAskContext value={held}>{children}</HeldAskContext>
    </QueryClientProvider>
  );
}

test("the ask's submit guard runs nothing while the read is pending, and does not stay shut", async () => {
  const client = newClient();
  offerAskRead(client, readOf(openAsk()), 10);
  const guard = renderHook(() => useAskSubmitGuard("ask-1"), { wrapper: withClient(client) });
  const sendNow = mock(() => {});
  expect(guard.result.current.guard(sendNow)).toBe(false);
  guard.result.current.press(sendNow);
  expect(sendNow).not.toHaveBeenCalled();
  await act(() => fetchRead(client, async () => readOf(openAsk())));
  expect(guard.result.current.guard(sendNow)).toBe(true);
  expect(sendNow).toHaveBeenCalledTimes(1);
  guard.unmount();
});

test("a keyed write drawn in a card whose read is pending sends nothing, and the same write elsewhere sends", async () => {
  const client = newClient();
  offerAskRead(client, readOf(openAsk()), 10);
  const write = mock(() => new Promise<null>(() => {}));
  const options = { label: () => "a write", method: "POST" as const, write };
  const inCard = renderHook(() => useKeyedWrite<null, string>(options), {
    wrapper: withClient(client, "ask-1"),
  });
  act(() => {
    inCard.result.current.mutate("held");
    inCard.result.current.anew("held", null);
    inCard.result.current.retry();
  });
  expect(write).not.toHaveBeenCalled();
  const outside = renderHook(() => useKeyedWrite<null, string>(options), {
    wrapper: withClient(client),
  });
  act(() => outside.result.current.mutate("sent"));
  await waitFor(() => expect(write).toHaveBeenCalledTimes(1));
  await act(() => fetchRead(client, async () => readOf(openAsk())));
  act(() => inCard.result.current.mutate("after the read"));
  await waitFor(() => expect(write).toHaveBeenCalledTimes(2));
  inCard.unmount();
  outside.unmount();
});

test("an Inbox ask write for an ask whose read is pending sends nothing", async () => {
  const client = newClient();
  offerAskRead(client, readOf(openAsk()), 10);
  const write = mock(() => new Promise<null>(() => {}));
  const writes = renderHook(
    () =>
      useAskWrites<null, { readonly id: string }>((press) => press.id, {
        label: () => "an ask write",
        method: "POST",
        write,
      }),
    { wrapper: withClient(client) }
  );
  act(() => writes.result.current.press({ id: "ask-1" }));
  expect(write).not.toHaveBeenCalled();
  expect(writes.result.current.out.size).toBe(0);
  act(() => writes.result.current.press({ id: "ask-2" }));
  await waitFor(() => expect(write).toHaveBeenCalledTimes(1));
  writes.unmount();
});

test("Pin in the head of a card whose read is pending stores nothing", async () => {
  const user = userEvent.setup();
  const client = newClient();
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  offerAskRead(client, readOf(openAsk()), 10);
  const view = render(
    <QueryClientProvider client={client}>
      <HeldAskContext value="ask-1">
        <ConversationPin id="ask-1" issueKey="CORE-1" kind="ask" />
      </HeldAskContext>
    </QueryClientProvider>
  );
  await user.click(within(view.container).getByRole("button", { name: "Pin" }));
  expect(sent).toEqual([]);
  expect(within(view.container).getByRole("button", { name: "Pin" })).toBeInTheDocument();
  view.unmount();
  getMyState.mockRestore();
});

interface HeldCard {
  readonly container: HTMLElement;
  readonly land: () => Promise<void>;
  readonly unmount: () => void;
}

function drawHeldCard(): HeldCard {
  const client = newClient();
  const ask = openAsk();
  const listed = readOf(ask);
  const landed = Promise.withResolvers<AskRead>();
  const getAsk = spyOn(api, "getAsk").mockImplementation(() => landed.promise);
  offerAskRead(client, listed, 10);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AskCard ask={ask} initialThread={listed} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    container: view.container,
    land: async () => {
      await act(async () => {
        landed.resolve(readOf(ask));
        await waitFor(() => expect(askReadPending(client, ask.id)).toBe(false));
      });
    },
    unmount: () => {
      view.unmount();
      getAsk.mockRestore();
      listUsers.mockRestore();
    },
  };
}

test("Ask back on a card drawn from the list sends nothing and keeps the words until the read lands", async () => {
  const user = userEvent.setup();
  const held = drawHeldCard();
  try {
    const box = await within(held.container).findByRole("textbox", { name: "Ask a question back" });
    await user.click(box);
    await user.paste("Which region?");
    await user.click(within(held.container).getByRole("button", { name: "Ask back" }));
    expect(sent).toEqual([]);
    expect(box).toHaveValue("Which region?");
    await held.land();
    await user.click(within(held.container).getByRole("button", { name: "Ask back" }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/issues/CORE-1/comments"])
    );
  } finally {
    held.unmount();
  }
});

test("Decline on a card drawn from the list sends nothing and keeps the note until the read lands", async () => {
  const user = userEvent.setup();
  const held = drawHeldCard();
  try {
    const card = within(held.container);
    await user.click(await card.findByRole("button", { name: "More actions" }));
    await user.click(
      await within(document.body).findByRole("menuitem", { name: "Decline to answer" })
    );
    const dialog = within(await card.findByRole("dialog", { name: "Decline to answer" }));
    await user.click(dialog.getByLabelText("Note (optional)"));
    await user.paste("Ask the release owner.");
    await user.click(dialog.getByRole("button", { name: "Decline to answer" }));
    expect(sent).toEqual([]);
    expect(dialog.getByLabelText("Note (optional)")).toHaveValue("Ask the release owner.");
    expect(dialog.queryByRole("button", { name: "Declining…" })).not.toBeInTheDocument();
    await held.land();
    await user.click(dialog.getByRole("button", { name: "Decline to answer" }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/asks/ask-1/decline"])
    );
  } finally {
    held.unmount();
  }
});

test("Hand this question to on a card drawn from the list sends nothing until the read lands", async () => {
  const user = userEvent.setup();
  const held = drawHeldCard();
  try {
    const page = within(document.body);
    const handOn = async () => {
      await user.click(await within(held.container).findByRole("button", { name: "More actions" }));
      await user.click(await page.findByRole("menuitem", { name: /^Hand this question to/ }));
      await user.click(await page.findByRole("option", { name: /^bob/ }));
    };
    await handOn();
    expect(sent).toEqual([]);
    await held.land();
    await handOn();
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/asks/ask-1/asked-of"])
    );
  } finally {
    held.unmount();
  }
});

test("Rewrite on a card drawn from the list sends nothing until the read lands", async () => {
  const user = userEvent.setup();
  const held = drawHeldCard();
  const rewrite = spyOn(api, "rewriteAsk").mockImplementation(() => new Promise(() => {}));
  try {
    const page = within(document.body);
    const rewriteNow = async () => {
      await user.click(await within(held.container).findByRole("button", { name: "More actions" }));
      await user.click(await page.findByRole("menuitem", { name: /^Rewrite$/ }));
    };
    await rewriteNow();
    expect(rewrite).not.toHaveBeenCalled();
    expect(sent).toEqual([]);
    await held.land();
    await rewriteNow();
    await waitFor(() => expect(rewrite).toHaveBeenCalledTimes(1));
  } finally {
    rewrite.mockRestore();
    held.unmount();
  }
});
