/**
 * The page's one reader of a `text/event-stream` body, as the HTML standard frames one: lines
 * ending in LF, CR or CRLF, each `field: value` (one space after the colon dropped, a line starting
 * `:` a comment), and a blank line dispatching the event the lines before it built. `data:` lines
 * join with a newline; `id:` sets the id every later event carries until another replaces it; an
 * event with no `event:` field is named `message`. The page reads Dispatch's streams through it
 * rather than through `EventSource`, which sends no header of the page's own and cannot be aborted
 * as one request of the client.
 */

import { ApiError, api } from "./client";

/** One event of a stream. */
export interface StreamEvent {
  readonly id?: string;
  readonly name: string;
  readonly data: string;
}

/**
 * A decoder fed the stream's text piece by piece, in whatever pieces the network delivers: a
 * line split across two pieces, and an event across many, is dispatched once its blank line
 * arrives. A CR ending one piece is held until the next shows whether an LF follows it, so a CRLF
 * split across two pieces is one line break and not two; `done` says no piece follows, which
 * makes a CR held at the very end the line break it was.
 */
export function eventStreamDecoder(
  onEvent: (event: StreamEvent) => void
): (text: string, done?: boolean) => void {
  let buffer = "";
  let id: string | undefined;
  let name = "";
  let data: string[] = [];
  const line = (text: string) => {
    if (text === "") {
      if (data.length > 0) {
        const event = { data: data.join("\n"), name: name === "" ? "message" : name };
        onEvent(id === undefined ? event : { ...event, id });
      }
      name = "";
      data = [];
      return;
    }
    if (text.startsWith(":")) {
      return;
    }
    const colon = text.indexOf(":");
    const field = colon === -1 ? text : text.slice(0, colon);
    const raw = colon === -1 ? "" : text.slice(colon + 1);
    const value = raw.startsWith(" ") ? raw.slice(1) : raw;
    if (field === "data") {
      data.push(value);
    } else if (field === "event") {
      name = value;
    } else if (field === "id" && !value.includes("\0")) {
      id = value;
    }
  };
  return (text, done = false) => {
    buffer += text;
    for (;;) {
      const breakAt = buffer.search(/[\r\n]/);
      if (breakAt === -1) {
        return;
      }
      if (buffer[breakAt] === "\r" && breakAt === buffer.length - 1 && !done) {
        // A CR at the very end of what has arrived: the next piece says whether it is a CRLF.
        return;
      }
      const width = buffer.startsWith("\r\n", breakAt) ? 2 : 1;
      line(buffer.slice(0, breakAt));
      buffer = buffer.slice(breakAt + width);
    }
  };
}

/**
 * Hands each frame to `onEvent` as its blank line arrives, resuming after `lastEventId` if given.
 * A Going answer reports `"end"` at a clean body close (the caller checks for a terminal frame
 * and can reopen). A 404 or a network error while reading its body reports `"gone"`; other
 * refusals and aborts reject. A model draft reports `"end"` only at its explicit `end` frame and
 * `"gone"` for a refusal, a premature body close or failure, or an abort. In either case an
 * `onEvent` throw rejects, and a body left open is cancelled.
 */
export async function readEventStream(
  path: string,
  onEvent: (event: StreamEvent) => void,
  signal: AbortSignal,
  lastEventId?: string
): Promise<"end" | "gone"> {
  const going = /^\/api\/v2\/going-requests\/[^/]+\/stream$/.test(path);
  let body: ReadableStream<Uint8Array> | null;
  try {
    const response = await (going
      ? api.eventStream(path, signal, lastEventId)
      : api.readStream(path, signal, lastEventId));
    body = response.body;
  } catch (error) {
    if (!going || (error instanceof ApiError && error.status === 404)) return "gone";
    throw error;
  }
  if (signal.aborted) {
    await body?.cancel().catch(() => undefined);
    if (going) signal.throwIfAborted();
    return "gone";
  }
  if (body === null) return going ? "end" : "gone";
  const reader = body.getReader();
  const text = new TextDecoder();
  let draftEnded = false;
  let finished = false;
  const decode = eventStreamDecoder((event) => {
    if (draftEnded || signal.aborted) return;
    onEvent(event);
    draftEnded = !going && event.name === "end";
  });
  const stop = () => {
    void reader.cancel().catch(() => undefined);
  };
  signal.addEventListener("abort", stop, { once: true });
  try {
    while (!draftEnded && !signal.aborted) {
      let piece: { done: true } | { done: false; value: Uint8Array };
      try {
        piece = await reader.read();
      } catch (error) {
        if (going) {
          signal.throwIfAborted();
          if (!(error instanceof TypeError)) throw error;
        }
        return "gone";
      }
      if (signal.aborted) break;
      if (piece.done) {
        finished = true;
        decode(text.decode(), true);
        break;
      }
      decode(text.decode(piece.value, { stream: true }));
    }
    if (going) signal.throwIfAborted();
    return draftEnded || (going && finished) ? "end" : "gone";
  } finally {
    signal.removeEventListener("abort", stop);
    if (!finished && !signal.aborted) {
      await reader.cancel().catch(() => undefined);
    }
    reader.releaseLock();
  }
}
