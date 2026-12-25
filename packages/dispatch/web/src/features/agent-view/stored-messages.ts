import type { MessageWithTrees } from "../../api/types";
import { shownReplies } from "../conversation/attempt-outcome";

export function storedMessages<Message extends MessageWithTrees>(
  stored: readonly { message: Message; replies?: readonly Message[] | null }[]
): Message[] {
  return stored.flatMap((read) => [read.message, ...shownReplies(read)]);
}
