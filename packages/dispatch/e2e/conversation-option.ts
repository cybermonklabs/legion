import type { BrowserContext } from "@playwright/test";

export type ConversationChoice = "rule" | "today";

export async function keepTodaysConversation(
  context: BrowserContext,
  login: string
): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        window.localStorage.setItem(key, "today");
      } catch {}
    },
    { key: `dispatch.conversation.page:${login.toLowerCase()}` }
  );
}
