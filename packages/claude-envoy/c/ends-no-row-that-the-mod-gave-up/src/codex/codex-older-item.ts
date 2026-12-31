import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover"
import { type CodexInboxItem, itemIdentity } from "./codex-inbox"

/** What an item of a release that saved no identity says of its message. */
export function olderIdentity(
  item: CodexInboxItem,
  sessionId: string,
): HandledIdentity | undefined {
  const { content, dispatchMessageId, eventId } = item
  if (eventId === undefined || itemIdentity(item) !== undefined) return undefined
  return dispatchMessageId === undefined
    ? identityFromCard({ sessionId, journalId: sessionId }, content)
    : { sessionId, source: "dispatch", eventId }
}
