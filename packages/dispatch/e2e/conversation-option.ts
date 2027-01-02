import type { BrowserContext } from "@playwright/test";

export type ConversationChoice = "rule" | "today";

let rowsChoice: ConversationChoice = "today";

export function rowsConversation(): ConversationChoice {
  return rowsChoice;
}

export function setRowsConversation(choice: ConversationChoice): void {
  rowsChoice = choice;
}

export async function keepTodaysConversation(
  context: BrowserContext,
  login: string
): Promise<void> {
  const key = JSON.stringify(`dispatch.conversation.page:${login.toLowerCase()}`);
  await context.addInitScript(`try { window.localStorage.setItem(${key}, "today"); } catch {}`);
}
