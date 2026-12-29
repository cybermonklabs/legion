import { conversationIsTree } from "../refs/page-routes";

export function keptConversationSwitch(search: string): string {
  return conversationIsTree(search) ? "?conversation=tree" : "";
}
