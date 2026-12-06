/**
 * What the list views' browser rows read (INFRA-7334, e2e/list-views.e2e.ts): each frame of a list
 * kind that a tab's live socket takes, with the body it leaves once applied as the page applies it
 * (`listFrames`), and the list views' counters on `/metrics` (`listMetrics`), read with a plain
 * fetch. A step waits through `byDeadline` on a frame or a count, with its deadline counted from
 * the write it waits on, never on a fixed time; a step whose claim is that nothing comes watches
 * for its window through `quietFor`. A row that needs a view's answer held back, as rows before the
 * list views held the HTTP read the view replaces, routes the live socket through `gateListFrames`.
 */
import { setTimeout as delay } from "node:timers/promises";
import type {
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveSnapshot,
  LiveError,
  LiveServerFrame,
} from "@legion/contracts";
import type { Page, WebSocketRoute } from "@playwright/test";

import type { LiveListViewReport } from "../web/src/api/live-socket";
import { applyDelta } from "../web/src/features/delivery/lib/applyDelta";
import { baseUrl } from "./api";
import { type DispatchProcess, harnessProcessCount, pinnedTo } from "./harness-processes";
import {
  isLiveSocket,
  isLiveSocketUrl,
  type LiveSockets,
  watchLiveSockets,
} from "./live-socket-watch";

/** The list view kinds the first group serves. */
export type ListKind = "credential_requests" | "inbox";

const LIST_KINDS: readonly string[] = ["credential_requests", "inbox"] satisfies ListKind[];

/** One frame of a list view, as the tab took it. `at` is when the row heard it (`Date.now()`, a
 *  little after the page did), and `body` is what the view holds once it is applied: a snapshot's
 *  body, or the body before with the delta applied by the page's own `applyDelta`. An error frame
 *  leaves the body as it was. */
export interface ListFrame {
  readonly kind: ListKind;
  readonly at: number;
  readonly frame: DeliveryLiveSnapshot | DeliveryLiveDelta | LiveError;
  readonly body: DeliveryLiveBody | undefined;
}

/** Every frame of a list kind a page's live sockets took from the moment `listFrames` was called,
 *  in order, across every socket the page opened. */
export interface ListFrames {
  /** What the page's live sockets did (`watchLiveSockets`). */
  readonly sockets: LiveSockets;
  /** The frames of `kind`, in the order the page took them. */
  of(kind: ListKind): readonly ListFrame[];
  /** The body `kind`'s view holds now: its snapshot with every later delta applied; undefined
   *  before its snapshot. */
  body(kind: ListKind): DeliveryLiveBody | undefined;
  /** Each failure to apply a delta as the page applies it, by its message: a delta before its
   *  view's snapshot, or one `applyDelta` throws on. */
  readonly faults: readonly string[];
}

/** Records each frame of a list kind the page's live sockets take from now on: call it before the
 *  page opens its socket. A frame is a list kind's by its `sub`, which the page's subscribe frame
 *  named with the view's kind. */
export function listFrames(page: Page, onFrame?: (frame: ListFrame) => void): ListFrames {
  const sockets = watchLiveSockets(page);
  const frames: ListFrame[] = [];
  const faults: string[] = [];
  const bodies = new Map<ListKind, DeliveryLiveBody | undefined>();
  const kindOf = (sub: string | undefined): ListKind | undefined => {
    if (sub === undefined) return undefined;
    for (let index = sockets.sent.length - 1; index >= 0; index -= 1) {
      const sent = sockets.sent[index];
      if (sent?.type === "subscribe" && sent.sub === sub) {
        const kind = sent.view.kind;
        return LIST_KINDS.includes(kind) ? (kind as ListKind) : undefined;
      }
    }
    return undefined;
  };
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as LiveServerFrame;
      if (frame.type !== "snapshot" && frame.type !== "delta" && frame.type !== "error") return;
      const kind = kindOf(frame.sub);
      if (kind === undefined) return;
      let body = bodies.get(kind);
      if (frame.type === "snapshot") {
        body = frame.body;
      } else if (frame.type === "delta") {
        if (body === undefined) {
          faults.push(`a ${kind} delta at seq ${frame.seq} came before any snapshot of the view`);
        } else {
          try {
            body = applyDelta(body, frame);
          } catch (error) {
            faults.push(`${kind} delta at seq ${frame.seq}: ${String(error)}`);
          }
        }
      }
      bodies.set(kind, body);
      const taken = { at: Date.now(), body, frame, kind };
      frames.push(taken);
      onFrame?.(taken);
    });
  });
  return {
    body: (kind) => bodies.get(kind),
    faults,
    of: (kind) => frames.filter((frame) => frame.kind === kind),
    sockets,
  };
}

/** Each uncaught error of the page, by its name and message: a delta the page could not apply
 *  throws out of the socket's message handler, which is how the page shows it. Call it before the
 *  page loads. */
export function pageErrors(page: Page): readonly string[] {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
  return errors;
}

/** Polls `probe` until `done` accepts what it answers, and fails unless it does within `within` ms
 *  of `from`, the moment of the change the step waits on, naming `what` and how long it took. It
 *  answers the value `done` accepted. A probe that throws is asked again; its last error is in the
 *  failure. */
export async function byDeadline<T>(
  what: string,
  from: number,
  within: number,
  probe: () => T | Promise<T>,
  done: (value: T) => boolean,
  every = 50
): Promise<T> {
  let last: unknown;
  for (;;) {
    try {
      const value = await probe();
      if (done(value) && Date.now() - from <= within) return value;
      last = value;
    } catch (error) {
      last = error;
    }
    const elapsed = Date.now() - from;
    if (elapsed > within) {
      throw new Error(
        `${what}: not within ${within} ms of the change (${elapsed} ms so far); last seen: ${describe(last)}`
      );
    }
    await delay(every);
  }
}

/** Watches `probe` for `window` ms from now and fails the first time `holds` refuses what it
 *  answers, naming `what`: a step whose claim is that nothing comes for a while. The window is the
 *  step's own, with its reason at the call. */
export async function quietFor<T>(
  what: string,
  window: number,
  probe: () => T | Promise<T>,
  holds: (value: T) => boolean
): Promise<void> {
  const start = Date.now();
  for (;;) {
    const value = await probe();
    if (!holds(value)) {
      throw new Error(
        `${what}: broken ${Date.now() - start} ms into the window: ${describe(value)}`
      );
    }
    if (Date.now() - start >= window) return;
    await delay(100);
  }
}

function describe(value: unknown): string {
  if (value instanceof Error) return value.message;
  const text = JSON.stringify(value);
  return text === undefined ? String(value) : text.length > 600 ? `${text.slice(0, 600)}…` : text;
}

/** The first frame of `kind` heard at or after `from` whose body `test` accepts, within `within`
 *  ms of `from`: what a step waits on after a write made at `from`. */
export async function untilFrame(
  frames: ListFrames,
  kind: ListKind,
  what: string,
  from: number,
  within: number,
  test: (body: DeliveryLiveBody, frame: ListFrame) => boolean
): Promise<ListFrame> {
  const { found } = await byDeadline(
    what,
    from,
    within,
    () => ({
      found: frames
        .of(kind)
        .find((frame) => frame.at >= from && frame.body !== undefined && test(frame.body, frame)),
      // What the view holds now, for the failure's message.
      holds: frames.body(kind),
    }),
    ({ found }) => found !== undefined && found.at - from <= within
  );
  if (found === undefined) throw new Error(`${what}: no frame`);
  return found;
}

/** The list views' counters on `/metrics`. */
export const LIST_COUNTERS = {
  /** Reads of a view's rows, by `kind` and `source` (listener, broker or database). */
  reads: "envoy_dispatch_list_view_reads_total",
  /** The same, by `reader` too; only a process with the test hooks counts it. */
  readerReads: "envoy_dispatch_list_view_reader_reads_total",
  /** Frames the list views sent, by `kind` and `frame` (snapshot or delta). */
  frames: "envoy_dispatch_list_view_frames_total",
  frameBytes: "envoy_dispatch_list_view_frame_bytes_total",
  rowsReadAhead: "envoy_dispatch_list_rows_read_ahead_total",
  rosterReads: "envoy_dispatch_list_roster_reads_total",
  /** Marks the relay took for the list views ahead of the safe horizon. */
  marksAhead: "envoy_dispatch_list_marks_ahead_total",
  /** Open gaps the read ahead dropped past its limit. */
  gapsDropped: "envoy_dispatch_list_gaps_dropped_total",
} as const;

export type ListCounter = (typeof LIST_COUNTERS)[keyof typeof LIST_COUNTERS];

/** The reader a list view of `login`'s cookie is counted under (`listReader`). */
export function personReader(login: string): string {
  return `person:${login}`;
}

/** One read of `/metrics`. */
export interface ListMetrics {
  /** The sum of counter `name`'s series whose labels hold every one of `labels`: 0 where the
   *  counter has counted none of them yet. It fails with UNKNOWN where `/metrics` does not name
   *  the counter at all, since a count of it is then no count of anything. */
  count(name: ListCounter, labels?: Readonly<Record<string, string>>): number;
  /** As `count`, and it fails with UNKNOWN where no series holds `labels` either: a step whose
   *  count must have counted something already, such as a reader whose view has read. */
  counted(name: ListCounter, labels?: Readonly<Record<string, string>>): number;
}

/** Reads `/metrics` once, with a plain fetch: from `process` in two-process mode, where the
 *  proxy would otherwise take the read to whichever process takes its turn, and from the one
 *  server otherwise. */
export async function listMetrics(process: DispatchProcess = "a"): Promise<ListMetrics> {
  const response = await fetch(new URL("/metrics", baseUrl), {
    headers: harnessProcessCount === 2 ? pinnedTo(process) : {},
  });
  if (!response.ok) throw new Error(`GET /metrics failed: ${response.status}`);
  const text = await response.text();
  const named = new Set<string>();
  const series: { name: string; labels: Record<string, string>; value: number }[] = [];
  for (const line of text.split("\n")) {
    const type = /^# TYPE (\S+) /.exec(line);
    if (type?.[1] !== undefined) named.add(type[1]);
    const sample = /^([a-zA-Z_:][\w:]*)(?:\{(.*)\})? (\S+)$/.exec(line);
    if (sample?.[1] === undefined || sample[3] === undefined) continue;
    const labels: Record<string, string> = {};
    for (const label of (sample[2] ?? "").matchAll(/(\w+)="((?:[^"\\]|\\.)*)"/g)) {
      if (label[1] !== undefined && label[2] !== undefined) labels[label[1]] = label[2];
    }
    series.push({ labels, name: sample[1], value: Number(sample[3]) });
  }
  const matching = (name: ListCounter, labels: Readonly<Record<string, string>>) => {
    if (!named.has(name)) {
      throw new Error(`UNKNOWN: /metrics names no counter ${name}, so the step has no count`);
    }
    return series.filter(
      (entry) =>
        entry.name === name &&
        Object.entries(labels).every(([key, value]) => entry.labels[key] === value)
    );
  };
  return {
    count: (name, labels = {}) =>
      matching(name, labels).reduce((sum, entry) => sum + entry.value, 0),
    counted: (name, labels = {}) => {
      const found = matching(name, labels);
      if (found.length === 0) {
        throw new Error(
          `UNKNOWN: /metrics holds no ${name} series with ${JSON.stringify(labels)}, so the step has no count`
        );
      }
      return found.reduce((sum, entry) => sum + entry.value, 0);
    },
  };
}

/** A count a step needs to be at least one, with what it counts: 0 is UNKNOWN, since a step that
 *  counts nothing where something must come proves nothing. */
export function atLeastOne(count: number, what: string): number {
  if (count < 1) throw new Error(`UNKNOWN: ${what} counted 0, where the step needs at least one`);
  return count;
}

/** What the socket reports of the page's list views (`window.__dispatchLiveViews.listViews`): for
 *  each held kind, the `seq` of its last frame, the rows its body holds and the rows of the read
 *  it is projected into. */
export function reportedListViews(page: Page): Promise<Record<string, LiveListViewReport>> {
  return page.evaluate(() => {
    // The socket writes this key as `LiveListViewReport`s by kind (`reportListViews`,
    // web/src/api/live-socket.ts); the handle's own type leaves its keys unknown.
    const reported = (window.__dispatchLiveViews?.listViews ?? {}) as Record<
      string,
      LiveListViewReport
    >;
    return reported;
  });
}

/** A routed live socket that keeps back the frames Dispatch sends one list kind's subscriptions,
 *  as a row before the list views held the HTTP read the view replaces, and hands them on later,
 *  in the order Dispatch sent them. Every other frame, and every frame the page sends, goes
 *  through as it comes, and Dispatch's close code reaches the page. */
export interface ListFrameGate {
  /** From now on, keeps back every frame of the kind's subscriptions. */
  hold(): void;
  /** Hands the page `count` of the frames kept, the oldest first, or every one when `count` is
   *  absent, and goes on keeping later ones while frames are left kept or `hold` stands; with no
   *  count it stops holding. */
  release(count?: number): void;
  /** How many frames are kept back now. */
  held(): number;
  /** Each subscribe frame the page sent for the kind, in order, across its sockets. */
  readonly subscribes: readonly { readonly sub: string; readonly resumed: boolean }[];
}

/** Routes the page's live socket through a `ListFrameGate` for `kind`: call it before the page
 *  opens its socket. `holding` keeps back the kind's frames from the first. A row that routes the
 *  live socket for a reason of its own routes it once, so it cannot also take this gate. */
export async function gateListFrames(
  page: Page,
  kind: ListKind,
  { holding = false }: { holding?: boolean } = {}
): Promise<ListFrameGate> {
  let keeping = holding;
  const kept: { route: WebSocketRoute; message: string | Buffer }[] = [];
  const subscribes: { sub: string; resumed: boolean }[] = [];
  const subs = new Set<string>();
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const server = route.connectToServer();
    server.onClose((code, reason) =>
      route.close({
        ...(code === undefined ? {} : { code }),
        ...(reason === undefined ? {} : { reason }),
      })
    );
    route.onMessage((message) => {
      const frame: unknown = JSON.parse(String(message));
      if (
        typeof frame === "object" &&
        frame !== null &&
        "type" in frame &&
        frame.type === "subscribe" &&
        "sub" in frame &&
        typeof frame.sub === "string" &&
        "view" in frame &&
        typeof frame.view === "object" &&
        frame.view !== null &&
        "kind" in frame.view &&
        frame.view.kind === kind
      ) {
        subs.add(frame.sub);
        subscribes.push({ resumed: "resume" in frame, sub: frame.sub });
      }
      server.send(message);
    });
    server.onMessage((message) => {
      const frame: unknown = JSON.parse(String(message));
      const sub =
        typeof frame === "object" && frame !== null && "sub" in frame ? frame.sub : undefined;
      if (typeof sub === "string" && subs.has(sub) && (keeping || kept.length > 0)) {
        kept.push({ message, route });
        return;
      }
      route.send(message);
    });
  });
  return {
    held: () => kept.length,
    hold: () => {
      keeping = true;
    },
    release: (count) => {
      if (count === undefined) keeping = false;
      for (const { message, route } of kept.splice(0, count ?? kept.length)) {
        route.send(message);
      }
    },
    subscribes,
  };
}
