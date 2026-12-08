/** The Postgres wire relay a `DISPATCH_E2E_GITHUB_EVENTS=1` run puts between both Dispatch
 *  processes and the stack's Postgres (e2e/harness-listeners.ts starts it before them;
 *  e2e/run-server.sh points each process's DATABASE_URL at it): a test transport boundary, so the
 *  event rows can guarantee that no process hears a notification while both still serve reads.
 *
 *  It forwards every byte both ways untouched, except that while a blackout is on it drops each
 *  NotificationResponse (`A`) message Postgres sends, the message that carries a NOTIFY to a
 *  LISTEN connection, and counts it. Nothing else changes: queries, transactions and every other
 *  message pass as they would directly, so a read is served exactly as without the relay. It
 *  answers a client's SSL or GSS encryption request itself with `N` (no encryption on loopback),
 *  and Postgres sees the plain startup that follows.
 *
 *  It is controlled over HTTP on the same port, told apart by the first bytes (a Postgres client's
 *  first message begins with its length, a zero byte): `POST /blackout/on`, `POST /blackout/off`
 *  and `GET /stats`, which answers `{"blackout", "dropped", "forwarded"}`, the notifications it
 *  withheld and passed since it started. It reads `DATABASE_URL` for Postgres's host and port and
 *  `DISPATCH_E2E_PG_RELAY_PORT` for its own, unset for one the OS chooses, and prints
 *  `pg notify relay on 127.0.0.1:<port>` once it listens. */
import { connect, createServer, type Socket } from "node:net";

const upstream = new URL(process.env.DATABASE_URL ?? "");
if (upstream.protocol !== "postgres:" && upstream.protocol !== "postgresql:") {
  throw new Error("pg-notify-relay needs DATABASE_URL, the stack's Postgres, as a postgres:// URL");
}
const upstreamHost = upstream.hostname === "" ? "127.0.0.1" : upstream.hostname;
const upstreamPort = Number(upstream.port || "5432");

let blackout = false;
let dropped = 0;
let forwarded = 0;

/** The protocol codes of a client's encryption requests, which carry no message type. */
const SSL_REQUEST = 80877103;
const GSSENC_REQUEST = 80877104;

function isEncryptionRequest(chunk: Buffer): boolean {
  if (chunk.length !== 8 || chunk.readInt32BE(0) !== 8) return false;
  const code = chunk.readInt32BE(4);
  return code === SSL_REQUEST || code === GSSENC_REQUEST;
}

/** Relays one Postgres client to the stack's Postgres, its first chunk already read. */
function relay(client: Socket, first: Buffer): void {
  const server = connect(upstreamPort, upstreamHost);
  let pending = Buffer.alloc(0);
  server.on("data", (chunk: Buffer) => {
    pending = Buffer.concat([pending, chunk]);
    // Every server message after the startup is a type byte and a length that counts itself.
    while (pending.length >= 5) {
      const length = pending.readInt32BE(1);
      if (pending.length < 1 + length) break;
      const message = pending.subarray(0, 1 + length);
      pending = pending.subarray(1 + length);
      if (message[0] === 0x41) {
        if (blackout) {
          dropped++;
          continue;
        }
        forwarded++;
      }
      client.write(message);
    }
  });
  const close = () => {
    client.destroy();
    server.destroy();
  };
  server.on("error", close);
  server.on("close", close);
  client.on("error", close);
  client.on("close", close);
  const forward = (chunk: Buffer) => {
    if (isEncryptionRequest(chunk)) {
      client.write("N");
      return;
    }
    server.write(chunk);
  };
  forward(first);
  client.on("data", forward);
}

/** Answers one control request, its first chunk already read. */
function control(client: Socket, first: Buffer): void {
  const line = first.toString("latin1").split("\r\n")[0] ?? "";
  const [method, path] = line.split(" ");
  let status = 200;
  let body: unknown = { blackout, dropped, forwarded };
  if (method === "POST" && path === "/blackout/on") blackout = true;
  else if (method === "POST" && path === "/blackout/off") blackout = false;
  else if (!(method === "GET" && path === "/stats")) {
    status = 404;
    body = { error: `no control route ${line}` };
  }
  if (status === 200) body = { blackout, dropped, forwarded };
  const text = JSON.stringify(body);
  client.end(
    `HTTP/1.1 ${status} ${status === 200 ? "OK" : "Not Found"}\r\nContent-Type: application/json\r\n` +
      `Content-Length: ${Buffer.byteLength(text)}\r\nConnection: close\r\n\r\n${text}`
  );
}

const listener = createServer((client) => {
  client.once("data", (first: Buffer) => {
    // A Postgres client's first message starts with its 32-bit length, so its first byte is zero;
    // a control request starts with its method's letters.
    if (first[0] === 0x47 || first[0] === 0x50) control(client, first);
    else relay(client, first);
  });
});

const requested = process.env.DISPATCH_E2E_PG_RELAY_PORT ?? "";
listener.listen(requested === "" ? 0 : Number(requested), "127.0.0.1", () => {
  const address = listener.address();
  const port = typeof address === "object" && address !== null ? address.port : 0;
  console.log(`pg notify relay on 127.0.0.1:${port}`);
});
