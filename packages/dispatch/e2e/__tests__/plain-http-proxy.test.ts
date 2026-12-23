import { afterAll, afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { request as httpRequest, type IncomingHttpHeaders } from "node:http";
import { fileURLToPath } from "node:url";
import type { Server, Subprocess } from "bun";

import { devSignInPath, sessionCookieName } from "../api";
import { withoutHarnessPort } from "../harness-ports";
import { plainHttpHost } from "../plain-http-origin";

const proxyModule = fileURLToPath(new URL("../plain-http-proxy.ts", import.meta.url));

interface Seen {
  readonly host: string | null;
  readonly path: string;
}

const seen: Seen[] = [];
let upstream: Server<undefined>;
let proxy: Subprocess<"ignore", "pipe", "inherit"> | undefined;
let proxyPort = 0;

beforeAll(() => {
  upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      seen.push({ host: request.headers.get("host"), path: `${url.pathname}${url.search}` });
      if (url.pathname !== "/auth/_dev/signin") return new Response("no route", { status: 404 });
      return new Response(null, {
        headers: {
          Location: "/",
          "Set-Cookie": `${sessionCookieName}=stand-in; Path=/; HttpOnly; SameSite=Lax`,
        },
        status: 302,
      });
    },
  });
});

afterAll(() => {
  upstream.stop(true);
});

beforeEach(async () => {
  const started = Bun.spawn(["bun", proxyModule], {
    env: { ...withoutHarnessPort("plainHttp"), PLAYWRIGHT_BASE_URL: upstream.url.origin },
    stderr: "inherit",
    stdout: "pipe",
  });
  proxy = started;
  const listens = /plain-HTTP proxy on http:\/\/[^/:]+:(\d+) /;
  const decoder = new TextDecoder();
  const reader = started.stdout.getReader();
  let logged = "";
  let listening: RegExpExecArray | null = null;
  while (listening === null) {
    const { done, value } = await reader.read();
    if (done) throw new Error(`the proxy exited before it listened: ${logged}`);
    logged += decoder.decode(value);
    listening = listens.exec(logged);
  }
  reader.releaseLock();
  proxyPort = Number(listening[1]);
});

afterEach(async () => {
  proxy?.kill();
  await proxy?.exited;
  proxy = undefined;
});

interface PlainResponse {
  readonly body: string;
  readonly headers: IncomingHttpHeaders;
  readonly status: number;
}

function getThroughProxy(path: string, host: string): Promise<PlainResponse> {
  const { promise, reject, resolve } = Promise.withResolvers<PlainResponse>();
  httpRequest({ headers: { host }, host: "127.0.0.1", path, port: proxyPort }, (response) => {
    let body = "";
    response.setEncoding("utf8");
    response.on("data", (chunk: string) => {
      body += chunk;
    });
    response.on("end", () =>
      resolve({ body, headers: response.headers, status: response.statusCode ?? 0 })
    );
  })
    .on("error", reject)
    .end();
  return promise;
}

test("the proxy refuses a Host that is not the plain-HTTP origin and sends nothing upstream", async () => {
  seen.length = 0;

  const rebound = await getThroughProxy(devSignInPath("alice"), `rebind.example:${proxyPort}`);

  expect(rebound.status).toBe(421);
  expect(JSON.parse(rebound.body)).toMatchObject({ code: "HOST_MISMATCH" });
  expect(rebound.headers["set-cookie"]).toBeUndefined();
  expect(seen).toEqual([]);
});

test("the proxy relays its own Host, with the upstream's status and cookie unchanged", async () => {
  seen.length = 0;

  const own = await getThroughProxy(devSignInPath("alice"), `${plainHttpHost}:${proxyPort}`);

  expect(own.status).toBe(302);
  expect(
    own.headers["set-cookie"]?.some((cookie) => cookie.startsWith(`${sessionCookieName}=`))
  ).toBe(true);
  expect(seen).toEqual([{ host: `127.0.0.1:${upstream.port}`, path: devSignInPath("alice") }]);
});
