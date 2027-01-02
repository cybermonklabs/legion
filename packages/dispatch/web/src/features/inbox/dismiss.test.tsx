import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type {
  DispatchEvent,
  InboxRow,
  MyAnswersResponse,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import {
  QueryClient,
  QueryClientProvider,
  useInfiniteQuery,
  useQuery,
} from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, realClock, settle, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { holdListReads } from "../../__tests__/inbox-send-fixture";
import { pickIn } from "../../__tests__/issue-picks";
import { lateEndings } from "../../__tests__/late-endings";
import { refusedNamingNoKey } from "../../__tests__/refused-before-key";
import {
  answerAskSnoozes,
  answerInboxDismisses,
  answerInboxDismissesByType,
  answerRoute,
} from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  NetworkError,
  notOfferedYetError,
  type WriteBounds,
} from "../../api/client";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
  myRepliesKey,
  whoAmIQuery,
} from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { plannerAgentRow, replyRow } from "../threads/replies-fixture";
import { FIRST_BACKOFF_MS, SendExpiredError, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { SECOND_PRESS_MS } from "../writes/second-press";
import { writesOf } from "../writes/useWrites";
import { DismissControl, RowDismissContext } from "./DismissControl";
import { AS_OF, renderInbox, seedInbox, threadMark, threadsRead } from "./dismiss-fixture";
import { answerEntry, answersPage, dismissedAskThread, threadsV2Of } from "./done-fixture";
import { issueAsk } from "./inbox-fixture";
import { inPhoneLayoutByDefault, selectionActions } from "./inbox-page-fixture";
import { type InboxListRow, rowId } from "./list-row";
import {
  dismissesThread,
  dismissRefusalText,
  dismissThreadRow,
  inboxDismissBody,
  useInboxDismiss,
} from "./useInboxDismiss";
import { useInboxSelection } from "./useInboxSelection";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

inPhoneLayoutByDefault();

const SEEN = { version: replyRow("c1").version };

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

async function pressBar(user: UserEvent, name: string): Promise<void> {
  await user.click((await selectionActions(user, name)).getByRole("button", { name }));
}

function seeded(
  rows: readonly MyReplyRow[],
  asks: readonly InboxRow[] = [],
  answers: MyAnswersResponse = answersPage([])
): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  return seedInbox(client, rows, asks, restores, answers);
}

function rowIds(): string[] {
  return [...document.querySelectorAll("[data-inbox-row]")].map(
    (row) => row.getAttribute("data-inbox-row") ?? ""
  );
}

test("the body names either the rows with what the page drew in each or the list's narrowing with its read mark", () => {
  const reply = replyRow("c1");
  const agent = plannerAgentRow();
  expect(inboxDismissBody({ rows: [dismissThreadRow(reply), dismissThreadRow(agent)] })).toEqual({
    seen_replies: {
      "agent:message-1": { newest_reply: "reply-1", unread_replies: ["reply-1"] },
      "reply:c1": { version: reply.version },
    },
    threads: ["reply:c1", "agent:message-1"],
  });
  expect(inboxDismissBody({ restore: true, rows: [dismissThreadRow(reply)] })).toEqual({
    restore: true,
    threads: ["reply:c1"],
  });
  expect(inboxDismissBody({ filters: {}, through: AS_OF })).toEqual({
    dismiss_through: AS_OF,
    kind: ["reply", "agent"],
  });
  expect(inboxDismissBody({ filters: { type: ["reply"] }, through: AS_OF })).toEqual({
    dismiss_through: AS_OF,
    type: ["comment", "message", "agent"],
  });
});

test("a press under the narrowing changes the threads the list answers at or before its mark", () => {
  const body = inboxDismissBody({ filters: {}, through: AS_OF });
  const row = replyRow("c1");
  expect(dismissesThread(row, body)).toBe(true);
  expect(
    dismissesThread({ ...row, reply: { ...row.reply, created_at: "2026-10-12T03:00:00Z" } }, body)
  ).toBe(false);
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

  function RowControl(): ReactNode {
    const dismiss = useInboxDismiss();
    return (
      <RowDismissContext
        value={{
          dismiss: (row) => dismiss.submit({ restore, rows: [row] }),
          pending: dismiss.pending,
          show: restore ? "done" : "inbox",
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

test.each([
  { action: "Dismiss", address: "/", restore: false },
  { action: "Move to Inbox", address: "/?show=done", restore: true },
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
        pages: [
          threadsRead([
            replyRow("c1", { dismissed_at: "2026-10-12T01:00:00Z" }),
            replyRow("c9", { dismissed_at: "2026-10-12T00:00:00Z" }),
          ]),
        ],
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

test("Dismiss on a Comment row and on an approval's thread row sends each row's reply: id", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockResolvedValue({ dismissed: 1 });
  restores.push(spyOn(api, "getAsk").mockReturnValue(new Promise<never>(() => {})));
  renderInbox(
    seeded([
      replyRow("c1", { kind: "comment" }),
      replyRow("a1", { ask_type: "approval", kind: "ask" }),
      replyRow("c9"),
    ])
  );

  await waitFor(() => expect(rowIds().sort()).toEqual(["reply:a1", "reply:c1", "reply:c9"]));
  const kindOf = (id: string) =>
    document
      .querySelector(`[data-inbox-row="${id}"] [data-inbox-kind]`)
      ?.getAttribute("aria-label");
  expect(kindOf("reply:a1")).toBe("Approval");
  expect(kindOf("reply:c1")).toBe("Threads");
  await user.click(dismissOf("reply:c1"));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  await user.click(dismissOf("reply:a1"));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(2));
  expect(dismissed.mock.calls.map(([body]) => body)).toEqual([
    { seen_replies: { "reply:c1": SEEN }, threads: ["reply:c1"] },
    { seen_replies: { "reply:a1": SEEN }, threads: ["reply:a1"] },
  ]);
});

function dismissOf(id: string): HTMLElement {
  const control = document.querySelector<HTMLElement>(`[data-inbox-dismiss="${id}"]`);
  if (control === null) throw new Error(`${id} Dismiss missing`);
  return control;
}

function clickDetails(): { details: number[]; stop: () => void } {
  const details: number[] = [];
  const hear = (event: MouseEvent) => {
    details.push(event.detail);
  };
  document.addEventListener("click", hear, true);
  return { details, stop: () => document.removeEventListener("click", hear, true) };
}

test("a double click on a row's Dismiss sends one dismiss, though its second click lands on the Dismiss of the row that moved up", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  const landing = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(landing.promise);
  const clicks = clickDetails();
  try {
    renderInbox(seeded([replyRow("c1"), replyRow("c9")]));
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
    await user.pointer([
      { keys: "[MouseLeft]", target: dismissOf("reply:c1") },
      { keys: "[MouseLeft]", target: dismissOf("reply:c9") },
    ]);
    await afterFrameAndTasks();
    expect(clicks.details).toEqual([1, 2]);
    expect(rowIds()).toEqual(["reply:c9"]);

    await act(async () => {
      landing.resolve({ dismissed: 1 });
    });
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(dismissed.mock.calls.map((call) => call[0])).toEqual([
      { seen_replies: { "reply:c1": SEEN }, threads: ["reply:c1"] },
    ]);
  } finally {
    clicks.stop();
  }
});

test("a Dismiss clicked after the pointer moved, and one pressed with Enter, each dismiss their own row", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  const landing = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(landing.promise);
  const clicks = clickDetails();
  try {
    renderInbox(seeded([replyRow("c1"), replyRow("c5"), replyRow("c9")]));
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c5", "reply:c9"]));
    await user.click(dismissOf("reply:c1"));
    await waitFor(() => expect(rowIds()).toEqual(["reply:c5", "reply:c9"]));
    await user.click(dismissOf("reply:c5"));
    await waitFor(() => expect(rowIds()).toEqual(["reply:c9"]));
    act(() => dismissOf("reply:c9").focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(rowIds()).toEqual([]));
    expect(clicks.details).toEqual([1, 1, 0]);

    await act(async () => {
      landing.resolve({ dismissed: 1 });
    });
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(3));
    expect(dismissed.mock.calls.map((call) => call[0])).toEqual(
      ["reply:c1", "reply:c5", "reply:c9"].map((id) => ({
        seen_replies: { [id]: SEEN },
        threads: [id],
      }))
    );
  } finally {
    clicks.stop();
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
  expect(dismissRefusalText(1, false, "It is gone.")).toBe(
    "Could not dismiss 1 thread: It is gone."
  );
  expect(rowIds()).toEqual(["reply:c1", "reply:c9"]);
});

test("below the split width a dismiss refused from the reading view's head is said where the reader is", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockRejectedValue(new ApiError(404, { error: "not found" }));
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(document.querySelector('[data-inbox-row="reply:c1"] time') as HTMLElement);
  const view = await screen.findByTestId("inbox-reading-view");
  await user.click(view.querySelector('[data-inbox-dismiss="reply:c1"]') as HTMLElement);

  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toBe("Could not dismiss 1 thread: not found.");
  expect(alert.closest("[hidden]")).toBeNull();
  expect(screen.getByTestId("inbox-reading-view")).toBeTruthy();
});

test("below the split width a keyboard Dismiss in the reading view gives the focus to the Dismiss of the thread the view moves to", async () => {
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

test("below the split width a plain click on a thread row's title opens the row in place; a modified click follows the link", async () => {
  const user = userEvent.setup();
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));
  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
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

test("below the split width `o` on a focused thread row goes to the thread's own page, not the row's view", async () => {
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

  const row = document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]');
  act(() => row?.focus());
  act(() => {
    client.setQueryData(inboxThreadsQuery().queryKey, threadsRead([replyRow("c9")]));
  });
  expect(rowIds()).toEqual(["reply:c1", "reply:c9"]);
});

test.each([
  ["answered ask", replyRow("ask-1", { ask_type: "question", kind: "ask", muted: false })],
  ["comment", replyRow("c1", { muted: false })],
  ["issue message", replyRow("m1", { kind: "message", muted: false })],
] as const)(
  "a remotely muted %s leaves the Inbox even while its old row holds focus",
  async (_kind, thread) => {
    const id = thread.thread_id;
    const row = rowId({ kind: "thread", thread });
    const control = replyRow("c9", { muted: false });
    const initial = [thread, control];
    const client = seeded(initial, [], answersPage([answerEntry()]));
    const mark = spyOn(api, "getThreadMark").mockResolvedValue(threadMark(id, false));
    restores.push(
      mark,
      spyOn(api, "getAsk").mockReturnValue(new Promise(() => {})),
      spyOn(api, "getComment").mockReturnValue(new Promise(() => {}))
    );
    renderInbox(client);
    const both = [row, "reply:c9"].sort();
    await waitFor(() => expect(rowIds().sort()).toEqual(both));
    const held = document.querySelector<HTMLElement>(`[data-inbox-row="${row}"]`);
    expect(held).not.toBeNull();
    act(() => held?.focus());
    expect(document.activeElement).toBe(held);
    expect(mark).not.toHaveBeenCalled();

    const inbox = threadsRead([control]);
    act(() => {
      client.setQueryData(inboxThreadsQuery().queryKey, inbox);
    });
    expect(client.getQueryData<MyRepliesResponse>(inboxThreadsQuery().queryKey)).toEqual(inbox);
    await waitFor(() => expect(mark).toHaveBeenCalledTimes(1));
    expect(mark.mock.calls[0]?.[0]).toBe(id);
    await waitFor(() => expect(rowIds().sort()).toEqual(both));

    mark.mockResolvedValue(threadMark(id, true));
    await act(async () => {
      await client.invalidateQueries({ queryKey: [...myRepliesKey, "thread-muted"] });
    });
    await waitFor(() => expect(rowIds()).toEqual(["reply:c9"]));
  }
);

test("a thread from a server that sends no muted leaves the Inbox with no read of its mark", async () => {
  const thread = replyRow("c1");
  const control = replyRow("c9");
  const client = seeded([thread, control]);
  const mark = spyOn(api, "getThreadMark").mockResolvedValue(threadMark("c1", true));
  restores.push(mark);
  renderInbox(client);
  await waitFor(() => expect(rowIds().sort()).toEqual(["reply:c1", "reply:c9"]));
  act(() => document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]')?.focus());
  act(() => {
    client.setQueryData(inboxThreadsQuery().queryKey, threadsRead([control]));
  });
  await afterFrameAndTasks();
  expect(mark).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: /^Mute/u })).toBeNull();
});

test("a Mute an older replica refuses says so like any other refusal and releases the queue for another row's Dismiss", async () => {
  const user = userEvent.setup();
  const mute = answerRoute<() => Promise<unknown>>(
    "PATCH",
    "/api/v2/me/marks/thread/*"
  ).mockRejectedValue(
    new ApiError(400, { code: "INVALID_STATE", error: "read_through or dismissed is required." })
  );
  const dismiss = answerInboxDismisses().mockResolvedValue({ dismissed: 1 });
  const rows = [
    replyRow("c1", { muted: false, subject: "First" }),
    replyRow("c9", { muted: false, subject: "Second" }),
  ];
  renderInbox(seeded(rows));
  await screen.findByRole("button", { name: "Dismiss: First" });
  act(() => document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]')?.focus());
  await user.keyboard("m");
  await waitFor(() => expect(mute).toHaveBeenCalledTimes(1));
  expect(
    await screen.findByText("Could not mute 1 thread: read_through or dismissed is required.")
  ).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Dismiss: Second" }));
  await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
  expect(dismiss.mock.calls[0]?.[0]).toMatchObject({ threads: ["reply:c9"] });
  expect(mute).toHaveBeenCalledTimes(1);
});

test.each(["replayed", "expired"] as const)("keeps an unconfirmed Mute (%s)", async (retry) => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    const first = replyRow("c1", { muted: false, subject: "First" });
    const second = replyRow("c9", { muted: false, subject: "Second" });
    const muted = { ...first, dismissed_at: AS_OF, muted: true, unread: false, unread_count: 0 };
    const storedAnswer = threadMark("c1", true);
    const stored = new Map<string, unknown>();
    let inbox = [first, second];
    let done: MyReplyRow[] = [];
    const lost = Promise.withResolvers<unknown>();
    const away = Promise.withResolvers<unknown>();
    const path = "/api/v2/me/marks/thread/c1";
    const mute = answerRoute<(body: unknown, bounds: WriteBounds) => Promise<unknown>>(
      "PATCH",
      path
    )
      .mockImplementationOnce((_body, { key }) => {
        stored.set(key, storedAnswer);
        inbox = [second];
        done = [muted];
        return lost.promise;
      })
      .mockReturnValueOnce(away.promise)
      .mockImplementation(async (_body, { key }) => {
        const answer = stored.get(key);
        if (answer === undefined) throw new Error("this key does not carry the persisted mute");
        return answer;
      });
    const dismiss = answerInboxDismisses().mockImplementation(async () => {
      inbox = [];
      done = [muted, { ...second, dismissed_at: AS_OF }];
      return { dismissed: 1 };
    });
    const client = seeded(inbox);
    restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
    restores.push(
      spyOn(api, "listMyReplies").mockImplementation(async () => threadsRead(inbox)),
      spyOn(api, "listMyThreadsV2").mockImplementation(async () => threadsV2Of(threadsRead(done)))
    );
    const view = renderInbox(client, "/", <PendingWritesIndicator />);
    try {
      act(() => document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]')?.focus());
      await user.keyboard("m");
      await tick(0);
      expect(mute).toHaveBeenCalledTimes(1);
      expect(mute.mock.calls[0]?.[0]).toEqual({ muted: true, version: first.version });
      const key = mute.mock.calls[0]?.[1].key;
      expect(key).toEqual(expect.any(String));

      await act(async () => lost.reject(new NetworkError(path, new TypeError("Failed to fetch"))));
      await tick(FIRST_BACKOFF_MS);
      expect(mute).toHaveBeenCalledTimes(2);
      await user.click(screen.getByRole("button", { name: "Dismiss: Second" }));
      await tick(0);
      expect(dismiss).not.toHaveBeenCalled();
      await act(async () => away.reject(notOfferedYetError()));
      await tick(0);
      expect(dismiss).toHaveBeenCalledTimes(1);
      expect(dismiss.mock.calls[0]?.[0]).toMatchObject({ threads: ["reply:c9"] });
      const pending = within(screen.getByRole("region", { name: "Pending changes" }));
      expect(pending.getByText(/^Not confirmed: Threads muted/)).toBeInTheDocument();
      expect(screen.queryByText(/Could not mute/)).toBeNull();
      if (retry === "expired") {
        jest.setSystemTime(Date.now() + IDEMPOTENCY_KEY_TTL_MS);
      }
      await tick(SECOND_PRESS_MS);
      await user.click(pending.getByRole("button", { name: /^Retry$/ }));
      await tick(0);
      if (retry === "expired") {
        const writes = writesOf(client);
        const expired = writes.rows().find((write) => write.key === key);
        if (expired === undefined)
          throw new Error("the expired Mute is missing from Pending changes");
        expect(expired.status === "refused" && expired.refusal).toBeInstanceOf(SendExpiredError);
        expect(pending.getByText(/expired/i)).toBeVisible();
        expect(pending.queryByRole("button", { name: /^Retry$/ })).toBeNull();
        act(() => writes.retry(expired.id));
        await tick(0);
        expect(writes.rows().find((write) => write.id === expired.id)).toBe(expired);
        expect(mute.mock.calls.map(([, bounds]) => bounds.key)).toEqual([key, key]);
      } else {
        expect(mute.mock.calls.map(([, bounds]) => bounds.key)).toEqual([key, key, key]);
        expect(mute.mock.calls[2]?.[0]).toEqual(mute.mock.calls[0]?.[0]);
        expect(screen.queryByRole("region", { name: "Pending changes" })).toBeNull();
      }
      await user.click(screen.getByRole("button", { name: "Inbox options" }));
      const options = within(screen.getByRole("dialog", { name: "Inbox options" }));
      await user.click(options.getByRole("button", { name: "Done" }));
      await tick(0);
      const original = document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]');
      if (original === null) throw new Error("Done did not draw the original mute");
      expect(within(original).getByText("Muted", { exact: true })).toBeInTheDocument();
    } finally {
      view.unmount();
      client.clear();
    }
  });
});

test("a read of either view or the count asked while a dismiss is out waits for its answer, and never puts the thread back", async () => {
  const server = { dismissed: [] as MyReplyRow[], inbox: [replyRow("c1"), replyRow("c9")] };
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () =>
    threadsRead(server.inbox)
  );
  const listMyThreadsV2 = spyOn(api, "listMyThreadsV2").mockImplementation(async () =>
    threadsV2Of(threadsRead(server.dismissed))
  );
  restores.push(listMyReplies, listMyThreadsV2);
  const readCount = () => listMyReplies.mock.calls.length + listMyThreadsV2.mock.calls.length;
  const dismissed = answerInboxDismisses();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(answer.promise);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const { result } = renderHook(
    () => ({
      count: useQuery(myInboxCountQuery()).data?.threads_unread,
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

  const reads = readCount();
  await act(async () => {
    void client.invalidateQueries({ queryKey: myRepliesKey });
    await settle();
  });
  expect(readCount()).toBe(reads);
  expect(result.current).toMatchObject({ count: 1, dismissedThreads: [], inboxThreads: ["c9"] });

  server.inbox = [replyRow("c9"), replyRow("c5")];
  server.dismissed = [replyRow("c1")];
  await act(async () => {
    answer.resolve({ dismissed: 1 });
    await settle();
  });
  await waitFor(() => expect(readCount()).toBeGreaterThan(reads));
  await waitFor(() =>
    expect(result.current).toMatchObject({
      count: 2,
      dismissedThreads: ["c1"],
      inboxThreads: ["c9", "c5"],
    })
  );
});

function renderSelection() {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const row: InboxListRow = { kind: "thread", thread: replyRow("c1") };
  const id = rowId(row);
  const { result } = renderHook(
    () =>
      useInboxSelection({
        asOf: undefined,
        candidates: [row],
        drawnIds: new Set([id]),
        filters: {},
        order: () => [id],
        rows: new Map([[id, row]]),
        showDismissed: false,
      }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  return { id, result };
}

test("a Dismiss Dispatch took names its row until the page no longer draws it", async () => {
  const dismissed = answerInboxDismisses();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(answer.promise);
  const { id, result } = renderSelection();
  act(() => result.current.dismissRows([dismissThreadRow(replyRow("c1"))]));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  expect(result.current.dismissedHere(id)).toBe(true);

  await act(async () => {
    answer.resolve({ dismissed: 1 });
    await settle();
  });
  act(() => result.current.forgetDismissed((drawn) => drawn === id));
  expect(result.current.dismissedHere(id)).toBe(true);
  act(() => result.current.forgetDismissed(() => false));
  expect(result.current.dismissedHere(id)).toBe(false);
});

test("a Dismiss Dispatch refused no longer names its row", async () => {
  const dismissed = answerInboxDismisses();
  dismissed.mockRejectedValue(new ApiError(409, { error: "conflict" }));
  const { id, result } = renderSelection();
  act(() => result.current.dismissRows([dismissThreadRow(replyRow("c1"))]));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(result.current.dismissedHere(id)).toBe(false));
});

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

test("a thread somebody else starts while a dismiss is out shows once the dismiss's thread-state event has come", async () => {
  const server = { dismissed: [] as MyReplyRow[], inbox: [replyRow("c1"), replyRow("c9")] };
  const listMyReplies = spyOn(api, "listMyReplies").mockImplementation(async () =>
    threadsRead(server.inbox)
  );
  const listMyThreadsV2 = spyOn(api, "listMyThreadsV2").mockImplementation(async () =>
    threadsV2Of(threadsRead(server.dismissed))
  );
  restores.push(listMyReplies, listMyThreadsV2);
  const readCount = () => listMyReplies.mock.calls.length + listMyThreadsV2.mock.calls.length;
  const dismissed = answerInboxDismisses();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(answer.promise);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const { result } = renderHook(
    () => ({
      count: useQuery(myInboxCountQuery()).data?.threads_unread,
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

  const started = replyRow("c5");
  server.inbox = [
    replyRow("c9"),
    { ...started, reply: { ...started.reply, author: { id: "bob", kind: "user" } } },
  ];
  server.dismissed = [replyRow("c1")];
  const reads = readCount();
  await act(async () => {
    hearLiveEvent(client, threadStateEvent({ login: "alice", thread_id: "c9" }), "alice");
    hearLiveEvent(client, threadStateEvent({ login: "bob" }), "alice");
    void client.invalidateQueries({ queryKey: myRepliesKey });
    await settle();
  });
  expect(readCount()).toBe(reads);
  expect(result.current).toMatchObject({ count: 1, dismissedThreads: [], inboxThreads: ["c9"] });

  await act(async () => {
    hearLiveEvent(client, threadStateEvent({ login: "alice" }), "alice");
    void client.invalidateQueries({ queryKey: myRepliesKey });
  });
  await waitFor(() =>
    expect(result.current).toMatchObject({
      count: 2,
      dismissedThreads: ["c1"],
      inboxThreads: ["c9", "c5"],
    })
  );
  expect(readCount()).toBeGreaterThan(reads);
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
  const settle = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(settle.promise);
  const ask = issueAsk({ id: "ask-1", question: "Which approach?" });
  renderInbox(seeded([replyRow("c1")], [ask]));

  await waitFor(() => expect(rowIds()).toContain("reply:c1"));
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

test.each([
  {
    hasNext: true,
    scrollerOutOfSight: false,
    title: "`e` on a focused thread row gives the focus to the thread now at its place",
  },
  {
    hasNext: false,
    scrollerOutOfSight: false,
    title: "`e` on the last focused thread row gives the focus to the Inbox's fallback",
  },
  {
    hasNext: false,
    scrollerOutOfSight: true,
    title:
      "`e` on the last thread lets the shared walk focus the bar's last control, New message, when the list is out of sight",
  },
])("$title", async ({ hasNext, scrollerOutOfSight }) => {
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
    const newMessage = screen.getByRole("button", { name: "New message" });
    if (scrollerOutOfSight) {
      const bounds = Element.prototype.getBoundingClientRect;
      restores.push(
        spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
          this: Element
        ) {
          if (!this.matches('section[data-testid="inbox-list"][aria-label="Inbox list"]')) {
            return bounds.call(this);
          }
          return row.isConnected ? new DOMRect() : new DOMRect(0, window.innerHeight + 1, 200, 40);
        })
      );
    }
    act(() => row.focus());
    await user.keyboard("e");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(rowIds()).toEqual(hasNext ? ["reply:c9"] : []));
    const landing = hasNext
      ? document.querySelector('[data-inbox-row="reply:c9"]')
      : scrollerOutOfSight
        ? newMessage
        : screen.getByRole("region", { name: "Inbox list" });
    expect(landing).toHaveFocus();
  } finally {
    stopFocusFixup();
    await act(async () => answer.resolve({ dismissed: 1 }));
    cleanup();
    client.clear();
  }
});

test.each([
  {
    leaves: false,
    title:
      "control: `e` again after an injected lost answer and a read restoring the row gives focus to the next thread without departure",
  },
  {
    leaves: true,
    title:
      "`e` again after an injected lost answer and a read restoring the row, after leaving and returning, gives the focus to the thread now at its place",
  },
])("$title", async ({ leaves }) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const landing = Promise.withResolvers<{ dismissed: number }>();
  const dismissed = answerInboxDismisses()
    .mockReturnValueOnce(answer.promise)
    .mockReturnValue(landing.promise);
  restores.push(spyOn(api, "getInbox").mockResolvedValue([]));
  const client = seeded([replyRow("c1"), replyRow("c9")]);
  renderInbox(client);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const listed = () =>
    client
      .getQueryData<{ rows: readonly MyReplyRow[] }>(inboxThreadsQuery().queryKey)
      ?.rows.map((row) => row.thread_id);
  let showReads: (() => Promise<void>) | null = null;
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
    const row = document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]');
    if (row === null) throw new Error("no row reply:c1");
    act(() => row.focus());
    showReads = await holdListReads("later", client);
    await user.keyboard("e");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    expect(listed()).toEqual(["c9"]);

    if (leaves) {
      const newMessage = screen.getByRole("button", { name: "New message" });
      for (let i = 0; i < 30 && document.activeElement !== newMessage; i += 1) {
        await user.tab({ shift: true });
      }
      expect(newMessage).toHaveFocus();
      for (let i = 0; i < 30 && !row.contains(document.activeElement); i += 1) await user.tab();
      await user.keyboard("{Escape}");
      expect(row).toHaveFocus();
    }

    await act(async () =>
      answer.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already committed" }))
    );
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(listed()).toEqual(["c1", "c9"]));
    expect(row).toHaveFocus();

    await user.keyboard("e");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(2));
    expect(listed()).toEqual(["c9"]);
    await showReads?.();
    showReads = null;
    await waitFor(() => expect(row).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.querySelector('[data-inbox-row="reply:c9"]')).toHaveFocus();
  } finally {
    await showReads?.();
    stopFocusFixup();
    await act(async () => landing.resolve({ dismissed: 1 }));
    cleanup();
    client.clear();
  }
});

test.each([
  {
    leaves: false,
    title: "a refused last-thread e-key dismiss keeps the focus off the body when its row returns",
  },
  {
    leaves: true,
    title:
      "a refused last-thread e-key dismiss keeps the focus on New message after the reader leaves",
  },
])("$title", async ({ leaves }) => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const dismissed = answerInboxDismisses().mockReturnValue(answer.promise);
  const client = seeded([replyRow("c1")]);
  renderInbox(client);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    const row = document.querySelector<HTMLElement>('[data-inbox-row="reply:c1"]');
    if (row === null) throw new Error("no row reply:c1");
    act(() => row.focus());
    await user.keyboard("e");
    await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(rowIds()).toEqual([]));
    const emptyList = screen.getByRole("region", { name: "Inbox list" });
    expect(emptyList).toHaveFocus();
    const newMessage = screen.getByRole("button", { name: "New message" });
    if (leaves) {
      await user.tab({ shift: true });
      expect(newMessage).toHaveFocus();
    }
    expect(client.isMutating()).toBe(1);

    await act(async () => answer.reject(new ApiError(404, { error: "not found" })));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not dismiss 1 thread: not found.");
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1"]));
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Dismiss: Root" })).toBeInTheDocument();
    expect(dismissed).toHaveBeenCalledTimes(1);
    if (leaves) expect(newMessage).toHaveFocus();
    else expect(screen.getByRole("region", { name: "Inbox list" })).toHaveFocus();
  } finally {
    await act(async () => answer.resolve({ dismissed: 1 }));
    cleanup();
    stopFocusFixup();
    client.clear();
  }
});

test.each([
  {
    hasNext: true,
    title: "below the split width `e` in the reading view keeps the focus in the view it moves to",
  },
  {
    hasNext: false,
    title:
      "below the split width `e` in the reading view of the last thread keeps the focus off the page body",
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
  const settle = Promise.withResolvers<{ dismissed: number }>();
  dismissed.mockReturnValue(settle.promise);
  const ask = issueAsk({ id: "ask-1", question: "Which approach?" });
  renderInbox(seeded([replyRow("c1")], [ask]));

  await waitFor(() => expect(rowIds()).toContain("reply:c1"));
  await user.click(screen.getAllByLabelText("Select Root")[0] as HTMLElement);
  await screen.findByText("1 selected");
  expect(screen.queryByLabelText("Snooze selected asks")).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Dismiss selected threads" })).toBeTruthy();

  const asksMark = [...document.querySelectorAll<HTMLElement>('[role="checkbox"]')].find(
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

test("Dismiss selected threads hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ dismissed: number }>();
  const dismiss = answerInboxDismisses().mockReturnValue(answer.promise);
  const client = seeded([replyRow("c1")]);
  const stopFixup = emulateChromiumFocusFixup();
  renderInbox(client);
  try {
    await user.click(await screen.findByRole("checkbox", { name: "Select Root" }));
    const button = screen.getByRole("button", { name: "Dismiss selected threads" });
    act(() => button.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(button).not.toBeInTheDocument();
    const empty = await screen.findByRole("region", { name: "Inbox empty state" });
    await waitFor(() => expect(empty).toHaveFocus());
  } finally {
    await act(async () => answer.resolve({ dismissed: 1 }));
    cleanup();
    stopFixup();
    client.clear();
  }
});

test("Select all over the Inbox's own read names every row of the group by id and drawn version", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockResolvedValue({ dismissed: 2 });
  renderInbox(seeded([replyRow("c1"), replyRow("c9")]));

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(screen.getAllByLabelText("Select Root")[0] as HTMLElement);
  await screen.findByText("1 selected");
  await pressBar(user, "Select all");
  await screen.findByText("Every row selected");

  await user.click(screen.getByRole("button", { name: "Dismiss selected threads" }));
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  expect(dismissed.mock.calls[0]?.[0]).toEqual({
    seen_replies: { "reply:c1": SEEN, "reply:c9": SEEN },
    threads: ["reply:c1", "reply:c9"],
  });
});

test("Select all in Done's paged list sends the narrowing with its Dismissed read's mark", async () => {
  const user = userEvent.setup();
  const dismissed = answerInboxDismisses();
  dismissed.mockResolvedValue({ dismissed: 2 });
  const client = seeded([]);
  client.setQueryData(dismissedThreadsQuery().queryKey, {
    pageParams: [undefined],
    pages: [
      threadsRead([
        replyRow("c1", { dismissed_at: "2026-10-12T01:00:00Z" }),
        replyRow("c9", { dismissed_at: "2026-10-12T00:00:00Z" }),
      ]),
    ],
  });
  renderInbox(client, "/?show=done");

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(screen.getAllByLabelText("Select Root")[0] as HTMLElement);
  await screen.findByText("1 selected");
  await pressBar(user, "Select all");
  await screen.findByText("Every row selected");

  await pressBar(user, "Move to Inbox selected threads");
  await waitFor(() => expect(dismissed).toHaveBeenCalledTimes(1));
  expect(dismissed.mock.calls[0]?.[0]).toEqual({
    dismiss_through: AS_OF,
    kind: ["reply", "agent"],
    restore: true,
  });
});

function seededDone(askType: "question" | "decision" | "approval" = "question"): QueryClient {
  const client = seeded(
    [],
    [],
    answersPage([answerEntry({ at: "2026-10-12T00:30:00Z", waiting_on_person: "bob" })])
  );
  client.setQueryData(dismissedThreadsQuery().queryKey, {
    pageParams: [undefined],
    pages: [
      threadsRead([
        dismissedAskThread("ask-1", "2026-10-12T01:00:00Z", { ask_type: askType }),
        replyRow("c1", { dismissed_at: "2026-10-12T01:30:00Z" }),
      ]),
    ],
  });
  return client;
}

async function moveAllToInbox(
  address: string,
  listed: readonly string[],
  askType: "question" | "decision" | "approval" = "question"
): Promise<{ body: unknown; by: "kind" | "type" }> {
  const user = userEvent.setup();
  const byKind = answerInboxDismisses();
  const byType = answerInboxDismissesByType();
  byKind.mockResolvedValue({ dismissed: listed.length });
  byType.mockResolvedValue({ dismissed: listed.length });
  renderInbox(seededDone(askType), address);
  await waitFor(() => expect(rowIds()).toEqual([...listed]));
  const first = document.querySelector<HTMLElement>(`[data-inbox-row="${listed[0]}"]`);
  await user.click(within(first as HTMLElement).getAllByRole("checkbox")[0] as HTMLElement);
  await screen.findByText("1 selected");
  await pressBar(user, "Select all");
  await screen.findByText("Every row selected");
  await pressBar(user, "Move to Inbox selected threads");
  await waitFor(() => expect(byKind.mock.calls.length + byType.mock.calls.length).toBe(1));
  const typed = byType.mock.calls[0];
  return typed === undefined
    ? { body: byKind.mock.calls[0]?.[0], by: "kind" }
    : { body: typed[0], by: "type" };
}

test.each([
  ["Type = Question", "/?show=done&type=question", ["reply:ask-1"], ["question"]],
  ["Type = Threads", "/?show=done&type=reply", ["reply:c1"], ["comment", "message", "agent"]],
  [
    "Type = Question and Threads",
    "/?show=done&type=question,reply",
    ["reply:c1", "reply:ask-1"],
    ["question", "comment", "message", "agent"],
  ],
] as const)(
  "Select all in Done under %s moves only the drawn types back",
  async (_case, address, listed, types) => {
    expect(await moveAllToInbox(address, listed)).toEqual({
      body: { dismiss_through: AS_OF, restore: true, type: [...types] },
      by: "type",
    });
  }
);

test("Done keeps an answered Decision thread under Decision and restores only Decision threads", async () => {
  expect(await moveAllToInbox("/?show=done&type=decision", ["reply:ask-1"], "decision")).toEqual({
    body: { dismiss_through: AS_OF, restore: true, type: ["decision"] },
    by: "type",
  });
});

test.each([
  ["another person only", "/?show=done&assignee=bob", ["reply:ask-1"]],
  [
    "the reader and another person",
    "/?show=done&assignee=alice&assignee=bob",
    ["reply:c1", "reply:ask-1"],
  ],
] as const)(
  "Select all in Done with Assignee = %s moves the selected rows back by id",
  async (_case, address, listed) => {
    expect(await moveAllToInbox(address, listed)).toEqual({
      body: { restore: true, threads: [...listed] },
      by: "kind",
    });
  }
);

test.each([
  ["the reader", "/?show=done&assignee=alice"],
  ["everyone", "/?show=done&assignee=everyone"],
] as const)(
  "Select all in Done with no Type and Assignee = %s sends the narrowing",
  async (_case, address) => {
    expect(await moveAllToInbox(address, ["reply:c1", "reply:ask-1"])).toEqual({
      body: { dismiss_through: AS_OF, kind: ["reply", "agent"], restore: true },
      by: "kind",
    });
  }
);

test("Select all in Done under Threads sends all three server types", async () => {
  const user = userEvent.setup();
  const byKind = answerInboxDismisses();
  const byType = answerInboxDismissesByType();
  byType.mockResolvedValue({ dismissed: 2 });
  const client = seeded([]);
  client.setQueryData(dismissedThreadsQuery().queryKey, {
    pageParams: [undefined],
    pages: [
      threadsRead([
        replyRow("c1", { dismissed_at: "2026-10-12T01:30:00Z" }),
        replyRow("q1", { ask_type: "question", dismissed_at: "2026-10-12T01:15:00Z", kind: "ask" }),
        replyRow("c9", { dismissed_at: "2026-10-12T01:00:00Z" }),
      ]),
    ],
  });
  renderInbox(client, "/?show=done&type=reply");

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(screen.getAllByLabelText("Select Root")[0] as HTMLElement);
  await screen.findByText("1 selected");
  await pressBar(user, "Select all");
  await screen.findByText("Every row selected");
  await pressBar(user, "Move to Inbox selected threads");
  await waitFor(() => expect(byType).toHaveBeenCalledTimes(1));
  expect(byType.mock.calls[0]?.[0]).toEqual({
    dismiss_through: AS_OF,
    restore: true,
    type: ["comment", "message", "agent"],
  });
  expect(byKind).not.toHaveBeenCalled();
});

test("an old server's 404 refuses the Move to Inbox by type and puts the rows back", async () => {
  const user = userEvent.setup();
  const byKind = answerInboxDismisses();
  const byType = answerInboxDismissesByType();
  byType.mockRejectedValue(
    new ApiError(404, {
      code: "NOT_FOUND",
      error: "no route for POST /api/v1/me/inbox/dismiss-by-type",
    })
  );
  const client = seeded([]);
  client.setQueryData(dismissedThreadsQuery().queryKey, {
    pageParams: [undefined],
    pages: [
      threadsRead([
        replyRow("c1", { dismissed_at: "2026-10-12T01:30:00Z" }),
        replyRow("c9", { dismissed_at: "2026-10-12T01:00:00Z" }),
      ]),
    ],
  });
  renderInbox(client, "/?show=done&type=reply");

  await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
  await user.click(screen.getAllByLabelText("Select Root")[0] as HTMLElement);
  await pressBar(user, "Select all");
  await screen.findByText("Every row selected");
  await pressBar(user, "Move to Inbox selected threads");
  await waitFor(() => expect(byType).toHaveBeenCalledTimes(1));
  await waitFor(() =>
    expect(document.querySelector("[data-inbox-dismiss-refused]")?.textContent).toContain(
      "Could not move 2 threads back to the Inbox"
    )
  );
  expect(rowIds()).toEqual(["reply:c1", "reply:c9"]);
  expect(byKind).not.toHaveBeenCalled();
});
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

test.each([
  ["a short row, in the phone layout", undefined],
  ["a short row, beside the reading column", 1440],
] as const)(
  "a thread row drawn as %s reads a deleted root as deleted and marks an edited one",
  async (_layout, width) => {
    const was = testWindow.innerWidth;
    if (width !== undefined) testWindow.happyDOM.setViewport({ width });
    try {
      renderInbox(
        seeded([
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
      cleanup();
      testWindow.happyDOM.setViewport({ width: was });
    }
  }
);

test.each(lateEndings)(
  "a dismissal %s says it may have been made, not that it was refused",
  async (_ending, { end, stopped }) => {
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
      spyOn(api, "listMyReplies").mockResolvedValue(threadsRead([replyRow("c9")]));
      await end(client, dismissed);
      expect(rowIds(), "the list was not read again").toEqual(["reply:c9"]);
      expect(screen.getByRole("alert").textContent).toBe(
        stoppedWriteNote("the dismissal of 1 thread", "made", {
          anew: "Dismissing it again sends a new write.",
          stopped,
        })
      );
    } finally {
      realClock();
      client.clear();
    }
  }
);

test.each(lateEndings)(
  "a move back to the Inbox %s says it may have been made",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const dismissed = answerInboxDismisses();
    dismissed.mockRejectedValue(
      new NetworkError("/api/v1/me/inbox/dismiss", new TypeError("Failed to fetch"))
    );
    const client = seeded([]);
    client.setQueryData(dismissedThreadsQuery().queryKey, {
      pageParams: [undefined],
      pages: [
        threadsRead([
          replyRow("c1", { dismissed_at: "2026-10-12T01:00:00Z" }),
          replyRow("c9", { dismissed_at: "2026-10-12T00:00:00Z" }),
        ]),
      ],
    });
    renderInbox(client, "/?show=done");
    try {
      await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
      await user.click(document.querySelector('[data-inbox-dismiss="reply:c1"]') as HTMLElement);
      spyOn(api, "listMyThreadsV2").mockResolvedValue(
        threadsV2Of(threadsRead([replyRow("c9", { dismissed_at: "2026-10-12T00:00:00Z" })]))
      );
      await end(client, dismissed);
      expect(rowIds(), "the list was not read again").toEqual(["reply:c9"]);
      expect(screen.getByRole("alert").textContent).toBe(
        stoppedWriteNote("the move of 1 thread back to the Inbox", "made", {
          anew: "Moving it back again sends a new write.",
          stopped,
        })
      );
    } finally {
      realClock();
      client.clear();
    }
  }
);

test.each(lateEndings)(
  "a bulk snooze %s says it may have been saved, not that it was refused",
  async (_ending, { end, stopped }) => {
    const snoozes = answerAskSnoozes().mockRejectedValue(
      new NetworkError("/api/v2/me/marks/ask/ask-1", new TypeError("Failed to fetch"))
    );
    restores.push(snoozes);
    const ask = issueAsk({ id: "ask-1", question: "Which approach?" });
    restores.push(spyOn(api, "getInbox").mockResolvedValue([ask]));
    const client = seeded([], [ask]);
    renderInbox(client);
    try {
      await screen.findByText("Which approach?");
      const user = userEvent.setup();
      const asksMark = [...document.querySelectorAll<HTMLElement>('[role="checkbox"]')][0];
      await user.click(asksMark as HTMLElement);
      await screen.findByText("1 selected");
      jest.useFakeTimers();
      const picker = screen.getByLabelText("Snooze selected asks");
      await pickIn(userOnFakeClock(), () => picker, "Tomorrow");
      await end(client, snoozes);
      await waitFor(() =>
        expect(screen.getByRole("alert").textContent).toBe(
          stoppedWriteNote("the snooze of 1 of 1", "saved", {
            anew: "It stays marked, and the next pick snoozes it as a new write.",
            stopped,
          })
        )
      );
    } finally {
      realClock();
      client.clear();
    }
  }
);

test("a bulk snooze whose asks may each have been saved counts the answers it does not name", async () => {
  const lost = new Set<string>();
  const snoozes = answerAskSnoozes().mockImplementation((id, body, bounds) => {
    const path = `/api/v2/me/marks/ask/${id}`;
    bounds.sent?.({ body, method: "PATCH", path });
    const again = lost.has(id);
    lost.add(id);
    return Promise.reject(
      again
        ? refusedNamingNoKey(403, "FORBIDDEN", `no access to ${id}`)
        : new NetworkError(path, new TypeError("Failed to fetch"))
    );
  });
  restores.push(snoozes);
  const asks = [
    issueAsk({ id: "ask-1", question: "Which approach?" }),
    issueAsk({ id: "ask-2", question: "Which name?" }),
  ];
  restores.push(spyOn(api, "getInbox").mockResolvedValue(asks));
  const client = seeded([], asks);
  renderInbox(client);
  try {
    await screen.findByText("Which name?");
    const user = userEvent.setup();
    for (const mark of document.querySelectorAll<HTMLElement>(
      '[data-inbox-row] [role="checkbox"]'
    )) {
      await user.click(mark);
    }
    await screen.findByText("2 selected");
    jest.useFakeTimers();
    const picker = screen.getByLabelText("Snooze selected asks");
    await pickIn(userOnFakeClock(), () => picker, "Tomorrow");
    await tick(5_000);
    expect(screen.getByRole("alert").textContent).toBe(
      "Dispatch has not confirmed the snooze of 2 of 2: it may have been saved. " +
        'Dispatch\'s last answer: "no access to ask-1". Dispatch gave 1 other answer too. ' +
        "They stay marked, and the next pick snoozes them as a new write."
    );
  } finally {
    realClock();
    client.clear();
  }
});
