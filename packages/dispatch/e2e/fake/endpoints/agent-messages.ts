import type { Actor, MessageDelivery, MessageWithTrees } from "@legion/contracts";
import { type Endpoint, getEndpoint, named } from "../endpoint";
import { type AgentConversation, conversationSession, type World } from "../world";
import { tree } from "./threads";

export interface SessionMessageInput {
  readonly at: string;
  readonly attempts: readonly Partial<MessageDelivery>[];
  readonly author: Actor;
  readonly body: string;
  readonly id: string;
  readonly inReplyTo?: string | null;
  readonly session: string;
}

export function sessionMessage(given: SessionMessageInput): MessageWithTrees {
  return {
    author: given.author,
    body: given.body,
    body_tree: tree(given.body),
    broadcast_id: null,
    created_at: given.at,
    deleted_at: null,
    deleted_by: null,
    deliveries: given.attempts.map((attempt, index) => ({
      accepted_as: null,
      accepted_at: null,
      attempt: index + 1,
      created_at: given.at,
      delivery: "steer",
      duplicate: false,
      envelope_id: null,
      error: null,
      message_id: given.id,
      reply_id: null,
      requested_by: null,
      session_id: given.session,
      state: "sent",
      ...attempt,
    })),
    edited_at: null,
    id: given.id,
    in_reply_to: given.inReplyTo ?? null,
    issue_key: null,
    reply_block: null,
    target: `session:${given.session}`,
  };
}

export type ConversationRead = Pick<AgentConversation, "message" | "replies">;

export function agentConversation(reads: (world: World) => readonly ConversationRead[]): Endpoint {
  const endpoint: Endpoint = getEndpoint("/api/v1/agents/{session_id}/messages", (world, ask) => {
    const session = named(endpoint, ask).session_id;
    return reads(world)
      .filter((read) => conversationSession(read) === session)
      .map(({ message, replies }) => ({ message, replies: [...replies] }));
  });
  return endpoint;
}

export const worldConversations = agentConversation((world) => world.conversations);
