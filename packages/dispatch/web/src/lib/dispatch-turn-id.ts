export const DISPATCH_TURN_PREFIX = "dispatch:";
const STREAM_ID_PREFIX = "stream:";
const SEND_ROW_PREFIX = "send:";

export function dispatchId(messageId: string): string {
  return `${DISPATCH_TURN_PREFIX}${messageId}`;
}

export function sendRowId(rowKey: string): string {
  return `${SEND_ROW_PREFIX}${rowKey}`;
}

export function rowKeyFromSendId(id: string | undefined): string | undefined {
  return id?.startsWith(SEND_ROW_PREFIX) ? id.slice(SEND_ROW_PREFIX.length) : undefined;
}

export function streamId(rawId: string): string {
  const reserved =
    rawId.startsWith(DISPATCH_TURN_PREFIX) ||
    rawId.startsWith(STREAM_ID_PREFIX) ||
    rowKeyFromSendId(rawId) !== undefined;
  return reserved ? `${STREAM_ID_PREFIX}${rawId}` : rawId;
}
