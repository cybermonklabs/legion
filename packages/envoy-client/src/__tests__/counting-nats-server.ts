import { createServer, type Socket } from "node:net";

export interface CountingNatsServer {
  readonly url: string;
  connections(): number;
  published(): number;
  pause(): void;
  read(): void;
  dropAll(): void;
  stop(): void;
}

/** A NATS server that counts the messages published to it, and can stop reading. */
export async function startCountingNats(): Promise<CountingNatsServer> {
  let connections = 0;
  let published = 0;
  let paused = false;
  const open = new Set<Socket>();
  const server = createServer((socket) => {
    connections += 1;
    open.add(socket);
    let buffered = Buffer.alloc(0);
    let payload = 0;
    socket.write(
      `INFO ${JSON.stringify({ server_id: "COUNT", version: "2.10.0", proto: 1, headers: true, max_payload: 1048576 })}\r\n`
    );
    socket.on("data", (data) => {
      buffered = Buffer.concat([buffered, Buffer.from(data)]);
      for (;;) {
        if (payload > 0) {
          if (buffered.length < payload) return;
          buffered = buffered.subarray(payload);
          payload = 0;
          published += 1;
        }
        const end = buffered.indexOf("\r\n");
        if (end === -1) return;
        const line = buffered.subarray(0, end).toString();
        buffered = buffered.subarray(end + 2);
        if (line === "PING") socket.write("PONG\r\n");
        if (line.startsWith("PUB ")) payload = Number(line.split(" ").at(-1)) + 2;
      }
    });
    socket.on("error", () => {});
    socket.on("close", () => open.delete(socket));
  });
  await new Promise<void>((listening) => server.listen(0, "127.0.0.1", listening));
  const address = server.address();
  if (address === null || typeof address === "string") throw new Error("the server has no port");
  return {
    url: `nats://127.0.0.1:${address.port}`,
    connections: () => connections,
    published: () => published,
    pause: () => {
      paused = true;
      for (const socket of open) socket.pause();
    },
    read: () => {
      if (paused) for (const socket of open) socket.resume();
      paused = false;
    },
    dropAll: () => {
      for (const socket of open) socket.destroy();
    },
    stop: () => {
      for (const socket of open) socket.destroy();
      server.close();
    },
  };
}
