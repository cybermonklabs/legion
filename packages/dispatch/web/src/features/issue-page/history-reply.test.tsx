import { afterEach, beforeAll, beforeEach, expect, mock, spyOn, test } from "bun:test";
import type { Comment, DispatchEvent, IssueDetails, Message, MessageRead } from "@legion/contracts";
import { type QueryClient, QueryClientProvider, useQueryClient } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { commentDeliveryFields, movedMessage, movedThreads } from "../../__tests__/comment-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { api } from "../../api/client";
import { issueCommentsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { conversationPage, treeNode } from "../conversation-tree/tree-fixtures";
import { TreeReplyProvider, useTreeReplyPending } from "../conversation-tree/tree-reply";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { landingTurnOf } from "../inbox/turn-landing";
import { useDetailsFocusKeeper } from "../margin/details-focus-keeper";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { useHandoffFold } from "./HistoryHandoff";
import { IssueHistory } from "./IssueHistory";
import { type MarginDrawer, MarginSlotProvider } from "./margin-slot";

const KEY = "CORE-1";
const AGENT = { id: "planner", kind: "session" } as const;
const DAEMON = { id: "legion-daemon:CORE", kind: "session" } as const;
const TARGET = "session:planner-session";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let reads: { mockRestore(): void }[] = [];
beforeEach(() => {
  reads = [
    spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
  ];
});
afterEach(() => {
  for (const read of reads) read.mockRestore();
});

function agentComment(id: string, ago: number): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: AGENT,
    body: `The agent's comment ${id}.`,
    created_at: new Date(Date.now() - ago * 1000).toISOString(),
    edited_at: null,
    id,
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

function message(id: string, ago: number, partial: Partial<Message> = {}): Message {
  return {
    author: DAEMON,
    body: `The daemon's message ${id}.`,
    broadcast_id: null,
    created_at: new Date(Date.now() - ago * 1000).toISOString(),
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: KEY,
    reply_block: null,
    target: null,
    ...partial,
  };
}

const ROOT = message("m-root", 120, {
  deliveries: [
    {
      ...messageDeliveryFields(),
      attempt: 1,
      created_at: new Date(Date.now() - 119_000).toISOString(),
      delivery: "btw",
      envelope_id: null,
      error: null,
      message_id: "m-root",
      reply_id: null,
      session_id: "planner-session",
      state: "sent",
    },
  ],
  target: TARGET,
});

interface HeldPage {
  client?: QueryClient;
  pending?: string | null;
  path?: string;
  landing?: string | undefined;
}

function PageProbe({ held }: { readonly held: HeldPage }): null {
  const location = useLocation();
  held.client = useQueryClient();
  held.pending = useTreeReplyPending()?.comment;
  held.path = location.pathname;
  held.landing = landingTurnOf(location.state);
  return null;
}

interface HeldDetails {
  open?: boolean;
}

function Details({
  children,
  held,
}: {
  readonly children: ReactNode;
  readonly held: HeldDetails;
}): ReactNode {
  const [open, setOpen] = useState(true);
  held.open = open;
  const drawer: MarginDrawer = {
    closedByReader: () => false,
    open,
    setOpen,
    setPage: () => undefined,
  };
  return <MarginSlotProvider drawer={drawer}>{children}</MarginSlotProvider>;
}

function KeptDetails({ children }: { readonly children: ReactNode }): ReactNode {
  const box = useRef<HTMLElement | null>(null);
  useDetailsFocusKeeper(box, true);
  return (
    <aside aria-label="Details" ref={box}>
      {children}
    </aside>
  );
}

function History(): ReactNode {
  const issue = { artifacts: [], key: KEY, last_seq: 100 } as unknown as IssueDetails;
  return (
    <IssueHistory
      activityFollowing={undefined}
      addressed={undefined}
      fold={useHandoffFold(KEY)}
      issue={issue}
      item={undefined}
      open
      state={{ [KEY]: { dismissed: [], last_read_seq: 99, pinned: false, seq: 0 } }}
      visitMark={99}
    />
  );
}

function drawHistory({
  comments = [],
  details,
  events = [],
  kept = false,
  messages = () => [],
  page = {},
  placed = [],
  show = () => {},
}: {
  comments?: readonly Comment[];
  details: HeldDetails;
  events?: readonly DispatchEvent[];
  kept?: boolean;
  messages?: () => readonly MessageRead[];
  page?: HeldPage;
  placed?: readonly string[];
  show?: () => void;
}): () => void {
  const listed = [
    spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
      options?.after === undefined ? [...events] : []
    ),
    spyOn(api, "listComments").mockImplementation(async () => [
      ...comments,
      ...movedThreads(messages()),
    ]),
  ];
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["agents"], []);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(conversationTreeQuery(KEY).queryKey, {
    pageParams: [null],
    pages: [
      conversationPage(
        placed.map((id) => treeNode({ id, kind: "comment", text: `The agent's comment ${id}.` }))
      ),
    ],
  });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${KEY}/conversation`]}>
      <QueryClientProvider client={client}>
        <Details held={details}>
          <TreeReplyProvider show={show} threads writes>
            <PageProbe held={page} />
            {kept ? (
              <KeptDetails>
                <History />
              </KeptDetails>
            ) : (
              <History />
            )}
          </TreeReplyProvider>
        </Details>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return () => {
    view.unmount();
    for (const read of listed) read.mockRestore();
  };
}

function scrolledPastTurn(turn: string): () => void {
  const rectOf = (element: Element): DOMRect | null => {
    if (!element.isConnected || element.closest("[hidden]") !== null) return null;
    const order = [...document.querySelectorAll("*")];
    if (element.tagName !== "ASIDE") return new DOMRect(0, order.indexOf(element), 300, 1);
    const drawn = document.querySelector(`[data-history-item="${turn}"]`);
    const last = drawn === null ? null : ([...drawn.querySelectorAll("*")].at(-1) ?? drawn);
    return new DOMRect(0, last === null ? 0 : order.indexOf(last) + 1, 300, order.length);
  };
  const bounds = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return rectOf(this) ?? new DOMRect();
  });
  const rects = spyOn(Element.prototype, "getClientRects").mockImplementation(function (
    this: Element
  ) {
    const rect = rectOf(this);
    return (rect === null ? [] : [rect]) as unknown as DOMRectList;
  });
  const restoreFocus = emulateChromiumFocusFixup();
  return () => {
    restoreFocus();
    rects.mockRestore();
    bounds.mockRestore();
  };
}

async function turnOf(id: string): Promise<HTMLElement> {
  return await waitFor(() => {
    const drawn = document.querySelector<HTMLElement>(`[data-history-item="${id}"]`);
    if (drawn === null) throw new Error(`the history draws no turn ${id}`);
    return drawn;
  });
}

async function replyOf(turn: HTMLElement, id: string): Promise<HTMLElement> {
  return await waitFor(() => {
    const drawn = turn.querySelector<HTMLElement>(`[data-history-reply="${id}"]`);
    if (drawn === null) throw new Error(`the turn ${id} offers no Reply`);
    return drawn;
  });
}

test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
  "Reply on a comment the Conversation tree draws hands the comment to the tree and asks the page to show Conversation, though the tab was never drawn (width %i)",
  async (width) => {
    const restoreViewport = stubViewport(width);
    const show = mock(() => {});
    const details: HeldDetails = {};
    const page: HeldPage = {};
    const unmount = drawHistory({
      comments: [agentComment("c-placed", 90)],
      details,
      page,
      placed: ["c-placed"],
      show,
    });
    try {
      const placed = await turnOf("c-placed");
      const reply = await replyOf(placed, "c-placed");

      await userEvent.click(reply);

      expect(show, "Reply did not ask the page to show Conversation").toHaveBeenCalledTimes(1);
      await waitFor(() =>
        expect(page.pending, "the page holds no reply for the tree").toBe("c-placed")
      );
      expect(
        document.querySelector("[data-history-reply-box]"),
        "Reply on a comment the tree draws opened the history's box"
      ).toBeNull();
      expect(details.open, `Reply at ${width} px left Details as it was`).toBe(
        width !== PHONE_WIDTH
      );
    } finally {
      unmount();
      restoreViewport();
    }
  }
);

test.each([DESKTOP_WIDTH, PHONE_WIDTH])(
  "Reply on an agent's comment the tree does not draw opens a box under its thread; Ctrl+Enter sends the reply to that comment as Threads does, and the page opens the thread in Threads to land on the reply (width %i)",
  async (width) => {
    const restoreViewport = stubViewport(width);
    const words = "A reply to the agent's status, from the history.";
    const createComment = spyOn(api, "createComment").mockResolvedValue({
      ...agentComment("c-reply", 0),
      author: { id: "alice", kind: "user" },
      body: words,
      reply_to: "c-unplaced",
    } as never);
    const details: HeldDetails = {};
    const page: HeldPage = {};
    const unmount = drawHistory({
      comments: [agentComment("c-unplaced", 60), { ...agentComment("c-asked", 30), ask_id: "a-1" }],
      details,
      page,
    });
    try {
      const root = await turnOf("c-unplaced");
      const thread = root.closest("li");
      if (thread === null) throw new Error("the agent's comment stands in no entry");
      const reply = await replyOf(root, "c-unplaced");
      expect(
        (await turnOf("c-asked")).querySelector("[data-history-reply]"),
        "a comment of an ask's thread offers Reply"
      ).toBeNull();

      await userEvent.click(reply);

      const box = await waitFor(() => {
        const drawn = thread.querySelector<HTMLElement>('[data-history-reply-box="c-unplaced"]');
        if (drawn === null) throw new Error("Reply opened no box under the thread");
        return drawn;
      });
      const field = within(box).getByRole("textbox");
      await waitFor(() => expect(document.activeElement, "the box took no caret").toBe(field));
      expect(details.open, "Reply on the agent's comment shut Details").toBe(true);

      await userEvent.type(field, words);
      await userEvent.keyboard("{Control>}{Enter}{/Control}");

      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
        KEY,
        { body: words, reply_to: "c-unplaced" },
      ]);
      await waitFor(() =>
        expect(page.path, "the page did not open the thread in Threads").toBe(
          `/issues/${KEY}/threads/c-unplaced`
        )
      );
      expect(page.landing, "Threads has no reply to land on").toBe("c-reply");
      expect(details.open, `the send at ${width} px left Details as it was`).toBe(
        width !== PHONE_WIDTH
      );
    } finally {
      unmount();
      createComment.mockRestore();
      restoreViewport();
    }
  }
);

test("Reply on a turn of the daemon's thread opens a box under the thread with the caret; Ctrl+Enter sends the reply to the agent's session as Threads does, and the reply drawn in the thread takes the focus", async () => {
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const words = "A reply to the daemon's turn, from the history.";
  let sent: Message | undefined;
  const createComment = spyOn(api, "createComment").mockImplementation(async (_key, input) => {
    sent = message("m-reply", 0, {
      author: { id: "alice", kind: "user" },
      body: input.body,
      in_reply_to: "m-root",
    });
    return movedMessage(sent, ROOT) as never;
  });
  const details: HeldDetails = {};
  const unmount = drawHistory({
    details,
    messages: () => [{ message: ROOT, replies: sent === undefined ? [] : [sent] }],
  });
  try {
    const root = await turnOf("m-root");
    const thread = root.closest("li");
    if (thread === null) throw new Error("the daemon's turn stands in no entry");
    expect(thread.querySelector("[data-history-reply-box]")).toBeNull();
    const reply = await waitFor(() => {
      const drawn = root.querySelector<HTMLElement>('[data-history-reply="m-root"]');
      if (drawn === null) throw new Error("the daemon's turn offers no Reply");
      return drawn;
    });

    await userEvent.click(reply);

    const box = await waitFor(() => {
      const drawn = thread.querySelector<HTMLElement>('[data-history-reply-box="m-root"]');
      if (drawn === null) throw new Error("Reply opened no box under the thread");
      return drawn;
    });
    const field = within(box).getByRole("textbox");
    await waitFor(() => expect(document.activeElement, "the box took no caret").toBe(field));
    expect(details.open, "Reply on the daemon's turn shut Details").toBe(true);

    await userEvent.type(field, words);
    await userEvent.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
      KEY,
      { body: words, delivery: "btw", mentions: [{ target: TARGET }], reply_to: "m-root" },
    ]);
    const landed = await turnOf("m-reply");
    expect(thread.contains(landed), "the reply is not drawn in the daemon's thread").toBe(true);
    await waitFor(() =>
      expect(landed.contains(document.activeElement), "the reply took no focus").toBe(true)
    );
    expect(thread.querySelector("[data-history-reply-box]"), "the box stayed open").toBeNull();
  } finally {
    unmount();
    createComment.mockRestore();
    restoreViewport();
  }
});

test("a reader who moves to another field before their reply to a turn of the daemon's thread is drawn keeps the focus and the words typed there", async () => {
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const user = userEvent.setup();
  let sent: Message | undefined;
  let drawn = false;
  const createComment = spyOn(api, "createComment").mockImplementation(async (_key, input) => {
    sent = message("m-reply", 0, {
      author: { id: "alice", kind: "user" },
      body: input.body,
      in_reply_to: "m-root",
    });
    return movedMessage(sent, ROOT) as never;
  });
  const elsewhere = document.body.appendChild(document.createElement("input"));
  elsewhere.setAttribute("aria-label", "Elsewhere");
  const page: HeldPage = {};
  const unmount = drawHistory({
    details: {},
    messages: () => [{ message: ROOT, replies: drawn && sent !== undefined ? [sent] : [] }],
    page,
  });
  try {
    const root = await turnOf("m-root");
    await user.click(await replyOf(root, "m-root"));
    const box = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-history-reply-box="m-root"]');
      if (found === null) throw new Error("Reply opened no box under the thread");
      return found;
    });
    const field = within(box).getByRole("textbox");
    await waitFor(() => expect(document.activeElement, "the box took no caret").toBe(field));
    await user.type(field, "A reply to the daemon's turn.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(document.querySelector("[data-history-reply-box]")).toBeNull());

    await user.click(elsewhere);
    await user.keyboard("ab");
    expect(
      document.querySelector('[data-history-item="m-reply"]'),
      "the reply was drawn before the reader moved, so the case proves nothing"
    ).toBeNull();
    const client = page.client;
    if (client === undefined) throw new Error("the page holds no query client");
    drawn = true;
    await act(() => client.invalidateQueries({ queryKey: issueCommentsQuery(KEY).queryKey }));
    await turnOf("m-reply");

    expect(
      document.activeElement,
      "the read that drew the reader's reply took the focus from the other field"
    ).toBe(elsewhere);
    expect(elsewhere.value).toBe("ab");
  } finally {
    unmount();
    elsewhere.remove();
    createComment.mockRestore();
    restoreViewport();
  }
});

test("with the turn of the daemon's thread scrolled above Details' view, the reply sent from the history's box under that thread takes the focus when it is drawn, though Details keeps its focus in sight when the box shuts", async () => {
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  const user = userEvent.setup();
  let sent: Message | undefined;
  let drawn = false;
  const createComment = spyOn(api, "createComment").mockImplementation(async (_key, input) => {
    sent = message("m-reply", 0, {
      author: { id: "alice", kind: "user" },
      body: input.body,
      in_reply_to: "m-root",
    });
    return movedMessage(sent, ROOT) as never;
  });
  const page: HeldPage = {};
  const claimed = {
    actor: { id: "planner", kind: "session" },
    created_at: new Date(Date.now() - 600_000).toISOString(),
    id: 1,
    issue_key: KEY,
    notify: false,
    payload: {},
    seq: 1,
    type: "issue.claimed",
  } as DispatchEvent;
  const unmount = drawHistory({
    details: {},
    events: [claimed],
    kept: true,
    messages: () => [{ message: ROOT, replies: drawn && sent !== undefined ? [sent] : [] }],
    page,
  });
  const restoreLayout = scrolledPastTurn("m-root");
  try {
    const root = await turnOf("m-root");
    const below = await waitFor(() => {
      const entry = document.querySelector<HTMLElement>('[data-event-seq="1"]');
      if (entry === null) throw new Error("the history draws no entry below the daemon's thread");
      return entry;
    });
    await user.click(await replyOf(root, "m-root"));
    const box = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-history-reply-box="m-root"]');
      if (found === null) throw new Error("Reply opened no box under the thread");
      return found;
    });
    const field = within(box).getByRole("textbox");
    await waitFor(() => expect(document.activeElement, "the box took no caret").toBe(field));
    await user.type(field, "A reply to the daemon's turn.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(document.querySelector("[data-history-reply-box]")).toBeNull());
    await act(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 30);
      return promise;
    });

    expect(
      document.querySelector('[data-history-item="m-reply"]'),
      "the reply was drawn before Details kept its focus, so the case proves nothing"
    ).toBeNull();
    const client = page.client;
    if (client === undefined) throw new Error("the page holds no query client");
    drawn = true;
    await act(() => client.invalidateQueries({ queryKey: issueCommentsQuery(KEY).queryKey }));
    const landed = await turnOf("m-reply");

    await waitFor(() =>
      expect(
        landed.contains(document.activeElement),
        `the reply took no focus; it stands on ${below.contains(document.activeElement) ? "the entry below the thread" : (document.activeElement?.outerHTML.slice(0, 80) ?? "nothing")}`
      ).toBe(true)
    );
  } finally {
    restoreLayout();
    unmount();
    createComment.mockRestore();
    restoreViewport();
  }
});

test.each([
  ["daemon", "m-root"],
  ["comment", "c-unplaced"],
])(
  "Escape in the history's reply box under a %s's thread shuts it and gives the focus back to the Reply that opened it",
  async (_kind, id) => {
    const details: HeldDetails = {};
    const unmount = drawHistory({
      comments: [agentComment("c-unplaced", 60)],
      details,
      messages: () => [{ message: ROOT, replies: [] }],
    });
    try {
      const reply = await replyOf(await turnOf(id), id);
      await userEvent.click(reply);
      const box = await waitFor(() => {
        const drawn = document.querySelector<HTMLElement>(`[data-history-reply-box="${id}"]`);
        if (drawn === null) throw new Error("Reply opened no box under the thread");
        return drawn;
      });
      await waitFor(() => expect(document.activeElement).toBe(within(box).getByRole("textbox")));

      await userEvent.keyboard("{Escape}");

      await waitFor(() => expect(document.querySelector("[data-history-reply-box]")).toBeNull());
      expect(document.activeElement).toBe(reply);
    } finally {
      unmount();
    }
  }
);
