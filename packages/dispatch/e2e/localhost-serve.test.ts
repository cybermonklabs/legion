import { afterEach, expect, test } from "bun:test";
import { createServer, type Server as NetServer } from "node:net";
import type { Server } from "bun";

import { serveAtLocalhost } from "./localhost-serve";


const opened: Server<undefined>[] = [];
const holders: NetServer[] = [];
afterEach(async () => {
  for (const server of opened.splice(0)) server.stop(true);
  await Promise.all(
    holders.splice(0).map((holder) => {
      const { promise, resolve } = Promise.withResolvers<void>();
      holder.close(() => resolve());
      return promise;
    })
  );
});

const hello = (hostname: string, port: number) => {
  const server = Bun.serve({ fetch: () => new Response("hello"), hostname, port });
  opened.push(server);
  return server;
};

async function holdIpv6(): Promise<number> {
  const probe = Bun.serve({ fetch: () => new Response(), hostname: "127.0.0.1", port: 0 });
  const port = probe.port;
  if (port === undefined) throw new Error("the probe reported no port");
  probe.stop(true);
  const holder = createServer((socket) => socket.end("not http\r\n"));
  holders.push(holder);
  const { promise, resolve, reject } = Promise.withResolvers<void>();
  holder.once("error", reject);
  holder.listen(port, "::1", resolve);
  await promise;
  return port;
}

const body = async (url: string) =>
  (await fetch(url, { signal: AbortSignal.timeout(5_000) })).text();

test("one port answers at 127.0.0.1 and at [::1]", async () => {
  const [server] = serveAtLocalhost(0, hello);
  expect(server?.hostname).toBe("127.0.0.1");
  const port = server?.port;
  expect(await body(`http://127.0.0.1:${port}/`)).toBe("hello");
  expect(await body(`http://[::1]:${port}/`)).toBe("hello");
});

test("a port the OS offered that another program holds at [::1] is given up for another", async () => {
  const held = await holdIpv6();
  let first = true;
  const [server] = serveAtLocalhost(0, (hostname, port) => {
    const offered = first && hostname === "127.0.0.1" ? held : port;
    first = false;
    return hello(hostname, offered);
  });
  const port = server?.port;
  expect(port).not.toBe(held);
  expect(await body(`http://127.0.0.1:${port}/`)).toBe("hello");
  expect(await body(`http://[::1]:${port}/`)).toBe("hello");
});

test("a port asked for that another program holds at [::1] is refused by name, and nothing is left bound", async () => {
  const held = await holdIpv6();
  expect(() => serveAtLocalhost(held, hello)).toThrow(`[::1]:${held}`);
  const again = hello("127.0.0.1", held);
  expect(again.port).toBe(held);
});
