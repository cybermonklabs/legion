/** e2e/preview/preview-proxy.ts, run as its own process in front of a recording fake target: it
 *  answers a tailnet member's own device alone (the one source `tailscale serve` names in
 *  `Tailscale-User-Login`), and forwards that request with the target's Host and Origin and
 *  without the identity and forwarding headers. */
import { afterEach, beforeEach, expect, test } from "bun:test";
import type { Server, Subprocess } from "bun";

type Seen = { headers: Record<string, string>; path: string };

const host = "dispatch-preview.example.test";
let seen: Seen[];
let target: Server<undefined>;
let proxy: Subprocess<"ignore", "pipe", "pipe">;
let proxyUrl: string;

beforeEach(async () => {
  seen = [];
  target = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      seen.push({
        headers: Object.fromEntries(request.headers),
        path: new URL(request.url).pathname,
      });
      return Response.json({ ok: true });
    },
  });
  proxy = Bun.spawn(["bun", `${import.meta.dir}/../preview/preview-proxy.ts`], {
    env: {
      ...process.env,
      PREVIEW_HOST: host,
      PREVIEW_PROXY_PORT: "0",
      PREVIEW_TARGET: `http://127.0.0.1:${target.port}`,
    },
    stderr: "pipe",
    stdin: "ignore",
    stdout: "pipe",
  });
  // The proxy's first line names the port the OS gave it.
  const reader = proxy.stdout.getReader();
  let text = "";
  while (!/\n/.test(text)) {
    const { done, value } = await reader.read();
    if (done) throw new Error(`the proxy stopped: ${await new Response(proxy.stderr).text()}`);
    text += new TextDecoder().decode(value);
  }
  reader.releaseLock();
  const port = /http:\/\/127\.0\.0\.1:(\d+)/.exec(text)?.[1];
  if (port === undefined) throw new Error(`no port in the proxy's line: ${text}`);
  proxyUrl = `http://127.0.0.1:${port}`;
});

afterEach(async () => {
  proxy.kill();
  await proxy.exited;
  target.stop(true);
});

test("a request with no Tailscale-User-Login is refused 403 MEMBER_DEVICE_ONLY and reaches nothing", async () => {
  const response = await fetch(`${proxyUrl}/auth/_dev/signin?login=anyone@example.test`, {
    headers: { Host: host, "X-Forwarded-For": "10.126.0.70" },
    redirect: "manual",
  });
  expect(response.status).toBe(403);
  expect(await response.json()).toMatchObject({ code: "MEMBER_DEVICE_ONLY" });
  expect(seen).toEqual([]);
});

test("a member's request is forwarded with the target's Host and Origin and without identity or forwarding headers", async () => {
  const response = await fetch(`${proxyUrl}/api/v1/issues`, {
    body: "{}",
    headers: {
      Host: host,
      Origin: `https://${host}`,
      "Tailscale-User-Login": "owner@example.test",
      "Tailscale-User-Name": "Owner",
      "X-Forwarded-For": "100.64.0.1",
      "X-Forwarded-Proto": "https",
    },
    method: "POST",
  });
  expect(response.status).toBe(200);
  expect(seen.map((request) => request.path)).toEqual(["/api/v1/issues"]);
  const headers = seen[0].headers;
  expect(headers.host).toBe(`127.0.0.1:${target.port}`);
  expect(headers.origin).toBe(`http://127.0.0.1:${target.port}`);
  expect(
    Object.keys(headers).filter(
      (name) => name.startsWith("tailscale-") || name.startsWith("x-forwarded-")
    )
  ).toEqual([]);
});

test("a request for another host is refused 421 and reaches nothing", async () => {
  const response = await fetch(`${proxyUrl}/healthz`, {
    headers: { Host: "elsewhere.example.test", "Tailscale-User-Login": "owner@example.test" },
  });
  expect(response.status).toBe(421);
  expect(seen).toEqual([]);
});
