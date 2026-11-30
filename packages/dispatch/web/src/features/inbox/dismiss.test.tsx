/**
 * The Inbox's **Dismiss**: what one press sends, what it takes off the page before the server
 * answers, what it puts back when the server refuses, and the `e` and the bulk bar that press it
 * (INFRA-450).
 */

import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import {
  QueryClient,
  QueryClientProvider,
  useInfiniteQuery,
  useQuery,
} from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { realClock, settle } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { answerAskSnoozes, answerInboxDismisses } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import {
  dismissedThreadsQuery,
  inboxQuery,
  inboxThreadsQuery,
  myRepliesCountQuery,
  myRepliesKey,
  whoAmIQuery,
} from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type {
  DispatchEvent,
  InboxRow,
  IssueDetails,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { stoppedWriteNote } from "../writes/keyed-write";
import { DismissControl, RowDismissContext } from "./DismissControl";
import { Inbox } from "./Inbox";
import { issueAsk } from "./inbox-fixture";
import {
  dismissesThread,
  dismissRefusalText,
  dismissThreadRow,
  inboxDismissBody,
  useInboxDismiss,
} from "./useInboxDismiss";

// A thread row's checkbox is named after its subject's plain-text reading (`PlainText`), which
// reads nothing until the lazy Markdown engine has loaded, and the rows find each checkbox by that
// name. So the file loads the engine before its first row, in whatever order the rows run.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** What a press carries for one of this file's Reply rows: the version the fixture draws them
 *  at, which every row of it shares. */
const SEEN = { version: replyRow("c1").version };

const AS_OF = "2026-10-12T02:00:00Z";

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

function threadsRead(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return { as_of: AS_OF, limit: 0, offset: 0, rows: [...rows], total: rows.length };
}

/** A client holding everything the Inbox reads, with `asks` open and `rows` in the Inbox's own
 *  thread read. The refetch a landed press triggers is answered from the same rows. */
function seeded(rows: readonly MyReplyRow[], asks: readonly InboxRow[] = []): QueryClient {
  restores.push(spyOn(api, "getCredentialPending").mockResolvedValue({ pending: [] }));
  restores.push(spyOn(api, "listMyReplies").mockResolvedValue(threadsRead(rows)));
  restores.push(spyOn(api, "getMyAgentState").mockResolvedValue({}));
  // The reading column reads the issue behind the thread row it is on, with that issue's
  // comments and subscribers: answered here, since no test of this file asserts them.
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
  restores.push(spyOn(api, "listComments").mockResolvedValue([]));
  restores.push(spyOn(api, "getIssueSubscribers").mockResolvedValue([]));
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxQuery().queryKey, [...asks]);
  client.setQueryData(inboxThreadsQuery().queryKey, threadsRead(rows));
  client.setQueryData(myRepliesCountQuery().queryKey, rows.length);
  return client;
}

function renderInbox(client: QueryClient, address = "/"): void {
  render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Inbox />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function rowIds(): string[] {
  return [...document.querySelectorAll("[data-inbox-row]")].map(
    (row) => row.getAttribute("data-inbox-row") ?? ""
  );
}

test("the body names either the rows with what the page drew in each or the list's narrowing with its read mark", () => {
  // A dismissal names every row it changes with what the page drew in it, per kind: a Reply
  // row's own version, and an Agent row's newest session reply with the ids it drew as unread,
  // which is what keeps the press from burying a write the page never drew.
  const reply = replyRow("c1");
  const agent = plannerAgentRow();
  expect(inboxDismissBody({ rows: [dismissThreadRow(reply), dismissThreadRow(agent)] })).toEqual({
    seen_replies: {
      "agent:message-1": { newest_reply: "reply-1", unread_replies: ["reply-1"] },
      "reply:c1": { version: reply.version },
    },
    threads: ["reply:c1", "agent:message-1"],
  });
  // A restore draws the rows back rather than burying anything, so it carries nothing: the
  // route refuses a restore that names any.
  expect(inboxDismissBody({ restore: true, rows: [dismissThreadRow(reply)] })).toEqual({
    restore: true,
    threads: ["reply:c1"],
  });
  // **Select all** of the paged view: the ids are not all loaded, so the narrowing and the list's
  // own `as_of` go instead - never both, which the route refuses - and it carries nothing drawn
  // either, the server drawing the rows itself there.
  expect(inboxDismissBody({ filters: { type: ["reply"] }, through: AS_OF })).toEqual({
    dismiss_through: AS_OF,
    kind: ["reply"],
  });
});

test("a press under the narrowing changes the threads the list answers at or before its mark", () => {
  const body = inboxDismissBody({ filters: {}, through: AS_OF });
  const row = replyRow("c1");
  expect(dismissesThread(row, body)).toBe(true);
  // Written in since the mark: the reader has not seen that write, so the press leaves it.
  expect(
    dismissesThread({ ...row, reply: { ...row.reply, created_at: "2026-10-12T03:00:00Z" } }, body)
  ).toBe(false);
  // By id, the narrowing says nothing: the ids alone decide.
  expect(dismissesThread(row, inboxDismissBody({ rows: [dismissThreadRow(row)] }))).toBe(true);
  expect(dismissesThread(row, inboxDismissBody({ rows: [dismissThreadRow(replyRow("c9"))] }))).toBe(
    false
  );
});

test("the row's Dismiss sends the row's own id and drawn version and takes it out of the list at once", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  const settle = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(settle.promise);
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  const control = document.querySelector<HTMLElement>('[data-inbox-dismiss="reply:c1"]');
  await user.click(control as HTMLElement);

  // At once, with the request still out: the row is gone and the shared unread count has dropped
  // by the one unread row it took.
  await waitFor(() => expect(rowIds()).toEqual(["reply:c9"]));
  expect(dismissed.mock.calls[0]?.[0]).toEqual({
    seen_replies: { "reply:c1": SEEN },
    threads: ["reply:c1"],
  });
  settle.resolve({ dismissed: 1 });
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
});

test.each([
  {
    action: "Dismiss",
    busy: "Dismissing…",
    restore: false,
    title: "Dismiss keeps the focus while the dismissal runs",
  },
  {
    action: "Move to Inbox",
    busy: "Moving…",
    restore: true,
    title: "Move to Inbox keeps the focus while the move runs",
  },
] as const)("$title", async ({ action, busy, restore }) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const dismissed = answerInboxDismisses().mockReturnValue(answer.promise);
  const thread = replyRow("c1");
  const client = seeded(restore ? [] : [thread]);

  // Keep the control mounted to test its hold separately from the list's optimistic removal.
  function RowControl(): ReactNode {
    const dismiss = useInboxDismiss();
    return (
      <RowDismissContext
        value={{
          dismiss: (row) => dismiss.submit({ restore, rows: [row] }),
          pending: dismiss.pending,
          show: restore ? "dismissed" : "inbox",
        }}
      >
        <DismissControl shown thread={thread} />
      </RowDismissContext>
    );
  }

  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <RowControl />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const name = `${action}: Root`;
    const button = await screen.findByRole("button", { name });
    await pressHeld(user, button, { name, sent: () => dismissed.mock.calls.length });
    expect(button).toHaveAccessibleName(`${busy}: Root`);
  } finally {
    await act(async () => answer.resolve({ dismissed: 1 }));
    view.unmount();
    client.clear();
  }
});

// The rows above keep `DismissControl` mounted on purpose. On the Inbox itself the press takes
// the row out at once, with the control the reader pressed, so the focus falls to the page body
// while the dismissal runs: measured in Chromium against the real server, `document.activeElement`
// is BODY after a keyboard Dismiss, whether the list empties or another thread stays. R1 of the
// spec asks that the reader's focus survive the press; with the control gone, it has to land
// somewhere in the Inbox, not on the body.
test.each([
  { action: "Dismiss", address: "/", restore: false },
  { action: "Move to Inbox", address: "/?show=dismissed", restore: true },
] as const)(
  "on the Inbox, a keyboard $action keeps the focus off the page body while it runs",
  async ({ address, restore }) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<{ dismissed: number }>();
    const dismissed = answerInboxDismisses().mockReturnValue(answer.promise);
    const rows = [replyRow("c1"), replyRow("c9")];
    const client = seeded(restore ? [] : rows);
    if (restore) {
      client.setQueryData(dismissedThreadsQuery().queryKey, {
        pageParams: [undefined],
        pages: [threadsRead(rows)],
      });
    }
    renderInbox(client, address);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
      const control = document.querySelector<HTMLElement>('[data-inbox-dismiss="reply:c1"]');
      if (control === null) throw new Error("no control for reply:c1");
      act(() => control.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(rowIds()).toEqual(["reply:c9"]));
      expect(document.activeElement?.tagName).not.toBe("BODY");
    } finally {
      stopFocusFixup();
      await act(async () => answer.resolve({ dismissed: 1 }));
    }
  }
);

test.each([
  {
    hasNext: true,
    title: "on the Inbox, a keyboard Dismiss gives the focus to the thread now at its place",
  },
  {
    hasNext: false,
    title:
      "on the Inbox, a keyboard Dismiss of the last thread gives the focus to the Inbox's fallback",
  },
])("$title", async ({ hasNext }) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const dismissed = answerInboxDismisses().mockReturnValue(answer.promise);
  const rows = [replyRow("c1"), ...(hasNext ? [replyRow("c9", { subject: "Second thread" })] : [])];
  const client = seeded(rows);
  renderInbox(client);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const control = await screen.findByRole("button", { name: "Dismiss: Root" });
    expect(rowIds()).toEqual(hasNext ? ["reply:c1", "reply:c9"] : ["reply:c1"]);
    act(() => control.focus());
    await user.keyboard("{Enter}");

    await waitFor(() => expect(rowIds()).toEqual(hasNext ? ["reply:c9"] : []));
    expect(dismissed).toHaveBeenCalledTimes(1);
    const landing = hasNext
      ? screen.getByRole("link", { name: "Second thread" }).closest("[data-inbox-row]")
      : screen.getByTestId("inbox-list");
    expect(landing).toHaveFocus();
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve({ dismissed: 1 }));
    cleanup();
    client.clear();
  }
});

test("a refused dismiss puts the row back where it stood and says so", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockRejectedValue(new ApiError(404, { error: "not found" }));
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(document.querySelector('[data-inbox-dismiss="reply:c1"]') as HTMLElement);

  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toBe(dismissRefusalText(1, false, "not found"));
  expect(dismissRefusalText(1, false, "not found")).toBe("Could not dismiss 1 thread: not found.");
  // Back in the list, in the place it held.
  expect(rowIds()).toEqual(["reply:c1", "reply:c9"]);
});

test("below 1280 px a dismiss refused from the reading view's head is said where the reader is", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockRejectedValue(new ApiError(404, { error: "not found" }));
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(document.querySelector('[data-inbox-row="reply:c1"] time') as HTMLElement);
  const view = await screen.findByTestId("inbox-reading-view");
  await user.click(view.querySelector('[data-inbox-dismiss="reply:c1"]') as HTMLElement);

  // The view is still open - on the row the selection moved to - and the refusal is on screen
  // above it, not in the list's hidden header.
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toBe("Could not dismiss 1 thread: not found.");
  expect(alert.closest("[hidden]")).toBeNull();
  expect(screen.getByTestId("inbox-reading-view")).toBeTruthy();
});

// R2 of the spec: once Dismiss takes its thread off the page, the focus goes to the control now
// at that thread's place, and only where none stands there to the Inbox's fallback. Below 1280 px
// the reading view's own Dismiss leaves the view open on the next thread, with that thread's
// Dismiss where the pressed one stood, but the focus goes to the Inbox section, the fallback:
// measured in Chromium at 1024 px against the real server (activeElement SECTION "Inbox", the
// view showing the other thread with its Dismiss).
test("below 1280 px a keyboard Dismiss in the reading view gives the focus to the Dismiss of the thread the view moves to", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const dismissed = answerInboxDismisses().mockReturnValue(answer.promise);
  const client = seeded([replyRow("c1"), replyRow("c9")]);
  renderInbox(client);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
    await user.click(document.querySelector('[data-inbox-row="reply:c1"] time') as HTMLElement);
    const view = await screen.findByTestId("inbox-reading-view");
    const control = view.querySelector<HTMLElement>('[data-inbox-dismiss="reply:c1"]');
    if (control === null) throw new Error("no Dismiss for reply:c1 in the reading view");
    act(() => control.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    const next = await waitFor(() => {
      const found = screen
        .getByTestId("inbox-reading-view")
        .querySelector<HTMLElement>('[data-inbox-dismiss="reply:c9"]');
      if (found === null) throw new Error("the reading view does not show reply:c9");
      return found;
    });
    expect(next).toHaveFocus();
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve({ dismissed: 1 }));
    cleanup();
    client.clear();
  }
});

test("below 1280 px a plain click on a thread row's title opens the row in place; a modified click follows the link", async () => {
  const user = userEvent.setup();
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));
  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  // What the browser would do with each click is read here and then stopped, so no click leaves
  // the test's page.
  const followed: boolean[] = [];
  const record = (event: Event) => {
    followed.push(!event.defaultPrevented);
    event.preventDefault();
  };
  document.addEventListener("click", record);
  try {
    const title = () =>
      document.querySelector<HTMLElement>('[data-inbox-row="reply:c9"] a[data-inbox-owner]');

    await user.keyboard("{Control>}");
    await user.click(title() as HTMLElement);
    await user.keyboard("{/Control}");
    expect(followed).toEqual([true]);
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();

    await user.click(title() as HTMLElement);
    expect(followed).toEqual([true, false]);
    const view = await screen.findByTestId("inbox-reading-view");
    expect(view.getAttribute("data-inbox-reading-row")).toBe("reply:c9");
  } finally {
    document.removeEventListener("click", record);
  }
});

test("below 1280 px `o` on a focused thread row goes to the thread's own page, not the row's view", async () => {
  const user = userEvent.setup();
  const assign = spyOn(window.location, "assign").mockImplementation(() => undefined);
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
    const row = document.querySelector<HTMLElement>('[data-inbox-row="reply:c9"]') as HTMLElement;
    const title = row.querySelector<HTMLAnchorElement>("a[data-inbox-owner]") as HTMLAnchorElement;
    row.focus();
    await user.keyboard("o");
    expect(assign).toHaveBeenCalledWith(title.href);
    expect(screen.queryByTestId("inbox-reading-view")).not.toBeInTheDocument();
  } finally {
    assign.mockRestore();
  }
});

test("a short row's cut texts carry their whole text as a title: an ask's question and an Agent row's session", async () => {
  const question =
    "Should the sandbox tree checkpoint fence hold until the node release that follows it lands?";
  const ask = issueAsk({ id: "ask-long", question });
  const agent = plannerAgentRow({
    session: { id: "planner", name: "Reviewing PR #1489 production-check screen fixes at 390px" },
  });
  renderInbox(seeded([agent], [ask]));
  await waitFor(() => expect([...rowIds()].sort()).toEqual(["agent:message-1", "ask-long"]));

  // Each is cut with an ellipsis where the line is too narrow, so the whole of it is the title.
  const askRow = document.querySelector<HTMLElement>('[data-inbox-row="ask-long"]') as HTMLElement;
  expect(askRow.querySelector(`[title="${CSS.escape(question)}"]`)?.textContent).toBe(question);
  const owner = document
    .querySelector<HTMLElement>('[data-inbox-row="agent:message-1"] [data-inbox-row-context]')
    ?.querySelector<HTMLElement>(`[title="${CSS.escape(agent.session.name)}"]`);
  expect(owner?.textContent).toBe(agent.session.name);
});

test("a row a refused dismiss put back is the reader's hand's again, held under the next read", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockRejectedValue(new ApiError(404, { error: "not found" }));
  const client = seeded([replyRow("c1"), replyRow("c9")]);
  renderInbox(client);

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(document.querySelector('[data-inbox-dismiss="reply:c1"]') as HTMLElement);
  await screen.findByRole("alert");

  // The reader's hand is on the row the refusal put back, and the next read of the list no longer
  // holds it - somebody else dealt with the thread. It stays where they can see it, as any row
  // under their hand does: the press that took it out of the hold has settled.
  const row = document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]');
  act(() => row?.focus());
  act(() => {
    client.setQueryData(inboxThreadsQuery().queryKey, threadsRead([replyRow("c9")]));
  });
  expect(rowIds()).toEqual(["reply:c1", "reply:c9"]);
});

// A read of the Inbox's threads, of the Dismissed view or of the count asked while a dismiss is
// out - an event's refresh, another surface - can reach Dispatch before the dismiss does, and its
// answer would put the dismissed thread back in the list and in the unread count while the press
// is still out.
test("a read of either view or the count asked while a dismiss is out waits for its answer, and never puts the thread back", async () => {
  // What Dispatch holds, which each read answers with as it is when it is asked.
  const server = { dismissed: [] as MyReplyRow[], inbox: [replyRow("c1"), replyRow("c9")] };
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (page) =>
    threadsRead(page.state === "dismissed" ? server.dismissed : server.inbox)
  );
  restores.push(listMyReplies);
  const dismissed = answerInboxDismisses();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(answer.promise);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const { result } = renderHook(
    () => ({
      count: useQuery(myRepliesCountQuery()).data,
      dismiss: useInboxDismiss(),
      dismissedThreads: useInfiniteQuery(dismissedThreadsQuery()).data?.pages.flatMap(
        (page) => page.rows?.map((row) => row.thread_id) ?? []
      ),
      inboxThreads: useQuery(inboxThreadsQuery()).data?.rows?.map((row) => row.thread_id),
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );

  await waitFor(() =>
    expect(result.current).toMatchObject({
      count: 2,
      dismissedThreads: [],
      inboxThreads: ["c1", "c9"],
    })
  );
  act(() => result.current.dismiss.submit({ rows: [dismissThreadRow(replyRow("c1"))] }));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  expect(result.current).toMatchObject({ count: 1, inboxThreads: ["c9"] });

  // Dispatch has not taken the dismiss, so a read that reached it now would answer c1 still in
  // the Inbox, and counted.
  const reads = listMyReplies.mock.calls.length;
  await act(async () => {
    void client.invalidateQueries({ queryKey: myRepliesKey });
    await settle();
  });
  expect(listMyReplies).toHaveBeenCalledTimes(reads);
  expect(result.current).toMatchObject({ count: 1, dismissedThreads: [], inboxThreads: ["c9"] });

  // Dispatch takes it, and a reply lands on c5 meanwhile: the reads go now, and draw what it
  // holds.
  server.inbox = [replyRow("c9"), replyRow("c5")];
  server.dismissed = [replyRow("c1")];
  await act(async () => {
    answer.resolve({ dismissed: 1 });
    await settle();
  });
  await waitFor(() => expect(listMyReplies.mock.calls.length).toBeGreaterThan(reads));
  await waitFor(() =>
    expect(result.current).toMatchObject({
      count: 2,
      dismissedThreads: ["c1"],
      inboxThreads: ["c9", "c5"],
    })
  );
});

/** A `user_thread_state.updated` the live feed delivers: `payload.login`'s read of the Inbox's
 *  threads moved, of `payload.thread_id` alone or, with none, of every thread a dismiss or a
 *  Mark all read changed. */
function threadStateEvent(payload: { login: string; thread_id?: string }): DispatchEvent {
  return {
    actor: { id: payload.login, kind: "user" },
    created_at: "2026-10-12T02:01:00Z",
    id: 1,
    issue_key: null,
    notify: false,
    payload,
    seq: 1,
    type: "user_thread_state.updated",
  } as DispatchEvent;
}

// Dispatch publishes a dismiss's thread-state event, which names no thread, once it has taken the
// threads out, so a read asked after it answers the dismiss. The hold ends on that event though
// the dismiss's answer is still out, and a thread somebody else started meanwhile shows then
// rather than wait for an answer that may be late. The viewer's read of one thread in another tab,
// and another login's dismiss, are not this press's and leave the hold.
test("a thread somebody else starts while a dismiss is out shows once the dismiss's thread-state event has come", async () => {
  // What Dispatch holds, which each read answers with as it is when it is asked.
  const server = { dismissed: [] as MyReplyRow[], inbox: [replyRow("c1"), replyRow("c9")] };
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async (page) =>
    threadsRead(page.state === "dismissed" ? server.dismissed : server.inbox)
  );
  restores.push(listMyReplies);
  const dismissed = answerInboxDismisses();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(answer.promise);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const { result } = renderHook(
    () => ({
      count: useQuery(myRepliesCountQuery()).data,
      dismiss: useInboxDismiss(),
      dismissedThreads: useInfiniteQuery(dismissedThreadsQuery()).data?.pages.flatMap(
        (page) => page.rows?.map((row) => row.thread_id) ?? []
      ),
      inboxThreads: useQuery(inboxThreadsQuery()).data?.rows?.map((row) => row.thread_id),
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );

  await waitFor(() =>
    expect(result.current).toMatchObject({
      count: 2,
      dismissedThreads: [],
      inboxThreads: ["c1", "c9"],
    })
  );
  act(() => result.current.dismiss.submit({ rows: [dismissThreadRow(replyRow("c1"))] }));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  expect(result.current).toMatchObject({ count: 1, inboxThreads: ["c9"] });

  // Dispatch has taken the dismiss, and bob has started a thread with alice since (c5).
  const started = replyRow("c5");
  server.inbox = [
    replyRow("c9"),
    { ...started, reply: { ...started.reply, author: { id: "bob", kind: "user" } } },
  ];
  server.dismissed = [replyRow("c1")];
  const reads = listMyReplies.mock.calls.length;
  await act(async () => {
    hearLiveEvent(client, threadStateEvent({ login: "alice", thread_id: "c9" }), "alice");
    hearLiveEvent(client, threadStateEvent({ login: "bob" }), "alice");
    void client.invalidateQueries({ queryKey: myRepliesKey });
    await settle();
  });
  // Neither event is the dismiss's: no read has asked Dispatch.
  expect(listMyReplies).toHaveBeenCalledTimes(reads);
  expect(result.current).toMatchObject({ count: 1, dismissedThreads: [], inboxThreads: ["c9"] });

  await act(async () => {
    hearLiveEvent(client, threadStateEvent({ login: "alice" }), "alice");
    void client.invalidateQueries({ queryKey: myRepliesKey });
  });
  // The dismiss's answer is still out, and both views and the count are what Dispatch holds: c1
  // dismissed, and bob's thread in the Inbox and counted.
  await waitFor(() =>
    expect(result.current).toMatchObject({
      count: 2,
      dismissedThreads: ["c1"],
      inboxThreads: ["c9", "c5"],
    })
  );
  expect(listMyReplies.mock.calls.length).toBeGreaterThan(reads);
  expect(client.isMutating()).toBe(1);

  await act(async () => {
    answer.resolve({ dismissed: 1 });
    await settle();
  });
  await waitFor(() => expect(client.isMutating()).toBe(0));
  await waitFor(() => expect(client.isFetching()).toBe(0));
});

test("`e` dismisses the thread row in hand and does nothing on an ask", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  // Held open, so the list under test is the one the key leaves behind rather than the read the
  // landed press asks for.
  const settle = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(settle.promise);
  const ask = issueAsk({ id: "ask-1", question: "Which approach?" });
  renderInbox(seeded([replyRow("c1")], [ask]));

  await waitFor(() => expect(rowIds()).toContain("reply:c1"));
  // The focused row is the key's hand below the reading column's width.
  const askRow = document.querySelector<HTMLElement>('[data-inbox-row="ask-1"]');
  act(() => askRow?.focus());
  await user.keyboard("e");
  expect(dismissed).not.toHaveBeenCalled();

  const threadRow = document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]');
  act(() => threadRow?.focus());
  await user.keyboard("e");
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  expect(dismissed.mock.calls[0]?.[0]).toEqual({
    seen_replies: { "reply:c1": SEEN },
    threads: ["reply:c1"],
  });
  expect(rowIds()).not.toContain("reply:c1");
  await act(async () => {
    settle.resolve({ dismissed: 1 });
  });
});

// R2 of the spec: "A press or a key that takes its own control off the page gives the focus to a
// control that stays, never to the page body." `e` on a focused thread row takes that row off
// the page and moves the selection on, but the focus falls to the body: measured in Chromium
// against the real server, with another thread left and with the list emptied.
test.each([
  {
    hasNext: true,
    title: "`e` on a focused thread row gives the focus to the thread now at its place",
  },
  {
    hasNext: false,
    title: "`e` on the last focused thread row gives the focus to the Inbox's fallback",
  },
])("$title", async ({ hasNext }) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const dismissed = answerInboxDismisses().mockReturnValue(answer.promise);
  const client = seeded([replyRow("c1"), ...(hasNext ? [replyRow("c9")] : [])]);
  renderInbox(client);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await waitFor(() =>
      expect(rowIds()).toEqual(hasNext ? ["reply:c1", "reply:c9"] : ["reply:c1"])
    );
    const row = document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]');
    if (row === null) throw new Error("no row reply:c1");
    act(() => row.focus());
    await user.keyboard("e");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(rowIds()).toEqual(hasNext ? ["reply:c9"] : []));
    const landing = hasNext
      ? document.querySelector('[data-inbox-row="reply:c9"]')
      : screen.getByTestId("inbox-list");
    expect(landing).toHaveFocus();
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve({ dismissed: 1 }));
    cleanup();
    client.clear();
  }
});

// R2 of the spec, the same key as above with the focus where opening a thread puts it: the
// reading pane's own focus stop. `e` there takes the thread, and the stop with it, off the page,
// and the focus falls to the body: measured in Chromium against the real server with the keyboard
// alone (a row focused, Enter, then `l` at 1280 px), at 1280 px and at 1024 px, with another
// thread left and with the list emptied. With another thread left the view moves to it, so the
// focus belongs in the view it now shows.
test.each([
  {
    hasNext: true,
    title: "below 1280 px `e` in the reading view keeps the focus in the view it moves to",
  },
  {
    hasNext: false,
    title:
      "below 1280 px `e` in the reading view of the last thread keeps the focus off the page body",
  },
])("$title", async ({ hasNext }) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const dismissed = answerInboxDismisses().mockReturnValue(answer.promise);
  const client = seeded([replyRow("c1"), ...(hasNext ? [replyRow("c9")] : [])]);
  renderInbox(client);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await waitFor(() =>
      expect(rowIds()).toEqual(hasNext ? ["reply:c1", "reply:c9"] : ["reply:c1"])
    );
    await user.click(document.querySelector('[data-inbox-row="reply:c1"] time') as HTMLElement);
    const view = await screen.findByTestId("inbox-reading-view");
    const stop = view.querySelector<HTMLElement>('[data-testid="inbox-pane-scroller"]');
    if (stop === null) throw new Error("no pane scroller in the reading view");
    act(() => stop.focus());
    await user.keyboard("e");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(rowIds()).not.toContain("reply:c1"));
    expect(document.activeElement?.tagName).not.toBe("BODY");
    if (hasNext) {
      const shown = screen.getByTestId("inbox-reading-view");
      expect(shown.getAttribute("data-inbox-reading-row")).toBe("reply:c9");
      expect(shown.contains(document.activeElement)).toBe(true);
    }
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve({ dismissed: 1 }));
    cleanup();
    client.clear();
  }
});

test("the bulk bar offers Snooze for the asks among the selection and Dismiss for the threads", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  // Held open, as the row's own press above is: this file's read answers the same rows, so a
  // landed press would draw the dismissed row again before the press is read here.
  const settle = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(settle.promise);
  const ask = issueAsk({ id: "ask-1", question: "Which approach?" });
  renderInbox(seeded([replyRow("c1")], [ask]));

  await waitFor(() => expect(rowIds()).toContain("reply:c1"));
  // A thread row takes the mark `x` makes, as an ask does.
  await user.click(screen.getAllByLabelText("Select Root")[0] as HTMLElement);
  await screen.findByText("1 selected");
  expect(screen.queryByLabelText("Snooze selected asks")).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Dismiss selected threads" })).toBeTruthy();

  const asksMark = [...document.querySelectorAll<HTMLElement>('input[type="checkbox"]')].find(
    (box) => box.getAttribute("aria-label")?.startsWith("Select Root") !== true
  );
  await user.click(asksMark as HTMLElement);
  await screen.findByText("2 selected");
  expect(screen.getByLabelText("Snooze selected asks")).toBeTruthy();

  await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
  await waitFor(() => expect(rowIds()).not.toContain("reply:c1"));
  expect(dismissed.mock.calls[0]?.[0]).toEqual({
    seen_replies: { "reply:c1": SEEN },
    threads: ["reply:c1"],
  });
  await act(async () => {
    settle.resolve({ dismissed: 1 });
  });
});

test("Select all over the Inbox's own read names every row of the group by id and drawn version", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockResolvedValue({ dismissed: 2 });
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(screen.getAllByLabelText("Select Root")[0] as HTMLElement);
  await screen.findByText("1 selected");
  await user.click(screen.getByRole("button", { name: "Select all" }));
  await screen.findByText("Every row selected");

  // The Inbox's thread read is unpaged, so every id of the group is in hand - the rows behind
  // **Show more** and inside a folded band with them - and one request names them all, each
  // under the version its own row is showing.
  await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  expect(dismissed.mock.calls[0]?.[0]).toEqual({
    seen_replies: { "reply:c1": SEEN, "reply:c9": SEEN },
    threads: ["reply:c1", "reply:c9"],
  });
});

test("Select all in the paged Dismissed view sends the narrowing with that list's read mark", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockResolvedValue({ dismissed: 2 });
  const client = seeded([]);
  client.setQueryData(dismissedThreadsQuery().queryKey, {
    pageParams: [undefined],
    pages: [threadsRead([replyRow("c1"), replyRow("c9")])],
  });
  renderInbox(client, "/?show=dismissed");

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(screen.getAllByLabelText("Select Root")[0] as HTMLElement);
  await screen.findByText("1 selected");
  await user.click(screen.getByRole("button", { name: "Select all" }));
  await screen.findByText("Every row selected");

  // This list is the one the server pages, so the ids behind **Show more** are not loaded: the
  // press names the narrowing and the mark the list was read at instead, never both.
  await user.click(screen.getByRole("button", { name: "Move to Inbox selected threads" }));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  expect(dismissed.mock.calls[0]?.[0]).toEqual({
    dismiss_through: AS_OF,
    kind: ["reply", "agent"],
    restore: true,
  });
});

/** The test DOM's window, whose viewport `matchMedia` answers from: from 1280 px the Inbox draws
 *  short rows beside a reading column, below it cards. */
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

// A thread row prints its root in one line, so a root its author deleted - whose subject the
// delete cleared - reads as the deleted line in the title and in every name the row's controls
// carry, rather than as an empty line; an edited root carries ` · edited` after its title; and
// a root that stands unedited carries neither. Both layouts draw the same.
test.each([
  ["a card, below the reading column's width", undefined],
  ["a short row, beside the reading column", 1440],
] as const)(
  "a thread row drawn as %s reads a deleted root as deleted and marks an edited one",
  async (_layout, width) => {
    const was = testWindow.innerWidth;
    if (width !== undefined) testWindow.happyDOM.setViewport({ width });
    try {
      renderInbox(
        seeded([
          // The deleted root was edited first, so ` · edited` can be drawn, and only the row's own
          // reading of the delete keeps it off.
          replyRow("c1", {
            deleted_at: "2026-10-12T00:40:00Z",
            deleted_by: { id: "alice", kind: "user" },
            edited_at: "2026-10-12T00:10:00Z",
            subject: "",
          }),
          replyRow("c2", { edited_at: "2026-10-12T00:20:00Z", subject: "Edited root" }),
          replyRow("c9", { subject: "Standing root" }),
        ])
      );
      await waitFor(() => expect(rowIds().sort()).toEqual(["reply:c1", "reply:c2", "reply:c9"]));
      const row = (id: string) =>
        document.querySelector<HTMLElement>(`[data-inbox-row="${id}"]`) as HTMLElement;

      const deleted = row("reply:c1");
      await waitFor(() =>
        expect(deleted.querySelector("[data-post-deleted]")?.textContent).toContain(
          "Deleted by alice"
        )
      );
      expect(deleted.querySelector('[title="Deleted by alice"]')).not.toBeNull();
      expect(deleted.querySelector('[aria-label="Select Deleted by alice"]')).not.toBeNull();
      expect(deleted.querySelector('[aria-label="Dismiss: Deleted by alice"]')).not.toBeNull();
      expect(deleted.textContent).not.toContain("edited");

      const edited = row("reply:c2");
      expect(edited.textContent).toContain("Edited root · edited");
      expect(edited.querySelector('[aria-label="Select Edited root"]')).not.toBeNull();

      const standing = row("reply:c9");
      expect(standing.textContent).toContain("Standing root");
      expect(standing.textContent).not.toContain("edited");
      expect(standing.querySelector("[data-post-deleted]")).toBeNull();
    } finally {
      testWindow.happyDOM.setViewport({ width: was });
    }
  }
);

// A dismissal the reader stopped may have been made: the rows come back as after a refusal, but
// the page says Dispatch may have made it and that the next press is one of its own, rather
// than a refusal in the stopped write's own words, which are a composer's.
test("a dismissal the reader stopped says it may have been made, not that it was refused", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const dismissed = answerInboxDismisses();
  dismissed.mockRejectedValue(
    new NetworkError("/api/v1/me/inbox/dismiss", new TypeError("Failed to fetch"))
  );
  const client = seeded([replyRow("c1"), replyRow("c9")]);
  renderInbox(client);
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
    await user.click(document.querySelector('[data-inbox-dismiss="reply:c1"]') as HTMLElement);
    await stopTheLateWrite(client);
    expect(screen.getByRole("alert").textContent).toBe(
      stoppedWriteNote("the dismissal of 1 thread", "made", {
        anew: "Dismissing it again sends a new write.",
      })
    );
  } finally {
    realClock();
    client.clear();
  }
});

// A move back to the Inbox the reader stopped may have been made as well: the rows come back to
// the Dismissed view, and the page says so in the words of the move, not of a dismissal.
test("a move back to the Inbox the reader stopped says it may have been made", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const dismissed = answerInboxDismisses();
  dismissed.mockRejectedValue(
    new NetworkError("/api/v1/me/inbox/dismiss", new TypeError("Failed to fetch"))
  );
  const client = seeded([]);
  client.setQueryData(dismissedThreadsQuery().queryKey, {
    pageParams: [undefined],
    pages: [threadsRead([replyRow("c1"), replyRow("c9")])],
  });
  renderInbox(client, "/?show=dismissed");
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
    await user.click(document.querySelector('[data-inbox-dismiss="reply:c1"]') as HTMLElement);
    await stopTheLateWrite(client);
    expect(screen.getByRole("alert").textContent).toBe(
      stoppedWriteNote("the move of 1 thread back to the Inbox", "made", {
        anew: "Moving it back again sends a new write.",
      })
    );
  } finally {
    realClock();
    client.clear();
  }
});

// A bulk snooze the reader stopped may have been saved: the bar says so apart from any refusal,
// and that the next pick is a press of its own, rather than "Could not snooze" in the stopped
// write's own words, which are a composer's.
test("a bulk snooze the reader stopped says it may have been saved, not that it was refused", async () => {
  const snoozes = answerAskSnoozes().mockRejectedValue(
    new NetworkError("/api/v1/me/asks/ask-1/snooze", new TypeError("Failed to fetch"))
  );
  restores.push(snoozes);
  const ask = issueAsk({ id: "ask-1", question: "Which approach?" });
  // The pick reads the Inbox again once its writes settle.
  restores.push(spyOn(api, "getInbox").mockResolvedValue([ask]));
  const client = seeded([], [ask]);
  renderInbox(client);
  try {
    await screen.findByText("Which approach?");
    const user = userEvent.setup();
    const asksMark = [...document.querySelectorAll<HTMLElement>('input[type="checkbox"]')][0];
    await user.click(asksMark as HTMLElement);
    await screen.findByText("1 selected");
    jest.useFakeTimers();
    await userOnFakeClock().selectOptions(
      screen.getByLabelText("Snooze selected asks"),
      "tomorrow"
    );
    await stopTheLateWrite(client);
    await waitFor(() =>
      expect(screen.getByRole("alert").textContent).toBe(
        stoppedWriteNote("the snooze of 1 of 1", "saved", {
          anew: "It stays marked, and the next pick snoozes it as a new write.",
        })
      )
    );
  } finally {
    realClock();
    client.clear();
  }
});
