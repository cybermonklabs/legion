import type { BrowserContext } from "@playwright/test";

export type ConversationChoice = "rule" | "today";

export async function keepTodaysConversation(
  context: BrowserContext,
  login: string
): Promise<void> {
  const key = JSON.stringify(`dispatch.conversation.page:${login.toLowerCase()}`);
  await context.addInitScript(`try { window.localStorage.setItem(${key}, "today"); } catch {}`);
}
