import { readAgentStreamImagePiece } from "@legion/contracts/agent-stream";
import { PICTURE_SHOWN_MAX_BYTES, type PictureType } from "@legion/contracts/dispatch-text-rules";

import { api } from "../../api/client";
import { sameRead } from "../../api/read-purpose";
import { dataAddress } from "../artifacts/data-address";

export async function readAgentStreamImage(
  sessionID: string,
  cursor: string,
  type: PictureType,
  signal: AbortSignal
): Promise<string> {
  const same = sameRead();
  const pieces: Uint8Array<ArrayBuffer>[] = [];
  const read = new Set<string>();
  let size = 0;
  let next: string | undefined = cursor;
  while (next !== undefined) {
    if (read.has(next)) throw new Error("An image's pieces name a cursor twice");
    read.add(next);
    const at = next;
    const piece = readAgentStreamImagePiece(
      await same(() => api.getAgentStreamHistory(sessionID, at, signal)),
      sessionID
    );
    if (piece === undefined) throw new Error("Invalid agent image piece");
    const bytes = Uint8Array.from(atob(piece.image.data), (char) => char.charCodeAt(0));
    size += bytes.length;
    if (size > PICTURE_SHOWN_MAX_BYTES) throw new Error("An image past its shown size");
    pieces.push(bytes);
    next = piece.image.next;
  }
  return dataAddress(new Blob(pieces), type);
}
