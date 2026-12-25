/** `bun e2e/delivery-live-probe.ts`: an agent's client for `GET /ws/live`, the websocket the
 * Delivery page keeps itself current over. It subscribes one view under a bearer token and writes
 * one JSON line per frame Dispatch sends, applying each to the body it holds with the page's own
 * `applyDelta` and `applyRevs`. It reconnects as the page does, and each new
 * connection resumes from the last change it applied. What bounds each wait of the probe:
 *
 *  - Before the first open, `--open-within` seconds from the first dial; without that flag, the
 *    page's silence rule, `LIVE_SOCKET_SILENT_MS` (45 s, three heartbeats). A first dial that
 *    has not opened by then fails the watch, and a first connection that is refused or closed
 *    fails it at once. A later connection that is refused or never opens is dialled again.
 *  - After the first open, `--minutes` counted from that open, which ends the watch cleanly and
 *    writes an `end` line. The first `open` line and the `end` line read one clock, so the `end`
 *    line's `at` less the first `open` line's `at` is the watch's length and never less than
 *    `--minutes`. A reconnect's open does not count it again.
 *  - Between reconnects, the wait `reconnectWaitMs` computes: none after Dispatch's rotation
 *    (4001), which the probe answers at once. Any other close waits on the page's backoff, which
 *    Dispatch's restart close (1012) and every frame received start over: the first attempt
 *    draws from its spread, up to `RECONNECT_SPREAD_MS` (2 s) or what `--reconnect-spread-ms`
 *    sets, and each later attempt backs off, up to 30 s. `--minutes` ends the watch during that
 *    wait as well. Each close line carries that wait as `wait_ms`, and null on a close the probe
 *    answers with no timer: the rotation, a silent socket's replacement, and a refused first
 *    connection, which ends the watch.
 *  - A silent socket, after the first open: one that has carried no frame for more than
 *    `LIVE_SOCKET_SILENT_MS`, a reconnect's dial that never opens included, is replaced by a new
 *    dial at the next check, which runs each second, and `--minutes` still ends the watch.
 *  - Each `--compare` read, while Dispatch sends nothing: `--read-within` seconds; without that
 *    flag, the page's own deadline on a GET's silence, `REQUEST_DEADLINE_MS` (30 s). The time
 *    starts at the request and starts over as the headers arrive and as each piece of the body
 *    does, so a read that keeps sending goes on however slowly, and one that sends nothing for
 *    that long fails the probe. Each view takes one read.
 *
 *  No flag takes a time longer than the longest delay a timer keeps, 2^31-1 ms (about 24.9 days).
 *  Reading `--token-file` and writing `--body-file` wait as long as the named file makes them, as
 *  a FIFO with no writer or no reader does; whoever named the file ends that wait. The probe takes
 *  such a file, since `--token-file <(...)` and `/dev/stdin` are uses it serves.
 *
 *  Ctrl-C or SIGTERM ends the watch at any time. Then `--body-file` writes the body it holds, and
 *  `--compare` reads the matching GET routes for the last window it applied and writes, for each,
 *  whether the pull request ids and run ids are equal (for a legion view, whether the board's
 *  every field but `computed_at` and `telemetry.window`, which move with each read, is). Dispatch
 *  refusing the view ends the watch at once and the probe exits 1 with neither: no body is written
 *  and no route is read.
 *
 *    bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
 *      --view '{"kind":"timeline","window":{"preset":28},"query":""}' --minutes 10 --compare
 *
 *    bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
 *      --view '{"kind":"legion","project":"INFRA"}' --minutes 10 --compare
 *
 *  It exits 0 when every comparison is equal or none was asked for; 1 when one is not, a read
 *  fails or receives nothing for `--read-within`, `--compare` was asked for and no snapshot
 *  arrived to compare, the first connection is refused or does not open within `--open-within`,
 *  Dispatch refuses the view, or a frame breaks the contract; 2 on a usage error. */
import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { type LegionBoardResponse, LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts";

import { REQUEST_DEADLINE_MS } from "../web/src/api/client";
import {
  LIVE_SOCKET_SILENT_MS,
  RECONNECT_SPREAD_MS,
  reconnectDelayMs,
} from "../web/src/api/live-socket";
import type {
  DeliveryLiveBody,
  DeliveryLiveCounts,
  DeliveryLiveDelta,
  DeliveryLiveMap,
  DeliveryLiveRevs,
  DeliveryLiveView,
  DeliveryTimelineResponse,
  LiveServerFrame,
  LiveSubscribe,
} from "../web/src/api/types";
import { applyDelta, applyRevs } from "../web/src/features/delivery/lib/applyDelta";
import { readUntilSilent } from "./silence-read";

type DeliveryServerFrame = Extract<
  LiveServerFrame,
  { readonly type: "snapshot" | "delta" | "freshness" | "error" | "heartbeat" }
>;

export interface ProbeListChanges {
  readonly upsert: readonly (string | number)[];
  readonly remove: readonly string[];
}

export interface ProbeFrameLine {
  readonly at: string;
  readonly type: DeliveryServerFrame["type"];
  readonly bytes: number;
  readonly seq: string | null;
  readonly changed_at: string | null;
  readonly prs: number | ProbeListChanges | null;
  readonly runs: number | ProbeListChanges | null;
  readonly session_groups: number | ProbeListChanges | null;
  readonly maps: Readonly<Record<string, number | readonly string[]>> | null;
  readonly counts: Readonly<
    Record<string, Readonly<Record<string, number | readonly string[]>>>
  > | null;
  readonly set: readonly string[] | null;
  readonly code?: string;
  readonly message?: string;
  readonly freshness?: DeliveryTimelineResponse["freshness"];
  readonly stale?: readonly string[];
}

export interface ProbeOpenLine {
  readonly at: string;
  readonly type: "open";
  readonly resume: string | null;
}

export interface ProbeCloseLine {
  readonly at: string;
  readonly type: "close";
  readonly code: number;
  readonly reason: string;
  readonly wait_ms: number | null;
}

export interface ProbeEndLine {
  readonly at: string;
  readonly type: "end";
}

export interface ProbeIdsComparison {
  readonly equal: boolean;
  readonly missing: readonly string[];
  readonly extra: readonly string[];
}

/** One GET route read for the last window the probe applied, against the body it holds. `prs`
 *  and `runs` are null for a route that answers neither; `fields` lists the JSON path of every
 *  field whose value differs for a route whose whole body is compared (a legion view's board),
 *  and is null for the timeline's. A refused read carries its error. */
export interface ProbeCompareLine {
  readonly at: string;
  readonly type: "compare";
  readonly route: string;
  readonly status: number;
  readonly equal: boolean;
  readonly prs: ProbeIdsComparison | null;
  readonly runs: ProbeIdsComparison | null;
  readonly fields: { readonly equal: boolean; readonly differ: readonly string[] } | null;
  readonly error?: { readonly code: string; readonly message: string };
}

export type ProbeLine =
  | ProbeFrameLine
  | ProbeOpenLine
  | ProbeCloseLine
  | ProbeEndLine
  | ProbeCompareLine;

export interface ProbeHeld {
  readonly seq: string;
  readonly changed_at: string | null;
  readonly body: DeliveryLiveBody;
  readonly revs: DeliveryLiveRevs;
}

const USAGE =
  "usage: bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> --view <json> --minutes <n> [--open-within <seconds>] [--read-within <seconds>] [--compare] [--body-file <file>] [--reconnect-spread-ms <n>]";

const SUB = "probe";
export const MAX_TIMER_DELAY_MS = 2_147_483_647;
const SERVICE_RESTART = 1012;
const REPLACED = 4000;
const REFUSALS: Readonly<Record<string, true>> = { INVALID_FRAME: true, INVALID_QUERY: true };

const MAPS = [
  "issue_titles",
  "session_titles",
  "session_pr_counts",
  "components",
] as const satisfies readonly DeliveryLiveMap[];
const COUNTS = ["facet_counts", "color_counts"] as const satisfies readonly DeliveryLiveCounts[];

const SERVER_FRAME_TYPES: Readonly<Record<DeliveryServerFrame["type"], true>> = {
  delta: true,
  error: true,
  freshness: true,
  heartbeat: true,
  snapshot: true,
};

const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string> }
) => WebSocket;

class UsageError extends Error {}

interface Options {
  readonly url: URL;
  readonly tokenFile: string;
  readonly view: DeliveryLiveView;
  readonly minutesMs: number;
  readonly openWithinMs: number;
  readonly readWithinMs: number;
  readonly compare: boolean;
  readonly bodyFile: string | undefined;
  readonly reconnectSpreadMs: number;
}

type Sections = Pick<ProbeFrameLine, "prs" | "runs" | "session_groups" | "maps" | "counts" | "set">;

const now = () => new Date().toISOString();
const write = (line: ProbeLine) => console.log(JSON.stringify(line));
const message = (error: unknown) => (error instanceof Error ? error.message : String(error));

function isServerFrame(value: unknown): value is DeliveryServerFrame {
  return (
    typeof value === "object" &&
    value !== null &&
    "type" in value &&
    typeof value.type === "string" &&
    Object.hasOwn(SERVER_FRAME_TYPES, value.type)
  );
}

const isTimeline = (body: DeliveryLiveBody): body is DeliveryTimelineResponse => "prs" in body;
const isLegionBoard = (body: DeliveryLiveBody): body is LegionBoardResponse =>
  "columns" in body && "header" in body;

function mapValues<V, W>(
  record: Readonly<Record<string, V>>,
  fn: (value: V) => W
): Record<string, W> {
  return Object.fromEntries(Object.entries(record).map(([key, value]) => [key, fn(value)]));
}

export function reconnectWaitMs(
  attempt: number,
  spreadMs: number,
  random: () => number = Math.random
): number {
  if (attempt !== 0) return reconnectDelayMs(attempt, random);
  return reconnectDelayMs(0, () => random() * (spreadMs / RECONNECT_SPREAD_MS));
}

function readArgs(argv: readonly string[]) {
  try {
    return parseArgs({
      args: [...argv],
      allowPositionals: false,
      options: {
        "body-file": { type: "string" },
        compare: { type: "boolean" },
        minutes: { type: "string" },
        "open-within": { type: "string" },
        "read-within": { type: "string" },
        "reconnect-spread-ms": { type: "string" },
        "token-file": { type: "string" },
        url: { type: "string" },
        view: { type: "string" },
      },
      strict: true,
    }).values;
  } catch (error) {
    throw new UsageError(message(error));
  }
}

function required(value: string | undefined, flag: string): string {
  if (value === undefined || value === "") throw new UsageError(`${flag} is required`);
  return value;
}

function duration(flag: string, raw: string, unit: "minutes" | "seconds"): number {
  const unitMs = unit === "minutes" ? 60_000 : 1_000;
  const ms = Number(raw) * unitMs;
  if (!Number.isFinite(ms) || ms <= 0) {
    throw new UsageError(`${flag} is a number of ${unit} above 0, not ${raw}`);
  }
  if (ms > MAX_TIMER_DELAY_MS) {
    const largest = Math.floor((MAX_TIMER_DELAY_MS / unitMs) * 1e6) / 1e6;
    throw new UsageError(
      `${flag} is at most ${largest} ${unit}, the longest delay a timer keeps, not ${raw}`
    );
  }
  return ms;
}

/** The view `--view` names. The probe checks what it reads itself (the kind, a timeline view's
 *  window and query, a legion view's project); Dispatch judges the rest and answers a view it
 *  refuses with an error frame. */
function parseView(text: string): DeliveryLiveView {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch (error) {
    throw new UsageError(`--view is not JSON: ${message(error)}`);
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new UsageError("--view is a JSON object");
  }
  const kind = "kind" in value ? value.kind : undefined;
  if (kind === "timeline") {
    const window = "window" in value ? value.window : undefined;
    if (typeof window !== "object" || window === null) {
      throw new UsageError(
        `a timeline view's "window" is {"preset": 7 | 14 | 28 | 84} or {"from": ..., "to": ...}`
      );
    }
    if (!("query" in value) || typeof value.query !== "string") {
      throw new UsageError(
        `a timeline view's "query" is the GET route's query string without from and to ("" for none)`
      );
    }
  } else if (kind === "legion") {
    if (!("project" in value) || typeof value.project !== "string" || value.project === "") {
      throw new UsageError(
        `a legion view's "project" is the key of the project whose board it shows`
      );
    }
  } else {
    throw new UsageError(`--view's "kind" is timeline or legion, not ${String(kind)}`);
  }
  const view = value as DeliveryLiveView;
  return view;
}

function parseOptions(argv: readonly string[]): Options {
  const values = readArgs(argv);
  const rawUrl = required(values.url, "--url");
  let url: URL;
  try {
    url = new URL(rawUrl);
  } catch {
    throw new UsageError(`--url is not a URL: ${rawUrl}`);
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new UsageError(`--url is Dispatch's http or https address, not ${rawUrl}`);
  }
  const rawOpenWithin = values["open-within"];
  const rawReadWithin = values["read-within"];
  const rawSpread = values["reconnect-spread-ms"];
  const reconnectSpreadMs = rawSpread === undefined ? RECONNECT_SPREAD_MS : Number(rawSpread);
  if (
    rawSpread?.trim() === "" ||
    !Number.isFinite(reconnectSpreadMs) ||
    reconnectSpreadMs < 0 ||
    reconnectSpreadMs > MAX_TIMER_DELAY_MS
  ) {
    throw new UsageError(
      "--reconnect-spread-ms is a number of milliseconds from 0 to " +
        `${MAX_TIMER_DELAY_MS}, not ${rawSpread}`
    );
  }
  return {
    bodyFile: values["body-file"],
    compare: values.compare === true,
    minutesMs: duration("--minutes", required(values.minutes, "--minutes"), "minutes"),
    openWithinMs:
      rawOpenWithin === undefined
        ? LIVE_SOCKET_SILENT_MS
        : duration("--open-within", rawOpenWithin, "seconds"),
    readWithinMs:
      rawReadWithin === undefined
        ? REQUEST_DEADLINE_MS
        : duration("--read-within", rawReadWithin, "seconds"),
    reconnectSpreadMs,
    tokenFile: required(values["token-file"], "--token-file"),
    url,
    view: parseView(required(values.view, "--view")),
  };
}

async function readToken(file: string): Promise<string> {
  let token: string;
  try {
    token = (await Bun.file(file).text()).trim();
  } catch (error) {
    throw new UsageError(`cannot read --token-file ${file}: ${message(error)}`);
  }
  if (token === "") throw new UsageError(`--token-file ${file} holds no token`);
  return token;
}

function listChanges(
  changes:
    | {
        readonly upsert: readonly { readonly id: string | number }[];
        readonly remove: readonly string[];
      }
    | undefined
): ProbeListChanges | null {
  if (changes === undefined) return null;
  return { remove: [...changes.remove], upsert: changes.upsert.map((item) => item.id) };
}

function holds(body: DeliveryLiveBody): Sections {
  const none: Sections = {
    counts: null,
    maps: null,
    prs: null,
    runs: null,
    session_groups: null,
    set: null,
  };
  if (!isTimeline(body)) return none;
  return {
    counts: Object.fromEntries(
      COUNTS.map((name) => [
        name,
        mapValues(body[name] ?? {}, (values) => Object.keys(values).length),
      ])
    ),
    maps: Object.fromEntries(MAPS.map((name) => [name, Object.keys(body[name] ?? {}).length])),
    prs: (body.prs ?? []).length,
    runs: (body.runs ?? []).length,
    session_groups: (body.session_groups ?? []).length,
    set: null,
  };
}

function changes(delta: DeliveryLiveDelta): Sections {
  return {
    counts: mapValues(delta.counts, (facets) =>
      mapValues(facets ?? {}, (values) => Object.keys(values))
    ),
    maps: mapValues(delta.maps, (entries) => Object.keys(entries ?? {})),
    prs: listChanges(delta.items.prs),
    runs: listChanges(delta.items.runs),
    session_groups: listChanges(delta.items.session_groups),
    set: Object.keys(delta.set),
  };
}

function frameLine(frame: DeliveryServerFrame, bytes: number): ProbeFrameLine {
  const line: ProbeFrameLine = {
    at: now(),
    bytes,
    changed_at: null,
    counts: null,
    maps: null,
    prs: null,
    runs: null,
    seq: null,
    session_groups: null,
    set: null,
    type: frame.type,
  };
  switch (frame.type) {
    case "snapshot":
      return { ...line, ...holds(frame.body), changed_at: frame.changed_at, seq: frame.seq };
    case "delta":
      return { ...line, ...changes(frame), changed_at: frame.changed_at, seq: frame.seq };
    case "error":
      return { ...line, code: frame.code, message: frame.message };
    case "freshness":
      return { ...line, freshness: frame.freshness, stale: frame.stale };
    case "heartbeat":
      return line;
  }
}

async function watch(options: Options, token: string): Promise<ProbeHeld | null> {
  const liveUrl = new URL("/ws/live", options.url);
  liveUrl.protocol = options.url.protocol === "https:" ? "wss:" : "ws:";
  let held: ProbeHeld | null = null;
  let socket: WebSocket | null = null;
  let attempt = 0;
  let lastFrameAt = 0;
  let cancelReconnect: (() => void) | undefined;
  let timer: Timer | undefined;
  let opened = false;
  const ended = Promise.withResolvers<Error | undefined>();
  const fail = (reason: string) => ended.resolve(new Error(reason));
  const stop = () => ended.resolve(undefined);
  const timeUp = (from: number) => {
    const at = Date.now();
    const left = from + options.minutesMs - at;
    if (left > 0) {
      timer = setTimeout(timeUp, left, from);
      return;
    }
    write({ at: new Date(at).toISOString(), type: "end" });
    stop();
  };

  const subscribeFrame = (): LiveSubscribe =>
    held === null
      ? { sub: SUB, type: "subscribe", view: options.view }
      : {
          resume: { revs: held.revs, seq: held.seq },
          sub: SUB,
          type: "subscribe",
          view: options.view,
        };

  const apply = (frame: DeliveryServerFrame) => {
    if (frame.type === "error") {
      if (frame.sub === SUB && Object.hasOwn(REFUSALS, frame.code)) {
        fail(`Dispatch refused the view: ${frame.code}: ${frame.message}`);
      }
      return;
    }
    if (frame.type !== "snapshot" && frame.type !== "delta") return;
    if (frame.sub !== SUB) {
      fail(`a ${frame.type} for subscription ${frame.sub}, which the probe never made`);
      return;
    }
    if (frame.type === "snapshot") {
      held = { body: frame.body, changed_at: frame.changed_at, revs: frame.revs, seq: frame.seq };
      return;
    }
    if (held === null) {
      fail("a delta arrived before its subscription's snapshot");
      return;
    }
    held = {
      body: applyDelta(held.body, frame),
      changed_at: frame.changed_at,
      revs: applyRevs(held.revs, frame.revs),
      seq: frame.seq,
    };
  };

  const receive = (data: unknown) => {
    if (typeof data !== "string") {
      fail("Dispatch sent a binary frame; the live route sends text");
      return;
    }
    lastFrameAt = Date.now();
    attempt = 0;
    let frame: unknown;
    try {
      frame = JSON.parse(data);
    } catch (error) {
      fail(`a frame that is not JSON (${message(error)})`);
      return;
    }
    if (!isServerFrame(frame)) {
      fail(`a frame of no type the contract names: ${data.slice(0, 200)}`);
      return;
    }
    write(frameLine(frame, Buffer.byteLength(data)));
    apply(frame);
  };

  const open = () => {
    cancelReconnect = undefined;
    lastFrameAt = Date.now();
    const next = new BunWebSocket(liveUrl.href, { headers: { Authorization: `Bearer ${token}` } });
    socket = next;
    next.addEventListener("open", () => {
      if (socket !== next) return;
      const at = Date.now();
      if (!opened) {
        clearTimeout(timer);
        opened = true;
        timer = setTimeout(timeUp, options.minutesMs, at);
      }
      lastFrameAt = at;
      write({ at: new Date(at).toISOString(), resume: held?.seq ?? null, type: "open" });
      next.send(JSON.stringify(subscribeFrame()));
    });
    next.addEventListener("message", (event) => {
      if (socket === next) receive(event.data);
    });
    next.addEventListener("close", (event) => {
      if (socket === next) lost(event.code, event.reason);
    });
  };

  const lost = (code: number, reason: string) => {
    socket = null;
    const closed = (waitMs: number | null) =>
      write({ at: now(), code, reason, type: "close", wait_ms: waitMs });
    if (!opened) {
      closed(null);
      fail(`Dispatch refused the connection to ${liveUrl.href}: ${reason || `close ${code}`}`);
      return;
    }
    if (code === LIVE_SOCKET_MAX_AGE_CLOSE) {
      closed(null);
      open();
      return;
    }
    if (code === SERVICE_RESTART) attempt = 0;
    const delayMs = reconnectWaitMs(attempt, options.reconnectSpreadMs);
    closed(delayMs);
    const handle = setTimeout(open, delayMs);
    attempt += 1;
    cancelReconnect = () => clearTimeout(handle);
  };

  const silence = setInterval(() => {
    if (!opened || socket === null || Date.now() - lastFrameAt <= LIVE_SOCKET_SILENT_MS) {
      return;
    }
    const silent = socket;
    socket = null;
    const reason = `no frame for ${LIVE_SOCKET_SILENT_MS / 1000} s`;
    write({ at: now(), code: REPLACED, reason, type: "close", wait_ms: null });
    silent.close(REPLACED, reason);
    open();
  }, 1_000);
  process.once("SIGINT", stop);
  process.once("SIGTERM", stop);
  const shutDown = () => {
    clearTimeout(timer);
    clearInterval(silence);
    cancelReconnect?.();
    process.off("SIGINT", stop);
    process.off("SIGTERM", stop);
    const closing = socket;
    socket = null;
    closing?.close(1000);
  };

  timer = setTimeout(
    () =>
      fail(
        `the socket to ${liveUrl.href} did not open within ${options.openWithinMs / 1000} s (--open-within)`
      ),
    options.openWithinMs
  );
  open();
  const failure = await ended.promise;
  shutDown();
  if (failure !== undefined) throw failure;
  return held;
}

/** The comparison of one route's answer with the body the probe holds. */
type Checked = Pick<ProbeCompareLine, "prs" | "runs" | "fields">;

interface Read {
  readonly route: string;
  readonly check: (answer: unknown) => Checked;
}

function read<A>(route: string, check: (answer: A) => Checked): Read {
  return { check: (answer) => check(answer as A), route };
}

function compareIds(
  held: readonly (string | number)[],
  answer: readonly (string | number)[]
): ProbeIdsComparison {
  const mine = new Set(held.map(String));
  const theirs = new Set(answer.map(String));
  const missing = [...theirs].filter((id) => !mine.has(id)).sort();
  const extra = [...mine].filter((id) => !theirs.has(id)).sort();
  return { equal: missing.length === 0 && extra.length === 0, extra, missing };
}

/** The JSON paths at or below `path` where `a` and `b` differ; an array whose length differs is
 *  one difference, at its own path. Two numbers are the same only where they are `===`, so NaN
 *  differs from NaN, 0 and -0 are the same, and an infinity is the same as itself alone. */
function differences(a: unknown, b: unknown, path: string): string[] {
  if (a === b) return [];
  if (Array.isArray(a) && Array.isArray(b)) {
    if (a.length !== b.length) return [path];
    return a.flatMap((item, index) => differences(item, b[index], `${path}[${index}]`));
  }
  if (
    typeof a === "object" &&
    a !== null &&
    !Array.isArray(a) &&
    typeof b === "object" &&
    b !== null &&
    !Array.isArray(b)
  ) {
    const left = new Map<string, unknown>(Object.entries(a));
    const right = new Map<string, unknown>(Object.entries(b));
    const keys = [...new Set([...left.keys(), ...right.keys()])].sort();
    return keys.flatMap((key) => differences(left.get(key), right.get(key), `${path}.${key}`));
  }
  return [path];
}

/** A Legion board held from the live view against the board the GET answers: every field but
 *  `computed_at`, which moves on every compute, and `telemetry.window`, the seven days up to each
 *  read. The telemetry store's numbers are compared as they stand: an open segment's minutes run to
 *  the moment of each read, so a push and a read made minutes apart can differ there. */
export function compareLegionBoards(
  held: LegionBoardResponse,
  answer: LegionBoardResponse
): NonNullable<Checked["fields"]> {
  const without = (board: LegionBoardResponse) => {
    const { computed_at: _computed, telemetry, ...rest } = board;
    const { window: _window, ...kept } = telemetry;
    return { ...rest, telemetry: kept };
  };
  const differ = differences(without(held), without(answer), "board");
  return { differ, equal: differ.length === 0 };
}

function readsFor(view: DeliveryLiveView, body: DeliveryLiveBody): Read[] {
  const query = (base: string, window: DeliveryTimelineResponse["window"]) => {
    const params = new URLSearchParams(base);
    params.set("from", window.from);
    params.set("to", window.to);
    return params.toString();
  };
  switch (view.kind) {
    case "timeline": {
      if (!isTimeline(body)) throw new Error("the timeline view's snapshot is not a timeline body");
      return [
        read<DeliveryTimelineResponse>(
          `/api/v1/delivery/timeline?${query(view.query, body.window)}`,
          (answer) => ({
            fields: null,
            prs: compareIds(
              (body.prs ?? []).map((pr) => pr.id),
              (answer.prs ?? []).map((pr) => pr.id)
            ),
            runs: compareIds(
              (body.runs ?? []).map((run) => run.id),
              (answer.runs ?? []).map((run) => run.id)
            ),
          })
        ),
      ];
    }
    case "legion": {
      if (!isLegionBoard(body)) throw new Error("the legion view's snapshot is not a Legion board");
      return [
        read<LegionBoardResponse>(
          `/api/v1/projects/${encodeURIComponent(view.project)}/legion/board`,
          (answer) => ({ fields: compareLegionBoards(body, answer), prs: null, runs: null })
        ),
      ];
    }
    default:
      // The probe drives the timeline and legion views; the `/ws/live` `legion_issue` view is
      // read by no probe row.
      throw new Error(`the delivery-live probe drives no ${view.kind} view`);
  }
}

async function compareRead(
  base: URL,
  token: string,
  route: Read,
  withinMs: number
): Promise<ProbeCompareLine> {
  const { response, text } = await readUntilSilent(
    route.route,
    (signal) =>
      fetch(new URL(route.route, base), {
        headers: { Authorization: `Bearer ${token}` },
        signal,
      }),
    withinMs
  );
  const refused = (code: string, reason: string): ProbeCompareLine => ({
    at: now(),
    equal: false,
    error: { code, message: reason },
    fields: null,
    prs: null,
    route: route.route,
    runs: null,
    status: response.status,
    type: "compare",
  });
  let answer: unknown;
  try {
    answer = JSON.parse(text);
  } catch {
    return refused(response.ok ? "NOT_JSON" : `HTTP_${response.status}`, text.slice(0, 200));
  }
  if (!response.ok) {
    if (typeof answer !== "object" || answer === null) {
      return refused(`HTTP_${response.status}`, text.slice(0, 200));
    }
    return refused(
      "code" in answer && typeof answer.code === "string" ? answer.code : `HTTP_${response.status}`,
      "error" in answer && typeof answer.error === "string" ? answer.error : text.slice(0, 200)
    );
  }
  const checked = route.check(answer);
  const equal = [checked.prs, checked.runs, checked.fields].every(
    (part) => part === null || part.equal
  );
  return {
    at: now(),
    equal,
    ...checked,
    route: route.route,
    status: response.status,
    type: "compare",
  };
}

async function compare(options: Options, token: string, held: ProbeHeld): Promise<boolean> {
  let equal = true;
  for (const route of readsFor(options.view, held.body)) {
    const line = await compareRead(options.url, token, route, options.readWithinMs);
    write(line);
    equal &&= line.equal;
  }
  return equal;
}

async function main(argv: readonly string[]): Promise<number> {
  let options: Options;
  let token: string;
  try {
    options = parseOptions(argv);
    token = await readToken(options.tokenFile);
  } catch (error) {
    if (!(error instanceof UsageError)) throw error;
    console.error(`${error.message}\n${USAGE}`);
    return 2;
  }
  try {
    const held = await watch(options, token);
    if (options.bodyFile !== undefined) {
      writeFileSync(options.bodyFile, `${JSON.stringify(held)}\n`);
    }
    if (!options.compare) return 0;
    if (held === null) {
      console.error("delivery-live-probe: nothing to compare: no snapshot arrived");
      return 1;
    }
    return (await compare(options, token, held)) ? 0 : 1;
  } catch (error) {
    console.error(`delivery-live-probe: ${message(error)}`);
    return 1;
  }
}

if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
