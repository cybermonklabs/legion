import { type IncomingHttpHeaders, request as requestTo } from "node:http";
import { createSecureServer, type Http2ServerRequest, type Http2ServerResponse } from "node:http2";
import { type AddressInfo, connect, createServer, type Server, type Socket } from "node:net";

import { baseUrl } from "./api";
import { throwawayCertificate } from "./throwaway-certificate";

const HOST = "127.0.0.1";
const MIB = 1024 * 1024;
const TICK_MS = 20;

const LINE_HOLDS_BYTES = 4 * MIB;

const OF_ONE_CONNECTION = new Set(["connection", "keep-alive", "transfer-encoding", "upgrade"]);

export interface Http2Line {
  readonly origin: string;
  slowTo(bytesPerSecond: number): void;
  cutPast(waitingBytes: number): Promise<number>;
  close(): Promise<void>;
}

async function listen(server: Server): Promise<number> {
  await new Promise<void>((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, HOST, resolve);
  });
  return (server.address() as AddressInfo).port;
}

function readdressed(
  headers: IncomingHttpHeaders,
  from: string,
  to: string
): Record<string, string | string[] | undefined> {
  return Object.fromEntries(
    Object.entries(headers)
      .filter(([name]) => !name.startsWith(":") && !OF_ONE_CONNECTION.has(name))
      .map(([name, value]) => [
        name,
        typeof value === "string" ? value.replaceAll(from, to) : value,
      ])
  );
}

function passOn(request: Http2ServerRequest, response: Http2ServerResponse, ownOrigin: string) {
  const server = new URL(baseUrl);
  const passed = requestTo(
    new URL(request.url, baseUrl),
    {
      headers: { ...readdressed(request.headers, ownOrigin, server.origin), host: server.host },
      method: request.method,
    },
    (answer) => {
      const headers = readdressed(answer.headers, server.host, new URL(ownOrigin).host);
      response.writeHead(answer.statusCode ?? 502, headers);
      answer.pipe(response);
    }
  );
  passed.on("error", () => response.stream?.destroy());
  response.on("close", () => passed.destroy());
  request.pipe(passed);
}

export async function openHttp2Line(): Promise<Http2Line> {
  let origin = "";
  const front = createSecureServer(
    { ...throwawayCertificate([HOST]), allowHTTP1: true, settings: { initialWindowSize: MIB } },
    (request, response) => passOn(request, response, origin)
  );
  front.on("session", (session) => session.setLocalWindowSize(10 * MIB));
  const frontPort = await listen(front);

  const sockets = new Set<Socket>();
  let bytesPerSecond = Number.POSITIVE_INFINITY;
  let isCut = false;
  let cutPastBytes = Number.POSITIVE_INFINITY;
  const { promise: cutAt, resolve: cutNow } = Promise.withResolvers<number>();
  const line = createServer((browser) => {
    const server = connect(frontPort, HOST);
    const queue: Buffer[] = [];
    let waiting = 0;
    let sentAt = performance.now();
    const count = (bytes: number) => {
      waiting += bytes;
      if (waiting > cutPastBytes) {
        isCut = true;
        cutNow(performance.now());
      }
      if (waiting >= LINE_HOLDS_BYTES) browser.pause();
      else browser.resume();
    };
    const pass = () => {
      const now = performance.now();
      let room = Math.ceil((bytesPerSecond * (now - sentAt)) / 1_000);
      sentAt = now;
      while (!isCut && room > 0) {
        const next = queue.shift();
        if (next === undefined) return;
        const part = next.subarray(0, room);
        if (part.length < next.length) queue.unshift(next.subarray(part.length));
        room -= part.length;
        server.write(part);
        count(-part.length);
      }
    };
    const passing = setInterval(pass, TICK_MS);
    browser.on("data", (bytes: Buffer) => {
      queue.push(bytes);
      count(bytes.length);
    });
    server.on("data", (bytes: Buffer) => {
      if (!isCut) browser.write(bytes);
    });
    for (const [socket, other] of [
      [browser, server],
      [server, browser],
    ] as const) {
      sockets.add(socket);
      socket.setNoDelay(true);
      socket.on("error", () => socket.destroy());
      socket.on("close", () => {
        clearInterval(passing);
        sockets.delete(socket);
        if (!isCut) other.destroy();
      });
    }
  });
  origin = `https://${HOST}:${await listen(line)}`;

  return {
    close: async () => {
      for (const socket of sockets) socket.destroy();
      await Promise.all(
        [line, front].map((server) => new Promise((resolve) => server.close(resolve)))
      );
    },
    cutPast: (waitingBytes) => {
      cutPastBytes = waitingBytes;
      return cutAt;
    },
    origin,
    slowTo: (speed) => {
      bytesPerSecond = speed;
    },
  };
}
