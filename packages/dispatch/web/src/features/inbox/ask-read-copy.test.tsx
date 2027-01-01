import { afterEach, beforeAll, beforeEach, expect, type Mock, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a paste of a file, which user-event's paste does not carry
import { act, fireEvent, render, renderHook, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { ApiError, api, NetworkError, type WriteRequest } from "../../api/client";
import { askThreadQuery } from "../../api/queries";
import type { Ask, AskRead, IssueDetails, MyReplyThreadRow } from "../../api/types";
import { THREAD_UNREAD_REFUSAL } from "../conversation/composer-words";
import { ConversationPin } from "../issue-threads/ThreadActions";
import { issueAskThreadsQuery } from "../issue-threads/useIssueThreads";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AskCard } from "./AskCard";
import { AskAssignWritesProvider } from "./AssignToMe";
import { installAskCardApiMocks, openAsk, thread } from "./ask-card-fixture";
import {
  askReadPending,
  askReadsFrom,
  HeldAskContext,
  offerAskRead,
  useAskReadLanding,
} from "./ask-read-copy";
import { useAskWrites } from "./ask-writes";
import { selectWordsOf } from "./inbox-fixture";
import { useAskSubmitGuard } from "./second-press";
import { ThreadRowCard } from "./ThreadRowCard";
import { AskSnoozeWritesProvider } from "./useAskSnooze";

installAskCardApiMocks();
pressEachControlAtItsOwnPlace();
beforeAll(warmMarkdownRenderer);

const KEY = askThreadQuery("ask-1").queryKey;

function newClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
}

function dataOf(client: QueryClient): AskRead | undefined {
  return client.getQueryData(KEY);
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
  offerAskRead(client, listed, 10, "list");
  expect(dataOf(client)).toEqual(listed);
  expect(askReadPending(client, "ask-1")).toBe(true);
  expect(client.getQueryState(KEY)?.isInvalidated).toBe(true);
  const own = readOf(openAsk());
  await fetchRead(client, async () => own);
  expect(dataOf(client)).toEqual(own);
  expect(askReadPending(client, "ask-1")).toBe(false);
});

test("an older list never replaces a newer read or a newer list", async () => {
  const client = newClient();
  const read = readOf(openAsk({ question: "The pane's own read." }));
  client.setQueryData(KEY, read);
  offerAskRead(client, readOf(openAsk({ question: "An older list." })), 10, "list");
  expect(dataOf(client)).toEqual(read);
  expect(askReadPending(client, "ask-1")).toBe(false);

  const fresh = newClient();
  const newer = readOf(openAsk({ question: "The newer list." }));
  offerAskRead(fresh, newer, 20, "list");
  offerAskRead(fresh, readOf(openAsk({ question: "The older list." })), 10, "list");
  expect(dataOf(fresh)).toEqual(newer);
  const newest = readOf(openAsk({ question: "The newest list." }));
  offerAskRead(fresh, newest, 30, "list");
  expect(dataOf(fresh)).toEqual(newest);
  expect(askReadPending(fresh, "ask-1")).toBe(true);
});

test("a read that brings another version counts one changed landing, and the same version none", async () => {
  const client = newClient();
  const landing = renderHook(() => useAskReadLanding(client, "ask-1"));
  offerAskRead(client, readOf(openAsk()), 10, "list");
  await act(() => fetchRead(client, async () => readOf(openAsk())));
  expect(landing.result.current).toBe(0);
  landing.unmount();
  const changed = newClient();
  const changedLanding = renderHook(() => useAskReadLanding(changed, "ask-1"));
  offerAskRead(changed, readOf(openAsk()), 10, "list");
  await act(() =>
    fetchRead(changed, async () => readOf(openAsk({ options: [{ label: "Hold" }] })))
  );
  expect(changedLanding.result.current).toBe(1);
  changedLanding.unmount();
});

test("a read refused with 404 takes the copy away, so the pane shows its failed read", async () => {
  const client = newClient();
  offerAskRead(client, readOf(openAsk()), 10, "list");
  await fetchRead(client, () => Promise.reject(new ApiError(404, { error: "gone" }))).catch(
    () => undefined
  );
  expect(dataOf(client)).toBeUndefined();
  expect(client.getQueryState(KEY)?.status).toBe("error");
  expect(askReadPending(client, "ask-1")).toBe(false);
});

type ListedPage = Awaited<ReturnType<typeof api.listAskThreads>>;

function listedPage(ask: Ask): ListedPage {
  return { threads: [{ ...ask, last_activity_at: ask.created_at, thread: readOf(ask) }] } as never;
}

function heldList() {
  const page = Promise.withResolvers<ListedPage>();
  const list = spyOn(api, "listAskThreads").mockImplementation((() => page.promise) as never);
  return { answer: (ask: Ask) => page.resolve(listedPage(ask)), list };
}

function listedIds(listed: { readonly pages: readonly ListedPage[] }): string[] {
  return listed.pages.flatMap((each) => each.threads ?? []).map((row) => row.id);
}

async function refuse(client: QueryClient, status: number): Promise<void> {
  await fetchRead(client, () => Promise.reject(new ApiError(status, { error: "refused" }))).catch(
    () => undefined
  );
}

async function expectGoneWhileNextReadHeld(client: QueryClient): Promise<void> {
  void fetchRead(client, () => new Promise<AskRead>(() => {}));
  await act(async () => {});
  expect(dataOf(client), "no old words while the next read is held").toBeUndefined();
  expect(askReadPending(client, "ask-1")).toBe(false);
  expect(sent).toEqual([]);
}

for (const status of [403, 404]) {
  test(`after a read refused with ${status}, a list read begun before the refusal and answered after it brings back neither the question's words nor its row`, async () => {
    const client = newClient();
    const ask = openAsk();
    offerAskRead(client, readOf(ask), askReadsFrom(client), "list");
    const held = heldList();
    try {
      const listing = client.fetchInfiniteQuery(issueAskThreadsQuery("CORE-1"));
      await waitFor(() => expect(held.list).toHaveBeenCalledTimes(1));
      await refuse(client, status);
      expect(dataOf(client)).toBeUndefined();
      held.answer(ask);
      expect(listedIds(await listing), "the late list leaves the refused question out").toEqual([]);
      await expectGoneWhileNextReadHeld(client);
    } finally {
      held.list.mockRestore();
    }
  });

  test(`after a read refused with ${status}, a lookup begun before the refusal and answered after it does not bring back the question's words`, async () => {
    const client = newClient();
    const ask = openAsk();
    offerAskRead(client, readOf(ask), askReadsFrom(client), "list");
    const from = askReadsFrom(client);
    await refuse(client, status);
    offerAskRead(client, readOf(ask), from, "lookup");
    expect(dataOf(client)).toBeUndefined();
    await expectGoneWhileNextReadHeld(client);
  });
}

test("a refusal that is the first thing heard of a question still keeps a list read begun before it from showing the question", async () => {
  const client = newClient();
  const held = heldList();
  try {
    const listing = client.fetchInfiniteQuery(issueAskThreadsQuery("CORE-1"));
    await waitFor(() => expect(held.list).toHaveBeenCalledTimes(1));
    await refuse(client, 403);
    held.answer(openAsk());
    expect(listedIds(await listing)).toEqual([]);
    await expectGoneWhileNextReadHeld(client);
  } finally {
    held.list.mockRestore();
  }
});

test("a first attempt refused while the read will try again already keeps a list read begun before it from showing the question, and the copy goes when the read gives up", async () => {
  const client = newClient();
  const ask = openAsk();
  offerAskRead(client, readOf(ask), askReadsFrom(client), "list");
  const held = heldList();
  const attempts: ReturnType<typeof Promise.withResolvers<AskRead>>[] = [];
  try {
    const listing = client.fetchInfiniteQuery(issueAskThreadsQuery("CORE-1"));
    await waitFor(() => expect(held.list).toHaveBeenCalledTimes(1));
    const reading = client
      .fetchQuery({
        ...askThreadQuery("ask-1"),
        queryFn: () => {
          const attempt = Promise.withResolvers<AskRead>();
          attempts.push(attempt);
          return attempt.promise;
        },
        retry: 1,
        retryDelay: 1_000,
      })
      .catch(() => undefined);
    await waitFor(() => expect(attempts).toHaveLength(1));
    await act(async () => {
      attempts[0]?.reject(new ApiError(403, { error: "refused" }));
    });
    await waitFor(() =>
      expect(client.getQueryState(askThreadQuery("ask-1").queryKey)?.fetchFailureCount).toBe(1)
    );
    held.answer(ask);
    expect(listedIds(await listing), "the late list").toEqual([]);
    expect(attempts, "the read has not tried again yet").toHaveLength(1);
    await waitFor(() => expect(attempts).toHaveLength(2), { timeout: 3_000 });
    await act(async () => {
      attempts[1]?.reject(new ApiError(403, { error: "refused" }));
      await reading;
    });
    expect(dataOf(client), "the copy after the read gives up").toBeUndefined();
    expect(askReadPending(client, "ask-1")).toBe(false);
  } finally {
    held.list.mockRestore();
  }
});

test("a list read and a lookup begun after the refusal show the question's words again", async () => {
  const client = newClient();
  const ask = openAsk();
  offerAskRead(client, readOf(ask), askReadsFrom(client), "list");
  await refuse(client, 403);
  const held = heldList();
  try {
    const listing = client.fetchInfiniteQuery(issueAskThreadsQuery("CORE-1"));
    await waitFor(() => expect(held.list).toHaveBeenCalledTimes(1));
    held.answer(ask);
    expect(listedIds(await listing)).toEqual([ask.id]);
    expect(dataOf(client)?.ask.question).toBe(ask.question);
    const looked = readOf(openAsk({ question: "Looked up after the refusal." }));
    offerAskRead(client, looked, askReadsFrom(client), "lookup");
    expect(dataOf(client)).toEqual(looked);
  } finally {
    held.list.mockRestore();
  }
});

test("a patch of the copy does not end the wait, and the lookup's own read does", () => {
  const client = newClient();
  offerAskRead(client, readOf(openAsk()), 10, "list");
  client.setQueryData(KEY, readOf(openAsk({ question: "Patched." })));
  expect(askReadPending(client, "ask-1")).toBe(true);
  const looked = readOf(openAsk({ question: "Looked up." }));
  offerAskRead(client, looked, askReadsFrom(client), "lookup");
  expect(dataOf(client)).toEqual(looked);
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
  offerAskRead(client, readOf(openAsk()), 10, "list");
  const guard = renderHook(() => useAskSubmitGuard("ask-1"), { wrapper: withClient(client) });
  const sendNow = mock(() => {});
  expect(guard.result.current.guard("answer", sendNow)).toBe(false);
  guard.result.current.press("retry", sendNow);
  expect(sendNow).not.toHaveBeenCalled();
  await act(() => fetchRead(client, async () => readOf(openAsk())));
  expect(guard.result.current.guard("answer", sendNow)).toBe(true);
  expect(sendNow).toHaveBeenCalledTimes(1);
  guard.unmount();
});

test("a keyed write drawn in a card whose read is pending sends nothing, and the same write elsewhere sends", async () => {
  const client = newClient();
  offerAskRead(client, readOf(openAsk()), 10, "list");
  const write = mock(() => new Promise<null>(() => {}));
  const options = { label: () => "a write", method: "POST" as const, write };
  const inCard = renderHook(() => useKeyedWrite<null, string>(options), {
    wrapper: withClient(client, "ask-1"),
  });
  act(() => inCard.result.current.mutate("held"));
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
  offerAskRead(client, readOf(openAsk()), 10, "list");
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
  offerAskRead(client, readOf(openAsk()), 10, "list");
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

function shownWait(root: HTMLElement): HTMLElement[] {
  return within(root)
    .queryAllByText(THREAD_UNREAD_REFUSAL)
    .filter((words) => !words.classList.contains("sr-only"));
}

function drawHeldCard(): HeldCard {
  const client = newClient();
  const ask = openAsk();
  const listed = readOf(ask);
  const landed = Promise.withResolvers<AskRead>();
  const getAsk = spyOn(api, "getAsk").mockImplementation(() => landed.promise);
  offerAskRead(client, listed, 10, "list");
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <AskCard ask={ask} initialThread={listed} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    container: view.container,
    land: async () => {
      await act(async () => {
        landed.resolve(readOf(ask));
      });
      await waitFor(() => expect(askReadPending(client, ask.id)).toBe(false));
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
    const askBack = within(held.container).getByRole("button", { name: "Ask back" });
    expect(askBack).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    expect(shownWait(held.container)).toEqual([]);
    await user.click(askBack);
    expect(sent).toEqual([]);
    expect(box).toHaveValue("Which region?");
    const [reason, ...more] = shownWait(held.container);
    expect(more).toEqual([]);
    if (reason === undefined) throw new Error("the held press says nothing");
    expect(askBack.compareDocumentPosition(reason) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(askBack).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    await held.land();
    expect(shownWait(held.container)).toEqual([]);
    expect(within(held.container).getByRole("button", { name: "Ask back" })).not.toHaveAttribute(
      "aria-disabled"
    );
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
    const dialogBox = await card.findByRole("dialog", { name: "Decline to answer" });
    const dialog = within(dialogBox);
    await user.click(dialog.getByLabelText("Note (optional)"));
    await user.paste("Ask the release owner.");
    const decline = dialog.getByRole("button", { name: "Decline to answer" });
    expect(decline).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    await user.click(decline);
    expect(sent).toEqual([]);
    expect(dialog.getByLabelText("Note (optional)")).toHaveValue("Ask the release owner.");
    expect(dialog.queryByRole("button", { name: "Declining…" })).not.toBeInTheDocument();
    const [reason, ...more] = shownWait(dialogBox);
    expect(more).toEqual([]);
    if (reason === undefined) throw new Error("the held decline says nothing");
    expect(decline.compareDocumentPosition(reason) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await held.land();
    expect(shownWait(held.container)).toEqual([]);
    await user.click(dialog.getByRole("button", { name: "Decline to answer" }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/asks/ask-1/decline"])
    );
  } finally {
    held.unmount();
  }
});

test("Hand this question to on a card drawn from the list says it waits for the read, a pick from its key sends nothing and says why, and it sends after the read", async () => {
  const user = userEvent.setup();
  const held = drawHeldCard();
  try {
    const page = within(document.body);
    const card = within(held.container);
    await user.click(await card.findByRole("button", { name: "More actions" }));
    const item = await page.findByRole("menuitem", { name: /^Hand this question to/ });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    await user.click(item);
    await user.keyboard("{Escape}");
    act(() => card.getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("a");
    expect(shownWait(held.container)).toEqual([]);
    await user.click(await page.findByRole("option", { name: /^bob/ }));
    expect(sent).toEqual([]);
    expect(shownWait(held.container)).toHaveLength(1);
    await held.land();
    await user.click(await card.findByRole("button", { name: "More actions" }));
    await user.click(await page.findByRole("menuitem", { name: /^Hand this question to/ }));
    await user.click(await page.findByRole("option", { name: /^bob/ }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/asks/ask-1/asked-of"])
    );
  } finally {
    held.unmount();
  }
});

test("Rewrite on a card drawn from the list says it waits for the read, r says why, its instructions box keeps the words and says why, r drops none of them, and r sends after the read", async () => {
  const user = userEvent.setup();
  const held = drawHeldCard();
  const rewrite = spyOn(api, "rewriteAsk").mockImplementation(() => new Promise(() => {}));
  try {
    const page = within(document.body);
    const card = within(held.container);
    await user.click(await card.findByRole("button", { name: "More actions" }));
    const item = await page.findByRole("menuitem", { name: /^Rewrite$/ });
    expect(item).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    await user.click(item);
    await user.keyboard("{Escape}");
    act(() => card.getByRole("radio", { name: /^Ship/ }).focus());
    expect(shownWait(held.container)).toEqual([]);
    await user.keyboard("r");
    expect(rewrite).not.toHaveBeenCalled();
    expect(shownWait(held.container)).toHaveLength(1);
    await user.keyboard("{Shift>}R{/Shift}");
    const instructions = await card.findByRole("textbox", { name: "Rewrite with instructions" });
    await user.keyboard("plainer{Enter}");
    expect(instructions).toHaveValue("plainer");
    expect(instructions).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    await user.keyboard("{Escape}");
    act(() => card.getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    expect(rewrite).not.toHaveBeenCalled();
    expect(card.queryByText("Rewriting…")).toBeNull();
    await user.keyboard("{Shift>}R{/Shift}");
    expect(
      await card.findByRole("textbox", { name: "Rewrite with instructions" }),
      "r while the read is out drops no instructions"
    ).toHaveValue("plainer");
    await user.keyboard("{Escape}");
    expect(sent).toEqual([]);
    await held.land();
    expect(shownWait(held.container)).toEqual([]);
    act(() => card.getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    await waitFor(() => expect(rewrite).toHaveBeenCalledTimes(1));
  } finally {
    rewrite.mockRestore();
    held.unmount();
  }
});

function pastedShot() {
  return {
    clipboardData: {
      files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
    },
  };
}

test("a file pasted into a card drawn from the list uploads nothing and says why until the read lands", async () => {
  const user = userEvent.setup();
  const held = drawHeldCard();
  const upload = spyOn(api, "uploadArtifact").mockImplementation(() => new Promise(() => {}));
  try {
    const card = within(held.container);
    const box = await card.findByRole("textbox", { name: "Ask a question back" });
    await user.click(box);
    fireEvent.paste(box, pastedShot());
    expect(card.queryByText("Uploading file…")).toBeNull();
    expect(shownWait(held.container)).toHaveLength(1);
    await afterFrameAndTasks();
    expect(upload).not.toHaveBeenCalled();
    await held.land();
    expect(shownWait(held.container)).toEqual([]);
    fireEvent.paste(card.getByRole("textbox", { name: "Ask a question back" }), pastedShot());
    await card.findByText("Uploading file…");
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
  } finally {
    upload.mockRestore();
    held.unmount();
  }
});

test("d on words of a card drawn from the list looks nothing up and says why until the read lands", async () => {
  const user = userEvent.setup();
  const held = drawHeldCard();
  const define = spyOn(api, "defineWords").mockImplementation(() => new Promise(() => {}));
  try {
    const card = within(held.container);
    const more = await card.findByRole("button", { name: "More actions" });
    act(() => more.focus());
    selectWordsOf(card.getByText(openAsk().question));
    await user.keyboard("d");
    expect(define).not.toHaveBeenCalled();
    expect(document.querySelector("[data-define-popover]")).toBeNull();
    expect(shownWait(held.container)).toHaveLength(1);
    await held.land();
    act(() => card.getByRole("button", { name: "More actions" }).focus());
    selectWordsOf(card.getByText(openAsk().question));
    await user.keyboard("d");
    await waitFor(() => expect(define).toHaveBeenCalledTimes(1));
  } finally {
    window.getSelection()?.removeAllRanges();
    define.mockRestore();
    held.unmount();
  }
});

test("a listed question whose read fails while the connection is down stays readable, its send says what it waits for, and Retry brings the read", async () => {
  const user = userEvent.setup();
  const client = newClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const ask = openAsk({ issue_key: "CORE-1" });
  let answer: () => Promise<AskRead> = () =>
    Promise.reject(new NetworkError(`/api/v1/asks/${ask.id}`, new TypeError("Failed to fetch")));
  const restores = [
    spyOn(api, "getAsk").mockImplementation(() => answer()),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
  ];
  offerAskRead(client, readOf(ask), 10, "list");
  const row: MyReplyThreadRow = {
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "ask",
    priority_from: null,
    read_through: "2026-10-12T00:30:00Z",
    ref: `/issues/CORE-1?ask=${ask.id}`,
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    resolved_priority: null,
    subject: ask.question,
    thread_id: ask.id,
    unread: true,
    unread_count: 1,
    version: 1,
  };
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AskSnoozeWritesProvider>
          <AskAssignWritesProvider>
            <ThreadRowCard thread={row} />
          </AskAssignWritesProvider>
        </AskSnoozeWritesProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const page = within(view.container);
    const failure = await page.findByText("Could not load this thread.");
    const retry = page.getByRole("button", { name: "Retry" });
    const card = view.container.querySelector(`[data-ask-card="${ask.id}"]`);
    if (card === null) throw new Error("the failed read took the card away");
    expect(failure.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(askReadPending(client, ask.id)).toBe(true);
    const box = page.getByRole("textbox", { name: "Ask a question back" });
    await user.click(box);
    await user.paste("Which region?");
    await user.click(page.getByRole("button", { name: "Ask back" }));
    expect(sent).toEqual([]);
    expect(shownWait(view.container)).toHaveLength(1);
    answer = async () => readOf(ask);
    await user.click(retry);
    await waitFor(() => expect(askReadPending(client, ask.id)).toBe(false));
    expect(page.queryByText("Could not load this thread.")).toBeNull();
    expect(shownWait(view.container)).toEqual([]);
    expect(box).toHaveValue("Which region?");
    await user.click(page.getByRole("button", { name: "Ask back" }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/issues/CORE-1/comments"])
    );
  } finally {
    view.unmount();
    for (const restore of restores) restore.mockRestore();
  }
});
