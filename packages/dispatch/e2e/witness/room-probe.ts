
import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import type { Browser, BrowserContext } from "@playwright/test";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";

import type { BlockSchema } from "../../web/src/api/types";
import { schemaCreatable } from "../../web/src/features/doc/schema-creatable";
import { baseUrl } from "../api";
import { binaryB, type DispatchProcess, processPinCookie } from "../harness-processes";
import { signIn } from "../users";
import {
  type DecodedFrame,
  DOCUMENT_CLOSE_CODES,
  decodeFrame,
  frameBytes,
  type WireClose,
} from "./doc-wire";
import { containsUpdate, pendingIn, treeOf } from "./shadow";

declare global {
  interface Window {
    witnessRoomProbeClosed?: (closed: {
      readonly code: number;
      readonly reason: string;
    }) => Promise<void>;
  }
}

const PROBE_PAGE = new URL("/healthz", baseUrl).href;

const envoyDirectory = fileURLToPath(new URL("../../../envoy", import.meta.url));

export function manifestOf(process: DispatchProcess): BlockSchema {
  const path =
    process === "b" && binaryB !== undefined
      ? resolve(dirname(binaryB), "pmdoc", "schema", "blocks.json")
      : resolve(envoyDirectory, "internal", "dispatch", "pmdoc", "schema", "blocks.json");
  const manifest = JSON.parse(readFileSync(path, "utf8")) as BlockSchema;
  return { ...manifest, types: manifest.types ?? [] };
}

export function schemaQuery(manifest: BlockSchema): URLSearchParams {
  return new URLSearchParams({
    schema_creatable: String(schemaCreatable(manifest)),
    schema_version: String(manifest.version),
  });
}

export interface ProbeFrame {
  readonly at: number;
  readonly bytes: string;
  readonly frame: DecodedFrame;
}

export interface ProbeHandshake {
  readonly at: number;
  readonly status: number;
  readonly statusText: string;
}

/** One frame the probe's socket received, as Chromium's DevTools protocol reports it
 *  (`Network.webSocketFrameReceived`), in the order of `frames`. */
export interface ProbeReceipt {
  /** When Chromium received the frame, in epoch milliseconds: its monotonic timestamp placed on
   *  the wall clock by the socket's handshake request, which Chromium stamps with both clocks.
   *  Undefined where Chromium reported no handshake request before the frame. */
  readonly at: number | undefined;
  readonly bytes: Uint8Array;
}

export interface RoomProbe {
  readonly process: DispatchProcess;
  readonly context: BrowserContext;
  readonly frames: readonly ProbeFrame[];
  readonly sent: readonly ProbeFrame[];
  readonly closes: readonly WireClose[];
  readonly handshakes: readonly ProbeHandshake[];
  /** Every frame the socket received, timed by Chromium as it took the frame. `frames` is timed by
   *  this process as it handles Playwright's event, which comes later, by tens of milliseconds on
   *  a loaded machine. This record comes off a DevTools session of the probe's own, so it can
   *  trail `frames`. */
  readonly received: readonly ProbeReceipt[];
  scope(): string | undefined;
  failure(): string | undefined;
  synced(): boolean;
  holds(update: Uint8Array): boolean;
  tree(): DocumentJSON;
  state(): Uint8Array;
  close(): Promise<void>;
}

export function frameOf(
  document: string,
  type: number,
  fields: (encoder: Encoder) => void
): number[] {
  const encoder = createEncoder();
  writeVarString(encoder, document);
  writeVarUint(encoder, type);
  fields(encoder);
  return Array.from(toUint8Array(encoder));
}

/**
 *  page has opened the socket; `synced()` says when the room's state has arrived. `query` adds
 *  parameters to the socket's own, such as the capability a page names (`web_capabilities`) and
 *  the count of deletes it read (`delete_count`). A context whose probe could not be opened is
 *  closed before the failure is thrown. */
export async function openRoomProbe(
  browser: Browser,
  process: DispatchProcess,
  artifactId: string,
  login: string,
  query: Readonly<Record<string, string>> = {}
): Promise<RoomProbe> {
  const context = await browser.newContext();
  try {
    return await probeIn(context, process, artifactId, login, query);
  } catch (error) {
    await context.close().catch(() => undefined);
    throw error;
  }
}

async function probeIn(
  context: BrowserContext,
  process: DispatchProcess,
  artifactId: string,
  login: string,
  extra: Readonly<Record<string, string>>
): Promise<RoomProbe> {
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: process }]);
  await signIn(context, login);
  const page = await context.newPage();
  const doc = new Y.Doc();
  const frames: ProbeFrame[] = [];
  const sent: ProbeFrame[] = [];
  const closes: WireClose[] = [];
  const handshakes: ProbeHandshake[] = [];
  const name = `probe-${process}`;
  let scope: string | undefined;
  let failure: string | undefined;
  let socketError: string | undefined;
  let stepTwo = false;
  const decoded = (message: string | Buffer): ProbeFrame => {
    const bytes = frameBytes(message);
    const frame = decodeFrame(typeof message === "string" ? message : bytes);
    return { at: Date.now(), bytes: Buffer.from(bytes).toString("base64"), frame };
  };
  const received = (message: string | Buffer) => {
    const entry = decoded(message);
    frames.push(entry);
    const { frame } = entry;
    if (frame.kind === "malformed") {
      failure ??= `a malformed frame: ${frame.reason}`;
      return;
    }
    if (frame.kind === "auth" && frame.subtype === "authenticated") scope = frame.text;
    if (frame.kind === "auth" && frame.subtype === "permission-denied") {
      failure ??= `the server denied the probe: ${frame.text}`;
    }
    if (frame.kind === "sync" && frame.step !== "step1") {
      try {
        Y.applyUpdate(doc, new Uint8Array(Buffer.from(frame.payload.base64, "base64")));
      } catch (error) {
        failure ??= `a ${frame.step} the probe could not apply: ${String(error)}`;
      }
      if (pendingIn(doc)) failure ??= `a ${frame.step} left the probe's document pending`;
      if (frame.step === "step2") stepTwo = true;
    }
  };
  const created = Promise.withResolvers<void>();
  page.on("websocket", (socket) => {
    if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
    socket.on("framereceived", ({ payload }) => received(payload));
    socket.on("framesent", ({ payload }) => {
      const entry = decoded(payload);
      sent.push(entry);
      if (entry.frame.kind === "malformed") {
        failure ??= `a malformed sent frame: ${entry.frame.reason}`;
      }
    });
    socket.on("socketerror", (error) => {
      socketError ??= String(error);
    });
    created.resolve();
  });
  const devtools = await context.newCDPSession(page);
  devtools.on("Network.webSocketHandshakeResponseReceived", ({ response }) => {
    handshakes.push({ at: Date.now(), status: response.status, statusText: response.statusText });
  });
  // Chromium stamps a socket's frames with its monotonic clock alone, and its handshake request
  // with that clock and the wall clock at once, which places each frame on the wall clock.
  const receipts: ProbeReceipt[] = [];
  let socketRequest: string | undefined;
  let clock: { readonly monotonic: number; readonly wall: number } | undefined;
  devtools.on("Network.webSocketCreated", ({ requestId, url }) => {
    if (new URL(url).pathname.startsWith("/ws/doc/")) socketRequest ??= requestId;
  });
  devtools.on("Network.webSocketWillSendHandshakeRequest", ({ requestId, timestamp, wallTime }) => {
    if (requestId === socketRequest) clock ??= { monotonic: timestamp, wall: wallTime };
  });
  devtools.on("Network.webSocketFrameReceived", ({ requestId, timestamp, response }) => {
    if (requestId !== socketRequest) return;
    receipts.push({
      at: clock === undefined ? undefined : (clock.wall + timestamp - clock.monotonic) * 1000,
      bytes:
        response.opcode === 1
          ? new TextEncoder().encode(response.payloadData)
          : new Uint8Array(Buffer.from(response.payloadData, "base64")),
    });
  });
  await devtools.send("Network.enable");
  await page.exposeBinding(
    "witnessRoomProbeClosed",
    (_source, closed: { readonly code: number; readonly reason: string }) => {
      const means = DOCUMENT_CLOSE_CODES[closed.code];
      closes.push({
        at: Date.now(),
        by: "server",
        code: closed.code,
        connection: name,
        page: name,
        reason: closed.reason,
        unsent: 0,
        ...(means === undefined ? {} : { means }),
      });
      if (stepTwo) return;
      const answer = handshakes.at(-1);
      failure ??=
        answer === undefined
          ? `the observer's socket closed ${closed.code} with no answer to its upgrade`
          : answer.status === 101
            ? `the server took the observer's upgrade, then closed it ${closed.code} unsynced`
            : `the server refused the observer's upgrade: ${answer.status} ${answer.statusText}`;
    }
  );
  await page.goto(PROBE_PAGE);
  const manifest = manifestOf(process);
  const query = schemaQuery(manifest);
  for (const [name, value] of Object.entries(extra)) query.set(name, value);
  const socketPath = `/ws/doc/${encodeURIComponent(artifactId)}?${query}`;
  const token = frameOf(artifactId, MessageType.Auth, (encoder) => {
    writeVarUint(encoder, 0);
    writeVarString(encoder, String(manifest.version));
  });
  const stepOne = frameOf(artifactId, MessageType.Sync, (encoder) => {
    writeVarUint(encoder, 0);
    writeVarUint8Array(encoder, Y.encodeStateVector(doc));
  });
  await page.evaluate(
    ({ address, first }) => {
      const socket = new WebSocket(address);
      socket.binaryType = "arraybuffer";
      socket.addEventListener("open", () => {
        for (const bytes of first) socket.send(new Uint8Array(bytes));
      });
      socket.addEventListener("close", (event) => {
        void window.witnessRoomProbeClosed?.({ code: event.code, reason: event.reason });
      });
      Object.assign(window, { witnessRoomProbe: socket });
    },
    { address: `${baseUrl.replace(/^http/u, "ws")}${socketPath}`, first: [token, stepOne] }
  );
  await created.promise;
  return {
    close: () => context.close(),
    closes,
    context,
    failure: () =>
      failure === undefined || socketError === undefined
        ? failure
        : `${failure} (Chromium: ${socketError})`,
    frames,
    handshakes,
    holds: (update) => containsUpdate(doc, update),
    process,
    received: receipts,
    scope: () => scope,
    sent,
    state: () => Y.encodeStateAsUpdate(doc),
    synced: () => scope !== undefined && stepTwo,
    tree: () => treeOf(doc),
  };
}
