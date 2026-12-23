import { afterEach, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  type FakeDispatchServer,
  startFakeDispatch,
} from "@legion/envoy-client/test/fake-dispatch";
import type { ServerWebSocket } from "bun";

import after from "../../../contracts/fixtures/live/after.json";
import delta from "../../../contracts/fixtures/live/delta.json";
import error from "../../../contracts/fixtures/live/error.json";
import heartbeat from "../../../contracts/fixtures/live/heartbeat.json";
import legionDelta from "../../../contracts/fixtures/live/legion_delta.json";
import legionSnapshot from "../../../contracts/fixtures/live/legion_snapshot.json";
import snapshot from "../../../contracts/fixtures/live/snapshot.json";
import { REQUEST_DEADLINE_MS } from "../../web/src/api/client";
import { RECONNECT_SPREAD_MS, reconnectDelayMs } from "../../web/src/api/live-socket";
import type {
  DeliveryLiveDelta,
  DeliveryLiveSnapshot,
  DeliveryLiveView,
  DeliveryTimelineWithMeasures,
  LiveClientFrame,
} from "../../web/src/api/types";
import {
  MAX_TIMER_DELAY_MS,
  type ProbeCloseLine,
  type ProbeCompareLine,
  type ProbeEndLine,
  type ProbeFrameLine,
  type ProbeHeld,
  type ProbeLine,
  type ProbeOpenLine,
  reconnectWaitMs,
} from "../delivery-live-probe";
import {
  beforeDeadline,
  bounds,
  named,
  pastDeadline,
  rowLimit,
  runBounded,
  watch,
  whether,
} from "./bounded-subprocess";

const held = snapshot as unknown as DeliveryLiveSnapshot;
const change = delta as unknown as DeliveryLiveDelta;
const next = after as unknown as DeliveryLiveSnapshot;
const heldBody = held.body as DeliveryTimelineWithMeasures;
const nextBody = next.body as DeliveryTimelineWithMeasures;

const TOKEN = "probe-token";
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const probe = fileURLToPath(new URL("../delivery-live-probe.ts", import.meta.url));
const view: DeliveryLiveView = {
  kind: "timeline",
  query: "repo=acme%2Fwidgets",
  window: { preset: 28 },
};

interface Script {
  readonly onSubscribe: (socket: ServerWebSocket<undefined>, sub: string, count: number) => void;
  readonly routes?: Readonly<Record<string, unknown>>;
}

interface Run {
  readonly named: string;
  readonly lines: readonly ProbeLine[];
  readonly stderr: readonly string[];
  readonly ended: () => boolean;
  kill(signal: NodeJS.Signals): void;
  exited(): Promise<number>;
}

const servers: FakeDispatchServer<LiveClientFrame>[] = [];
const kills: (() => void)[] = [];
const scratchDirs: string[] = [];

afterEach(() => {
  for (const kill of kills.splice(0)) kill();
  for (const server of servers.splice(0)) server.stop();
  for (const dir of scratchDirs.splice(0)) rmSync(dir, { force: true, recursive: true });
});

function scratch(): string {
  const dir = mkdtempSync(join(tmpdir(), "delivery-live-probe-"));
  scratchDirs.push(dir);
  return dir;
}

const forSub = (fixture: object, sub: string) => JSON.stringify({ ...fixture, sub });

function probeDispatch(script: Script): FakeDispatchServer<LiveClientFrame> {
  const dispatch = startFakeDispatch<LiveClientFrame>({
    live: (socket, frame, nth) => {
      if (frame.type === "subscribe") script.onSubscribe(socket, frame.sub, nth);
    },
    routes: script.routes,
    token: TOKEN,
  });
  servers.push(dispatch);
  return dispatch;
}

async function readLines(
  stream: ReadableStream<Uint8Array>,
  onLine: (line: string) => void
): Promise<void> {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let pending = "";
  for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
    pending += decoder.decode(chunk.value, { stream: true });
    const complete = pending.split("\n");
    pending = complete.pop() ?? "";
    for (const line of complete) if (line !== "") onLine(line);
  }
  if (pending !== "") onLine(pending);
}

function runProbe(args: readonly string[]): Run {
  const argv = [process.execPath, probe, ...args];
  const child = Bun.spawn(argv, {
    cwd: dispatchPackage,
    stderr: "pipe",
    stdin: "ignore",
    stdout: "pipe",
  });
  kills.push(() => child.kill("SIGKILL"));
  const lines: ProbeLine[] = [];
  const stderr: string[] = [];
  const exit = Promise.all([
    readLines(child.stdout, (line) => lines.push(JSON.parse(line) as ProbeLine)),
    readLines(child.stderr, (line) => stderr.push(line)),
  ]).then(() => child.exited);
  return {
    ended: watch(exit),
    exited: () => exit,
    kill: (signal) => child.kill(signal),
    lines,
    named: named({ argv, from: import.meta.url }),
    stderr,
  };
}

function wroteSoFar(run: Run): string {
  return `${JSON.stringify(run.lines)} ${run.stderr.join("\n")}`;
}

async function lineBy(run: Run, what: string, holds: () => boolean): Promise<void> {
  if (await whether(holds, run.ended)) return;
  const wrote = wroteSoFar(run);
  if (run.ended()) {
    throw new Error(
      `the probe ended first, with exit ${await run.exited()}, before its ${what}: ${wrote}`
    );
  }
  throw new Error(
    `waited the short bound of ${bounds.short} ms for the probe's ${what}, and it never came: ` +
      wrote
  );
}

async function exitAfter(run: Run, signal: NodeJS.Signals): Promise<number> {
  run.kill(signal);
  if (!(await whether(run.ended))) {
    throw new Error(
      `the probe ${run.named} did not exit inside the short bound of ${bounds.short} ms after ` +
        `${signal}: ${wroteSoFar(run)}`
    );
  }
  return run.exited();
}

function runProbeToEnd(args: readonly string[]) {
  return runBounded({
    argv: [process.execPath, probe, ...args],
    bound: "short",
    cwd: dispatchPackage,
    from: import.meta.url,
  });
}

function linesOf(stdout: string): ProbeLine[] {
  return stdout
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as ProbeLine);
}

function opensOf(stdout: string): ProbeOpenLine[] {
  return linesOf(stdout).filter((line): line is ProbeOpenLine => line.type === "open");
}

function endsOf(stdout: string): ProbeEndLine[] {
  return linesOf(stdout).filter((line): line is ProbeEndLine => line.type === "end");
}

const WATCH_MINUTES = "60";

function args(
  dispatch: { readonly url: string },
  token = TOKEN,
  minutes = WATCH_MINUTES
): string[] {
  const tokenFile = join(scratch(), "token");
  writeFileSync(tokenFile, `${token}\n`, { mode: 0o600 });
  return [
    "--url",
    dispatch.url,
    "--token-file",
    tokenFile,
    "--view",
    JSON.stringify(view),
    "--minutes",
    minutes,
  ];
}

const sizes = (record: Readonly<Record<string, object>>) =>
  Object.fromEntries(
    Object.entries(record).map(([key, value]) => [key, Object.keys(value).length])
  );
const names = (record: Readonly<Record<string, object>>) =>
  Object.fromEntries(Object.entries(record).map(([key, value]) => [key, Object.keys(value)]));
const ids = (items: readonly { readonly id: string | number }[]) => items.map((item) => item.id);
const comparisons = (lines: readonly ProbeLine[]) =>
  lines.filter((line): line is ProbeCompareLine => line.type === "compare");
const closes = (lines: readonly ProbeLine[]) =>
  lines.filter((line): line is ProbeCloseLine => line.type === "close");
const nothing = {
  changed_at: null,
  counts: null,
  maps: null,
  prs: null,
  runs: null,
  seq: null,
  session_groups: null,
  set: null,
};

test(
  "the probe writes one line per frame and holds what the page would after them",
  async () => {
    const sent: string[] = [];
    const dispatch = probeDispatch({
      onSubscribe(socket, sub) {
        for (const text of [
          forSub(snapshot, sub),
          forSub(delta, sub),
          JSON.stringify(heartbeat),
          forSub(error, sub),
        ]) {
          sent.push(text);
          socket.send(text);
        }
      },
      routes: {
        "/api/v1/delivery/measures": nextBody.measures,
        "/api/v1/delivery/timeline": nextBody,
      },
    });
    const bodyFile = join(scratch(), "body.json");
    const run = runProbe([...args(dispatch), "--compare", "--body-file", bodyFile]);
    await lineBy(run, "error line", () => run.lines.some((line) => line.type === "error"));
    expect(await exitAfter(run, "SIGINT")).toBe(0);

    expect(dispatch.upgrades).toEqual([`Bearer ${TOKEN}`]);
    expect(dispatch.received).toEqual([{ sub: "probe", type: "subscribe", view }]);
    const bytes = sent.map((text) => Buffer.byteLength(text));
    const prsChange = change.items.prs;
    const runsChange = change.items.runs;
    if (prsChange === undefined || runsChange === undefined) {
      throw new Error("delta.json changes the pull requests and the runs");
    }
    expect(
      run.lines.filter((line) => line.type !== "compare").map(({ at: _at, ...line }) => line)
    ).toEqual([
      { resume: null, type: "open" },
      {
        ...nothing,
        bytes: bytes[0],
        changed_at: held.changed_at,
        counts: {
          color_counts: sizes(heldBody.color_counts ?? {}),
          facet_counts: sizes(heldBody.facet_counts ?? {}),
        },
        maps: {
          components: Object.keys(heldBody.components ?? {}).length,
          issue_titles: Object.keys(heldBody.issue_titles ?? {}).length,
          session_pr_counts: Object.keys(heldBody.session_pr_counts ?? {}).length,
          session_titles: Object.keys(heldBody.session_titles ?? {}).length,
        },
        prs: (heldBody.prs ?? []).length,
        runs: (heldBody.runs ?? []).length,
        seq: held.seq,
        session_groups: (heldBody.session_groups ?? []).length,
        type: "snapshot",
      },
      {
        ...nothing,
        bytes: bytes[1],
        changed_at: change.changed_at,
        counts: {
          color_counts: names(change.counts.color_counts ?? {}),
          facet_counts: names(change.counts.facet_counts ?? {}),
        },
        maps: names(change.maps),
        prs: { remove: prsChange.remove, upsert: ids(prsChange.upsert) },
        runs: { remove: runsChange.remove, upsert: ids(runsChange.upsert) },
        seq: change.seq,
        set: Object.keys(change.set),
        type: "delta",
      },
      { ...nothing, bytes: bytes[2], type: "heartbeat" },
      {
        ...nothing,
        bytes: bytes[3],
        code: "DELIVERY_NOT_CONFIGURED",
        message: error.message,
        type: "error",
      },
    ]);
    expect(prsChange.remove).toEqual(["acme/widgets#1", "acme/widgets#2"]);
    expect(ids(runsChange.upsert)).toEqual([42]);

    const applied = (await Bun.file(bodyFile).json()) as ProbeHeld;
    const { freshness: _applied, ...appliedBody } = applied.body as DeliveryTimelineWithMeasures;
    const { freshness: _next, ...expectedBody } = nextBody;
    expect(appliedBody).toEqual(expectedBody);
    expect(applied.revs).toEqual(next.revs);
    expect(applied.seq).toBe(change.seq);
    expect(applied.changed_at).toBe(change.changed_at);

    expect(
      dispatch.reads.map((url) => [
        url.pathname,
        url.searchParams.get("from"),
        url.searchParams.get("to"),
        url.searchParams.get("repo"),
      ])
    ).toEqual([
      ["/api/v1/delivery/timeline", nextBody.window.from, nextBody.window.to, "acme/widgets"],
      ["/api/v1/delivery/measures", nextBody.window.from, nextBody.window.to, "acme/widgets"],
    ]);
    const same = { equal: true, extra: [], missing: [] };
    const allEqual = { differ: [], equal: true };
    expect(
      comparisons(run.lines).map(({ at: _at, route, ...line }) => ({
        ...line,
        route: route.split("?")[0],
      }))
    ).toEqual([
      {
        equal: true,
        measures: allEqual,
        prs: same,
        route: "/api/v1/delivery/timeline",
        runs: same,
        status: 200,
        type: "compare",
      },
      {
        equal: true,
        measures: allEqual,
        prs: null,
        route: "/api/v1/delivery/measures",
        runs: null,
        status: 200,
        type: "compare",
      },
    ]);
  },
  rowLimit("short", "short")
);

test(
  "--compare names each pull request, run and measure a GET answer differs in, and exits 1",
  async () => {
    const [firstPR] = nextBody.prs ?? [];
    const [firstRun] = nextBody.runs ?? [];
    if (firstPR === undefined || firstRun === undefined) {
      throw new Error("after.json holds a pull request and a run");
    }
    const dispatch = probeDispatch({
      onSubscribe(socket, sub) {
        socket.send(forSub(snapshot, sub));
        socket.send(forSub(delta, sub));
      },
      routes: {
        "/api/v1/delivery/measures": nextBody.measures,
        "/api/v1/delivery/timeline": {
          ...nextBody,
          measures: {
            ...nextBody.measures,
            measures: { ...nextBody.measures.measures, rework_share: 0.99 },
          },
          prs: (nextBody.prs ?? []).slice(1),
          runs: [...(nextBody.runs ?? []), { ...firstRun, id: 99 }],
        },
      },
    });
    const run = runProbe([...args(dispatch), "--compare"]);
    await lineBy(run, "delta line", () => run.lines.some((line) => line.type === "delta"));
    expect(await exitAfter(run, "SIGINT")).toBe(1);

    expect(
      comparisons(run.lines).map(({ equal, measures, prs, runs }) => ({
        equal,
        measures,
        prs,
        runs,
      }))
    ).toEqual([
      {
        equal: false,
        measures: { differ: ["measures.rework_share"], equal: false },
        prs: { equal: false, extra: [firstPR.id], missing: [] },
        runs: { equal: false, extra: [], missing: ["99"] },
      },
      { equal: true, measures: { differ: [], equal: true }, prs: null, runs: null },
    ]);
  },
  rowLimit("short", "short")
);

const legionView: DeliveryLiveView = { kind: "legion", project: "ACME" };
const legionTarget = "/api/v1/projects/ACME/legion/board";

const legionArgs = (dispatch: { readonly url: string }) =>
  args(dispatch).map((arg) => (arg === JSON.stringify(view) ? JSON.stringify(legionView) : arg));

function sendLegionFrames(socket: ServerWebSocket<undefined>, sub: string) {
  socket.send(forSub(legionSnapshot, sub));
  socket.send(forSub(legionDelta, sub));
}

function legionRead(designMinutes = 15) {
  const readAt = "2026-10-03T02:30:00Z";
  const telemetry = legionDelta.set.telemetry;
  return {
    ...legionSnapshot.body,
    ...legionDelta.set,
    computed_at: readAt,
    telemetry: {
      ...telemetry,
      window: { from: "2026-09-26T02:30:00Z", to: readAt },
      segments: telemetry.segments.map((segment) =>
        segment.issue_key === "ACME-3" ? { ...segment, minutes: designMinutes } : segment
      ),
    },
  };
}

test(
  "a legion view's --compare leaves out the clock's fields of the push and of the GET and finds them equal",
  async () => {
    const dispatch = probeDispatch({
      onSubscribe: sendLegionFrames,
      routes: { [legionTarget]: legionRead() },
    });
    const run = runProbe([...legionArgs(dispatch), "--compare"]);
    await lineBy(run, "delta line", () => run.lines.some((line) => line.type === "delta"));
    expect(await exitAfter(run, "SIGINT")).toBe(0);

    expect(dispatch.received).toEqual([{ sub: "probe", type: "subscribe", view: legionView }]);
    const frames = run.lines.filter(
      (line): line is ProbeFrameLine => line.type === "snapshot" || line.type === "delta"
    );
    expect(frames.map((line) => [line.type, line.maps, line.set])).toEqual([
      ["snapshot", null, null],
      ["delta", {}, ["columns", "header", "telemetry"]],
    ]);
    expect(dispatch.reads.map((url) => url.pathname)).toEqual([legionTarget]);
    expect(
      comparisons(run.lines).map(({ equal, measures, prs, runs }) => ({
        equal,
        measures,
        prs,
        runs,
      }))
    ).toEqual([{ equal: true, measures: { differ: [], equal: true }, prs: null, runs: null }]);
  },
  rowLimit("short", "short")
);

test(
  "a legion view's --compare names a telemetry number that differs, and exits 1",
  async () => {
    const dispatch = probeDispatch({
      onSubscribe: sendLegionFrames,
      routes: { [legionTarget]: legionRead(16) },
    });
    const run = runProbe([...legionArgs(dispatch), "--compare"]);
    await lineBy(run, "delta line", () => run.lines.some((line) => line.type === "delta"));
    expect(await exitAfter(run, "SIGINT")).toBe(1);

    expect(comparisons(run.lines).map(({ equal, measures }) => ({ equal, measures }))).toEqual([
      { equal: false, measures: { differ: ["board.telemetry.segments[2].minutes"], equal: false } },
    ]);
  },
  rowLimit("short", "short")
);

const NO_TIMER_SPREAD_MS = MAX_TIMER_DELAY_MS;

for (const [code, reason, what] of [[4001, "max age", "rotation"]] as const) {
  test(
    `after a ${what} close the probe reconnects at once and resumes with the change and revisions it holds`,
    async () => {
      const dispatch = probeDispatch({
        onSubscribe(socket, sub, count) {
          if (count > 1) return;
          socket.send(forSub(snapshot, sub));
          socket.send(forSub(delta, sub));
          socket.close(code, reason);
        },
      });
      const run = runProbe([
        ...args(dispatch),
        "--reconnect-spread-ms",
        String(NO_TIMER_SPREAD_MS),
      ]);
      await lineBy(run, "second subscribe", () => dispatch.received.length === 2);
      expect(await exitAfter(run, "SIGINT")).toBe(0);

      expect(dispatch.received).toEqual([
        { sub: "probe", type: "subscribe", view },
        { resume: { revs: next.revs, seq: change.seq }, sub: "probe", type: "subscribe", view },
      ]);
      expect(
        run.lines.map((line) => {
          if (line.type === "open") return `open ${line.resume}`;
          if (line.type === "close") return `close ${line.code} wait ${line.wait_ms}`;
          return line.type;
        })
      ).toEqual([
        "open null",
        "snapshot",
        "delta",
        `close ${code} wait null`,
        `open ${change.seq}`,
      ]);
    },
    rowLimit("short", "short")
  );
}

test(
  "after a restart close the probe reconnects within the spread and resumes with the change and revisions it holds",
  async () => {
    const dispatch = probeDispatch({
      onSubscribe(socket, sub, count) {
        if (count > 1) return;
        socket.send(forSub(snapshot, sub));
        socket.send(forSub(delta, sub));
        socket.close(1012, "service restart");
      },
    });
    const run = runProbe([...args(dispatch), "--reconnect-spread-ms", "50"]);
    await lineBy(run, "second subscribe", () => dispatch.received.length === 2);
    expect(await exitAfter(run, "SIGINT")).toBe(0);

    expect(dispatch.received).toEqual([
      { sub: "probe", type: "subscribe", view },
      { resume: { revs: next.revs, seq: change.seq }, sub: "probe", type: "subscribe", view },
    ]);
    expect(
      run.lines.map((line) => {
        if (line.type === "open") return `open ${line.resume}`;
        if (line.type === "close") return `close ${line.code}`;
        return line.type;
      })
    ).toEqual(["open null", "snapshot", "delta", "close 1012", `open ${change.seq}`]);
    expect(closes(run.lines)[0].wait_ms).toBeWithin(0, 50);
  },
  rowLimit("short", "short")
);

test(
  "each close line reports the wait, which --reconnect-spread-ms 0 makes zero after a restart",
  async () => {
    const dispatch = probeDispatch({
      onSubscribe(socket, _sub, count) {
        if (count <= 2) socket.close(1012, "service restart");
      },
    });
    const run = runProbe([...args(dispatch), "--reconnect-spread-ms", "0"]);
    await lineBy(run, "second close line", () => closes(run.lines).length === 2);
    expect(await exitAfter(run, "SIGINT")).toBe(0);

    expect(closes(run.lines).map((line) => ({ code: line.code, wait_ms: line.wait_ms }))).toEqual([
      { code: 1012, wait_ms: 0 },
      { code: 1012, wait_ms: 0 },
    ]);
  },
  rowLimit("short", "short")
);

test(
  "a refused upgrade ends the probe with exit 1, naming the refusal",
  async () => {
    const dispatch = probeDispatch({ onSubscribe() {} });
    const run = await runProbeToEnd(args(dispatch, "not-the-token"));
    expect(run.code).toBe(1);
    expect(dispatch.upgrades).toEqual(["Bearer not-the-token"]);
    expect(run.stderr).toContain("Dispatch refused the connection to ws://127.0.0.1:");
    expect(
      endsOf(run.stdout),
      "the probe wrote an end line when Dispatch refused its connection"
    ).toEqual([]);
    expect(linesOf(run.stdout).map(({ at: _at, ...line }) => line)).toEqual([
      { code: 1006, reason: "", type: "close", wait_ms: null },
    ]);
  },
  rowLimit("short")
);

test(
  "a refused view ends the watch with exit 1, naming the code",
  async () => {
    const dispatch = probeDispatch({
      onSubscribe(socket, sub) {
        socket.send(
          JSON.stringify({
            code: "INVALID_QUERY",
            message: "window is wider than 84 days",
            sub,
            type: "error",
          })
        );
      },
    });
    const run = await runProbeToEnd(args(dispatch));
    expect(run.code).toBe(1);
    expect(run.stderr).toContain(
      "Dispatch refused the view: INVALID_QUERY: window is wider than 84 days"
    );
    expect(
      endsOf(run.stdout),
      "the probe wrote an end line when Dispatch refused its view"
    ).toEqual([]);
  },
  rowLimit("short")
);

test(
  "the probe's own end line comes no sooner than --minutes after its open",
  async () => {
    const dispatch = probeDispatch({ onSubscribe() {} });
    const run = await runProbeToEnd(args(dispatch, TOKEN, "0.01"));
    expect(run.code).toBe(0);
    const opens = opensOf(run.stdout);
    const ends = endsOf(run.stdout);
    expect(
      opens,
      "the probe wrote no open line, or more than one, for its one connection"
    ).toHaveLength(1);
    expect(ends, "the probe wrote no end line when its watch stopped").toHaveLength(1);
    expect(
      Date.parse(ends[0].at) - Date.parse(opens[0].at),
      "the probe's own clock says its watch ended before 600 ms had passed since its open"
    ).toBeGreaterThanOrEqual(600);
    expect(dispatch.received).toEqual([{ sub: "probe", type: "subscribe", view }]);
  },
  rowLimit("short")
);

function heldDispatch(holdMs: number) {
  const released: number[] = [];
  const received: LiveClientFrame[] = [];
  const server = Bun.serve({
    async fetch(request, srv) {
      if (new URL(request.url).pathname !== "/ws/live") {
        return new Response("not found", { status: 404 });
      }
      await Bun.sleep(holdMs);
      released.push(Date.now());
      return srv.upgrade(request) ? undefined : new Response("upgrade failed", { status: 400 });
    },
    hostname: "127.0.0.1",
    port: 0,
    websocket: {
      message(_socket, raw) {
        received.push(JSON.parse(String(raw)) as LiveClientFrame);
      },
    },
  });
  kills.push(() => server.stop(true));
  return { received, released, url: `http://127.0.0.1:${server.port}` };
}

test(
  "the watch subscribes and ends on its own when its socket opens late",
  async () => {
    const dispatch = heldDispatch(2_500);
    const run = await runProbeToEnd(args(dispatch, TOKEN, "0.01"));
    expect(run.code).toBe(0);
    const opens = opensOf(run.stdout);
    const ends = endsOf(run.stdout);
    expect(dispatch.released, "the held Dispatch let no upgrade go, or more than one").toHaveLength(
      1
    );
    expect(
      opens,
      "the probe wrote no open line, or more than one, for its one connection"
    ).toHaveLength(1);
    expect(Date.parse(opens[0].at)).toBeGreaterThanOrEqual(dispatch.released[0]);
    expect(ends, "the probe wrote no end line when its late-opening watch stopped").toHaveLength(1);
    expect(
      Date.parse(ends[0].at) - Date.parse(opens[0].at),
      "the probe's own clock says its late-opening watch ended before 600 ms had passed since its open"
    ).toBeGreaterThanOrEqual(600);
    expect(dispatch.received).toEqual([{ sub: "probe", type: "subscribe", view }]);
  },
  rowLimit("short")
);

const heldUnderMs = 3_400;

test(
  "a watch whose socket never opens ends on its own, and not as a clean watch",
  async () => {
    const accepted: number[] = [];
    const closed = Promise.withResolvers<number>();
    const silent = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: {
        close() {
          closed.resolve(performance.now());
        },
        data() {},
        open() {
          accepted.push(performance.now());
        },
      },
    });
    try {
      const openWithinMs = 1_000;
      const argv = args({ url: `http://127.0.0.1:${silent.port}` }, TOKEN, "0.01");
      argv.push("--open-within", `${openWithinMs / 1_000}`);
      const run = await runProbeToEnd(argv);
      expect(run.code).toBe(1);
      expect(
        run.stderr,
        "the probe's stderr does not say the socket missed the 1 s that --open-within gave it"
      ).toContain("did not open within 1 s (--open-within)");
      expect(
        endsOf(run.stdout),
        "the probe wrote an end line when its socket never opened"
      ).toEqual([]);
      expect(
        accepted,
        "the silent server accepted no connection from the probe, or more than one"
      ).toHaveLength(1);
      const close = await beforeDeadline(closed.promise, performance.now() + heldUnderMs);
      if (close === pastDeadline) {
        throw new Error(
          `the silent server saw no close of the probe's connection within ${heldUnderMs} ms of ` +
            "the probe's exit"
        );
      }
      const held = close - accepted[0];
      expect(
        held,
        `the probe gave up on its connection before ${openWithinMs / 2} ms, half the ` +
          `${openWithinMs} ms that --open-within gave it`
      ).toBeGreaterThanOrEqual(openWithinMs / 2);
      expect(
        held,
        `the probe held its connection for ${heldUnderMs} ms or longer, more than three times the ` +
          `largest hold, 1 123.0 ms, that a correct ${openWithinMs} ms timer showed under load, in ` +
          `30 runs of this row alone, against the ${openWithinMs} ms that --open-within gave it`
      ).toBeLessThan(heldUnderMs);
    } finally {
      silent.stop(true);
    }
  },
  rowLimit("short")
);

test(
  "a missing flag is a usage error, exit 2",
  async () => {
    const dispatch = probeDispatch({ onSubscribe() {} });
    const run = await runProbeToEnd(args(dispatch).slice(0, 4));
    expect(run.code).toBe(2);
    expect(run.stderr).toContain("--minutes is required");
    expect(dispatch.upgrades).toEqual([]);
  },
  rowLimit("short")
);

function slowDispatch(answer: (url: URL) => Response | Promise<Response>) {
  const reads: string[] = [];
  const server = Bun.serve({
    fetch(request, srv) {
      const url = new URL(request.url);
      if (url.pathname === "/ws/live") {
        return srv.upgrade(request) ? undefined : new Response("upgrade failed", { status: 400 });
      }
      reads.push(url.pathname);
      return answer(url);
    },
    hostname: "127.0.0.1",
    idleTimeout: 0,
    port: 0,
    websocket: {
      message(socket, raw) {
        const frame = JSON.parse(String(raw)) as LiveClientFrame;
        if (frame.type === "subscribe") socket.send(forSub(snapshot, frame.sub));
      },
    },
  });
  kills.push(() => server.stop(true));
  return { reads, url: `http://127.0.0.1:${server.port}` };
}

function compareArgs(url: string, readWithin: string): string[] {
  return [...args({ url }), "--compare", "--read-within", readWithin];
}

test(
  "a --compare read that receives nothing ends the probe by itself after SIGINT with exit 1, naming the route",
  async () => {
    const dispatch = slowDispatch(() => new Promise<Response>(() => {}));
    const run = runProbe(compareArgs(dispatch.url, "1"));
    await lineBy(run, "snapshot line", () => run.lines.some((line) => line.type === "snapshot"));
    expect(await exitAfter(run, "SIGINT")).toBe(1);
    expect(dispatch.reads).toEqual(["/api/v1/delivery/timeline"]);
    const stderr = run.stderr.join("\n");
    expect(stderr).toContain("the read of /api/v1/delivery/timeline?");
    expect(stderr).toContain("received nothing for 1 s (--read-within)");
  },
  rowLimit("short", "short")
);

test(
  "a --compare read whose body keeps arriving is read whole, however long it takes",
  async () => {
    const text = JSON.stringify(heldBody);
    const count = 16;
    const pieces = Array.from({ length: count }, (_, index) =>
      text.slice((index * text.length) / count, ((index + 1) * text.length) / count)
    );
    const dispatch = slowDispatch((url) => {
      if (url.pathname === "/api/v1/delivery/measures") return Response.json(heldBody.measures);
      let sent = 0;
      const encoder = new TextEncoder();
      const body = new ReadableStream<Uint8Array>({
        async pull(controller) {
          if (sent > 0) await Bun.sleep(250);
          controller.enqueue(encoder.encode(pieces[sent] ?? ""));
          sent += 1;
          if (sent === pieces.length) controller.close();
        },
      });
      return new Response(body, { headers: { "content-type": "application/json" } });
    });
    const run = runProbe(compareArgs(dispatch.url, String(REQUEST_DEADLINE_MS / 1000)));
    await lineBy(run, "snapshot line", () => run.lines.some((line) => line.type === "snapshot"));
    expect(await exitAfter(run, "SIGINT"), run.stderr.join("\n")).toBe(0);
    expect(dispatch.reads).toEqual(["/api/v1/delivery/timeline", "/api/v1/delivery/measures"]);
    expect(comparisons(run.lines).map((line) => [line.route.split("?")[0], line.equal])).toEqual([
      ["/api/v1/delivery/timeline", true],
      ["/api/v1/delivery/measures", true],
    ]);
  },
  rowLimit("short", "short")
);

for (const [flag, value, refusal] of [
  ["--minutes", "40000", "--minutes is at most 35791.394116 minutes"],
  ["--open-within", "3000000", "--open-within is at most 2147483.647 seconds"],
  ["--read-within", "3000000", "--read-within is at most 2147483.647 seconds"],
] as const) {
  test(
    `${flag} longer than a timer keeps is a usage error, exit 2`,
    async () => {
      const dispatch = probeDispatch({ onSubscribe() {} });
      const argv =
        flag === "--minutes" ? args(dispatch, TOKEN, value) : [...args(dispatch), flag, value];
      const run = await runProbeToEnd(argv);
      expect(run.code).toBe(2);
      expect(run.stderr).toContain(refusal);
      expect(dispatch.upgrades).toEqual([]);
    },
    rowLimit("short")
  );
}

test(
  "a --reconnect-spread-ms no timer can hold is a usage error, exit 2",
  async () => {
    const dispatch = probeDispatch({ onSubscribe() {} });
    const run = await runProbeToEnd([
      ...args(dispatch, TOKEN, "0.01"),
      "--reconnect-spread-ms",
      String(2 ** 31),
    ]);
    expect(run.code).toBe(2);
    expect(run.stderr).toContain("--reconnect-spread-ms");
    expect(dispatch.upgrades).toEqual([]);
  },
  rowLimit("short")
);

test(
  "a blank --reconnect-spread-ms is a usage error, exit 2",
  async () => {
    const dispatch = probeDispatch({ onSubscribe() {} });
    const run = await runProbeToEnd([
      ...args(dispatch, TOKEN, "0.01"),
      "--reconnect-spread-ms",
      "  ",
    ]);
    expect(run.code).toBe(2);
    expect(run.stderr).toContain("--reconnect-spread-ms");
    expect(dispatch.upgrades).toEqual([]);
  },
  rowLimit("short")
);

test("--reconnect-spread-ms is the window the first attempt's wait is drawn from", () => {
  const DAY_MS = 24 * 3_600_000;
  for (const spreadMs of [RECONNECT_SPREAD_MS, DAY_MS, 5]) {
    for (const draw of [0, 0.25, 0.75]) {
      expect(reconnectWaitMs(0, spreadMs, () => draw)).toBe(draw * spreadMs);
    }
  }
  expect(reconnectWaitMs(0, RECONNECT_SPREAD_MS, () => 0.25)).toBe(reconnectDelayMs(0, () => 0.25));
  for (const attempt of [1, 5]) {
    for (const draw of [0, 0.75]) {
      const page = reconnectDelayMs(attempt, () => draw);
      expect(reconnectWaitMs(attempt, DAY_MS, () => draw)).toBe(page);
      expect(reconnectWaitMs(attempt, 5, () => draw)).toBe(page);
    }
  }
});
