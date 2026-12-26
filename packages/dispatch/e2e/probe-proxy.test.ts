import { expect, test } from "bun:test";

import * as subject from "./probe-proxy";

type ProbeProxy = {
  readonly origin: string;
  permitVersion(path: string): void;
  stop(): Promise<void>;
};

function factory(): (origin: string) => Promise<ProbeProxy> {
  const start = Reflect.get(subject, "startProbeProxy");
  expect(typeof start).toBe("function");
  return start as (origin: string) => Promise<ProbeProxy>;
}

const policy = "sandbox allow-scripts; frame-ancestors 'self'";

test("only the selected iframe loses its policy on the loopback relay", async () => {
  const start = factory();
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      return new Response("synthetic version", {
        headers: {
          "content-type": "text/html; charset=utf-8",
          "content-disposition": "inline",
          "content-security-policy": policy,
          "x-upstream-origin": request.headers.get("origin") ?? "absent",
        },
      });
    },
  });
  const proxy = await start(upstream.url.origin);
  try {
    proxy.permitVersion("/api/v2/artifacts/synthetic/versions/2/page");
    const headers = { Origin: proxy.origin, "Sec-Fetch-Dest": "iframe" };
    const selected = await fetch(`${proxy.origin}/api/v2/artifacts/synthetic/versions/2/page`, {
      headers,
    });
    expect(selected.status).toBe(200);
    expect(await selected.text()).toBe("synthetic version");
    expect(selected.headers.get("content-type")).toBe("text/html; charset=utf-8");
    expect(selected.headers.get("content-disposition")).toBe("inline");
    expect(selected.headers.get("content-security-policy")).toBeNull();
    expect(selected.headers.get("x-upstream-origin")).toBe(upstream.url.origin);
    const ordinary = await fetch(`${proxy.origin}/api/v2/artifacts/synthetic/versions/1/page`, {
      headers,
    });
    expect(ordinary.headers.get("content-security-policy")).toBe(policy);
    const document = await fetch(`${proxy.origin}/api/v2/artifacts/synthetic/versions/2/page`, {
      headers: { "Sec-Fetch-Dest": "document" },
    });
    expect(document.headers.get("content-security-policy")).toBe(policy);
  } finally {
    await proxy.stop();
    upstream.stop(true);
  }
});

function socketResult(url: string): Promise<string> {
  return new Promise((resolve) => {
    const socket = new WebSocket(url);
    // Bound a missing network event; successful and refused sockets settle immediately.
    const timer = setTimeout(() => {
      socket.close();
      resolve("timeout");
    }, 5_000);
    socket.onopen = () => socket.send("synthetic");
    socket.onmessage = (event) => {
      clearTimeout(timer);
      socket.close();
      resolve(String(event.data));
    };
    socket.onerror = () => {
      clearTimeout(timer);
      resolve("refused");
    };
  });
}

test("the browser-side socket opens only after the upstream accepts", async () => {
  const start = factory();
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request, server) {
      if (new URL(request.url).pathname === "/accepted" && server.upgrade(request)) return;
      return new Response("refused", { status: 403 });
    },
    websocket: {
      message(socket, message) {
        socket.send(message);
      },
    },
  });
  const proxy = await start(upstream.url.origin);
  try {
    expect(await socketResult(proxy.origin.replace("http:", "ws:") + "/accepted")).toBe(
      "synthetic"
    );
    expect(await socketResult(proxy.origin.replace("http:", "ws:") + "/refused")).toBe("refused");
  } finally {
    await proxy.stop();
    upstream.stop(true);
  }
});

test("the proxy refuses a non-loopback upstream", async () => {
  const start = factory();
  await expect(start("http://example.invalid")).rejects.toThrow();
});
