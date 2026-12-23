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
  DeliveryMeasuresResponse,
  DeliveryPipelineResponse,
  DeliveryTimelineWithMeasures,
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
  readonly freshness?: DeliveryTimelineWithMeasures["freshness"];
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

export interface ProbeCompareLine {
  readonly at: string;
  readonly type: "compare";
  readonly route: string;
  readonly status: number;
  readonly equal: boolean;
  readonly prs: ProbeIdsComparison | null;
  readonly runs: ProbeIdsComparison | null;
  readonly measures: { readonly equal: boolean; readonly differ: readonly string[] } | null;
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

type MeasureField = Exclude<keyof DeliveryMeasuresResponse, "window" | "computed_at" | "freshness">;
type PipelineField = Exclude<keyof DeliveryPipelineResponse, "computed_at" | "freshness">;

const MEASURE_FIELDS: Readonly<Record<MeasureField, true>> = {
  flags_source: true,
  measures: true,
  status: true,
  targets: true,
  unowned_p0: true,
};
const PIPELINE_FIELDS: Readonly<Record<PipelineField, true>> = {
  days: true,
  merge_to_production: true,
  opened_to_merge: true,
  pr_checks: true,
  production_apply: true,
  staging_apply: true,
  staging_e2e: true,
  targets: true,
};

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

const isTimeline = (body: DeliveryLiveBody): body is DeliveryTimelineWithMeasures => "prs" in body;
const isMeasures = (body: DeliveryLiveBody): body is DeliveryMeasuresResponse =>
  "flags_source" in body;
const isPipeline = (body: DeliveryLiveBody): body is DeliveryPipelineResponse => "days" in body;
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
  if (kind === "timeline" || kind === "measures") {
    const window = "window" in value ? value.window : undefined;
    if (typeof window !== "object" || window === null) {
      throw new UsageError(
        `a ${kind} view's "window" is {"preset": 7 | 14 | 28 | 84} or {"from": ..., "to": ...}`
      );
    }
    if (!("query" in value) || typeof value.query !== "string") {
      throw new UsageError(
        `a ${kind} view's "query" is the GET route's query string without from and to ("" for none)`
      );
    }
  } else if (kind === "pipeline") {
    if ("at" in value && typeof value.at !== "string") {
      throw new UsageError(`a pipeline view's "at" is an RFC 3339 time`);
    }
  } else if (kind === "legion") {
    if (!("project" in value) || typeof value.project !== "string" || value.project === "") {
      throw new UsageError(
        `a legion view's "project" is the key of the project whose board it shows`
      );
    }
  } else {
    throw new UsageError(
      `--view's "kind" is timeline, measures, pipeline or legion, not ${String(kind)}`
    );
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

type Checked = Pick<ProbeCompareLine, "prs" | "runs" | "measures">;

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

function differences(a: unknown, b: unknown, path: string, tolerance = 0): string[] {
  if (a === b) return [];
  if (typeof a === "number" && typeof b === "number") {
    return Math.abs(a - b) <= tolerance ? [] : [path];
  }
  if (Array.isArray(a) && Array.isArray(b)) {
    if (a.length !== b.length) return [path];
    return a.flatMap((item, index) => differences(item, b[index], `${path}[${index}]`, tolerance));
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
    return keys.flatMap((key) =>
      differences(left.get(key), right.get(key), `${path}.${key}`, tolerance)
    );
  }
  return [path];
}

function compareFields<F extends string>(
  held: Readonly<Record<F, unknown>>,
  answer: Readonly<Record<F, unknown>>,
  fields: Readonly<Record<F, true>>
): NonNullable<Checked["measures"]> {
  const names = Object.keys(fields) as F[];
  const differ = names.flatMap((field) => differences(held[field], answer[field], field));
  return { differ, equal: differ.length === 0 };
}

export function compareLegionBoards(
  held: LegionBoardResponse,
  answer: LegionBoardResponse
): NonNullable<Checked["measures"]> {
  const without = (board: LegionBoardResponse) => {
    const { computed_at: _computed, telemetry, ...rest } = board;
    const { window: _window, ...kept } = telemetry;
    return { ...rest, telemetry: kept };
  };
  const differ = differences(without(held), without(answer), "board");
  return { differ, equal: differ.length === 0 };
}

function readsFor(view: DeliveryLiveView, body: DeliveryLiveBody): Read[] {
  const query = (base: string, window: DeliveryTimelineWithMeasures["window"]) => {
    const params = new URLSearchParams(base);
    params.set("from", window.from);
    params.set("to", window.to);
    return params.toString();
  };
  switch (view.kind) {
    case "timeline": {
      if (!isTimeline(body)) throw new Error("the timeline view's snapshot is not a timeline body");
      const params = query(view.query, body.window);
      return [
        read<DeliveryTimelineWithMeasures>(`/api/v1/delivery/timeline?${params}`, (answer) => ({
          measures: compareFields(body.measures, answer.measures, MEASURE_FIELDS),
          prs: compareIds(
            (body.prs ?? []).map((pr) => pr.id),
            (answer.prs ?? []).map((pr) => pr.id)
          ),
          runs: compareIds(
            (body.runs ?? []).map((run) => run.id),
            (answer.runs ?? []).map((run) => run.id)
          ),
        })),
        read<DeliveryMeasuresResponse>(`/api/v1/delivery/measures?${params}`, (answer) => ({
          measures: compareFields(body.measures, answer, MEASURE_FIELDS),
          prs: null,
          runs: null,
        })),
      ];
    }
    case "measures": {
      if (!isMeasures(body)) throw new Error("the measures view's snapshot is not a measures body");
      return [
        read<DeliveryMeasuresResponse>(
          `/api/v1/delivery/measures?${query(view.query, body.window)}`,
          (answer) => ({
            measures: compareFields(body, answer, MEASURE_FIELDS),
            prs: null,
            runs: null,
          })
        ),
      ];
    }
    case "pipeline": {
      if (!isPipeline(body)) throw new Error("the pipeline view's snapshot is not a pipeline body");
      const route =
        view.at === undefined
          ? "/api/v1/delivery/pipeline"
          : `/api/v1/delivery/pipeline?${new URLSearchParams({ at: view.at })}`;
      return [
        read<DeliveryPipelineResponse>(route, (answer) => ({
          measures: compareFields(body, answer, PIPELINE_FIELDS),
          prs: null,
          runs: null,
        })),
      ];
    }
    case "legion": {
      if (!isLegionBoard(body)) throw new Error("the legion view's snapshot is not a Legion board");
      return [
        read<LegionBoardResponse>(
          `/api/v1/projects/${encodeURIComponent(view.project)}/legion/board`,
          (answer) => ({ measures: compareLegionBoards(body, answer), prs: null, runs: null })
        ),
      ];
    }
    default:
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
    measures: null,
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
  const equal = [checked.prs, checked.runs, checked.measures].every(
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
