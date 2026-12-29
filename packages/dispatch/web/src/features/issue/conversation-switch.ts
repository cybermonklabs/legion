const SWITCH = "conversation";

const TREE = "tree";

export function conversationIsTree(search: string): boolean {
  return new URLSearchParams(search).get(SWITCH) === TREE;
}

export function keptConversationSwitch(search: string): string {
  return conversationIsTree(search) ? `?${SWITCH}=${TREE}` : "";
}
