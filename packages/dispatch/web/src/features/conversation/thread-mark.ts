import { type ThreadRead, useMarkThreadRead } from "../threads/useMarkThreadRead";
import type { MessageConversation } from "./conversation-model";

/** The newest write a message thread of the Conversation shows, which its read mark watches and
 *  the thread hands the mark's ref to (`useMessageThreadRead`, and `Thread` in
 *  `ConversationCards.tsx`): its newest reply, and none for a thread with no reply, whose mark then
 *  watches nothing. What reads the tab's cards ahead of its code (`ConversationTabReads`) reads a
 *  thread's mark by it too. */
export function messageThreadNewest(
  root: MessageConversation
): MessageConversation["replies"][number] | undefined {
  return root.replies.at(-1);
}

/**
 * The read mark of one message thread of the Conversation (`Thread` in `ConversationCards.tsx`):
 * the shared thread read mark (`useMarkThreadRead`) on the thread's newest reply
 * (`messageThreadNewest`), so the thread is read once that reply has been on screen, which reads
 * the issue's unread set. The thread and what reads the tab's reads ahead of its code
 * (`ConversationTabReads`) both take it from here, so the two make the same reads.
 */
export function useMessageThreadRead(issueKey: string, root: MessageConversation): ThreadRead {
  return useMarkThreadRead({
    enabled: true,
    newestShownAt: messageThreadNewest(root)?.created_at,
    owner: { issue: issueKey },
    threadId: root.root.id,
  });
}
