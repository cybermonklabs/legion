/** The witness's raw room observer: one document socket on one process, opened in a signed-in
 *  browser context pinned to that process, that mounts no editor and sends no content update. It
 *  authenticates as a page does, sends SyncStep1, and rebuilds the room's document in a `Y.Doc`
 *  of its own from the server's SyncStep2 and every update after it, so a run reads what each
 *  room holds while the frames of its writers are held, released or locked out of storage.
 *
 *  The page it runs in is the process's own `/healthz` answer, a document of the dashboard's
 *  origin that runs no script of its own, so the socket carries the context's sign-in cookie and
 *  origin as a page's does and is pinned the same way (`dispatch-e2e-process`). A page a route
 *  fulfilled came from no server, and its socket to the harness failed before the upgrade reached
 *  any server: the Go server logged no request, the page's socket never opened behind the
 *  round-robin proxy, which answers every upgrade itself, and the page saw a bare 1006. The
 *  page's own `WebSocket` opens the socket, with no `routeWebSocket` between the page and the
 *  server, and this process reads every frame the socket sends and receives off the browser's
 *  network events, so what the record says the observer sent is what crossed the network. The
 *  upgrade's HTTP answer is read over Chromium's DevTools protocol (`handshakes`), and a failure
 *  the browser reports for the socket off its `socketerror` event, since either reaches the page
 *  as a bare 1006 with no reason. The frames are Hocuspocus's, as
 *  `e2e/acceptance/socket-scope.ts` writes the authentication and `e2e/visual-guard.ts` reads
 *  the sync. Unlike `followServer`, which leaves a frame it cannot read aside, every frame is
 *  decoded strictly (`decodeFrame`): a malformed frame, an update that leaves the document
 *  pending, a refused authentication, or a socket that ended before the room's state arrived
 *  fails the probe, and the run carries that failure as an error, never as an observation. A
 *  close the server sends after the state arrived is the room's own verdict, such as a room
 *  outside the schema, and is kept as one (`closes`), with the state the probe held until then.
 *  Every raw frame is kept. The token it sends is the schema version, as the page's is: public,
 *  never a credential. */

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
    /** What the room probe's page calls as its socket closes (`openRoomProbe`). */
    witnessRoomProbeClosed?: (closed: {
      readonly code: number;
      readonly reason: string;
    }) => Promise<void>;
  }
}

/** The document of the dashboard's origin a probe opens its socket from: the server's own health
 *  answer, which every process serves above its dashboard and API routes and which mounts nothing. */
const PROBE_PAGE = new URL("/healthz", baseUrl).href;

/** packages/envoy, whose manifest names this tree's schema, and the directory of B's build. */
const envoyDirectory = fileURLToPath(new URL("../../../envoy", import.meta.url));

/** The schema manifest of `process`'s build: B's own beside `DISPATCH_E2E_BINARY_B`, this tree's
 *  otherwise, as `e2e/cross-build.multiprocess.e2e.ts` reads it. */
export function manifestOf(process: DispatchProcess): BlockSchema {
  const path =
    process === "b" && binaryB !== undefined
      ? resolve(dirname(binaryB), "pmdoc", "schema", "blocks.json")
      : resolve(envoyDirectory, "internal", "dispatch", "pmdoc", "schema", "blocks.json");
  const manifest = JSON.parse(readFileSync(path, "utf8")) as BlockSchema;
  return { ...manifest, types: manifest.types ?? [] };
}

/** The schema admission query sent by a raw reader of this manifest's document room. */
export function schemaQuery(manifest: BlockSchema): URLSearchParams {
  return new URLSearchParams({
    schema_creatable: String(schemaCreatable(manifest)),
    schema_version: String(manifest.version),
  });
}

/** One frame the probe's socket received or sent, raw and decoded. */
export interface ProbeFrame {
  readonly at: number;
  readonly bytes: string;
  readonly frame: DecodedFrame;
}

/** The HTTP answer the server gave one upgrade of the probe's socket: 101 where it accepted it. */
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
  /** The signed-in context the probe's page runs in, whose cookies a record must never hold. */
  readonly context: BrowserContext;
  readonly frames: readonly ProbeFrame[];
  /** Every frame the observer sent, as the network carried it. */
  readonly sent: readonly ProbeFrame[];
  readonly closes: readonly WireClose[];
  /** The server's answer to the socket's upgrade. */
  readonly handshakes: readonly ProbeHandshake[];
  /** Every frame the socket received, timed by Chromium as it took the frame. `frames` is timed by
   *  this process as it handles Playwright's event, which comes later, by tens of milliseconds on
   *  a loaded machine. This record comes off a DevTools session of the probe's own, so it can
   *  trail `frames`. */
  readonly received: readonly ProbeReceipt[];
  /** The scope the server's authentication granted, once it has answered. */
  scope(): string | undefined;
  /** Why the probe failed: a malformed frame, an update it could not apply or that left its
   *  document pending, a refused authentication, or a socket that ended before the room's state
   *  arrived, with the upgrade's answer. A close after that state arrived is no failure: it is in
   *  `closes`. */
  failure(): string | undefined;
  /** Whether the probe has its scope and has applied the server's SyncStep2. */
  synced(): boolean;
  /** Whether the room's document, as the probe rebuilt it, holds all of `update`. */
  holds(update: Uint8Array): boolean;
  tree(): DocumentJSON;
  /** The room's document as one Yjs update. */
  state(): Uint8Array;
  close(): Promise<void>;
}

/** One Hocuspocus frame of `document`: its name, the message type, then what `fields` writes. */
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

/** Opens a probe of `artifactId`'s room on `process`, signed in as `login`. It answers once the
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

/** The probe `openRoomProbe` answers, opened in `context`, which the probe's `close` closes. */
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
  // Chromium's own account of a socket it failed, which the page's close event never carries.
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
    // Read when asked: the browser's error and the page's close arrive in either order.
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
