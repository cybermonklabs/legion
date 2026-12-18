import { readAgentStreamHistoryPage } from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES,
  type AgentStreamImage,
  readAgentStreamImagePiece,
} from "@legion/contracts/agent-stream-tools";

import { api } from "../../api/client";

/** One page of a session's history: its frames as sent, oldest first, and the cursor of the
 *  page before it. */
export interface AgentHistoryPage {
  readonly frames: readonly unknown[];
  readonly earlier: string | undefined;
}

/** The history page the session answers for `cursor`: one of its own turns, or of a subagent's
 *  rows for a cursor its entry (`AgentStreamSubagent.transcript`) or an earlier page gave, which
 *  the session reads from its runtime's record of the child and Dispatch keeps none of. It refuses
 *  an answer of another shape, of another session, and an image's piece. */
export async function readAgentHistoryPage(
  sessionID: string,
  cursor: string,
  signal: AbortSignal
): Promise<AgentHistoryPage> {
  const page = readAgentStreamHistoryPage(
    await api.getAgentStreamHistory(sessionID, cursor, signal),
    sessionID
  );
  if (page === undefined) throw new Error("Invalid agent history page");
  return { earlier: page.earlier, frames: page.frames };
}

function base64Bytes(data: string): Uint8Array<ArrayBuffer> {
  const binary = atob(data);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) bytes[index] = binary.charCodeAt(index);
  return bytes;
}

/**
 * The bytes of an image a message or a result holds, joined from the pieces the session answers
 * on the history request for the image's cursor, each naming the cursor of the next. The bytes
 * stay off the stream, so this is the one read of them. It refuses a piece of another session or
 * shape, a cursor given twice, and bytes past what the view shows.
 */
export async function readAgentStreamImage(
  sessionID: string,
  image: AgentStreamImage,
  signal: AbortSignal
): Promise<Blob> {
  const pieces: Uint8Array<ArrayBuffer>[] = [];
  const read = new Set<string>();
  let size = 0;
  let cursor: string | undefined = image.cursor;
  while (cursor !== undefined) {
    if (read.has(cursor)) throw new Error("An image's pieces name a cursor twice");
    read.add(cursor);
    const piece = readAgentStreamImagePiece(
      await api.getAgentStreamHistory(sessionID, cursor, signal),
      sessionID
    );
    if (piece === undefined) throw new Error("Invalid agent image piece");
    const bytes = base64Bytes(piece.image.data);
    size += bytes.length;
    if (size > AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES) throw new Error("An image past its shown size");
    pieces.push(bytes);
    cursor = piece.image.next;
  }
  return new Blob(pieces, { type: image.mimeType });
}
