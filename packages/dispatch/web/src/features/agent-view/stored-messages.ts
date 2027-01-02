import type { MessageWithTrees } from "@legion/contracts";

export function storedMessages<Message extends MessageWithTrees>(
  stored: readonly { message: Message; replies?: readonly Message[] | null }[]
): Message[] {
  return stored.flatMap((read) => [read.message, ...(read.replies ?? [])]);
}
