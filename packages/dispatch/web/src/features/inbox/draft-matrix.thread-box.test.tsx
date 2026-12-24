import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import type { MutationKey, QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import {
  BODY,
  drawInboxColumn,
  HELD,
  type Held,
  holdInInboxBox,
  type InboxColumn,
  inboxBoxField,
  inboxNote,
  inboxPane,
  newQueryClient,
  REFUSAL,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { api } from "../../api/client";
import { agentConversationQuery, issueDocumentAsksQuery } from "../../api/queries";
import type {
  Agent,
  Artifact,
  Comment,
  CommentRead,
  IssueDetails,
  Message,
  MessageRead,
  MyReplyRow,
  MyReplyThreadRow,
} from "../../api/types";
import type { SentRequest } from "../conversation/send-request";
import type { CreateEditor } from "../doc/editor";
import { specArtifact } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { plannerAgentRow } from "../threads/replies-fixture";
import { installInboxApiMocks, mockCommentThreadReads } from "./inbox-fixture";
import { threadSendKey } from "./ThreadBody";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

const HOST = "Inbox thread box";

const MOVED_ON =
  "This message was written as a reply to an earlier message, and this box now replies to a " +
  "newer one. Discard it to write a reply here.";

const bob = { id: "bob", kind: "user" } as const;

function rootComment(id: string, issueKey: string): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: bob,
    body: "The retry budget is too small.",
    created_at: "2026-10-12T00:00:00Z",
    edited_at: null,
    id,
    issue_key: issueKey,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

const commentThreads: readonly CommentRead[] = [
  { comment: rootComment("comment-1", "CORE-1"), replies: [] },
  { comment: rootComment("comment-9", "CORE-2"), replies: [] },
];

function commentRow(overrides: Partial<MyReplyThreadRow>): MyReplyThreadRow {
  return {
    issue: { key: "CORE-1", title: "Fix the thing" },
    kind: "comment",
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-1?comment=comment-1",
    reply: {
      author: bob,
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    subject: "The retry budget",
    thread_id: "comment-1",
    unread: false,
    unread_count: 0,
    version: 1,
    priority_from: null,
    resolved_priority: null,
    ...overrides,
  };
}

const firstRow = commentRow({});
const otherRow = commentRow({
  issue: { key: "CORE-2", title: "Other issue" },
  ref: "/issues/CORE-2?comment=comment-9",
  thread_id: "comment-9",
});

const anchoredRow = commentRow({
  anchor: {
    artifact_id: specArtifact.id,
    block_id: "budget",
    mark_id: "mark-1",
    orphaned: false,
    quote: "three attempts",
    version: 1,
  },
});

function drawAnchoredBlock(inner: CreateEditor): CreateEditor {
  return async (root, options) => {
    const handle = await inner(root, options);
    const schema = handle.view.state.schema;
    const paragraph = schema.node("paragraph", { blockId: "budget" }, [
      schema.text("Each lease gets three attempts."),
    ]);
    const nodeView = handle.view.props.nodeViews?.paragraph?.(
      paragraph,
      handle.view,
      () => 0,
      [],
      null as never
    );
    if (nodeView === undefined) throw new Error("no paragraph node view");
    root.replaceChildren(nodeView.dom);
    return handle;
  };
}

const planner: Agent = {
  capabilities: ["steer", "btw"],
  dir: "/work",
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "planner",
  state: "live",
  title: "Planner",
};

function plannerMessage(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner",
    ...overrides,
  };
}

function plannerThread(replies: readonly string[]): MessageRead[] {
  return [
    {
      message: plannerMessage("message-1", "Have a look at the build"),
      replies: replies.map((id, index) =>
        plannerMessage(id, `Answer ${id}`, {
          author: { id: "planner", kind: "session" },
          created_at: `2026-10-12T0${index + 1}:00:00Z`,
          in_reply_to: "message-1",
        })
      ),
    },
  ];
}

const commentReply = sentRequest(BODY, {
  actor: bob,
  excerpt: "",
  id: "comment-1",
  parentKind: "comment",
});
const agentReply = sentRequest(
  BODY,
  {
    actor: { id: "planner", kind: "session" },
    excerpt: "Answer reply-1",
    id: "reply-1",
    parentKind: "message",
    thread: { delivery: "steer", target: "session:planner" },
  },
  { owner: { kind: "session", sessionId: "planner" } }
);

interface Column {
  readonly client: QueryClient;
  readonly createAgentMessage: Mock<typeof api.createAgentMessage>;
  readonly createComment: Mock<typeof api.createComment>;
  readonly listAgentMessages: Mock<typeof api.listAgentMessages>;
  readonly move: (row: MyReplyRow) => void;
  readonly reload: (row: MyReplyRow) => void;
  readonly restore: () => void;
  readonly runtime: InboxColumn["runtime"];
  readonly user: UserEvent;
}

function commentsClient(): QueryClient {
  const client = signedInAsReader(newQueryClient());
  for (const thread of commentThreads) {
    client.setQueryData(["comment", thread.comment.id], thread);
  }
  return client;
}

async function openColumn(
  row: MyReplyRow,
  stopped?: { readonly key: MutationKey; readonly request: SentRequest },
  documentRead?: Promise<Artifact>
): Promise<Column> {
  const user = userEvent.setup();
  const client = commentsClient();
  client.setQueryData(["artifact", specArtifact.id, "blocks"], []);
  client.setQueryData(["asks", "CORE-1"], []);
  client.setQueryData(issueDocumentAsksQuery("CORE-1", "artifact-1").queryKey, []);
  const reads = [
    documentRead === undefined
      ? spyOn(api, "getArtifact").mockRejectedValue(new Error("no document seeded"))
      : spyOn(api, "getArtifact").mockReturnValue(documentRead),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "",
      version: null,
      unsettled: true,
    }),
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
    mockCommentThreadReads(commentThreads),
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([planner])),
  ];
  const listAgentMessages = spyOn(api, "listAgentMessages").mockResolvedValue(
    plannerThread(["reply-1"])
  );
  const createComment = spyOn(api, "createComment");
  const createAgentMessage = spyOn(api, "createAgentMessage");
  if (stopped !== undefined) {
    await stopSend(client, stopped.key, stopped.request, [createComment, createAgentMessage]);
  }
  createComment.mockRejectedValue(REFUSAL);
  createAgentMessage.mockRejectedValue(REFUSAL);
  const column = drawInboxColumn(
    client,
    row,
    commentsClient,
    documentRead === undefined ? undefined : drawAnchoredBlock
  );
  return {
    get client() {
      return column.client;
    },
    createAgentMessage,
    createComment,
    listAgentMessages,
    move: column.move,
    reload: column.reload,
    restore: () => {
      column.unmount();
      createComment.mockRestore();
      createAgentMessage.mockRestore();
      listAgentMessages.mockRestore();
      for (const read of reads) read.mockRestore();
    },
    runtime: column.runtime,
    user,
  };
}

const stoppedComment = (held: Held) =>
  held === "stopped" ? { key: threadSendKey("comment-1"), request: commentReply } : undefined;

for (const held of HELD) {
  test(`${HOST} · the column moves to another row, then back · ${held}`, async () => {
    const column = await openColumn(firstRow, stoppedComment(held));
    try {
      await holdInInboxBox(column.user, held);
      column.move(otherRow);
      const other = inboxPane().querySelector('[data-inbox-thread="comment-9"]') !== null;
      column.move(firstRow);
      expect({ back: { note: inboxNote(), text: inboxBoxField("Reply").value }, other }).toEqual({
        back: { note: held === "typed" ? "none" : held, text: BODY },
        other: true,
      });
    } finally {
      column.restore();
    }
  });
}

function keptBox(field: HTMLTextAreaElement, name: "Reply" | "Comment" = "Reply") {
  return { note: inboxNote(), same: inboxBoxField(name) === field, text: field.value };
}

const kept = (held: Held) => ({
  note: held === "typed" ? ("none" as const) : held,
  same: true,
  text: BODY,
});

for (const held of HELD) {
  test(`${HOST} · the thread drawn alone before its document, then placed under its block · ${held}`, async () => {
    const documentRead = Promise.withResolvers<Artifact>();
    const column = await openColumn(anchoredRow, stoppedComment(held), documentRead.promise);
    try {
      await holdInInboxBox(column.user, held);
      const field = inboxBoxField("Reply");
      const early = field.closest("[data-inbox-pane-early]") !== null;
      await act(async () => documentRead.resolve(specArtifact));
      await waitFor(() => expect(column.runtime.connections).toHaveLength(1));
      act(() => column.runtime.sync());
      await waitFor(() => expect(field.closest("[data-dispatch-thread-slot]")).not.toBeNull());
      expect({ early, ...keptBox(field) }).toEqual({ early: true, ...kept(held) });
    } finally {
      column.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · the thread drawn alone before its document, then the document cannot be read · ${held}`, async () => {
    const documentRead = Promise.withResolvers<Artifact>();
    const column = await openColumn(anchoredRow, stoppedComment(held), documentRead.promise);
    try {
      await holdInInboxBox(column.user, held);
      const field = inboxBoxField("Reply");
      const early = field.closest("[data-inbox-pane-early]") !== null;
      await act(async () => {
        documentRead.reject(new Error("the document is gone"));
        await documentRead.promise.catch(() => {});
      });
      await waitFor(() => expect(field.closest("[data-inbox-pane-fallback]")).not.toBeNull());
      expect({ early, ...keptBox(field) }).toEqual({ early: true, ...kept(held) });
    } finally {
      column.restore();
    }
  });
}

const stoppedAgent = (held: Held) =>
  held === "stopped" ? { key: threadSendKey("message-1"), request: agentReply } : undefined;

for (const held of HELD) {
  test(`${HOST} · the column moves to another row, then back · an Agent row's box · ${held}`, async () => {
    const column = await openColumn(plannerAgentRow(), stoppedAgent(held));
    try {
      await holdInInboxBox(column.user, held, "Comment");
      column.move(firstRow);
      const other = (
        await within(inboxPane()).findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" })
      ).value;
      column.move(plannerAgentRow());
      const field = await within(inboxPane()).findByRole<HTMLTextAreaElement>("textbox", {
        name: "Comment",
      });
      expect({ back: { note: inboxNote(), text: field.value }, other }).toEqual({
        back: { note: held === "typed" ? "none" : held, text: BODY },
        other: "",
      });
    } finally {
      column.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · an Agent row's conversation leaves the session's list, then is read by its root · ${held}`, async () => {
    const column = await openColumn(plannerAgentRow(), stoppedAgent(held));
    try {
      await holdInInboxBox(column.user, held, "Comment");
      const field = inboxBoxField("Comment");
      const byRoot = Promise.withResolvers<MessageRead[]>();
      column.listAgentMessages.mockImplementation(async (_session, _press, root) =>
        root === undefined ? [] : byRoot.promise
      );
      await act(() => column.client.invalidateQueries());
      await waitFor(() =>
        expect(column.listAgentMessages.mock.calls.some(([, , root]) => root === "message-1")).toBe(
          true
        )
      );
      const whileOut = keptBox(field, "Comment");
      await act(async () => byRoot.resolve(plannerThread(["reply-1"])));
      const focused = agentConversationQuery("planner", "message-1").queryKey;
      await waitFor(() => expect(column.client.getQueryState(focused)?.status).toBe("success"));
      expect({ answered: keptBox(field, "Comment"), whileOut }).toEqual({
        answered: kept(held),
        whileOut: kept(held),
      });
    } finally {
      column.restore();
    }
  });
}

async function newerAnswer(column: Column): Promise<void> {
  column.listAgentMessages.mockResolvedValue(plannerThread(["reply-1", "reply-2"]));
  await act(() => column.client.invalidateQueries());
  await within(inboxPane()).findByText(MOVED_ON);
}

for (const held of ["refused", "stopped"] as const) {
  test(`${HOST} · host moves it over a refusal (elsewhere) · ${held}`, async () => {
    const column = await openColumn(
      plannerAgentRow(),
      held === "stopped" ? { key: threadSendKey("message-1"), request: agentReply } : undefined
    );
    try {
      await holdInInboxBox(column.user, held, "Comment");
      await newerAnswer(column);
      expect({
        note: inboxNote(),
        retry: within(inboxPane()).queryAllByRole("button", { name: "Retry" }).length,
        text: inboxBoxField("Comment").value,
      }).toEqual({ note: held, retry: 0, text: BODY });
    } finally {
      column.restore();
    }
  });
}

test(`${HOST} · typed while a refusal is held elsewhere, then the composer unmounts · refused`, async () => {
  const column = await openColumn(plannerAgentRow());
  const typed = "Reply meant for the newer answer";
  try {
    await holdInInboxBox(column.user, "refused", "Comment");
    await newerAnswer(column);
    await column.user.click(inboxBoxField("Comment"));
    await column.user.keyboard("{Control>}a{/Control}");
    await column.user.paste(typed);
    column.move(firstRow);
    await within(inboxPane()).findByRole("textbox", { name: "Reply" });
    column.move(plannerAgentRow());
    await within(inboxPane()).findByRole("textbox", { name: "Comment" });
    const back = screen
      .getAllByRole<HTMLTextAreaElement>("textbox")
      .some((box) => box.value.includes(typed));
    expect({ back, refusal: inboxNote() }).toEqual({ back: true, refusal: "refused" });
  } finally {
    column.restore();
  }
});

for (const held of HELD) {
  test(`${HOST} · Escape in the field · ${held}`, async () => {
    const column = await openColumn(firstRow, stoppedComment(held));
    try {
      await holdInInboxBox(column.user, held);
      await column.user.click(inboxBoxField("Reply"));
      await column.user.keyboard("{Escape}");
      expect({ note: inboxNote(), text: inboxBoxField("Reply").value }).toEqual({
        note: held === "typed" ? "none" : held,
        text: BODY,
      });
    } finally {
      column.restore();
    }
  });
}

test(`${HOST} · Close, then Discard draft? · cannot make: the box draws no Close`, async () => {
  const column = await openColumn(firstRow);
  try {
    await holdInInboxBox(column.user, "typed");
    expect(within(inboxPane()).queryAllByRole("button", { name: "Close" }).length).toBe(0);
  } finally {
    column.restore();
  }
});

test(`${HOST} · Agents pick · cannot make: an Agent row's box draws no issue picker`, async () => {
  const column = await openColumn(plannerAgentRow());
  try {
    await holdInInboxBox(column.user, "typed", "Comment");
    expect(within(inboxPane()).queryAllByRole("button", { name: "Choose issue" }).length).toBe(0);
  } finally {
    column.restore();
  }
});

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · ${held}`, async () => {
    const column = await openColumn(firstRow, stoppedComment(held));
    try {
      await holdInInboxBox(column.user, held);
      column.reload(firstRow);
      const field = await within(
        await screen.findByTestId("inbox-pane")
      ).findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      expect({ note: inboxNote(), text: field.value }).toEqual({
        note: held === "typed" ? "none" : held,
        text: BODY,
      });
    } finally {
      column.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · an Agent row's box · ${held}`, async () => {
    const column = await openColumn(plannerAgentRow(), stoppedAgent(held));
    try {
      await holdInInboxBox(column.user, held, "Comment");
      column.reload(plannerAgentRow());
      const field = await within(
        await screen.findByTestId("inbox-pane")
      ).findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      expect({ note: inboxNote(), text: field.value }).toEqual({
        note: held === "typed" ? "none" : held,
        text: BODY,
      });
    } finally {
      column.restore();
    }
  });
}
