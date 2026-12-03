export const DISPATCH_TURN_PREFIX = "dispatch:";

/** A stored message and a streamed turn that takes it over use the same key. */
export function dispatchId(messageId: string): string {
  return `${DISPATCH_TURN_PREFIX}${messageId}`;
}
