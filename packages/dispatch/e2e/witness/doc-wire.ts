/** The witness's bridge of a page's document sockets (`/ws/doc/`): it forwards every frame both
 *  ways, holds either direction on request, and logs every frame, admission, close and
 *  navigation of the page, so a record says what each page sent and was sent, when, and on which
 *  connection.
 *
 *  It is the page's only document route. Playwright replaces an earlier `routeWebSocket` with a
 *  later one (`e2e/editor.ts`, `documentTransport`), so a witness page never takes that helper
 *  too. Install it with `installDocWire` before the page's first navigation: only sockets opened
 *  afterwards are routed.
 *
 *  `DocWire` is the gate itself, written against a page end that sends and closes (`WireEnd`) and
 *  a dial that opens the server end, so `e2e/__tests__/witness-gate.test.ts` drives each line of
 *  its state table against a fake socket pair. Each direction is in one of three states:
 *  forwarding (never held), holding, and released. A frame's phase is its direction's: `baseline`
 *  before any hold, `held` when the hold queued it, `released` when the release sent it,
 *  `after-merge` after the release, and `reload` on a connection opened after the harness reloaded
 *  the page. The holds are the page's, so a connection the page opens while one is in force is
 *  held too; a frame still queued when its connection closes is recorded as never sent. While
 *  both directions are held, the gate can also keep the connections the page opens off the
 *  server (`keepOffServer`), so the server holds no socket of the page and relays it nothing
 *  until the gate dials them (`reachServer`).
 *
 *  Each frame is decoded strictly (`decodeFrame`): the sync, update and authentication messages
 *  through `@legion/proof-editor/sync-wire`'s framing, every field bounded by the frame, and no
 *  byte left after the message. A frame that does not decode is logged as malformed, which a
 *  record carries as an error. The authentication token a page sends is its public schema
 *  version (`packages/proof-editor/src/transport.ts`), never a credential: the sign-in rides the
 *  upgrade's `Cookie` header, which no frame carries and nothing here reads. */

import {
  DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE,
  DOCUMENT_NEWER_CONTENT_CLOSE_CODE,
  DOCUMENT_SCHEMA_CLOSE_CODE,
} from "@legion/contracts";
import { MessageType, readField, Y } from "@legion/proof-editor/sync-wire";
import type { Page } from "@playwright/test";
import { createDecoder, type Decoder, readVarInt, readVarUint } from "lib0/decoding";

/** `out` is what the page sends the server, `in` what the server sends the page. */
export type Direction = "out" | "in";

export type Phase = "baseline" | "held" | "released" | "after-merge" | "reload";

/** The Dispatch close codes a record names: the room outside the schema, newer content than the
 *  process reads, and an admission the live fleet withdrew. */
export const DOCUMENT_CLOSE_CODES: Readonly<Record<number, string>> = {
  [DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE]: "admission revoked",
  [DOCUMENT_NEWER_CONTENT_CLOSE_CODE]: "newer content",
  [DOCUMENT_SCHEMA_CLOSE_CODE]: "outside the schema",
};

/** The clock range one client's structs of an update take, `[from, to)`. */
export interface InsertedRange {
  readonly client: number;
  readonly from: number;
  readonly to: number;
}

/** One range an update's delete set names. */
export interface DeletedRange {
  readonly client: number;
  readonly clock: number;
  readonly length: number;
}

/** A Yjs update or state vector a frame carries, summarised: its bytes and what it touches. */
export interface UpdateSummary {
  readonly base64: string;
  readonly bytes: number;
  /** The clients whose structs it carries, each with the clock range it inserts. */
  readonly inserts: readonly InsertedRange[];
  /** The ranges its delete set names. */
  readonly deletes: readonly DeletedRange[];
}

/** One frame of a document socket, decoded. */
export type DecodedFrame =
  | {
      readonly kind: "sync";
      readonly document: string;
      readonly step: "step1" | "step2" | "update";
      /** A state vector for `step1`, an update otherwise. */
      readonly payload: UpdateSummary;
      readonly stateVector?: Readonly<Record<string, number>>;
    }
  | {
      readonly kind: "auth";
      readonly document: string;
      readonly subtype: "token" | "permission-denied" | "authenticated";
      /** The token (the page's schema version), the refusal's reason or the scope granted. */
      readonly text: string;
    }
  | { readonly kind: "awareness"; readonly document: string; readonly bytes: number }
  | { readonly kind: "query-awareness"; readonly document: string }
  | { readonly kind: "sync-status"; readonly document: string; readonly applied: boolean }
  /** A Hocuspocus Stateless message and the text it carries. */
  | { readonly kind: "stateless"; readonly document: string; readonly text: string }
  | { readonly kind: "other"; readonly document: string; readonly type: number }
  | { readonly kind: "malformed"; readonly reason: string };

const strictText = new TextDecoder("utf-8", { fatal: true });

function readText(decoder: Decoder): string {
  return strictText.decode(readField(decoder));
}

/** Refuses a message that leaves bytes after its last field, or read past its end. */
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

/** The bytes of `message` as Playwright hands a socket frame over. */
export function frameBytes(message: string | Buffer): Uint8Array {
  return typeof message === "string"
    ? new TextEncoder().encode(message)
    : new Uint8Array(message.buffer, message.byteOffset, message.byteLength);
}

/** What a Yjs v1 update inserts and deletes, read with Yjs's own decoder, which throws on an
 *  update it cannot read. */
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

/** Decodes one document frame strictly: `<document><message type><message>` (Hocuspocus's
 *  framing), every length-prefixed field bounded by the frame (`readField`), the sync payload
 *  read by Yjs, and no byte after the message. A frame that breaks any of these is `malformed`,
 *  with the reason. A text frame is malformed too: the document socket speaks binary frames. */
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
      case MessageType.Stateless: {
        const text = readText(decoder);
        finished(decoder, "a stateless message");
        return { document, kind: "stateless", text };
      }
      default:
        return { document, kind: "other", type };
    }
  } catch (error) {
    return { kind: "malformed", reason: error instanceof Error ? error.message : String(error) };
  }
}

/** The Yjs update a decoded frame carries, where it carries one: a SyncStep2 or an update. */
export function updateOf(frame: DecodedFrame): Uint8Array | undefined {
  return frame.kind === "sync" && frame.step !== "step1"
    ? new Uint8Array(Buffer.from(frame.payload.base64, "base64"))
    : undefined;
}

/** One frame the wire saw. */
export interface WireFrame {
  readonly page: string;
  readonly connection: string;
  readonly direction: Direction;
  /** Milliseconds since the epoch. */
  readonly at: number;
  readonly phase: Phase;
  readonly bytes: string;
  readonly frame: DecodedFrame;
  /** For a frame the hold queued, what became of it; for a frame the release sent, its place in
   *  the queue, from 0. */
  fate?: "queued" | "released" | "never sent";
  readonly place?: number;
}

/** One sync message a connection was sent, as an order's events name it. */
export interface AnswerMessage {
  readonly step: "step2" | "update";
  readonly bytes: number;
  readonly inserts: readonly InsertedRange[];
  readonly deletes: readonly DeletedRange[];
}

/** How a page took another writer's step on one connection: each sync message the connection was
 *  sent up to and including its first SyncStep2, which ends the room's answer to the page's
 *  SyncStep1; each Stateless message it was sent by then; and the first of those sync messages
 *  that carries a struct the step inserts (`copyAt`) and the first that names every range the
 *  step deletes (`deleteAt`), -1 where none does. */
export interface AnswerTaking {
  readonly messages: readonly AnswerMessage[];
  readonly stateless: readonly string[];
  readonly copyAt: number;
  readonly deleteAt: number;
}

/** How the page took `step`, another writer's updates, from the frames `frames` holds that
 *  `connection` was sent (`AnswerTaking`). */
export function answerTaking(
  frames: readonly WireFrame[],
  connection: string,
  step: readonly UpdateSummary[]
): AnswerTaking {
  const messages: AnswerMessage[] = [];
  const stateless: string[] = [];
  for (const { connection: on, direction, frame } of frames) {
    if (on !== connection || direction !== "in") continue;
    if (frame.kind === "stateless") stateless.push(frame.text);
    if (frame.kind !== "sync" || frame.step === "step1") continue;
    const { bytes, deletes, inserts } = frame.payload;
    messages.push({ bytes, deletes, inserts, step: frame.step });
    if (frame.step === "step2") break;
  }
  const inserted = step.flatMap(({ inserts }) => inserts);
  const deleted = step.flatMap(({ deletes }) => deletes);
  const copyAt = messages.findIndex(({ inserts }) =>
    inserts.some((range) =>
      inserted.some(
        (own) => own.client === range.client && range.from < own.to && own.from < range.to
      )
    )
  );
  const deleteAt =
    deleted.length === 0
      ? -1
      : messages.findIndex(({ deletes }) =>
          deleted.every((own) =>
            deletes.some(
              (range) =>
                range.client === own.client &&
                range.clock <= own.clock &&
                own.clock + own.length <= range.clock + range.length
            )
          )
        );
  return { copyAt, deleteAt, messages, stateless };
}

/** One close of a connection: by the side that closed it, or the harness's sever, which is never
 *  a server refusal, with its code and reason. */
export interface WireClose {
  readonly page: string;
  readonly connection: string;
  readonly by: "server" | "page" | "harness";
  readonly at: number;
  readonly code?: number;
  readonly reason?: string;
  /** What Dispatch's code means, where it is one of the document's own. */
  readonly means?: string;
  /** How many frames the hold still queued for the connection, never sent. */
  readonly unsent: number;
}

/** The scope the server's authentication granted a connection: `read-write` or `readonly`, or
 *  `denied` with the reason. */
export interface WireAdmission {
  readonly page: string;
  readonly connection: string;
  readonly at: number;
  readonly scope: string;
  readonly phase: Phase;
}

/** One full load of the page: by the harness (a navigation or reload it made) or by the page
 *  itself, such as the reload a page makes after Dispatch refuses its document. */
export interface WireNavigation {
  readonly page: string;
  readonly at: number;
  readonly url: string;
  readonly by: "harness" | "page";
}

/** One side of a routed socket: the page's mock or the server-side socket. */
export interface WireEnd {
  send(message: string | Buffer): void;
  close(options: { code?: number; reason?: string }): unknown;
}

/** One routed connection's handlers. */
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
  /** Opens the server end, once: when the page opens the link, or at `reachServer` for a link
   *  the wire kept off the server, which has no server end until then. */
  readonly dial: () => WireEnd;
  server: WireEnd | undefined;
  readonly reload: boolean;
  open: boolean;
}

type DirectionState = "forwarding" | "holding" | "released";

/** One release of a direction: when it ran and how many queued frames it sent. */
export interface WireRelease {
  readonly direction: Direction;
  readonly at: number;
  readonly sent: number;
}

/** A close code the browser lets a script send: 1000, or one of 3000 to 4999. Any other code a
 *  page's socket closed with (1001, 1005, 1006) closes the server's side with none. */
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
  private offServer = false;

  constructor(
    readonly page: string,
    private readonly clock: () => number = Date.now
  ) {}

  /** Whether `direction` is held now. */
  holding(direction: Direction): boolean {
    return this.state[direction] === "holding";
  }

  /** The frames the hold of `direction` queues now. */
  queued(direction: Direction): readonly WireFrame[] {
    return this.queues[direction].map((item) => item.entry);
  }

  /** The connection the page opened last, or undefined before its first. */
  current(): string | undefined {
    return this.links.at(-1)?.id;
  }

  /** Starts queuing `direction`'s frames, on every connection open now and every later one. */
  hold(direction: Direction): void {
    this.state[direction] = "holding";
  }

  /** Keeps each link the page opens from now off the server: the page's end opens, and the server
   *  end is dialled only at `reachServer`, so the server holds no socket of the page and relays it
   *  nothing meanwhile. Both directions must be held, so that what the page writes waits in the
   *  hold. */
  keepOffServer(): void {
    if (!this.holding("out") || !this.holding("in")) {
      throw new Error(
        `${this.page}'s wire keeps a link off the server only while it holds both ways`
      );
    }
    this.offServer = true;
  }

  /** Dials the server end of each open link kept off the server, and of each later link as the
   *  page opens it. Answers the links it dialled. */
  reachServer(): string[] {
    this.offServer = false;
    const dialled: string[] = [];
    for (const link of this.links) {
      if (!link.open || link.server !== undefined) continue;
      link.server = link.dial();
      dialled.push(link.id);
    }
    return dialled;
  }

  /** Closes each open link with 1012 on the page side and records it as a harness close, never a
   *  server refusal. The server end is a real browser WebSocket, which cannot send 1012, so it is
   *  closed without a code (as `sendable` requires). Marking the link closed before either end is
   *  closed keeps the callbacks from relabelling it. Its queues become never sent and its holds
   *  stay in force for the reconnect. Answers how many links were severed. */
  async sever(): Promise<number> {
    const links = this.links.filter((link) => link.open);
    const options = { code: 1012, reason: "witness transport blip" };
    for (const link of links) this.closed(link, "harness", options.code, options.reason);
    await Promise.all(links.flatMap((link) => [link.page.close(options), link.server?.close({})]));
    return links.length;
  }

  /** Sends what `direction`'s hold queued, in order, each logged `released` with its place, and
   *  forwards that direction from then on. A frame of a connection that closed meanwhile was
   *  recorded as never sent at the close. Answers how many frames it sent. The outgoing frames
   *  wait while the wire keeps links off the server, which has no end to take them. */
  release(direction: Direction): number {
    if (direction === "out" && this.offServer) {
      throw new Error(
        `${this.page}'s outgoing frames were released while its links were off the server`
      );
    }
    this.state[direction] = "released";
    let sent = 0;
    for (const [place, item] of this.queues[direction].splice(0).entries()) {
      if (!item.connection.open) continue;
      const to = direction === "out" ? item.connection.server : item.connection.page;
      if (to === undefined) throw new Error(`${item.connection.id} has no server end`);
      to.send(item.message);
      item.entry.fate = "released";
      this.log(item.connection, direction, item.message, "released", place);
      sent += 1;
    }
    this.releases.push({ at: this.clock(), direction, sent });
    return sent;
  }

  /** Says the page's next full load is the harness's own, made by a navigation it is about to
   *  start: every other load is the page's. */
  expectNavigation(): void {
    this.harnessNavigations += 1;
  }

  /** Marks every connection the page opens from now as one of a reload. */
  markReload(): void {
    this.reloading = true;
  }

  /** Records one full load of the page at `url`. */
  navigated(url: string): void {
    const by = this.harnessNavigations > 0 ? "harness" : "page";
    if (by === "harness") this.harnessNavigations -= 1;
    this.navigations.push({ at: this.clock(), by, page: this.page, url });
  }

  /** Routes one connection the page opened, between its page end and the server end `dial`
   *  opens, which it dials now unless the wire keeps links off the server (`keepOffServer`). */
  connect(page: WireEnd, dial: () => WireEnd): WireConnection {
    const link: Link = {
      dial,
      id: `${this.page}#${this.links.length + 1}`,
      open: true,
      page,
      reload: this.reloading,
      server: this.offServer ? undefined : dial(),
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
    const to = direction === "out" ? link.server : link.page;
    if (to === undefined) throw new Error(`${link.id} has no server end`);
    to.send(message);
  }

  private closed(
    link: Link,
    by: WireClose["by"],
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
    } else if (by === "page") {
      void link.server?.close(sendable(code) ? { code, ...why } : {});
    }
  }
}

/** Installs a `DocWire` named `label` as `page`'s one document route, and records each full load
 *  of the page. Call it before the page's first navigation. */
export async function installDocWire(page: Page, label: string): Promise<DocWire> {
  const wire = new DocWire(label);
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const connection = wire.connect(
      { close: (options) => route.close(options), send: (message) => route.send(message) },
      () => {
        const server = route.connectToServer();
        server.onMessage((message) => connection.serverFrame(message));
        server.onClose((code, reason) => connection.serverClosed(code, reason));
        return {
          close: (options) => server.close(options),
          send: (message) => server.send(message),
        };
      }
    );
    route.onMessage((message) => connection.pageFrame(message));
    route.onClose((code, reason) => connection.pageClosed(code, reason));
  });
  page.on("domcontentloaded", () => wire.navigated(page.url()));
  return wire;
}
