/**
 * What the list views' browser rows read (e2e/list-views.e2e.ts): each frame of a list kind that a
 * tab's live socket takes, with the body it leaves once applied as the page applies it
 * (`listFrames`), and the list views' counters on `/metrics` (`listMetrics`), read with a plain
 * fetch. A step waits through `byDeadline` on a frame or a count, with its deadline counted from
 * the write it waits on, never on a fixed time; a step whose claim is that nothing comes watches
 * for its window through `quietFor`. A row that needs a view's answer held back routes the live
 * socket through `gateListFrames`.
 */
import { setTimeout as delay } from "node:timers/promises";
import { isDeepStrictEqual } from "node:util";
import type {
  AgentStateRow,
  AgentsLiveBody,
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveResume,
  DeliveryLiveSnapshot,
  DeliveryLiveView,
  LiveClientFrame,
  LiveError,
  LiveEventFrame,
  LiveServerFrame,
  LiveView,
} from "@legion/contracts";
import type { Page, WebSocketRoute } from "@playwright/test";

import type { LiveListViewReport } from "../web/src/api/live-socket";
import type { Ask, Issue } from "../web/src/api/types";
import { applyDelta, applyRevs } from "../web/src/features/delivery/lib/applyDelta";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  baseUrl,
  claimIssue,
  createAsk,
  createBroadcast,
  createIssue,
  createProject,
  dismissCredentialRequest,
  patchIssue,
} from "./api";
import type { FakePendingRequest } from "./fake-broker";
import { brokerMoment, setPendingCredentialRequests } from "./fake-broker-helpers";
import { type DispatchProcess, harnessProcessCount, pinnedTo } from "./harness-processes";
import {
  isLiveSocket,
  isLiveSocketUrl,
  type LiveSockets,
  watchLiveSockets,
} from "./live-socket-watch";

/** The three list kinds served beside events and delivery on the live socket. */
export const LIST_KINDS = [
  "agents",
  "credential_requests",
  "inbox",
] as const satisfies readonly LiveView["kind"][];
export type ListKind = (typeof LIST_KINDS)[number];
export type ListView = Extract<LiveView, { kind: ListKind }>;

/** Whether `kind`, a live view's kind, is a list kind's. */
export function isListKind(kind: string): kind is ListKind {
  return (LIST_KINDS as readonly string[]).includes(kind);
}

/** The paths of the HTTP reads the list views replace, `/api/v1` and `/api/v2` alike: the agents
 *  list, the states read, the credential requests and the Inbox. */
export const LIST_ROUTES = /^\/api\/v[12]\/(?:agents(?:\/states)?|credential-requests|inbox)$/;

/** An agents view's scope; omitted, a read includes every subscription of the kind. */
export interface ListScope {
  readonly query?: string;
  readonly all?: boolean;
  readonly seen?: boolean;
}

function sameScope(view: ListView, scope: ListScope): boolean {
  return (
    ("query" in view ? view.query : undefined) === scope.query &&
    ("all" in view && view.all) === !!scope.all &&
    ("seen" in view && !!view.seen) === !!scope.seen
  );
}

/** One frame of a list view, as the row heard it on the page's socket to Dispatch (its
 *  `framereceived`). `at` is when the row heard it (`Date.now()`), which is not when the page
 *  applied it: on a routed socket (`page.routeWebSocket`, as `gateListFrames` routes it) that
 *  socket is the route's own connection to Dispatch, so the row hears a frame as Dispatch sends
 *  it, and the page takes it only once the route hands it on - for a frame the gate keeps, at its
 *  release. A heard frame is no proof that the page applied it; the page's own report
 *  (`reportedListViews`) is. `body` is what the view holds once the frame is applied here: a
 *  snapshot's body, or the body before with the delta applied by the page's own `applyDelta`. An
 *  error frame leaves the body as it was. */
export interface ListFrame {
  readonly kind: ListKind;
  readonly view: ListView;
  readonly at: number;
  readonly frame: DeliveryLiveSnapshot | DeliveryLiveDelta | LiveError;
  readonly body: DeliveryLiveBody | undefined;
}

/** Every frame of a list kind the page's sockets to Dispatch received from the moment
 *  `listFrames` was called, in the order they received them, across every socket the page
 *  opened: what Dispatch sent, not what the page has applied. */
export interface ListFrames {
  /** What the page's live sockets did (`watchLiveSockets`). */
  readonly sockets: LiveSockets;
  /** The real event log beside the list views, used to observe an ownerless write or a passed horizon. */
  readonly events: readonly LiveEventFrame[];
  /** The frames of `kind`, in the order the page's sockets to Dispatch received them. */
  of(kind: ListKind, scope?: ListScope): readonly ListFrame[];
  /** The body the frames of `kind` received so far leave: its snapshot with every later delta
   *  applied here; undefined before its snapshot. Behind a route that keeps frames, the page may
   *  not hold it yet. */
  body(kind: ListKind, scope?: ListScope): DeliveryLiveBody | undefined;
  /** Each failure to apply a delta as the page applies it, by its message: a delta before its
   *  view's snapshot, or one `applyDelta` throws on. */
  readonly faults: readonly string[];
}

interface ListBodyState {
  readonly body: DeliveryLiveBody;
  readonly revs: DeliveryLiveResume["revs"];
}

/** Records each frame of a list kind the page's sockets to Dispatch receive from now on, which is
 *  not the page's applying it (`ListFrame`): call it before the page opens its socket. A frame is
 *  a list kind's by its `sub`, which the page's subscribe frame named with the view's kind. A
 *  resume starts from the historical applied body with the same seq and full revisions, even when
 *  its scope changed or a late frame advanced the old sub. */
export function listFrames(page: Page, onFrame?: (frame: ListFrame) => void): ListFrames {
  const sockets = watchLiveSockets(page);
  const frames: ListFrame[] = [];
  const events: LiveEventFrame[] = [];
  const faults: string[] = [];
  const states = new Map<string, ListBodyState>();
  const history: { kind: ListKind; seq: string; state: ListBodyState }[] = [];
  const viewOf = (sub: string | undefined): ListView | undefined => {
    if (sub === undefined) return undefined;
    for (let index = sockets.sent.length - 1; index >= 0; index -= 1) {
      const sent = sockets.sent[index];
      if (sent?.type !== "subscribe" || sent.sub !== sub || !isListKind(sent.view.kind)) continue;
      const view = sent.view as ListView;
      if (!states.has(sub) && sent.resume !== undefined && "seq" in sent.resume) {
        for (let at = history.length - 1; at >= 0; at -= 1) {
          const held = history[at];
          if (
            held?.kind === view.kind &&
            held.seq === sent.resume.seq &&
            isDeepStrictEqual(held.state.revs, sent.resume.revs)
          ) {
            states.set(sub, held.state);
            break;
          }
        }
      }
      return view;
    }
    return undefined;
  };
  page.on("websocket", (socket) => {
    if (!isLiveSocket(socket)) return;
    socket.on("framereceived", ({ payload }) => {
      const frame = JSON.parse(String(payload)) as LiveServerFrame;
      if (frame.type === "event") events.push(frame);
      if (frame.type !== "snapshot" && frame.type !== "delta" && frame.type !== "error") return;
      const view = viewOf(frame.sub);
      if (view === undefined || frame.sub === undefined) return;
      const kind = view.kind;
      const held = states.get(frame.sub);
      let applied: ListBodyState | undefined;
      if (frame.type === "snapshot") {
        applied = { body: frame.body, revs: frame.revs };
      } else if (frame.type === "delta") {
        if (held === undefined) {
          faults.push(`a ${kind} delta at seq ${frame.seq} came before any snapshot of the view`);
        } else {
          try {
            applied = {
              body: applyDelta(held.body, frame),
              revs: applyRevs(held.revs, frame.revs),
            };
          } catch (error) {
            faults.push(`${kind} delta at seq ${frame.seq}: ${String(error)}`);
          }
        }
      }
      if (applied !== undefined && frame.type !== "error") {
        states.set(frame.sub, applied);
        history.push({ kind, seq: frame.seq, state: applied });
      }
      const body = (applied ?? held)?.body;
      const taken = { at: Date.now(), body, frame, kind, view };
      frames.push(taken);
      onFrame?.(taken);
    });
  });
  return {
    body: (kind, scope) =>
      [...frames]
        .reverse()
        .find(
          (taken) => taken.kind === kind && (scope === undefined || sameScope(taken.view, scope))
        )?.body,
    events,
    faults,
    of: (kind, scope) =>
      frames.filter(
        (taken) => taken.kind === kind && (scope === undefined || sameScope(taken.view, scope))
      ),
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
    // A poll interval, not a wait for the change: the probe is asked again `every` ms on, 50 by
    // default, so an answer that holds is seen at most one pause and one ask after it does.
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
    // The caller's window is the step's claim; this 100 ms is only the gap between two reads of
    // the probe, so no break that outlasts one pause and one read falls between two of them.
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
  // A sibling wait may have ended first. The frame's observed arrival, not when this helper
  // inspects its history, decides whether it met the deadline.
  const recorded = frames
    .of(kind)
    .find(
      (frame) =>
        frame.at >= from &&
        frame.at - from <= within &&
        frame.body !== undefined &&
        test(frame.body, frame)
    );
  if (recorded !== undefined) return recorded;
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
  readAheadTurns: "envoy_dispatch_list_read_ahead_turns_total",
  readAheadStatements: "envoy_dispatch_list_read_ahead_statements_total",
  marksOrdered: "envoy_dispatch_list_marks_ordered_total",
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

/** The reads of `kind`'s rows from `source` for the views of `login`'s cookie
 *  (`LIST_COUNTERS.readerReads`): 0 where none is counted yet, as `ListMetrics.count` answers. */
export async function readerReads(
  kind: ListKind,
  source: "broker" | "database",
  {
    counted = false,
    login = "alice",
    metrics,
    process = "a",
  }: {
    /** Fail with UNKNOWN where none is counted yet (`ListMetrics.counted`): a step whose reader's
     *  view has read already. */
    readonly counted?: boolean;
    readonly login?: string;
    /** A read of `/metrics` the step's other counts share; a fresh read from `process` without. */
    readonly metrics?: ListMetrics;
    readonly process?: DispatchProcess;
  } = {}
): Promise<number> {
  const read = metrics ?? (await listMetrics(process));
  const labels = { kind, reader: personReader(login), source };
  return counted
    ? read.counted(LIST_COUNTERS.readerReads, labels)
    : read.count(LIST_COUNTERS.readerReads, labels);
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
 *  and hands them on later, in the order Dispatch sent them. Every other frame, and every frame
 *  the page sends, goes through as it comes, and Dispatch's close code reaches the page. */
export interface ListFrameGate {
  /** From now on, keeps back every frame of the kind's subscriptions. */
  hold(): void;
  /** Hands the page `count` of the frames kept, the oldest first, or every one when `count` is
   *  absent, and goes on keeping later ones while frames are left kept or `hold` stands; with no
   *  count it stops holding. */
  release(count?: number): void;
  /** How many frames are kept back now. */
  held(): number;
  /** The `sub` and `seq` of each frame kept back now, the oldest first; a frame with no `seq`
   *  (an error) names none. `listFrames` hears each frame on the page's socket to Dispatch, which
   *  the route opens, so it records a kept frame before the page takes it: a row names the frame
   *  it holds by these, not by when `listFrames` heard it. */
  heldFrames(): readonly { readonly sub: string; readonly seq: string | undefined }[];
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
  const kept: {
    route: WebSocketRoute;
    message: string | Buffer;
    sub: string;
    seq: string | undefined;
  }[] = [];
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
        const seq =
          typeof frame === "object" &&
          frame !== null &&
          "seq" in frame &&
          typeof frame.seq === "string"
            ? frame.seq
            : undefined;
        kept.push({ message, route, seq, sub });
        return;
      }
      route.send(message);
    });
  });
  return {
    held: () => kept.length,
    heldFrames: () => kept.map(({ seq, sub }) => ({ seq, sub })),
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

/** Narrows a recorded list body to the roster contract. */
export function agentsBody(body: DeliveryLiveBody | undefined): AgentsLiveBody {
  if (body === undefined || !("agents" in body)) throw new Error("no agents body");
  return body;
}

/** The page's requests on `LIST_ROUTES` from now on, each as its method, path and query: counted
 *  at the browser rather than by fresh helper reads. */
export function listRequests(page: Page): string[] {
  const requests: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (LIST_ROUTES.test(url.pathname)) {
      requests.push(`${request.method()} ${url.pathname}${url.search}`);
    }
  });
  return requests;
}

/** A same-reader fresh states read, with the exact query the scoped subscription named. */
export async function statesRoute(page: Page, query: string): Promise<AgentStateRow[]> {
  const response = await page.request.get(`/api/v1/agents/states?${query}`);
  if (!response.ok())
    throw new Error(`states read failed: ${response.status()} ${await response.text()}`);
  const answer: { items: AgentStateRow[] } = await response.json();
  return answer.items;
}

/** A real routed socket with a gate before reconnect. A delivery subscription rides beside the
 *  page's own lists and events, so one unreadable list resume cannot silently reset delivery. */
export async function listGapSocket(page: Page, delivery: DeliveryLiveView, corruptInbox = false) {
  let paused = false;
  let blocked = false;
  let resume: DeliveryLiveResume | undefined;
  let opens = 0;
  const released = Promise.withResolvers<void>();
  const codes: (number | undefined)[] = [];
  const sent: LiveClientFrame[] = [];
  const received: LiveServerFrame[] = [];
  const deliveryFrames: (DeliveryLiveSnapshot | DeliveryLiveDelta)[] = [];
  await page.routeWebSocket(isLiveSocketUrl, async (route) => {
    opens += 1;
    const pending: (string | Buffer)[] = [];
    let server: WebSocketRoute | undefined;
    route.onMessage((message) => {
      let frame = JSON.parse(String(message)) as LiveClientFrame;
      if (
        corruptInbox &&
        opens > 1 &&
        frame.type === "subscribe" &&
        frame.view.kind === "inbox" &&
        frame.resume !== undefined &&
        "seq" in frame.resume
      ) {
        frame = {
          type: "subscribe",
          sub: frame.sub,
          view: { kind: "inbox" },
          resume: {
            seq: frame.resume.seq,
            revs: {
              items: { asks: { unreadable: "not-a-revision" } },
              maps: {},
              counts: {},
              fields: {},
            },
          },
        };
      }
      sent.push(frame);
      const text = JSON.stringify(frame);
      if (server === undefined) pending.push(text);
      else server.send(text);
    });
    if (paused) {
      blocked = true;
      await released.promise;
    }
    server = route.connectToServer();
    server.onClose((code, reason) => {
      codes.push(code);
      return route.close({
        ...(code === undefined ? {} : { code }),
        ...(reason === undefined ? {} : { reason }),
      });
    });
    server.onMessage((message) => {
      const frame = JSON.parse(String(message)) as LiveServerFrame;
      received.push(frame);
      if ((frame.type === "snapshot" || frame.type === "delta") && frame.sub === "gap-delivery") {
        deliveryFrames.push(frame);
        resume = {
          seq: frame.seq,
          revs:
            frame.type === "snapshot"
              ? frame.revs
              : applyRevs(
                  resume?.revs ?? { items: {}, maps: {}, counts: {}, fields: {} },
                  frame.revs
                ),
        };
      }
      route.send(message);
    });
    const subscription: LiveClientFrame = {
      type: "subscribe",
      sub: "gap-delivery",
      view: delivery,
      ...(resume === undefined ? {} : { resume }),
    };
    sent.push(subscription);
    server.send(JSON.stringify(subscription));
    for (const message of pending) server.send(message);
  });
  return {
    codes,
    sent,
    received,
    deliveryFrames,
    blocked: () => blocked,
    hold: () => {
      paused = true;
    },
    release: () => {
      paused = false;
      released.resolve();
    },
  };
}

/** A real broadcast detail page holds the all-states view without seen. Its recipient must advertise btw. */
export async function allAgentsPage(sessionId: string): Promise<string> {
  const broadcast = await createBroadcast({
    body: "A broadcast whose page holds the roster.",
    delivery: "btw",
    session_ids: [sessionId],
  });
  return `/agents/broadcasts/${broadcast.id}`;
}

export interface ListGapSources {
  sessions: FakeSession[];
  issue: Issue;
  ask: Ask;
  requests: FakePendingRequest[];
  author: { as: "agent"; actor: { kind: "session"; id: string } };
}

/** Stable sources for the three-kind reconnect and cross-process rows. All five credential rows
 *  are expired so each dismissal is a real Dispatch write and triggers its immediate broker read. */
export async function seedListGapSources(): Promise<ListGapSources> {
  const sessions: FakeSession[] = [
    {
      session_id: "list-gap-sender",
      title: "Gap sender",
      roles: [],
      capabilities: ["btw"],
      last_seen: Date.now(),
    },
    {
      session_id: "list-gap-receiver",
      title: "Gap receiver",
      roles: [],
      capabilities: ["btw"],
      last_seen: Date.now(),
    },
  ];
  await setLiveSessions(sessions);
  await createProject({ key: "LIST", name: "List views" });
  const issue = await createIssue({ project: "LIST", title: "Before the socket gap" });
  const author = {
    as: "agent" as const,
    actor: { kind: "session" as const, id: "list-gap-sender" },
  };
  await claimIssue(issue.key, author);
  const ask = await createAsk(issue.key, { question: "Can the views resume?" }, author);
  const now = Date.now();
  const requests: FakePendingRequest[] = Array.from({ length: 5 }, (_, n) => ({
    approve_url: `https://secrets.internal.example/approve/gap-${n}`,
    approver: "alice",
    dispatch_scopes: null,
    expires_at: brokerMoment(now - 60_000),
    identifiers: [`GAP_${n}_KEY`],
    kind: "agent_secret",
    reason: "",
    record_id: `gap-${n}`,
    requested_at: brokerMoment(now - (n + 2) * 60_000),
    session: { enrollment: null, request: null },
    state: "expired",
  }));
  await setPendingCredentialRequests(requests);
  return { sessions, issue, ask, requests, author };
}

/** One row of each kind changes, on the writer process where named. */
export async function moveListGapSources(
  sources: ListGapSources,
  round: number,
  process?: DispatchProcess
) {
  const title = `Gap change ${round}`;
  const request = sources.requests[round];
  if (request === undefined) throw new Error(`no credential for gap change ${round}`);
  const sender = sources.sessions[0];
  if (sender === undefined) throw new Error("the gap fixture has no sender");
  sources.sessions[0] = { ...sender, title };
  await setLiveSessions(sources.sessions);
  await patchIssue(sources.issue.key, { title }, { process });
  await dismissCredentialRequest(request.record_id, { process });
  return { title, removed: request.record_id };
}
