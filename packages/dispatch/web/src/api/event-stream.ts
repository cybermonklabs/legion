import { ApiError, api } from "./client";

export interface StreamEvent {
  readonly id?: string;
  readonly name: string;
  readonly data: string;
}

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
        return;
      }
      const width = buffer.startsWith("\r\n", breakAt) ? 2 : 1;
      line(buffer.slice(0, breakAt));
      buffer = buffer.slice(breakAt + width);
    }
  };
}

export async function readEventStream(
  path: string,
  onEvent: (event: StreamEvent) => void,
  signal: AbortSignal,
  lastEventId?: string,
  onOpenError?: (error: ApiError) => void
): Promise<"end" | "gone"> {
  const going = /^\/api\/v2\/going-requests\/[^/]+\/stream$/.test(path);
  let body: ReadableStream<Uint8Array> | null;
  try {
    const response = await (going
      ? api.eventStream(path, signal, lastEventId)
      : api.readStream(path, signal, lastEventId));
    body = response.body;
  } catch (error) {
    if (!signal.aborted && error instanceof ApiError) onOpenError?.(error);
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
