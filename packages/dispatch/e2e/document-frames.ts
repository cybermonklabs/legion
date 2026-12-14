/** The framing of a document socket (`/ws/doc/`): what a frame a page or the server sends there
 *  carries, for a row or helper that reads those frames. It holds no policy on what a frame may
 *  change, and imports nothing that reaches `./psql`, since `e2e/visual-guard.ts` imports it and
 *  `e2e/visual.e2e.ts` requires that of what it imports. */

import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";

/** Hocuspocus's message type for a Yjs sync message, and y-protocols' sync subtypes. */
const SYNC_MESSAGE = 0;
export const SYNC_STEP_2 = 1;
export const SYNC_UPDATE = 2;

/** The sync message a document frame carries - its document, its y-protocols subtype and its
 *  update or state vector - or `undefined` for a frame of another message type (awareness,
 *  authentication). A frame is `<document name><message type><payload>` (Hocuspocus's framing, as
 *  `e2e/acceptance/socket-scope.ts` writes it). */
export function syncMessage(
  frame: Uint8Array
): { document: string; subtype: number; payload: Uint8Array } | undefined {
  const decoder = createDecoder(frame);
  const document = readVarString(decoder);
  if (readVarUint(decoder) !== SYNC_MESSAGE) return undefined;
  const subtype = readVarUint(decoder);
  return { document, payload: readVarUint8Array(decoder), subtype };
}
