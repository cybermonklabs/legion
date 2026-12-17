import { afterEach, expect, test } from "bun:test";
import { createServer, type Server as NetServer } from "node:net";
import type { Server } from "bun";

import { serveAtLocalhost } from "../localhost-serve";

// Chromium reaches `localhost` at [::1] before 127.0.0.1, so a harness server a browser reaches
// by that name must answer at both, on the one port its origin names.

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

/** Holds a port at [::1], as another program on the machine can, answering every connection with
 *  bytes that are no HTTP. The port is one the OS offered free at 127.0.0.1 a moment before, so the
 *  row's own bind there finds it free on a machine whose other programs hold ports of their own.
 *  Answers the port held. */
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
  // The first bind at 127.0.0.1 takes the held port, as an OS can offer one there that is taken
  // at [::1]; every later bind takes the port it is given.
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
  // 127.0.0.1 is free again: the refused attempt let go of its own bind.
  const again = hello("127.0.0.1", held);
  expect(again.port).toBe(held);
});
