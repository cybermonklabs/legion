import type { Actor, MessageDelivery, MessageWithTrees } from "../../../web/src/api/types";
import { type Endpoint, getEndpoint } from "../endpoint";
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

export type ConversationRead = {
  readonly message: MessageWithTrees;
  readonly replies: readonly MessageWithTrees[];
};

export function agentConversation(reads: () => readonly ConversationRead[]): Endpoint {
  return getEndpoint("/api/v1/agents/{session_id}/messages", () =>
    reads().map(({ message, replies }) => ({ message, replies: [...replies] }))
  );
}
