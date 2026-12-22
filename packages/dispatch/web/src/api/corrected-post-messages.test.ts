import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { agentRow, movedMessage } from "../__tests__/comment-fixture";
import { correction, DELETION, EDITED_AT } from "../__tests__/correction-feed";
import { messageCorrectionFields } from "../__tests__/message-fixture";
import { markCorrectedPost } from "./corrected-post";
import type { CommentWithTrees, MessageWithTrees } from "./types";

// R2 and R3 of dispatch://INFRA-1523, and the architect's ruling 4 of 2026-11-19 22:21Z: a read a
// correction refreshes keeps its answer when the refetch fails, so the feed writes the correction's
// own facts into every copy of the post a surface draws with no error of its own
// (`markCorrectedPost`). A message is the comment with its id, which a stored `message.*` event, or
// one a process of the build before appends, corrects. The new issue page draws the issue's
// messages from its comments, `["comments", key]` (`useIssueTree.ts`), as the margin's pinned card
// does (`useMarginItems.ts`), and shows no error when that read fails, so after a failed refetch its
// row of a deleted message gives the message's old words, and of an edited one no edited mark. The
// message's own read, which a reference to it makes (`["comment", id]`, `reference-target.ts`), is
// written, which is the control: the rows below fail on the issue's own list alone.

const MESSAGE = "3d4e5f6a-7b8c-4d9e-8f1a-2b3c4d5e6f7a";
const OLD_WORDS = "Ship on Friday.";

const message: MessageWithTrees = {
  author: { id: "alice", kind: "user" },
  body: OLD_WORDS,
  broadcast_id: null,
  created_at: "2026-09-10T00:00:00Z",
  deliveries: [],
  id: MESSAGE,
  in_reply_to: null,
  issue_key: "CORE-1",
  reply_block: null,
  target: null,
  ...messageCorrectionFields(),
};

const LIST = ["comments", "CORE-1"];
const READ = ["comment", MESSAGE];

/** A page's cache holding the message in the issue's comments and in its own read. */
function cached(): QueryClient {
  const client = new QueryClient();
  client.setQueryData(LIST, [movedMessage(message)]);
  client.setQueryData(READ, { comment: movedMessage(message), replies: [] });
  return client;
}

/** The marks of the message's copy under `key`: the first post of a list, or a read's comment. */
function messageIn(client: QueryClient, key: readonly unknown[]) {
  const answer = client.getQueryData<
    readonly CommentWithTrees[] | { readonly comment: CommentWithTrees }
  >(key);
  const post = answer === undefined ? undefined : "comment" in answer ? answer.comment : answer[0];
  const { body, deleted_at, edited_at } = post ?? {};
  return { body, deleted_at, edited_at };
}

test("a message's delete writes its mark into the issue's comments, as into its own read", () => {
  const client = cached();
  markCorrectedPost(client, correction("message", MESSAGE, false));
  expect({ list: messageIn(client, LIST), read: messageIn(client, READ) }).toEqual({
    list: { body: "", deleted_at: DELETION.deleted_at, edited_at: null },
    read: { body: "", deleted_at: DELETION.deleted_at, edited_at: null },
  });
});

test("a message's edit writes its time into the issue's comments, as into its own read", () => {
  const client = cached();
  markCorrectedPost(client, correction("message", MESSAGE, true));
  expect({ list: messageIn(client, LIST), read: messageIn(client, READ) }).toEqual({
    list: { body: OLD_WORDS, deleted_at: null, edited_at: EDITED_AT },
    read: { body: OLD_WORDS, deleted_at: null, edited_at: EDITED_AT },
  });
});

// The Agents page's reply composer quotes the post it answers from `["agents", session,
// "comments"]` (`AgentsPage.tsx`, `replyParentOf`), and stays open with that quote when the
// conversation's refetch fails. An issue message to a session is listed there as the comment with
// its id, so its delete must mark that copy too.
const AGENT = ["agents", "019a1c01-0d7b-7a2a-8e93-000000000a01", "comments"];

test("a message's delete writes its mark into the Agents page's copy of the session's conversations", () => {
  const client = cached();
  client.setQueryData(AGENT, [agentRow({ message, replies: [] })]);
  markCorrectedPost(client, correction("message", MESSAGE, false));
  expect({ agent: messageIn(client, AGENT), read: messageIn(client, READ) }).toEqual({
    agent: { body: "", deleted_at: DELETION.deleted_at, edited_at: null },
    read: { body: "", deleted_at: DELETION.deleted_at, edited_at: null },
  });
});
