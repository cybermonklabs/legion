import { expect, test } from "bun:test";
import { dirname, join } from "node:path";
import { settled } from "@legion/test-fixtures/wait";
import type { Transport } from "@nats-io/nats-core/internal";

const { WsTransport }: { WsTransport: new () => Transport } = await import(
  join(
    dirname(Bun.resolveSync("@nats-io/nats-core/package.json", import.meta.dir)),
    "lib/esm/ws_transport.js"
  )
);

const INFO = `INFO ${JSON.stringify({ server_id: "WS", version: "2.10.0", proto: 1, headers: true, max_payload: 1048576 })}\r\n`;

async function opened(): Promise<{
  transport: Transport;
  received: Uint8Array[];
  arrived: Promise<void>;
  stop(): void;
}> {
  const received: Uint8Array[] = [];
  const arrival = Promise.withResolvers<void>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: (request, self) => (self.upgrade(request) ? undefined : new Response("no upgrade")),
    websocket: {
      open: (socket) => void socket.send(new TextEncoder().encode(INFO)),
      message(_socket, data) {
        received.push(new Uint8Array(data as Buffer));
        arrival.resolve();
      },
    },
  });
  const transport = new WsTransport();
  await transport.connect(
    { src: `ws://127.0.0.1:${server.port}` } as never,
    { wssOnly: null } as never
  );
  return { transport, received, arrived: arrival.promise, stop: () => server.stop(true) };
}

test("a frame that is part of a larger buffer is sent alone", async () => {
  const { transport, received, arrived, stop } = await opened();
  try {
    transport.send(new Uint8Array([0, 1, 2, 3]).subarray(1, 3));
    await settled("the frame's arrival", arrived);
    expect(received).toEqual([new Uint8Array([1, 2])]);
  } finally {
    transport.discard();
    stop();
  }
});

test("a reader that waits for a frame ends when its transport is discarded", async () => {
  const { transport, stop } = await opened();
  try {
    const frames = transport[Symbol.asyncIterator]();
    await frames.next();
    const waiting = frames.next();
    transport.discard();
    expect(await settled("the reader's end", waiting)).toEqual({ done: true, value: undefined });
  } finally {
    stop();
  }
});
