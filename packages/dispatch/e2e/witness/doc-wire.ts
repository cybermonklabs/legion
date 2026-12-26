import {
  DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE,
  DOCUMENT_NEWER_CONTENT_CLOSE_CODE,
  DOCUMENT_SCHEMA_CLOSE_CODE,
} from "@legion/contracts";
import { MessageType, readField, Y } from "@legion/proof-editor/sync-wire";
import type { Page } from "@playwright/test";
import { createDecoder, type Decoder, readVarInt, readVarUint } from "lib0/decoding";
import { type ClientClockRange, carriesClocks, updateClocks } from "../document-frames";

export type Direction = "out" | "in";

export type Phase = "baseline" | "held" | "released" | "after-merge" | "reload";

export const DOCUMENT_CLOSE_CODES: Readonly<Record<number, string>> = {
  [DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE]: "admission revoked",
  [DOCUMENT_NEWER_CONTENT_CLOSE_CODE]: "newer content",
  [DOCUMENT_SCHEMA_CLOSE_CODE]: "outside the schema",
};

export interface InsertedRange {
  readonly client: number;
  readonly from: number;
  readonly to: number;
}

export interface DeletedRange {
  readonly client: number;
  readonly clock: number;
  readonly length: number;
}

export interface UpdateSummary {
  readonly base64: string;
  readonly bytes: number;
  readonly inserts: readonly InsertedRange[];
  readonly deletes: readonly DeletedRange[];
}

export type SyncFrame = {
  readonly kind: "sync";
  readonly document: string;
  readonly step: "step1" | "step2" | "update";
  readonly payload: UpdateSummary;
  readonly stateVector?: Readonly<Record<string, number>>;
};

export type DecodedFrame =
  | SyncFrame
  | {
      readonly kind: "auth";
      readonly document: string;
      readonly subtype: "token" | "permission-denied" | "authenticated";
      readonly text: string;
    }
  | { readonly kind: "awareness"; readonly document: string; readonly bytes: number }
  | { readonly kind: "query-awareness"; readonly document: string }
  | { readonly kind: "sync-status"; readonly document: string; readonly applied: boolean }
  | { readonly kind: "other"; readonly document: string; readonly type: number }
  | { readonly kind: "malformed"; readonly reason: string };

const strictText = new TextDecoder("utf-8", { fatal: true });

function readText(decoder: Decoder): string {
  return strictText.decode(readField(decoder));
}

function finished(decoder: Decoder, what: string): void {
  const left = decoder.arr.length - decoder.pos;
  if (left !== 0) {
    const where = left > 0 ? `${left} byte(s) after the message` : `${-left} byte(s) short`;
    throw new RangeError(`${what}: ${where}, of ${decoder.arr.length}`);
  }
}

function base64(bytes: Uint8Array): string {
  return Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString("base64");
}

export function frameBytes(message: string | Buffer): Uint8Array {
  return typeof message === "string"
    ? new TextEncoder().encode(message)
    : new Uint8Array(message.buffer, message.byteOffset, message.byteLength);
}

export function summariseUpdate(update: Uint8Array): UpdateSummary {
  const { ds, structs } = Y.decodeUpdate(update);
  const inserts = new Map<number, { from: number; to: number }>();
  for (const struct of structs) {
    const { client, clock } = struct.id;
    const range = inserts.get(client);
    const end = clock + struct.length;
    if (range === undefined) inserts.set(client, { from: clock, to: end });
    else inserts.set(client, { from: Math.min(range.from, clock), to: Math.max(range.to, end) });
  }
  const deletes: DeletedRange[] = [];
  for (const [client, items] of ds.clients) {
    for (const item of items) deletes.push({ client, clock: item.clock, length: item.len });
  }
  return {
    base64: base64(update),
    bytes: update.length,
    deletes,
    inserts: [...inserts].map(([client, range]) => ({ client, ...range })),
  };
}

export function decodeFrame(message: string | Uint8Array): DecodedFrame {
  if (typeof message === "string") {
    return { kind: "malformed", reason: "a text frame on a binary document socket" };
  }
  try {
    const decoder = createDecoder(message);
    const document = readText(decoder);
    const type = readVarUint(decoder);
    switch (type) {
      case MessageType.Sync: {
        const subtype = readVarUint(decoder);
        const payload = readField(decoder);
        finished(decoder, "a sync message");
        if (subtype === 0) {
          const vector = Y.decodeStateVector(payload);
          return {
            document,
            kind: "sync",
            payload: { base64: base64(payload), bytes: payload.length, deletes: [], inserts: [] },
            stateVector: Object.fromEntries(vector),
            step: "step1",
          };
        }
        if (subtype !== 1 && subtype !== 2) {
          throw new RangeError(`a sync message of subtype ${subtype}, which y-protocols has not`);
        }
        return {
          document,
          kind: "sync",
          payload: summariseUpdate(payload),
          step: subtype === 1 ? "step2" : "update",
        };
      }
      case MessageType.Auth: {
        const subtype = readVarUint(decoder);
        const text = readText(decoder);
        finished(decoder, "an authentication message");
        const names = ["token", "permission-denied", "authenticated"] as const;
        const named: (typeof names)[number] | undefined = names[subtype];
        if (named === undefined) {
          throw new RangeError(`an authentication message of subtype ${subtype}`);
        }
        return { document, kind: "auth", subtype: named, text };
      }
      case MessageType.Awareness: {
        const update = readField(decoder);
        finished(decoder, "an awareness message");
        return { bytes: update.length, document, kind: "awareness" };
      }
      case MessageType.QueryAwareness:
        finished(decoder, "a query-awareness message");
        return { document, kind: "query-awareness" };
      case MessageType.SyncStatus: {
        const applied = readVarInt(decoder) === 1;
        finished(decoder, "a sync-status message");
        return { applied, document, kind: "sync-status" };
      }
      default:
        return { document, kind: "other", type };
    }
  } catch (error) {
    return { kind: "malformed", reason: error instanceof Error ? error.message : String(error) };
  }
}

export function updateOf(frame: DecodedFrame): Uint8Array | undefined {
  return frame.kind === "sync" && frame.step !== "step1"
    ? new Uint8Array(Buffer.from(frame.payload.base64, "base64"))
    : undefined;
}

export function syncCarriesClocks(frame: SyncFrame, ranges: readonly ClientClockRange[]): boolean {
  if (frame.step === "step1") return false;
  const contents = updateClocks(Buffer.from(frame.payload.base64, "base64"));
  return ranges.some((range) => carriesClocks(contents, range));
}

function itemText(item: Y.GC | Y.Item | Y.Skip): string | undefined {
  return item instanceof Y.Item && item.content instanceof Y.ContentString
    ? item.content.str
    : undefined;
}

export function textItemsInUpdate(
  bytes: Uint8Array
): { client: number; clock: number; text: string }[] {
  const items: { client: number; clock: number; text: string }[] = [];
  for (const item of Y.decodeUpdate(bytes).structs) {
    const text = itemText(item);
    if (text !== undefined) {
      const { client, clock } = item.id;
      items.push({ client, clock, text });
    }
  }
  return items;
}

export function textInUpdate(update: Uint8Array): string {
  let text = "";
  for (const item of Y.decodeUpdate(update).structs) text += itemText(item) ?? "";
  return text;
}

export function updateText(frame: DecodedFrame): string {
  const update = updateOf(frame);
  return update === undefined ? "" : textInUpdate(update);
}

export interface PageDocumentSocket {
  readonly url: URL;
  readonly openedAt: number;
  readonly sent: { readonly at: number; readonly frame: DecodedFrame }[];
  readonly received: DecodedFrame[];
}

export function watchDocumentSockets(page: Page, id: string): PageDocumentSocket[] {
  const sockets: PageDocumentSocket[] = [];
  const decode = (payload: string | Buffer): DecodedFrame => {
    const frame = decodeFrame(typeof payload === "string" ? payload : frameBytes(payload));
    return frame.kind === "auth" && frame.subtype === "token" ? { ...frame, text: "" } : frame;
  };
  page.on("websocket", (socket) => {
    const url = new URL(socket.url());
    if (url.pathname !== `/ws/doc/${id}`) return;
    const watched: PageDocumentSocket = { openedAt: Date.now(), received: [], sent: [], url };
    sockets.push(watched);
    socket.on("framesent", ({ payload }) =>
      watched.sent.push({ at: Date.now(), frame: decode(payload) })
    );
    socket.on("framereceived", ({ payload }) => watched.received.push(decode(payload)));
  });
  return sockets;
}

declare global {
  interface Window {
    __earlierDocumentSends?: {
      hold: () => void;
      release: () => number;
    };
  }
}

export async function installEarlierDocumentSendHold(page: Page, id: string): Promise<void> {
  await page.addInitScript((pathname) => {
    const send = WebSocket.prototype.send;
    const queued: { socket: WebSocket; data: Parameters<WebSocket["send"]>[0] }[] = [];
    let holding = false;
    WebSocket.prototype.send = function (data) {
      if (holding && new URL(this.url).pathname === pathname) {
        queued.push({ data, socket: this });
      } else {
        send.call(this, data);
      }
    };
    window.__earlierDocumentSends = {
      hold: () => {
        holding = true;
      },
      release: () => {
        holding = false;
        let sent = 0;
        for (const { socket, data } of queued.splice(0)) {
          if (socket.readyState !== WebSocket.OPEN) continue;
          send.call(socket, data);
          sent++;
        }
        return sent;
      },
    };
  }, `/ws/doc/${id}`);
}

export type AuthenticationOutcome =
  | { readonly kind: "authenticated"; readonly scope: string }
  | { readonly kind: "permission-denied"; readonly reason: string };

export function authenticationOutcome(
  socket: PageDocumentSocket | undefined,
  id: string
): AuthenticationOutcome | undefined {
  if (socket === undefined) return undefined;
  for (const frame of socket.received) {
    if (frame.kind !== "auth" || frame.document !== id) continue;
    if (frame.subtype === "authenticated") return { kind: "authenticated", scope: frame.text };
    if (frame.subtype === "permission-denied") {
      return { kind: "permission-denied", reason: frame.text };
    }
  }
  return undefined;
}

export function authenticationScope(
  socket: PageDocumentSocket | undefined,
  id: string
): string | undefined {
  if (socket === undefined) return undefined;
  for (const frame of socket.received) {
    if (frame.kind === "auth" && frame.subtype === "authenticated" && frame.document === id) {
      return frame.text;
    }
  }
  return undefined;
}

export function sentChanges(socket: PageDocumentSocket | undefined, id: string): SyncFrame[] {
  const changes: SyncFrame[] = [];
  if (socket === undefined) return changes;
  for (const { frame } of socket.sent) {
    if (frame.kind === "malformed") {
      throw new Error(`UNKNOWN: could not decode a sent document frame: ${frame.reason}`);
    }
    if (frame.kind === "sync" && frame.document === id && frame.step !== "step1") {
      changes.push(frame);
    }
  }
  return changes;
}

export function syncReceipts(socket: PageDocumentSocket | undefined, id: string) {
  if (socket === undefined) return [];
  const receipts = sentChanges(socket, id).map(
    (frame): { frame: SyncFrame; applied: boolean | undefined } => ({ frame, applied: undefined })
  );
  // The server answers Update and SyncStep2 in send order. A close can cut off the tail.
  let index = 0;
  for (const frame of socket.received) {
    if (frame.kind === "malformed") {
      throw new Error(`UNKNOWN: could not decode a received document frame: ${frame.reason}`);
    }
    if (frame.kind !== "sync-status" || frame.document !== id) continue;
    const receipt = receipts[index++];
    if (receipt === undefined) {
      throw new Error(`UNKNOWN: more SyncStatus frames than sent changes for document ${id}`);
    }
    receipt.applied = frame.applied;
  }
  return receipts;
}

export function authenticatedWritable(socket: PageDocumentSocket): boolean {
  return (
    socket.sent.some(({ frame }) => frame.kind === "auth" && frame.subtype === "token") &&
    socket.received.some(
      (frame) =>
        frame.kind === "auth" && frame.subtype === "authenticated" && frame.text === "read-write"
    )
  );
}

export function hasWritableSyncExchange(socket: PageDocumentSocket, id: string): boolean {
  return (
    authenticatedWritable(socket) &&
    socket.received.some(
      (frame) => frame.kind === "sync" && frame.document === id && frame.step === "step1"
    ) &&
    sentChanges(socket, id).some((frame) => frame.step === "step2")
  );
}

export interface WireFrame {
  readonly page: string;
  readonly connection: string;
  readonly direction: Direction;
  readonly at: number;
  readonly phase: Phase;
  readonly bytes: string;
  readonly frame: DecodedFrame;
  fate?: "queued" | "released" | "never sent";
  readonly place?: number;
}

export interface WireClose {
  readonly page: string;
  readonly connection: string;
  readonly by: "server" | "page";
  readonly at: number;
  readonly code?: number;
  readonly reason?: string;
  readonly means?: string;
  readonly unsent: number;
}

export interface WireAdmission {
  readonly page: string;
  readonly connection: string;
  readonly at: number;
  readonly scope: string;
  readonly phase: Phase;
}

export interface WireNavigation {
  readonly page: string;
  readonly at: number;
  readonly url: string;
  readonly by: "harness" | "page";
}

export interface WireEnd {
  send(message: string | Buffer): void;
  close(options: { code?: number; reason?: string }): unknown;
}

export interface WireConnection {
  readonly id: string;
  pageFrame(message: string | Buffer): void;
  serverFrame(message: string | Buffer): void;
  pageClosed(code: number | undefined, reason: string | undefined): void;
  serverClosed(code: number | undefined, reason: string | undefined): void;
}

interface Queued {
  readonly connection: Link;
  readonly message: string | Buffer;
  readonly entry: WireFrame;
}

interface Link {
  readonly id: string;
  readonly page: WireEnd;
  readonly server: WireEnd;
  readonly reload: boolean;
  open: boolean;
}

type DirectionState = "forwarding" | "holding" | "released";

export interface WireRelease {
  readonly direction: Direction;
  readonly at: number;
  readonly sent: number;
}

function sendable(code: number | undefined): code is number {
  return code === 1000 || (code !== undefined && code >= 3000 && code <= 4999);
}

export class DocWire {
  readonly frames: WireFrame[] = [];
  readonly closes: WireClose[] = [];
  readonly admissions: WireAdmission[] = [];
  readonly navigations: WireNavigation[] = [];
  readonly releases: WireRelease[] = [];
  private readonly state: Record<Direction, DirectionState> = {
    in: "forwarding",
    out: "forwarding",
  };
  private readonly queues: Record<Direction, Queued[]> = { in: [], out: [] };
  private readonly links: Link[] = [];
  private reloading = false;
  private harnessNavigations = 0;

  constructor(
    readonly page: string,
    private readonly clock: () => number = Date.now
  ) {}

  holding(direction: Direction): boolean {
    return this.state[direction] === "holding";
  }

  queued(direction: Direction): readonly WireFrame[] {
    return this.queues[direction].map((item) => item.entry);
  }

  current(): string | undefined {
    return this.links.at(-1)?.id;
  }

  hold(direction: Direction): void {
    this.state[direction] = "holding";
  }

  release(direction: Direction): number {
    this.state[direction] = "released";
    let sent = 0;
    for (const [place, item] of this.queues[direction].splice(0).entries()) {
      if (!item.connection.open) continue;
      const to = direction === "out" ? item.connection.server : item.connection.page;
      to.send(item.message);
      item.entry.fate = "released";
      this.log(item.connection, direction, item.message, "released", place);
      sent += 1;
    }
    this.releases.push({ at: this.clock(), direction, sent });
    return sent;
  }

  expectNavigation(): void {
    this.harnessNavigations += 1;
  }

  markReload(): void {
    this.reloading = true;
  }

  navigated(url: string): void {
    const by = this.harnessNavigations > 0 ? "harness" : "page";
    if (by === "harness") this.harnessNavigations -= 1;
    this.navigations.push({ at: this.clock(), by, page: this.page, url });
  }

  connect(page: WireEnd, server: WireEnd): WireConnection {
    const link: Link = {
      id: `${this.page}#${this.links.length + 1}`,
      open: true,
      page,
      reload: this.reloading,
      server,
    };
    this.links.push(link);
    return {
      id: link.id,
      pageClosed: (code, reason) => this.closed(link, "page", code, reason),
      pageFrame: (message) => this.frame(link, "out", message),
      serverClosed: (code, reason) => this.closed(link, "server", code, reason),
      serverFrame: (message) => this.frame(link, "in", message),
    };
  }

  private phase(link: Link, direction: Direction): Phase {
    if (link.reload) return "reload";
    return this.state[direction] === "released" ? "after-merge" : "baseline";
  }

  private log(
    link: Link,
    direction: Direction,
    message: string | Buffer,
    phase: Phase,
    place?: number
  ): WireFrame {
    const bytes = frameBytes(message);
    const entry: WireFrame = {
      at: this.clock(),
      bytes: base64(bytes),
      connection: link.id,
      direction,
      frame: decodeFrame(typeof message === "string" ? message : bytes),
      page: this.page,
      phase,
      ...(place === undefined ? {} : { place }),
    };
    this.frames.push(entry);
    return entry;
  }

  private frame(link: Link, direction: Direction, message: string | Buffer): void {
    if (!link.open) return;
    const held = this.state[direction] === "holding" && !link.reload;
    const entry = this.log(link, direction, message, held ? "held" : this.phase(link, direction));
    const { frame } = entry;
    if (direction === "in" && frame.kind === "auth" && frame.subtype !== "token") {
      this.admissions.push({
        at: entry.at,
        connection: link.id,
        page: this.page,
        phase: entry.phase,
        scope: frame.subtype === "authenticated" ? frame.text : `denied: ${frame.text}`,
      });
    }
    if (held) {
      entry.fate = "queued";
      this.queues[direction].push({ connection: link, entry, message });
      return;
    }
    (direction === "out" ? link.server : link.page).send(message);
  }

  private closed(
    link: Link,
    by: "server" | "page",
    code: number | undefined,
    reason: string | undefined
  ): void {
    if (!link.open) return;
    link.open = false;
    let unsent = 0;
    for (const direction of ["out", "in"] as const) {
      const queue = this.queues[direction];
      for (const item of queue.filter((candidate) => candidate.connection === link)) {
        item.entry.fate = "never sent";
        unsent += 1;
      }
      this.queues[direction] = queue.filter((candidate) => candidate.connection !== link);
    }
    const means = code === undefined ? undefined : DOCUMENT_CLOSE_CODES[code];
    const coded = code === undefined ? {} : { code };
    const why = reason === undefined ? {} : { reason };
    this.closes.push({
      at: this.clock(),
      by,
      connection: link.id,
      page: this.page,
      unsent,
      ...coded,
      ...why,
      ...(means === undefined ? {} : { means }),
    });
    if (by === "server") {
      void link.page.close({ ...coded, ...why });
    } else {
      void link.server.close(sendable(code) ? { code, ...why } : {});
    }
  }
}

export async function installDocWire(page: Page, label: string): Promise<DocWire> {
  const wire = new DocWire(label);
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const server = route.connectToServer();
    const connection = wire.connect(
      { close: (options) => route.close(options), send: (message) => route.send(message) },
      { close: (options) => server.close(options), send: (message) => server.send(message) }
    );
    route.onMessage((message) => connection.pageFrame(message));
    server.onMessage((message) => connection.serverFrame(message));
    route.onClose((code, reason) => connection.pageClosed(code, reason));
    server.onClose((code, reason) => connection.serverClosed(code, reason));
  });
  page.on("domcontentloaded", () => wire.navigated(page.url()));
  return wire;
}
