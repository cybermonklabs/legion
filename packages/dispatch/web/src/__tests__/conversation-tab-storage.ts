import { entryNames, pageStorage, removeEntry } from "../features/writes/tab-storage";

export function resetConversationTabStorage(): void {
  const storage = pageStorage();
  if (storage === undefined) return;
  for (const name of entryNames(storage, "dispatch.conversation.unconfirmed-parents."))
    removeEntry(storage, name);
}
