import { type ThreadRead, useMarkThreadRead } from "../threads/useMarkThreadRead";
import type { MessageConversation } from "./conversation-model";

/**
 * The read mark of one message thread of the Conversation (`Thread` in `ConversationTab.tsx`):
 * the shared thread read mark (`useMarkThreadRead`) on the thread's newest reply, so the thread
 * is read once that reply has been on screen, which reads the issue's unread set. The thread and
 * what reads the tab's reads ahead of its code (`ConversationTabReads`) both take it from here,
 * so the two make the same reads.
 */
export function useMessageThreadRead(issueKey: string, root: MessageConversation): ThreadRead {
  return useMarkThreadRead({
    enabled: true,
    newestShownAt: root.replies.at(-1)?.created_at,
    owner: { issue: issueKey },
    threadId: root.root.id,
  });
}
