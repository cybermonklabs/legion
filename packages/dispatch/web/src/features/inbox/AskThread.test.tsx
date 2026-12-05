import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import {
  onlineManager,
  QueryClient,
  QueryClientProvider,
  useInfiniteQuery,
  useQuery,
} from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { flushSync } from "react-dom";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import {
  type Commits,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { correction, correctionFeed, DELETION, EDITED_AT } from "../../__tests__/correction-feed";
import { jump, onFakeClock, realClock, tick } from "../../__tests__/fake-clock";
import { heldNotDisabled } from "../../__tests__/held-press";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, REQUEST_DEADLINE_MS, requestTimeoutMessage } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import {
  askThreadQuery,
  dismissedThreadsQuery,
  inboxQuery,
  inboxThreadsQuery,
  myRepliesCountQuery,
  whoAmIQuery,
} from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Ask,
  AskRead,
  Comment,
  CreateCommentInput,
  InboxRow,
  IssueAskRow,
  MyRepliesResponse,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskThread, type AskThreadQuery, type CreateReply } from "./AskThread";
import { InboxOwnSendContext } from "./own-send-landing";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The question block of CORE-1's spec, as the issue's ask list carries it: what a map built
 *  from that list would have named `#q2`, and what the reply below does not mean. */
const specQuestionAsk: IssueAskRow = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "planner", kind: "session" },
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "q2",
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-2",
  issue_key: "CORE-1",
  kind: "question",
  last_reply: null,
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Which way round?",
  state: "open",
  urgency: "med",
};

const answeredAsk: Ask = {
  anchor: null,
  answer: { at: "2026-09-09T01:00:00Z", selected: [], text: "Done.", user: "alice" },
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Should this ship?",
  state: "answered",
  urgency: "med",
};

const reply: Comment = {
  anchor: null,
  ask_id: answeredAsk.id,
  author: { id: "alice", kind: "user" },
  body: "Holding on #q2 for now.",
  created_at: "2026-09-09T02:00:00Z",
  edited_at: null,
  id: "comment-1",
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
  ...commentDeliveryFields(),
};

const read: AskRead = {
  answers: [],
  ask: answeredAsk,
  claimant: null,
  edits: [],
  followers: [],
  replies: [reply],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

/** The ask `#q2` names in the reply, read by the reference the reply draws to title it. */
const designAsk: Ask = {
  ...answeredAsk,
  answer: null,
  id: "ask-design",
  question: "Which way round?",
  state: "open",
};

test("an Inbox reply's `#q2` names the question of the document its comment is anchored to", async () => {
  // The reply is anchored to `design.md`, which is no primary document of the issue: the server
  // scopes the comment's text to that document (`refs.ScopeOf`), so `#q2` is that document's
  // question. A map built from the issue's ask list would have chosen the spec's `q2` instead.
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([specQuestionAsk]);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({ ...read, ask: designAsk, replies: [] });
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue({
    document: "artifact-design",
    questions: [
      { ask: "ask-design", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-design" },
    ],
  });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const thread = { data: read } as unknown as AskThreadQuery;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskThread ask={answeredAsk} order="oldest" showComposer={false} thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const linked = () =>
      [...view.container.querySelectorAll("[data-reply] [data-dispatch-ref]")].map((anchor) =>
        anchor.getAttribute("data-dispatch-ref")
      );
    await waitFor(() => expect(linked()).toEqual(["dispatch://CORE-1/ask/ask-design"]));
    expect(getReferenceQuestions).toHaveBeenCalledWith("comment", "comment-1");
    // One map: the page reads the server's, never the issue's whole ask list.
    expect(listIssueAsks).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getReferenceQuestions.mockRestore();
    listIssueAsks.mockRestore();
  }
});

test("a deleted reply in an ask thread reads as deleted and gives no part of its body", async () => {
  // The reply keeps its body beside the marks, so only the thread's own reading of the marks
  // keeps "Holding on #q2 for now." off the page.
  const deleted: Comment = {
    ...reply,
    deleted_at: "2026-09-09T03:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const thread = { data: { ...read, replies: [deleted] } } as unknown as AskThreadQuery;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskThread ask={answeredAsk} order="oldest" showComposer={false} thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const row = view.container.querySelector("[data-reply]");
    if (row === null) throw new Error("the thread drew no reply");
    await waitFor(() => expect(row.textContent).toContain("Deleted by alice"));
    expect(row.textContent).not.toContain("Holding on");
  } finally {
    view.unmount();
  }
});

// A reply its author edited carries ` · edited` after its byline's time, as the post's own
// card writes it (`EditedMark`), and a reply nobody edited carries nothing there.
test("an edited reply in an ask thread marks its byline edited, and one nobody edited does not", async () => {
  const edited: Comment = {
    ...reply,
    body: "Holding until Friday.",
    edited_at: "2026-09-09T03:00:00Z",
  };
  const standing: Comment = {
    ...reply,
    body: "Agreed.",
    created_at: "2026-09-09T04:00:00Z",
    id: "comment-2",
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const thread = { data: { ...read, replies: [edited, standing] } } as unknown as AskThreadQuery;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskThread ask={answeredAsk} order="oldest" showComposer={false} thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const rows = [...view.container.querySelectorAll("[data-reply]")];
    expect(rows).toHaveLength(2);
    const [corrected, kept] = rows as [Element, Element];
    // The byline is the reply's last line, under its body.
    await waitFor(() => expect(corrected.textContent).toContain("Holding until Friday."));
    expect(corrected.lastElementChild?.textContent).toMatch(/^alice · .+ · edited$/);
    await waitFor(() => expect(kept.textContent).toContain("Agreed."));
    expect(kept.lastElementChild?.textContent).toMatch(/^alice · /);
    expect(kept.textContent).not.toContain("edited");
  } finally {
    view.unmount();
  }
});

// R2 and R3 of dispatch://INFRA-1523, and the architect's ruling of 2026-11-20 00:23Z. A thread
// drawn inline reads the ask's shared thread (`["ask-thread", id]`) and says nothing when its
// refetch fails: it keeps the replies it held, so a reply's correction writes its own facts into
// the thread the cache holds (`markCorrectedPost`). The edited reply reads as edited, the deleted
// one as the deleted line with no word of its body, and a reply quoting a block of it holds that
// block as a read of the reply answers it: edited, then removed with no text.
test("a thread whose refetch fails after a reply's edit and delete reads the reply as edited, then deleted", async () => {
  const id = "d4e5f6a7-b8c9-4d0e-8f1a-2b3c4d5e6f7a";
  const corrected: Comment = { ...reply, body: "Holding the release for review.", id };
  const block = { block_id: "b1", node: `comment/${id}#b1`, removed: false, text: "Holding" };
  const quoting: Comment = {
    ...reply,
    body: "Agreed.",
    created_at: "2026-09-09T04:00:00Z",
    id: "e5f6a7b8-c9d0-4e1f-9a2b-3c4d5e6f7a8b",
    reply_block: block,
  };
  let failing = false;
  const getAsk = spyOn(api, "getAsk").mockImplementation(async () => {
    if (failing) throw new Error("the thread's read failed");
    return { ...read, replies: [corrected, quoting] };
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const feed = correctionFeed(client);
  function Page(): ReactNode {
    useEventFeed();
    const thread = useQuery(askThreadQuery(answeredAsk.id));
    return <AskThread ask={answeredAsk} order="oldest" showComposer={false} thread={thread} />;
  }
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Page />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = () => view.container.querySelector("[data-reply]");
  const quoted = () =>
    client.getQueryData(askThreadQuery(answeredAsk.id).queryKey)?.replies?.[1]?.reply_block;
  const ask = { ask_id: answeredAsk.id };

  try {
    await waitFor(() => expect(row()?.textContent).toContain("Holding the release for review."));
    feed.start();
    failing = true;

    await feed.deliver(correction("comment", id, true, ask), [["ask-thread"]]);
    expect(row()?.lastElementChild?.textContent).toMatch(/^alice · .+ · edited$/);
    expect(quoted()).toEqual({ ...block, edited_at: EDITED_AT });

    await feed.deliver(correction("comment", id, false, ask), [["ask-thread"]]);
    await waitFor(() => expect(row()?.textContent).toContain("Deleted by alice"));
    expect(row()?.textContent).not.toContain("Holding");
    expect(quoted()).toEqual({
      ...block,
      ...DELETION,
      edited_at: EDITED_AT,
      removed: true,
      text: "",
    });
  } finally {
    view.unmount();
    feed.restore();
    client.clear();
    getAsk.mockRestore();
  }
});

// A settled question's conversation goes on: however an ask was resolved, its thread keeps the
// reply composer an answered ask's has, and what it sends is a reply on that ask.
test("a resolved ask's thread takes a reply on that ask, whichever way it was resolved", async () => {
  const user = userEvent.setup();
  for (const kind of ["resolved", "retracted", "declined", "withdrawn"]) {
    const resolved: Ask = {
      ...answeredAsk,
      answer: null,
      resolution: {
        actor: { id: "session-1", kind: "session" },
        at: "2026-09-09T03:00:00Z",
        kind,
        reason: "Settled elsewhere.",
      },
      state: "resolved",
    };
    const sent: [string, CreateCommentInput][] = [];
    const createReply: CreateReply = async (issueKey, input) => {
      sent.push([issueKey, input]);
      return { ...reply, body: input.body ?? "", id: `reply-${kind}` };
    };
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const thread = { data: { ...read, ask: resolved, replies: [] } } as unknown as AskThreadQuery;
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <AskThread ask={resolved} createReply={createReply} order="oldest" thread={thread} />
        </QueryClientProvider>
      </MemoryRouter>
    );

    try {
      await user.click(view.getByRole("textbox", { name: "Reply" }));
      await user.paste(`Still worth a look (${kind}).`);
      await user.click(view.getByRole("button", { name: "Reply" }));
      await waitFor(() =>
        expect(sent).toEqual([
          ["CORE-1", { ask_id: "ask-1", body: `Still worth a look (${kind}).` }],
        ])
      );
    } finally {
      view.unmount();
    }
  }
});

const emptyReplies: MyRepliesResponse = {
  as_of: "2026-10-12T00:00:00Z",
  limit: 0,
  offset: 0,
  rows: [],
  total: 0,
};

function renderInboxReply(createReply: CreateReply, Recorded?: Commits<null>["Recorded"]) {
  const askRead = Promise.withResolvers<InboxRow[]>();
  const followUp = Promise.withResolvers<InboxRow[]>();
  const threadRead = Promise.withResolvers<MyRepliesResponse>();
  let askReads = 0;
  let threadReads = 0;
  let dismissedReads = 0;
  let countReads = 0;
  const replied: string[] = [];
  function InboxReads() {
    useQuery({
      ...inboxQuery(),
      queryFn: () => {
        askReads += 1;
        if (askReads === 1) return Promise.resolve([]);
        return askReads === 2 ? askRead.promise : followUp.promise;
      },
    });
    useQuery({
      ...inboxThreadsQuery(),
      queryFn: () => (threadReads++ === 0 ? Promise.resolve(emptyReplies) : threadRead.promise),
    });
    useInfiniteQuery({
      ...dismissedThreadsQuery(),
      queryFn: async () => {
        dismissedReads += 1;
        return emptyReplies;
      },
    });
    useQuery({
      ...myRepliesCountQuery(),
      queryFn: async () => {
        countReads += 1;
        return 0;
      },
    });
    return null;
  }
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const thread = { data: { ...read, replies: [] } } as unknown as AskThreadQuery;
  const composer = (
    <AskThread ask={answeredAsk} createReply={createReply} order="oldest" thread={thread} />
  );
  const content = Recorded === undefined ? composer : <Recorded host={null}>{composer}</Recorded>;
  const inbox = (showReply: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <InboxOwnSendContext
          value={{
            canLand: () => true,
            onAskSendLanded: (press) => replied.push(press.ask.id),
            onAskSendRefused: () => {},
            onAskSendStart: () => {},
            settling: () => false,
          }}
        >
          <div data-testid="inbox-pane">
            <InboxReads />
            {showReply ? content : null}
          </div>
        </InboxOwnSendContext>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(inbox(true));
  return {
    askRead,
    followUp,
    queryClient,
    reads: () => [askReads, threadReads],
    relatedReads: () => [dismissedReads, countReads],
    replied,
    threadRead,
    setReplyVisible: (visible: boolean) => view.rerender(inbox(visible)),
    view,
  };
}

test.each([false, true])(
  "an answered ask's Reply in an Inbox stays held until the Inbox is read again (recovered: %s)",
  async (recovered) => {
    const user = userEvent.setup();
    const sent: CreateCommentInput[] = [];
    const { askRead, reads, relatedReads, replied, threadRead, view } = renderInboxReply(
      async (_issue, input) => {
        sent.push(input);
        if (recovered) throw new ApiError(409, { code: "KEY_COMMITTED", error: "Already posted" });
        return { ...reply, body: input.body ?? "", id: "reply-own" };
      }
    );
    try {
      await waitFor(() => expect(reads()).toEqual([1, 1]));
      expect(relatedReads()).toEqual([1, 1]);
      const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
      await user.click(field);
      await user.paste("Shipping it today.");
      const send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
      await user.click(send);
      await waitFor(() => expect(reads()).toEqual([2, 2]));
      await waitFor(() => expect(send.textContent).toBe("Reply"));
      expect(sent).toEqual([{ ask_id: answeredAsk.id, body: "Shipping it today." }]);
      expect(replied).toEqual([answeredAsk.id]);
      expect(heldNotDisabled(send, "Reply")).toBe(true);
      expect(send).toHaveFocus();
      expect(field.readOnly).toBe(true);
      await act(async () => askRead.resolve([]));
      await user.type(field, "More");
      expect(field).toHaveValue("");
      expect(field.readOnly).toBe(true);

      await act(async () => threadRead.resolve(emptyReplies));
      await waitFor(() => expect(field.readOnly).toBe(false));
      await user.type(field, "More");
      expect(field).toHaveValue("More");
      expect(heldNotDisabled(send, "Reply")).toBe(false);
      expect(sent).toHaveLength(1);
      expect(reads()).toEqual([2, 2]);
      expect(relatedReads()).toEqual([2, 2]);
    } finally {
      view.unmount();
    }
  }
);

test("an answered ask's Reply in an Inbox is held no longer at the write deadline", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const landing = Promise.withResolvers<Comment>();
  const { askRead, reads, threadRead, view } = renderInboxReply(() => landing.promise);
  const reason = `The Inbox has not refreshed. ${requestTimeoutMessage(REQUEST_DEADLINE_MS)}.`;
  try {
    await tick(20);
    expect(reads()).toEqual([1, 1]);
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("Shipping it today.");
    const send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
    await user.click(send);
    await tick(20);
    expect(heldNotDisabled(send, "Reply")).toBe(true);
    await jump(5_000);
    await act(async () => landing.resolve(reply));
    await tick(500);
    expect(reads()).toEqual([2, 2]);
    expect(field.readOnly).toBe(true);
    expect(send).toHaveFocus();

    await jump(REQUEST_DEADLINE_MS - 1_000);
    expect(field.readOnly).toBe(true);
    expect(view.queryByText(reason)).not.toBeInTheDocument();
    await jump(1_000);
    expect(field.readOnly).toBe(false);
    expect(view.getByText(reason)).toBeVisible();
    await act(async () => askRead.resolve([]));
    await tick(20);
    expect(view.getByText(reason)).toBeVisible();
    await act(async () => threadRead.resolve(emptyReplies));
    await tick(20);
    expect(view.queryByText(reason)).not.toBeInTheDocument();
  } finally {
    view.unmount();
    realClock();
  }
});

test("an Inbox Reply remounted during its POST says Replying until the write succeeds", () =>
  onFakeClock(async () => {
    const post = Promise.withResolvers<Comment>();
    const user = userOnFakeClock();
    const sent: CreateCommentInput[] = [];
    let button: HTMLButtonElement | undefined;
    let notifications: HeldNotifications | undefined;
    const commits = recordCommits<null>(() =>
      button?.isConnected ? (button.textContent ?? "") : ""
    );
    const { askRead, reads, setReplyVisible, threadRead, view } = renderInboxReply(
      (_issue, input) => {
        sent.push(input);
        return post.promise;
      },
      commits.Recorded
    );
    try {
      await tick(20);
      const originalField = view.getByRole("textbox", { name: "Reply" });
      await user.click(originalField);
      await user.paste("Shipping it today.");
      const originalSend = view.getByRole("button", { name: "Reply" });
      await user.click(originalSend);
      await tick(20);
      expect(sent).toEqual([{ ask_id: answeredAsk.id, body: "Shipping it today." }]);
      expect(view.getByRole("button", { name: "Replying…" })).toBe(originalSend);

      setReplyVisible(false);
      expect(originalSend).not.toBeInTheDocument();
      setReplyVisible(true);
      const send = view.getByRole("button", { name: "Replying…" }) as HTMLButtonElement;
      const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
      button = send;
      expect(send).not.toBe(originalSend);
      expect(heldNotDisabled(send, "Replying…")).toBe(true);
      expect(field.readOnly).toBe(true);

      const afterPost = commits.markAt(send, "finish-post");
      send.dispatchEvent(new Event("finish-post"));
      notifications = holdNotifications();
      await act(async () => post.resolve(reply));
      await tick(20);
      expect(reads()).toEqual([2, 2]);
      expect(view.getByRole("button", { name: "Reply" })).toBe(send);
      expect(heldNotDisabled(send, "Reply")).toBe(true);
      expect(field.readOnly).toBe(true);

      await act(async () => {
        askRead.resolve([]);
        threadRead.resolve(emptyReplies);
      });
      expect(notifications.held()).toBeGreaterThan(0);
      notifications.tell();
      await tick(20);
      expect(field.readOnly).toBe(false);
      expect(view.getByRole("button", { name: "Reply" })).toBe(send);
      const labels = afterPost().map(({ drawn }) => drawn);
      expect(labels.length).toBeGreaterThan(0);
      expect(labels).toEqual(labels.map(() => "Reply"));
    } finally {
      notifications?.tell();
      view.unmount();
      await act(async () => {
        post.resolve(reply);
        askRead.resolve([]);
        threadRead.resolve(emptyReplies);
      });
    }
  }));

test.each(["read completes", "read deadline expires"] as const)(
  "Inbox Reply keeps its normal label after success (%s)",
  (mode) =>
    onFakeClock(async () => {
      const post = Promise.withResolvers<Comment>();
      const user = userOnFakeClock();
      let send: HTMLButtonElement | undefined;
      let notifications: HeldNotifications | undefined;
      const commits = recordCommits<null>(() =>
        send?.isConnected ? (send.textContent ?? "") : ""
      );
      const { askRead, queryClient, reads, threadRead, view } = renderInboxReply(
        () => post.promise,
        commits.Recorded
      );
      try {
        await tick(20);
        expect(reads()).toEqual([1, 1]);
        const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
        await user.click(field);
        await user.paste("Shipping it today.");
        send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
        await user.click(send);
        await tick(20);
        expect(view.getByRole("button", { name: "Replying…" })).toBe(send);

        await act(async () => post.resolve(reply));
        await tick(20);
        expect(reads()).toEqual([2, 2]);
        expect(view.getByRole("button", { name: "Reply" })).toBe(send);
        expect(field.readOnly).toBe(true);

        const sinceLanded = commits.markAt(send, "end-read-hold");
        send.dispatchEvent(new Event("end-read-hold"));
        notifications = holdNotifications();
        let commitsBeforeSettlement = 0;
        // Flush the read hold's synchronous update before TanStack changes its pending snapshot.
        queryClient.getMutationCache().config.onSettled = () => {
          flushSync(() => {});
          commitsBeforeSettlement = sinceLanded().length;
        };
        if (mode === "read completes") {
          await act(async () => {
            askRead.resolve([]);
            threadRead.resolve(emptyReplies);
          });
        } else {
          await jump(REQUEST_DEADLINE_MS);
        }
        expect(commitsBeforeSettlement).toBeGreaterThan(0);
        expect(notifications.held()).toBeGreaterThan(0);
        notifications.tell();

        const labels = sinceLanded().map(({ drawn }) => drawn);
        expect(labels).toEqual(labels.map(() => "Reply"));
        expect(field.readOnly).toBe(false);
      } finally {
        notifications?.tell();
        view.unmount();
        await act(async () => {
          post.resolve(reply);
          askRead.resolve([]);
          threadRead.resolve(emptyReplies);
        });
      }
    })
);

test("the Inbox Reply waits for an offline read and its queued follow-up", async () => {
  const user = userEvent.setup();
  const wasOnline = onlineManager.isOnline();
  const { askRead, followUp, queryClient, reads, replied, threadRead, view } = renderInboxReply(
    async () => reply
  );
  const queryKey = inboxQuery().queryKey;
  try {
    await waitFor(() => expect(reads()).toEqual([1, 1]));
    await waitFor(() => expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("idle"));
    act(() => {
      onlineManager.setOnline(false);
      void queryClient.refetchQueries({ queryKey });
    });
    expect(queryClient.getQueryState(queryKey)?.fetchStatus).toBe("paused");

    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("Shipping it today.");
    const send = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
    await user.click(send);
    await waitFor(() => expect(replied).toEqual([answeredAsk.id]));
    expect(send).toHaveFocus();
    expect(field.readOnly).toBe(true);
    expect(reads()).toEqual([1, 1]);

    await act(async () => onlineManager.setOnline(true));
    await waitFor(() => expect(reads()).toEqual([2, 2]));
    await act(async () => {
      askRead.resolve([]);
      threadRead.resolve(emptyReplies);
    });
    await waitFor(() => expect(reads()).toEqual([3, 2]));
    expect(heldNotDisabled(send, "Reply")).toBe(true);
    expect(send).toHaveFocus();
    await act(async () => followUp.resolve([]));
    await waitFor(() => expect(field.readOnly).toBe(false));
    expect(reads()).toEqual([3, 2]);
  } finally {
    view.unmount();
    onlineManager.setOnline(wasOnline);
  }
});
