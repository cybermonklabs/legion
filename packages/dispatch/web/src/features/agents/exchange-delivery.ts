import type {
  AgentStateRow,
  Message,
  MessageDelivery,
  MessageRead,
  MessageWithTrees,
  MyReplyRow,
} from "@legion/contracts";
import { compareTimestamps } from "../../lib/timestamps";
import type { ReplyTarget } from "../conversation/composer-model";
import {
  deliveryCapabilities,
  deliveryMode,
  type JudgedRow,
  plainDelivery,
} from "../conversation/delivery";
import { buildIssuePath } from "../refs/page-routes";
import type { AgentReply } from "./AgentMessageComposer";

export function newestAttempt(
  items: readonly Pick<Message, "deliveries">[]
): MessageDelivery | undefined {
  let last: MessageDelivery | undefined;
  for (const attempt of items.flatMap((item) => item.deliveries ?? [])) {
    if (last === undefined || compareTimestamps(attempt.created_at, last.created_at) >= 0) {
      last = attempt;
    }
  }
  return last;
}

export function exchangeDelivery(
  agent: JudgedRow & Pick<AgentStateRow, "session_id">,
  read: MessageRead | undefined
): NonNullable<ReplyTarget["thread"]> {
  const last =
    read === undefined ? undefined : newestAttempt([read.message, ...(read.replies ?? [])]);
  const capabilities = deliveryCapabilities(agent);
  const canSteer = capabilities.includes("steer");
  const fallback = canSteer
    ? "steer"
    : capabilities.includes("btw")
      ? "btw"
      : plainDelivery([capabilities]);
  const lastMode = last === undefined ? undefined : deliveryMode(last.delivery);
  return {
    delivery: lastMode === undefined || (lastMode === "steer" && !canSteer) ? fallback : lastMode,
    target: `session:${agent.session_id}`,
  };
}

export function agentReplyTo(
  agent: JudgedRow & Pick<AgentStateRow, "session_id">,
  read: MessageRead,
  node: MessageWithTrees
): AgentReply {
  return {
    issueKey: read.message.issue_key,
    target: {
      actor: node.author,
      excerpt: node.body,
      excerptTree: node.body_tree,
      id: node.id,
      parentKind: "message",
      questionDocument: node.question_document,
      thread: exchangeDelivery(agent, read),
      ...(node.issue_key === null
        ? {}
        : { to: buildIssuePath({ id: node.id, key: node.issue_key, kind: "message" }) }),
    },
  };
}

export function unreadAgentReplyTo(
  agent: JudgedRow & Pick<AgentStateRow, "session_id">,
  reply: MyReplyRow["reply"]
): AgentReply {
  return {
    issueKey: null,
    target: {
      actor: reply.author,
      excerpt: reply.first_line,
      ...(reply.first_line_tree === undefined ? {} : { excerptTree: reply.first_line_tree }),
      id: reply.id,
      parentKind: "message",
      questionDocument: reply.question_document ?? null,
      thread: exchangeDelivery(agent, undefined),
    },
  };
}
