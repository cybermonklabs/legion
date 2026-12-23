import { connect, createServer, type Socket } from "node:net";

import { databaseAddress } from "./pg-url";

const upstream = databaseAddress(process.env.DATABASE_URL ?? "");

let blackout = false;
let dropped = 0;
let forwarded = 0;

const SSL_REQUEST = 80877103;
const GSSENC_REQUEST = 80877104;

function isEncryptionRequest(chunk: Buffer): boolean {
  if (chunk.length !== 8 || chunk.readInt32BE(0) !== 8) return false;
  const code = chunk.readInt32BE(4);
  return code === SSL_REQUEST || code === GSSENC_REQUEST;
}

function relay(client: Socket, first: Buffer): void {
  const server = connect(upstream);
  let pending = Buffer.alloc(0);
  server.on("data", (chunk: Buffer) => {
    pending = Buffer.concat([pending, chunk]);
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
