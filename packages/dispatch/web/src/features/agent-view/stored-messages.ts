import type { MessageWithTrees } from "../../api/types";

export function storedMessages<Message extends MessageWithTrees>(
  stored: readonly { message: Message; replies?: readonly Message[] | null }[]
): Message[] {
  return stored.flatMap((read) => [read.message, ...(read.replies ?? [])]);
}
