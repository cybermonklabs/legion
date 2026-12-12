/** The Agents page's reads beside the shell's: its Peek drawer lists the Inbox, whose rows read
 *  the subscribers of each issue and document they name, and the two reply threads it holds read
 *  their issue, its comments and its replies, and the Planner's exchanges with the reader. Each
 *  answer is what the workspace and the stress layer write (`e2e/workspace-texts.ts`,
 *  `e2e/layout-seed-texts.ts`); a time and a counter are the fixed run's, `minted`. */
import { sessionIds } from "../../../session-ids";
import { BROADCAST, DIRECT_MESSAGE } from "../../../workspace-texts";
import { agentMessages } from "../builders/agents";
import { issueComments } from "../builders/comments";
import { meReplies } from "../builders/inbox";
import { issueDetail, issueSubscribers } from "../builders/issues";
import type { AnswerBody } from "../contract";
import { defineGetEntry } from "../get-entry";
import { layoutStressState } from "../states/layout-stress";
import { type NonEmptyDisplayTree, type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import { issueRow } from "./layout-rule-issue-lists";
import {
  alice,
  at,
  each,
  FIXED,
  issueDocument,
  places,
  repliesRows,
  sessionAuthor,
  stress,
  trees,
  workspaceSession,
} from "./layout-stress";

// --- The Inbox rows' subscribers ------------------------------------------------------------

/** The Inbox's issues that nobody follows: the workspace's two and the stress layer's asks. */
const UNFOLLOWED = [
  "CORE-5",
  "CORE-6222",
  "CORE-6223",
  "CORE-6224",
  "CORE-6225",
  "CORE-6226",
  "CORE-6227",
  "CORE-6229",
  "OPS-1",
];

const subscribers = UNFOLLOWED.map((key) =>
  defineGetEntry(layoutStressState, {
    id: `layout-rule-subscribers-${key.toLowerCase()}`,
    answer: () => issueSubscribers(),
    compare: [{ kind: "length", pointer: "" }],
    path: `/api/v1/issues/${key}/subscribers`,
  })
);

// --- The two reply threads ------------------------------------------------------------------

/** An issue of the threads as `GET /api/v1/issues/{key}` answers it: its list row's fields, its
 *  one empty spec and the comments it holds. */
const detailAnswer = (ids: IdMap, key: string, comments: number, made: string) => {
  const row = issueRow(ids, key);
  const [project = "", number = ""] = key.split("-");
  return issueDetail({
    key,
    project,
    number: Number(number),
    title: row.title,
    status: row.status,
    rank: row.rank,
    advances_revision: row.advances_revision,
    created_at: row.created_at,
    updated_at: row.updated_at,
    primary_artifact_id: row.primary_artifact_id,
    last_seq: row.last_seq,
    comment_count: comments,
    artifacts: [issueDocument(row.primary_artifact_id, key, "spec", "spec.md", made, [[made, 0]])],
    referenced_by_count: 1,
  });
};

const details = (
  [
    ["CORE-3", 4, at("17:56:29.084993")],
    ["CORE-6221", 2, at("17:56:30.583811")],
  ] as const
).map(([key, comments, made]) =>
  defineGetEntry(layoutStressState, {
    id: `layout-rule-thread-issue-${key.toLowerCase()}`,
    answer: (ids) => detailAnswer(ids, key, comments, made),
    compare: [
      { kind: "value", pointer: "/key" },
      { kind: "value", pointer: "/title" },
      { kind: "value", pointer: "/status" },
      { kind: "value", pointer: "/needs" },
      { kind: "value", pointer: "/comment_count" },
      { kind: "length", pointer: "/artifacts" },
      { kind: "value", pointer: "/referenced_by_count" },
    ],
    minted: [
      "/created_at",
      "/updated_at",
      "/artifacts/0/created_at",
      "/artifacts/0/versions/0/created_at",
    ],
    path: `/api/v1/issues/${key}`,
  })
);

type Comment = Extract<
  AnswerBody<"/api/v1/issues/{key}/comments", "GET", 200>,
  readonly unknown[]
>[number] & { readonly body_tree: NonEmptyDisplayTree };

/** One comment of an issue's Conversation, by default the reader's with no mention. */
const comment = (
  row: Pick<Comment, "id" | "issue_key" | "author" | "created_at"> &
    Partial<Comment> & { readonly body: StubTreeName }
): Comment => {
  const { body, ...rest } = row;
  return {
    artifact_id: null,
    anchor: null,
    reply_to: null,
    answers: null,
    ask_id: null,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    suggestion: null,
    mentions: [],
    deliveries: [],
    reply_block: null,
    ...rest,
    ...textWithTree("body", body),
  };
};

/** The reader's mention of `session` and that session's reply to it. */
const mentionThread = (
  issue: string,
  mention: string,
  reply: string,
  session: { readonly session_id: string; readonly title: string },
  texts: { readonly mention: StubTreeName; readonly reply: StubTreeName },
  times: { readonly delivered: string; readonly mentioned: string; readonly replied: string }
): Comment[] => {
  const target = `session:${session.session_id}`;
  return [
    comment({
      id: mention,
      issue_key: issue,
      author: alice,
      body: texts.mention,
      created_at: times.mentioned,
      mentions: [{ target, delivery: "btw", session_id: session.session_id }],
      deliveries: [
        {
          comment_id: mention,
          target,
          attempt: 1,
          delivery: "btw",
          session_id: session.session_id,
          envelope_id: null,
          duplicate: false,
          state: "sent",
          error: null,
          resolve_error: null,
          reply_id: reply,
          created_at: times.delivered,
        },
      ],
    }),
    comment({
      id: reply,
      issue_key: issue,
      author: sessionAuthor(session),
      body: texts.reply,
      reply_to: mention,
      answers: mention,
      created_at: times.replied,
    }),
  ];
};

/** The broadcast-order issue's Conversation: the Reviewer's comment and the reader's thanks under
 *  it, then the reader's mention of the Tester and the Tester's reply. */
const workspaceCommentsAnswer = (ids: IdMap) =>
  issueComments([
    comment({
      id: ids.reviewingCommentCore3,
      issue_key: "CORE-3",
      author: sessionAuthor(workspaceSession(sessionIds.reviewer)),
      body: "layout-rule-review-comment",
      created_at: at("17:56:29.496641"),
    }),
    comment({
      id: ids.thanksCommentCore3,
      issue_key: "CORE-3",
      author: alice,
      body: "layout-rule-thanks-comment",
      reply_to: ids.reviewingCommentCore3,
      answers: ids.reviewingCommentCore3,
      created_at: at("17:56:29.5023"),
    }),
    ...mentionThread(
      "CORE-3",
      ids.mentionCommentCore3,
      ids.mentionReplyCore3,
      workspaceSession(sessionIds.tester),
      { mention: "layout-stress-tester-mention-subject", reply: "layout-rule-tester-reply" },
      {
        delivered: at("17:56:29.509754"),
        mentioned: at("17:56:29.510155"),
        replied: at("17:56:29.516246"),
      }
    ),
  ]);

/** The Answers issue's Conversation: the reader's mention of the stress layer's replying session,
 *  and its reply. */
const stressCommentsAnswer = (ids: IdMap) =>
  issueComments(
    mentionThread(
      "CORE-6221",
      ids.mentionCommentCore6221,
      ids.mentionReplyCore6221,
      stress(6),
      { mention: "layout-stress-mention-subject", reply: "layout-rule-mention-reply" },
      {
        delivered: at("17:56:30.800929"),
        mentioned: at("17:56:30.801277"),
        replied: at("17:56:30.807067"),
      }
    )
  );

const commentEntries = (
  [
    ["CORE-3", workspaceCommentsAnswer],
    ["CORE-6221", stressCommentsAnswer],
  ] as const
).map(([key, answer]) =>
  defineGetEntry(layoutStressState, {
    id: `layout-rule-thread-comments-${key.toLowerCase()}`,
    answer,
    compare: [
      { kind: "length", pointer: "" },
      ...each(answer(FIXED).body, "/*/id", "value"),
      ...each(answer(FIXED).body, "/*/author", "value"),
      ...each(answer(FIXED).body, "/*/reply_to", "value"),
      ...each(answer(FIXED).body, "/*/mentions", "value"),
      ...each(answer(FIXED).body, "/*/deliveries/*/reply_id", "value"),
      ...trees(answer(FIXED).body),
    ],
    minted: [
      ...places(answer(FIXED).body, "/*/created_at"),
      ...places(answer(FIXED).body, "/*/deliveries/*/created_at"),
    ],
    path: `/api/v1/issues/${key}/comments`,
  })
);

/** The reader's reply thread on one issue, as its Conversation reads it. */
const issueRepliesAnswer = (ids: IdMap, key: string) =>
  meReplies({
    rows: repliesRows(ids).filter((row) => row.issue?.key === key),
    total: 1,
    limit: 200,
    offset: 0,
    as_of: at("17:56:33.228546"),
  });

const issueReplies = ["CORE-3", "CORE-6221"].map((key) =>
  defineGetEntry(layoutStressState, {
    id: `layout-rule-thread-replies-${key.toLowerCase()}`,
    answer: (ids) => issueRepliesAnswer(ids, key),
    compare: [
      { kind: "length", pointer: "/rows" },
      ...each(issueRepliesAnswer(FIXED, key).body, "/rows/*/thread_id", "value"),
      ...each(issueRepliesAnswer(FIXED, key).body, "/rows/*/reply/id", "value"),
      ...each(issueRepliesAnswer(FIXED, key).body, "/rows/*/unread", "value"),
      ...trees(issueRepliesAnswer(FIXED, key).body),
    ],
    minted: [
      "/as_of",
      ...places(issueRepliesAnswer(FIXED, key).body, "/rows/*/read_through"),
      ...places(issueRepliesAnswer(FIXED, key).body, "/rows/*/reply/created_at"),
    ],
    path: "/api/v1/me/replies",
    query: { issue: key, limit: "200" },
  })
);

// --- The Planner's exchanges ----------------------------------------------------------------

/** The Planner's exchanges with the reader, newest first: its copy of the broadcast, then the
 *  direct message, each with its reply; the direct message's reply is still unread. */
const plannerAnswer = (ids: IdMap) => {
  const planner = workspaceSession(sessionIds.planner);
  const target = `session:${planner.session_id}`;
  const exchange = (input: {
    readonly id: string;
    readonly reply: string;
    readonly body: StubTreeName;
    readonly replyBody: StubTreeName;
    readonly delivery: "aside" | "steer";
    readonly broadcast: string | null;
    readonly envelope: string | null;
    readonly sent: string;
    readonly replied: string;
  }) => ({
    message: {
      id: input.id,
      issue_key: null,
      author: alice,
      ...textWithTree("body", input.body),
      target,
      in_reply_to: null,
      broadcast_id: input.broadcast,
      created_at: input.sent,
      edited_at: null,
      deleted_at: null,
      deleted_by: null,
      deliveries: [
        {
          message_id: input.id,
          attempt: 1,
          delivery: input.delivery,
          session_id: planner.session_id,
          envelope_id: input.envelope,
          duplicate: false,
          state: "sent" as const,
          error: null,
          reply_id: input.reply,
          created_at: input.sent,
          requested_by: alice,
          accepted_at: null,
          accepted_as: null,
        },
      ],
      reply_block: null,
    },
    replies: [
      {
        id: input.reply,
        issue_key: null,
        author: sessionAuthor(planner),
        ...textWithTree("body", input.replyBody),
        target,
        in_reply_to: input.id,
        broadcast_id: null,
        created_at: input.replied,
        edited_at: null,
        deleted_at: null,
        deleted_by: null,
        deliveries: [],
        reply_block: null,
      },
    ],
  });
  return agentMessages([
    exchange({
      id: ids.standDownMessage,
      reply: ids.standDownReply,
      body: "layout-stress-broadcast-subject",
      replyBody: "layout-rule-broadcast-reply",
      delivery: BROADCAST.delivery,
      broadcast: ids.broadcast,
      // The Planner's copy of the broadcast, the third recipient of `layout-rule-broadcasts.ts`,
      // keeps the envelope its send returned, since the seed replies only once every copy's send
      // has settled (`seedWorkspace`).
      envelope: "envelope-3",
      sent: at("17:56:29.53906"),
      replied: at("17:56:29.547203"),
    }),
    {
      ...exchange({
        id: ids.howFarMessage,
        reply: ids.howFarReply,
        body: "layout-stress-direct-message-subject",
        replyBody: "layout-rule-direct-message-reply",
        delivery: DIRECT_MESSAGE.delivery,
        broadcast: null,
        envelope: "envelope-2",
        sent: at("17:56:29.522199"),
        replied: at("17:56:29.53336"),
      }),
      unread: true,
    },
  ]);
};

const plannerMessages = defineGetEntry(layoutStressState, {
  id: "layout-rule-planner-messages",
  answer: plannerAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(plannerAnswer(FIXED).body, "/*/message/id", "value"),
    ...each(plannerAnswer(FIXED).body, "/*/message/broadcast_id", "value"),
    ...each(plannerAnswer(FIXED).body, "/*/message/deliveries/*/delivery", "value"),
    ...each(plannerAnswer(FIXED).body, "/*/message/deliveries/*/reply_id", "value"),
    ...each(plannerAnswer(FIXED).body, "/*/replies/*/id", "value"),
    ...each(plannerAnswer(FIXED).body, "/*/unread", "value"),
    ...trees(plannerAnswer(FIXED).body),
  ],
  minted: [
    ...places(plannerAnswer(FIXED).body, "/*/message/created_at"),
    ...places(plannerAnswer(FIXED).body, "/*/message/deliveries/*/created_at"),
    ...places(plannerAnswer(FIXED).body, "/*/message/deliveries/*/envelope_id"),
    ...places(plannerAnswer(FIXED).body, "/*/replies/*/created_at"),
  ],
  path: `/api/v1/agents/${sessionIds.planner}/messages`,
});

export const layoutRuleAgentsInventory: readonly InventoryEntry[] = [
  ...subscribers,
  ...details,
  ...commentEntries,
  ...issueReplies,
  plannerMessages,
];
