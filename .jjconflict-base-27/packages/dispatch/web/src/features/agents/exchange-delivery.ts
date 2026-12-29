import type {
  AgentStateRow,
  Message,
  MessageDelivery,
  MessageRead,
  MessageWithTrees,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { ReplyTarget } from "../conversation/composer-model";
import { deliveryMode, plainDelivery } from "../conversation/delivery";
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
  agent: Pick<AgentStateRow, "capabilities" | "session_id">,
  read: MessageRead
): NonNullable<ReplyTarget["thread"]> {
  const last = newestAttempt([read.message, ...(read.replies ?? [])]);
  const capabilities = agent.capabilities ?? [];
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
  agent: Pick<AgentStateRow, "capabilities" | "session_id">,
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
