/** The witness's raw room observer: one document socket on one process, opened in a signed-in
 *  browser context pinned to that process, that mounts no editor and sends no content update. It
 *  authenticates as a page does, sends SyncStep1, and rebuilds the room's document in a `Y.Doc`
 *  of its own from the server's SyncStep2 and every update after it, so a run reads what each
 *  room holds while the frames of its writers are held, released or locked out of storage.
 *
 *  The page it runs in is a blank document of the dashboard's origin, which a route answers
 *  without reaching Dispatch, so the socket carries the context's sign-in cookie and origin as a
 *  page's does and is pinned the same way (`dispatch-e2e-process`). The socket is routed
 *  (`routeWebSocket`) so this process speaks for it: the page only opens it. The frames are
 *  Hocuspocus's, as `e2e/acceptance/socket-scope.ts` writes the authentication and
 *  `e2e/visual-guard.ts` reads the sync. Unlike `followServer`, which leaves a frame it cannot read
 *  aside, every frame is decoded strictly (`decodeFrame`): a malformed frame, an update that
 *  leaves the document pending, or a refused authentication fails the probe, and the run carries
 *  that failure as an error, never as an observation. A close the server sends is the room's own
 *  verdict, such as a room outside the schema, and is kept as one (`closes`), with the state the
 *  probe held until then. Every raw frame is kept. The token it sends is the schema version, as
 *  the page's is: public, never a credential. */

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

/** The blank page of the dashboard's origin a probe opens its socket from. */
const PROBE_PAGE = new URL("/__witness/room-probe", baseUrl).href;

/** packages/envoy, whose manifest names this tree's schema, and the directory of B's build. */
const envoyDirectory = fileURLToPath(new URL("../../../envoy", import.meta.url));

/** The schema manifest of `process`'s build: B's own beside `DISPATCH_E2E_BINARY_B`, this tree's
 *  otherwise, as `e2e/cross-build.multiprocess.e2e.ts` reads it. */
function manifestOf(process: DispatchProcess): BlockSchema {
  const path =
    process === "b" && binaryB !== undefined
      ? resolve(dirname(binaryB), "pmdoc", "schema", "blocks.json")
      : resolve(envoyDirectory, "internal", "dispatch", "pmdoc", "schema", "blocks.json");
  const manifest = JSON.parse(readFileSync(path, "utf8")) as BlockSchema;
  return { ...manifest, types: manifest.types ?? [] };
}

/** One frame the probe's server sent, raw and decoded. */
export interface ProbeFrame {
  readonly at: number;
  readonly bytes: string;
  readonly frame: DecodedFrame;
}

export interface RoomProbe {
  readonly process: DispatchProcess;
  /** The signed-in context the probe's page runs in, whose cookies a record must never hold. */
  readonly context: BrowserContext;
  readonly frames: readonly ProbeFrame[];
  readonly closes: readonly WireClose[];
  /** The scope the server's authentication granted, once it has answered. */
  scope(): string | undefined;
  /** Why the probe failed: a malformed frame, an update it could not apply or that left its
   *  document pending, a refused authentication. A close is no failure: it is in `closes`. */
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
function frameOf(document: string, type: number, fields: (encoder: Encoder) => void): number[] {
  const encoder = createEncoder();
  writeVarString(encoder, document);
  writeVarUint(encoder, type);
  fields(encoder);
  return Array.from(toUint8Array(encoder));
}

/** Opens a probe of `artifactId`'s room on `process`, signed in as `login`. It answers once the
 *  page has opened the socket; `synced()` says when the room's state has arrived. */
export async function openRoomProbe(
  browser: Browser,
  process: DispatchProcess,
  artifactId: string,
  login: string
): Promise<RoomProbe> {
  const context: BrowserContext = await browser.newContext();
  await context.addCookies([{ name: processPinCookie, url: baseUrl, value: process }]);
  await signIn(context, login);
  await context.route(PROBE_PAGE, (route) =>
    route.fulfill({ body: "<!doctype html><title>room probe</title>", contentType: "text/html" })
  );
  const page = await context.newPage();
  const doc = new Y.Doc();
  const frames: ProbeFrame[] = [];
  const closes: WireClose[] = [];
  const name = `probe-${process}`;
  let scope: string | undefined;
  let failure: string | undefined;
  let stepTwo = false;
  const routed = Promise.withResolvers<void>();
  // The page's own frames, the token and SyncStep1, reach the server unrouted: no handler reads
  // them, so Playwright forwards them as the page sends them once its socket is open.
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const server = route.connectToServer();
    server.onMessage((received) => {
      const bytes = frameBytes(received);
      const frame = decodeFrame(typeof received === "string" ? received : bytes);
      frames.push({ at: Date.now(), bytes: Buffer.from(bytes).toString("base64"), frame });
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
    });
    server.onClose((code, reason) => {
      const means = code === undefined ? undefined : DOCUMENT_CLOSE_CODES[code];
      closes.push({
        at: Date.now(),
        by: "server",
        connection: name,
        page: name,
        unsent: 0,
        ...(code === undefined ? {} : { code }),
        ...(reason === undefined ? {} : { reason }),
        ...(means === undefined ? {} : { means }),
      });
      void route.close(code === undefined ? {} : { code });
    });
    routed.resolve();
  });
  await page.goto(PROBE_PAGE);
  const manifest = manifestOf(process);
  const query = new URLSearchParams({
    schema_creatable: String(schemaCreatable(manifest)),
    schema_version: String(manifest.version),
  });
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
      Object.assign(window, { witnessRoomProbe: socket });
    },
    { address: `${baseUrl.replace(/^http/u, "ws")}${socketPath}`, first: [token, stepOne] }
  );
  await routed.promise;
  return {
    close: () => context.close(),
    closes,
    context,
    failure: () => failure,
    frames,
    holds: (update) => containsUpdate(doc, update),
    process,
    scope: () => scope,
    state: () => Y.encodeStateAsUpdate(doc),
    synced: () => scope !== undefined && stepTwo,
    tree: () => treeOf(doc),
  };
}
