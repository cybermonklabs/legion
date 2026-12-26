import {
  type AgentStreamHistoryPageRead,
  readAgentStreamHistoryPage,
} from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES,
  readAgentStreamImagePiece,
} from "@legion/contracts/agent-stream-tools";
import type { PictureType } from "@legion/contracts/dispatch-text-rules";

import { api } from "../../api/client";

export async function readAgentHistoryPage(
  sessionID: string,
  cursor: string,
  signal: AbortSignal
): Promise<AgentStreamHistoryPageRead> {
  const page = readAgentStreamHistoryPage(
    await api.getAgentStreamHistory(sessionID, cursor, signal),
    sessionID
  );
  if (page === undefined) throw new Error("Invalid agent history page");
  return page;
}

function base64Bytes(data: string): Uint8Array<ArrayBuffer> {
  const binary = atob(data);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) bytes[index] = binary.charCodeAt(index);
  return bytes;
}

export async function readAgentStreamImage(
  sessionID: string,
  cursor: string,
  type: PictureType,
  signal: AbortSignal
): Promise<Blob> {
  const pieces: Uint8Array<ArrayBuffer>[] = [];
  const read = new Set<string>();
  let size = 0;
  let next: string | undefined = cursor;
  while (next !== undefined) {
    if (read.has(next)) throw new Error("An image's pieces name a cursor twice");
    read.add(next);
    const piece = readAgentStreamImagePiece(
      await api.getAgentStreamHistory(sessionID, next, signal),
      sessionID
    );
    if (piece === undefined) throw new Error("Invalid agent image piece");
    const bytes = base64Bytes(piece.image.data);
    size += bytes.length;
    if (size > AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES) throw new Error("An image past its shown size");
    pieces.push(bytes);
    next = piece.image.next;
  }
  return new Blob(pieces, { type });
}
