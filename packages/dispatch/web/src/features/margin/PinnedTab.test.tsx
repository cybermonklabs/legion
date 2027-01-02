import { beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import type {
  Comment,
  CommentWithTrees,
  DispatchEvent,
  IssueAskRow,
  MessageWithTrees,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { movedMessage } from "../../__tests__/comment-fixture";
import { correction, correctionFeed } from "../../__tests__/correction-feed";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { lostConnectionReads } from "../../api/event-refresh";
import { issueAsksQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import { pinnedItemOf } from "../issue/pins";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import { anchoredAsk, comment as commentFixture, stubViewport } from "./margin-fixture";
import { PinnedTab } from "./PinnedTab";
import { type MarginAsksRead, useAnsweredAsks } from "./useAnsweredAsks";
import { type MarginOwner, type MarkPlacement, useMarginItems } from "./useMarginItems";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const messageEvent: DispatchEvent = {
  actor: { id: "alice", kind: "user" },
  created_at: "2026-09-10T00:00:00Z",
  id: 1,
  issue_key: "CORE-1",
  notify: false,
  payload: {
    author: { id: "alice", kind: "user" },
    body: "Pinned message\n\n- item",
    broadcast_id: null,
    reply_block: null,
    created_at: "2026-09-10T00:00:00Z",
    deliveries: [],
    id: "message-1",
    in_reply_to: null,
    issue_key: "CORE-1",
    target: null,
  },
  seq: 1,
  type: "message.created",
};

test("PinnedTab renders pinned event bodies as Markdown", async () => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <PinnedTab
        conversations={[]}
        events={[messageEvent]}
        onUnpin={() => {}}
        onUnpinConversation={() => {}}
        pinnedIds={["1"]}
      />
    </QueryClientProvider>
  );
  try {
    expect(await screen.findByRole("list")).not.toBeNull();
    expect(screen.getByRole("listitem").textContent).toBe("item");
  } finally {
    view.unmount();
  }
});

test("a pinned lifecycle event remains removable", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const lifecycleEvent: Extract<DispatchEvent, { type: "comment.resolved" }> = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-10T00:01:00Z",
    id: 2,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      anchor: null,
      artifact_name: "spec",
      ask_id: null,
      author: { id: "alice", kind: "user" },
      answers: null,
      artifact_id: null,
      body: "Pinned lifecycle comment",
      reply_block: null,
      created_at: "2026-09-10T00:00:00Z",
      deliveries: [],
      edited_at: null,
      id: "comment-1",
      issue_key: "CORE-1",
      mentions: [],
      reply_to: null,
      resolved: true,
      resolved_at: "2026-09-10T00:01:00Z",
      resolved_by: { id: "alice", kind: "user" },
      suggestion: null,
      turn: null,
    },
    seq: 2,
    type: "comment.resolved",
  };
  const removed: number[] = [];
  const view = render(
    <QueryClientProvider client={queryClient}>
      <PinnedTab
        conversations={[]}
        events={[lifecycleEvent]}
        onUnpin={(eventId) => removed.push(eventId)}
        onUnpinConversation={() => {}}
        pinnedIds={["2"]}
      />
    </QueryClientProvider>
  );

  try {
    await user.click(await screen.findByRole("button", { name: "Unpin" }));
    expect(removed).toEqual([2]);
  } finally {
    view.unmount();
  }
});

test.each([
  { offers: false, status: 422 },
  { offers: true, status: 503 },
])("Pinned asks that Dispatch answers with $status offer Retry: $offers", ({ offers, status }) => {
  const view = render(
    <PinnedTab
      asksStatus={{
        error: new ApiError(status, { code: "TEST", error: "no" }),
        pending: false,
        retry: () => {},
        retrying: false,
      }}
      conversations={[]}
      events={[]}
      onUnpin={() => {}}
      onUnpinConversation={() => {}}
      pinnedIds={[]}
    />
  );
  try {
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load this issue's asks.");
    expect(screen.queryAllByRole("button", { name: "Retry" })).toHaveLength(offers ? 1 : 0);
  } finally {
    view.unmount();
  }
});

test("Unpin hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const restoreWidth = stubViewport(1280);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const client = new QueryClient();
  function MarginPins() {
    const [pinned, setPinned] = useState(true);
    return (
      <aside>
        <button type="button">Pinned</button>
        <PinnedTab
          conversations={[]}
          events={pinned ? [messageEvent] : []}
          onUnpin={() => setPinned(false)}
          onUnpinConversation={() => {}}
          pinnedIds={pinned ? ["1"] : []}
        />
      </aside>
    );
  }
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginPins />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const unpin = await screen.findByRole("button", { name: "Unpin" });
    act(() => unpin.focus());
    await user.keyboard("{Enter}");
    expect(unpin).not.toBeInTheDocument();
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Pinned" }));
  } finally {
    view.unmount();
    stopFocusFixup();
    restoreWidth();
  }
});

test("a pinned card's agent byline links to its live conversation", () => {
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const agent = {
    id: "session-one",
    kind: "session" as const,
    origin: { session_title: "Implementer" },
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <PinnedTab
          conversations={[
            {
              id: "ask:ask-1",
              kind: "ask",
              reading: false,
              recordId: "ask-1",
              words: {
                at: "2026-09-10T00:00:00Z",
                author: agent,
                body: "Pinned question",
                deleted: null,
                edited: null,
                issue: "CORE-1",
                questionDocument: null,
              },
            },
          ]}
          events={[{ ...messageEvent, actor: agent }]}
          onUnpin={() => {}}
          onUnpinConversation={() => {}}
          pinnedIds={["ask:ask-1", "1"]}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const names = screen.getAllByRole("link", { name: "Implementer" });
    expect(names.map((name) => name.getAttribute("href"))).toEqual([
      "/agents/session-one/live",
      "/agents/session-one/live",
    ]);
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

test("a pinned conversation whose post was deleted says so in place of its body", () => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <PinnedTab
          conversations={[
            {
              id: "comment:comment-1",
              kind: "comment",
              reading: false,
              recordId: "comment-1",
              words: {
                at: "2026-09-10T00:00:00Z",
                author: { id: "alice", kind: "user" },
                body: "",
                deleted: { at: "2026-09-10T00:05:00Z", by: { id: "alice", kind: "user" } },
                edited: null,
                issue: "CORE-1",
                questionDocument: null,
              },
            },
          ]}
          events={[]}
          onUnpin={() => {}}
          onUnpinConversation={() => {}}
          pinnedIds={["comment:comment-1"]}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(screen.getByText(/Deleted by/)).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("a pinned message event its author edited marks its byline edited, and one nobody edited does not", () => {
  const edited: DispatchEvent = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-10T00:00:00Z",
    id: 2,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      author: { id: "alice", kind: "user" },
      body: "The message as first written",
      broadcast_id: null,
      reply_block: null,
      created_at: "2026-09-10T00:00:00Z",
      deliveries: [],
      edited_at: "2026-09-10T00:05:00Z",
      id: "message-2",
      in_reply_to: null,
      issue_key: "CORE-1",
      target: null,
    },
    seq: 2,
    type: "message.created",
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <PinnedTab
          conversations={[]}
          events={[messageEvent, edited]}
          onUnpin={() => {}}
          onUnpinConversation={() => {}}
          pinnedIds={["1", "2"]}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const [standing, corrected] = view.container.querySelectorAll("article");
    expect(corrected?.textContent).toContain("alice · edited");
    expect(standing?.textContent).toContain("alice");
    expect(standing?.textContent).not.toContain("edited");
  } finally {
    view.unmount();
  }
});

test("a pinned message event of a post edited and then deleted reads as deleted, and its byline is not marked edited", async () => {
  const editedThenDeleted: DispatchEvent = {
    ...messageEvent,
    payload: {
      author: { id: "alice", kind: "user" },
      body: "Pinned message\n\n- item",
      broadcast_id: null,
      reply_block: null,
      created_at: "2026-09-10T00:00:00Z",
      deleted_at: "2026-09-10T00:06:00Z",
      deleted_by: { id: "alice", kind: "user" },
      deliveries: [],
      edited_at: "2026-09-10T00:05:00Z",
      id: "message-1",
      in_reply_to: null,
      issue_key: "CORE-1",
      target: null,
    },
  };
  const standing: DispatchEvent = {
    ...messageEvent,
    id: 2,
    payload: {
      ...editedThenDeleted.payload,
      body: "Standing message\n\n- item",
      deleted_at: null,
      deleted_by: null,
      edited_at: null,
      id: "message-2",
    },
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <PinnedTab
          conversations={[]}
          events={[editedThenDeleted, standing]}
          onUnpin={() => {}}
          onUnpinConversation={() => {}}
          pinnedIds={["1"]}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    expect(await screen.findByText("Standing message")).not.toBeNull();
    const [card] = view.container.querySelectorAll("article");
    expect(card?.textContent).not.toContain("Pinned message");
    expect(card?.textContent).toContain("Deleted by alice");
    expect(card?.textContent).not.toContain("edited");
  } finally {
    view.unmount();
  }
});

const PINNED_COMMENT = "2c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f";
const PINNED_MESSAGE = "3d4e5f6a-7b8c-4d9e-8f1a-2b3c4d5e6f7a";
const PINNED_ASK = "4e5f6a7b-8c9d-4e0f-9a1b-2c3d4e5f6a7b";
const MARGIN_OWNER: MarginOwner = { key: "CORE-1", kind: "issue" };
const NO_PLACEMENTS: ReadonlyMap<string, MarkPlacement> = new Map();
const ALICE = { id: "alice", kind: "user" } as const;

const pinnedComment: Comment = {
  ...commentFixture,
  anchor: null,
  body: "Hold the deploy.",
  id: PINNED_COMMENT,
};
const pinnedMessage: MessageWithTrees = {
  author: ALICE,
  body: "Ship on Friday.",
  broadcast_id: null,
  created_at: "2026-09-10T00:00:00Z",
  deliveries: [],
  id: PINNED_MESSAGE,
  in_reply_to: null,
  issue_key: "CORE-1",
  reply_block: null,
  target: null,
  ...messageCorrectionFields(),
};
const pinnedAsk: IssueAskRow = {
  ...anchoredAsk,
  anchor: null,
  answer: { at: "2026-09-10T00:01:00Z", selected: ["Ship"], text: null, user: "alice" },
  author: ALICE,
  id: PINNED_ASK,
  last_reply: null,
  question: "Approve the release?",
  state: "answered",
};

function openPinnedTab(
  pins: readonly string[],
  events: readonly DispatchEvent[] | typeof api.getIssueEvents,
  {
    asksRead,
    getComment,
    listAsks,
    newPage = false,
  }: {
    readonly asksRead?: MarginAsksRead;
    readonly getComment?: typeof api.getComment;
    readonly listAsks?: typeof api.listIssueAsks;
    readonly newPage?: boolean;
  } = {}
) {
  let failing = false;
  let readAgain = false;
  let held: { readonly promise: Promise<void>; readonly resolve: () => void } | undefined;
  let waiting = 0;
  const said = (words: string) => (readAgain ? `${words} Read again.` : words);
  const answering =
    <T,>(answer: () => T, refusable = true) =>
    async (): Promise<T> => {
      const gate = held;
      if (gate !== undefined) {
        waiting += 1;
        await gate.promise;
        waiting -= 1;
      }
      if (refusable && failing) throw new Error("the margin's read failed");
      return answer();
    };
  const refusing =
    <T,>(answer: T) =>
    async (): Promise<T> => {
      if (failing) throw new Error("the margin's read failed");
      return answer;
    };
  const commentRead = (): CommentWithTrees => ({
    ...pinnedComment,
    body: said(pinnedComment.body),
  });
  const messageRead = (): CommentWithTrees => ({
    ...movedMessage(pinnedMessage),
    body: said(pinnedMessage.body),
  });
  const stubs = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({
      "CORE-1": {
        last_read_seq: 0,
        pinned: false,
        pinned_items: pins.map(pinnedItemOf),
        seq: 1,
      },
    }),
    spyOn(api, "listIssueAsks").mockImplementation(
      listAsks ?? answering(() => [{ ...pinnedAsk, question: said(pinnedAsk.question) }], false)
    ),
    spyOn(api, "listComments").mockImplementation(answering(() => [commentRead()])),
    spyOn(api, "getComment").mockImplementation(
      getComment ??
        ((id) =>
          answering(() => ({
            comment: id === PINNED_MESSAGE ? messageRead() : commentRead(),
            replies: [],
          }))())
    ),
    spyOn(api, "getIssueEvents").mockImplementation(
      typeof events === "function" ? events : refusing([...events])
    ),
  ];
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const feed = correctionFeed(client);
  function Page(): ReactNode {
    useEventFeed();
    const items = useMarginItems(
      MARGIN_OWNER,
      "pinned",
      undefined,
      NO_PLACEMENTS,
      NO_PLACEMENTS,
      undefined,
      { asksRead, newPage }
    );
    return (
      <PinnedTab
        asksStatus={items.pinnedAsksStatus}
        conversations={items.pinnedConversations}
        events={items.pinned}
        eventsLoading={items.pinnedLoading}
        onUnpin={() => {}}
        onUnpinConversation={() => {}}
        pinnedIds={items.pinnedIds}
      />
    );
  }
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Page />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    cards: () => [...view.container.querySelectorAll("article")].map((card) => card.textContent),
    client,
    deliver: feed.deliver,
    fail: () => {
      feed.start();
      failing = true;
    },
    reads: {
      hold: () => {
        held = Promise.withResolvers<void>();
      },
      release: () => {
        const gate = held;
        readAgain = true;
        held = undefined;
        gate?.resolve();
      },
      waiting: () => waiting,
    },
    restore: () => {
      view.unmount();
      feed.restore();
      client.clear();
      for (const stub of stubs) stub.mockRestore();
    },
    root: () => view.container.firstElementChild,
  };
}

test("a pinned event its reader may no longer see draws no words of it, and the pin beside it keeps its own", async () => {
  const seen = {
    actor: ALICE,
    created_at: "2026-09-09T00:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload: { changed: ["title"], title: "Ship on Friday" },
    seq: 1,
    type: "issue.updated",
  } as unknown as DispatchEvent;
  const withheld = {
    ...seen,
    id: 2,
    payload: {},
    seq: 2,
    type: "event.withheld",
  } as unknown as DispatchEvent;
  const tab = openPinnedTab(["event:1", "event:2"], [seen, withheld]);
  try {
    await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining("Issue updated")]));
    expect(tab.root()?.textContent).not.toContain("withheld");
  } finally {
    tab.restore();
  }
});

test("a pinned comment's and message's cards whose refetch fails read as edited, then deleted", async () => {
  const tab = openPinnedTab([`comment:${PINNED_COMMENT}`, `message:${PINNED_MESSAGE}`], []);
  try {
    await waitFor(() =>
      expect(tab.cards()).toEqual([
        expect.stringContaining("Hold the deploy."),
        expect.stringContaining("Ship on Friday."),
      ])
    );
    tab.fail();

    await tab.deliver(correction("comment", PINNED_COMMENT, true), [["comment", PINNED_COMMENT]]);
    await tab.deliver(correction("message", PINNED_MESSAGE, true), [["comment", PINNED_MESSAGE]]);
    expect(tab.cards()).toEqual([
      expect.stringMatching(/^Hold the deploy\.alice · .+ · edited$/),
      expect.stringMatching(/^Ship on Friday\.alice · .+ · edited$/),
    ]);

    await tab.deliver(correction("comment", PINNED_COMMENT, false), [["comment", PINNED_COMMENT]]);
    await tab.deliver(correction("message", PINNED_MESSAGE, false), [["comment", PINNED_MESSAGE]]);
    await waitFor(() =>
      expect(tab.cards()).toEqual([
        expect.stringMatching(/^Deleted by alice.*alice · [^·]+$/),
        expect.stringMatching(/^Deleted by alice.*alice · [^·]+$/),
      ])
    );
  } finally {
    tab.restore();
  }
});

test("a pinned comment's and message's events whose refetch fails read as edited, then deleted", async () => {
  const commentCreated: Extract<DispatchEvent, { type: "comment.created" }> = {
    actor: ALICE,
    created_at: "2026-09-10T00:00:00Z",
    id: 11,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      anchor: null,
      answers: null,
      artifact_id: null,
      artifact_name: "",
      ask_id: null,
      author: ALICE,
      body: "Hold the deploy.",
      created_at: "2026-09-10T00:00:00Z",
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: null,
      id: PINNED_COMMENT,
      issue_key: "CORE-1",
      mentions: [],
      reply_block: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    },
    seq: 11,
    type: "comment.created",
  };
  const messageCreated: Extract<DispatchEvent, { type: "message.created" }> = {
    actor: ALICE,
    created_at: "2026-09-10T00:01:00Z",
    id: 12,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      author: ALICE,
      body: "Ship on Friday.",
      broadcast_id: null,
      created_at: "2026-09-10T00:01:00Z",
      deliveries: [],
      id: PINNED_MESSAGE,
      in_reply_to: null,
      issue_key: "CORE-1",
      reply_block: null,
      target: null,
    },
    seq: 12,
    type: "message.created",
  };
  const tab = openPinnedTab(["event:11", "event:12"], [commentCreated, messageCreated]);
  try {
    await waitFor(() =>
      expect(tab.cards()).toEqual(["Hold the deploy.alice", "Ship on Friday.alice"])
    );
    tab.fail();

    await tab.deliver(correction("comment", PINNED_COMMENT, true), [["events"]]);
    await tab.deliver(correction("message", PINNED_MESSAGE, true), [["events"]]);
    expect(tab.cards()).toEqual([
      "Hold the deploy.alice · edited",
      "Ship on Friday.alice · edited",
    ]);

    await tab.deliver(correction("comment", PINNED_COMMENT, false), [["events"]]);
    await tab.deliver(correction("message", PINNED_MESSAGE, false), [["events"]]);
    await waitFor(() =>
      expect(tab.cards()).toEqual([
        expect.stringMatching(/^Deleted by alice.*alice$/),
        expect.stringMatching(/^Deleted by alice.*alice$/),
      ])
    );
  } finally {
    tab.restore();
  }
});

test("after the connection is lost, the pinned events draw no words read before, say that they load with the focus in the Pinned tab, and take the focus back to the same Unpin once read again", async () => {
  const again = Promise.withResolvers<void>();
  let reads = 0;
  const tab = openPinnedTab(["event:1"], async () => {
    reads += 1;
    if (reads === 1) return [messageEvent];
    await again.promise;
    return [
      {
        ...messageEvent,
        payload: { ...messageEvent.payload, body: "Pinned message read again" },
      } as DispatchEvent,
    ];
  });
  try {
    await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining("Pinned message")]));
    const unpin = screen.getByRole("button", { name: "Unpin" });
    await userEvent.setup().tab();
    expect(unpin).toHaveFocus();

    act(() => refreshQueries(tab.client, lostConnectionReads));
    expect(await screen.findByText("Loading pinned items…")).toBeVisible();
    expect(tab.cards()).toEqual([]);
    expect(screen.queryByText(/Pinned message/u)).toBeNull();
    expect(document.activeElement).not.toBe(document.body);
    expect(tab.root()?.contains(document.activeElement)).toBe(true);

    await act(async () => again.resolve());
    await waitFor(() =>
      expect(tab.cards()).toEqual([expect.stringContaining("Pinned message read again")])
    );
    expect(screen.queryByText("Loading pinned items…")).toBeNull();
    expect(screen.getByRole("button", { name: "Unpin" })).toHaveFocus();
  } finally {
    again.resolve();
    tab.restore();
  }
});

test("after the connection is lost, a reader who leaves the Pinned tab and comes back to it keeps the focus there once the pinned events are read again", async () => {
  const again = Promise.withResolvers<void>();
  let reads = 0;
  const tab = openPinnedTab(["event:1"], async () => {
    reads += 1;
    if (reads > 1) await again.promise;
    return [messageEvent];
  });
  const user = userEvent.setup();
  try {
    await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining("Pinned message")]));
    await user.tab();
    expect(screen.getByRole("button", { name: "Unpin" })).toHaveFocus();

    act(() => refreshQueries(tab.client, lostConnectionReads));
    await waitFor(() => expect(tab.cards()).toEqual([]));
    const root = tab.root();
    if (!(root instanceof HTMLElement)) throw new Error("the Pinned tab draws no root");
    expect(document.activeElement).toBe(root);

    act(() => root.blur());
    act(() => root.focus());
    await act(async () => again.resolve());
    await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining("Pinned message")]));
    expect(document.activeElement).toBe(root);
  } finally {
    again.resolve();
    tab.restore();
  }
});

const PINNED_WORDS = {
  ask: pinnedAsk.question,
  comment: pinnedComment.body,
  message: pinnedMessage.body,
} as const;

function readAgainLater(): void {
  setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
}

test.each([
  { kind: "message", pin: `message:${PINNED_MESSAGE}`, words: PINNED_WORDS.message },
  {
    kind: "comment from the issue's comments",
    newPage: true,
    pin: `comment:${PINNED_COMMENT}`,
    words: PINNED_WORDS.comment,
  },
  {
    kind: "comment from its own read",
    pin: `comment:${PINNED_COMMENT}`,
    words: PINNED_WORDS.comment,
  },
  { kind: "ask", pin: `ask:${PINNED_ASK}`, words: PINNED_WORDS.ask },
])(
  "after the connection is lost, a pinned $kind draws no words until it is read again, the line says that the pinned items load, and its row keeps its Unpin and the focus",
  async ({ newPage, pin, words }) => {
    const tab = openPinnedTab([pin], [], { newPage });
    try {
      await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining(words)]));
      const unpin = screen.getByRole("button", { name: "Unpin" });
      await userEvent.setup().tab();
      expect(unpin).toHaveFocus();

      tab.reads.hold();
      readAgainLater();
      act(() => refreshQueries(tab.client, lostConnectionReads));
      expect(await screen.findByRole("status")).toHaveTextContent("Loading pinned items…");
      expect(tab.cards()).toEqual([""]);
      expect(unpin).toHaveFocus();
      await waitFor(() => expect(tab.reads.waiting()).toBe(1));

      await act(async () => tab.reads.release());
      await waitFor(() =>
        expect(tab.cards()).toEqual([expect.stringContaining(`${words} Read again.`)])
      );
      expect(screen.queryByRole("status")).toBeNull();
      expect(unpin).toHaveFocus();
    } finally {
      tab.reads.release();
      setSystemTime();
      tab.restore();
    }
  }
);

test("after the connection is lost in the tabbed layout, a pinned ask that every ask read again leaves out draws none of the words the open asks held before", async () => {
  const openAsk: IssueAskRow = { ...pinnedAsk, answer: null, state: "open" };
  const openAgain = Promise.withResolvers<void>();
  let gap = false;
  const tab = openPinnedTab([`ask:${PINNED_ASK}`], [], {
    asksRead: { everyAskAtOnce: false, issueRead: true },
    listAsks: async (_key, state) => {
      if (!gap) return [openAsk];
      if (state === "open") await openAgain.promise;
      return [];
    },
  });
  try {
    await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining(PINNED_WORDS.ask)]));

    gap = true;
    readAgainLater();
    act(() => refreshQueries(tab.client, lostConnectionReads));
    await act(() =>
      tab.client.refetchQueries({ exact: true, queryKey: issueAsksQuery("CORE-1").queryKey })
    );
    expect(tab.client.getQueryData(issueAsksQuery("CORE-1").queryKey)).toHaveLength(0);
    await afterFrameAndTasks();
    expect(tab.cards()).toEqual([""]);
    expect(screen.getByRole("status")).toHaveTextContent("Loading pinned items…");

    await act(async () => openAgain.resolve());
    await waitFor(() => expect(tab.cards()).toEqual([]));
    expect(screen.queryByRole("status")).toBeNull();
  } finally {
    openAgain.resolve();
    setSystemTime();
    tab.restore();
  }
});

test("after the connection is lost, the Pinned tab draws none of a message's words read before until the message's own read answers, though that read keeps them for other views", async () => {
  const tab = openPinnedTab([`message:${PINNED_MESSAGE}`], []);
  try {
    await waitFor(() =>
      expect(tab.cards()).toEqual([expect.stringContaining(PINNED_WORDS.message)])
    );

    tab.reads.hold();
    readAgainLater();
    act(() => refreshQueries(tab.client, lostConnectionReads));
    await waitFor(() => expect(tab.cards()).toEqual([""]));
    await waitFor(() => expect(tab.reads.waiting()).toBe(1));
    expect(tab.cards()).toEqual([""]);
    const kept = JSON.stringify(tab.client.getQueryData(commentQuery(PINNED_MESSAGE).queryKey));
    expect(kept).toContain(PINNED_WORDS.message);
    expect(kept).not.toContain("Read again.");

    await act(async () => tab.reads.release());
    await waitFor(() =>
      expect(tab.cards()).toEqual([expect.stringContaining(`${PINNED_WORDS.message} Read again.`)])
    );
  } finally {
    tab.reads.release();
    setSystemTime();
    tab.restore();
  }
});

test("a refresh that is not a gap keeps the pinned words with no line that they load, and the gap after it draws none of them until each is read again", async () => {
  const tab = openPinnedTab(
    [`comment:${PINNED_COMMENT}`, `message:${PINNED_MESSAGE}`, `ask:${PINNED_ASK}`],
    []
  );
  const drawn = (again: string) => [
    expect.stringContaining(`${PINNED_WORDS.comment}${again}`),
    expect.stringContaining(`${PINNED_WORDS.message}${again}`),
    expect.stringContaining(`${PINNED_WORDS.ask}${again}`),
  ];
  try {
    await waitFor(() => expect(tab.cards()).toEqual(drawn("")));

    tab.reads.hold();
    readAgainLater();
    act(() => refreshQueries(tab.client));
    await waitFor(() => expect(tab.reads.waiting()).toBe(3));
    expect(screen.queryByRole("status")).toBeNull();
    expect(tab.cards()).toEqual(drawn(""));
    await act(async () => tab.reads.release());
    await waitFor(() => expect(tab.cards()).toEqual(drawn(" Read again.")));
    expect(screen.queryByRole("status")).toBeNull();

    tab.reads.hold();
    readAgainLater();
    act(() => refreshQueries(tab.client, lostConnectionReads));
    expect(await screen.findByRole("status")).toHaveTextContent("Loading pinned items…");
    expect(tab.cards()).toEqual(["", "", ""]);
    await waitFor(() => expect(tab.reads.waiting()).toBe(3));
    await act(async () => tab.reads.release());
    await waitFor(() => expect(tab.cards()).toEqual(drawn(" Read again.")));
    expect(screen.queryByRole("status")).toBeNull();
  } finally {
    tab.reads.release();
    setSystemTime();
    tab.restore();
  }
});

test("after the connection is lost, a pinned comment whose read fails draws no words and no line that it loads, and keeps its Unpin", async () => {
  const tab = openPinnedTab([`comment:${PINNED_COMMENT}`], []);
  try {
    await waitFor(() =>
      expect(tab.cards()).toEqual([expect.stringContaining(PINNED_WORDS.comment)])
    );
    tab.reads.hold();
    readAgainLater();
    act(() => refreshQueries(tab.client, lostConnectionReads));
    await waitFor(() => expect(tab.reads.waiting()).toBe(1));
    expect(screen.getByRole("status")).toHaveTextContent("Loading pinned items…");

    tab.fail();
    await act(async () => tab.reads.release());
    await waitFor(() => expect(screen.queryByRole("status")).toBeNull());
    expect(tab.cards()).toEqual([""]);
    expect(screen.getByRole("button", { name: "Unpin" })).toBeVisible();
  } finally {
    tab.reads.release();
    setSystemTime();
    tab.restore();
  }
});

test("after the connection is lost, a pinned message whose read fails draws no words and keeps its Unpin, and the pinned message read again beside it draws its words", async () => {
  const refused = "5f6a7b8c-9d0e-4f1a-8b2c-3d4e5f6a7b8c";
  const refusedMessage: MessageWithTrees = { ...pinnedMessage, body: "Hold the tag.", id: refused };
  const again = Promise.withResolvers<void>();
  let gap = false;
  const tab = openPinnedTab([`message:${PINNED_MESSAGE}`, `message:${refused}`], [], {
    getComment: async (id) => {
      const comment = movedMessage(id === refused ? refusedMessage : pinnedMessage);
      if (!gap) return { comment, replies: [] };
      await again.promise;
      if (id === refused) throw new Error("the pinned message's read was refused");
      return { comment: { ...comment, body: `${comment.body} Read again.` }, replies: [] };
    },
  });
  try {
    await waitFor(() =>
      expect(tab.cards()).toEqual([
        expect.stringContaining(PINNED_WORDS.message),
        expect.stringContaining(refusedMessage.body),
      ])
    );

    gap = true;
    readAgainLater();
    act(() => refreshQueries(tab.client, lostConnectionReads));
    expect(await screen.findByRole("status")).toHaveTextContent("Loading pinned items…");
    expect(tab.cards()).toEqual(["", ""]);

    await act(async () => again.resolve());
    await waitFor(() => expect(screen.queryByRole("status")).toBeNull());
    expect(tab.cards()).toEqual([
      expect.stringContaining(`${PINNED_WORDS.message} Read again.`),
      "",
    ]);
    expect(screen.getAllByRole("button", { name: "Unpin" })).toHaveLength(2);
  } finally {
    again.resolve();
    setSystemTime();
    tab.restore();
  }
});

test("after the connection is lost, pinned events whose batch of reads fails draw no card, and the pinned events another batch read again keep theirs", async () => {
  const pins = Array.from({ length: 51 }, (_, index) => `event:${index + 1}`);
  const again = Promise.withResolvers<void>();
  let gap = false;
  const tab = openPinnedTab(pins, async (_key, query) => {
    const ids = String(query?.ids ?? "").split(",");
    if (gap) {
      await again.promise;
      if (!ids.includes("1")) throw new Error("the second batch of pinned events was refused");
    }
    return ids.map(
      (id) =>
        ({
          ...messageEvent,
          id: Number(id),
          payload: {
            ...messageEvent.payload,
            body: gap ? `Pinned event ${id} read again` : `Pinned event ${id}`,
          },
          seq: Number(id),
        }) as DispatchEvent
    );
  });
  try {
    await waitFor(() => expect(tab.cards()).toHaveLength(51));

    gap = true;
    readAgainLater();
    act(() => refreshQueries(tab.client, lostConnectionReads));
    expect(await screen.findByRole("status")).toHaveTextContent("Loading pinned items…");

    await act(async () => again.resolve());
    await waitFor(() => expect(screen.queryByRole("status")).toBeNull());
    expect(tab.cards()).toHaveLength(50);
    expect(tab.cards()).toEqual(
      Array.from({ length: 50 }, () => expect.stringMatching(/^Pinned event \d+ read again/u))
    );
    expect(screen.getAllByRole("button", { name: "Unpin" })).toHaveLength(50);
  } finally {
    again.resolve();
    setSystemTime();
    tab.restore();
  }
});

test.each([
  ["the list of every question", true],
  ["a list of its own", false],
] as const)(
  "a refused read of the pinned questions from %s hands on the error",
  async (_from, everyAskAtOnce) => {
    const refused = new ApiError(403, { code: "FORBIDDEN", error: "no" });
    const reads = spyOn(api, "listIssueAsks").mockRejectedValue(refused);
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const { result, unmount } = renderHook(
      () =>
        useAnsweredAsks(
          { key: "CORE-1", kind: "issue" },
          undefined,
          { everyAskAtOnce, issueRead: true },
          true
        ),
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      }
    );
    try {
      await waitFor(() => expect(result.current.pinnedAsksStatus?.error).toBe(refused));
    } finally {
      unmount();
      client.clear();
      reads.mockRestore();
    }
  }
);
