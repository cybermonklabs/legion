import { afterEach, beforeAll, beforeEach, expect, type Mock, mock, spyOn, test } from "bun:test";
import type { Ask, AskRead, IssueDetails, MyReplyThreadRow } from "@legion/contracts";
import {
  onlineManager,
  QueryClient,
  QueryClientProvider,
  type UseQueryResult,
} from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a paste of a file, which user-event's paste does not carry
import { act, fireEvent, render, renderHook, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectNothingActsAtOnce, expectReplaced, noAnswer } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { answerAskSnoozes } from "../../__tests__/send-answers";
import { ApiError, api, NetworkError, type WriteRequest } from "../../api/client";
import { keepItemRefusals } from "../../api/item-refusals";
import { askThreadQuery } from "../../api/queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { THREAD_UNREAD_REFUSAL } from "../conversation/composer-words";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { ConversationPin } from "../issue-threads/ThreadActions";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { readTogetherOptions } from "../refs/reference-queries";
import type { ReadsTogether } from "../refs/reference-reads-together";
import { askQuery } from "../refs/reference-target";
import { ListedAskContext, type ReadHold, ReadHoldContext } from "../writes/read-hold";
import { useAskSubmitGuard } from "../writes/second-press";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AskAssignWritesProvider } from "./AssignToMe";
import { installAskCardApiMocks, openAsk, thread } from "./ask-card-fixture";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { selectWordsOf } from "./inbox-fixture";
import { useListedRead } from "./listed-read";
import { AskThreadPane } from "./ThreadPane";
import { AskSnoozeWritesProvider, useAskSnooze } from "./useAskSnooze";
import { useAskThreadRead } from "./useAskThreadRead";

installAskCardApiMocks();
pressEachControlAtItsOwnPlace();
beforeAll(warmMarkdownRenderer);

const KEY = askThreadQuery("ask-1").queryKey;

function newClient(retry: number | false = false): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry, retryDelay: 10 } },
  });
  keepItemRefusals(client);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function readOf(ask: Ask): AskRead {
  return thread(ask, []);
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

type Read = UseQueryResult<AskRead, Error>;

function readState(
  part: Partial<Pick<Read, "data" | "dataUpdatedAt" | "error" | "failureReason">>
) {
  return { data: undefined, dataUpdatedAt: 0, error: null, failureReason: null, ...part } as Read;
}

function hookOf(listed: AskRead, client = newClient()) {
  return renderHook(({ read }) => useListedRead(read, listed), {
    initialProps: { read: readState({}) },
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
}

async function answerRead(client: QueryClient, answer: () => Promise<AskRead>): Promise<void> {
  await act(() =>
    client.fetchQuery({ ...askThreadQuery("ask-1"), queryFn: answer }).then(
      () => undefined,
      () => undefined
    )
  );
}

for (const status of [403, 404]) {
  test(`the pane draws its own read, else the listed copy, and a ${status} of the question's read in this client keeps the copy away, through later failures and in a pane drawn again, until a read lands`, async () => {
    const client = newClient();
    const listed = readOf(openAsk());
    const hook = hookOf(listed, client);
    expect(hook.result.current.data).toBe(listed);
    act(() => hook.result.current.hold?.press());
    expect(hook.result.current.hold?.pressed).toBe(true);
    await answerRead(client, () => Promise.reject(new ApiError(status, { error: "refused" })));
    const failure = new ApiError(500, { error: "failed" });
    await answerRead(client, () => Promise.reject(failure));
    for (const read of [readState({ error: failure, failureReason: failure }), readState({})]) {
      hook.rerender({ read });
      expect(hook.result.current.data).toBeUndefined();
      expect(hook.result.current.hold).toBeUndefined();
    }
    hook.unmount();
    const again = hookOf(listed, client);
    expect(again.result.current.data, "a pane drawn again").toBeUndefined();
    const own = readOf(openAsk({ question: "The pane's own read." }));
    await answerRead(client, async () => own);
    again.rerender({ read: readState({ data: own, dataUpdatedAt: 5 }) });
    expect(again.result.current.data).toBe(own);
    expect(hookOf(listed, client).result.current.data, "once a read has landed").toBe(listed);
  });
}

test("a refusal of another question's read keeps this copy, and a question refused before the first pane is still known", async () => {
  const client = newClient();
  await act(() =>
    client
      .fetchQuery({
        ...askThreadQuery("ask-2"),
        queryFn: () => Promise.reject(new ApiError(403, { error: "refused" })),
      })
      .catch(() => undefined)
  );
  await answerRead(client, () => Promise.reject(new ApiError(404, { error: "gone" })));
  const listed = readOf(openAsk());
  expect(hookOf(listed, client).result.current.data).toBeUndefined();
  const other = readOf(openAsk({ id: "ask-3" }));
  expect(hookOf(other, client).result.current.data).toBe(other);
});

test("a failure that is not a refusal keeps the copy, and a pressed hold goes when the read lands", () => {
  const listed = readOf(openAsk());
  const hook = hookOf(listed);
  act(() => hook.result.current.hold?.press());
  const failure = new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch"));
  hook.rerender({ read: readState({ error: failure, failureReason: failure }) });
  expect(hook.result.current.data).toBe(listed);
  expect(hook.result.current.hold?.pressed).toBe(true);
  hook.rerender({ read: readState({ data: readOf(openAsk()), dataUpdatedAt: 5 }) });
  expect(hook.result.current.hold).toBeUndefined();
});

test("a read that brings another version counts one landing, and the same version none", () => {
  const listed = readOf(openAsk());
  const same = hookOf(listed);
  same.rerender({ read: readState({ data: readOf(openAsk()), dataUpdatedAt: 5 }) });
  expect(same.result.current.landing).toBe(0);
  const changed = hookOf(listed);
  changed.rerender({
    read: readState({ data: readOf(openAsk({ options: [{ label: "Hold" }] })), dataUpdatedAt: 5 }),
  });
  expect(changed.result.current.landing).toBe(1);
});

function paneRow(ask: Ask): MyReplyThreadRow {
  return {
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
}

interface Pane {
  readonly attempts: ReturnType<typeof Promise.withResolvers<AskRead>>[];
  readonly client: QueryClient;
  readonly container: HTMLElement;
  readonly land: () => Promise<void>;
  readonly unmount: () => void;
}

function drawPane(
  client = newClient(),
  page: (pane: ReactNode) => ReactNode = (pane) => pane
): Pane {
  const ask = openAsk({ issue_key: "CORE-1" });
  const attempts: ReturnType<typeof Promise.withResolvers<AskRead>>[] = [];
  const restores = [
    spyOn(api, "getAsk").mockImplementation(() => {
      const attempt = Promise.withResolvers<AskRead>();
      attempts.push(attempt);
      return attempt.promise;
    }),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }, { login: "bob" }]),
  ];
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <AskSnoozeWritesProvider>
            <AskAssignWritesProvider>
              <ListedAskContext value={readOf(ask)}>
                {page(<AskThreadPane thread={paneRow(ask)} />)}
              </ListedAskContext>
            </AskAssignWritesProvider>
          </AskSnoozeWritesProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    attempts,
    client,
    container: view.container,
    land: async () => {
      await waitFor(() => expect(attempts.length).toBeGreaterThan(0));
      await act(async () => {
        attempts.at(-1)?.resolve(readOf(ask));
      });
      await waitFor(() => expect(client.getQueryData(KEY)).toBeDefined());
    },
    unmount: () => {
      view.unmount();
      for (const restore of restores) restore.mockRestore();
    },
  };
}

function drawnCard(root: HTMLElement): Element | null {
  return root.querySelector('[data-ask-card="ask-1"]');
}

function cachedWords(client: QueryClient): boolean {
  return client
    .getQueryCache()
    .getAll()
    .some((query) => JSON.stringify(query.state.data ?? null).includes(openAsk().question));
}

function shownWait(root: HTMLElement): HTMLElement[] {
  return within(root)
    .queryAllByText(THREAD_UNREAD_REFUSAL)
    .filter((words) => !words.classList.contains("sr-only"));
}

test("a question opened from the list is drawn at once, its read is still made, and its copy enters no cache", async () => {
  const pane = drawPane();
  try {
    expect(drawnCard(pane.container)).not.toBeNull();
    await waitFor(() => expect(pane.attempts.length).toBeGreaterThan(0));
    expect(cachedWords(pane.client)).toBe(false);
    await pane.land();
    expect(drawnCard(pane.container)).not.toBeNull();
    expect(shownWait(pane.container)).toEqual([]);
  } finally {
    pane.unmount();
  }
});

test("a read refused at its first attempt takes the card away, later 500s keep it away, and a read that lands draws the question", async () => {
  const user = userEvent.setup();
  const pane = drawPane(newClient(2));
  try {
    const page = within(pane.container);
    await waitFor(() => expect(pane.attempts).toHaveLength(1));
    await act(async () => {
      pane.attempts[0]?.reject(new ApiError(403, { error: "refused" }));
    });
    await waitFor(() => expect(drawnCard(pane.container)).toBeNull());
    for (const at of [1, 2]) {
      await waitFor(() => expect(pane.attempts).toHaveLength(at + 1));
      await act(async () => {
        pane.attempts[at]?.reject(new ApiError(500, { error: "failed" }));
      });
      expect(drawnCard(pane.container)).toBeNull();
    }
    await user.click(await page.findByRole("button", { name: "Retry" }));
    expect(drawnCard(pane.container)).toBeNull();
    await pane.land();
    await waitFor(() => expect(drawnCard(pane.container)).not.toBeNull());
    expect(cachedWords(pane.client)).toBe(true);
  } finally {
    pane.unmount();
  }
});

for (const status of [403, 404]) {
  for (const readOut of [false, true]) {
    test(`with the app's query client, a ${status} of a question's read, then an Inbox row's seed of its entry ${readOut ? "while a read of it is out" : "once its read has failed"}, then the entry's eviction keep the listed words away while the next read is out, and a read that lands shows them again`, async () => {
      const client = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
      client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
      client.setQueryDefaults(KEY, { gcTime: 400, retry: false });
      const listed = readOf(openAsk({ issue_key: "CORE-1" }));
      const secondTry = Promise.withResolvers<AskRead>();
      const answers = [
        () => Promise.reject(new ApiError(status, { error: "refused" })),
        readOut
          ? () => secondTry.promise
          : () => Promise.reject(new ApiError(500, { error: "failed" })),
      ];
      let tries = 0;
      const background = client
        .fetchQuery({
          ...askThreadQuery("ask-1"),
          queryFn: () => (answers[tries++] ?? answers[1])(),
          retry: 1,
          retryDelay: 0,
          staleTime: 0,
        })
        .catch((error: unknown) => error);
      await waitFor(() => expect(tries).toBe(2));
      if (!readOut) {
        await act(async () => {
          await background;
        });
      }
      expect(client.getQueryState(KEY)?.fetchStatus).toBe(readOut ? "fetching" : "idle");
      expect(keepItemRefusals(client).askRefused("ask-1")).toBe(true);
      const requests = mock(() => Promise.reject(new ApiError(500, { error: "failed again" })));
      const inbox = renderHook(
        () => useAskThreadRead({ ask: listed.ask, getAskThread: requests, initialThread: listed }),
        {
          wrapper: ({ children }: { children: ReactNode }) => (
            <QueryClientProvider client={client}>{children}</QueryClientProvider>
          ),
        }
      );
      expect(client.getQueryData(KEY) as unknown).toBe(listed);
      await act(async () => {
        await background;
      });
      await waitFor(() => expect(client.getQueryState(KEY)?.fetchStatus).toBe("idle"));
      inbox.unmount();
      await waitFor(() => expect(client.getQueryState(KEY)).toBeUndefined(), { timeout: 3_000 });
      const pane = drawPane(client);
      try {
        await waitFor(() => expect(pane.attempts).toHaveLength(1));
        await afterFrameAndTasks();
        expect(drawnCard(pane.container), "while the next read is out").toBeNull();
        await pane.land();
        await waitFor(() =>
          expect(drawnCard(pane.container)?.textContent).toContain(listed.ask.question)
        );
        expect(keepItemRefusals(client).askRefused("ask-1")).toBe(false);
      } finally {
        pane.unmount();
      }
      await waitFor(() => expect(client.getQueryState(KEY)).toBeUndefined(), { timeout: 3_000 });
      const again = drawPane(client);
      try {
        expect(drawnCard(again.container)?.textContent, "a pane drawn again").toContain(
          listed.ask.question
        );
      } finally {
        again.unmount();
        client.clear();
      }
    });
  }
}

for (const status of [403, 404]) {
  test(`with the app's query client, a ${status} of the question's read under its lookup key keeps the listed words away at the first open, a lookup answered only from the question read's cached copy does not end that, and a lookup read that lands does`, async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const lookup = askQuery("ask-1");
    const listed = readOf(openAsk({ issue_key: "CORE-1" }));
    await act(async () => {
      await client
        .fetchQuery({
          ...lookup,
          queryFn: () => Promise.reject(new ApiError(status, { error: "refused" })),
          retry: false,
        })
        .catch(() => undefined);
    });
    client.removeQueries({ exact: true, queryKey: lookup.queryKey });
    client.getQueryCache().build(client, {
      meta: { ...lookup.meta, referenceReadAnswersSiblings: true },
      queryKey: KEY,
    });
    client.setQueryData(KEY, listed);
    const reads = mock(() => Promise.reject(new Error("read")));
    let copied: unknown;
    await act(async () => {
      copied = await client.fetchQuery({
        ...readTogetherOptions({ ...lookup }, { read: reads } as unknown as ReadsTogether),
        staleTime: 0,
      });
    });
    expect(copied).toBe(listed);
    expect(reads).not.toHaveBeenCalled();
    client.removeQueries({ exact: true, queryKey: KEY });
    const pane = drawPane(client);
    try {
      await waitFor(() => expect(pane.attempts).toHaveLength(1));
      await afterFrameAndTasks();
      expect(drawnCard(pane.container), "at the first open, while the next read is out").toBeNull();
    } finally {
      pane.unmount();
    }
    await act(async () => {
      await client.fetchQuery({
        ...lookup,
        queryFn: async () => readOf(openAsk({ issue_key: "CORE-1" })),
        staleTime: 0,
      });
    });
    client.removeQueries({ exact: true, queryKey: KEY });
    const again = drawPane(client);
    try {
      expect(drawnCard(again.container)?.textContent, "after a lookup read has landed").toContain(
        listed.ask.question
      );
    } finally {
      again.unmount();
      client.clear();
    }
  });
}

function watchPane(root: HTMLElement): {
  readonly failed: () => boolean;
  readonly retried: () => boolean;
  readonly stop: () => void;
} {
  const page = within(root);
  let failed = page.queryAllByText("Could not load this thread.").length > 0;
  let retried = page.queryAllByRole("button", { name: "Retry" }).length > 0;
  const watch = new MutationObserver(() => {
    failed ||= page.queryAllByText("Could not load this thread.").length > 0;
    retried ||= page.queryAllByRole("button", { name: "Retry" }).length > 0;
  });
  watch.observe(root, { attributes: true, characterData: true, childList: true, subtree: true });
  return { failed: () => failed, retried: () => retried, stop: () => watch.disconnect() };
}

for (const status of [403, 404, 500]) {
  const refused = status !== 500;
  test(`a read answered ${status} ${refused ? "takes the card away at once with one read in all and no Retry at any moment, and the question is read again when it is opened again and after a reconnect" : "keeps the card with Retry above it, and Retry makes the second read"}`, async () => {
    const user = userEvent.setup();
    const client = newClient(false);
    const pane = drawPane(client);
    const seen = watchPane(pane.container);
    try {
      await waitFor(() => expect(pane.attempts).toHaveLength(1));
      await act(async () => {
        pane.attempts[0]?.reject(new ApiError(status, { error: "failed" }));
      });
      await waitFor(() => expect(seen.failed()).toBe(true));
      await afterFrameAndTasks();
      if (!refused) {
        expect(drawnCard(pane.container)).not.toBeNull();
        expect(pane.attempts).toHaveLength(1);
        await user.click(within(pane.container).getByRole("button", { name: "Retry" }));
        await waitFor(() => expect(pane.attempts).toHaveLength(2));
        return;
      }
      expect(drawnCard(pane.container)).toBeNull();
      expect({ reads: pane.attempts.length, retry: seen.retried() }).toEqual({
        reads: 1,
        retry: false,
      });
    } finally {
      seen.stop();
      pane.unmount();
    }
    const again = drawPane(client);
    try {
      await waitFor(() => expect(again.attempts, "read again when opened again").toHaveLength(1));
      await act(async () => {
        again.attempts[0]?.reject(new ApiError(status, { error: "failed" }));
      });
      await afterFrameAndTasks();
      expect(again.attempts).toHaveLength(1);
      act(() => onlineManager.setOnline(false));
      act(() => onlineManager.setOnline(true));
      await waitFor(() => expect(again.attempts, "read again after a reconnect").toHaveLength(2));
    } finally {
      onlineManager.setOnline(true);
      again.unmount();
    }
  });
}

test("a listed question whose read fails while the connection is down stays readable, keeps the typed words, its send says what it waits for, and Retry brings the read", async () => {
  const user = userEvent.setup();
  const pane = drawPane();
  try {
    const page = within(pane.container);
    await waitFor(() => expect(pane.attempts).toHaveLength(1));
    await act(async () => {
      pane.attempts[0]?.reject(
        new NetworkError("/api/v1/asks/ask-1", new TypeError("Failed to fetch"))
      );
    });
    const failure = await page.findByText("Could not load this thread.");
    const card = drawnCard(pane.container);
    if (card === null) throw new Error("the failed read took the card away");
    expect(failure.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const box = page.getByRole("textbox", { name: "Ask a question back" });
    await user.click(box);
    await user.paste("Which region?");
    await user.click(page.getByRole("button", { name: "Ask back" }));
    expect(sent).toEqual([]);
    expect(shownWait(pane.container)).toHaveLength(1);
    await user.click(page.getByRole("button", { name: "Retry" }));
    await pane.land();
    expect(page.queryByText("Could not load this thread.")).toBeNull();
    expect(shownWait(pane.container)).toEqual([]);
    expect(page.getByRole("textbox", { name: "Ask a question back" })).toBe(box);
    expect(box).toHaveValue("Which region?");
    await user.click(page.getByRole("button", { name: "Ask back" }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/issues/CORE-1/comments"])
    );
  } finally {
    pane.unmount();
  }
});

const inInbox = (pane: ReactNode) => (
  <main aria-label="Main content">
    <button type="button">Filter</button>
    {pane}
  </main>
);

async function typedInListedCard(retry: number | false) {
  const user = userEvent.setup();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { ...APP_QUERY_DEFAULTS, retry, retryDelay: 10 } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const pane = drawPane(client, inInbox);
  const page = within(pane.container);
  await waitFor(() => expect(pane.attempts).toHaveLength(1));
  const box = () => page.getByRole("textbox", { name: "Ask a question back" });
  await user.click(box());
  await user.paste("Which region?");
  const refuse = async (error: Error) => {
    await act(async () => pane.attempts.at(-1)?.reject(error));
    await afterFrameAndTasks();
  };
  return { box, page, pane, refuse, user };
}

test("a read with no answer leaves the focus in the box of a card drawn from the list, and a pressed Retry hands its own on once the read lands", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const { box, page, pane, refuse, user } = await typedInListedCard(false);
  try {
    const typed = box();
    await refuse(noAnswer());
    expect(page.getByText("Could not load this thread.")).toBeVisible();
    expect(box()).toBe(typed);
    expect(typed).toHaveFocus();
    expect(typed).toHaveValue("Which region?");

    const retry = page.getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(pane.attempts).toHaveLength(2));
    expect(retry).toHaveFocus();
    expect(box()).toBe(typed);
    await pane.land();
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expectNothingActsAtOnce();
    expect(page.getByRole("main").contains(document.activeElement)).toBe(true);
    expect(box()).toHaveValue("Which region?");
  } finally {
    pane.unmount();
    stopFixup();
  }
});

test("a pressed Retry of a listed question that Dispatch then refuses leaves the focus at the error's place, and in the page once a later read draws the question", async () => {
  const stopFixup = emulateChromiumFocusFixup();
  const { box, page, pane, refuse, user } = await typedInListedCard(false);
  try {
    await refuse(noAnswer());
    act(() => page.getByRole("button", { name: "Retry" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(pane.attempts).toHaveLength(2));
    await refuse(new ApiError(403, { error: "refused" }));
    expect(drawnCard(pane.container)).toBeNull();
    expectReplaced("Could not load this thread.");

    await act(async () => void pane.client.refetchQueries({ queryKey: KEY }));
    await waitFor(() => expect(pane.attempts).toHaveLength(3));
    await pane.land();
    await waitFor(() => expect(box()).toHaveValue("Which region?"));
    await afterFrameAndTasks();
    expectNothingActsAtOnce();
    expect(page.getByRole("main").contains(document.activeElement)).toBe(true);
  } finally {
    pane.unmount();
    stopFixup();
  }
});

test.each([
  [403, 0],
  [404, 0],
  [403, 2],
  [404, 2],
])(
  "a %i of a listed question's read, read again %i times by the client, takes the box with the focus away, gives the focus to the error's place, and keeps the typed words for the card that a later read draws",
  async (status, retries) => {
    const stopFixup = emulateChromiumFocusFixup();
    const { box, page, pane, refuse } = await typedInListedCard(retries);
    try {
      for (let attempt = 1; attempt <= retries + 1; attempt += 1) {
        await waitFor(() => expect(pane.attempts).toHaveLength(attempt));
        await refuse(new ApiError(status, { error: "refused" }));
        expect(drawnCard(pane.container), `after refusal ${attempt}`).toBeNull();
        expectNothingActsAtOnce();
        expect(page.getByRole("main").contains(document.activeElement)).toBe(true);
      }
      expectReplaced("Could not load this thread.");

      await act(async () => void pane.client.refetchQueries({ queryKey: KEY }));
      await waitFor(() => expect(pane.attempts).toHaveLength(retries + 2));
      expect(drawnCard(pane.container)).toBeNull();
      await pane.land();
      await waitFor(() => expect(box()).toHaveValue("Which region?"));
      expectNothingActsAtOnce();
    } finally {
      pane.unmount();
      stopFixup();
    }
  }
);

test("an Inbox Snooze of a question whose read is pending in Threads is sent, as on main", async () => {
  const pane = drawPane();
  const snoozed = answerAskSnoozes().mockImplementation(() => new Promise(() => {}));
  const until = "2027-01-04T09:00:00Z";
  const inbox = renderHook(() => useAskSnooze("ask-1"), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={pane.client}>
        <SnoozeWrites>{children}</SnoozeWrites>
      </QueryClientProvider>
    ),
  });
  try {
    expect(drawnCard(pane.container)).not.toBeNull();
    act(() => inbox.result.current.submit(until));
    await waitFor(() =>
      expect(snoozed).toHaveBeenCalledWith("ask-1", { snoozed_until: until }, keyedAttempt)
    );
    expect(pane.client.getQueryData(KEY)).toBeUndefined();
  } finally {
    inbox.unmount();
    snoozed.mockRestore();
    pane.unmount();
  }
});

let shownHold: ReadHold | undefined;

function withHold({ children }: { children: ReactNode }): ReactNode {
  return (
    <QueryClientProvider client={newClient()}>
      <ReadHoldContext value={shownHold}>{children}</ReadHoldContext>
    </QueryClientProvider>
  );
}

function newHold(): ReadHold & { readonly press: Mock<() => void> } {
  return { press: mock(() => {}), pressed: false };
}

test("the ask's submit guard runs nothing while the card's read is held, says why, and sends once it is not", () => {
  const hold = newHold();
  shownHold = hold;
  const guard = renderHook(() => useAskSubmitGuard("ask-1"), { wrapper: withHold });
  const sendNow = mock(() => {});
  expect(guard.result.current.guard("answer", sendNow)).toBe(false);
  guard.result.current.press("retry", sendNow);
  expect(sendNow).not.toHaveBeenCalled();
  expect(hold.press).toHaveBeenCalledTimes(2);
  shownHold = undefined;
  guard.rerender();
  expect(guard.result.current.guard("answer", sendNow)).toBe(true);
  expect(sendNow).toHaveBeenCalledTimes(1);
  guard.unmount();
});

test("every press of a keyed write in a held card sends nothing, and the same write outside a held card sends", async () => {
  const failure = new ApiError(422, { error: "refused" });
  const write = mock(async (_: string) => {
    throw failure;
  });
  const options = {
    label: () => "a write",
    method: "POST" as const,
    stored: false as const,
    write,
  };
  shownHold = undefined;
  const outside = renderHook(() => useKeyedWrite<null, string>(options), { wrapper: withHold });
  await act(async () => outside.result.current.mutate("first"));
  await waitFor(() => expect(write).toHaveBeenCalledTimes(1));
  const hold = newHold();
  shownHold = hold;
  outside.rerender();
  await act(async () => outside.result.current.mutate("held"));
  await act(async () => {
    await outside.result.current.mutateAsync("held async").catch(() => undefined);
  });
  await act(async () => outside.result.current.retry());
  await act(async () => outside.result.current.retryOf("first", failure));
  await afterFrameAndTasks();
  expect(write.mock.calls.map(([words]) => words)).toEqual(["first"]);
  expect(hold.press).toHaveBeenCalledTimes(4);
  shownHold = undefined;
  outside.rerender();
  await act(async () => outside.result.current.retry());
  await waitFor(() => expect(write).toHaveBeenCalledTimes(2));
  outside.unmount();
});

test("Pin in the head of a held card stores nothing and says why", async () => {
  const user = userEvent.setup();
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const hold = newHold();
  shownHold = hold;
  const view = render(<ConversationPin id="ask-1" issueKey="CORE-1" kind="ask" />, {
    wrapper: withHold,
  });
  try {
    await user.click(within(view.container).getByRole("button", { name: "Pin" }));
    expect(sent).toEqual([]);
    expect(hold.press).toHaveBeenCalledTimes(1);
    expect(within(view.container).getByRole("button", { name: "Pin" })).toBeInTheDocument();
  } finally {
    view.unmount();
    getMyState.mockRestore();
    shownHold = undefined;
  }
});

test("Ask back on a card drawn from the list sends nothing and keeps the words until the read lands", async () => {
  const user = userEvent.setup();
  const pane = drawPane();
  try {
    const box = await within(pane.container).findByRole("textbox", { name: "Ask a question back" });
    await user.click(box);
    await user.paste("Which region?");
    const askBack = within(pane.container).getByRole("button", { name: "Ask back" });
    expect(askBack).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    expect(shownWait(pane.container)).toEqual([]);
    await user.click(askBack);
    expect(sent).toEqual([]);
    expect(box).toHaveValue("Which region?");
    const [reason, ...more] = shownWait(pane.container);
    expect(more).toEqual([]);
    if (reason === undefined) throw new Error("the held press says nothing");
    expect(drawnCard(pane.container)?.contains(reason)).toBe(true);
    await pane.land();
    expect(shownWait(pane.container)).toEqual([]);
    expect(within(pane.container).getByRole("button", { name: "Ask back" })).not.toHaveAttribute(
      "aria-disabled"
    );
    expect(within(pane.container).getByRole("textbox", { name: "Ask a question back" })).toBe(box);
    expect(box).toHaveValue("Which region?");
    await user.click(within(pane.container).getByRole("button", { name: "Ask back" }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/issues/CORE-1/comments"])
    );
  } finally {
    pane.unmount();
  }
});

test("Decline on a card drawn from the list sends nothing and keeps the note until the read lands", async () => {
  const user = userEvent.setup();
  const pane = drawPane();
  try {
    const card = within(pane.container);
    await user.click(await card.findByRole("button", { name: "More actions" }));
    await user.click(
      await within(document.body).findByRole("menuitem", { name: "Decline to answer" })
    );
    const dialogBox = await within(document.body).findByRole("dialog", {
      name: "Decline to answer",
    });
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
    await pane.land();
    expect(shownWait(document.body)).toEqual([]);
    await user.click(dialog.getByRole("button", { name: "Decline to answer" }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/asks/ask-1/decline"])
    );
  } finally {
    pane.unmount();
  }
});

test("Hand this question to on a card drawn from the list says it waits for the read, a pick from its key sends nothing and says why, and it sends after the read", async () => {
  const user = userEvent.setup();
  const pane = drawPane();
  try {
    const page = within(document.body);
    const card = within(pane.container);
    await user.click(await card.findByRole("button", { name: "More actions" }));
    const item = await page.findByRole("menuitem", { name: /^Hand this question to/ });
    expect(item).toHaveAttribute("aria-disabled", "true");
    expect(item).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    await user.click(item);
    await user.keyboard("{Escape}");
    act(() => card.getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("a");
    expect(shownWait(pane.container)).toEqual([]);
    await user.click(await page.findByRole("option", { name: /^bob/ }));
    expect(sent).toEqual([]);
    expect(shownWait(pane.container)).toHaveLength(1);
    await pane.land();
    await user.click(await card.findByRole("button", { name: "More actions" }));
    await user.click(await page.findByRole("menuitem", { name: /^Hand this question to/ }));
    await user.click(await page.findByRole("option", { name: /^bob/ }));
    await waitFor(() =>
      expect(sent.map((request) => request.path)).toEqual(["/api/v1/asks/ask-1/asked-of"])
    );
  } finally {
    pane.unmount();
  }
});

test("Rewrite on a card drawn from the list says it waits for the read, r says why, its instructions box keeps the words and says why, r drops none of them, and r sends after the read", async () => {
  const user = userEvent.setup();
  const pane = drawPane();
  const rewrite = spyOn(api, "rewriteAsk").mockImplementation(() => new Promise(() => {}));
  try {
    const page = within(document.body);
    const card = within(pane.container);
    await user.click(await card.findByRole("button", { name: "More actions" }));
    const item = await page.findByRole("menuitem", { name: /^Rewrite$/ });
    expect(item).toHaveAccessibleDescription(THREAD_UNREAD_REFUSAL);
    await user.click(item);
    await user.keyboard("{Escape}");
    act(() => card.getByRole("radio", { name: /^Ship/ }).focus());
    expect(shownWait(pane.container)).toEqual([]);
    await user.keyboard("r");
    expect(rewrite).not.toHaveBeenCalled();
    expect(shownWait(pane.container)).toHaveLength(1);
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
    await pane.land();
    expect(shownWait(pane.container)).toEqual([]);
    act(() => card.getByRole("radio", { name: /^Ship/ }).focus());
    await user.keyboard("r");
    await waitFor(() => expect(rewrite).toHaveBeenCalledTimes(1));
  } finally {
    rewrite.mockRestore();
    pane.unmount();
  }
});

function questionIn(root: HTMLElement): HTMLElement {
  const card = drawnCard(root);
  if (!(card instanceof HTMLElement)) throw new Error("no card is drawn");
  return within(card).getByText(openAsk().question);
}

function pastedShot() {
  return {
    clipboardData: {
      files: [new File([new Uint8Array([137, 80, 78, 71])], "shot.png", { type: "image/png" })],
    },
  };
}

test("a file pasted into a card drawn from the list uploads nothing and says why until the read lands", async () => {
  const user = userEvent.setup();
  const pane = drawPane();
  const upload = spyOn(api, "uploadArtifact").mockImplementation(() => new Promise(() => {}));
  try {
    const card = within(pane.container);
    const box = await card.findByRole("textbox", { name: "Ask a question back" });
    await user.click(box);
    fireEvent.paste(box, pastedShot());
    expect(card.queryByText("Uploading file…")).toBeNull();
    expect(shownWait(pane.container)).toHaveLength(1);
    await afterFrameAndTasks();
    expect(upload).not.toHaveBeenCalled();
    await pane.land();
    expect(shownWait(pane.container)).toEqual([]);
    fireEvent.paste(card.getByRole("textbox", { name: "Ask a question back" }), pastedShot());
    await card.findByText("Uploading file…");
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
  } finally {
    upload.mockRestore();
    pane.unmount();
  }
});

test("d on words of a card drawn from the list looks nothing up and says why until the read lands", async () => {
  const user = userEvent.setup();
  const pane = drawPane();
  const define = spyOn(api, "defineWords").mockImplementation(() => new Promise(() => {}));
  try {
    const card = within(pane.container);
    const more = await card.findByRole("button", { name: "More actions" });
    act(() => more.focus());
    selectWordsOf(questionIn(pane.container));
    await user.keyboard("d");
    expect(define).not.toHaveBeenCalled();
    expect(document.querySelector("[data-define-popover]")).toBeNull();
    expect(shownWait(pane.container)).toHaveLength(1);
    await pane.land();
    act(() => card.getByRole("button", { name: "More actions" }).focus());
    selectWordsOf(questionIn(pane.container));
    await user.keyboard("d");
    await waitFor(() => expect(define).toHaveBeenCalledTimes(1));
  } finally {
    window.getSelection()?.removeAllRanges();
    define.mockRestore();
    pane.unmount();
  }
});
