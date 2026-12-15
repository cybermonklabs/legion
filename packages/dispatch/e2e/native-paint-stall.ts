import { readdir, readFile, writeFile } from "node:fs/promises";
import { setTimeout as sleep } from "node:timers/promises";
import type { CDPSession } from "@playwright/test";

export const TRACE_CATEGORIES = [
  "toplevel",
  "benchmark",
  "devtools.timeline",
  "disabled-by-default-devtools.timeline",
  "disabled-by-default-devtools.timeline.frame",
  "viz",
  "cc",
  "gpu",
  "input",
  "blink.user_timing",
  "renderer.scheduler",
  // Sampled JavaScript stacks, which the build's source maps name by function and file.
  "disabled-by-default-v8.cpu_profiler",
];
// Chromium stops recording when its buffer fills, so a stalled renderer cannot grow a trace past
// what an artifact set and the Job reading it hold; the read limit only guards a larger stream.
const TRACE_BUFFER_KB = 65_536;
const TRACE_LIMIT_BYTES = 128 * 1024 * 1024;

/** Starts tracing `root`'s browser into a stream that `endTrace` reads. */
export async function startTrace(root: CDPSession, categories: readonly string[]): Promise<void> {
  await root.send("Tracing.start", {
    transferMode: "ReturnAsStream",
    streamFormat: "json",
    streamCompression: "gzip",
    traceConfig: {
      recordMode: "recordUntilFull",
      traceBufferSizeInKb: TRACE_BUFFER_KB,
      includedCategories: [...categories],
    },
  });
}

/** Ends `root`'s trace and writes its gzip stream to `path`. */
export async function endTrace(
  root: CDPSession,
  path: string
): Promise<{ path: string; bytes: number; truncated: boolean }> {
  const complete = new Promise<string | undefined>((resolve) =>
    root.once("Tracing.tracingComplete", (event) => resolve(event.stream))
  );
  await root.send("Tracing.end");
  const handle = await complete;
  if (handle === undefined) throw new Error("the trace ended with no stream");
  const chunks: Buffer[] = [];
  let bytes = 0;
  let truncated = false;
  for (;;) {
    const chunk = await root.send("IO.read", { handle, size: 1 << 20 });
    const data = Buffer.from(chunk.data, chunk.base64Encoded ? "base64" : "utf8");
    if (bytes + data.length > TRACE_LIMIT_BYTES) {
      truncated = true;
      break;
    }
    chunks.push(data);
    bytes += data.length;
    if (chunk.eof) break;
  }
  await root.send("IO.close", { handle });
  await writeFile(path, Buffer.concat(chunks));
  return { path, bytes, truncated };
}

/** When a frame command's answer came, and what it was. */
export interface FrameSettlement {
  at: number;
  hasDamage?: boolean;
  error?: string;
}

export interface AnsweredFrame {
  index: number;
  commandedAt: number;
  completedAt: number;
  hasDamage: boolean;
}

/** One side of a frame command at least one side of which got no answer within its bound. */
export interface StalledSide {
  side: string;
  root: CDPSession;
  page: CDPSession;
  commandedAt: number;
  answered: boolean;
  /** The command's own answer, which may still come after the bound; none when the side's
   *  command was never sent. */
  settled: Promise<FrameSettlement> | undefined;
  lastAnswered: AnsweredFrame | null;
}

/** One side as a stall record keeps it: `answered` is whether it answered within the bound, and
 *  `lateAnswer` the answer that came after, until the record was written. */
export interface StallSideRecord {
  side: string;
  commandedAt: number;
  answered: boolean;
  lastAnswered: AnsweredFrame | null;
  lateAnswer: (FrameSettlement & { afterMs: number }) | null;
}

type Reading<T> =
  | { ms: number; answer: T }
  | { ms: number; error: string }
  | { ms: number; noAnswer: true };

async function bounded<T>(milliseconds: number, read: () => Promise<T>): Promise<Reading<T>> {
  const startedAt = Date.now();
  const late = Symbol("late");
  const expired = Promise.withResolvers<typeof late>();
  const timer = setTimeout(() => expired.resolve(late), milliseconds);
  try {
    const answer = await Promise.race([Promise.resolve().then(read), expired.promise]);
    if (answer === late) return { ms: Date.now() - startedAt, noAnswer: true };
    return { ms: Date.now() - startedAt, answer };
  } catch (error) {
    return { ms: Date.now() - startedAt, error: String(error) };
  } finally {
    clearTimeout(timer);
  }
}

// Pressure stall readings tell a pod starved of memory, disk or CPU from a pipeline that waits.
const HOST_FILES = [
  "/proc/loadavg",
  "/proc/pressure/cpu",
  "/proc/pressure/memory",
  "/proc/pressure/io",
  "/sys/fs/cgroup/cpu.pressure",
  "/sys/fs/cgroup/memory.pressure",
  "/sys/fs/cgroup/io.pressure",
  "/sys/fs/cgroup/cpu.stat",
  "/sys/fs/cgroup/memory.current",
  "/sys/fs/cgroup/memory.max",
  "/sys/fs/cgroup/memory.events",
];

function unreadable(error: unknown): string {
  return `unreadable: ${(error as NodeJS.ErrnoException).code ?? String(error)}`;
}

async function hostReading(): Promise<Record<string, string>> {
  return Object.fromEntries(
    await Promise.all(
      HOST_FILES.map(async (path) => [
        path,
        await readFile(path, "utf8").then((text) => text.trim(), unreadable),
      ])
    )
  );
}

/** The fields of a `/proc/<pid>/stat` line after the command name, from field 3 (the state). */
function statFields(stat: string): string[] {
  return stat
    .slice(stat.lastIndexOf(")") + 2)
    .trim()
    .split(" ");
}

/** Each thread of `pid`: its name, its scheduler state (R, S, D, …), its user and system CPU in
 *  clock ticks, and the kernel function it waits in. */
async function threadsOf(pid: number) {
  const tasks = `/proc/${pid}/task`;
  const tids = await readdir(tasks).catch(() => []);
  return Promise.all(
    tids.map(async (tid) => {
      const [name, stat, wchan] = await Promise.all(
        ["comm", "stat", "wchan"].map((file) =>
          readFile(`${tasks}/${tid}/${file}`, "utf8").then((text) => text.trim(), unreadable)
        )
      );
      const fields = stat.startsWith("unreadable") ? [] : statFields(stat);
      return {
        tid: Number(tid),
        name,
        state: fields[0] ?? stat,
        cpuTicks: Number(fields[11]) + Number(fields[12]),
        wchan,
      };
    })
  );
}

/** Chromium's process list with each process's start, in clock ticks after boot, and threads. */
async function processesOf(root: CDPSession) {
  const listed = await bounded(2_000, () => root.send("SystemInfo.getProcessInfo"));
  if (!("answer" in listed)) return listed;
  return {
    ms: listed.ms,
    answer: await Promise.all(
      listed.answer.processInfo.map(async (process) => ({
        ...process,
        startTicks: Number(
          statFields(await readFile(`/proc/${process.id}/stat`, "utf8").catch(unreadable))[19]
        ),
        threads: await threadsOf(process.id),
      }))
    ),
  };
}

// The animation frame the previous reading asked for shows whether the page ran a main frame since.
const PAGE_STATE = `(() => {
  const seenFrame = window.__paintStallFrame ?? null;
  requestAnimationFrame((time) => { window.__paintStallFrame = time; });
  const active = document.activeElement;
  return {
    url: location.href,
    readyState: document.readyState,
    visibilityState: document.visibilityState,
    hasFocus: document.hasFocus(),
    now: performance.now(),
    timelineTime: document.timeline.currentTime,
    seenFrame,
    activeElement: active === null ? null : active.tagName + (active.id === "" ? "" : "#" + active.id),
    scroll: [scrollX, scrollY],
    animations: document.getAnimations().length,
    openDialogs: document.querySelectorAll("dialog[open]").length,
    fullscreen: document.fullscreenElement !== null,
  };
})()`;

async function sample(sides: readonly StalledSide[]) {
  const [host, browsers, pages] = await Promise.all([
    hostReading(),
    Promise.all(
      sides.map(async (side) => ({ side: side.side, processes: await processesOf(side.root) }))
    ),
    Promise.all(
      sides.map(async (side) => {
        const [state, metrics] = await Promise.all([
          bounded(2_000, () =>
            side.page.send("Runtime.evaluate", { expression: PAGE_STATE, returnByValue: true })
          ),
          bounded(2_000, () => side.page.send("Performance.getMetrics")),
        ]);
        return { side: side.side, state, metrics };
      })
    ),
  ]);
  return { at: Date.now(), host, browsers, pages };
}

export const STALL_TRACE_CATEGORIES = [
  ...TRACE_CATEGORIES,
  "headless",
  "ipc",
  "mojom",
  "disabled-by-default-cc.debug.scheduler",
  "disabled-by-default-cc.debug.scheduler.frames",
];
const STALL_TRACE_MS = 1_000;
let stalls = 0;

/**
 * Records, while a frame command still has no answer, what the run needs to find why: each
 * side's answer or its absence and any answer that comes later, the last frame each side
 * answered, the pair's CDP commands still waiting, two readings a trace window apart of the pod's
 * pressure stalls, each browser's processes and threads and each page's lifecycle state and
 * metrics, a second frame command to each unanswered side (Chromium refuses it with "Another frame
 * is pending" while it still holds the first), and the trace of that window. It writes
 * `<stages>-stall-<n>-frame-<index>.json` and the traces beside it, and returns the record's path.
 */
export async function recordFrameStall(input: {
  artifactPath: (suffix: string) => string;
  frame: { index: number; frameTimeTicks: number; intervalMs: number; capture: boolean };
  boundMs: number;
  sides: readonly StalledSide[];
  pending: readonly { side: string; method: string; sentAt: number }[];
  pairTraceRunning: boolean;
}): Promise<string> {
  stalls += 1;
  const name = `stall-${stalls}-frame-${input.frame.index}`;
  const sides = input.sides.map(
    (side): StallSideRecord => ({
      side: side.side,
      commandedAt: side.commandedAt,
      answered: side.answered,
      lastAnswered: side.lastAnswered,
      lateAnswer: null,
    })
  );
  input.sides.forEach((side, at) => {
    if (!side.answered)
      void side.settled?.then((settled) => {
        sides[at].lateAnswer = { ...settled, afterMs: settled.at - side.commandedAt };
      });
  });
  const recordedAt = Date.now();
  const before = await sample(input.sides);
  const traceStarts = input.pairTraceRunning
    ? null
    : await Promise.all(
        input.sides.map((side) =>
          bounded(2_000, () => startTrace(side.root, STALL_TRACE_CATEGORIES))
        )
      );
  const windowStart = Date.now();
  const probes = await Promise.all(
    input.sides.map((side) =>
      side.answered
        ? null
        : bounded(2_000, () =>
            side.page.send("HeadlessExperimental.beginFrame", {
              frameTimeTicks: input.frame.frameTimeTicks + input.frame.intervalMs,
              interval: input.frame.intervalMs,
              noDisplayUpdates: false,
            })
          )
    )
  );
  // The trace window: Chromium's threads go on for this long with the frame still held, so the
  // trace shows what each of them does while it is held.
  await sleep(Math.max(0, STALL_TRACE_MS - (Date.now() - windowStart)));
  const after = await sample(input.sides);
  const traces =
    traceStarts === null
      ? "the pair's own trace was running; the pair's stop writes it"
      : await Promise.all(
          input.sides.map(async (side, at) => {
            const start = traceStarts[at];
            // A start can go unanswered while a renderer's main thread is held, and still have
            // started the browser's other processes; only a refused start has nothing to end.
            const end =
              "error" in start
                ? null
                : await bounded(10_000, () =>
                    endTrace(side.root, input.artifactPath(`${name}-${side.side}.json.gz`))
                  );
            return { side: side.side, start, end };
          })
        );
  const path = input.artifactPath(`${name}.json`);
  await writeFile(
    path,
    JSON.stringify(
      {
        frame: input.frame,
        boundMs: input.boundMs,
        recordedAt,
        sides,
        pending: input.pending,
        samples: [before, after],
        probes: input.sides.map((side, at) => ({ side: side.side, beginFrame: probes[at] })),
        traces,
      },
      null,
      2
    )
  );
  return path;
}
