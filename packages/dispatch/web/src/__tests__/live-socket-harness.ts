import { spyOn } from "bun:test";
import type { AgentsLiveBody, CredentialRequestsLiveBody, InboxLiveBody } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import type { LiveList } from "../api/live-list-projection";
import { RECONNECT_SPREAD_MS } from "../api/live-socket";
import { deliveryRunQuery, deliveryTimelineQuery } from "../api/queries";
import type {
  AgentStateRow,
  CredentialPendingResponse,
  CredentialPendingRow,
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryRunDetail,
  DeliveryTimelineWithMeasures,
  InboxRow,
  LiveClientFrame,
  LiveError,
  LiveServerFrame,
  LiveSubscribe,
  LiveUnsubscribe,
  LiveView,
} from "../api/types";
import { KEYS, ORDERS } from "../features/delivery/lib/applyDelta";
import { type ServedAgents, servedAgents } from "./agents-live";

type Listener = (event: Event) => void;

/** How long the page waits before it reconnects after `FakeLiveSocket.restart`: its draw of the
 *  first reconnect's spread, taken near the spread's start. Not 0, a timer Bun's fake clock does
 *  not always fire. */
export const RESTART_RECONNECT_MS = 10;

/** What a fake socket does of its own (`installFakeLiveSockets`). */
interface FakeSocketBehaviour {
  /** Answers a `credential_requests` subscribe at once with a snapshot of no requests. */
  readonly answersCredentialRequests: boolean;
  /** Opens a moment after the page makes it, as a Dispatch that takes every socket does, rather
   *  than waiting for the test's `open`. */
  readonly opensAtOnce: boolean;
  /** Told each frame the page sends, once it is recorded. */
  readonly heard: ((socket: FakeLiveSocket, frame: LiveClientFrame) => void) | undefined;
}

/** A WebSocket the test drives: `open`, `receive` and `drop` act as the server; `sent` is every
 *  frame the page sent. `close`, called by the page, only records its code, as a browser fires its
 *  close event later and the page has already let the socket go. A `credential_requests`
 *  subscribe is answered at once with a snapshot of no requests, as a broker with none for the
 *  reader answers, unless the test said otherwise (`installFakeLiveSockets`). */
export class FakeLiveSocket {
  readyState = 0;
  readonly sent: LiveClientFrame[] = [];
  closedWith: number | undefined;
  private readonly listeners = new Map<string, Set<Listener>>();

  constructor(
    readonly url: string,
    registry: FakeLiveSocket[],
    private readonly behaviour: FakeSocketBehaviour
  ) {
    registry.push(this);
    // The page listens on the socket once it has made it, in the same task.
    if (behaviour.opensAtOnce) {
      queueMicrotask(() => {
        if (this.readyState === 0) this.open();
      });
    }
  }

  addEventListener(type: string, listener: Listener): void {
    let set = this.listeners.get(type);
    if (set === undefined) {
      set = new Set();
      this.listeners.set(type, set);
    }
    set.add(listener);
  }

  removeEventListener(type: string, listener: Listener): void {
    this.listeners.get(type)?.delete(listener);
  }

  send(data: string): void {
    if (this.readyState !== 1) throw new Error(`sent on a socket in state ${this.readyState}`);
    const frame = JSON.parse(data) as LiveClientFrame;
    this.sent.push(frame);
    if (
      this.behaviour.answersCredentialRequests &&
      frame.type === "subscribe" &&
      frame.view.kind === "credential_requests"
    ) {
      this.receive(listSnapshotFrame(frame.sub, NO_CREDENTIAL_REQUESTS));
    }
    this.behaviour.heard?.(this, frame);
  }

  close(code = 1000): void {
    this.readyState = 3;
    this.closedWith = code;
  }

  open(): void {
    this.readyState = 1;
    this.emit("open", new Event("open"));
  }

  receive(frame: LiveServerFrame): void {
    this.emit("message", new MessageEvent("message", { data: JSON.stringify(frame) }));
  }

  /** The server or the network ends the connection; before `open`, the handshake failed. */
  drop(code = 1006): void {
    this.readyState = 3;
    this.emit("close", Object.assign(new Event("close"), { code }));
  }

  /** Dispatch restarts under this socket (close 1012). The page reconnects within the first
   *  attempt's spread, `reconnectDelayMs(0)`; the draw here is `RESTART_RECONNECT_MS` into it, so
   *  its next socket opens once that much time has passed, on the test's clock or the real one. */
  restart(): void {
    const random = spyOn(Math, "random").mockReturnValue(
      RESTART_RECONNECT_MS / RECONNECT_SPREAD_MS
    );
    try {
      this.drop(1012);
    } finally {
      random.mockRestore();
    }
  }

  /** The browser reports a connection error before it has delivered a close event. */
  fail(): void {
    this.emit("error", new Event("error"));
  }

  /** The subscribe frames sent, in order. */
  subscribes(): LiveSubscribe[] {
    return this.sent.filter((frame): frame is LiveSubscribe => frame.type === "subscribe");
  }

  /** The unsubscribe frames sent, in order. */
  unsubscribes(): LiveUnsubscribe[] {
    return this.sent.filter((frame): frame is LiveUnsubscribe => frame.type === "unsubscribe");
  }

  /** The subscribe frame sent last for a view of `kind`. */
  subscribed(kind: LiveView["kind"]): LiveSubscribe {
    const frame = this.subscribes()
      .filter((sent) => sent.view.kind === kind)
      .at(-1);
    if (frame === undefined) throw new Error(`no ${kind} subscription was sent`);
    return frame;
  }

  private emit(type: string, event: Event): void {
    for (const listener of this.listeners.get(type) ?? []) listener(event);
  }
}

/** The fake sockets a test installed: every one the page opened, in order, the last of them, and
 *  the restore that puts the real WebSocket back. */
export interface FakeLiveSockets {
  readonly sockets: FakeLiveSocket[];
  latest(): FakeLiveSocket;
  /** Add a server for another kind without replacing the socket the test drives. */
  onSend(heard: (socket: FakeLiveSocket, frame: LiveClientFrame) => void): () => void;
  restore(): void;
}

let activeSockets: FakeLiveSockets | undefined;

/** Replaces `WebSocket` with FakeLiveSocket until `restore`. `latest` is the socket the page
 *  opened last. `answerCredentialRequests: false` leaves a `credential_requests` subscribe
 *  unanswered, for a test that answers it itself; `opensAtOnce` opens each socket a moment after
 *  the page makes it; `heard` is told each frame the page sends. */
export function installFakeLiveSockets(
  options: {
    readonly answerCredentialRequests?: boolean;
    readonly opensAtOnce?: boolean;
    readonly heard?: (socket: FakeLiveSocket, frame: LiveClientFrame) => void;
  } = {}
): FakeLiveSockets {
  const original = globalThis.WebSocket;
  const previous = activeSockets;
  const handlers = new Set<(socket: FakeLiveSocket, frame: LiveClientFrame) => void>();
  const sockets: FakeLiveSocket[] = [];
  const behaviour: FakeSocketBehaviour = {
    answersCredentialRequests: options.answerCredentialRequests ?? true,
    opensAtOnce: options.opensAtOnce ?? false,
    heard: (socket, frame) => {
      options.heard?.(socket, frame);
      for (const handler of handlers) handler(socket, frame);
    },
  };
  globalThis.WebSocket = class extends FakeLiveSocket {
    constructor(url: string | URL) {
      super(String(url), sockets, behaviour);
    }
  } as unknown as typeof WebSocket;
  const installed: FakeLiveSockets = {
    sockets,
    latest: () => {
      const socket = sockets.at(-1);
      if (socket === undefined) throw new Error("no live socket was opened");
      return socket;
    },
    onSend(heard) {
      handlers.add(heard);
      return () => {
        handlers.delete(heard);
      };
    },
    restore: () => {
      globalThis.WebSocket = original;
      activeSockets = previous;
    },
  };
  activeSockets = installed;
  return installed;
}

/** What a page holds after a snapshot that names no revision; a test that sends no delta never
 *  reads them. */
const NO_REVS: DeliveryLiveRevs = { items: {}, maps: {}, counts: {}, fields: {} };

/** Dispatch's first answer to subscription `sub`: `body`, as of change `seq`. */
export function snapshotFrame(
  sub: string,
  body: DeliveryLiveBody,
  options: { seq?: string; changedAt?: string | null } = {}
): DeliveryLiveSnapshot {
  return {
    type: "snapshot",
    sub,
    seq: options.seq ?? "1",
    changed_at: options.changedAt ?? null,
    body,
    revs: NO_REVS,
  };
}

/** Dispatch refusing subscription `sub` with the code the matching GET route would answer. */
export function errorFrame(sub: string, code: string, message: string): LiveError {
  return { type: "error", sub, code, message };
}

/** The rows each list view's body sends, by the list's name: a `credential_requests` view's
 *  `pending` and an `inbox` view's `asks`. */
interface ListRows {
  readonly agents: AgentStateRow;
  readonly pending: CredentialPendingRow;
  readonly asks: InboxRow;
}

/** No credential requests, as a broker with none for the reader answers: what a fake socket
 *  answers a `credential_requests` subscribe with unless the test said otherwise. */
const NO_CREDENTIAL_REQUESTS: CredentialRequestsLiveBody = {
  pending: [],
  total: 0,
  broker: "answered",
};

/** The revision this harness gives each row a frame of `seq` sends: the seq at a revision's
 *  width, so each frame moves the revisions of the rows it sends. */
function revision(seq: string): string {
  return seq.padStart(16, "0");
}

/** Dispatch's first answer to list subscription `sub`: `body`, with a revision for each row of its
 *  list. A list view counts its own subscription's frames, 1 at a snapshot, and reads no change
 *  log, so its `changed_at` is null. */
export function listSnapshotFrame(
  sub: string,
  body: AgentsLiveBody | CredentialRequestsLiveBody | InboxLiveBody,
  options: { seq?: string } = {}
): DeliveryLiveSnapshot {
  const seq = options.seq ?? "1";
  const items =
    "agents" in body
      ? { agents: Object.fromEntries(body.agents.map((row) => [row.session_id, revision(seq)])) }
      : "asks" in body
        ? { asks: Object.fromEntries(body.asks.map((ask) => [KEYS.asks(ask), revision(seq)])) }
        : {
            pending: Object.fromEntries(
              (body.pending ?? []).map((request) => [KEYS.pending(request), revision(seq)])
            ),
          };
  return {
    type: "snapshot",
    sub,
    seq,
    changed_at: null,
    body,
    revs: { items, maps: {}, counts: {}, fields: {} },
  };
}

/** Dispatch's frame `seq` of list subscription `sub`: the rows of `list` that came or changed,
 *  whole, each with a revision of its own, the ids of the rows that left, and the fields `set`
 *  replaces whole. */
export function listDeltaFrame<L extends keyof ListRows>(
  sub: string,
  seq: string,
  list: L,
  changes: {
    readonly upsert?: readonly ListRows[L][];
    readonly remove?: readonly string[];
    readonly set?: Readonly<Record<string, unknown>>;
    readonly maps?: DeliveryLiveDelta["maps"];
  }
): DeliveryLiveDelta {
  const upsert = [...(changes.upsert ?? [])];
  const remove = [...(changes.remove ?? [])];
  const key = KEYS[list] as (row: ListRows[L]) => string;
  const revs: Record<string, string | null> = {};
  for (const row of upsert) revs[key(row)] = revision(seq);
  for (const id of remove) revs[id] = null;
  return {
    type: "delta",
    sub,
    seq,
    changed_at: null,
    set: changes.set ?? {},
    items: { [list]: { upsert, remove } } as DeliveryLiveDelta["items"],
    maps: changes.maps ?? {},
    counts: {},
    revs: { items: { [list]: revs } },
  };
}

/** A list kind a test drives in place of a page's: `credential_requests`, its body under its own
 *  key, projected into a read of the test's own that no page draws. Its fallback stands for the
 *  route: it counts each read of it and answers `fallback`. */
export function credentialTestList(fallback: CredentialPendingResponse = { pending: [] }): {
  readonly list: LiveList<"pending", CredentialPendingResponse | null>;
  routeReads(): number;
} {
  let reads = 0;
  return {
    list: {
      view: { kind: "credential_requests" },
      list: "pending",
      bodyQuery: { queryKey: ["live", "credential_requests"] },
      readQuery: { queryKey: ["test", "credential-pending"] },
      toRead: (body, rows) => (body.pending === null ? null : { pending: rows }),
      rowsOf: (read) => read?.pending ?? [],
      fallback: () => {
        reads += 1;
        return Promise.resolve(fallback);
      },
    },
    routeReads: () => reads,
  };
}

/** `credentialTestList`'s twin for the `inbox` kind, whose read is the rows themselves. */
export function inboxTestList(fallback: InboxRow[] = []): {
  readonly list: LiveList<"asks", InboxRow[]>;
  routeReads(): number;
} {
  let reads = 0;
  return {
    list: {
      view: { kind: "inbox" },
      list: "asks",
      bodyQuery: { queryKey: ["live", "inbox"] },
      readQuery: { queryKey: ["test", "inbox"] },
      toRead: (_body, rows) => rows,
      rowsOf: (read) => read,
      fallback: () => {
        reads += 1;
        return Promise.resolve(fallback);
      },
    },
    routeReads: () => reads,
  };
}

/** What Dispatch holds for one list view a page's test stands in for, and the frames it sends of
 *  it (`serveListViews`). `Held` is what the view's body says: the rows, or for the credential
 *  requests `null` where Dispatch has no broker. */
export interface ServedList<Held> {
  /** What Dispatch holds from now on: what the next subscribe of the view is answered with, and
   *  each frame `send` sends. A function is read each time, so a test's own record of what
   *  Dispatch holds - one a write's answer changes - is what the view reads. Sends no frame. */
  serve(held: Held | (() => Held)): void;
  /** What Dispatch holds now. */
  served(): Held;
  /** Dispatch reads the view again, holding `held` from now on where it is given: each
   *  subscription of the view on an open socket gets one delta of the rows that came or changed
   *  since the last frame it was sent and the ids that left - none where nothing moved - inside
   *  `act`, which waits for the frame's landing. */
  send(held?: Held): Promise<void>;
  /** Dispatch cuts the view's list at its first `rows` from now on, as it cuts the Inbox's at 500,
   *  and the body's `total` counts every row it holds. Sends no frame. */
  bound(rows: number): void;
  /** Dispatch answers nothing of the view from now on, as a read of it still out: a subscribe
   *  waits, and `send` sends nothing, until `release`. */
  hold(): void;
  /** Dispatch answers what `hold` held back, as it holds now: each subscribe that waited gets its
   *  snapshot, and each other subscription the delta `send` sends, inside `act`. */
  release(): Promise<void>;
  /** Every subscribe of the view the page sent, across its sockets, in order. */
  subscribes(): LiveSubscribe[];
  /** How many frames Dispatch sent of the view, snapshots and deltas. */
  frames(): number;
}

/** The reader's credential requests as Dispatch holds them (`serveListViews`): a `ServedList`,
 *  and whether Dispatch's last read of its broker failed. */
export interface ServedCredentials extends ServedList<readonly CredentialPendingRow[] | null> {
  /** Dispatch's reads of the broker fail from now on (`true`), or answer again (`false`): its view
   *  keeps the rows it held and says the broker is `unavailable`. Sends no frame. */
  brokerUnavailable(unavailable: boolean): void;
}

/** Dispatch's two list views on every socket a page opens (`serveListViews`). */
export interface ServedListViews {
  readonly sockets: FakeLiveSockets;
  readonly agents: ServedAgents;
  /** The Inbox's rows (`inbox`), none until a test serves some. */
  readonly inbox: ServedList<readonly InboxRow[]>;
  /** The reader's credential requests (`credential_requests`), none until a test serves some. */
  readonly credentials: ServedCredentials;
  restore(): void;
}

/** One list view's subscription Dispatch answers: the socket it is on, the `seq` of the last frame
 *  it was sent, and what that frame left the page holding - each row's JSON by its id, whether the
 *  body's list was `null`, and the body's other fields as JSON. */
interface ServedSubscription {
  readonly socket: FakeLiveSocket;
  readonly sub: string;
  seq: number;
  sent: Map<string, string>;
  none: boolean;
  fields: string;
}

/** One served list view's own side: its kind, its list, its body for what it holds, and the
 *  frames and subscriptions it answers. */
function servedList<L extends keyof ListRows>(
  kind: "inbox" | "credential_requests",
  list: L,
  bodyOf: (rows: ListRows[L][] | null, total: number) => CredentialRequestsLiveBody | InboxLiveBody
) {
  const key = KEYS[list] as (row: ListRows[L]) => string;
  const order = ORDERS[list] as (a: ListRows[L], b: ListRows[L]) => number;
  type Held = readonly ListRows[L][] | null;
  let source: () => Held = () => [];
  let bound = Number.POSITIVE_INFINITY;
  let frames = 0;
  const subscriptions: ServedSubscription[] = [];
  const subscribes: LiveSubscribe[] = [];
  const sorted = () => {
    const held = source();
    return held === null ? null : [...held].sort(order).slice(0, bound);
  };
  const sentOf = (rows: ListRows[L][] | null) =>
    new Map((rows ?? []).map((row) => [key(row), JSON.stringify(row)]));
  const serve = (held: Held | (() => Held)) => {
    if (typeof held === "function") {
      source = held;
    } else {
      const rows = held === null ? null : [...held];
      source = () => rows;
    }
  };
  /** The body's fields beside its list, which a delta sends whole. */
  const fieldsOf = (body: Record<string, unknown>) =>
    Object.fromEntries(Object.entries(body).filter(([field]) => field !== list));
  /** The delta that brings `subscription` from what it was last sent to what Dispatch holds,
   *  `all` sending every row held whether it moved or not (a resume's answer); undefined where
   *  nothing moved. */
  const deltaFor = (subscription: ServedSubscription, all: boolean) => {
    const rows = sorted();
    const upsert = (rows ?? []).filter(
      (row) => all || subscription.sent.get(key(row)) !== JSON.stringify(row)
    );
    const ids = new Set((rows ?? []).map(key));
    const remove = [...subscription.sent.keys()].filter((id) => !ids.has(id));
    const toggled = (rows === null) !== subscription.none;
    const body = bodyOf(rows, source()?.length ?? 0) as unknown as Record<string, unknown>;
    const fields = fieldsOf(body);
    const moved =
      toggled ||
      upsert.length > 0 ||
      remove.length > 0 ||
      JSON.stringify(fields) !== subscription.fields;
    if (!all && !moved) return undefined;
    subscription.seq += 1;
    subscription.sent = sentOf(rows);
    subscription.none = rows === null;
    subscription.fields = JSON.stringify(fields);
    frames += 1;
    // A broker that came or went replaces the list whole.
    return listDeltaFrame(subscription.sub, String(subscription.seq), list, {
      upsert: rows === null ? [] : upsert,
      remove,
      set: toggled ? body : fields,
    });
  };
  let holding = false;
  const waiting: { readonly socket: FakeLiveSocket; readonly frame: LiveSubscribe }[] = [];
  /** Answers the page's subscribe `frame` on `socket`: a resume with one delta against the rows
   *  the page holds, as Dispatch answers every one, and else a snapshot. */
  const answer = (socket: FakeLiveSocket, frame: LiveSubscribe) => {
    if (frame.resume !== undefined && "revs" in frame.resume) {
      const resumed = frame.resume.revs.items?.[list] ?? {};
      const subscription: ServedSubscription = {
        socket,
        sub: frame.sub,
        seq: Number(frame.resume.seq),
        sent: new Map(Object.keys(resumed).map((id) => [id, ""])),
        none: false,
        fields: "",
      };
      subscriptions.push(subscription);
      const delta = deltaFor(subscription, true);
      if (delta !== undefined) socket.receive(delta);
      return;
    }
    const rows = sorted();
    const body = bodyOf(rows, source()?.length ?? 0);
    subscriptions.push({
      socket,
      sub: frame.sub,
      seq: 1,
      sent: sentOf(rows),
      none: rows === null,
      fields: JSON.stringify(fieldsOf(body as unknown as Record<string, unknown>)),
    });
    frames += 1;
    socket.receive(listSnapshotFrame(frame.sub, body));
  };
  /** Each subscription on an open socket gets the delta that brings it to what Dispatch holds. */
  const sendDeltas = () => {
    for (const subscription of subscriptions) {
      if (subscription.socket.readyState !== 1) continue;
      const delta = deltaFor(subscription, false);
      if (delta !== undefined) subscription.socket.receive(delta);
    }
  };
  return {
    /** A frame of the page's on `socket`: a subscribe of this view is answered, an unsubscribe
     *  forgets its subscription. */
    heard(socket: FakeLiveSocket, frame: LiveClientFrame) {
      if (frame.type === "unsubscribe") {
        const at = subscriptions.findIndex((one) => one.socket === socket && one.sub === frame.sub);
        if (at !== -1) subscriptions.splice(at, 1);
        const held = waiting.findIndex(
          (one) => one.socket === socket && one.frame.sub === frame.sub
        );
        if (held !== -1) waiting.splice(held, 1);
        return;
      }
      if (frame.type !== "subscribe" || frame.view.kind !== kind) return;
      subscribes.push(frame);
      if (holding) waiting.push({ frame, socket });
      else answer(socket, frame);
    },
    served: (): Held => source(),
    serve,
    async send(held?: Held) {
      if (held !== undefined) serve(held);
      if (holding) return;
      await act(async () => sendDeltas());
    },
    bound: (rows: number) => {
      bound = rows;
    },
    hold: () => {
      holding = true;
    },
    async release() {
      holding = false;
      await act(async () => {
        for (const { frame, socket } of waiting.splice(0)) {
          if (socket.readyState === 1) answer(socket, frame);
        }
        sendDeltas();
      });
    },
    subscribes: () => [...subscribes],
    frames: () => frames,
  };
}

let activeViews: ServedListViews | undefined;

/** Ends the list views a row served (`serveListViews`), if any: the preload runs it after every
 *  row (`setup.ts`), since a hook registered here would belong to the first test file that imports
 *  this module. */
export function restoreServedListViews(): void {
  activeViews?.restore();
}

/**
 * Dispatch's list views as a page's test stands in for Dispatch: every socket the page opens
 * opens a moment after it is made, and each `inbox` or `credential_requests` subscribe is answered
 * with a snapshot of what Dispatch holds then (`ServedList.serve`), in Dispatch's order; a resume
 * with one delta. `send` is Dispatch reading a view again after a write. Until `restore`.
 */
export function serveListViews(): ServedListViews {
  if (activeViews !== undefined) return activeViews;
  const inbox = servedList("inbox", "asks", (rows, total) => ({ asks: rows ?? [], total }));
  let brokerDown = false;
  const credentials = servedList("credential_requests", "pending", (rows, total) => ({
    pending: rows,
    total,
    broker: rows === null ? "none" : brokerDown ? "unavailable" : "answered",
  }));
  const agents = servedAgents();
  // Agent-stream tests drive opening and reconnecting themselves. Attach these list kinds to
  // their existing fake socket rather than silently replacing the socket they control.
  const ownsSockets = activeSockets === undefined;
  const sockets =
    activeSockets ??
    installFakeLiveSockets({
      answerCredentialRequests: false,
      opensAtOnce: true,
    });
  const stop = sockets.onSend((socket, frame) => {
    inbox.heard(socket, frame);
    credentials.heard(socket, frame);
    agents.heard(socket, frame);
  });
  activeViews = {
    sockets,
    agents,
    inbox: inbox as ServedList<readonly InboxRow[]>,
    credentials: {
      ...(credentials as ServedList<readonly CredentialPendingRow[] | null>),
      brokerUnavailable: (unavailable) => {
        brokerDown = unavailable;
      },
    },
    restore() {
      if (activeViews !== this) return;
      activeViews = undefined;
      stop();
      if (ownsSockets) sockets.restore();
    },
  };
  return activeViews;
}

/** A live-owned timeline query and an ordinary run read, both held in `queryClient`'s cache with
 *  data and no observer, keyed and marked (`meta`) by the page's own query options, so a test reads
 *  which of them a write invalidates. The live one is kept past its `gcTime` of 0. */
export function seedDeliveryReads(queryClient: QueryClient): {
  live: readonly unknown[];
  run: readonly unknown[];
} {
  const timeline = deliveryTimelineQuery({ kind: "timeline", window: { preset: 28 }, query: "" });
  const live: readonly unknown[] = timeline.queryKey;
  const run: readonly unknown[] = deliveryRunQuery(42).queryKey;
  const cache = queryClient.getQueryCache();
  cache.build(queryClient, {
    queryKey: live,
    meta: timeline.meta,
    gcTime: Number.POSITIVE_INFINITY,
  });
  cache.build(queryClient, { queryKey: run });
  queryClient.setQueryData(live, {} as DeliveryTimelineWithMeasures);
  queryClient.setQueryData(run, { id: 42, jobs: [] } as unknown as DeliveryRunDetail);
  return { live, run };
}
