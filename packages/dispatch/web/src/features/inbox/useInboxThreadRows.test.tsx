/**
 * `useInboxThreadRows` over Done's paged reads: the pages are flattened
 * once per set of pages, so the rows the hook hands the motion hold keep their identity between
 * renders.
 *
 * The hold adopts what it is given by identity and sets state whenever it differs
 * (`motion-hold.ts`), so a flatten made afresh on every render sets state on every render and
 * never settles - React ends that loop by throwing "Maximum update depth exceeded" and the page
 * draws its error boundary instead of the reader's dismissed threads.
 */

import { afterEach, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: adoption must follow a bare outside pointerup, without user-event's mouseup or click.
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";

import { correction, correctionFeed, DELETION } from "../../__tests__/correction-feed";
import { api } from "../../__tests__/shared-api";
import { ApiError } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import {
  dismissedThreadsQuery,
  inboxThreadsKey,
  inboxThreadsQuery,
  myAnswersQuery,
  whoAmIQuery,
} from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { MyAnswersResponse, MyRepliesResponse, MyReplyRow } from "../../api/types";
import type { InboxShow } from "../refs/routes";
import { replyRow } from "../threads/replies-fixture";
import { holdThreadsRead } from "./inbox-page-fixture";
import { rowId } from "./list-row";
import { ThreadTitle } from "./ThreadTitle";
import { useInboxThreadRows } from "./useInboxThreadRows";

const AS_OF = "2026-10-12T02:00:00Z";

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

function dismissedPage(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return { as_of: AS_OF, limit: 0, offset: 0, rows: [...rows], total: rows.length };
}

/** The answers read with nothing on it: Done's second read, which these rows leave empty. */
const NO_ANSWERS: MyAnswersResponse = { limit: 50, offset: 0, rows: [], total: 0 };

/** No row kept in place by a change of answer: one map for every render, as the Inbox holds. */
const NO_KEPT: ReadonlyMap<string, string> = new Map();

/** A client holding the sign-in read, one settled page of the Dismissed read and an empty
 *  answers read, so the hook renders over pages it never has to fetch. */
function seeded(rows: readonly MyReplyRow[]): QueryClient {
  restores.push(spyOn(api, "listMyReplies").mockResolvedValue(dismissedPage(rows)));
  restores.push(spyOn(api, "listMyAnswers").mockResolvedValue(NO_ANSWERS));
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(dismissedThreadsQuery().queryKey, {
    pageParams: [undefined],
    pages: [dismissedPage(rows)],
  });
  client.setQueryData(myAnswersQuery().queryKey, { pageParams: [0], pages: [NO_ANSWERS] });
  return client;
}

/** How many times the harness has rendered, which is what a hook that sets state on every render
 *  runs away with. */
let renders = 0;

/** One of the reader's two lists: its thread rows by id, under a list that says whether its read
 *  stands refused (`data-refused`). */
function Harness({ asksOnly = false, show }: { asksOnly?: boolean; show: InboxShow }): ReactNode {
  renders += 1;
  const listRef = useRef<HTMLUListElement>(null);
  const threads = useInboxThreadRows({ asksOnly, keptAt: NO_KEPT, listRef, show });
  return (
    <ul
      data-adopting={String(threads.adopting)}
      data-answered={String(threads.answered)}
      data-ready={String(threads.ready)}
      data-refused={String(threads.refused)}
      ref={listRef}
    >
      {threads.rows.map((row) => (
        <li data-inbox-row={rowId(row)} key={rowId(row)} />
      ))}
    </ul>
  );
}

function rowIds(): string[] {
  return [...document.querySelectorAll("[data-inbox-row]")].map(
    (row) => row.getAttribute("data-inbox-row") ?? ""
  );
}

/** What the harness draws: whether its read stands refused, and its rows by id. */
function drawn(): { refused: string | null; rows: string[] } {
  const list = document.querySelector("[data-refused]");
  return { refused: list?.getAttribute("data-refused") ?? null, rows: rowIds() };
}

test("Done's pages are flattened once, so a second render over them sets no state", async () => {
  const client = seeded([
    replyRow("c1", { dismissed_at: "2026-10-12T01:00:00Z" }),
    replyRow("c9", { dismissed_at: "2026-10-12T00:00:00Z" }),
  ]);
  renders = 0;
  const view = render(
    <QueryClientProvider client={client}>
      <Harness show="done" />
    </QueryClientProvider>
  );

  try {
    await waitFor(() => expect(rowIds()).toEqual(["reply:c1", "reply:c9"]));
    const settled = renders;

    // One render asked for, one render made: the rows the hold compares are the same array, so
    // its layout effect has nothing to adopt and asks for no render of its own.
    view.rerender(
      <QueryClientProvider client={client}>
        <Harness show="done" />
      </QueryClientProvider>
    );
    expect(renders).toBe(settled + 1);
    expect(rowIds()).toEqual(["reply:c1", "reply:c9"]);
  } finally {
    view.unmount();
  }
});

// The Inbox read stands refused from a fetch refused after its retries until a fetch answers:
// through a refetch still out, through a write by hand into the read's answer, as a dismiss's
// optimistic apply makes, which marks the query a success though no fetch answered, and through
// a cancel of a refetch out under such a write, which puts the written state back as settled.
test("a refused thread read stays refused through a write by hand, a refetch and its cancel, until a read answers", async () => {
  const refuse = () =>
    Promise.reject(new ApiError(500, { code: "TEST_REFUSED", error: "test refusal" }));
  // What the next thread read does: answer, be refused, or wait until the row answers it.
  let reply: () => Promise<MyRepliesResponse> = refuse;
  const hold = () => {
    const held = Promise.withResolvers<MyRepliesResponse>();
    reply = () => held.promise;
    return held;
  };
  restores.push(spyOn(api, "listMyReplies").mockImplementation(() => reply()));
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const { queryKey } = inboxThreadsQuery();
  const view = render(
    <QueryClientProvider client={client}>
      <Harness show="inbox" />
    </QueryClientProvider>
  );

  try {
    await waitFor(() => expect(drawn()).toEqual({ refused: "true", rows: [] }));

    // A refetch out: TanStack puts the query, which holds no answer, back to `pending`.
    let held = hold();
    let asked = Promise.resolve();
    await act(async () => {
      asked = client.refetchQueries({ queryKey });
    });
    expect(drawn()).toEqual({ refused: "true", rows: [] });
    await act(async () => {
      held.resolve(dismissedPage([replyRow("c1"), replyRow("c2")]));
      await asked;
    });
    expect(drawn()).toEqual({ refused: "false", rows: ["reply:c1", "reply:c2"] });

    // A refused refetch keeps the rows the read answered before it.
    reply = refuse;
    await act(async () => {
      await client.refetchQueries({ queryKey });
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c1", "reply:c2"] });

    // The dismiss's optimistic apply takes a row out of the answer by hand.
    act(() => {
      client.setQueryData(queryKey, dismissedPage([replyRow("c2")]));
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c2"] });

    held = hold();
    await act(async () => {
      asked = client.refetchQueries({ queryKey });
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c2"] });

    // A refused dismiss's rollback writes the row back by hand while that refetch is out, and the
    // next dismiss's apply gives the refetch up: TanStack puts back the state the write left, now
    // settled, with nothing failed in it, though no fetch has answered.
    act(() => {
      client.setQueryData(queryKey, dismissedPage([replyRow("c1"), replyRow("c2")]));
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c1", "reply:c2"] });
    await act(async () => {
      await client.cancelQueries({ queryKey });
      await asked;
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c1", "reply:c2"] });

    held = hold();
    await act(async () => {
      asked = client.refetchQueries({ queryKey });
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c1", "reply:c2"] });
    await act(async () => {
      held.resolve(dismissedPage([replyRow("c2")]));
      await asked;
    });
    expect(drawn()).toEqual({ refused: "false", rows: ["reply:c2"] });
  } finally {
    view.unmount();
    client.clear();
  }
});

// Each Inbox read keeps the rows it held through a failed refetch, so a post's correction writes
// its own facts into the rows the cache holds (`markCorrectedPost`). A row whose root is the post
// reads as edited, then, once deleted, as the deleted line with no word of its subject; a row whose
// latest reply is the post keeps no first line of it. The Inbox list holds a comment thread's row
// and Done a message thread's, and every refetch fails.

const COMMENT_ROOT = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d";
const MESSAGE_ROOT = "b2c3d4e5-f6a7-4b8c-9d0e-1f2a3b4c5d6e";
const LAST_REPLY = "c3d4e5f6-a7b8-4c9d-8e1f-2a3b4c5d6e7f";

/** One of the reader's two lists as its rows draw their titles. */
function ThreadTitles({ show }: { show: InboxShow }): ReactNode {
  const listRef = useRef<HTMLUListElement>(null);
  const threads = useInboxThreadRows({ asksOnly: false, keptAt: NO_KEPT, listRef, show });
  return (
    <ul ref={listRef}>
      {threads.rows.map((row) =>
        row.kind === "thread" ? (
          <li data-inbox-row={rowId(row)} key={rowId(row)}>
            <ThreadTitle className="" thread={row.thread} />
          </li>
        ) : null
      )}
    </ul>
  );
}

test("a thread row whose refetch fails after its post's edit and delete reads as edited, then deleted", async () => {
  const commentThread = replyRow(COMMENT_ROOT, {
    reply: { ...replyRow(COMMENT_ROOT).reply, first_line: "Holding it.", id: LAST_REPLY },
    subject: "Hold the deploy.",
  });
  const messageThread = replyRow(MESSAGE_ROOT, {
    kind: "message",
    ref: `/issues/CORE-1/messages/${MESSAGE_ROOT}`,
    subject: "Ship on Friday.",
  });
  let failing = false;
  restores.push(
    spyOn(api, "listMyReplies").mockImplementation(async (page) => {
      if (failing) throw new Error("the Inbox read failed");
      return dismissedPage([page.state === "dismissed" ? messageThread : commentThread]);
    }),
    spyOn(api, "listMyAnswers").mockResolvedValue(NO_ANSWERS)
  );
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const feed = correctionFeed(client);
  function Page(): ReactNode {
    useEventFeed();
    return (
      <>
        <ThreadTitles show="inbox" />
        <ThreadTitles show="done" />
      </>
    );
  }
  const view = render(
    <QueryClientProvider client={client}>
      <Page />
    </QueryClientProvider>
  );
  const title = (id: string) =>
    document.querySelector(`[data-inbox-row="reply:${id}"]`)?.textContent ?? null;

  try {
    await waitFor(() =>
      expect([title(COMMENT_ROOT), title(MESSAGE_ROOT)]).toEqual([
        "Hold the deploy.",
        "Ship on Friday.",
      ])
    );
    feed.start();
    failing = true;

    await feed.deliver(correction("comment", COMMENT_ROOT, true), [inboxThreadsKey]);
    await feed.deliver(correction("message", MESSAGE_ROOT, true), [inboxThreadsKey]);
    expect([title(COMMENT_ROOT), title(MESSAGE_ROOT)]).toEqual([
      "Hold the deploy. · edited",
      "Ship on Friday. · edited",
    ]);

    await feed.deliver(correction("comment", COMMENT_ROOT, false), [inboxThreadsKey]);
    await feed.deliver(correction("message", MESSAGE_ROOT, false), [inboxThreadsKey]);
    expect([title(COMMENT_ROOT), title(MESSAGE_ROOT)]).toEqual([
      "Deleted by alice",
      "Deleted by alice",
    ]);

    // The delete of the row's latest reply takes its first line, which the row's card prints.
    await feed.deliver(correction("comment", LAST_REPLY, false), [inboxThreadsKey]);
    expect(client.getQueryData(inboxThreadsQuery().queryKey)?.rows?.[0]?.reply).toEqual({
      ...commentThread.reply,
      ...DELETION,
      first_line: "",
    });
  } finally {
    view.unmount();
    feed.restore();
    client.clear();
  }
});

// A sign-in that is no person never makes the thread read, which needs the person scope, so the
// list holds no thread row whatever it would answer: that none is its answer, once the sign-in read
// says so, and the Filter's counts are drawn over the asks alone. Before the sign-in read answers,
// nothing is known.
test("a sign-in that is no person answers the thread side with none, once the sign-in read says so", async () => {
  const whoAmI = Promise.withResolvers<{ event_head: string; kind: string; login: string }>();
  restores.push(spyOn(api, "whoAmI").mockReturnValue(whoAmI.promise as never));
  const listMyReplies = spyOn(api, "listMyReplies");
  restores.push(listMyReplies);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <Harness show="inbox" />
    </QueryClientProvider>
  );
  const answered = () => document.querySelector("[data-answered]")?.getAttribute("data-answered");
  try {
    expect(answered()).toBe("false");
    await act(async () => {
      whoAmI.resolve({ event_head: "0", kind: "session", login: "planner" });
      await whoAmI.promise;
    });
    await waitFor(() => expect(answered()).toBe("true"));
    expect(listMyReplies).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
  }
});

test("a first refusal and the first rows after it adopt their readiness and refusal with the rows", async () => {
  const threads = holdThreadsRead();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <QueryClientProvider client={client}>
      <Harness show="inbox" />
    </QueryClientProvider>
  );
  try {
    const list = screen.getByRole("list");
    await userEvent.setup().pointer({ keys: "[MouseLeft>]", target: list });
    await threads.refuse(new ApiError(404, { code: "SOURCE_NOT_FOUND", error: "test refusal" }));
    await waitFor(() => expect(list).toHaveAttribute("data-adopting", "true"));
    expect(list).toHaveAttribute("data-ready", "false");
    expect(list).toHaveAttribute("data-answered", "false");
    expect(drawn()).toEqual({ refused: "false", rows: [] });

    // Release outside without a click; user-event's release also clicks the common ancestor.
    fireEvent.pointerUp(document.body);
    await waitFor(() => expect(list).toHaveAttribute("data-adopting", "false"));
    expect(list).toHaveAttribute("data-ready", "true");
    expect(list).toHaveAttribute("data-answered", "false");
    expect(drawn()).toEqual({ refused: "true", rows: [] });

    const fresh = threads.nextRead();
    await userEvent.setup().pointer({ keys: "[MouseLeft>]", target: list });
    let refetched = Promise.resolve();
    await act(async () => {
      refetched = client.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey });
      await fresh.requested;
    });
    await threads.land([replyRow("c1")]);
    await act(() => refetched);
    expect(list).toHaveAttribute("data-adopting", "true");
    expect(list).toHaveAttribute("data-ready", "true");
    expect(list).toHaveAttribute("data-answered", "false");
    expect(drawn()).toEqual({ refused: "true", rows: [] });

    // Release outside without a click; user-event's release also clicks the common ancestor.
    fireEvent.pointerUp(document.body);
    await waitFor(() => expect(drawn()).toEqual({ refused: "false", rows: ["reply:c1"] }));
    expect(list).toHaveAttribute("data-adopting", "false");
    expect(list).toHaveAttribute("data-ready", "true");
    expect(list).toHaveAttribute("data-answered", "true");
  } finally {
    view.unmount();
    threads.restore();
    client.clear();
  }
});

test.each([
  { asksOnly: true, person: true },
  { asksOnly: false, person: false },
])(
  "a list with person=$person and asksOnly=$asksOnly is ready without a thread query",
  async ({ asksOnly, person }) => {
    const read = spyOn(api, "listMyReplies").mockResolvedValue(dismissedPage([]));
    const signIn = spyOn(api, "whoAmI").mockRejectedValue(
      new ApiError(401, { error: "not a person" })
    );
    const client = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    if (person) {
      client.setQueryData(whoAmIQuery().queryKey, {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
    }
    const view = render(
      <QueryClientProvider client={client}>
        <Harness asksOnly={asksOnly} show="inbox" />
      </QueryClientProvider>
    );
    try {
      if (!person) {
        await waitFor(() =>
          expect(client.getQueryState(whoAmIQuery().queryKey)?.status).toBe("error")
        );
      }
      expect(screen.getByRole("list")).toHaveAttribute("data-ready", "true");
      expect(screen.getByRole("list")).toHaveAttribute("data-adopting", "false");
      expect(drawn()).toEqual({ refused: "false", rows: [] });
      expect(read).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      read.mockRestore();
      signIn.mockRestore();
      client.clear();
    }
  }
);

test("Done adopts a refused dismissed read and its replacement with the combined rows", async () => {
  const threads = holdThreadsRead("dismissed");
  const user = userEvent.setup();
  restores.push(spyOn(api, "listMyAnswers").mockResolvedValue(NO_ANSWERS));
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <QueryClientProvider client={client}>
      <Harness show="done" />
    </QueryClientProvider>
  );
  try {
    const list = screen.getByRole("list");
    await user.pointer({ keys: "[MouseLeft>]", target: list });
    await threads.refuse(new ApiError(503, { code: "TEST_REFUSED", error: "test refusal" }));
    await waitFor(() => expect(list).toHaveAttribute("data-adopting", "true"));
    expect(list).toHaveAttribute("data-ready", "false");
    expect(drawn()).toEqual({ refused: "false", rows: [] });

    await user.pointer({ keys: "[/MouseLeft]", target: document.body });
    await waitFor(() => expect(list).toHaveAttribute("data-adopting", "false"));
    expect(list).toHaveAttribute("data-ready", "true");
    expect(list).toHaveAttribute("data-answered", "true");
    expect(drawn()).toEqual({ refused: "true", rows: [] });

    const fresh = threads.nextRead();
    await user.pointer({ coords: { x: 8, y: 8 }, target: list });
    await user.pointer({ keys: "[MouseLeft>]", target: list });
    let refetched = Promise.resolve();
    await act(async () => {
      refetched = client.invalidateQueries({ queryKey: dismissedThreadsQuery().queryKey });
      await fresh.requested;
    });
    await threads.land([replyRow("c1", { dismissed_at: "2026-10-12T01:00:00Z" })]);
    await act(() => refetched);
    expect(list).toHaveAttribute("data-adopting", "true");
    expect(list).toHaveAttribute("data-ready", "true");
    expect(drawn()).toEqual({ refused: "true", rows: [] });

    await user.pointer({ keys: "[/MouseLeft]", target: document.body });
    await waitFor(() => expect(drawn()).toEqual({ refused: "false", rows: ["reply:c1"] }));
    expect(list).toHaveAttribute("data-adopting", "false");
  } finally {
    view.unmount();
    threads.restore();
    client.clear();
  }
});
