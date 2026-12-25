import { spyOn } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";

import { RECONNECT_SPREAD_MS } from "../api/live-socket";
import { deliveryRunQuery, deliveryTimelineQuery } from "../api/queries";
import type {
  DeliveryLiveBody,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryRunDetail,
  DeliveryTimelineWithMeasures,
  LiveClientFrame,
  LiveError,
  LiveServerFrame,
  LiveSubscribe,
  LiveUnsubscribe,
  LiveView,
} from "../api/types";

type Listener = (event: Event) => void;

export const RESTART_RECONNECT_MS = 10;

export class FakeLiveSocket {
  readyState = 0;
  readonly sent: LiveClientFrame[] = [];
  closedWith: number | undefined;
  private readonly listeners = new Map<string, Set<Listener>>();

  constructor(
    readonly url: string,
    registry: FakeLiveSocket[]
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
    this.sent.push(JSON.parse(data) as LiveClientFrame);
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

  drop(code = 1006): void {
    this.readyState = 3;
    this.emit("close", Object.assign(new Event("close"), { code }));
  }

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

  fail(): void {
    this.emit("error", new Event("error"));
  }

  subscribes(): LiveSubscribe[] {
    return this.sent.filter((frame): frame is LiveSubscribe => frame.type === "subscribe");
  }

  unsubscribes(): LiveUnsubscribe[] {
    return this.sent.filter((frame): frame is LiveUnsubscribe => frame.type === "unsubscribe");
  }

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

export interface FakeLiveSockets {
  readonly sockets: FakeLiveSocket[];
  latest(): FakeLiveSocket;
  restore(): void;
}

export function installFakeLiveSockets(): FakeLiveSockets {
  const original = globalThis.WebSocket;
  const sockets: FakeLiveSocket[] = [];
  globalThis.WebSocket = class extends FakeLiveSocket {
    constructor(url: string | URL) {
      super(String(url), sockets);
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

const NO_REVS: DeliveryLiveRevs = { items: {}, maps: {}, counts: {}, fields: {} };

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

export function errorFrame(sub: string, code: string, message: string): LiveError {
  return { type: "error", sub, code, message };
}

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
