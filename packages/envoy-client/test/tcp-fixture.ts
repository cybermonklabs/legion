import { afterAll, onTestFinished } from "bun:test";
import { type AddressInfo, createServer, type Socket } from "node:net";

type Accept = (socket: Socket) => void;

export function useTcpFixture() {
  let active: { accept: Accept; sockets: Set<Socket> } | undefined;
  const server = createServer((socket) => {
    const row = active;
    if (row === undefined) {
      socket.destroy();
      return;
    }
    row.sockets.add(socket);
    socket.on("error", () => {});
    socket.once("close", () => row.sockets.delete(socket));
    row.accept(socket);
  });
  let listening: Promise<void> | undefined;
  afterAll(async () => {
    if (!server.listening) return;
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    server.close((error) => (error === undefined ? resolve() : reject(error)));
    await promise;
  });

  return async (accept: Accept) => {
    if (active !== undefined) throw new Error("the TCP fixture already has an active case");
    const row = { accept, sockets: new Set<Socket>() };
    active = row;
    const close = () => {
      if (active === row) active = undefined;
      for (const socket of row.sockets) socket.destroy();
    };
    onTestFinished(close);
    if (listening === undefined) {
      const { promise, resolve, reject } = Promise.withResolvers<void>();
      listening = promise;
      server.once("error", reject);
      server.listen(0, "127.0.0.1", () => {
        server.off("error", reject);
        resolve();
      });
    }
    await listening;
    const { port } = server.address() as AddressInfo;
    return { url: `http://127.0.0.1:${port}`, close };
  };
}
