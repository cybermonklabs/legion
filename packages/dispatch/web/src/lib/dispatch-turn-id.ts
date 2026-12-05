export const DISPATCH_TURN_PREFIX = "dispatch:";
const STREAM_ID_PREFIX = "stream:";

/** A stored message and a streamed turn that takes it over use the same key. */
export function dispatchId(messageId: string): string {
  return `${DISPATCH_TURN_PREFIX}${messageId}`;
}

/** Escape both prefixes so rendered stream IDs stay distinct from stored IDs and each other. */
export function streamId(rawId: string): string {
  return rawId.startsWith(DISPATCH_TURN_PREFIX) || rawId.startsWith(STREAM_ID_PREFIX)
    ? `${STREAM_ID_PREFIX}${rawId}`
    : rawId;
}
