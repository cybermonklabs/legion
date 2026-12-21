import { ApiError, api } from "./client";

/**
 * The page's one reader of a `text/event-stream` body, as the HTML standard frames one: lines
 * ending in LF, CR or CRLF, each `field: value` (one space after the colon dropped, a line
 * starting `:` a comment), and a blank line dispatching the event the lines before it built.
 * `data:` lines join with a newline; `id:` sets the id every later event carries until another
 * replaces it; an event with no `event:` field is named `message`. The page reads Dispatch's
 * streams through it rather than through `EventSource`, which sends no header of the page's own
 * and cannot be aborted as one request of the client.
 */

/** One event of a stream: its id, the newest `id:` before it; its name; and its data. */
export interface StreamEvent {
  readonly id: string | undefined;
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
        onEvent({ data: data.join("\n"), id, name: name === "" ? "message" : name });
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
 * Reads the stream at `path` (`api.eventStream`, with the headers every read carries), from the
 * event after `lastEventId` where one is given, handing each event to `onEvent` as its blank line
 * arrives. Resolves `"end"` once the body ends, and `"gone"` where Dispatch no longer serves the
 * stream (404, unless `throwNotFound` is set) or the body drops before its end. `onOpen` runs
 * after Dispatch answers successfully, before any events. Other refusals and callback errors
 * are thrown. `signal` stops the read: it rejects with the abort, and no event after it is handed
 * on. A body left before its end - aborted, dropped or thrown out of - is cancelled, so its
 * connection closes rather than staying open behind the next.
 */
export async function readEventStream(
  path: string,
  onEvent: (event: StreamEvent) => void,
  signal: AbortSignal,
  lastEventId?: string,
  options?: { readonly onOpen?: () => void; readonly throwNotFound?: boolean }
): Promise<"end" | "gone"> {
  let response: Response;
  try {
    response = await api.eventStream(path, signal, lastEventId);
  } catch (error) {
    if (error instanceof ApiError && error.status === 404 && !options?.throwNotFound) return "gone";
    throw error;
  }
  if (response.body === null) {
    signal.throwIfAborted();
    options?.onOpen?.();
    return "end";
  }
  const reader = response.body.getReader();
  const text = new TextDecoder();
  const decode = eventStreamDecoder((event) => {
    if (!signal.aborted) onEvent(event);
  });
  const abort = () => {
    reader.cancel().catch(() => undefined);
  };
  signal.addEventListener("abort", abort, { once: true });
  let ended = false;
  try {
    signal.throwIfAborted();
    options?.onOpen?.();
    for (;;) {
      const piece = await reader.read().catch((error: unknown) => {
        signal.throwIfAborted();
        if (error instanceof TypeError) return "gone" as const;
        throw error;
      });
      signal.throwIfAborted();
      if (piece === "gone") return "gone";
      if (piece.done) {
        ended = true;
        decode(text.decode(), true);
        return "end";
      }
      decode(text.decode(piece.value, { stream: true }));
    }
  } finally {
    signal.removeEventListener("abort", abort);
    if (!ended) {
      await reader.cancel().catch(() => undefined);
    }
    reader.releaseLock();
  }
}
