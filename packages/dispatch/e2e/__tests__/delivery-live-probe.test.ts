import { afterEach, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { AgentsLiveBody } from "@legion/contracts";
import {
  type FakeDispatchCall,
  type FakeDispatchServer,
  startFakeDispatch,
} from "@legion/envoy-client/test/fake-dispatch";
import type { ServerWebSocket } from "bun";

import after from "../../../contracts/fixtures/live/after.json";
import agentsAfter from "../../../contracts/fixtures/live/agents_after.json";
import agentsDelta from "../../../contracts/fixtures/live/agents_delta.json";
import agentsSnapshot from "../../../contracts/fixtures/live/agents_snapshot.json";
import credentialAfter from "../../../contracts/fixtures/live/credential_requests_after.json";
import credentialDelta from "../../../contracts/fixtures/live/credential_requests_delta.json";
import credentialSnapshot from "../../../contracts/fixtures/live/credential_requests_snapshot.json";
import delta from "../../../contracts/fixtures/live/delta.json";
import error from "../../../contracts/fixtures/live/error.json";
import heartbeat from "../../../contracts/fixtures/live/heartbeat.json";
import inboxAfter from "../../../contracts/fixtures/live/inbox_after.json";
import inboxDelta from "../../../contracts/fixtures/live/inbox_delta.json";
import inboxSnapshot from "../../../contracts/fixtures/live/inbox_snapshot.json";
import legionDelta from "../../../contracts/fixtures/live/legion_delta.json";
import legionSnapshot from "../../../contracts/fixtures/live/legion_snapshot.json";
import snapshot from "../../../contracts/fixtures/live/snapshot.json";
import { REQUEST_DEADLINE_MS } from "../../web/src/api/client";
import { RECONNECT_SPREAD_MS, reconnectDelayMs } from "../../web/src/api/live-socket";
import type {
  AgentStateRow,
  CredentialPendingRow,
  DeliveryLiveDelta,
  DeliveryLiveSnapshot,
  DeliveryLiveView,
  DeliveryTimelineWithMeasures,
  LiveClientFrame,
} from "../../web/src/api/types";
import { ORDERS } from "../../web/src/features/delivery/lib/applyDelta";
import {
  AGENTS_ROUTE_STOOD_MS,
  AgentsComparison,
  type AgentsRow,
  agentsInView,
  agentsRowsOf,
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

// The probe runs as an agent runs it, a process of its own, against a stand-in for Dispatch that
// replays the frames Dispatch's own diff writes (packages/contracts/fixtures/live): a
// timeline snapshot, the delta of a deploy, a merge and two pull requests leaving the window, a
// heartbeat, an error, and the snapshot a page subscribing after the delta gets; and each list
// view's snapshot, its delta, and the snapshot a page subscribing after that delta gets.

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
  /** Answers the probe's `count`th subscribe (from 1) on `socket`, for its subscription `sub`. */
  readonly onSubscribe: (socket: ServerWebSocket<undefined>, sub: string, count: number) => void;
  /** Each GET route's body, by path. */
  readonly routes?: Readonly<Record<string, unknown>>;
  /** Answers every GET in place of `routes`, for a route whose answer reads the request. */
  readonly handler?: (call: FakeDispatchCall) => Response;
}

interface Run {
  /** What a failure calls the probe: this file, its command with its arguments, and its
   *  environment, as `named` writes a bounded child. */
  readonly named: string;
  readonly lines: readonly ProbeLine[];
  readonly stderr: readonly string[];
  /** Answers whether the probe has exited and both its output streams are read to their end. */
  readonly ended: () => boolean;
  /** Sends the probe `signal`, as a Ctrl-C does. */
  kill(signal: NodeJS.Signals): void;
  /** The exit code, once both output streams are read to their end. */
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

/** `fixture` as Dispatch sends it to the subscription `sub`. */
const forSub = (fixture: object, sub: string) => JSON.stringify({ ...fixture, sub });

/** A Dispatch the probe watches, on a loopback port of its own: the probe's bearer, the routes
 *  `--compare` reads (or the handler that answers them), and `onSubscribe` answering the `count`th
 *  subscribe (from 1). */
function probeDispatch(script: Script): FakeDispatchServer<LiveClientFrame> {
  const dispatch = startFakeDispatch<LiveClientFrame>({
    handler: script.handler,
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

/** The probe as the seven rows that drive it start it: a process of its own, which the row reads
 *  line by line and signals itself, so it is no bounded child, since a bound would kill a process
 *  the row still uses. Each of those rows waits for the line it needs through `lineBy` and for the
 *  probe's exit through `exitAfter`, and each of those waits ends at the short bound, failing with
 *  the name of what it waited for. `afterEach` kills the probe after every row. */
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
    // The probe writes one JSON object per line; the assertions read each as the line it names.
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

/** What the probe wrote so far, as a failure quotes it: its lines as JSON, then its stderr. */
function wroteSoFar(run: Run): string {
  return `${JSON.stringify(run.lines)} ${run.stderr.join("\n")}`;
}

/** Waits, as `whether` does, until `holds` answers true for `run`. Where the probe ends first, or
 *  the short bound passes first, it fails naming `what`, the line the row waits for, beside the
 *  lines the probe wrote so far. */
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

/** Sends the probe `signal`, as a Ctrl-C does, and answers its exit code once it has exited and
 *  both its output streams have ended. It waits for that as `whether` does, and where the short
 *  bound passes first it fails naming the probe, its argv, the signal it was sent and the bound,
 *  beside the lines the probe wrote so far. */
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

/** The probe as the rows that wait for its exit alone start it: a bounded child, read whole once
 *  it has ended. They read the exit status and the stderr, which is what the run itself answers
 *  with, so this adds nothing to it. No row drives this one, so its bound stops nothing a row is
 *  still using. */
function runProbeToEnd(args: readonly string[]) {
  return runBounded({
    argv: [process.execPath, probe, ...args],
    bound: "short",
    cwd: dispatchPackage,
    from: import.meta.url,
  });
}

/** Every line of the probe's whole stdout, each the JSON object it writes on one line. */
function linesOf(stdout: string): ProbeLine[] {
  return stdout
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as ProbeLine);
}

/** The `open` lines of the probe's whole stdout. */
function opensOf(stdout: string): ProbeOpenLine[] {
  return linesOf(stdout).filter((line): line is ProbeOpenLine => line.type === "open");
}

/** The `end` lines of the probe's whole stdout. */
function endsOf(stdout: string): ProbeEndLine[] {
  return linesOf(stdout).filter((line): line is ProbeEndLine => line.type === "end");
}

/** An hour: longer than any row of this file lasts, so the watch of a probe a row drives ends only
 *  on the SIGINT the row sends, and a probe that ignores it fails the row's wait for its exit by
 *  name at the short bound rather than ending its watch on its own at `--minutes`. */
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

/** Each key of `record`'s maps, counted. */
const sizes = (record: Readonly<Record<string, object>>) =>
  Object.fromEntries(
    Object.entries(record).map(([key, value]) => [key, Object.keys(value).length])
  );
/** Each key of `record`'s maps, named. */
const names = (record: Readonly<Record<string, object>>) =>
  Object.fromEntries(Object.entries(record).map(([key, value]) => [key, Object.keys(value)]));
const ids = (items: readonly { readonly id: string | number }[]) => items.map((item) => item.id);
const comparisons = (lines: readonly ProbeLine[]) =>
  lines.filter((line): line is ProbeCompareLine => line.type === "compare");
const closes = (lines: readonly ProbeLine[]) =>
  lines.filter((line): line is ProbeCloseLine => line.type === "close");
const nothing = {
  agents: null,
  asks: null,
  changed_at: null,
  counts: null,
  maps: null,
  pending: null,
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
        prs: { remove: prsChange.remove, upsert: prsChange.upsert.map((pr) => pr.id) },
        // Each list's rows by their key, as a remove names them: a run by its id in decimal.
        runs: { remove: runsChange.remove, upsert: runsChange.upsert.map((run) => String(run.id)) },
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
    // The delta names the deploy's run, the merge and the two pull requests that left.
    expect(prsChange.remove).toEqual(["acme/widgets#1", "acme/widgets#2"]);
    expect(ids(runsChange.upsert)).toEqual([42]);

    // What the probe holds is the snapshot a page subscribing afterwards gets. A delta never
    // carries freshness, which has its own frame, so it is the one field the two may differ in.
    const applied = (await Bun.file(bodyFile).json()) as ProbeHeld;
    const { freshness: _applied, ...appliedBody } = applied.body as DeliveryTimelineWithMeasures;
    const { freshness: _next, ...expectedBody } = nextBody;
    expect(appliedBody).toEqual(expectedBody);
    expect(applied.revs).toEqual(next.revs);
    expect(applied.seq).toBe(change.seq);
    expect(applied.changed_at).toBe(change.changed_at);

    // --compare reads both routes for the window the delta moved to, with the view's own query.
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
        agents: null,
        equal: true,
        measures: allEqual,
        prs: same,
        route: "/api/v1/delivery/timeline",
        rows: null,
        runs: same,
        status: 200,
        type: "compare",
      },
      {
        agents: null,
        equal: true,
        measures: allEqual,
        prs: null,
        route: "/api/v1/delivery/measures",
        rows: null,
        runs: null,
        status: 200,
        type: "compare",
      },
    ]);
  },
  // The wait for the error line, then the wait for the exit after SIGINT.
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
  // The wait for the delta line, then the wait for the exit after SIGINT.
  rowLimit("short", "short")
);

const legionView: DeliveryLiveView = { kind: "legion", project: "ACME" };
const legionTarget = "/api/v1/projects/ACME/legion/board";

/** `args` watching `other` in place of the timeline. */
const viewArgs = (dispatch: { readonly url: string }, other: object) =>
  args(dispatch).map((arg) => (arg === JSON.stringify(view) ? JSON.stringify(other) : arg));

/** `args` with the Legion board in place of the timeline. */
const legionArgs = (dispatch: { readonly url: string }) => viewArgs(dispatch, legionView);

/** Replay the Go diff's own frames, including the removed issue's null entry. */
function sendLegionFrames(socket: ServerWebSocket<undefined>, sub: string) {
  socket.send(forSub(legionSnapshot, sub));
  socket.send(forSub(legionDelta, sub));
}

/** The GET reads an hour after the last recompute. ACME-2 grows for 2.5 hours from the
 *  snapshot, ACME-3 for one hour from the delta, and ACME-4 is gone. */
function legionRead(childWorkHours = 7) {
  const readAt = "2026-10-03T02:30:00Z";
  return {
    ...legionSnapshot.body,
    ...legionDelta.set,
    computed_at: readAt,
    header: { ...legionDelta.set.header, facts_cursor_age_seconds: 3607 },
    issues: {
      "ACME-1": legionSnapshot.body.issues["ACME-1"],
      "ACME-2": {
        ...legionSnapshot.body.issues["ACME-2"],
        as_of: readAt,
        hours_by_phase: { design: 1.5, implementing: 5.5 },
        slot_hours: 5.5,
        work_hours: childWorkHours,
        work_last_at: readAt,
      },
      "ACME-3": {
        ...legionDelta.maps.issues["ACME-3"],
        as_of: readAt,
        hours_by_phase: { design: 1.25 },
        slot_hours: 1.25,
        work_hours: 1.25,
        work_last_at: readAt,
      },
    },
  };
}

test(
  "a legion view's --compare grows each issues entry of the push and of the GET to one moment and finds them equal",
  async () => {
    const dispatch = probeDispatch({
      onSubscribe: sendLegionFrames,
      routes: { [legionTarget]: legionRead() },
    });
    const run = runProbe([...legionArgs(dispatch), "--compare"]);
    await lineBy(run, "delta line", () => run.lines.some((line) => line.type === "delta"));
    expect(await exitAfter(run, "SIGINT")).toBe(0);

    expect(dispatch.received).toEqual([{ sub: "probe", type: "subscribe", view: legionView }]);
    // The snapshot counts the board's one map, and the delta names the entry it sends.
    const frames = run.lines.filter(
      (line): line is ProbeFrameLine => line.type === "snapshot" || line.type === "delta"
    );
    expect(frames.map((line) => [line.type, line.maps])).toEqual([
      ["snapshot", { issues: 4 }],
      ["delta", { issues: ["ACME-3", "ACME-4"] }],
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
  // The wait for the delta line, then the wait for the exit after SIGINT.
  rowLimit("short", "short")
);

test(
  "a legion view's --compare names an issues value that differs past 0.001 hour at one moment, and exits 1",
  async () => {
    const dispatch = probeDispatch({
      onSubscribe: sendLegionFrames,
      routes: { [legionTarget]: legionRead(7.02) },
    });
    const run = runProbe([...legionArgs(dispatch), "--compare"]);
    await lineBy(run, "delta line", () => run.lines.some((line) => line.type === "delta"));
    expect(await exitAfter(run, "SIGINT")).toBe(1);

    expect(comparisons(run.lines).map(({ equal, measures }) => ({ equal, measures }))).toEqual([
      { equal: false, measures: { differ: ["issues.ACME-2.work_hours"], equal: false } },
    ]);
  },
  // The wait for the delta line, then the wait for the exit after SIGINT.
  rowLimit("short", "short")
);

// A list view is one reader's list in the delivery views' frames: each row by its key
// (`record_id` for a credential request, `id` for an ask), and a `seq` that counts its
// subscription's frames, so each delta's is one more than the frame's before it.
const credentialView = { kind: "credential_requests" } as const;
const credentialRead = "/api/v1/credential-requests?approver=me";
const inboxView = { kind: "inbox" } as const;
const inboxTarget = "/api/v1/inbox";
const rowsEqual = { differ: [], equal: true, extra: [], missing: [] };

test(
  "the probe writes one line per frame of a credential_requests view",
  async () => {
    const sent: string[] = [];
    const dispatch = probeDispatch({
      onSubscribe(socket, sub) {
        for (const text of [forSub(credentialSnapshot, sub), forSub(credentialDelta, sub)]) {
          sent.push(text);
          socket.send(text);
        }
      },
      // The route answers the rows in the broker's order, and the view in its own (pending
      // before expired, each newest first, then by record id): here the two are reversed.
      routes: {
        "/api/v1/credential-requests": { pending: [...credentialAfter.body.pending].reverse() },
      },
    });
    const bodyFile = join(scratch(), "body.json");
    const run = runProbe([
      ...viewArgs(dispatch, credentialView),
      "--compare",
      "--body-file",
      bodyFile,
    ]);
    await lineBy(run, "delta line", () => run.lines.some((line) => line.type === "delta"));
    expect(await exitAfter(run, "SIGINT"), run.stderr.join("\n")).toBe(0);

    expect(dispatch.received).toEqual([{ sub: "probe", type: "subscribe", view: credentialView }]);
    const bytes = sent.map((text) => Buffer.byteLength(text));
    const pendingChange = credentialDelta.items.pending;
    expect(
      run.lines.filter((line) => line.type !== "compare").map(({ at: _at, ...line }) => line)
    ).toEqual([
      { resume: null, type: "open" },
      {
        ...nothing,
        bytes: bytes[0],
        pending: credentialSnapshot.body.pending.length,
        seq: credentialSnapshot.seq,
        type: "snapshot",
      },
      {
        ...nothing,
        bytes: bytes[1],
        counts: {},
        maps: {},
        // Each request by its record_id, the key its remove and its revision name it by.
        pending: {
          remove: pendingChange.remove,
          upsert: pendingChange.upsert.map((request) => request.record_id),
        },
        seq: credentialDelta.seq,
        set: ["total"],
        type: "delta",
      },
    ]);

    // What the probe holds is the snapshot a page subscribing afterwards gets.
    const applied = (await Bun.file(bodyFile).json()) as ProbeHeld;
    const expected = credentialAfter as unknown as DeliveryLiveSnapshot;
    expect(applied.body).toEqual(expected.body);
    expect(applied.revs).toEqual(expected.revs);
    expect(applied.seq).toBe(credentialDelta.seq);

    // --compare reads the reader's own requests, as the page reads them.
    expect(dispatch.reads.map((url) => url.pathname + url.search)).toEqual([credentialRead]);
    expect(comparisons(run.lines).map(({ at: _at, ...line }) => line)).toEqual([
      {
        agents: null,
        equal: true,
        measures: null,
        prs: null,
        route: credentialRead,
        rows: rowsEqual,
        runs: null,
        status: 200,
        type: "compare",
      },
    ]);
  },
  // The wait for the delta line, then the wait for the exit after SIGINT.
  rowLimit("short", "short")
);

/** `value` with every display tree left out, as Dispatch answers a request without
 *  `Dispatch-Trees: 1`: each tree field's name ends in `_tree`, and the field is left out unless
 *  the request asks for it. */
function withoutTrees(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withoutTrees);
  if (typeof value !== "object" || value === null) return value;
  return Object.fromEntries(
    Object.entries(value)
      .filter(([key]) => !key.endsWith("_tree"))
      .map(([key, item]) => [key, withoutTrees(item)])
  );
}

/** A Dispatch that answers the Inbox route with `rows`, their display trees only to a request
 *  that asks for them, as the browser does, and replays the inbox view's frames. */
function inboxDispatch(rows: readonly object[]): FakeDispatchServer<LiveClientFrame> {
  return probeDispatch({
    handler: (call) =>
      call.url.pathname === inboxTarget
        ? Response.json(call.headers.get("Dispatch-Trees") === "1" ? rows : withoutTrees(rows))
        : Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 }),
    onSubscribe(socket, sub) {
      socket.send(forSub(inboxSnapshot, sub));
      socket.send(forSub(inboxDelta, sub));
    },
  });
}

test(
  "an inbox view's --compare passes when the body equals the route and fails when one row differs",
  async () => {
    const rows = inboxAfter.body.asks;
    const same = inboxDispatch(rows);
    const passing = runProbe([...viewArgs(same, inboxView), "--compare"]);
    await lineBy(passing, "delta line", () => passing.lines.some((line) => line.type === "delta"));
    expect(await exitAfter(passing, "SIGINT"), passing.stderr.join("\n")).toBe(0);
    expect(same.reads.map((url) => url.pathname + url.search)).toEqual([inboxTarget]);
    expect(
      comparisons(passing.lines).map(({ equal, route, rows }) => ({ equal, route, rows }))
    ).toEqual([{ equal: true, route: inboxTarget, rows: rowsEqual }]);

    const [first, ...rest] = rows;
    if (first === undefined) throw new Error("inbox_after.json holds an ask");
    const differing = inboxDispatch([{ ...first, question: "Ship the fix on Monday?" }, ...rest]);
    const failing = runProbe([...viewArgs(differing, inboxView), "--compare"]);
    await lineBy(failing, "delta line", () => failing.lines.some((line) => line.type === "delta"));
    expect(await exitAfter(failing, "SIGINT")).toBe(1);
    expect(
      comparisons(failing.lines).map(({ equal, route, rows }) => ({ equal, route, rows }))
    ).toEqual([
      {
        equal: false,
        route: inboxTarget,
        rows: { differ: [`asks[${first.id}].question`], equal: false, extra: [], missing: [] },
      },
    ]);
  },
  // For each of the two probes, the wait for the delta line, then the wait for its exit.
  rowLimit("short", "short", "short", "short")
);

/** A Dispatch that answers the GET of `path` with `answer`, and each subscribe with one snapshot of
 *  `body` whose list `list` holds `rows`, each row with a revision under its `key`. */
function snapshotDispatch(
  path: string,
  answer: unknown,
  list: "agents" | "asks" | "pending",
  key: string,
  rows: readonly object[],
  body: Readonly<Record<string, unknown>>
): FakeDispatchServer<LiveClientFrame> {
  return probeDispatch({
    handler: (call) =>
      call.url.pathname === path
        ? Response.json(answer)
        : Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 }),
    onSubscribe(socket, sub) {
      const revs = Object.fromEntries(
        rows.map((row) => [
          String((row as Readonly<Record<string, unknown>>)[key]),
          "0123456789abcdef",
        ])
      );
      socket.send(
        forSub(
          {
            body: { ...body, [list]: rows },
            changed_at: null,
            revs: { counts: {}, fields: {}, items: { [list]: revs }, maps: {} },
            seq: "1",
            type: "snapshot",
          },
          sub
        )
      );
    },
  });
}

// A list view holds the route's first rows up to its kind's bound, 500 asks or 200 credential
// requests, and `total` counts the rest, so --compare reads that many of the route's rows whatever
// the body holds: a body cut at the bound equals a longer route, and a body that holds no row is
// not equal to a route of five.
test(
  "a list view's --compare reads the route's rows up to the kind's bound: a body cut at it passes, and an empty body against five rows fails",
  async () => {
    const compared = async (dispatch: FakeDispatchServer<LiveClientFrame>, watched: object) => {
      const run = runProbe([...viewArgs(dispatch, watched), "--compare"]);
      await lineBy(run, "snapshot line", () => run.lines.some((line) => line.type === "snapshot"));
      const code = await exitAfter(run, "SIGINT");
      return {
        code,
        lines: comparisons(run.lines).map(({ equal, route, rows }) => ({ equal, route, rows })),
      };
    };
    const [ask] = inboxAfter.body.asks;
    if (ask === undefined) throw new Error("inbox_after.json holds an ask");
    const asks = Array.from({ length: 501 }, (_, n) => ({
      ...ask,
      id: `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`,
    }));
    const [request] = credentialAfter.body.pending;
    if (request === undefined) throw new Error("credential_requests_after.json holds a request");
    const requests = Array.from(
      { length: 201 },
      (_, n) =>
        ({
          ...request,
          record_id: `record-${String(n).padStart(3, "0")}`,
        }) as unknown as CredentialPendingRow
    ).sort(ORDERS.pending);

    // The 501st ask is past the bound, and the route's count is the body's total.
    expect(
      await compared(
        snapshotDispatch(inboxTarget, asks, "asks", "id", asks.slice(0, 500), { total: 501 }),
        inboxView
      )
    ).toEqual({ code: 0, lines: [{ equal: true, route: inboxTarget, rows: rowsEqual }] });
    // The 201st request is past the bound; the route answers in the broker's order, reversed here.
    expect(
      await compared(
        snapshotDispatch(
          "/api/v1/credential-requests",
          { pending: [...requests].reverse() },
          "pending",
          "record_id",
          requests.slice(0, 200),
          { broker: "answered", total: 201 }
        ),
        credentialView
      )
    ).toEqual({ code: 0, lines: [{ equal: true, route: credentialRead, rows: rowsEqual }] });
    // A body that holds no row, under its total of five, misses every row of the route.
    const five = asks.slice(0, 5);
    expect(
      await compared(snapshotDispatch(inboxTarget, five, "asks", "id", [], { total: 5 }), inboxView)
    ).toEqual({
      code: 1,
      lines: [
        {
          equal: false,
          route: inboxTarget,
          rows: { differ: [], equal: false, extra: [], missing: five.map((row) => row.id) },
        },
      ],
    });
  },
  // For each of the three probes, the wait for the snapshot line, then the wait for its exit.
  rowLimit("short", "short", "short", "short", "short", "short")
);

// A view of every session holds the first 5,000 sessions by session id, and `GET /api/v1/agents`
// answers every session, newest heartbeat first. A complete body of those 5,000 equals a route of
// 5,001 at the first read: the 5,001st is no item, and the route's first 5,000 in its own order,
// which leave out the first session id, are not what the body is compared with. A complete body
// that lacks the 5,000th session is not cut short at its own last row: that session stays an item
// the route holds and the body lacks, with no verdict before its answer has stood 15 s, and the
// 5,001st stays out.
test(
  "an agents view of every session is compared with the route's first 5,000 sessions by session id",
  async () => {
    const agentsView = { all: true, kind: "agents" } as const;
    const sessions = Array.from({ length: 5_001 }, (_, n) => ({
      capabilities: [],
      dir: "/work",
      host: "box",
      last_seen: null,
      machine_id: "box",
      roles: [],
      session_id: `session-${String(n).padStart(4, "0")}`,
      state: "live",
      title: `Session ${n}`,
    }));
    const body = {
      complete: true,
      last_activity: {},
      last_seen: {},
      listener: "answered",
      open_asks: {},
      tmux_place: {},
      total: 5_001,
    };
    const route = [...sessions].reverse();
    const watching = (dispatch: FakeDispatchServer<LiveClientFrame>) => [
      ...args(dispatch, TOKEN, "0.01").map((arg) =>
        arg === JSON.stringify(view) ? JSON.stringify(agentsView) : arg
      ),
      "--compare",
    ];

    // Every item has its verdict at the first read, so the probe ends on its own.
    const whole = snapshotDispatch(
      "/api/v1/agents",
      route,
      "agents",
      "session_id",
      sessions.slice(0, 5_000),
      body
    );
    const ended = await runProbeToEnd(watching(whole));
    expect(ended.code, ended.stderr).toBe(0);
    const [line, ...more] = comparisons(linesOf(ended.stdout));
    expect(more).toEqual([]);
    expect(line?.agents?.failed).toEqual([]);
    expect(line?.agents?.unknown).toEqual([]);
    expect(line?.agents?.passed).toBeGreaterThan(0);

    // The 5,000th session, inside the bound, waits on its 15 s; a Ctrl-C ends the comparison.
    const short = snapshotDispatch(
      "/api/v1/agents",
      route,
      "agents",
      "session_id",
      sessions.slice(0, 4_999),
      body
    );
    const run = runProbe(watching(short));
    await lineBy(run, "end line", () => run.lines.some((each) => each.type === "end"));
    await lineBy(run, "first read of the route", () => short.reads.length > 0);
    expect(await exitAfter(run, "SIGINT"), run.stderr.join("\n")).toBe(0);
    const [shortLine, ...shortMore] = comparisons(run.lines);
    expect(shortMore).toEqual([]);
    expect(shortLine?.agents?.failed).toEqual([]);
    expect(shortLine?.agents?.unknown).toEqual(["session-4999"]);
  },
  // The bounded probe that ends on its own, then for the second the wait for the end line, for
  // the first read of the route, and for the exit after SIGINT.
  rowLimit("short", "short", "short", "short")
);

// A comparison that judged no item, passed or failed, compared nothing. A view of every session
// whose body and route hold no session has no item, so every item has its verdict at the first
// read and the comparison ends there; the probe names it UNKNOWN on stderr and fails.
test(
  "an agents view's --compare that judges no item prints UNKNOWN and exits 1",
  async () => {
    const agentsView = { all: true, kind: "agents" } as const;
    const empty = snapshotDispatch("/api/v1/agents", [], "agents", "session_id", [], {
      complete: true,
      last_activity: {},
      last_seen: {},
      listener: "answered",
      open_asks: {},
      tmux_place: {},
      total: 0,
    });
    const ended = await runProbeToEnd([
      ...args(empty, TOKEN, "0.01").map((arg) =>
        arg === JSON.stringify(view) ? JSON.stringify(agentsView) : arg
      ),
      "--compare",
    ]);
    expect(ended.code, ended.stderr).toBe(1);
    expect(empty.reads.map((url) => url.pathname)).toEqual(["/api/v1/agents"]);
    const [line, ...more] = comparisons(linesOf(ended.stdout));
    expect(more).toEqual([]);
    expect(line?.agents).toEqual({ failed: [], passed: 0, reads: 1, unknown: [] });
    expect(line?.equal).toBe(false);
    expect(ended.stderr).toContain("UNKNOWN: the agents comparison judged no item");
  },
  // The bounded probe that ends on its own.
  rowLimit("short")
);

// An agents view is compared while it goes on: each item, a session id's presence or a field of a
// session both hold, passes once body and route agree on it, fails once the route's answer for it
// stood 15 s while the body differs, and is UNKNOWN where the route never stood 15 s or an
// incomplete body lacks an id the route holds. The comparison runs on the caller's clock, so this
// row moves it as a fake: one read every 2 s, as the probe reads the route.
test("an agents view's --compare passes once body and route agree, fails an item the route held 15 s, and prints UNKNOWN for an id an incomplete body lacks", () => {
  const row = (id: string, overrides: Readonly<Record<string, unknown>> = {}): AgentsRow => ({
    last_seen: null,
    roles: [],
    session_id: id,
    state: "live",
    title: `The ${id} session`,
    ...overrides,
  });
  const byID = (rows: readonly AgentsRow[]) =>
    new Map(rows.map((each) => [String(each.session_id), each]));
  const judge = (
    complete: boolean,
    at: number,
    body: readonly AgentsRow[],
    route: readonly AgentsRow[]
  ) => {
    const comparison = new AgentsComparison(["title", "roles", "state", "last_seen"]);
    for (let moment = 0; moment <= at; moment += 2_000) {
      // a agrees from the first read; b, a join, reaches the body 4 s after the route; c stays
      // live in the body while the route reads it unresponsive; f's title moves on the route at
      // every read, so its answer never stands.
      comparison.observe(
        moment,
        { complete, rows: byID(moment >= 4_000 ? [...body, row("b")] : body) },
        byID([...route, row("f", { title: `f at ${moment}` })])
      );
    }
    return comparison;
  };
  const body = [row("a"), row("c"), row("f")];
  const route = [row("a"), row("b"), row("c", { last_seen: 1, state: "unresponsive" }), row("d")];
  const fields = (id: string) =>
    ["title", "roles", "state", "last_seen"].map((field) => `${id}.${field}`);

  // Before the route has stood 15 s, c differs and has no verdict yet.
  const early = judge(false, AGENTS_ROUTE_STOOD_MS - 2_000, body, route);
  expect(early.decided()).toBe(false);
  expect(early.result(7).failed).toEqual([]);

  // Once it has, c's two fields fail; b passed once the body caught up; d, which the body lacks
  // while it is not complete, and f's title, whose route never stood 15 s, are UNKNOWN.
  const incomplete = judge(false, AGENTS_ROUTE_STOOD_MS + 2_000, body, route).result(9);
  expect(incomplete.failed).toEqual(["c.last_seen", "c.state"]);
  expect(incomplete.unknown).toEqual(["d", "f.title"]);
  const passed = [
    "a",
    ...fields("a"),
    "b",
    ...fields("b"),
    "c",
    "c.roles",
    "c.title",
    "f",
    "f.last_seen",
    "f.roles",
    "f.state",
  ];
  expect(incomplete.passed).toBe(passed.length);

  // Where the body is complete, the id it lacks fails as any other item does.
  const complete = judge(true, AGENTS_ROUTE_STOOD_MS + 2_000, body, route).result(9);
  expect(complete.failed).toEqual(["c.last_seen", "c.state", "d"]);
  expect(complete.unknown).toEqual(["f.title"]);
});

// A view of every session holds, of the sessions its reader may see, the first 5,000 by session
// id; `GET /api/v1/agents` answers every session, newest heartbeat first, and withholds none. The
// comparison runs on the caller's clock, as the row above moves it: one read every 2 s, until the
// route's answers have stood past 15 s.
test("an agents view of every session at its 5,000-row bound compares the rows it can hold: a withheld session inside the bound stays UNKNOWN, a session past it is no item, and a complete body short of its bound fails", () => {
  const id = (n: number) => `session-${String(n).padStart(4, "0")}`;
  const session = (n: number, title = `Session ${n}`): AgentStateRow => ({
    capabilities: [],
    dir: "/work",
    host: "box",
    last_seen: null,
    machine_id: "box",
    roles: [],
    session_id: id(n),
    state: "live",
    title,
  });
  const bodyOf = (agents: AgentStateRow[], complete: boolean, total: number): AgentsLiveBody => ({
    agents,
    complete,
    last_activity: {},
    last_seen: {},
    listener: "answered",
    open_asks: {},
    tmux_place: {},
    total,
  });
  const judge = (body: AgentsLiveBody, route: readonly AgentsRow[]) => {
    const comparison = new AgentsComparison(["title", "roles", "state"]);
    const rows = agentsRowsOf(body, false);
    const answered = agentsInView(route, body, false);
    for (let moment = 0; moment <= AGENTS_ROUTE_STOOD_MS + 2_000; moment += 2_000) {
      comparison.observe(moment, { complete: body.complete, rows }, answered);
    }
    return comparison.result(AGENTS_ROUTE_STOOD_MS / 2_000 + 2);
  };

  // Not complete: the access rule withheld sessions 10, 20 and 30, so the body's 5,000 rows run to
  // session 5002, and the route's 5003 to 5009 lie past them. Session 5002, the body's last, moved
  // its title on the route and the body still holds the old one.
  const withheld = new Set([10, 20, 30]);
  const visible = Array.from({ length: 5_003 }, (_, n) => n).filter((n) => !withheld.has(n));
  const incomplete = bodyOf(
    visible.map((n) => session(n)),
    false,
    5_007
  );
  const everySession = Array.from({ length: 5_010 }, (_, n) =>
    n === 5_002 ? session(n, "Session 5002, renamed") : session(n)
  ).reverse();
  const cut = judge(incomplete, everySession);
  // Every row through the body's last session id is compared: its 5,000 presences and three
  // fields each, the moved title of the last among them, which fails once its answer has stood.
  expect(cut.failed).toEqual(["session-5002.title"]);
  expect(cut.passed).toBe(5_000 * 4 - 1);
  // The withheld sessions inside the bound stay UNKNOWN, and those past it are no item at all.
  expect(cut.unknown).toEqual([id(10), id(20), id(30)]);

  // Complete: the access rule withheld nothing, so the view holds the route's first 5,000 by
  // session id, 0 to 4999, and session 5000 lies past them. A body that lacks session 4999 is
  // short of its bound, and that session fails once its answer has stood.
  const route = Array.from({ length: 5_001 }, (_, n) => session(n)).reverse();
  const short = judge(
    bodyOf(
      Array.from({ length: 4_999 }, (_, n) => session(n)),
      true,
      5_001
    ),
    route
  );
  expect(short.failed).toEqual([id(4_999)]);
  expect(short.unknown).toEqual([]);
  expect(short.passed).toBe(4_999 * 4);
});

test(
  "an agents view's --compare reads the route while its frames go on applying, and names each UNKNOWN item on stderr",
  async () => {
    const agentsView = { all: true, kind: "agents", seen: true } as const;
    const held = agentsAfter.body;
    const changed = { ...held.agents[0], title: `${held.agents[0].title} during comparison` };
    const subscribed = Promise.withResolvers<{ socket: ServerWebSocket<undefined>; sub: string }>();
    const releaseRead = Promise.withResolvers<void>();
    // The route lists each session of the body as GET /api/v1/agents answers it, its seen entries
    // in place of its last_seen, and one more the body, which is not complete, lacks.
    const lacked = "9f8e7d6c-5b4a-4392-8170-6f5e4d3c2b1a";
    const rows = [
      ...held.agents.map((row) => ({
        ...row,
        last_activity:
          (held.last_activity as Readonly<Record<string, string>>)[row.session_id] ?? null,
        last_seen: (held.last_seen as Readonly<Record<string, number>>)[row.session_id],
        open_asks: (held.open_asks as Readonly<Record<string, number>>)[row.session_id],
        title: row.session_id === changed.session_id ? changed.title : row.title,
      })),
      { ...held.agents[0], last_activity: null, last_seen: 1, open_asks: 0, session_id: lacked },
    ];
    const dispatch = probeDispatch({
      handler(call) {
        if (call.url.pathname !== "/api/v1/agents") {
          return new Response("not found", { status: 404 });
        }
        return new Response(
          new ReadableStream<Uint8Array>({
            async start(controller) {
              await releaseRead.promise;
              controller.enqueue(new TextEncoder().encode(JSON.stringify(rows)));
              controller.close();
            },
          }),
          { headers: { "content-type": "application/json" } }
        );
      },
      onSubscribe(socket, sub) {
        socket.send(
          forSub({ ...agentsSnapshot, body: { ...agentsSnapshot.body, complete: false } }, sub)
        );
        socket.send(forSub({ ...agentsDelta, set: { complete: false } }, sub));
        subscribed.resolve({ socket, sub });
      },
    });
    const run = runProbe([
      ...args(dispatch, TOKEN, "0.01").map((arg) =>
        arg === JSON.stringify(view) ? JSON.stringify(agentsView) : arg
      ),
      "--compare",
    ]);
    await lineBy(
      run,
      "end line and first held read of the route",
      () => run.lines.some((line) => line.type === "end") && dispatch.reads.length > 0
    );
    // The route has begun its comparison read but cannot answer until the probe sees seq 3.
    // Its changed title never agrees with a body frozen at the start of the comparison.
    const { socket, sub } = await subscribed.promise;
    socket.send(
      forSub(
        {
          ...agentsDelta,
          items: { agents: { remove: [], upsert: [changed] } },
          maps: {},
          revs: { items: { agents: { [changed.session_id]: "0123456789abcdef" } } },
          seq: "3",
        },
        sub
      )
    );
    await lineBy(run, "seq-3 delta during the held route read", () =>
      run.lines.some((line) => line.type === "delta" && line.seq === "3")
    );
    releaseRead.resolve();
    // The withheld id keeps the comparison open; a Ctrl-C ends it after the held read answers.
    expect(await exitAfter(run, "SIGINT"), run.stderr.join("\n")).toBe(0);
    expect(dispatch.received).toEqual([{ sub: "probe", type: "subscribe", view: agentsView }]);
    expect(new Set(dispatch.reads.map((url) => url.pathname))).toEqual(new Set(["/api/v1/agents"]));
    const [line, ...more] = comparisons(run.lines);
    expect(more).toEqual([]);
    expect(line?.agents?.failed).toEqual([]);
    expect(line?.agents?.unknown).toEqual([lacked]);
    // Each known session's presence and six compared fields, including the new title, passed.
    expect(line?.agents?.passed).toBe(held.agents.length * 7);
    expect(line?.equal).toBe(true);
    expect(run.stderr.some((text) => text.includes(`UNKNOWN ${lacked}`))).toBe(true);
  },
  // The wait for the end line and first held route read, for the seq-3 delta line, then for the
  // exit after SIGINT.
  rowLimit("short", "short", "short")
);

test(
  "a delta whose seq skips one fails",
  async () => {
    const dispatch = probeDispatch({
      onSubscribe(socket, sub) {
        socket.send(forSub(inboxSnapshot, sub));
        socket.send(forSub({ ...inboxDelta, seq: "3" }, sub));
      },
    });
    const run = await runProbeToEnd(viewArgs(dispatch, inboxView));
    expect(run.code).toBe(1);
    expect(run.stderr).toContain("a delta at seq 3 after the frame at seq 1");
    // Each frame's line names its seq, the delta that skipped one included.
    expect(
      linesOf(run.stdout)
        .filter((line): line is ProbeFrameLine => line.type === "snapshot" || line.type === "delta")
        .map((line) => [line.type, line.seq])
    ).toEqual([
      ["snapshot", "1"],
      ["delta", "3"],
    ]);
    expect(endsOf(run.stdout), "the probe wrote an end line when a delta skipped one").toEqual([]);
  },
  rowLimit("short")
);

/** The probe's `MAX_TIMER_DELAY_MS`, the longest wait a timer keeps, 2^31-1 ms or about 24.8
 *  days, which is the largest spread the probe takes: far above the rotation row's wait for its
 *  second subscribe, which ends at the short bound, so a reopen on a timer drawn from it reaches
 *  that subscribe inside the bound on at most about one draw in 35 800 (60 s over 24.8 days). */
const NO_TIMER_SPREAD_MS = MAX_TIMER_DELAY_MS;

// Once the first connection has opened, Dispatch's rotation (4001) is the one close the probe
// answers by opening again at once: its restart (1012) waits within the first attempt's spread,
// and any other close waits on the backoff. Two closes fall outside that: the close of a first
// connection that never opened, which ends the watch with no wait, and the probe's own
// replacement of a silent socket, which opens again at once.
//
// Two checks tell a rotation answered at once from one answered on the reconnect timer. The close
// line's `wait_ms`: the probe's timer path (`lost` in `delivery-live-probe.ts`) writes the wait it
// computed and the rotation branch writes null, so a probe that took the timer and reports it fails
// the line assertion whenever it reopens inside the short bound. And the spread,
// `NO_TIMER_SPREAD_MS`: a probe that writes null but still reopens on a timer drawn from it fails
// at the short bound, naming the second subscribe, on all but at most about one draw in 35 800.
// That rate is that probe's alone: one that reports the wait it drew fails on every draw, at the
// bound or on its line. A probe that is right arms no reconnect timer, so the spread costs it
// nothing, and the second subscribe is the fact that the reconnect happened.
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
    // The wait for the second subscribe, then the wait for the exit after SIGINT.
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
    // A 50 ms spread, pinned by the option, so the wait is the probe's own draw from [0, 50) ms
    // and this row stays quick. The close line reports the wait the probe computed, so the row
    // holds that wait inside the spread by the probe's own report and not by a clock: a probe
    // that answered the restart at once, which writes null, or on a later attempt's backoff, at
    // least a second, fails it on every run. The backoff's own shape is held by its unit row ("the
    // first reconnect is spread over [0, 2 s); later ones back off within [d/2, d), capped at
    // 30 s", web/src/api/live-socket.test.ts), and the resume's content and order by the
    // assertions here.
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
  // The wait for the second subscribe, then the wait for the exit after SIGINT.
  rowLimit("short", "short")
);

// The two steps that decide a reconnect's wait, which this row holds on every run: the
// `--reconnect-spread-ms` the probe parsed reaching `reconnectWaitMs`, and a restart close setting
// the attempt counter back to 0. A spread of 0 makes the first attempt's wait exactly 0 ms, so a
// close line here reports 0 only while both hold. A probe that handed `reconnectWaitMs` the page's
// own `RECONNECT_SPREAD_MS` instead draws from [0, 2 s), and a probe that left the counter alone
// waits the attempt-1 backoff, at least a second; neither draws 0, which is why 0 is the value that
// tells the three apart. It takes two closes: the first lands on attempt 0 whatever the restart
// does with the counter, so the second is the counter's own, and the server sends no frame, since
// a frame resets that counter too.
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
  // The wait for the second close line, then the wait for the exit after SIGINT.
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
    // A first connection Dispatch refuses writes one line, its close line, and no open line; that
    // line's wait_ms is null because the close ends the watch rather than starting a wait.
    expect(linesOf(run.stdout).map(({ at: _at, ...line }) => line)).toEqual([
      { code: 1006, reason: "", type: "close", wait_ms: null },
    ]);
  },
  rowLimit("short")
);

// Each code that refuses the view for good ends the watch at once, where waiting would hold it
// for its hour: a delivery view's refused query; a scoped agents view's query, refused with the
// states read's own code; and a list view the credential lacks the person scope for.
const REFUSED_VIEWS = [
  [view, "INVALID_QUERY", "window is wider than 84 days"],
  [{ kind: "agents", query: "id=a&limit=0" }, "INVALID_LIMIT", "limit is 1 to 100"],
  [{ kind: "agents", query: "id=a&offset=-1" }, "INVALID_OFFSET", "offset is 0 or more"],
  [{ kind: "agents", query: "id=a&color=red" }, "QUERY_KEY_UNKNOWN", "color is no parameter"],
  [inboxView, "OAUTH_SCOPE_REQUIRED", "the inbox view needs the person scope"],
  [credentialView, "OAUTH_SCOPE_REQUIRED", "the credential_requests view needs the person scope"],
] as const;

test(
  "a refused view ends the watch with exit 1, naming the code",
  async () => {
    for (const [refused, code, message] of REFUSED_VIEWS) {
      const dispatch = probeDispatch({
        onSubscribe(socket, sub) {
          socket.send(JSON.stringify({ code, message, sub, type: "error" }));
        },
      });
      const run = await runProbeToEnd(viewArgs(dispatch, refused));
      expect(run.code, `${code}: ${run.stderr}`).toBe(1);
      expect(run.stderr).toContain(`Dispatch refused the view: ${code}: ${message}`);
      expect(
        endsOf(run.stdout),
        `the probe wrote an end line when Dispatch refused its view with ${code}`
      ).toEqual([]);
    }
  },
  // One bounded probe for each refusal.
  rowLimit(...REFUSED_VIEWS.map(() => "short" as const))
);

// `--minutes` counts from the first open, and the row reads the probe's own `open` and `end` lines.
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

/** A Dispatch on a loopback port of its own that holds each `/ws/live` upgrade for `holdMs`,
 *  counted from the moment the probe asks for it, as a loaded pod can answer late, and then takes
 *  it. It records the moment it let each upgrade go, and every frame the probe sent, parsed. */
function heldDispatch(holdMs: number) {
  const released: number[] = [];
  const received: LiveClientFrame[] = [];
  const server = Bun.serve({
    async fetch(request, srv) {
      if (new URL(request.url).pathname !== "/ws/live") {
        return new Response("not found", { status: 404 });
      }
      // Real time, since the probe is a process of its own whose clock no fake timer here
      // reaches; the row reads the order of this release and the probe's open, not this length.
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

// `--minutes` counts from the socket's first open, not from the dial, so a socket that opens late
// still gets its whole watch. The Dispatch here holds the upgrade for 2.5 s from the moment the
// probe asks for it, so the open comes at least 2.5 s after the dial, well past the 600 ms of
// `--minutes 0.01`, however fast the pod runs the probe. The row reads from the probe's own
// `open` line that the open came after the hold was let go, and from its `end` line that the
// watch ran at least 600 ms past that open; and it proves the watch still subscribes, and still
// ends on its own with exit 0.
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

// The other half of counting `--minutes` from the first open: a watch whose socket never opens
// still ends. The server here accepts the connection and never answers the upgrade, so the open
// that arms `--minutes` never comes, and the silence check, which acts only after a first open,
// never redials. The row proves that `--open-within 1` ends that watch on its own with exit 1, as
// a refused connection ends it, and not as a clean watch. Its stderr must name the flag's 1 s, so
// a probe that misreads the value fails here, as does an exit 1 for any other reason, a crash at
// load included. The server notes when it accepted the connection and when that connection
// closed, and the row holds the time between to at least half the flag's 1 s and under
// `heldUnderMs`. That time is read on the row's own silent server, from its accept of the
// probe's connection to that connection's close. The lower bound stands at half the timer rather
// than at the timer itself because the time between is the timer give or take the scheduling of
// the probe's dial and of this process's accept and close handlers, so load can shorten it as
// well as lengthen it: in 30 runs of this row alone under nine busy loops, three per CPU, on a
// pod of 3 CPUs on 2026-11-15, the lowest measured 952.0 ms. The upper bound follows the
// module's rule, three times the largest reading of its kind under load, in whichever shape gave
// it, rounded up to the next 100 ms. Under nine busy loops, three per CPU, on a pod of 3 CPUs on
// 2026-11-15, a correct 1 s timer's accept-to-close reached 1 123.0 ms in those 30 runs of this
// row alone, and 1 001.6-1 048.7 ms in 5 runs of the whole lane,
// `bun test --parallel --timeout 60000 e2e/__tests__`. The bound stands on the larger, the
// row-alone 1 123.0 ms: three times it is 3 369.0 ms, so the bound is 3 400 ms.
// So the row catches a timer set well short, one set several times too long and one left at the
// 45 s default; it does not catch one set between about 0.5 s and about 3.4 s, such as 2 s for
// 1 s, which held 1 987-2 029 ms.
const heldUnderMs = 3_400;

test(
  "a watch whose socket never opens ends on its own, and not as a clean watch",
  async () => {
    const accepted: number[] = [];
    const closed = Promise.withResolvers<number>();
    const silent = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      // Accepts every connection and never answers it: an upgrade that hangs.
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
      // The probe has exited, so its connection is closed, and the close is on its way here; a
      // close that never comes fails by name rather than on the row's own clock.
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

/** A Dispatch on a loopback port of its own that sends each subscribe the fixture snapshot and
 *  answers each GET with `answer`, and the paths read. Bun.serve closes a connection silent for
 *  10 s unless told not to, which would answer a read with a reset; the fake Dispatch keeps that
 *  default, so the rows that hold a read open use this one. */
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
        // The probe's own frame, a subscribe.
        const frame = JSON.parse(String(raw)) as LiveClientFrame;
        if (frame.type === "subscribe") socket.send(forSub(snapshot, frame.sub));
      },
    },
  });
  kills.push(() => server.stop(true));
  return { reads, url: `http://127.0.0.1:${server.port}` };
}

/** The probe's argv for a watch of `url` that compares once it ends, each read given
 *  `readWithin` seconds of silence. */
function compareArgs(url: string, readWithin: string): string[] {
  return [...args({ url }), "--compare", "--read-within", readWithin];
}

// A `--compare` read that receives nothing for `--read-within` fails the probe, naming its route
// and the time it ran out of, where without that bound the probe waits on the read for good. The
// read starts once SIGINT ends the watch, so the probe exits by itself after SIGINT only where the
// read gives up, and its stderr names the route and the 1 s the read was given. A probe whose read
// never gives up fails the row's wait for its exit by name, at the short bound. The timer's own
// value against `--read-within` is `silence-read.test.ts`'s, on Bun's fake clock.
test(
  "a --compare read that receives nothing ends the probe by itself after SIGINT with exit 1, naming the route",
  async () => {
    // Takes every GET and never answers it.
    const dispatch = slowDispatch(() => new Promise<Response>(() => {}));
    const run = runProbe(compareArgs(dispatch.url, "1"));
    await lineBy(run, "snapshot line", () => run.lines.some((line) => line.type === "snapshot"));
    expect(await exitAfter(run, "SIGINT")).toBe(1);
    expect(dispatch.reads).toEqual(["/api/v1/delivery/timeline"]);
    const stderr = run.stderr.join("\n");
    expect(stderr).toContain("the read of /api/v1/delivery/timeline?");
    expect(stderr).toContain("received nothing for 1 s (--read-within)");
  },
  // The wait for the snapshot line, then the wait for the exit after SIGINT.
  rowLimit("short", "short")
);

// A body that arrives in 16 pieces, 0.25 s apart, is read whole and compared. The read gets the
// page's own deadline, `REQUEST_DEADLINE_MS`, so no stall of the pod between two pieces turns
// the verdict. That the deadline starts over on the headers and on each piece, so a body longer
// than the deadline is read whole, is `silence-read.test.ts`'s, on Bun's fake timers.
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
          // A real gap between pieces, so the body reaches the probe, a process of its own, as
          // pieces; no verdict here reads how long the gap took.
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
  // The wait for the snapshot line, then the wait for the exit after SIGINT, which covers the
  // read: about 4 s of pieces, in which any silence fails the probe by name at its 30 s
  // `--read-within`, inside the short bound.
  rowLimit("short", "short")
);

// A delay longer than 2^31-1 ms does not fit `setTimeout`'s 32-bit field, and bun sets it to
// 1 ms, which would end a watch at once. Each flag that sets a timer refuses a value that long
// with a usage error that names the largest value it takes.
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
    // A wait of more than 2^31-1 ms does not fit a timer: the runtime clamps it to 1 ms, so a
    // spread whose draws pass that bound makes the probe reopen at once, the opposite of what the
    // option says. The probe refuses such a value rather than honouring it silently as its
    // opposite.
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
    // `Number("  ")` is 0, and finite: without the guard's trim a blank value reads as a zero
    // spread, which means reopen at once — the option silently honoured as something the caller
    // never asked for.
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

// What the probe's own `reconnectWaitMs` promises for whatever spread it is handed and for a later
// attempt; the close-line row above observes the parsed option reaching it, at a spread of 0.
// This row calls the helper itself. It catches both ways the scaling goes wrong: a draw missing
// the division by the page's own window, which makes the option mean something other than the
// milliseconds it names, and a scaled draw reaching an attempt it must not, which would bend a
// later attempt's backoff and jitter away from the page's. It drives the helper against the page's
// own function and spawns nothing, so it takes no limit.
test("--reconnect-spread-ms is the window the first attempt's wait is drawn from", () => {
  const DAY_MS = 24 * 3_600_000;
  // The first attempt waits the draw's share of the spread, whatever the spread is.
  for (const spreadMs of [RECONNECT_SPREAD_MS, DAY_MS, 5]) {
    for (const draw of [0, 0.25, 0.75]) {
      expect(reconnectWaitMs(0, spreadMs, () => draw)).toBe(draw * spreadMs);
    }
  }
  // At the page's own spread the probe waits what the page waits for the same draw.
  expect(reconnectWaitMs(0, RECONNECT_SPREAD_MS, () => 0.25)).toBe(reconnectDelayMs(0, () => 0.25));
  // A later attempt is the page's backoff and jitter, which the option never touches: two
  // spreads orders of magnitude apart leave the same draw's wait the page's own.
  for (const attempt of [1, 5]) {
    for (const draw of [0, 0.75]) {
      const page = reconnectDelayMs(attempt, () => draw);
      expect(reconnectWaitMs(attempt, DAY_MS, () => draw)).toBe(page);
      expect(reconnectWaitMs(attempt, 5, () => draw)).toBe(page);
    }
  }
});
