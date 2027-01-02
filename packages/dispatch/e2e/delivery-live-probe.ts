import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts";
import { applyDelta, applyRevs } from "../web/src/api/applyDelta";
import {
  LIVE_SOCKET_SILENT_MS,
  RECONNECT_SPREAD_MS,
  reconnectDelayMs,
} from "../web/src/api/live-socket";
import type {
  DeliveryLiveBody,
  DeliveryLiveRevs,
  DeliveryLiveView,
  LiveServerFrame,
  LiveSubscribe,
} from "../web/src/api/types";

type DeliveryServerFrame = Extract<
  LiveServerFrame,
  { readonly type: "snapshot" | "delta" | "error" | "heartbeat" }
>;

export interface ProbeFrameLine {
  readonly at: string;
  readonly type: DeliveryServerFrame["type"];
  readonly bytes: number;
  readonly seq: string | null;
  readonly changed_at: string | null;
  readonly set: readonly string[] | null;
  readonly code?: string;
  readonly message?: string;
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

export type ProbeLine = ProbeFrameLine | ProbeOpenLine | ProbeCloseLine | ProbeEndLine;

export interface ProbeHeld {
  readonly seq: string;
  readonly changed_at: string | null;
  readonly body: DeliveryLiveBody;
  readonly revs: DeliveryLiveRevs;
}

const USAGE =
  "usage: bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> --view <json> --minutes <n> [--open-within <seconds>] [--body-file <file>] [--reconnect-spread-ms <n>]";

const SUB = "probe";
export const MAX_TIMER_DELAY_MS = 2_147_483_647;
const SERVICE_RESTART = 1012;
const REPLACED = 4000;

const SERVER_FRAME_TYPES: Readonly<Record<DeliveryServerFrame["type"], true>> = {
  delta: true,
  error: true,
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
  readonly bodyFile: string | undefined;
  readonly reconnectSpreadMs: number;
}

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
        minutes: { type: "string" },
        "open-within": { type: "string" },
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
  if (kind !== "legion_issue") {
    throw new UsageError(`--view's "kind" is legion_issue, not ${String(kind)}`);
  }
  if (!("issue" in value) || typeof value.issue !== "string" || value.issue === "") {
    throw new UsageError(
      `a legion_issue view's "issue" is the key of the issue whose Legion state it shows`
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
    minutesMs: duration("--minutes", required(values.minutes, "--minutes"), "minutes"),
    openWithinMs:
      rawOpenWithin === undefined
        ? LIVE_SOCKET_SILENT_MS
        : duration("--open-within", rawOpenWithin, "seconds"),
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

function frameLine(frame: DeliveryServerFrame, bytes: number): ProbeFrameLine {
  const line: ProbeFrameLine = {
    at: now(),
    bytes,
    changed_at: null,
    seq: null,
    set: null,
    type: frame.type,
  };
  switch (frame.type) {
    case "snapshot":
      return { ...line, changed_at: frame.changed_at, seq: frame.seq };
    case "delta":
      return {
        ...line,
        changed_at: frame.changed_at,
        seq: frame.seq,
        set: Object.keys(frame.set),
      };
    case "error":
      return { ...line, code: frame.code, message: frame.message };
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
      if (frame.sub === SUB && frame.code === "INVALID_FRAME") {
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
    return 0;
  } catch (error) {
    console.error(`delivery-live-probe: ${message(error)}`);
    return 1;
  }
}

if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
