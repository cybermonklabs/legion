import type { Socket } from "bun";

export type StubProxyAnswer =
  | "hold"
  | { readonly status: number; readonly reason: string; readonly code: string }
  | "open-then-close";

export interface StubProxy {
  readonly url: string;
  readonly connects: readonly string[];
  stop(): void;
}

interface Link {
  head: string;
  tunnel: boolean;
}

export function startStubProxy(answer: (connect: number) => StubProxyAnswer): StubProxy {
  const connects: string[] = [];
  const answerConnect = (socket: Socket<Link>, target: string): void => {
    connects.push(target);
    const given = answer(connects.length);
    if (given === "hold") {
      socket.data.head = "";
      return;
    }
    if (given === "open-then-close") {
      socket.data.tunnel = true;
      socket.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      return;
    }
    const body = `airlock: ${given.code}: the stub proxy refuses this tunnel`;
    socket.end(
      `HTTP/1.1 ${given.status} ${given.reason}\r\nCipher-Proxy-Forwarded: false\r\n` +
        (given.status === 407 ? 'Proxy-Authenticate: Basic realm="airlock"\r\n' : "") +
        `Cipher-Proxy-Code: ${given.code}\r\nContent-Type: text/plain\r\n` +
        `Content-Length: ${Buffer.byteLength(body)}\r\nConnection: close\r\n\r\n${body}`
    );
  };
  const listener = Bun.listen<Link>({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        socket.data = { head: "", tunnel: false };
      },
      data(socket, chunk) {
        if (socket.data.tunnel) {
          socket.end();
          return;
        }
        socket.data.head += chunk.toString("latin1");
        const end = socket.data.head.indexOf("\r\n\r\n");
        if (end === -1) return;
        const [method = "", target = ""] = (socket.data.head.split("\r\n")[0] ?? "").split(" ");
        if (method === "CONNECT") {
          answerConnect(socket, target);
          return;
        }
        socket.end(
          "HTTP/1.1 405 Method Not Allowed\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
        );
      },
    },
  });
  return { url: `http://127.0.0.1:${listener.port}`, connects, stop: () => listener.stop(true) };
}
