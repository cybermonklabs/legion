import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type {
  AskRead,
  AskWithTrees,
  CommentRead,
  CommentWithTrees,
  MessageWithTrees,
  MyReplyRow,
  MyReplyThreadRow,
} from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { movedMessage } from "../../__tests__/comment-fixture";
import { answerRegistry } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { NoTooltips } from "../issue-page/NoTooltips";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { AgentRegistryPoller } from "../refs/agent-registry";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { replyRow } from "../threads/replies-fixture";
import asksOpenBody from "./fixtures/asks-open.json";
import changesBody from "./fixtures/changes.json";
import { ThreadItem } from "./ThreadItem";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const READER = "alice";
const KEY = "ACME-1";
const PLANNER = { id: "dashboard-planner", kind: "session" } as const;
const MARK = "2026-11-25T10:00:00Z";
const BEFORE = "2026-11-25T09:00:00Z";
const AFTER = "2026-11-25T11:00:00Z";
const COMMENT_BASE = changesBody[0] as unknown as CommentWithTrees;

function comment(id: string, body: string, at: string, author: CommentWithTrees["author"]) {
  return {
    ...COMMENT_BASE,
    anchor: null,
    author,
    body,
    body_tree: undefined,
    created_at: at,
    deleted_at: null,
    deleted_by: null,
    id,
    issue_key: KEY,
    reply_to: null,
  } as CommentWithTrees;
}

function message(id: string, body: string, at: string, author: MessageWithTrees["author"]) {
  return {
    author,
    body,
    created_at: at,
    deleted_at: null,
    edited_at: null,
    id,
    issue_key: KEY,
    target: null,
  } as unknown as MessageWithTrees;
}

function row(kind: MyReplyThreadRow["kind"], threadId: string): MyReplyThreadRow {
  return replyRow(threadId, {
    kind,
    read_through: MARK,
    ref: `dispatch://${KEY}/${kind}/${threadId}`,
    reply: { ...replyRow(threadId).reply, author: PLANNER, created_at: AFTER },
  });
}

function draw(thread: MyReplyRow, page: "new" | "today" = "today", at = "/") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (page === "new") {
    client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: READER });
    window.localStorage.setItem(PAGE_KEY, "outline");
  }
  return render(
    <MemoryRouter initialEntries={[at]}>
      <AppProviders client={client}>
        <AgentRegistryPoller />
        <NoTooltips>
          <ThreadItem closed={false} issueKey={KEY} row={thread} viewer={READER} />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
}

const PAGE_KEY = userPreferenceStorageKey(READER, "issue.page");

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
  window.localStorage.removeItem(PAGE_KEY);
});

test("a comment thread draws its root, the unread write and the reply box, reading its own route", async () => {
  const read: CommentRead = {
    comment: comment("c-root", "Does the count drop?", BEFORE, { id: READER, kind: "user" }),
    replies: [
      comment("c-old", "An old reply.", BEFORE, PLANNER),
      comment("c-new", "It drops when the write lands.", AFTER, PLANNER),
      comment("c-own", "My own later word.", AFTER, { id: READER, kind: "user" }),
    ],
  };
  const getComment = spyOn(api, "getComment").mockResolvedValue(read);
  const listComments = spyOn(api, "listComments");
  spies.push(getComment, listComments);
  const view = draw(row("comment", "c-root"));
  try {
    await screen.findByText("It drops when the write lands.");
    expect(screen.getByText("Does the count drop?")).toBeTruthy();
    expect(screen.queryByText("An old reply.")).toBeNull();
    expect(screen.queryByText("My own later word.")).toBeNull();
    expect(screen.getByRole("textbox", { name: "Reply" })).toBeTruthy();
    expect(
      screen.getByRole("link", { name: DASHBOARD_WORDS.thread_link }).getAttribute("href")
    ).toBe(`/issues/${KEY}/comments/c-root`);
    expect(getComment).toHaveBeenCalledWith("c-root");
    expect(listComments).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("the link to the whole thread names it in Threads where the issue's page draws that tab, and the item where it does not", async () => {
  const root = comment("c-root", "Does the count drop?", BEFORE, { id: READER, kind: "user" });
  spies.push(spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] }));
  for (const [search, to] of [
    ["", "/threads/c-root"],
    ["?conversation=tree", "/threads/c-root?conversation=tree"],
    ["?conversation=today", "/comments/c-root"],
  ] as const) {
    const view = draw(row("comment", "c-root"), "today", `/issues/${KEY}/dashboard${search}`);
    try {
      const link = await screen.findByRole("link", { name: DASHBOARD_WORDS.thread_link });
      expect(link.getAttribute("href"), search).toBe(`/issues/${KEY}${to}`);
    } finally {
      view.unmount();
    }
  }
});

test("a message thread draws its root and the unread write, read and linked as the comment with its id", async () => {
  const root = message("m-root", "The tiles read the results.", BEFORE, PLANNER);
  const read: CommentRead = {
    comment: movedMessage(root),
    replies: [
      movedMessage(message("m-new", "The children from the issue read.", AFTER, PLANNER), root),
    ],
  };
  const getComment = spyOn(api, "getComment").mockResolvedValue(read);
  const listComments = spyOn(api, "listComments");
  spies.push(getComment, listComments);
  const view = draw(row("message", "m-root"));
  try {
    await screen.findByText("The children from the issue read.");
    expect(screen.getByText("The tiles read the results.")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: DASHBOARD_WORDS.thread_link }).getAttribute("href")
    ).toBe(`/issues/${KEY}/comments/m-root`);
    expect(getComment).toHaveBeenCalledWith("m-root");
    expect(listComments).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("an ask thread draws the ask body and the unread reply, and links the ask", async () => {
  const ask = { ...asksOpenBody[0], issue_key: KEY } as unknown as AskWithTrees;
  const read = {
    ask,
    replies: [comment("r-new", "Which thread do you mean?", AFTER, PLANNER)],
  } as unknown as AskRead;
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(read);
  spies.push(getAsk);
  const view = draw(row("ask", ask.id));
  try {
    await screen.findByText("Which thread do you mean?");
    expect(view.container.querySelector("[data-ask-body]")).not.toBeNull();
    expect(
      screen.getByRole("link", { name: DASHBOARD_WORDS.thread_link }).getAttribute("href")
    ).toBe(`/issues/${KEY}/asks/${ask.id}`);
    expect(getAsk).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("a thread whose root its author deleted draws no reply box, only a kept draft for it", async () => {
  const root = {
    ...comment("c-gone", "", BEFORE, PLANNER),
    deleted_at: BEFORE,
    deleted_by: PLANNER,
  } as CommentWithTrees;
  const read: CommentRead = {
    comment: root,
    replies: [comment("c-after", "A reply before the delete.", AFTER, PLANNER)],
  };
  spies.push(spyOn(api, "getComment").mockResolvedValue(read));
  const view = draw(row("comment", "c-gone"));
  try {
    await screen.findByText("A reply before the delete.");
    expect(screen.queryByRole("textbox", { name: "Reply" })).toBeNull();
  } finally {
    view.unmount();
  }
});

const NEW_PAGE_LINKS = [
  {
    id: "c-root",
    kind: "comment",
    stub: () =>
      spyOn(api, "getComment").mockResolvedValue({
        comment: comment("c-root", "Does the count drop?", BEFORE, { id: READER, kind: "user" }),
        replies: [comment("c-new", "It drops when the write lands.", AFTER, PLANNER)],
      }),
    text: "It drops when the write lands.",
  },
  {
    id: "m-root",
    kind: "message",
    stub: () => {
      const root = message("m-root", "The tiles read the results.", BEFORE, PLANNER);
      return spyOn(api, "getComment").mockResolvedValue({
        comment: movedMessage(root),
        replies: [
          movedMessage(message("m-new", "The children from the issue read.", AFTER, PLANNER), root),
        ],
      });
    },
    text: "The children from the issue read.",
  },
  {
    id: (asksOpenBody[0] as unknown as AskWithTrees).id,
    kind: "ask",
    stub: () =>
      spyOn(api, "getAsk").mockResolvedValue({
        ask: { ...asksOpenBody[0], issue_key: KEY },
        replies: [comment("r-new", "Which thread do you mean?", AFTER, PLANNER)],
      } as unknown as AskRead),
    text: "Which thread do you mean?",
  },
] as const;

test.each([...NEW_PAGE_LINKS])(
  "on the new page, a $kind thread links its own record in Threads",
  async ({ id, kind, stub, text }) => {
    spies.push(stub());
    const view = draw(row(kind, id), "new");
    try {
      await screen.findByText(text);
      expect(
        screen.getByRole("link", { name: DASHBOARD_WORDS.thread_link }).getAttribute("href")
      ).toBe(`/issues/${KEY}/threads/${id}`);
    } finally {
      view.unmount();
    }
  }
);

test("a reply into an agent thread that begins with /btw goes as BTW to the mention the root was written with", async () => {
  const user = userEvent.setup();
  const target = `session:${PLANNER.id}`;
  const read: CommentRead = {
    comment: {
      ...comment("c-agent", "Run the checks.", BEFORE, { id: READER, kind: "user" }),
      addressed_to: target,
      moved: true,
      mentions: [
        { delivery: "steer", session_id: PLANNER.id, target },
        {
          added_at: "2026-10-12T00:30:00Z",
          delivery: "steer",
          session_id: "later",
          target: "session:later",
        },
      ],
    },
    replies: [comment("c-agent-1", "They pass.", AFTER, PLANNER)],
  };
  spies.push(spyOn(api, "getComment").mockResolvedValue(read));
  const { listAgentStates, listAgents } = answerRegistry([]);
  const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
  spies.push(listAgents, listAgentStates, createComment);
  const view = draw(row("comment", "c-agent"));
  try {
    const box = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    expect(box.value, "the box wrote the root's mention in front of the words").toBe("");
    await user.click(box);
    await user.paste("/btw Ship it.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.slice(0, 2)).toEqual([
      KEY,
      { body: "Ship it.", delivery: "btw", mentions: [{ target }], reply_to: "c-agent" },
    ]);
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("a plain reply into an agent thread goes in the mode of the newest delivery, a read write's too", async () => {
  const user = userEvent.setup();
  const target = `session:${PLANNER.id}`;
  const delivered = (delivery: string, created_at: string) => [
    { attempt: 1, created_at, delivery, session_id: PLANNER.id, state: "sent", target },
  ];
  const reader = { id: READER, kind: "user" } as const;
  const read = {
    comment: {
      ...comment("c-agent", "Run the checks.", BEFORE, reader),
      deliveries: delivered("steer", BEFORE),
      addressed_to: target,
      mentions: [{ delivery: "steer", session_id: PLANNER.id, target }],
    },
    replies: [
      {
        ...comment("c-own", "The slow ones too.", MARK, reader),
        deliveries: delivered("btw", MARK),
      },
      comment("c-agent-1", "They pass.", AFTER, PLANNER),
    ],
  } as unknown as CommentRead;
  spies.push(spyOn(api, "getComment").mockResolvedValue(read));
  const { listAgentStates, listAgents } = answerRegistry([]);
  const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
  spies.push(listAgents, listAgentStates, createComment);
  const view = draw(row("comment", "c-agent"));
  try {
    await user.click(await screen.findByRole("textbox", { name: "Reply" }));
    await user.paste("Ship it.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.[1]).toEqual({
      body: "Ship it.",
      delivery: "btw",
      mentions: [{ target }],
      reply_to: "c-agent",
    });
  } finally {
    view.unmount();
  }
});
