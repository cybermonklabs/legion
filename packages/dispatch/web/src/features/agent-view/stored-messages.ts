import type { MessageWithTrees } from "../../api/types";

/** Every message of a session's stored thread reads, flat: each root and the replies under it,
 *  in the order the reads hold them. A read from a Dispatch that answers no replies carries
 *  none, which is its root alone. */
export function storedMessages<Message extends MessageWithTrees>(
  stored: readonly { message: Message; replies?: readonly Message[] | null }[]
): Message[] {
  return stored.flatMap((read) => [read.message, ...(read.replies ?? [])]);
}
