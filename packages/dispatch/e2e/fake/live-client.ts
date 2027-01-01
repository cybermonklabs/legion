/** A live socket client for the fake's tests, sending the `Origin` a page would. */

// Bun's WebSocket takes headers (`Bun.WebSocketOptions`); the DOM type this package compiles
// against declares no such constructor.
const SocketWithHeaders = WebSocket as unknown as new (
  url: string,
  options: Bun.WebSocketOptions
) => WebSocket;

export interface LiveClient {
  readonly frames: readonly Record<string, unknown>[];
  readonly opened: Promise<void>;
  send(frame: Record<string, unknown>): void;
  /** Resolves once `count` frames have arrived. */
  next(count: number): Promise<void>;
  close(): void;
}

export function openLive(url: string, origin: string): LiveClient {
  const socket = new SocketWithHeaders(url, { headers: { origin } });
  const frames: Record<string, unknown>[] = [];
  const waiting: { readonly count: number; readonly resolve: () => void }[] = [];
  const opened = Promise.withResolvers<void>();
  const failed = (reason: string) => {
    const error = new Error(`live socket ${url}: ${reason}`);
    opened.reject(error);
    for (const waiter of waiting.splice(0)) waiter.resolve();
  };
  socket.addEventListener("message", (event) => {
    frames.push(JSON.parse(String(event.data)) as Record<string, unknown>);
    for (const waiter of waiting) if (frames.length >= waiter.count) waiter.resolve();
  });
  socket.addEventListener("open", () => opened.resolve());
  socket.addEventListener("error", () => failed("failed"));
  socket.addEventListener("close", (event) => failed(`closed with ${event.code}`));
  return {
    close: () => socket.close(),
    frames,
    next(count) {
      if (frames.length >= count) return Promise.resolve();
      const arrived = Promise.withResolvers<void>();
      waiting.push({ count, resolve: arrived.resolve });
      return arrived.promise;
    },
    opened: opened.promise,
    send: (frame) => socket.send(JSON.stringify(frame)),
  };
}
