/**
 * The threads whose check-in the reader turned on in this page and whose question they have not
 * seen yet. The check-in's menu opens its question once it draws (`takeTurnedOn`), so the reader
 * sees the words the agent gets, as Dispatch stored them, and can change them there.
 */
const turnedOn = new Set<string>();

export function markTurnedOn(threadId: string): void {
  turnedOn.add(threadId);
}

/** Whether the reader turned on the check-in of `threadId` here and its question has not opened
 *  yet; it answers true once. */
export function takeTurnedOn(threadId: string): boolean {
  return turnedOn.delete(threadId);
}
