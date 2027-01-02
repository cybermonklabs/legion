import type { Actor } from "@legion/contracts";

import { type Endpoint, getEndpoint, named } from "../endpoint";
import { type ConversationRow, conversationSession, type DirectPost, type World } from "../world";
import { tree, unreadReplies } from "./threads";

export type { DirectPost } from "../world";

const PAGE_LIMIT = 50;
const CONVERSATION = "/api/v2/agents/{session_id}/comments";

type DirectPostAttempt = NonNullable<DirectPost["deliveries"]>[number];

export interface DirectPostInput {
  readonly answers?: string;
  readonly at: string;
  readonly attempts: readonly Partial<DirectPostAttempt>[];
  readonly author: Actor;
  readonly body: string;
  readonly id: string;
  readonly replyTo?: string;
  readonly session: string;
}

export function directPost(given: DirectPostInput): DirectPost {
  return {
    anchor: null,
    answers: given.answers ?? null,
    artifact_id: null,
    ask_id: null,
    author: given.author,
    body: given.body,
    body_tree: tree(given.body),
    broadcast_id: null,
    created_at: given.at,
    deleted_at: null,
    deleted_by: null,
    deliveries: given.attempts.map((attempt, index) => ({
      attempt: index + 1,
      comment_id: given.id,
      created_at: given.at,
      delivery: "steer",
      duplicate: false,
      envelope_id: null,
      error: null,
      reply_id: null,
      resolve_error: null,
      session_id: given.session,
      state: "sent",
      target: `session:${given.session}`,
      ...attempt,
    })),
    direct_session_id: given.session,
    edited_at: null,
    id: given.id,
    issue_key: null,
    mentions: [],
    reply_block: null,
    reply_to: given.replyTo ?? null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

export function agentConversation(
  rows: (world: World, session: string) => readonly ConversationRow[]
): Endpoint {
  const endpoint: Endpoint = getEndpoint(CONVERSATION, (world, ask) => {
    const items = rows(world, named(endpoint, ask).session_id ?? "");
    return {
      items: items.slice(0, PAGE_LIMIT),
      limit: PAGE_LIMIT,
      offset: 0,
      total: items.length,
    };
  });
  return endpoint;
}

export const worldConversations = agentConversation((world, session) =>
  world.conversations
    .filter((conversation) => conversationSession(conversation) === session)
    .map((conversation) => ({
      ...conversation.message,
      replies: [...conversation.replies],
      unread: unreadReplies(world, conversation).length > 0,
    }))
);
