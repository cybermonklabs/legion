import { createConnection, createServer, type Socket } from "node:net";

export interface ProxiedConnection {
  readonly acceptedAt: number;
  // The client socket's own port: a client's report of a dial names the socket it used by it.
  readonly peerPort: number | undefined;
  readonly subscribedAt: number | undefined;
  readonly closedAt: number | undefined;
  readonly closed: Promise<void>;
}

export interface StallProxy {
  readonly url: string;
  readonly connections: readonly ProxiedConnection[];
  freeze(): number;
  stallNext(count: number): void;
  close(): Promise<void>;
}

export async function startStallProxy(upstream: string): Promise<StallProxy> {
  const separator = upstream.lastIndexOf(":");
  const host = upstream.slice(0, separator);
  const port = Number(upstream.slice(separator + 1));
  const connections: ProxiedConnection[] = [];
  const open: { frozen: boolean; client: Socket; target: Socket }[] = [];
  const sockets = new Set<Socket>();
  let stalls = 0;

  const track = (socket: Socket): Socket => {
    sockets.add(socket);
    socket.on("error", () => undefined);
    socket.on("close", () => sockets.delete(socket));
    return socket;
  };

  const server = createServer({ allowHalfOpen: true }, (client) => {
    track(client);
    const observedClose = Promise.withResolvers<void>();
    const record = {
      acceptedAt: Date.now(),
      peerPort: client.remotePort,
      subscribedAt: undefined as number | undefined,
      closedAt: undefined as number | undefined,
      closed: observedClose.promise,
    };
    connections.push(record);
    const closed = () => {
      record.closedAt ??= Date.now();
      observedClose.resolve();
    };
    client.once("end", closed);
    client.once("close", closed);
    if (stalls > 0) {
      stalls -= 1;
      client.on("data", () => undefined);
      return;
    }
    const target = track(createConnection({ host, port, allowHalfOpen: true }));
    const path = { frozen: false, client, target };
    open.push(path);
    client.on("data", (chunk: Buffer) => {
      if (record.subscribedAt === undefined && /(^|\n)SUB /.test(chunk.toString("latin1"))) {
        record.subscribedAt = Date.now();
      }
      target.write(chunk);
    });
    target.on("data", (chunk: Buffer) => {
      client.write(chunk);
    });
    client.on("close", () => {
      if (!path.frozen) target.destroy();
    });
    target.on("close", () => {
      if (!path.frozen) client.destroy();
    });
  });

  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(0, "127.0.0.1", () => listening.resolve());
  await listening.promise;
  const address = server.address();
  if (address === null || typeof address === "string") {
    server.close();
    throw new Error("the stall proxy has no TCP address");
  }

  return {
    url: `nats://127.0.0.1:${address.port}`,
    connections,
    freeze() {
      for (const path of open.splice(0)) {
        path.frozen = true;
        path.client.pause();
        path.target.pause();
      }
      return Date.now();
    },
    stallNext(count) {
      stalls += count;
    },
    async close() {
      for (const socket of sockets) socket.destroy();
      const closed = Promise.withResolvers<void>();
      server.close(() => closed.resolve());
      await closed.promise;
    },
  };
}
