/**
 * How a reply into a stored exchange is delivered: the mode its own attempts already used.
 *
 * One rule, read by every surface that answers a message a session was sent — the Agents page's
 * row, and the Inbox's reading pane, where a reply to an Agent row must behave exactly as one
 * sent from that row.
 */

import type {
  Agent,
  Message,
  MessageDelivery,
  MessageDeliveryMode,
  MessageThreadV2,
  MessageWithTrees,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { ReplyTarget } from "../conversation/composer-model";
import { deliveryMode, plainDelivery } from "../conversation/delivery";
import { buildIssuePath } from "../refs/page-routes";
import type { AgentReply } from "./AgentMessageComposer";

/** The most recent delivery attempt across a root message and every reply under it. */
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

/** The delivery a reply into a message thread inherits: the thread's `target`, in the mode of
 *  the most recent attempt of `messages` - the root, then its replies (`newestAttempt`) - or
 *  `steer` where none has one this dashboard knows. The conversation's thread and the outline's
 *  both read it here. */
export function inheritedDelivery(
  target: string,
  messages: readonly Pick<Message, "deliveries">[]
): { readonly delivery: MessageDeliveryMode; readonly target: string } {
  return { delivery: deliveryMode(newestAttempt(messages)?.delivery ?? "") ?? "steer", target };
}

/** The delivery a reply into this exchange inherits: the agent, in the mode of the exchange's
 *  most recent attempt across the root and every delivered reply. Where that is a Send the agent
 *  does not take, or there is none (a reply to the agent's own message), it is a Send where the
 *  agent takes it, else a BTW where it takes that, else its plain mode - an Aside to an agent
 *  that takes neither. */
export function exchangeDelivery(
  agent: Agent,
  read: MessageThreadV2
): NonNullable<ReplyTarget["thread"]> {
  const last = newestAttempt([read, ...(read.replies ?? [])]);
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

/** What a reply to `node` in `read`'s exchange is addressed as: the quoted message, the
 *  conversation it belongs to (an issue, or none), and the delivery above. */
export function agentReplyTo(
  agent: Agent,
  read: MessageThreadV2,
  node: MessageWithTrees
): AgentReply {
  return {
    issueKey: read.issue_key,
    target: {
      actor: node.author,
      excerpt: node.body,
      excerptTree: node.body_tree,
      id: node.id,
      parentKind: "message",
      thread: exchangeDelivery(agent, read),
      ...(node.issue_key === null
        ? {}
        : { to: buildIssuePath({ id: node.id, key: node.issue_key, kind: "message" }) }),
    },
  };
}
