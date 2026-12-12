import { spyOn } from "bun:test";
import type {
  Agent,
  AgentsLiveBody,
  AgentsLiveView,
  CredentialRequestsLiveBody,
  CredentialRequestsLiveView,
  InboxLiveBody,
  InboxLiveView,
} from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import type { LiveList } from "../api/live-list-projection";
import { type LiveListBody, type LiveListView, RECONNECT_SPREAD_MS } from "../api/live-socket";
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
import { agentsLiveBody } from "./agents-live";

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
 *  it (`serveListViews`). `Held` is what the view's body is made of: the rows, the listener's
 *  sessions for the agents roster, or for the credential requests `null` where Dispatch has no
 *  broker. */
export interface ServedList<Held> {
  /** What Dispatch holds from now on: what the next subscribe of the view is answered with, and
   *  each frame `send` sends. A function is read each time, so a test's own record of what
   *  Dispatch holds - one a write's answer changes - is what the view reads. Sends no frame. */
  serve(held: Held | (() => Held)): void;
  /** What Dispatch holds now. */
  served(): Held;
  /** Dispatch reads the view again, holding `held` from now on where it is given: each
   *  subscription of the view on an open socket gets one delta of what differs from the last
   *  frame it was sent - the rows that came or changed, the ids that left, the map entries and
   *  the whole fields that moved - and none where nothing moved, inside `act`, which waits for
   *  the frame's landing. */
  send(held?: Held): Promise<void>;
  /** Dispatch cuts the view's list at its first `rows` from now on, as it cuts the Inbox's at 500
   *  and a view of every session at 5,000, and the body's `total` counts every row it holds. A
   *  scoped `agents` view is never cut. Sends no frame. */
  bound(rows: number): void;
  /** Dispatch answers nothing of the view from now on, as a read of it still out: a subscribe
   *  waits, and `send` sends nothing, until `release`. */
  hold(): void;
  /** Dispatch answers what `hold` held back, as it holds now: each subscribe that waited gets its
   *  snapshot, or its resume's delta, and each other subscription the delta `send` sends, inside
   *  `act`. */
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

/** The agents roster as Dispatch holds it (`serveListViews`): a `ServedList` of the listener's
 *  sessions, of which each view's body holds its scope's state rows (`agentsLiveBody`), and what
 *  the body says of the listener's answer. */
export interface ServedAgents extends ServedList<readonly Agent[]> {
  /** Whether the answer withheld none of a view's sessions (`complete`), from now on. Sends no
   *  frame. */
  complete(value: boolean): void;
  /** What the listener's last answer said (`listener`), from now on. Sends no frame. */
  listener(value: AgentsLiveBody["listener"]): void;
}

/** Dispatch's list views on every socket a page opens (`serveListViews`). */
export interface ServedListViews {
  readonly sockets: FakeLiveSockets;
  readonly agents: ServedAgents;
  /** The Inbox's rows (`inbox`), none until a test serves some. */
  readonly inbox: ServedList<readonly InboxRow[]>;
  /** The reader's credential requests (`credential_requests`), none until a test serves some. */
  readonly credentials: ServedCredentials;
  restore(): void;
}

/** A list kind's classes as Dispatch's `listLiveKinds` names them: its list, the maps it sends
 *  entry by entry, and the fields it sends whole. */
interface ListClasses {
  readonly list: keyof ListRows;
  readonly maps: readonly string[];
  readonly whole: readonly string[];
}

const LIST_CLASSES: Readonly<Record<LiveListView["kind"], ListClasses>> = {
  agents: {
    list: "agents",
    maps: ["last_seen", "last_activity", "open_asks", "tmux_place"],
    whole: ["total", "complete", "listener"],
  },
  credential_requests: { list: "pending", maps: [], whole: ["total", "broker"] },
  inbox: { list: "asks", maps: [], whole: ["total"] },
};

/** A revision as Dispatch makes one: a hash of the value's encoding, at a revision's width. */
function revisionOf(value: unknown): string {
  return Bun.hash(JSON.stringify(value)).toString(16).padStart(16, "0");
}

/** The revisions a page holds of `body`, the body of a view of `classes`: each row of its list,
 *  each entry of each of its maps and each field it sends whole. */
function revsOf(classes: ListClasses, body: Readonly<Record<string, unknown>>): DeliveryLiveRevs {
  const key = KEYS[classes.list] as (row: unknown) => string;
  const rows = (body[classes.list] as readonly unknown[] | null) ?? [];
  return {
    items: {
      [classes.list]: Object.fromEntries(rows.map((row) => [key(row), revisionOf(row)])),
    } as DeliveryLiveRevs["items"],
    maps: Object.fromEntries(
      classes.maps.map((name) => [
        name,
        Object.fromEntries(
          Object.entries(body[name] as Readonly<Record<string, unknown>>).map(([id, value]) => [
            id,
            revisionOf(value),
          ])
        ),
      ])
    ) as DeliveryLiveRevs["maps"],
    counts: {},
    fields: Object.fromEntries(classes.whole.map((name) => [name, revisionOf(body[name])])),
  };
}

/** What a delta carries to bring a page that holds `held` to `next`, the revisions of `body`, as
 *  Dispatch's diff writes one (`diffDeliveryBody`): each row whose revision differs, whole and in
 *  the body's order, and the ids that left; each map entry that differs, null for one that left;
 *  and each whole field that differs. Undefined where nothing differs. */
function changesOf(
  classes: ListClasses,
  held: DeliveryLiveRevs,
  next: DeliveryLiveRevs,
  body: Readonly<Record<string, unknown>>
): Pick<DeliveryLiveDelta, "set" | "items" | "maps" | "counts" | "revs"> | undefined {
  const { list } = classes;
  const key = KEYS[list] as (row: unknown) => string;
  const heldRows = held.items[list] ?? {};
  const nextRows = next.items[list] ?? {};
  const items: Record<string, { readonly upsert: unknown[]; readonly remove: string[] }> = {};
  const itemRevs: Record<string, Record<string, string | null>> = {};
  const upsert = ((body[list] as readonly unknown[] | null) ?? []).filter(
    (row) => heldRows[key(row)] !== nextRows[key(row)]
  );
  const remove = Object.keys(heldRows)
    .filter((id) => nextRows[id] === undefined)
    .sort();
  if (upsert.length + remove.length > 0) {
    items[list] = { upsert, remove };
    itemRevs[list] = Object.fromEntries([
      ...upsert.map((row) => [key(row), nextRows[key(row)] ?? null]),
      ...remove.map((id) => [id, null]),
    ]);
  }
  const heldMaps = held.maps as Readonly<Record<string, Readonly<Record<string, string>>>>;
  const nextMaps = next.maps as Readonly<Record<string, Readonly<Record<string, string>>>>;
  const maps: Record<string, Record<string, unknown>> = {};
  const mapRevs: Record<string, Record<string, string | null>> = {};
  for (const name of classes.maps) {
    const before = heldMaps[name] ?? {};
    const after = nextMaps[name] ?? {};
    const values = body[name] as Readonly<Record<string, unknown>>;
    const changed = [...new Set([...Object.keys(before), ...Object.keys(after)])].filter(
      (id) => before[id] !== after[id]
    );
    if (changed.length === 0) continue;
    maps[name] = Object.fromEntries(changed.map((id) => [id, values[id] ?? null]));
    mapRevs[name] = Object.fromEntries(changed.map((id) => [id, after[id] ?? null]));
  }
  const set: Record<string, unknown> = {};
  const fieldRevs: Record<string, string> = {};
  for (const name of classes.whole) {
    const revision = next.fields[name];
    if (revision === undefined || held.fields[name] === revision) continue;
    set[name] = body[name];
    fieldRevs[name] = revision;
  }
  if (Object.keys(items).length + Object.keys(maps).length + Object.keys(set).length === 0) {
    return undefined;
  }
  return {
    set,
    items: items as DeliveryLiveDelta["items"],
    maps: maps as DeliveryLiveDelta["maps"],
    counts: {},
    revs: { items: itemRevs, maps: mapRevs, fields: fieldRevs } as DeliveryLiveDelta["revs"],
  };
}

/** The delta that answers the resume of a page that holds what Dispatch holds. */
const NO_CHANGES: Pick<DeliveryLiveDelta, "set" | "items" | "maps" | "counts" | "revs"> = {
  set: {},
  items: {},
  maps: {},
  counts: {},
  revs: {},
};

/** One list view's subscription Dispatch answers: the socket it is on, its view, the `seq` of the
 *  last frame it was sent, the revisions the page holds - those that frame left, or its resume's
 *  until the resume is answered, and none before its snapshot - and whether its subscribe still
 *  waits for its answer. */
interface ServedSubscription<V extends LiveListView> {
  readonly socket: FakeLiveSocket;
  readonly view: V;
  readonly sub: string;
  seq: number;
  revs: DeliveryLiveRevs | undefined;
  due: boolean;
}

/** One list view of `kind` as Dispatch's list hub answers it (`serveListViews`): its body is
 *  `bodyOf` what Dispatch holds, as each subscription's view names it and cut at the view's bound.
 *  A subscribe is answered with a snapshot, a resume with one delta against the revisions it
 *  names, and each read again with a delta where anything differs: a revision is its value's
 *  encoding's (`revsOf`), so a resume gets only the rows and the entries that differ from what
 *  the page holds. */
function servedList<Item, V extends LiveListView>(
  kind: V["kind"],
  bodyOf: (held: readonly Item[] | null, view: V, bound: number) => LiveListBody
) {
  type Held = readonly Item[] | null;
  const classes = LIST_CLASSES[kind];
  let source: () => Held = () => [];
  let bound = Number.POSITIVE_INFINITY;
  let holding = false;
  let frames = 0;
  const subscribes: LiveSubscribe[] = [];
  const subscriptions: ServedSubscription<V>[] = [];
  /** Sends each subscription on an open socket, or `only`, what brings it to what Dispatch holds:
   *  a subscribe its snapshot, a resume its one delta, and any other a delta where anything
   *  differs. Nothing while Dispatch holds its answers back (`hold`). */
  const sendFrames = (only?: ServedSubscription<V>) => {
    if (holding) return;
    for (const subscription of subscriptions) {
      if (only !== undefined && subscription !== only) continue;
      if (subscription.socket.readyState !== 1) continue;
      const body = bodyOf(source(), subscription.view, bound);
      const fields = body as unknown as Readonly<Record<string, unknown>>;
      const next = revsOf(classes, fields);
      const held = subscription.revs;
      const changes = held === undefined ? undefined : changesOf(classes, held, next, fields);
      if (held !== undefined && changes === undefined && !subscription.due) continue;
      subscription.seq += 1;
      subscription.revs = next;
      subscription.due = false;
      frames += 1;
      const { sub } = subscription;
      const seq = String(subscription.seq);
      subscription.socket.receive(
        held === undefined
          ? { type: "snapshot", sub, seq, changed_at: null, body, revs: next }
          : { type: "delta", sub, seq, changed_at: null, ...(changes ?? NO_CHANGES) }
      );
    }
  };
  const serve = (held: Held | (() => Held)) => {
    if (typeof held === "function") {
      source = held;
      return;
    }
    const rows = held === null ? null : [...held];
    source = () => rows;
  };
  return {
    /** A frame of the page's on `socket`: a subscribe of this view is answered, replacing one of
     *  the same sub, and an unsubscribe ends its subscription. */
    heard(socket: FakeLiveSocket, frame: LiveClientFrame) {
      if (frame.type === "subscribe" && frame.view.kind !== kind) return;
      const at = subscriptions.findIndex((one) => one.socket === socket && one.sub === frame.sub);
      if (at !== -1) subscriptions.splice(at, 1);
      if (frame.type === "unsubscribe") return;
      subscribes.push(frame);
      const resume =
        frame.resume !== undefined && "revs" in frame.resume ? frame.resume : undefined;
      const subscription: ServedSubscription<V> = {
        socket,
        view: frame.view as V,
        sub: frame.sub,
        seq: Number(resume?.seq ?? "0"),
        revs: resume?.revs,
        due: true,
      };
      subscriptions.push(subscription);
      sendFrames(subscription);
    },
    served: (): Held => source(),
    serve,
    async send(held?: Held) {
      if (held !== undefined) serve(held);
      if (holding) return;
      await act(async () => sendFrames());
    },
    bound: (rows: number) => {
      bound = rows;
    },
    hold: () => {
      holding = true;
    },
    async release() {
      holding = false;
      await act(async () => sendFrames());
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
 * opens a moment after it is made, and each list view's subscribe is answered with a snapshot of
 * what Dispatch holds then (`ServedList.serve`), in Dispatch's order and as its view's scope
 * names it; a resume with one delta of what differs from the rows it holds. `send` is Dispatch
 * reading a view again after a write. Until `restore`.
 */
export function serveListViews(): ServedListViews {
  if (activeViews !== undefined) return activeViews;
  const inbox = servedList<InboxRow, InboxLiveView>("inbox", (held, _view, bound) => ({
    asks: [...(held ?? [])].sort(ORDERS.asks).slice(0, bound),
    total: held?.length ?? 0,
  }));
  let brokerDown = false;
  const credentials = servedList<CredentialPendingRow, CredentialRequestsLiveView>(
    "credential_requests",
    (held, _view, bound) => ({
      pending: held === null ? null : [...held].sort(ORDERS.pending).slice(0, bound),
      total: held?.length ?? 0,
      broker: held === null ? "none" : brokerDown ? "unavailable" : "answered",
    })
  );
  let complete = true;
  let listener: AgentsLiveBody["listener"] = "answered";
  const agents = servedList<Agent, AgentsLiveView>("agents", (held, view, bound) =>
    agentsLiveBody(held ?? [], view, { complete, listener }, bound)
  );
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
    agents: {
      ...(agents as ServedList<readonly Agent[]>),
      complete: (value) => {
        complete = value;
      },
      listener: (value) => {
        listener = value;
      },
    },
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
