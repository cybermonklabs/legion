import { expect, spyOn, test } from "bun:test";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import { act } from "@testing-library/react";

import { commentDeliveryFields, commentThreadPage } from "../../__tests__/comment-fixture";
import { tick } from "../../__tests__/fake-clock";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { page, session } from "../../__tests__/registry-page";
import { api } from "../../api/client";
import {
  handoffsQuery,
  issueAskThreadsQuery,
  issueMessagesQuery,
  ownerCommentsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { Comment, IssueCollaborators, Message, MessageRead } from "../../api/types";
import { ConversationTabReads, useUnreadSetRead } from "./ConversationTabReads";
import { buildConversations, type Conversation } from "./conversation-model";
import { FIRST_CARDS } from "./near-cards";
import { messageThreadNewest } from "./thread-mark";

/** The session the oldest comment names, which the listener lists. */
const NAMED = "01a1058e-f14f-7684-87eb-3dc885955553";

/** The comment the oldest comment cites. */
const CITED = "11111111-1111-4111-8111-111111111111";

/** CORE-1's root comment `index` by a person, `index` minutes into the day, so a higher index is
 *  a newer card. */
function comment(index: number, body = `Comment ${index}`): Comment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: `2026-09-20T00:${String(index).padStart(2, "0")}:00Z`,
    edited_at: null,
    id: `comment-${index}`,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

/** CORE-1's stored roles: none, as Dispatch answers them with the Legion registry answering. */
const NO_STORED_ROLES: IssueCollaborators = {
  agents: [],
  issue_key: "CORE-1",
  legion_registry: "ok",
  people: [],
};

// A landing at the Conversation tab seeds the page data its cards are built from, and not the
// first page of the tab's walk of the comments. While the page's code is on its way, the early
// reads start that page under the tab's own key and options, so the tab finds it out or answered,
// and name the cards the landing's data lists: the oldest card, past the first ones, names its
// session and role by its text and reads none of the targets it cites.
test("the early reads start the tab's first page of comments and name the landed cards, reading no far card's targets", async () => {
  const comments = [
    comment(
      0,
      `See dispatch://CORE-1/comment/${CITED} with [@Old](dispatch://agent/${NAMED}) and dispatch://role/reviewer.`
    ),
    ...Array.from({ length: FIRST_CARDS }, (_, index) => comment(index + 1)),
  ];
  const view = page(() => [session(NAMED, { title: "Planner" })]);
  view.client.setQueryData(issueAskThreadsQuery("CORE-1").queryKey, []);
  view.client.setQueryData(ownerCommentsQuery({ issue: "CORE-1" }).queryKey, comments);
  view.client.setQueryData(issueMessagesQuery("CORE-1").queryKey, []);
  view.client.setQueryData(handoffsQuery("CORE-1").queryKey, []);
  const cited = spyOn(api, "getComment").mockRejectedValue(new Error("a far card reads no target"));
  const stored = spyOn(api, "getIssueCollaborators").mockResolvedValue(NO_STORED_ROLES);
  const events = spyOn(api, "getIssueEvents").mockResolvedValue([]);
  const walk = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage(comments));
  try {
    await view.show(<ConversationTabReads issueKey="CORE-1" state={{}} />);
    expect(walk.mock.calls.map(([key, asked]) => [key, asked])).toEqual([
      ["CORE-1", { before: undefined, limit: MAX_THREAD_PAGE_LIMIT }],
    ]);
    expect(view.reads.map(({ roles, sessions }) => ({ roles, sessions }))).toEqual([
      { roles: ["reviewer"], sessions: [NAMED] },
    ]);
    expect(cited).not.toHaveBeenCalled();
  } finally {
    view.end();
    for (const spy of [cited, stored, events, walk]) spy.mockRestore();
  }
});

/** CORE-1's message `id` by a person, at `at`. */
function message(id: string, at: string, inReplyTo: string | null = null): Message {
  return {
    author: { id: "alice", kind: "user" },
    body: `Body of ${id}`,
    broadcast_id: null,
    created_at: at,
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: inReplyTo,
    issue_key: "CORE-1",
    reply_block: null,
    target: null,
  };
}

/** The one reply of `REPLIED`. */
const REPLY = message("message-2", "2026-09-19T00:01:00Z", "message-1");

/** A message thread of CORE-1 from the day before the comments, with one reply. */
const REPLIED: MessageRead = {
  message: message("message-1", "2026-09-19T00:00:00Z"),
  replies: [REPLY],
};

/** The reader's unread threads of CORE-1 as their read answers them: nothing unread. */
const NONE_UNREAD = { as_of: "2026-09-20T01:00:00Z", limit: 200, offset: 0, rows: [], total: 0 };

/** The early read of the reader's unread threads of CORE-1 over `cards`, which draws nothing. */
function UnreadSetRead({ cards }: { readonly cards: readonly Conversation[] }): null {
  useUnreadSetRead("CORE-1", cards);
  return null;
}

// A first card whose read mark watches a newest write reads the reader's unread threads of the
// issue as it mounts. While the list's reads are out, that read starts as the mark would start it:
// for a person alone, once the page's sign-in check says so, and once however many readers share
// it. A card past the first ones holds its reads, so a replied thread there starts nothing.
test("the unread threads are read early where a first card's mark reads them, for a person", async () => {
  const view = page(() => []);
  const replies = spyOn(api, "listMyReplies").mockResolvedValue(NONE_UNREAD);
  const near = buildConversations({ asks: [], comments: [], handoffs: [], messages: [REPLIED] });
  const far = buildConversations({
    asks: [],
    comments: Array.from({ length: FIRST_CARDS }, (_, index) => comment(index)),
    handoffs: [],
    messages: [REPLIED],
  });
  try {
    await view.show(<UnreadSetRead cards={near} />);
    expect(replies, "no sign-in has said who reads").not.toHaveBeenCalled();

    await view.show(<UnreadSetRead cards={far} />);
    await act(async () => {
      view.client.setQueryData(whoAmIQuery().queryKey, {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
    });
    await tick(0);
    expect(replies, "the replied thread is past the first cards").not.toHaveBeenCalled();

    await view.show(
      <>
        <UnreadSetRead cards={near} />
        <UnreadSetRead cards={near} />
      </>
    );
    expect(replies.mock.calls).toEqual([[{ issue: "CORE-1", limit: 200 }]]);
  } finally {
    view.end();
    replies.mockRestore();
  }
});

// A message thread's read mark watches the newest write the thread shows, its newest reply; a
// thread with no reply shows no write, and its mark watches nothing.
test("a message thread's newest write is its newest reply, and a thread with no reply has none", () => {
  const later = message("message-3", "2026-09-19T00:02:00Z", "message-1");
  const [replied, alone] = buildConversations({
    asks: [],
    comments: [],
    handoffs: [],
    messages: [
      { message: REPLIED.message, replies: [REPLY, later] },
      { message: message("message-4", "2026-09-18T00:00:00Z"), replies: [] },
    ],
  });
  if (replied?.kind !== "message" || alone?.kind !== "message") {
    throw new Error("the two threads are not the Conversation's two message cards");
  }
  expect(messageThreadNewest(replied)?.id).toBe(later.id);
  expect(messageThreadNewest(alone)).toBeUndefined();
});
