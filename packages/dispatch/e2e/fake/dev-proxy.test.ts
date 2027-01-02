/**
 * The Vite dev server's proxy (`web/dev-proxy.ts`) in front of a service on a port the OS chose,
 * with the guards of a Dispatch server started with dev sign-in (the fake of `server.ts`): the
 * `Host` it answers, the `Origin` it takes a write and a live socket from, and the absolute
 * redirect of dev sign-in. Each request goes through a real Vite server, as the page's does.
 */

import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { type IncomingMessage, request } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createServer, type ViteDevServer } from "vite";

import {
  dispatchApiOrigin,
  dispatchProxy,
  LOCAL_DISPATCH,
  pathOnThePage,
  presentedHeaders,
} from "../../web/dev-proxy";
import { shellEndpoints } from "./endpoints/shell";
import { openLive } from "./live-client";
import { type Fake, startFake } from "./server";
import { person, world } from "./world";

let service: Fake;
let vite: ViteDevServer;
let page: string;
let root: string;
let written = 0;

beforeAll(async () => {
  service = startFake({
    endpoints: [
      ...shellEndpoints,
      {
        answer: () => {
          written += 1;
          return { body: { id: "c1" }, status: 201 };
        },
        method: "POST",
        path: "/api/v1/issues/{key}/comments",
      },
      {
        answer: () => ({
          body: {},
          headers: { "set-cookie": "probe=1; Domain=127.0.0.1; Path=/; HttpOnly" },
          status: 200,
        }),
        method: "GET",
        path: "/api/v1/cookie-probe",
      },
    ],
    log: () => {},
    world: world({ signedInAs: person("alice") }),
  });
  root = mkdtempSync(join(tmpdir(), "dev-proxy-"));
  vite = await createServer({
    appType: "custom",
    configFile: false,
    logLevel: "silent",
    root,
    server: { host: "127.0.0.1", port: 0, proxy: dispatchProxy(service.url), strictPort: false },
  });
  await vite.listen();
  const address = vite.httpServer?.address();
  if (address === null || address === undefined || typeof address === "string") {
    throw new Error("Vite did not listen on a TCP port");
  }
  page = `http://127.0.0.1:${address.port}`;
});

afterAll(async () => {
  await vite?.close();
  await service?.stop();
  rmSync(root, { force: true, recursive: true });
});

test("DISPATCH_API names the service's origin, and its absence names a local Dispatch", () => {
  expect(dispatchApiOrigin(undefined)).toBe(LOCAL_DISPATCH);
  expect(dispatchApiOrigin(" ")).toBe(LOCAL_DISPATCH);
  expect(dispatchApiOrigin("http://127.0.0.1:43111/")).toBe("http://127.0.0.1:43111");
  expect(() => dispatchApiOrigin("ws://127.0.0.1:1")).toThrow(/http or https/);
  expect(() => dispatchApiOrigin("127.0.0.1:1")).toThrow(/http or https/);
});

test("a read through Vite reaches the service under the service's own Host", async () => {
  const response = await fetch(`${page}/auth/whoami`);

  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({ login: "alice" });
});

test("a write the page sends from the Vite origin reaches the service", async () => {
  const response = await fetch(`${page}/api/v1/issues/CORE-1/comments`, {
    body: '{"body":"hi"}',
    headers: { "content-type": "application/json", origin: page },
    method: "POST",
  });

  expect(response.status).toBe(201);
});

test("a write that waits for 100 Continue still reaches the service as the page's", async () => {
  const before = written;

  const status = await new Promise<number | undefined>((resolve, reject) => {
    const sent = request(`${page}/api/v1/issues/CORE-1/comments`, {
      headers: { "content-type": "application/json", expect: "100-continue", origin: page },
      method: "POST",
    });
    sent.on("continue", () => sent.end('{"body":"hi"}'));
    sent.on("response", (answer) => {
      answer.resume();
      resolve(answer.statusCode);
    });
    sent.on("error", reject);
  });

  expect(status).toBe(201);
  expect(written).toBe(before + 1);
});

test("a write from another origin through Vite is refused, and the service does nothing", async () => {
  const before = written;

  const response = await fetch(`${page}/api/v1/issues/CORE-1/comments`, {
    body: '{"body":"forged"}',
    headers: { "content-type": "application/json", origin: "http://evil.test" },
    method: "POST",
  });

  expect(response.status).toBe(403);
  expect(await response.json()).toMatchObject({ code: "ORIGIN_REFUSED" });
  expect(written).toBe(before);
});

test("a live socket from another origin through Vite is refused", async () => {
  const live = openLive(`${page.replace("http", "ws")}/ws/live?web_build=test`, "http://evil.test");

  await expect(live.opened).rejects.toThrow(/live socket/u);
  expect(live.frames).toEqual([]);
});

test("dev sign-in through Vite stays on the Vite origin and signs the page in", async () => {
  const signIn = await fetch(`${page}/auth/_dev/signin?login=bob&next=/agents`, {
    redirect: "manual",
  });

  expect(signIn.status).toBe(302);
  expect(signIn.headers.get("location")).toBe("/agents");
  expect(new URL(signIn.headers.get("location") ?? "", page).origin).toBe(page);
  const cookie = (signIn.headers.get("set-cookie") ?? "").split(";")[0] ?? "";
  const whoami = await fetch(`${page}/auth/whoami`, { headers: { cookie } });
  expect(await whoami.json()).toMatchObject({ login: "bob" });
});

test("the live socket through Vite delivers the service's frames", async () => {
  const live = openLive(`${page.replace("http", "ws")}/ws/live?web_build=test`, page);
  await live.opened;

  live.send({ type: "heartbeat" });
  await live.next(1);
  live.close();

  expect(live.frames[0]).toMatchObject({ type: "heartbeat" });
});

test("a cookie the service scopes to its own domain comes back scoped to the Vite page", async () => {
  const response = await fetch(`${page}/api/v1/cookie-probe`);

  expect(response.headers.get("set-cookie")).toBe("probe=1; Path=/; HttpOnly");
});

function incoming(headers: Record<string, string>, remoteAddress = "127.0.0.1"): IncomingMessage {
  return { headers, socket: { remoteAddress } } as unknown as IncomingMessage;
}

test("only the Vite page's own Origin, on a host Vite serves by default, becomes the service's", () => {
  const service = "http://127.0.0.1:8766";

  expect(
    presentedHeaders(incoming({ host: "127.0.0.1:5173", origin: "http://127.0.0.1:5173" }), service)
  ).toEqual({ origin: service });
  expect(
    presentedHeaders(incoming({ host: "localhost:5173", origin: "http://localhost:5173" }), service)
  ).toEqual({ origin: service });
  expect(
    presentedHeaders(incoming({ host: "[::1]:5173", origin: "http://[::1]:5173" }), service)
  ).toEqual({ origin: service });
  // A DNS-rebinding site names its own host in both; Vite checks the Host of a request, not of a
  // socket upgrade, so the proxy must not vouch for it.
  expect(
    presentedHeaders(incoming({ host: "evil.test:5173", origin: "http://evil.test:5173" }), service)
  ).toEqual({});
  expect(
    presentedHeaders(incoming({ host: "127.0.0.1:5173", origin: "http://evil.test" }), service)
  ).toEqual({});
  expect(presentedHeaders(incoming({ host: "127.0.0.1:5173" }), service)).toEqual({});
});

test("a request from another machine reaches the service as forwarded, so dev sign-in refuses it", () => {
  const service = "http://127.0.0.1:8766";
  const page = { host: "10.0.0.2:5173", origin: "http://10.0.0.2:5173" };

  expect(presentedHeaders(incoming(page, "10.0.0.9"), service)).toEqual({
    origin: service,
    "x-forwarded-for": "10.0.0.9",
  });
  expect(presentedHeaders(incoming(page, "::ffff:127.0.0.1"), service)).toEqual({
    origin: service,
  });
  expect(presentedHeaders(incoming(page, "::1"), service)).toEqual({ origin: service });
});

test("a redirect to the service becomes a path on the Vite page, and never one to another host", () => {
  const service = "http://127.0.0.1:8766";

  expect(pathOnThePage(`${service}/agents?x=1`, service)).toBe("/agents?x=1");
  expect(pathOnThePage(service, service)).toBe("/");
  expect(pathOnThePage(`${service}//evil.test/path`, service)).toBeUndefined();
  expect(pathOnThePage(`${service}/\\evil.test`, service)).toBeUndefined();
  expect(pathOnThePage(`${service}/\t/evil.test/path`, service)).toBeUndefined();
  expect(pathOnThePage(`${service}//vite.invalid/path`, service)).toBeUndefined();
  expect(pathOnThePage(`${service}//one.invalid/path`, service)).toBeUndefined();
  expect(pathOnThePage(`${service}/\n/evil.test`, service)).toBeUndefined();
  expect(pathOnThePage(`${service}/%2F/evil.test`, service)).toBe("/%2F/evil.test");
  expect(pathOnThePage("http://127.0.0.1:87669/x", service)).toBeUndefined();
  expect(pathOnThePage("https://evil.test/", service)).toBeUndefined();
  expect(pathOnThePage(undefined, service)).toBeUndefined();
});
