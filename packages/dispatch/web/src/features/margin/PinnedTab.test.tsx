import { beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, type QueryKey } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { correction, correctionFeed } from "../../__tests__/correction-feed";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { currentRead, noAnswer, refusal } from "../../__tests__/kept-page";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { accessSensitiveReads } from "../../api/event-refresh";
import type { PageRead, ReadState } from "../../api/page-error";
import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import type {
  Comment,
  CommentWithTrees,
  DispatchEvent,
  IssueAskRow,
  MessageWithTrees,
} from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { messageQuery } from "../refs/reference-target";
import { anchoredAsk, comment as commentFixture, stubViewport } from "./margin-fixture";
import { PinnedTab } from "./PinnedTab";
import type { MarginAsksRead } from "./useAnsweredAsks";
import {
  type MarginOwner,
  type MarginTab,
  type MarkPlacement,
  type PinnedConversationCard,
  useMarginItems,
} from "./useMarginItems";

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
        asks={undefined}
        conversations={[]}
        events={[messageEvent]}
        reads={[]}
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
        asks={undefined}
        conversations={[]}
        events={[lifecycleEvent]}
        reads={[]}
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
  const failed: ReadState = {
    error: new ApiError(status, { code: "TEST", error: "no" }),
    kind: offers ? "failed" : "refused",
    replaced: true,
  };
  const asks: PageRead = { ...currentRead, ...failed, stateNow: () => failed };
  const view = render(
    <QueryClientProvider client={new QueryClient()}>
      <PinnedTab
        asks={asks}
        conversations={[]}
        events={[]}
        onUnpin={() => {}}
        onUnpinConversation={() => {}}
        pinnedIds={[]}
        reads={[asks]}
      />
    </QueryClientProvider>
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
          asks={undefined}
          conversations={[]}
          events={pinned ? [messageEvent] : []}
          reads={[]}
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
          asks={undefined}
          conversations={[
            {
              at: "2026-09-10T00:00:00Z",
              author: agent,
              body: "Pinned question",
              deleted: null,
              edited: null,
              id: "ask:ask-1",
              issue: "CORE-1",
              kind: "ask",
              questionDocument: null,
              recordId: "ask-1",
            },
          ]}
          events={[{ ...messageEvent, actor: agent }]}
          reads={[]}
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
          asks={undefined}
          conversations={[
            {
              at: "2026-09-10T00:00:00Z",
              author: { id: "alice", kind: "user" },
              body: "",
              deleted: { at: "2026-09-10T00:05:00Z", by: { id: "alice", kind: "user" } },
              edited: null,
              id: "comment:comment-1",
              issue: "CORE-1",
              kind: "comment",
              questionDocument: null,
              recordId: "comment-1",
            },
          ]}
          events={[]}
          reads={[]}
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
          asks={undefined}
          conversations={[]}
          events={[messageEvent, edited]}
          reads={[]}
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
          asks={undefined}
          conversations={[]}
          events={[editedThenDeleted, standing]}
          reads={[]}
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

function accessChanged(id: number): DispatchEvent {
  return {
    actor: ALICE,
    created_at: "2026-09-10T00:02:00Z",
    id,
    issue_key: null,
    notify: false,
    payload: {},
    seq: id,
    type: "access_group.changed",
  } as unknown as DispatchEvent;
}

function openPinnedTab(
  pins: readonly string[],
  events: readonly DispatchEvent[] | typeof api.getIssueEvents,
  {
    asksRead,
    getMessage,
    listAsks,
    newPage = false,
  }: {
    readonly asksRead?: MarginAsksRead;
    readonly getMessage?: typeof api.getMessage;
    readonly listAsks?: typeof api.listIssueAsks;
    readonly newPage?: boolean;
  } = {}
) {
  let failure: ApiError | undefined;
  let readAgain = false;
  let held: ReturnType<typeof Promise.withResolvers<void>> | undefined;
  let waiting = 0;
  const said = (words: string) => (readAgain ? `${words} Read again.` : words);
  const answering =
    <T,>(answer: () => T) =>
    async (): Promise<T> => {
      if (held !== undefined) {
        waiting += 1;
        await held.promise;
        waiting -= 1;
      }
      if (failure !== undefined) throw failure;
      return answer();
    };
  const commentRead = (): CommentWithTrees => ({
    ...pinnedComment,
    body: said(pinnedComment.body),
  });
  const stubs = [
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({
      "CORE-1": {
        dismissed: pins.map((pin) => `pinned_items:${pin}`),
        last_read_seq: 0,
        pinned: false,
        seq: 1,
      },
    }),
    spyOn(api, "listIssueAsks").mockImplementation(
      listAsks ?? answering(() => [{ ...pinnedAsk, question: said(pinnedAsk.question) }])
    ),
    spyOn(api, "listComments").mockImplementation(answering(() => [commentRead()])),
    spyOn(api, "getComment").mockImplementation(
      answering(() => ({ comment: commentRead(), replies: [] }))
    ),
    spyOn(api, "getMessage").mockImplementation(
      getMessage ??
        answering(() => ({
          message: { ...pinnedMessage, body: said(pinnedMessage.body) },
          replies: [],
        }))
    ),
    spyOn(api, "getIssueEvents").mockImplementation(
      typeof events === "function" ? events : answering(() => [...events])
    ),
  ];
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const feed = correctionFeed(client);
  const drawn: PinnedConversationCard[][] = [];
  let shownTab: MarginTab = "pinned";
  function Page(): ReactNode {
    useEventFeed();
    const items = useMarginItems(
      MARGIN_OWNER,
      shownTab,
      undefined,
      NO_PLACEMENTS,
      NO_PLACEMENTS,
      undefined,
      { asksRead, newPage }
    );
    drawn.push(items.pinnedConversations);
    return (
      <PinnedTab
        asks={undefined}
        conversations={items.pinnedConversations}
        events={items.pinned}
        reads={items.pinnedReads}
        onUnpin={() => {}}
        onUnpinConversation={() => {}}
        pinnedIds={items.pinnedIds}
      />
    );
  }
  const page = () => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Page />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page());
  return {
    answer: () => {
      failure = undefined;
    },
    cards: () => [...view.container.querySelectorAll("article")].map((card) => card.textContent),
    client,
    deliver: feed.deliver,
    drawn,
    fail: (ending: ApiError = noAnswer()) => {
      feed.start();
      failure = ending;
    },
    readAgain: async (ending: ApiError | undefined, queryKey: QueryKey = []) => {
      failure = ending;
      await act(() => client.refetchQueries({ queryKey }));
      return view.container.querySelectorAll("article").length;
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
    receive: feed.receive,
    redraw: (tab: MarginTab = "pinned") => {
      shownTab = tab;
      view.rerender(page());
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
    await tab.deliver(correction("message", PINNED_MESSAGE, true), [
      messageQuery("CORE-1", PINNED_MESSAGE).queryKey,
    ]);
    expect(tab.cards()).toEqual([
      expect.stringMatching(/^Hold the deploy\.alice · .+ · edited$/),
      expect.stringMatching(/^Ship on Friday\.alice · .+ · edited$/),
    ]);

    await tab.deliver(correction("comment", PINNED_COMMENT, false), [["comment", PINNED_COMMENT]]);
    await tab.deliver(correction("message", PINNED_MESSAGE, false), [
      messageQuery("CORE-1", PINNED_MESSAGE).queryKey,
    ]);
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

test("the pinned cards are not made again when the margin redraws with nothing new", async () => {
  const tab = openPinnedTab([`comment:${PINNED_COMMENT}`, `message:${PINNED_MESSAGE}`], []);
  try {
    await waitFor(() => expect(tab.cards()).toHaveLength(2));
    const before = tab.drawn.at(-1);
    const redraws = tab.drawn.length;
    tab.redraw();
    expect(tab.drawn.length).toBeGreaterThan(redraws);
    expect(tab.drawn.at(-1)).toBe(before);
  } finally {
    tab.restore();
  }
});

test("a refused read takes the pinned items off the margin until a read succeeds, and a read with no answer keeps them", async () => {
  const tab = openPinnedTab(
    [`comment:${PINNED_COMMENT}`, `message:${PINNED_MESSAGE}`, `event:${messageEvent.id}`],
    [messageEvent]
  );
  try {
    await waitFor(() => expect(tab.cards()).toHaveLength(3));
    expect(await tab.readAgain(noAnswer())).toBe(3);
    expect(await tab.readAgain(new ApiError(404, { error: "Issue not found" }))).toBe(0);
    expect(await tab.readAgain(noAnswer())).toBe(0);
    expect(await tab.readAgain(undefined)).toBe(3);
  } finally {
    tab.restore();
  }
});

test("a pinned comment whose own read alone is refused leaves the margin until a read succeeds, and one with no answer stays", async () => {
  const tab = openPinnedTab([`comment:${PINNED_COMMENT}`], []);
  const own = ["comment", PINNED_COMMENT];
  try {
    await waitFor(() => expect(tab.cards()).toHaveLength(1));
    expect(await tab.readAgain(refusal(), own)).toBe(0);
    expect(await tab.readAgain(noAnswer(), own)).toBe(0);
    expect(await tab.readAgain(undefined, own)).toBe(1);
    expect(await tab.readAgain(noAnswer(), own)).toBe(1);
    expect(await tab.readAgain(refusal(), own)).toBe(0);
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

const PINNED_WORDS = {
  ask: pinnedAsk.question,
  comment: pinnedComment.body,
  event: "Pinned message",
  message: pinnedMessage.body,
} as const;

function readAgainLater(): void {
  setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
}

const PINNED_KINDS = [
  { family: "events", kind: "event", pin: `event:${messageEvent.id}`, words: PINNED_WORDS.event },
  {
    family: "issue-message",
    kind: "message",
    pin: `message:${PINNED_MESSAGE}`,
    words: PINNED_WORDS.message,
  },
  {
    family: "comments",
    kind: "comment from the issue's comments",
    newPage: true,
    pin: `comment:${PINNED_COMMENT}`,
    words: PINNED_WORDS.comment,
  },
  {
    family: "comment",
    kind: "comment from its own read",
    pin: `comment:${PINNED_COMMENT}`,
    words: PINNED_WORDS.comment,
  },
  { family: "asks", kind: "ask", pin: `ask:${PINNED_ASK}`, words: PINNED_WORDS.ask },
];

test.each(PINNED_KINDS)(
  "after the connection is lost, a pinned $kind keeps its words, its Unpin and the focus while it is read again",
  async ({ kind, newPage, pin, words }) => {
    const tab = openPinnedTab([pin], [messageEvent], { newPage });
    try {
      await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining(words)]));
      const unpin = screen.getByRole("button", { name: "Unpin" });
      await userEvent.setup().tab();
      expect(unpin).toHaveFocus();

      tab.reads.hold();
      readAgainLater();
      act(() => refreshQueries(tab.client, accessSensitiveReads));
      await waitFor(() => expect(tab.reads.waiting()).toBe(1));
      expect(tab.cards()).toEqual([expect.stringContaining(words)]);
      expect(screen.queryByRole("status")).toBeNull();
      expect(unpin).toHaveFocus();

      await act(async () => tab.reads.release());
      await afterFrameAndTasks();
      expect(tab.cards()).toEqual([
        expect.stringContaining(kind === "event" ? words : `${words} Read again.`),
      ]);
      expect(unpin).toHaveFocus();
    } finally {
      tab.reads.release();
      setSystemTime();
      tab.restore();
    }
  }
);

test.each(PINNED_KINDS)(
  "at a change of access, a pinned $kind is read again, goes once that read is refused, and comes back once a read succeeds",
  async ({ family, newPage, pin, words }) => {
    const tab = openPinnedTab([pin], [messageEvent], { newPage });
    try {
      await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining(words)]));
      tab.fail(refusal());
      await tab.deliver(accessChanged(1), [[family]]);
      await waitFor(() => expect(tab.cards()).toEqual([]));

      tab.answer();
      readAgainLater();
      tab.receive(accessChanged(2));
      await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining(words)]));
      await waitFor(() => expect(screen.queryByText(/Could not load/u)).toBeNull());
    } finally {
      tab.restore();
    }
  }
);

test("after the connection is lost in the tabbed layout, a pinned ask that both lists of asks leave out leaves the margin", async () => {
  let asks: readonly IssueAskRow[] = [{ ...pinnedAsk, answer: null, state: "open" }];
  const tab = openPinnedTab([`ask:${PINNED_ASK}`], [], {
    asksRead: { everyAskAtOnce: false, issueRead: true },
    listAsks: async () => [...asks],
  });
  try {
    await waitFor(() => expect(tab.cards()).toEqual([expect.stringContaining(PINNED_WORDS.ask)]));
    asks = [];
    readAgainLater();
    act(() => refreshQueries(tab.client, accessSensitiveReads));
    await waitFor(() => expect(tab.cards()).toEqual([]));
  } finally {
    setSystemTime();
    tab.restore();
  }
});

test("once the reader leaves the Pinned tab, a lost connection reads none of its questions, comments and messages again", async () => {
  const tab = openPinnedTab(
    [`comment:${PINNED_COMMENT}`, `message:${PINNED_MESSAGE}`, `ask:${PINNED_ASK}`],
    [],
    { newPage: true }
  );
  try {
    await waitFor(() => expect(tab.cards()).toHaveLength(3));
    tab.redraw("comments");
    tab.reads.hold();
    readAgainLater();
    act(() => refreshQueries(tab.client, accessSensitiveReads));
    await afterFrameAndTasks();
    expect(tab.client.isFetching()).toBe(0);
  } finally {
    tab.reads.release();
    setSystemTime();
    tab.restore();
  }
});

test("a pinned message whose read is refused leaves the margin with an error, and the one beside it stays and is read again", async () => {
  const refused = "5f6a7b8c-9d0e-4f1a-8b2c-3d4e5f6a7b8c";
  const refusedMessage: MessageWithTrees = { ...pinnedMessage, body: "Hold the tag.", id: refused };
  let again = false;
  const tab = openPinnedTab([`message:${PINNED_MESSAGE}`, `message:${refused}`], [], {
    getMessage: async (_key, id) => {
      const message = id === refused ? refusedMessage : pinnedMessage;
      if (again && id === refused) throw refusal();
      return {
        message: { ...message, body: again ? `${message.body} Read again.` : message.body },
        replies: [],
      };
    },
  });
  try {
    await waitFor(() =>
      expect(tab.cards()).toEqual([
        expect.stringContaining(PINNED_WORDS.message),
        expect.stringContaining(refusedMessage.body),
      ])
    );
    again = true;
    await tab.readAgain(undefined);
    expect(tab.cards()).toEqual([expect.stringContaining(`${PINNED_WORDS.message} Read again.`)]);
    expect(screen.getByText("Could not load the pinned items.")).toBeVisible();
  } finally {
    tab.restore();
  }
});

test("pinned events whose batch of reads is refused leave the margin, and those of another batch stay and are read again", async () => {
  const pins = Array.from({ length: 51 }, (_, index) => `event:${index + 1}`);
  let again = false;
  const tab = openPinnedTab(pins, async (_key, query) => {
    const ids = String(query?.ids ?? "").split(",");
    if (again && !ids.includes("1")) throw refusal();
    return ids.map(
      (id) =>
        ({
          ...messageEvent,
          id: Number(id),
          payload: {
            ...messageEvent.payload,
            body: again ? `Pinned event ${id} read again` : `Pinned event ${id}`,
          },
          seq: Number(id),
        }) as DispatchEvent
    );
  });
  try {
    await waitFor(() => expect(tab.cards()).toHaveLength(51));
    again = true;
    expect(await tab.readAgain(undefined)).toBe(50);
    expect(tab.cards()).toEqual(
      Array.from({ length: 50 }, () => expect.stringMatching(/^Pinned event \d+ read again/u))
    );
    expect(screen.getByText("Could not load the pinned items.")).toBeVisible();
  } finally {
    tab.restore();
  }
});
