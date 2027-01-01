export function conversationTreeKey(issueKey: string): readonly unknown[] {
  return ["conversation-tree", issueKey];
}
