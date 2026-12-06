import type { AgentMessageV2, Message } from "../../api/types";

/** One conversation as a session's list answers it (`GET /api/v2/agents/{session_id}/messages`,
 *  `api.listAgentMessages`): the root message's own fields, flat, with its replies beside them,
 *  and whether the server held it unread when the list was read. */
export function exchangeOf(
  root: Message & Pick<AgentMessageV2, "body_tree">,
  replies: Message[] = [],
  unread = false
): AgentMessageV2 {
  return { ...root, replies, unread };
}
