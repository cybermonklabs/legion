/**
 * The Vite dev server's proxy (`web/dev-proxy.ts`) in front of a service on a port the OS chose,
 * with the guards of a Dispatch server started with dev sign-in (the fake of `server.ts`): the
 * `Host` it answers, the `Origin` it takes a write and a live socket from, and the absolute
 * redirect of dev sign-in. Each request goes through a real Vite server, as the page's does.
 */

import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createServer, type ViteDevServer } from "vite";

import { dispatchApiOrigin, dispatchProxy, LOCAL_DISPATCH } from "../../web/dev-proxy";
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
  const live = openLive(`${page.replace("http", "ws")}/ws/live`, "http://evil.test");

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
  const live = openLive(`${page.replace("http", "ws")}/ws/live`, page);
  await live.opened;

  live.send({ type: "heartbeat" });
  await live.next(1);
  live.close();

  expect(live.frames[0]).toMatchObject({ type: "heartbeat" });
});
