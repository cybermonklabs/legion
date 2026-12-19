/** The document transport a real-stack row proxies, in a module of its own rather than in
 *  `e2e/editor.ts`: it routes `/ws/doc/` itself, and stubbed spec files import helpers of
 *  `editor.ts`, while no module a stubbed spec file reaches may answer a route (row 2 of
 *  `e2e/__tests__/stub-answers-inventory.test.ts`). Only real-stack spec files import this one. */
import { MessageType } from "@legion/proof-editor/sync-wire";
import type { Page, WebSocketRoute } from "@playwright/test";
import {
  type ClientClockRange,
  carriesClocks,
  type DocumentFrame,
  documentFrame,
} from "./document-frames";

/** The greatest frame index `transport` has seen so far, or -1 before any: a row counts sends
 *  after it. Each side's frames are kept in the order their indexes were given, so the last of
 *  each is its greatest. */
export function lastFrameIndex(transport: DocumentTransport): number {
  return Math.max(
    -1,
    transport.clientFrames().at(-1)?.index ?? -1,
    transport.serverFrames().at(-1)?.index ?? -1
  );
}

/** One close of a routed document socket: who closed it (the server, the page, or the
 *  transport's `sever()`) with the code and reason it closed with. */
export interface DocumentSocketClose {
  readonly socket: number;
  readonly by: "server" | "page" | "sever";
  readonly code?: number;
  readonly reason?: string;
}

/** What `documentTransport` answers. */
export interface DocumentTransport {
  hold(): void;
  holdServerFrames(): void;
  release(): Promise<void>;
  releaseServerFrames(): Promise<void>;
  sever(): Promise<void>;
  /** Every close of a routed socket, in the order they happened, each recorded on the side that
   *  closed first: a server's close carries the code and reason the page is handed. */
  closes(): readonly DocumentSocketClose[];
  /** Every frame the page wrote on a routed socket, in order, across reconnects and reloads: a
   *  frame a hold keeps from the server included, since the page sent it. */
  clientFrames(): readonly DocumentFrame[];
  /** Every frame the server sent on a routed socket, in the order it sent them: an
   *  acknowledgement still kept from the page included. */
  serverFrames(): readonly DocumentFrame[];
  /** Holds from now each frame the page writes that `select` takes, on whichever socket, and
   *  forwards every other one as it comes. The page's pending sync matches the server's
   *  acknowledgements to its SyncStep2 and Update frames in the order it wrote them, so the
   *  server's acknowledgement of a frame that overtook a held one is kept from the page until
   *  the acknowledgement of every frame the page wrote before it on that socket has reached it:
   *  each acknowledgement reaches the page in the place of the frame it answers, and none is
   *  made up. A row that waits for a later frame while an earlier one is held reads the server's
   *  side (`serverFrames()`), since the page's waits for that acknowledgement. */
  holdClientFrames(select: (frame: DocumentFrame) => boolean): void;
  /** The frames held now, in the order the page wrote them. */
  heldClientFrames(): readonly DocumentFrame[];
  /** Stops holding and sends each held frame once, in the order the page wrote them, on the
   *  socket it came on. A frame whose socket has closed since is dropped, never sent on the
   *  socket that replaced it: the page sends what it holds again on its own after a reconnect.
   *  With `next`, holds from then on what `next` takes, as `holdClientFrames(next)` would, with
   *  no frame between the release and that hold. */
  releaseClientFrames(next?: (frame: DocumentFrame) => boolean): Promise<{
    readonly sent: readonly DocumentFrame[];
    readonly dropped: readonly DocumentFrame[];
  }>;
  /** Sends each held frame `select` takes once, in the order the page wrote them, on the socket
   *  it came on, and goes on holding every other one in that order; the hold itself stays as it
   *  is. A frame whose socket has closed since is dropped, as `releaseClientFrames` drops it. A
   *  frame it sends overtakes the held frames the page wrote before it on that socket, and its
   *  acknowledgement reaches the page only after theirs, as `holdClientFrames` says. */
  sendHeldClientFrames(select: (frame: DocumentFrame) => boolean): Promise<{
    readonly sent: readonly DocumentFrame[];
    readonly dropped: readonly DocumentFrame[];
  }>;
  /** How many SyncStep2 and Update frames the page wrote after the frame numbered `after` (all
   *  of them without it) carry a struct of `range`: each send of an edit, by the clocks its
   *  structs have. It throws for a frame among them it cannot read, which it cannot count. */
  clientSendCounts(
    range: ClientClockRange,
    after?: number
  ): { readonly update: number; readonly step2: number };
}

/**
 * Proxies the document transport so a test owns its connections. `sever()` closes the ones it
 * made, the way a network blip or a server restart does, and the client reconnects. With
 * `holding`, or after `hold()`, new connections are held rather than connected, so the editor
 * does not sync: the open document reports no layout and every anchored card is still stacked at
 * the top of the margin, which is the state the link's hold exists for, and a reconnect after
 * `sever()` waits. `release()` connects what is held and anything that arrives afterwards.
 * `holdServerFrames()` holds only tag-8 server acknowledgements on connected routes, while still
 * applying each client update to the server. `holdClientFrames()` holds the frames the page
 * writes that it selects and forwards the others, and the transport keeps every frame it saw in
 * either direction (`clientFrames()`, `serverFrames()`). Install it before the page's first
 * navigation: only sockets opened afterwards are routed, and Playwright has no fallthrough for
 * WebSocket routes.
 */
export async function documentTransport(
  page: Page,
  { holding = false }: { holding?: boolean } = {}
): Promise<DocumentTransport> {
  /** One routed socket. `closed` once either side closed it or `sever()` did, after which
   *  nothing more is sent on it. `pending` is what the page wrote before the socket connected;
   *  `unanswered` is each SyncStep2 and Update the page wrote on it, in that order, whose
   *  acknowledgement has not reached the page; `forwarded` is those of them the server has, in
   *  the order it got them, which is the order it answers them in; `answers` is each
   *  acknowledgement the server sent that waits for an earlier frame's to reach the page. */
  interface Socket {
    readonly id: number;
    readonly route: WebSocketRoute;
    server?: WebSocketRoute;
    closed: boolean;
    closeForwarded: boolean;
    readonly pending: DocumentFrame[];
    readonly unanswered: DocumentFrame[];
    readonly forwarded: DocumentFrame[];
    readonly answers: Map<DocumentFrame, string | Buffer>;
  }
  const connects: (() => void)[] = [];
  const heldServerFrames: { message: string | Buffer; route: WebSocketRoute }[] = [];
  const heldClientFrames: { frame: DocumentFrame; socket: Socket }[] = [];
  const clientFrames: DocumentFrame[] = [];
  const serverFrames: DocumentFrame[] = [];
  const live: Socket[] = [];
  const closes: DocumentSocketClose[] = [];
  let selectClientFrame: ((frame: DocumentFrame) => boolean) | undefined;
  let holdingServerFrames = false;
  let releasing = !holding;
  let nextSocket = 0;
  let nextFrame = 0;
  /** Sends a page frame to the server, or keeps it until `socket` connects; false for a closed
   *  socket. */
  const send = (socket: Socket, frame: DocumentFrame): boolean => {
    if (socket.closed) return false;
    if (socket.server === undefined) {
      socket.pending.push(frame);
      return true;
    }
    if (frame.sync === "step2" || frame.sync === "update") socket.forwarded.push(frame);
    socket.server.send(frame.message);
    return true;
  };
  /** Hands the page a frame the server sent, or keeps a held acknowledgement for later. */
  const deliver = (socket: Socket, message: string | Buffer, acknowledgement: boolean) => {
    if (acknowledgement && holdingServerFrames) {
      heldServerFrames.push({ message, route: socket.route });
      return;
    }
    socket.route.send(message);
  };
  await page.routeWebSocket(/\/ws\/doc\//u, (route) => {
    const id = nextSocket++;
    const socket: Socket = {
      answers: new Map(),
      closeForwarded: false,
      closed: false,
      forwarded: [],
      id,
      pending: [],
      route,
      unanswered: [],
    };
    /** Marks the socket closed `by` one side with `code` and `reason`, and records the close
     *  unless the other side's came first: true when it is the close, which its caller then
     *  forwards to the other side. */
    const closedBy = (
      by: "page" | "server",
      code: number | undefined,
      reason: string | undefined
    ): boolean => {
      socket.closed = true;
      socket.pending.length = 0;
      if (socket.closeForwarded) return false;
      socket.closeForwarded = true;
      closes.push({ by, code, reason, socket: id });
      return true;
    };
    // A close handler replaces Playwright's own forwarding of a close, so each side's handler
    // forwards the close to the other as Playwright would, with its code and reason, and records
    // it: whichever side closed first is the close, and the other side's handler then finds it
    // forwarded. A socket never connected is closed on the page's side alone.
    route.onClose((code, reason) => {
      if (closedBy("page", code, reason)) void (socket.server ?? route).close({ code, reason });
    });
    route.onMessage((message) => {
      const frame = documentFrame(message, "page", nextFrame++, id);
      clientFrames.push(frame);
      if (frame.sync === "step2" || frame.sync === "update") socket.unanswered.push(frame);
      if (selectClientFrame?.(frame) === true) heldClientFrames.push({ frame, socket });
      else send(socket, frame);
    });
    const connect = () => {
      if (socket.closed) return;
      const server = route.connectToServer();
      socket.server = server;
      live.push(socket);
      server.onClose((code, reason) => {
        if (!closedBy("server", code, reason)) return;
        void route.close({
          ...(code === undefined ? {} : { code }),
          ...(reason === undefined ? {} : { reason }),
        });
      });
      server.onMessage((message) => {
        const frame = documentFrame(message, "server", nextFrame++, id);
        serverFrames.push(frame);
        if (frame.type !== MessageType.SyncStatus) {
          deliver(socket, message, false);
          return;
        }
        const answered = socket.forwarded.shift();
        if (answered === undefined) {
          deliver(socket, message, true);
          return;
        }
        socket.answers.set(answered, message);
        for (let first = socket.unanswered[0]; first !== undefined; first = socket.unanswered[0]) {
          const answer = socket.answers.get(first);
          if (answer === undefined) break;
          socket.answers.delete(first);
          socket.unanswered.shift();
          deliver(socket, answer, true);
        }
      });
      // The page's sync messages are buffered rather than dropped while its connection is held:
      // the provider sends its first one the moment the socket opens, and a connection that
      // misses it never syncs at all.
      for (const frame of socket.pending.splice(0)) send(socket, frame);
    };
    if (releasing) connect();
    else connects.push(connect);
  });
  return {
    clientFrames: () => clientFrames,
    serverFrames: () => serverFrames,
    closes: () => closes,
    holdClientFrames: (select) => {
      selectClientFrame = select;
    },
    heldClientFrames: () => heldClientFrames.map(({ frame }) => frame),
    releaseClientFrames: async (next) => {
      selectClientFrame = next;
      const sent: DocumentFrame[] = [];
      const dropped: DocumentFrame[] = [];
      for (const { frame, socket } of heldClientFrames.splice(0)) {
        (send(socket, frame) ? sent : dropped).push(frame);
      }
      return { dropped, sent };
    },
    sendHeldClientFrames: async (select) => {
      const sent: DocumentFrame[] = [];
      const dropped: DocumentFrame[] = [];
      const kept: typeof heldClientFrames = [];
      for (const held of heldClientFrames.splice(0)) {
        const { frame, socket } = held;
        // `select` is the caller's predicate over a frame this transport already holds: it reads
        // no page, so its one answer is the whole answer.
        if (select(frame)) (send(socket, frame) ? sent : dropped).push(frame);
        else kept.push(held);
      }
      heldClientFrames.push(...kept);
      return { dropped, sent };
    },
    clientSendCounts: (range, after = -1) => {
      let update = 0;
      let step2 = 0;
      for (const frame of clientFrames) {
        if (frame.index <= after) continue;
        if (frame.unreadable !== undefined) {
          throw new Error(`frame ${frame.index} cannot be read: ${frame.unreadable}`);
        }
        if (!carriesClocks(frame, range)) continue;
        if (frame.sync === "update") update++;
        if (frame.sync === "step2") step2++;
      }
      return { step2, update };
    },
    hold: () => {
      releasing = false;
    },
    holdServerFrames: () => {
      holdingServerFrames = true;
    },
    release: async () => {
      releasing = true;
      for (const connectHeld of connects.splice(0)) {
        connectHeld();
      }
    },
    releaseServerFrames: async () => {
      holdingServerFrames = false;
      for (const { message, route } of heldServerFrames.splice(0)) {
        route.send(message);
      }
    },
    sever: async () => {
      for (const socket of live.splice(0)) {
        if (!socket.closed) {
          closes.push({ by: "sever", code: 1012, reason: "transport blip", socket: socket.id });
        }
        socket.closed = true;
        await socket.route.close({ code: 1012, reason: "transport blip" });
      }
    },
  };
}
