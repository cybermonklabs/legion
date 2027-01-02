export const HISTORY_PATH = "/command-bar";

export const HISTORY_LABEL = "History";

export const HISTORY_TITLE = "Command bar";

export const HISTORY_LEAD = "Your conversations with the command bar. Only you see them.";

export const HISTORY_KEPT = "Kept for 7 days after its last turn.";

export const HISTORY_EMPTY = "You have asked the command bar nothing in the last 7 days.";

export const HISTORY_NOT_LOADED = "Couldn't load your command-bar conversations.";

export const CONVERSATION_NOT_LOADED = "Couldn't load this conversation.";

export const CONVERSATION_GONE =
  "Dispatch cannot show this. The conversation had no new turn for 7 days, or it used something that you can no longer open.";

export function conversationPath(id: string): string {
  return `${HISTORY_PATH}/${encodeURIComponent(id)}`;
}
