import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import {
  forwardedHeaders,
  isWebSocketUpgrade,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
} from "./http-relay";

const [upstreamPort, ...hosts] = process.argv.slice(2);
if (upstreamPort === undefined || !/^[1-9][0-9]{0,4}$/.test(upstreamPort) || hosts.length === 0) {
  console.error("usage: bun e2e/served-hosts-proxy.ts <upstream port> <host>...");
  process.exit(2);
}
const upstream = `http://127.0.0.1:${upstreamPort}`;

function throwawayCertificate(names: readonly string[]): { cert: string; key: string } {
  const dir = mkdtempSync(join(tmpdir(), "served-hosts-proxy-"));
  try {
    const made = Bun.spawnSync(
      [
        "openssl",
        "req",
        "-x509",
        "-newkey",
        "ec",
        "-pkeyopt",
        "ec_paramgen_curve:prime256v1",
        "-nodes",
        "-days",
        "1",
        "-subj",
        `/CN=${names[0]}`,
        "-addext",
        `subjectAltName=${names.map((name) => `DNS:${name}`).join(",")}`,
        "-keyout",
        join(dir, "key.pem"),
        "-out",
        join(dir, "cert.pem"),
      ],
      { stderr: "pipe", stdout: "ignore" }
    );
    if (made.exitCode !== 0) {
      throw new Error(`openssl made no certificate: ${made.stderr.toString().trim()}`);
    }
    return {
      cert: readFileSync(join(dir, "cert.pem"), "utf8"),
      key: readFileSync(join(dir, "key.pem"), "utf8"),
    };
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
}

const listener = Bun.serve<RelaySocket>({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: 0,
  tls: throwawayCertificate(hosts),
  async fetch(request, server) {
    const websocket = isWebSocketUpgrade(request);
    const url = upstreamUrl(request, upstream, websocket);
    const headers = forwardedHeaders(request.headers, websocket);
    const host = request.headers.get("host");
    if (host !== null) headers.set("host", host);
    if (websocket) {
      const upgraded = server.upgrade(request, {
        data: { headers: Object.fromEntries(headers), pending: [], url: url.href },
      });
      return upgraded ? undefined : new Response("WebSocket upgrade failed", { status: 400 });
    }
    return relayHttp(request, url, headers, await requestBody(request));
  },
  websocket: relayWebSocket(),
});

console.log(`served-hosts proxy listening port=${listener.port} upstream=${upstream}`);
