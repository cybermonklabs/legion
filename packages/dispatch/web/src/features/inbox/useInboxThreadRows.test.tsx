import { afterEach, expect, spyOn, test } from "bun:test";
import type { MyAnswersResponse, MyRepliesResponse, MyReplyRow } from "@legion/contracts";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: adoption must follow a bare outside pointerup, without user-event's mouseup or click.
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef } from "react";
import { quietConsoleError } from "../../__tests__/act-warnings";
import { correction, correctionFeed, DELETION } from "../../__tests__/correction-feed";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import {
  dismissedThreadsQuery,
  inboxThreadsKey,
  inboxThreadsQuery,
  whoAmIQuery,
} from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { InboxShow } from "../refs/routes";
import { replyRow } from "../threads/replies-fixture";
import { answersV2Of, threadsV2Of } from "./done-fixture";
import { holdThreadsRead } from "./inbox-page-fixture";
import { rowId } from "./list-row";
import { ThreadTitle } from "./ThreadTitle";
import { useInboxThreadRows } from "./useInboxThreadRows";

const AS_OF = "2026-10-12T02:00:00Z";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

function dismissedPage(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return { as_of: AS_OF, limit: 0, offset: 0, rows: [...rows], total: rows.length };
}

const NO_ANSWERS: MyAnswersResponse = { limit: 50, offset: 0, rows: [], total: 0 };

const NO_KEPT: ReadonlyMap<string, string> = new Map();

function Harness({ asksOnly = false, show }: { asksOnly?: boolean; show: InboxShow }): ReactNode {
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

function drawn(): { refused: string | null; rows: string[] } {
  const list = document.querySelector("[data-refused]");
  return { refused: list?.getAttribute("data-refused") ?? null, rows: rowIds() };
}

test("a refused thread read stays refused through a write by hand, a refetch and its cancel, until a read answers", async () => {
  const refuse = () =>
    Promise.reject(new ApiError(500, { code: "TEST_REFUSED", error: "test refusal" }));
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

    reply = refuse;
    await act(async () => {
      await client.refetchQueries({ queryKey });
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c1", "reply:c2"] });

    act(() => {
      client.setQueryData(queryKey, dismissedPage([replyRow("c2")]));
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c2"] });

    held = hold();
    await act(async () => {
      asked = client.refetchQueries({ queryKey });
    });
    expect(drawn()).toEqual({ refused: "true", rows: ["reply:c2"] });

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

const COMMENT_ROOT = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d";
const MESSAGE_ROOT = "b2c3d4e5-f6a7-4b8c-9d0e-1f2a3b4c5d6e";
const LAST_REPLY = "c3d4e5f6-a7b8-4c9d-8e1f-2a3b4c5d6e7f";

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
    spyOn(api, "listMyReplies").mockImplementation(async () => {
      if (failing) throw new Error("the Inbox read failed");
      return dismissedPage([commentThread]);
    }),
    spyOn(api, "listMyThreadsV2").mockImplementation(async () => {
      if (failing) throw new Error("the Inbox read failed");
      return threadsV2Of(dismissedPage([messageThread]));
    }),
    spyOn(api, "listMyAnswersV2").mockResolvedValue(answersV2Of(NO_ANSWERS))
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
  restores.push(spyOn(api, "listMyAnswersV2").mockResolvedValue(answersV2Of(NO_ANSWERS)));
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

function FailureDetails(): ReactNode {
  useQuery({ queryFn: () => Promise.resolve(1), queryKey: ["failure-details"] });
  return <p>Failure details</p>;
}

function ListWithFailureDetails(): ReactNode {
  const listRef = useRef<HTMLUListElement>(null);
  const threads = useInboxThreadRows({
    asksOnly: false,
    keptAt: NO_KEPT,
    listRef,
    show: "inbox",
  });
  return (
    <>
      <ul data-ready={String(threads.ready)} ref={listRef} />
      {threads.rowsRead.failed ? <FailureDetails /> : null}
    </>
  );
}

test("a part that reads for itself, drawn with the failure, does not update the list during that draw", async () => {
  let failing = false;
  restores.push(
    spyOn(api, "listMyReplies").mockImplementation(async () => {
      if (failing) throw new ApiError(500, { code: "TEST_REFUSED", error: "test refusal" });
      return dismissedPage([]);
    })
  );
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <QueryClientProvider client={client}>
      <ListWithFailureDetails />
    </QueryClientProvider>
  );
  const logged = quietConsoleError();
  restores.push(logged);
  try {
    await waitFor(() => expect(screen.getByRole("list")).toHaveAttribute("data-ready", "true"));
    failing = true;
    await act(() => client.invalidateQueries({ queryKey: inboxThreadsQuery().queryKey }));
    expect(screen.getByText("Failure details")).toBeInTheDocument();
    expect(logged.mock.calls.map(([text]) => String(text))).toEqual([]);
  } finally {
    view.unmount();
    client.clear();
  }
});
