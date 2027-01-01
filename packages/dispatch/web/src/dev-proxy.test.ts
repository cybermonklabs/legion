import { afterEach, expect, test } from "bun:test";
import {
  createServer as createHttpServer,
  type IncomingHttpHeaders,
  request,
  type Server,
} from "node:http";
import { fileURLToPath } from "node:url";
import { createServer, type ViteDevServer } from "vite";

const opened: { close(): Promise<void> | void }[] = [];

afterEach(async () => {
  for (const server of opened.splice(0)) await server.close();
});

function portOf(server: Server | null | undefined): number {
  const address = server?.address();
  if (address === null || address === undefined || typeof address === "string") {
    throw new Error("the server has no port");
  }
  return address.port;
}

function post(port: number, path: string, headers: Record<string, string>): Promise<number> {
  const { promise, reject, resolve } = Promise.withResolvers<number>();
  const sent = request({ headers, host: "127.0.0.1", method: "POST", path, port }, (answer) => {
    answer.resume();
    answer.on("end", () => resolve(answer.statusCode ?? 0));
  });
  sent.on("error", reject);
  sent.end("{}");
  return promise;
}

// SLOW(>=2s): starts the dev server with the app's own Vite config in front of a stand-in server.
test("bun run dev's proxy presents the Dispatch server's own origin and host on each forwarded write", async () => {
  const seen: IncomingHttpHeaders[] = [];
  const upstream = createHttpServer((incoming, answer) => {
    seen.push(incoming.headers);
    incoming.resume();
    answer.writeHead(201, { "content-type": "application/json" }).end("{}");
  });
  const { promise: listening, resolve } = Promise.withResolvers<void>();
  upstream.listen(0, "127.0.0.1", resolve);
  await listening;
  opened.push({
    close: () => {
      const { promise, resolve: closed } = Promise.withResolvers<void>();
      upstream.close(() => closed());
      return promise;
    },
  });
  const origin = `http://127.0.0.1:${portOf(upstream)}`;
  process.env.DISPATCH_DEV_SERVER_ORIGIN = origin;

  let dev: ViteDevServer;
  try {
    dev = await createServer({
      configFile: fileURLToPath(new URL("../vite.config.ts", import.meta.url)),
      logLevel: "silent",
      server: { host: "127.0.0.1", port: 0, strictPort: false },
    });
  } finally {
    delete process.env.DISPATCH_DEV_SERVER_ORIGIN;
  }
  await dev.listen();
  opened.push(dev);
  const devPort = portOf(dev.httpServer as Server);

  for (const path of ["/api/v1/issues", "/auth/whoami"]) {
    const status = await post(devPort, path, {
      "content-type": "application/json",
      cookie: "dispatch_session=example",
      origin: `http://localhost:${devPort}`,
    });
    expect(status, `${path} reaches the server`).toBe(201);
  }
  expect(seen.map(({ host, origin: sent }) => ({ host, origin: sent }))).toEqual([
    { host: `127.0.0.1:${portOf(upstream)}`, origin },
    { host: `127.0.0.1:${portOf(upstream)}`, origin },
  ]);
});
