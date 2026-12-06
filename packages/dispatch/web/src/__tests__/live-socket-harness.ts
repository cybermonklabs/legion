import { spyOn } from "bun:test";
import type { CredentialRequestsLiveBody, InboxLiveBody } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";

import type { LiveList } from "../api/live-list-projection";
import { RECONNECT_SPREAD_MS } from "../api/live-socket";
import { deliveryRunQuery, deliveryTimelineQuery } from "../api/queries";
import type {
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
import { KEYS } from "../features/delivery/lib/applyDelta";

type Listener = (event: Event) => void;

/** How long the page waits before it reconnects after `FakeLiveSocket.restart`: its draw of the
 *  first reconnect's spread, taken near the spread's start. Not 0, a timer Bun's fake clock does
 *  not always fire. */
export const RESTART_RECONNECT_MS = 10;

/** A WebSocket the test drives: `open`, `receive` and `drop` act as the server; `sent` is every
 *  frame the page sent. `close`, called by the page, only records its code, as a browser fires its
 *  close event later and the page has already let the socket go. A `credential_requests`
 *  subscribe is answered at once with a snapshot of no requests, as `network.ts` answers
 *  `GET /api/v1/credential-requests` with none, unless the test said otherwise
 *  (`installFakeLiveSockets`). */
export class FakeLiveSocket {
  readyState = 0;
  readonly sent: LiveClientFrame[] = [];
  closedWith: number | undefined;
  private readonly listeners = new Map<string, Set<Listener>>();

  constructor(
    readonly url: string,
    registry: FakeLiveSocket[],
    private readonly answersCredentialRequests = true
  ) {
    registry.push(this);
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
      this.answersCredentialRequests &&
      frame.type === "subscribe" &&
      frame.view.kind === "credential_requests"
    ) {
      this.receive(listSnapshotFrame(frame.sub, NO_CREDENTIAL_REQUESTS));
    }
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
  restore(): void;
}

/** Replaces `WebSocket` with FakeLiveSocket until `restore`. `latest` is the socket the page
 *  opened last. `answerCredentialRequests: false` leaves a `credential_requests` subscribe
 *  unanswered, for a test that answers it itself. */
export function installFakeLiveSockets(
  options: { readonly answerCredentialRequests?: boolean } = {}
): FakeLiveSockets {
  const original = globalThis.WebSocket;
  const sockets: FakeLiveSocket[] = [];
  const answers = options.answerCredentialRequests ?? true;
  globalThis.WebSocket = class extends FakeLiveSocket {
    constructor(url: string | URL) {
      super(String(url), sockets, answers);
    }
  } as unknown as typeof WebSocket;
  return {
    sockets,
    latest: () => {
      const socket = sockets.at(-1);
      if (socket === undefined) throw new Error("no live socket was opened");
      return socket;
    },
    restore: () => {
      globalThis.WebSocket = original;
    },
  };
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
  body: CredentialRequestsLiveBody | InboxLiveBody,
  options: { seq?: string } = {}
): DeliveryLiveSnapshot {
  const seq = options.seq ?? "1";
  const items =
    "asks" in body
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
    maps: {},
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
