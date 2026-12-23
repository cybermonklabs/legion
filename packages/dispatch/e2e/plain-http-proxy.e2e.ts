/** @stack real counts the live socket upstream of a real proxy */
import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { once } from "node:events";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { fileURLToPath } from "node:url";
import { expect, test } from "@playwright/test";

import { withoutHarnessPort } from "./harness-ports";
import { httpsTarget, plainHttpHost, plainHttpSkipReason } from "./plain-http-origin";

const proxyModule = fileURLToPath(new URL("./plain-http-proxy.ts", import.meta.url));

test.skip(httpsTarget, plainHttpSkipReason);

test("a page that closes leaves no live socket open upstream of the proxy", async ({ browser }) => {
  let socketsOpened = 0;
  let socketsOpen = 0;
  const upstream = createServer((_request, response) => {
    response.writeHead(200, { "Content-Type": "text/html" });
    response.end(
      '<!doctype html><script>new WebSocket(location.origin.replace("http", "ws") + "/ws/live");</script>'
    );
  });
  upstream.on("upgrade", (request, socket) => {
    if (request.url !== "/ws/live") {
      socket.destroy();
      return;
    }
    const accept = createHash("sha1")
      .update(`${request.headers["sec-websocket-key"]}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`)
      .digest("base64");
    socket.write(
      `HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`
    );
    socketsOpened += 1;
    socketsOpen += 1;
    let open = true;
    const ended = () => {
      if (!open) return;
      open = false;
      socketsOpen -= 1;
    };
    socket.on("data", (frame: Buffer) => {
      if ((frame[0] ?? 0) % 16 === 8) {
        ended();
        socket.end();
      }
    });
    socket.on("close", ended);
    socket.on("error", ended);
  });
  upstream.listen(0, "127.0.0.1");
  await once(upstream, "listening");
  const upstreamPort = (upstream.address() as AddressInfo).port;
  const env = withoutHarnessPort("plainHttp");
  const proxy = spawn("bun", [proxyModule], {
    env: { ...env, PLAYWRIGHT_BASE_URL: `http://127.0.0.1:${upstreamPort}` },
    stdio: ["ignore", "pipe", "inherit"],
  });
  const exited = once(proxy, "exit");
  try {
    const ready = Promise.withResolvers<number>();
    let output = "";
    proxy.stdout.setEncoding("utf8");
    proxy.stdout.on("data", (chunk: string) => {
      output += chunk;
      const listening = /plain-HTTP proxy on http:\/\/[^/:]+:(\d+) /.exec(output);
      if (listening !== null) ready.resolve(Number(listening[1]));
    });
    proxy.once("exit", (code) => {
      ready.reject(new Error(`the proxy exited ${code} before it listened: ${output}`));
    });
    proxy.once("error", ready.reject);
    const proxyPort = await ready.promise;

    const context = await browser.newContext();
    const page = await context.newPage();
    await page.goto(`http://${plainHttpHost}:${proxyPort}/`);
    await expect.poll(() => socketsOpen).toBe(1);
    await page.close();
    await expect.poll(() => socketsOpen, { timeout: 5_000 }).toBe(0);
    expect(socketsOpened).toBe(1);
    await context.close();
  } finally {
    proxy.kill();
    await exited;
    upstream.closeAllConnections();
    upstream.close();
    await once(upstream, "close");
  }
});
