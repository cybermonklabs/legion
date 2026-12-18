/**
 * The page's one reader of a `text/event-stream` body, as the HTML standard frames one: lines
 * ending in LF, CR or CRLF, each `field: value` (one space after the colon dropped, a line starting
 * `:` a comment), and a blank line dispatching the event the lines before it built. `data:` lines
 * join with a newline; `id:` sets the id every later event carries until another replaces it; an
 * event with no `event:` field is named `message`. The page reads Dispatch's streams through it
 * rather than through `EventSource`, which sends no header of the page's own and cannot be aborted
 * as one request of the client.
 */

import { api } from "./client";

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
 * Reads the stream at `path` (`api.readStream`, with `lastEventId` as `Last-Event-ID` where
 * given), handing each event to `onEvent` as its blank line arrives. Resolves `"end"` once an
 * event named `end` has reached `onEvent`, and `"gone"` where the stream is not there or not
 * whole: a 404 (a build with no such route) or any other refusal, a connection that failed, a
 * body that ends or fails before its `end` event, or an abort of `signal`, after which no event
 * reaches `onEvent`. The caller then reads the state the stream was showing. An `onEvent` that
 * throws rejects with its throw. A body left before its end is cancelled, so its connection
 * closes rather than staying open behind the next.
 */
export async function readEventStream(
  path: string,
  onEvent: (event: StreamEvent) => void,
  signal: AbortSignal,
  lastEventId?: string
): Promise<"end" | "gone"> {
  let body: ReadableStream<Uint8Array> | null;
  try {
    body = (await api.readStream(path, signal, lastEventId)).body;
  } catch {
    return "gone";
  }
  if (body === null || signal.aborted) {
    await body?.cancel().catch(() => undefined);
    return "gone";
  }
  const reader = body.getReader();
  const text = new TextDecoder();
  let ended = false;
  let finished = false;
  const decode = eventStreamDecoder((event) => {
    if (ended || signal.aborted) return;
    onEvent(event);
    ended = event.name === "end";
  });
  const stop = () => {
    void reader.cancel().catch(() => undefined);
  };
  signal.addEventListener("abort", stop, { once: true });
  try {
    while (!ended && !signal.aborted) {
      // A body that fails is a stream that went.
      const piece = await reader.read().catch(() => undefined);
      if (piece === undefined) {
        finished = true;
        return "gone";
      }
      if (piece.done) {
        finished = true;
        decode(text.decode(), true);
        break;
      }
      decode(text.decode(piece.value, { stream: true }));
    }
    return ended ? "end" : "gone";
  } finally {
    signal.removeEventListener("abort", stop);
    if (!finished && !signal.aborted) {
      await reader.cancel().catch(() => undefined);
    }
    reader.releaseLock();
  }
}
