import { readFileSync } from "node:fs";
import { createDecoder, readVarString, readVarUint } from "lib0/decoding";
import { createEncoder, toUint8Array, writeVarString, writeVarUint } from "lib0/encoding";
import type { BlockSchema } from "../../web/src/api/types";
import { schemaCreatable } from "../../web/src/features/doc/schema-creatable";

const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string> }
) => WebSocket;

const authMessage = 2;
const tokenSubtype = 0;
const permissionDeniedSubtype = 1;
const authenticatedSubtype = 2;

const answerWithinMs = 10_000;

const [server, documentId, schemaVersion, cookieFile] = Bun.argv.slice(2);
if (
  server === undefined ||
  documentId === undefined ||
  schemaVersion === undefined ||
  cookieFile === undefined
) {
  console.error("usage: bun socket-scope.ts <server> <document id> <schema version> <cookie file>");
  process.exit(2);
}

const origin = new URL(server).origin;
const cookie = (await Bun.file(cookieFile).text()).trim();
const manifest = JSON.parse(
  readFileSync(
    new URL("../../../envoy/internal/dispatch/pmdoc/schema/blocks.json", import.meta.url),
    "utf8"
  )
) as BlockSchema;
const creatable = schemaCreatable({ ...manifest, version: Number(schemaVersion) });
const url = `${origin.replace(/^http/, "ws")}/ws/doc/${encodeURIComponent(documentId)}?schema_version=${encodeURIComponent(schemaVersion)}&schema_creatable=${creatable}`;

const token = createEncoder();
writeVarString(token, documentId);
writeVarUint(token, authMessage);
writeVarUint(token, tokenSubtype);
writeVarString(token, schemaVersion);

const answer = Promise.withResolvers<string>();
const socket = new BunWebSocket(url, { headers: { Cookie: cookie, Origin: origin } });
socket.binaryType = "arraybuffer";
const timer = setTimeout(
  () => answer.reject(new Error(`no authentication answer within ${answerWithinMs / 1000} s`)),
  answerWithinMs
);
socket.addEventListener("open", () => socket.send(toUint8Array(token)));
socket.addEventListener("message", (event) => {
  if (!(event.data instanceof ArrayBuffer)) return;
  const frame = createDecoder(new Uint8Array(event.data));
  readVarString(frame);
  if (readVarUint(frame) !== authMessage) return;
  const subtype = readVarUint(frame);
  const text = readVarString(frame);
  if (subtype === authenticatedSubtype) answer.resolve(text);
  if (subtype === permissionDeniedSubtype) {
    answer.reject(new Error(`the server denied the socket: ${text}`));
  }
});
socket.addEventListener("close", (event) =>
  answer.reject(
    new Error(`the socket closed before it was authenticated: ${event.code} ${event.reason}`)
  )
);
socket.addEventListener("error", () => answer.reject(new Error(`the socket to ${url} failed`)));

try {
  console.log(await answer.promise);
} catch (error) {
  console.error(error instanceof Error ? error.message : String(error));
  process.exitCode = 1;
} finally {
  clearTimeout(timer);
  socket.close();
}
