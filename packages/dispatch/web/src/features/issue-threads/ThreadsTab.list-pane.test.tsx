import { afterEach, expect, spyOn } from "bun:test";
import type {
  Ask,
  AskRead,
  CommentRead,
  CommentThreadPage,
  InboxRow,
  IssueDetails,
  MessageThreadPage,
} from "@legion/contracts";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { movedThreadPage } from "../../__tests__/comment-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled } from "../../__tests__/held-press";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { test } from "../../__tests__/unmounting-test";
import { ApiError, api } from "../../api/client";
import { keepItemRefusals } from "../../api/item-refusals";
import {
  askThreadQuery,
  handoffsQuery,
  inboxQuery,
  issueQuery,
  myRepliesOwnerQuery,
  userStateQuery,
  whoAmIQuery,
} from "../../api/queries";
import { DispatchQueryClient, removeReaderReads } from "../../api/query-client";
import { pressArmed } from "../../components/focus-place";
import { PanelShown } from "../../components/KeptPanel";
import { KeymapProvider } from "../../components/KeymapProvider";
import { takesPageKeys, useKeymap, useKeymapScope } from "../../hooks/keymap";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import { outsideAskCard } from "../inbox/ask-card";
import { issueAsk } from "../inbox/inbox-fixture";
import askBody from "../issue-page/threads/fixtures/ask.json";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import commentsBody from "../issue-page/threads/fixtures/comments-in.json";
import agentMessagesBody from "../issue-page/threads/fixtures/messages-none.json";
import { parseIssuePath } from "../refs/page-routes";
import { askQuery, commentQuery } from "../refs/reference-target";
import ThreadsTab from "./ThreadsTab";
import { threadEventsQuery } from "./thread-events";
import { issueAskThreadsQuery, issueCommentThreadsQuery } from "./useIssueThreads";

const ISSUE = {
  key: "CORE-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  title: "Threads of one issue",
};

const WIDE = 1_440;

const COMMENTS = (commentsBody as unknown as CommentThreadPage).threads ?? [];

const AGENT_THREADS =
  movedThreadPage(agentMessagesBody as unknown as MessageThreadPage).threads ?? [];

const WITHDRAWN = "You can no longer see this item.";

const viewport = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

const startWidth = viewport.innerWidth;

const boxWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");

const undo: (() => void)[] = [];

afterEach(() => {
  for (const step of undo.splice(0).reverse()) step();
  if (boxWidth !== undefined) {
    Object.defineProperty(HTMLElement.prototype, "clientWidth", boxWidth);
  }
  viewport.happyDOM.setViewport({ width: startWidth });
});

function page<T>(threads: readonly T[]) {
  return { pageParams: [null], pages: [{ before: null, remaining: 0, threads: [...threads] }] };
}

function commentThread(id: string, minute: number) {
  const first = COMMENTS[0];
  if (first === undefined) throw new Error("the recorded page holds no comment thread");
  return {
    ...first,
    comment: {
      ...first.comment,
      author: { id: "alice", kind: "user" as const },
      body: `The words of thread ${id}`,
      id,
    },
    last_activity_at: new Date(Date.UTC(2026, 10, 26, 12, minute)).toISOString(),
  };
}

const THREADS = [commentThread("c-5", 5), commentThread("c-4", 4), commentThread("c-3", 3)];

function commentRead(id: string): CommentRead {
  const read = commentBody as unknown as CommentRead;
  return { ...read, comment: { ...read.comment, id, issue_key: ISSUE.key } };
}

type ListedAsk = AskRead["ask"] & {
  readonly last_activity_at: string;
  readonly last_reply: null;
  readonly thread: AskRead;
};

function othersAsk(id: string, minute: number): ListedAsk {
  const read = askBody as unknown as AskRead;
  return {
    ...read.ask,
    approval: undefined,
    author: { id: "bob", kind: "user" as const },
    block_artifact: undefined,
    id,
    issue_key: ISSUE.key,
    last_activity_at: new Date(Date.UTC(2026, 10, 26, 12, minute)).toISOString(),
    last_reply: null,
    thread: { ...read, replies: [] },
  };
}

function askWithOptions(id: string, minute: number): ListedAsk {
  const ask = othersAsk(id, minute);
  const options = [{ label: "Leave them out" }, { label: "Keep them" }];
  return { ...ask, options, thread: { ...ask.thread, ask: { ...ask.thread.ask, options } } };
}

function inboxRow({ id, options, question }: ListedAsk): InboxRow {
  return issueAsk({
    id,
    issue: { assignee: "alice", key: ISSUE.key, title: ISSUE.title },
    issue_key: ISSUE.key,
    options,
    question,
  });
}

function askRead(ask: ListedAsk): AskRead {
  return { ...ask.thread, ask } as unknown as AskRead;
}

function absent(): ApiError {
  return new ApiError(404, { error: "not found" });
}

function seededClient(asks: readonly ListedAsk[]): QueryClient {
  const client = new DispatchQueryClient({
    defaultOptions: {
      queries: {
        gcTime: Number.POSITIVE_INFINITY,
        retry: false,
        retryDelay: 0,
        staleTime: Number.POSITIVE_INFINITY,
      },
    },
  });
  undo.push(() => client.clear());
  const replies = { as_of: "2026-11-26T12:00:00Z", limit: 50, offset: 0, rows: [], total: 0 };
  client.setQueryData(
    issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    page(THREADS)
  );
  client.setQueryData(
    issueCommentThreadsQuery(ISSUE.key, { person: "none" }).queryKey,
    page(AGENT_THREADS)
  );
  client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page(asks));
  client.setQueryData(handoffsQuery(ISSUE.key).queryKey, []);
  client.setQueryData(myRepliesOwnerQuery({ issue: ISSUE.key }).queryKey, replies);
  client.setQueryData(dashboardRepliesQuery(ISSUE.key).queryKey, replies);
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(userStateQuery().queryKey, {
    [ISSUE.key]: { dismissed: [], last_read_seq: 1, pinned: false, seq: 0 },
  });
  client.setQueryData(["events", ISSUE.key, "head"], []);
  client.setQueryData(["events", ISSUE.key, "unread-boundary", 1], []);
  client.setQueryData(threadEventsQuery(ISSUE.key).queryKey, { pageParams: [null], pages: [[]] });
  client.setQueryData(issueQuery(ISSUE.key).queryKey, {
    artifacts: [],
    closed_at: null,
    key: ISSUE.key,
    title: ISSUE.title,
  } as unknown as IssueDetails);
  client.setQueryData(["subscribers", ISSUE.key], []);
  for (const thread of THREADS) {
    client.setQueryData(commentQuery(thread.comment.id).queryKey, commentRead(thread.comment.id));
  }
  for (const ask of asks) {
    client.setQueryData(askThreadQuery(ask.id).queryKey, askRead(ask));
    client.setQueryData(askQuery(ask.id).queryKey, askRead(ask));
  }
  return client;
}

function IssueKeys({ priorities }: { readonly priorities: string[] }): ReactNode {
  useKeymapScope("issue");
  useKeymapScope("threads");
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "labels",
      keys: "l",
      label: "Edit labels",
      run: () => priorities.push("labels"),
    },
    {
      effect: "moves nothing",
      id: "set-priority",
      keys: ["0", "1", "2", "3"],
      label: "Set priority P0–P3",
      run: (event) => priorities.push(event.key),
      when: () => !takesPageKeys(document.activeElement) && outsideAskCard(),
    },
  ]);
  return null;
}

function IssueThreads(): ReactNode {
  const { pathname } = useLocation();
  const route = parseIssuePath(pathname);
  return (
    <>
      <output data-testid="address">{pathname}</output>
      <ThreadsTab
        issueKey={ISSUE.key}
        priorities={ISSUE}
        record={route?.kind === "threads" ? route.record : undefined}
        title={ISSUE.title}
      />
    </>
  );
}

function drawThreadsTab({
  asks = [],
  waiting,
  width = WIDE,
}: {
  readonly asks?: readonly ListedAsk[];
  readonly waiting?: readonly ListedAsk[];
  readonly width?: number;
} = {}) {
  viewport.happyDOM.setViewport({ width });
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.hasAttribute("data-issue-threads") ? width : (boxWidth?.get?.call(this) ?? 0);
    },
  });
  const withdrawn = new Map<string, Promise<CommentRead>>();
  const client = seededClient(asks);
  if (waiting !== undefined) {
    client.setQueryData(inboxQuery().queryKey, waiting.map(inboxRow));
  }
  const section = waiting === undefined ? "" : "&section=waiting";
  const cached = (person: "in" | "none"): CommentThreadPage => {
    const listed = client.getQueryData(issueCommentThreadsQuery(ISSUE.key, { person }).queryKey)
      ?.pages[0];
    if (listed === undefined) throw absent();
    return listed;
  };
  let commentList = async () => cached("in");
  const commentLists = spyOn(api, "listCommentThreads").mockImplementation(
    async (_key, narrowing) => (narrowing?.person === "none" ? cached("none") : commentList())
  );
  const reads = [
    commentLists,
    spyOn(api, "listAskThreads").mockImplementation(async () => {
      const listed = client.getQueryData(issueAskThreadsQuery(ISSUE.key).queryKey)?.pages[0];
      if (listed === undefined) throw absent();
      return listed;
    }),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "getIssue").mockImplementation(async () => {
      const issue = client.getQueryData(issueQuery(ISSUE.key).queryKey);
      if (issue === undefined) throw absent();
      return issue;
    }),
    spyOn(api, "getComment").mockImplementation(async (id) => withdrawn.get(id) ?? commentRead(id)),
    spyOn(api, "getAsk").mockImplementation(async (id) => {
      const ask = asks.find((each) => each.id === id);
      if (ask === undefined) throw absent();
      return askRead(ask);
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getHandoff").mockRejectedValue(absent()),
  ];
  undo.push(() => {
    for (const read of reads) read.mockRestore();
  });
  const priorities: string[] = [];
  const routeFor = (mount: number | undefined) => (
    <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads?threads=1${section}`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <PanelShown value={true}>
            <IssueKeys priorities={priorities} />
            {mount === undefined ? null : <IssueThreads key={mount} />}
          </PanelShown>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const drawn = render(routeFor(0));
  const [, , , , commentReads] = reads;
  return {
    answerComments: (answer: () => Promise<CommentThreadPage>) => {
      commentList = answer;
    },
    client,
    commentLists: () =>
      commentLists.mock.calls.filter(([, narrowing]) => narrowing?.person !== "none").length,
    commentReadsOf: (id: string) =>
      commentReads?.mock.calls.filter(([read]) => read === id).length ?? 0,
    listAgain: (threads: readonly string[], listedAsks: readonly string[] = []) =>
      act(() => {
        client.setQueryData(
          issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
          page(THREADS.filter((thread) => threads.includes(thread.comment.id)))
        );
        client.setQueryData(
          issueAskThreadsQuery(ISSUE.key).queryKey,
          page(asks.filter((ask) => listedAsks.includes(ask.id)))
        );
      }),
    comeBack: () => drawn.rerender(routeFor(2)),
    leaveThreads: () => drawn.rerender(routeFor(undefined)),
    remountThreads: () => drawn.rerender(routeFor(1)),
    priorities,
    user: userEvent.setup(),
    withdraw: (id: string, answer: Promise<CommentRead>) => withdrawn.set(id, answer),
    giveBack: (id: string) => withdrawn.delete(id),
  };
}

function withC4(): CommentThreadPage {
  const first = page(THREADS).pages[0];
  if (first === undefined) throw new Error("no comment page");
  return first;
}

function withoutC4(): CommentThreadPage {
  const first = page(THREADS.filter((thread) => thread.comment.id !== "c-4")).pages[0];
  if (first === undefined) throw new Error("no comment page");
  return first;
}

async function refuseHeldComment(tab: ReturnType<typeof drawThreadsTab>, status: number) {
  await waitFor(() => expect(opened()).toBe("c-5"));
  const held = await rowDrawn("reply:c-4");
  act(() => held.focus());
  const refusal = Promise.withResolvers<CommentRead>();
  refusal.promise.catch(() => undefined);
  tab.withdraw("c-4", refusal.promise);
  tab.listAgain(["c-5", "c-3"]);
  await waitFor(() =>
    expect(tab.client.getQueryState(commentQuery("c-4").queryKey)?.fetchStatus).toBe("fetching")
  );
  await act(async () => refusal.reject(new ApiError(status, { error: "item refused" })));
  await waitFor(() => expect(row("reply:c-4"), "the refused row goes").toBeNull());
}

function threadsList(): HTMLElement | null {
  return document.querySelector<HTMLElement>('ul[aria-label="Threads"]');
}

function rowIds(): (string | undefined)[] {
  return [...(threadsList()?.querySelectorAll<HTMLElement>("[data-inbox-row]") ?? [])].map(
    (row) => row.dataset.inboxRow
  );
}

function row(id: string): HTMLElement | null {
  return threadsList()?.querySelector<HTMLElement>(`[data-inbox-row="${CSS.escape(id)}"]`) ?? null;
}

async function rowDrawn(id: string): Promise<HTMLElement> {
  return waitFor(() => {
    const drawn = row(id);
    if (drawn === null) throw new Error(`the list draws no row ${id}`);
    return drawn;
  });
}

function focusedRow(): string | null {
  return (
    document.activeElement?.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? null
  );
}

function opened(): string | undefined {
  const route = parseIssuePath(screen.getByTestId("address").textContent ?? "");
  return route?.kind === "threads" ? route.record : undefined;
}

function pane(): HTMLElement | null {
  return screen.queryByTestId("inbox-pane-scroller");
}

function option(name: RegExp): HTMLInputElement {
  return screen.getByRole<HTMLInputElement>("radio", { name });
}

test("the Threads tab draws its list and pane with the shared ListPane", async () => {
  drawThreadsTab();
  await waitFor(() => expect(opened()).toBe("c-5"));
  await rowDrawn("reply:c-5");
  const list = threadsList();
  const shown = await screen.findByTestId("inbox-pane-scroller");
  const frame = [...document.querySelectorAll("section")].find(
    (section) => list !== null && section.contains(list) && section.contains(shown)
  );
  expect(
    frame,
    "the list and pane frame's region, around both the list and the pane"
  ).toBeDefined();
  expect(frame?.getAttribute("aria-label")).toBeTruthy();
});

test("with a question open beside the list and the focus on the page body, a digit picks its option and writes no priority", async () => {
  const tab = drawThreadsTab({ asks: [askWithOptions("ask-1", 6)] });
  await waitFor(() => expect(opened()).toBe("ask-1"));
  await waitFor(() => expect(option(/Keep them/).checked).toBe(false));
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  expect(document.activeElement).toBe(document.body);
  await tab.user.keyboard("2");
  await afterFrameAndTasks();
  expect(tab.priorities, "the issue's priority writes").toEqual([]);
  expect(opened()).toBe("ask-1");
  await waitFor(() => expect(option(/Keep them/).checked).toBe(true));
});

test("with a question open beside the list, a digit on a row with no options picks the open question's option and writes no priority", async () => {
  const tab = drawThreadsTab({ asks: [askWithOptions("ask-1", 6)] });
  await waitFor(() => expect(opened()).toBe("ask-1"));
  await waitFor(() => expect(option(/Keep them/).checked).toBe(false));
  const comment = await rowDrawn("reply:c-4");
  act(() => comment.focus());
  await tab.user.keyboard("2");
  await afterFrameAndTasks();
  expect(tab.priorities, "the issue's priority writes").toEqual([]);
  expect(opened()).toBe("ask-1");
  await waitFor(() => expect(option(/Keep them/).checked).toBe(true));
  expect(focusedRow()).toBe("reply:c-4");
});

test("a focused row that another session takes out of the list stays in its place under the focus, with its words", async () => {
  const tab = drawThreadsTab();
  await waitFor(() => expect(opened()).toBe("c-5"));
  const held = await rowDrawn("reply:c-4");
  act(() => held.focus());
  expect(rowIds()).toEqual(["reply:c-5", "reply:c-4", "reply:c-3"]);
  await waitFor(() => expect(held.textContent).toContain("The words of thread c-4"));
  const words = held.textContent;

  tab.listAgain(["c-5", "c-3"]);
  await afterFrameAndTasks();

  expect(rowIds(), "the rows after the list's read without c-4").toEqual([
    "reply:c-5",
    "reply:c-4",
    "reply:c-3",
  ]);
  expect(focusedRow()).toBe("reply:c-4");
  expect(row("reply:c-4")?.textContent).toBe(words);
  expect(opened()).toBe("c-5");
});

test("an answer sent in the pane keeps the question's row in place and holds its Send while the write is out, though the list's read drops the row", async () => {
  const out = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => out.promise);
  const question = askWithOptions("ask-1", 6);
  const tab = drawThreadsTab({ asks: [question] });
  try {
    await waitFor(() => expect(opened()).toBe("ask-1"));
    await tab.user.click(await waitFor(() => option(/Keep them/)));
    const send = screen.getByRole<HTMLButtonElement>("button", { name: "Answer" });
    act(() => send.focus());
    await tab.user.keyboard("{Enter}");
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));

    tab.listAgain(["c-5", "c-4", "c-3"]);
    await afterFrameAndTasks();

    expect(rowIds(), "the rows while the answer is out").toEqual([
      "ask-1",
      "reply:c-5",
      "reply:c-4",
      "reply:c-3",
    ]);
    expect(opened()).toBe("ask-1");
    expect(option(/Keep them/).checked).toBe(true);
    const held = screen.getByRole<HTMLButtonElement>("button", { name: /^Answer/ });
    expect(heldNotDisabled(held, "Answer")).toBe(true);
    expect(document.activeElement).toBe(held);
    await tab.user.keyboard("{Enter}");
    await tab.user.click(held);
    expect(answerAsk).toHaveBeenCalledTimes(1);

    await act(async () => out.resolve({ ...question, state: "answered" } as unknown as Ask));
    await afterFrameAndTasks();
    expect(document.activeElement, "the focus after the write answers").not.toBe(document.body);
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    out.resolve({ ...question, state: "answered" } as unknown as Ask);
  }
});

test("an answer out keeps its question's row in place after the reader opens another row, and the row goes once the write lands", async () => {
  const out = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => out.promise);
  const question = askWithOptions("ask-1", 6);
  const tab = drawThreadsTab({ asks: [question] });
  try {
    await waitFor(() => expect(opened()).toBe("ask-1"));
    await tab.user.click(await waitFor(() => option(/Keep them/)));
    await tab.user.click(screen.getByRole<HTMLButtonElement>("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    tab.listAgain(["c-5", "c-4", "c-3"]);
    await afterFrameAndTasks();

    await tab.user.click(await rowDrawn("reply:c-4"));
    await waitFor(() => expect(opened()).toBe("c-4"));
    await afterFrameAndTasks();
    expect(rowIds(), "the rows while the answer is out and another row is open").toEqual([
      "ask-1",
      "reply:c-5",
      "reply:c-4",
      "reply:c-3",
    ]);

    await act(async () => out.resolve({ ...question, state: "answered" } as unknown as Ask));
    await afterFrameAndTasks();
    expect(rowIds(), "the rows once the answer lands").toEqual([
      "reply:c-5",
      "reply:c-4",
      "reply:c-3",
    ]);
    expect(answerAsk).toHaveBeenCalledTimes(1);
  } finally {
    out.resolve({ ...question, state: "answered" } as unknown as Ask);
  }
});

test("a held row under the focus whose item read answers 403 loses its words, and the pane says the reader can no longer see it", async () => {
  const tab = drawThreadsTab();
  await waitFor(() => expect(opened()).toBe("c-5"));
  act(() => row("reply:c-5")?.focus());
  await tab.user.keyboard("j");
  await waitFor(() => expect(opened()).toBe("c-4"));
  expect(focusedRow()).toBe("reply:c-4");
  expect(pane()).not.toBeNull();

  const refusal = Promise.withResolvers<CommentRead>();
  tab.withdraw("c-4", refusal.promise);
  tab.listAgain(["c-5", "c-3"]);
  await act(async () => {
    void tab.client.invalidateQueries({ queryKey: commentQuery("c-4").queryKey });
  });
  await afterFrameAndTasks();
  expect(screen.queryByText(WITHDRAWN), "before the item read answers").toBeNull();
  const listsBefore = tab.commentLists();

  await act(async () =>
    refusal.reject(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }))
  );
  await waitFor(() =>
    expect(
      tab.client.getQueryState(commentQuery("c-4").queryKey)?.status,
      "the item read of c-4 after the 403"
    ).toBe("error")
  );
  await waitFor(
    () => expect(pane()?.textContent ?? "", "the pane after the 403").toContain(WITHDRAWN),
    { timeout: 5_000 }
  );
  expect(row("reply:c-4"), "the withdrawn row").toBeNull();
  expect(document.body.textContent).not.toContain("The words of thread c-4");
  for (let step = 0; step < 5; step += 1) await afterFrameAndTasks();
  expect(tab.commentLists(), "one list read for the refusal of the open row").toBe(listsBefore + 1);
});

for (const kind of ["comment", "question"] as const) {
  for (const status of [403, 404]) {
    test(`a ${kind} opened under All that Mine does not list says in its pane that the reader can no longer see it once its read is refused with ${status}`, async () => {
      const question = othersAsk("ask-1", 6);
      const open = kind === "comment" ? "c-4" : "ask-1";
      const tab = drawThreadsTab({ asks: [question] });
      const refusedWith = (error: ApiError) => {
        const lost = Promise.reject<never>(error);
        lost.catch(() => undefined);
        return lost;
      };
      tab.withdraw("ask-1", refusedWith(absent()));
      tab.client.setQueryData(
        issueCommentThreadsQuery(ISSUE.key, { author: "alice", person: "in" }).queryKey,
        page([])
      );
      tab.client.setQueryData(issueAskThreadsQuery(ISSUE.key, "alice").queryKey, page([]));
      await tab.user.click(await rowDrawn(kind === "comment" ? "reply:c-4" : "ask-1"));
      await waitFor(() => expect(opened()).toBe(open));
      const mine = screen.getByRole("button", { name: "Mine" });
      await tab.user.click(mine);
      await waitFor(() => expect(rowIds()).toEqual([]));
      await act(afterFrameAndTasks);
      expect(pane()).toHaveTextContent(
        kind === "comment" ? "The list should name the daemon" : question.question
      );

      const refused = new ApiError(status, { error: "refused" });
      tab.withdraw(open, refusedWith(refused));
      const asks = spyOn(api, "getAsk").mockRejectedValue(refused);
      undo.push(() => asks.mockRestore());
      await act(async () => {
        for (const { queryKey } of [
          commentQuery("c-4"),
          askQuery("ask-1"),
          askThreadQuery("ask-1"),
        ]) {
          await tab.client.invalidateQueries({ queryKey });
        }
      });
      await waitFor(() => expect(pane()?.textContent).toBe(WITHDRAWN));
      for (let step = 0; step < 5; step += 1) await act(afterFrameAndTasks);
      expect(pane()?.textContent).toBe(WITHDRAWN);
      expect(opened()).toBe(open);
      expect(mine).toHaveFocus();
    });
  }
}

test("beside the list, j moves from the first row, Enter puts the caret in the open question, and Escape gives the focus back to its row", async () => {
  const tab = drawThreadsTab({ asks: [othersAsk("ask-1", 6)] });
  await waitFor(() => expect(opened()).toBe("ask-1"));
  const first = await rowDrawn("ask-1");
  act(() => first.focus());
  await tab.user.keyboard("j");
  expect(opened()).toBe("c-5");
  expect(focusedRow()).toBe("reply:c-5");
  await tab.user.keyboard("k");
  expect(opened()).toBe("ask-1");
  expect(focusedRow()).toBe("ask-1");
  await tab.user.keyboard("{Enter}");
  const box = await screen.findByRole("textbox", { name: "Your answer" });
  await waitFor(() => expect(document.activeElement).toBe(box));
  await tab.user.keyboard("{Escape}");
  expect(focusedRow()).toBe("ask-1");
  expect(opened()).toBe("ask-1");
  expect(tab.priorities).toEqual([]);
});

test("with a thread open beside the list, l from a focused row and from the page's body goes into the open thread", async () => {
  const tab = drawThreadsTab();
  await waitFor(() => expect(opened()).toBe("c-5"));
  const first = await rowDrawn("reply:c-5");
  const scroller = await screen.findByTestId("inbox-pane-scroller");
  act(() => first.focus());
  await tab.user.keyboard("l");
  expect(document.activeElement, "l on a focused row").toBe(scroller);
  expect(tab.priorities).toEqual([]);
  act(() => scroller.blur());
  expect(document.activeElement).toBe(document.body);
  await tab.user.keyboard("l");
  expect(tab.priorities, "no Edit labels on body while thread is open").toEqual([]);
  expect(document.activeElement).toBe(scroller);
});

test("a held row whose read is refused goes, and a list answer from before the refusal brings it back neither in this mount nor after the tab mounts again", async () => {
  const tab = drawThreadsTab();
  await waitFor(() => expect(opened()).toBe("c-5"));
  const old = await rowDrawn("reply:c-4");
  act(() => old.focus());
  const refusal = Promise.withResolvers<CommentRead>();
  tab.withdraw("c-4", refusal.promise);
  const earlierList = Promise.withResolvers<CommentThreadPage>();
  const listsBefore = tab.commentLists();
  tab.answerComments(() =>
    tab.commentLists() === listsBefore + 1 ? earlierList.promise : Promise.resolve(withoutC4())
  );
  const olderRead: Promise<unknown>[] = [];
  await act(async () => {
    olderRead.push(
      tab.client.fetchInfiniteQuery({
        ...issueCommentThreadsQuery(ISSUE.key, { person: "in" }),
        staleTime: 0,
      })
    );
  });
  await waitFor(() => expect(tab.commentLists()).toBe(listsBefore + 1));
  tab.listAgain(["c-5", "c-3"]);
  await afterFrameAndTasks();
  expect(row("reply:c-4"), "held row before the refusal").not.toBeNull();
  await act(async () => refusal.reject(new ApiError(403, { error: "forbidden" })));
  const query = commentQuery("c-4").queryKey;
  await waitFor(() => expect(tab.client.getQueryState(query)?.status).toBe("error"));
  await waitFor(() => expect(row("reply:c-4"), "403 removes the held row").toBeNull());
  expect(opened()).toBe("c-5");
  await waitFor(() => expect(tab.commentLists(), "the list is read again").toBe(listsBefore + 2));
  await act(async () => {
    earlierList.resolve(withC4());
    await olderRead[0];
  });
  await afterFrameAndTasks();
  expect(rowIds(), "old list words after the refusal").not.toContain("reply:c-4");

  tab.remountThreads();
  await rowDrawn("reply:c-5");
  await rowDrawn("reply:c-3");
  await afterFrameAndTasks();
  expect(rowIds(), "old list words after the Threads tab mounts again").not.toContain("reply:c-4");
  expect(tab.commentLists(), "one list read for the refusal").toBe(listsBefore + 2);
});

test("a held row whose read is refused after the reader left the Threads tab stays out of the list when they come back, and the list read that was out at the leave lands nothing", async () => {
  const tab = drawThreadsTab();
  await waitFor(() => expect(opened()).toBe("c-5"));
  const old = await rowDrawn("reply:c-4");
  act(() => old.focus());
  const refusal = Promise.withResolvers<CommentRead>();
  tab.withdraw("c-4", refusal.promise);
  const earlierList = Promise.withResolvers<CommentThreadPage>();
  const listsBefore = tab.commentLists();
  tab.answerComments(() =>
    tab.commentLists() === listsBefore + 1 ? earlierList.promise : Promise.resolve(withoutC4())
  );
  const olderRead: Promise<unknown>[] = [];
  await act(async () => {
    olderRead.push(
      tab.client.fetchInfiniteQuery({
        ...issueCommentThreadsQuery(ISSUE.key, { person: "in" }),
        staleTime: 0,
      })
    );
  });
  await waitFor(() => expect(tab.commentLists()).toBe(listsBefore + 1));
  tab.listAgain(["c-5", "c-3"]);
  await afterFrameAndTasks();
  expect(row("reply:c-4"), "held row before the reader leaves").not.toBeNull();
  const query = commentQuery("c-4").queryKey;
  expect(tab.client.getQueryState(query)?.fetchStatus, "the held row's read is out").toBe(
    "fetching"
  );

  tab.leaveThreads();
  expect(threadsList(), "the Threads tab is gone").toBeNull();
  await act(async () => refusal.reject(new ApiError(403, { error: "forbidden" })));
  await waitFor(() => expect(tab.client.getQueryState(query)?.status).toBe("error"));

  tab.comeBack();
  await rowDrawn("reply:c-5");
  await rowDrawn("reply:c-3");
  await waitFor(() =>
    expect(tab.commentLists(), "the new mount reads the list").toBe(listsBefore + 2)
  );
  await act(async () => {
    earlierList.resolve(withC4());
    await olderRead[0];
  });
  await afterFrameAndTasks();
  expect(rowIds(), "old list words after the refusal and the new mount").not.toContain("reply:c-4");
});

for (const [status, situation] of [
  [403, "access comes back"],
  [404, "a 404 clears"],
] as const) {
  test(`a comment withdrawn by a ${status} is drawn again from a fresh list read alone when ${situation}, with no read of its own`, async () => {
    const tab = drawThreadsTab();
    await refuseHeldComment(tab, status);
    tab.leaveThreads();
    tab.giveBack("c-4");
    tab.answerComments(async () => withC4());
    await act(async () => {
      await tab.client.fetchInfiniteQuery({
        ...issueCommentThreadsQuery(ISSUE.key, { person: "in" }),
        staleTime: 0,
      });
    });
    const readsBefore = tab.commentReadsOf("c-4");
    tab.comeBack();
    await rowDrawn("reply:c-5");
    await rowDrawn("reply:c-4");
    await afterFrameAndTasks();
    expect(tab.commentReadsOf("c-4"), "no read of the item").toBe(readsBefore);
  });
}

test("a comment withdrawn in a mounted tab is drawn again when a fresh list read lists it", async () => {
  const tab = drawThreadsTab();
  await refuseHeldComment(tab, 403);
  tab.giveBack("c-4");
  tab.answerComments(async () => withC4());
  await act(async () => {
    await tab.client.refetchQueries({
      queryKey: issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    });
  });
  await rowDrawn("reply:c-4");
});

test("after another person signs in on the same tab, the register and the lists hold nothing of the one before, and the new reader sees the row", async () => {
  const tab = drawThreadsTab();
  const before = tab.client
    .getQueryCache()
    .getAll()
    .flatMap((query) =>
      query.queryKey[0] === "comment" || query.queryKey[0] === "whoami"
        ? []
        : [[query.queryKey, query.state.data] as const]
    );
  await refuseHeldComment(tab, 403);
  tab.leaveThreads();
  act(() => removeReaderReads(tab.client));
  expect(keepItemRefusals(tab.client).refused("comment:c-4"), "the register").toBe(false);
  expect(
    tab.client.getQueryData(issueCommentThreadsQuery(ISSUE.key, { person: "in" }).queryKey),
    "the list"
  ).toBeUndefined();
  for (const [key, data] of before) tab.client.setQueryData(key, data);
  tab.client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "bob" });
  tab.giveBack("c-4");
  tab.answerComments(async () => withC4());
  tab.comeBack();
  await rowDrawn("reply:c-5");
  await rowDrawn("reply:c-4");
});

test("a server that keeps listing a comment whose read it refuses gets one more list read, and then nothing reads the row again", async () => {
  const tab = drawThreadsTab();
  await waitFor(() => expect(opened()).toBe("c-5"));
  const held = await rowDrawn("reply:c-4");
  act(() => held.focus());
  const refusal = Promise.withResolvers<CommentRead>();
  refusal.promise.catch(() => undefined);
  tab.withdraw("c-4", refusal.promise);
  tab.answerComments(async () => withC4());
  const readsBefore = tab.commentReadsOf("c-4");
  tab.listAgain(["c-5", "c-3"]);
  await waitFor(() => expect(tab.commentReadsOf("c-4")).toBe(readsBefore + 1));
  const listsBefore = tab.commentLists();
  await act(async () => refusal.reject(new ApiError(403, { error: "forbidden" })));
  await waitFor(() => expect(tab.commentLists()).toBe(listsBefore + 1));
  await rowDrawn("reply:c-4");
  for (let step = 0; step < 5; step += 1) await afterFrameAndTasks();
  expect(tab.commentLists(), "list reads").toBe(listsBefore + 1);
  expect(tab.commentReadsOf("c-4"), "reads of the row").toBe(readsBefore + 1);
  expect(rowIds()).toEqual(["reply:c-5", "reply:c-4", "reply:c-3"]);
});

function repliedTo(id: string, reply: string): CommentRead["comment"] {
  return { ...commentRead("c-5").comment, body: "Thanks.", id: reply, reply_to: id };
}

async function openedAlone(tab: ReturnType<typeof drawThreadsTab>, width: number, id: string) {
  if (width !== WIDE) await tab.user.click(await rowDrawn(id === "ask-1" ? id : `reply:${id}`));
  await waitFor(() => expect(opened()).toBe(id));
}

async function refuseOpened(tab: ReturnType<typeof drawThreadsTab>, id: string) {
  const refused = new ApiError(403, { code: "FORBIDDEN", error: "forbidden" });
  const lost = Promise.reject<never>(refused);
  lost.catch(() => undefined);
  tab.withdraw(id, lost);
  const asks = spyOn(api, "getAsk").mockImplementation(async () => {
    throw refused;
  });
  undo.push(() => asks.mockRestore());
  tab.listAgain(["c-5", "c-4", "c-3"].filter((each) => each !== id));
  await act(afterFrameAndTasks);
  await act(async () => {
    await tab.client.invalidateQueries({ queryKey: commentQuery("c-5").queryKey });
    await tab.client.invalidateQueries({ queryKey: askThreadQuery("ask-1").queryKey });
  });
  await act(afterFrameAndTasks);
}

for (const width of [WIDE, 1_000]) {
  for (const sends of ["reply", "answer"] as const) {
    for (const order of ["before it lands", "after it landed"] as const) {
      test(`at ${width} px, a thread refused after the reader sent its ${sends}, ${order}, leaves the focus in the pane`, async () => {
        const out = Promise.withResolvers<never>();
        const question = askWithOptions("ask-1", 6);
        const sent = (
          sends === "answer" ? answerAskAnswers() : answerIssueComments()
        ).mockReturnValue(out.promise);
        const id = sends === "answer" ? "ask-1" : "c-5";
        const tab = drawThreadsTab({ asks: sends === "answer" ? [question] : [], width });
        await openedAlone(tab, width, id);
        if (sends === "answer") {
          await tab.user.click(await waitFor(() => option(/Keep them/)));
        } else {
          await tab.user.click(await screen.findByRole("textbox", { name: /Reply/ }));
          await tab.user.paste("Thanks.");
        }
        act(() =>
          screen.getByRole("button", { name: sends === "answer" ? "Answer" : "Send" }).focus()
        );
        await tab.user.keyboard("{Enter}");
        await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
        const land = async () => {
          const answer =
            sends === "answer" ? { ...question, state: "answered" } : repliedTo("c-5", "r-1");
          await act(async () => out.resolve(answer as never));
          await act(afterFrameAndTasks);
        };
        if (order === "after it landed") await land();

        await refuseOpened(tab, id);
        if (order === "before it lands") {
          expect(screen.getByText(WITHDRAWN)).toBeVisible();
          expect(pane()).toHaveFocus();
          await land();
        }

        const pageHolds = pane() ?? document.querySelector('section[aria-label="Issue threads"]');
        expect(pageHolds).toHaveFocus();
      });
    }
  }

  for (const typesOn of [false, true]) {
    test(`at ${width} px, a thread refused under a reader who ${typesOn ? "typed on after a save" : "saved nothing"} moves no focus`, async () => {
      const sent = answerIssueComments().mockResolvedValue(repliedTo("c-5", "r-1") as never);
      const tab = drawThreadsTab({ width });
      await openedAlone(tab, width, "c-5");
      await tab.user.click(await screen.findByRole("textbox", { name: /Reply/ }));
      if (typesOn) {
        await tab.user.paste("Thanks.");
        await tab.user.keyboard("{Control>}{Enter}{/Control}");
        await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
        await act(afterFrameAndTasks);
        await tab.user.click(screen.getByRole("textbox", { name: /Reply/ }));
        await tab.user.keyboard("And one more");
      }

      await waitFor(() => expect(pressArmed(), "the click is over").toBe(false));
      await refuseOpened(tab, "c-5");

      expect(screen.getByText(WITHDRAWN)).toBeVisible();
      expect(document.body).toHaveFocus();
    });
  }
}

for (const width of [WIDE, 800, 390]) {
  for (const by of ["the button", "Control+Enter"] as const) {
    test(`at ${width} px, a new thread sent with ${by} gets the focus once its slow read draws it`, async () => {
      const sent = answerIssueComments().mockResolvedValue({
        ...commentRead("c-9").comment,
        body: "A new thread.",
      } as never);
      const people = spyOn(api, "getIssueCollaborators").mockResolvedValue({
        agents: [],
        issue_key: ISSUE.key,
        legion_registry: "ok",
        people: [],
      } as never);
      undo.push(() => people.mockRestore());
      const tab = drawThreadsTab({ width });
      const read = Promise.withResolvers<CommentRead>();
      await rowDrawn("reply:c-5");
      tab.withdraw("c-9", read.promise);
      await tab.user.click(screen.getByRole("button", { name: "New thread" }));
      await tab.user.click(await screen.findByRole("textbox", { name: /comment/i }));
      await tab.user.paste("A new thread.");
      if (by === "the button") {
        const send = document.activeElement
          ?.closest("form")
          ?.querySelector<HTMLElement>('button[type="submit"]');
        act(() => send?.focus());
        await tab.user.keyboard("{Enter}");
      } else {
        await tab.user.keyboard("{Control>}{Enter}{/Control}");
      }
      await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
      await act(afterFrameAndTasks);
      expect(document.body).not.toHaveFocus();

      await act(async () => read.resolve(commentRead("c-9")));
      await act(afterFrameAndTasks);
      expect(opened()).toBe("c-9");
      expect(pane()).toHaveFocus();
    });
  }
}

for (const key of ["1", "y"]) {
  test(`in the single list, ${key} on a question's row puts the focus in the question it opens, also while the question is read`, async () => {
    const asked = askWithOptions("ask-1", 6);
    const tab = drawThreadsTab({ asks: [asked], width: 800 });
    const question = await rowDrawn("ask-1");
    const read = Promise.withResolvers<AskRead>();
    const reads = spyOn(api, "getAsk").mockReturnValue(read.promise);
    undo.push(() => reads.mockRestore());
    act(() => {
      tab.client.removeQueries({ queryKey: askThreadQuery("ask-1").queryKey });
      tab.client.removeQueries({ queryKey: askQuery("ask-1").queryKey });
      question.focus();
    });
    await tab.user.keyboard(key);

    await waitFor(() => expect(opened()).toBe("ask-1"));
    expect(pane()).toHaveFocus();
    await act(async () => read.resolve(askRead(asked)));
    if (key === "1") await waitFor(() => expect(option(/Leave them out/).checked).toBe(true));
    else expect(await navigator.clipboard.readText()).toContain("ask-1");
    expect(pane()).toHaveFocus();
  });
}

for (const key of ["1", "h"]) {
  test(`in the single list of Waiting on me, ${key} on a question's row acts on the question once its read draws the pane anew`, async () => {
    const asked = askWithOptions("ask-1", 6);
    const tab = drawThreadsTab({ waiting: [asked], width: 800 });
    const question = await rowDrawn("ask-1");
    const read = Promise.withResolvers<AskRead>();
    const reads = spyOn(api, "getAsk").mockReturnValue(read.promise);
    undo.push(() => reads.mockRestore());
    act(() => question.focus());
    await tab.user.keyboard(key);

    await waitFor(() => expect(opened()).toBe("ask-1"));
    const unread = pane();
    expect(unread).toHaveFocus();
    await act(async () => read.resolve(askRead(asked)));
    await waitFor(() => expect(pane(), "the read draws another pane").not.toBe(unread));
    if (key === "1") {
      await waitFor(() => expect(option(/Leave them out/).checked).toBe(true));
      expect(pane()).toHaveFocus();
    } else {
      await waitFor(() => expect(document.activeElement).toHaveAccessibleName(/^Snooze /));
    }
  });
}
