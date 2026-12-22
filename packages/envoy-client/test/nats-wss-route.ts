import { readFileSync } from "node:fs";
import { createConnection, createServer, type Socket } from "node:net";
import { createSecureContext, createServer as createTlsServer } from "node:tls";

export interface NatsWssRoute {
  readonly url: string;
  readonly ipUrl: string;
  readonly connections: number;
  pointTo(url: string | undefined): void;
  dropConnections(): void;
  close(): Promise<void>;
}

/** Holds a TCP route as its NATS backend changes; the original TLS stream reaches NATS untouched. */
export async function startNatsWssRoute(
  cert: string,
  key: string,
  observe: { noBackend(): void; serverName(name: string): void }
): Promise<NatsWssRoute> {
  let target: URL | undefined;
  const sockets = new Set<Socket>();
  let connections = 0;
  const credentials = { cert: readFileSync(cert), key: readFileSync(key) };
  const context = createSecureContext(credentials);
  // The inspector receives a copy of each ClientHello; it is not on the forwarded path.
  const inspector = createTlsServer({
    ...credentials,
    SNICallback(name, answer) {
      observe.serverName(name);
      answer(null, context);
    },
  });
  inspector.on("tlsClientError", () => {});
  inspector.on("connection", (socket) => {
    sockets.add(socket);
    socket.on("error", () => {});
    socket.once("close", () => sockets.delete(socket));
  });
  const inspecting = Promise.withResolvers<void>();
  inspector.once("error", inspecting.reject);
  inspector.listen(0, "127.0.0.1", () => inspecting.resolve());
  await inspecting.promise;
  const inspectorAddress = inspector.address();
  if (inspectorAddress === null || typeof inspectorAddress === "string") {
    inspector.close();
    throw new Error("the TLS inspector has no TCP address");
  }

  const server = createServer((client) => {
    sockets.add(client);
    client.once("close", () => sockets.delete(client));
    connections += 1;
    if (target === undefined) {
      client.destroy();
      observe.noBackend();
      return;
    }
    const backend = createConnection(Number(target.port), target.hostname);
    const inspection = createConnection(inspectorAddress.port, "127.0.0.1");
    sockets.add(backend);
    sockets.add(inspection);
    inspection.once("close", () => sockets.delete(inspection));
    inspection.on("data", () => {});
    inspection.on("error", () => {});
    client.on("data", (chunk) => {
      if (!inspection.destroyed) inspection.write(chunk);
    });
    backend.once("close", () => {
      sockets.delete(backend);
      client.destroy();
    });
    client.once("close", () => {
      backend.destroy();
      if (!inspection.destroyed) inspection.end();
    });
    client.on("error", () => backend.destroy());
    backend.on("error", () => client.destroy());
    client.pipe(backend);
    backend.pipe(client);
  });
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(0, "localhost", () => listening.resolve());
  try {
    await listening.promise;
  } catch (error) {
    inspector.close();
    throw error;
  }
  const address = server.address();
  if (address === null || typeof address === "string") {
    server.close();
    inspector.close();
    throw new Error("the WSS route has no TCP address");
  }
  const ip = address.address.includes(":") ? `[${address.address}]` : address.address;
  return {
    url: `wss://localhost:${address.port}`,
    get connections() {
      return connections;
    },
    ipUrl: `wss://${ip}:${address.port}`,
    pointTo(url) {
      target = url === undefined ? undefined : new URL(url);
    },
    dropConnections() {
      for (const socket of sockets) socket.destroy();
    },
    async close() {
      for (const socket of sockets) socket.destroy();
      const routeClosed = Promise.withResolvers<void>();
      const inspectorClosed = Promise.withResolvers<void>();
      server.close((error) =>
        error === undefined ? routeClosed.resolve() : routeClosed.reject(error)
      );
      inspector.close((error) =>
        error === undefined ? inspectorClosed.resolve() : inspectorClosed.reject(error)
      );
      await Promise.all([routeClosed.promise, inspectorClosed.promise]);
    },
  };
}
