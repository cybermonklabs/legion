import { existsSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";

export interface GapEvent {
  readonly args?: Record<string, unknown>;
  readonly dur?: number;
  readonly id?: string;
  readonly name: string;
  readonly ph: string;
  readonly pid: number;
  readonly tid: number;
  readonly ts: number;
}

export interface GapRow {
  readonly end: number;
  readonly path: string;
  readonly start: number;
}

interface CallFrame {
  readonly columnNumber: number;
  readonly functionName: string;
  readonly lineNumber: number;
  readonly url: string;
}

interface ProfileNode {
  readonly callFrame: CallFrame;
  readonly id: number;
  readonly parent?: number;
}

const B64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

interface SourceMap {
  readonly lines: number[][][];
  readonly names: readonly string[];
  readonly sources: readonly string[];
}

function decodeMap(raw: { mappings: string; names: string[]; sources: string[] }): SourceMap {
  const lines: number[][][] = [];
  let source = 0;
  let sourceLine = 0;
  let sourceColumn = 0;
  let name = 0;
  for (const text of raw.mappings.split(";")) {
    const segments: number[][] = [];
    let column = 0;
    for (const piece of text.split(",")) {
      if (piece === "") continue;
      const values: number[] = [];
      let value = 0;
      let shift = 0;
      for (const char of piece) {
        const digit = B64.indexOf(char);
        value += (digit & 31) << shift;
        if (digit & 32) {
          shift += 5;
        } else {
          values.push(value & 1 ? -(value >>> 1) : value >>> 1);
          value = 0;
          shift = 0;
        }
      }
      column += values[0] ?? 0;
      const segment = [column];
      if (values.length >= 4) {
        source += values[1] ?? 0;
        sourceLine += values[2] ?? 0;
        sourceColumn += values[3] ?? 0;
        segment.push(source, sourceLine, sourceColumn);
        if (values.length >= 5) {
          name += values[4] ?? 0;
          segment.push(name);
        }
      }
      segments.push(segment);
    }
    lines.push(segments);
  }
  return { lines, names: raw.names, sources: raw.sources };
}

const maps = new Map<string, { code: string[]; map: SourceMap } | undefined>();

function mapOf(dist: string, url: string): { code: string[]; map: SourceMap } | undefined {
  let path: string;
  try {
    path = new URL(url).pathname;
  } catch {
    return undefined;
  }
  if (!path.startsWith("/assets/") || !path.endsWith(".js")) return undefined;
  const name = `${basename(path)}.map`;
  const file = [join(dist, "source-maps", name), join(dist, "assets", name)].find((candidate) => existsSync(candidate)) ?? "";
  const script = join(dist, "assets", basename(path));
  if (!maps.has(file)) {
    maps.set(
      file,
      file !== "" && existsSync(script)
        ? { code: readFileSync(script, "utf8").split("\n"), map: decodeMap(JSON.parse(readFileSync(file, "utf8"))) }
        : undefined
    );
  }
  return maps.get(file);
}

function shortSource(source: string): string {
  const modules = source.lastIndexOf("node_modules/");
  if (modules !== -1) {
    const rest = source.slice(modules + "node_modules/".length).replace(/^\.bun\/[^/]+\/node_modules\//, "");
    const parts = rest.split("/");
    return parts[0]?.startsWith("@") ? `${parts[0]}/${parts[1]}` : (parts[0] ?? rest);
  }
  const web = source.indexOf("web/src/");
  return web === -1 ? source : source.slice(web + "web/src/".length);
}

const labels = new Map<string, string>();

function labelOf(dist: string | undefined, raw: CallFrame): string {
  const frame: CallFrame = {
    columnNumber: raw.columnNumber ?? -1,
    functionName: raw.functionName ?? "",
    lineNumber: raw.lineNumber ?? -1,
    url: raw.url ?? "",
  };
  const key = `${frame.url}:${frame.lineNumber}:${frame.columnNumber}:${frame.functionName}`;
  const known = labels.get(key);
  if (known !== undefined) return known;
  const minified = frame.functionName;
  let label = minified === "" ? "(anonymous)" : minified;
  const found = dist === undefined ? undefined : mapOf(dist, frame.url);
  const segments = found?.map.lines[frame.lineNumber];
  const code = found?.code[frame.lineNumber] ?? "";
  if (found !== undefined && segments !== undefined) {
    const { map } = found;
    let before: number[] | undefined;
    let named: number[] | undefined;
    for (const segment of segments) {
      const column = segment[0] ?? 0;
      if (column <= frame.columnNumber) before = segment;
      if (
        minified !== "" &&
        segment.length >= 5 &&
        column >= frame.columnNumber - 120 &&
        column <= frame.columnNumber + 24 &&
        code.startsWith(minified, column) &&
        !/[\w$]/.test(code[column + minified.length] ?? "") &&
        (named === undefined || Math.abs(column - frame.columnNumber) < Math.abs((named[0] ?? 0) - frame.columnNumber))
      ) {
        named = segment;
      }
    }
    const place = named ?? before;
    if (place !== undefined && place.length >= 4) {
      const source = shortSource(map.sources[place[1] ?? 0] ?? "");
      const original = named === undefined ? undefined : map.names[named[4] ?? 0];
      label = original === undefined ? `${label} @ ${source}:${(place[2] ?? 0) + 1}` : `${original} @ ${source}`;
    }
  } else if (frame.url !== "") {
    label = `${label} @ ${basename(frame.url).replace(/-[\w-]{8}\.js$/, "")}`;
  }
  labels.set(key, label);
  return label;
}

const RENDER = /^(renderRootSync|renderRootConcurrent|workLoopSync|workLoopConcurrent\w*|performUnitOfWork|beginWork|completeWork|completeUnitOfWork|renderWithHooks|updateFunctionComponent|reconcileChildFibers\w*|mountIndeterminateComponent|updateMemoComponent|updateSimpleMemoComponent|updateForwardRef|replayFunctionComponent)\b/;
const COMMIT = /^(commitRoot\w*|commitMutationEffects\w*|commitLayoutEffect\w*|commitBeforeMutationEffects\w*|commitHookEffectList\w*|commitAttachRef|commitDeletionEffects\w*|commitReconciliationEffects|flushLayoutEffects|flushMutationEffects|flushSpawnedWork)\b/;
const PASSIVE = /^(flushPassiveEffects\w*|commitPassive\w*|recursivelyTraversePassive\w*)\b/;
const BOX = /^(Layout|UpdateLayoutTree|PrePaint|Paint|Layerize|Commit|HitTest|ScheduleStyleRecalculation|IntersectionObserverController::computeIntersections)$/;
const MODULE = /^(v8\.evaluateModule|EvaluateScript)$/;
const COMPILE = /^(v8\.compile|v8\.compileModule|V8\.CompileCode|v8\.parseOnBackground|CompileCode)$/;
const BEFORE = Number(process.env.CARD_GAP_BEFORE ?? "0");
const GC = /^(MinorGC|MajorGC|V8\.GC\w*|BlinkGC\.\w*)$/;

export function mainThreadOf(events: readonly GapEvent[]): string | undefined {
  const counts = new Map<string, number>();
  for (const event of events) {
    if (event.name === "v8.evaluateModule" || event.name === "EvaluateScript") {
      const key = `${event.pid}:${event.tid}`;
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  return [...counts.entries()].sort((a, b) => b[1] - a[1])[0]?.[0];
}

function add(map: Map<string, number>, key: string, value: number): void {
  map.set(key, (map.get(key) ?? 0) + value);
}

function top(map: Map<string, number>, count: number): [string, number][] {
  return [...map.entries()]
    .sort((a, b) => b[1] - a[1])
    .slice(0, count)
    .map(([key, value]) => [key, Math.round(value)]);
}

export function explainGap(
  events: readonly GapEvent[],
  origin: number,
  rows: readonly GapRow[],
  card: number,
  dist: string | undefined
) {
  const main = mainThreadOf(events);
  const at = (ts: number) => ts / 1000 - origin * 1000;
  const scripts = rows.filter((row) => row.path.split("?")[0]?.endsWith(".js") && row.end >= 0 && row.end <= card);
  const lo = Math.max(0, ...scripts.map((row) => row.end));
  const hi = card;
  const onMain = events.filter((event) => `${event.pid}:${event.tid}` === main);
  const spans = onMain
    .filter((event) => event.ph === "X" && (event.dur ?? 0) > 0)
    .map((event) => ({ end: at(event.ts + (event.dur ?? 0)), name: event.name, start: at(event.ts) }))
    .filter((span) => span.end > lo - BEFORE && span.start < hi);
  const covering = (t: number, pattern: RegExp) =>
    spans.some((span) => span.start <= t && t < span.end && pattern.test(span.name));
  const nodes = new Map<number, ProfileNode>();
  const samples: { node: number; t: number }[] = [];
  const profiles = new Map<string, number>();
  for (const event of onMain) {
    const data = (event.args?.data ?? {}) as Record<string, unknown>;
    if (event.name === "Profile" && event.id !== undefined) {
      profiles.set(event.id, Number(data.startTime ?? event.ts));
    }
  }
  const clock = new Map<string, number>();
  for (const event of events) {
    if (event.name !== "ProfileChunk" || event.id === undefined || !profiles.has(event.id)) continue;
    const data = (event.args?.data ?? {}) as {
      cpuProfile?: { nodes?: ProfileNode[]; samples?: number[] };
      timeDeltas?: number[];
    };
    for (const node of data.cpuProfile?.nodes ?? []) nodes.set(node.id, node);
    let t = clock.get(event.id) ?? profiles.get(event.id) ?? 0;
    const deltas = data.timeDeltas ?? [];
    (data.cpuProfile?.samples ?? []).forEach((node, index) => {
      t += deltas[index] ?? 0;
      samples.push({ node, t: at(t) });
    });
    clock.set(event.id, t);
  }
  samples.sort((a, b) => a.t - b.t);
  const parts = new Map<string, number>();
  const frames: Record<string, Map<string, number>> = {
    commit: new Map(),
    effects: new Map(),
    other: new Map(),
    render: new Map(),
  };
  const callers: Record<string, Map<string, number>> = { other: new Map(), render: new Map() };
  const reads = rows.filter((row) => row.path.startsWith("/api/"));
  const kept: { inner?: string; outer?: string; part: string; t: number; weight: number }[] = [];
  const appCode = (label: string) => /\.(tsx?|jsx?)(:\d+)?$/.test(label);
  for (let index = 0; index < samples.length; index++) {
    const sample = samples[index];
    if (sample === undefined || sample.t < lo - BEFORE || sample.t >= hi) continue;
    const next = samples[index + 1];
    const weight = Math.min(next === undefined ? 0 : next.t - sample.t, 5);
    if (weight <= 0) continue;
    const stack: string[] = [];
    let node = nodes.get(sample.node);
    const leaf = node?.callFrame.functionName ?? "";
    while (node !== undefined) {
      if (node.callFrame.functionName !== "(root)") stack.push(labelOf(dist, node.callFrame));
      node = node.parent === undefined ? undefined : nodes.get(node.parent);
    }
    const names = stack.map((label) => label.split(" @ ")[0] ?? "");
    let part: string;
    if (leaf === "(idle)" || (stack.length === 0 && !covering(sample.t, /./))) {
      const waiting = reads.some((row) => row.start <= sample.t && (row.end < 0 || row.end > sample.t));
      part = waiting ? "idle, a read in flight" : "idle, nothing in flight";
    } else if (leaf === "(garbage collector)" || covering(sample.t, GC)) {
      part = "garbage collection";
    } else if (covering(sample.t, BOX)) {
      part = "style, layout and paint";
    } else if (covering(sample.t, COMPILE)) {
      part = "compiling";
    } else if (names.some((name) => PASSIVE.test(name))) {
      part = "effects";
    } else if (names.some((name) => COMMIT.test(name))) {
      part = "commit";
    } else if (names.some((name) => RENDER.test(name))) {
      part = "render";
    } else if (covering(sample.t, MODULE)) {
      part = "evaluating modules";
    } else if (leaf === "(program)") {
      part = "browser, other";
    } else {
      part = "other script";
    }
    const appFrames = stack.filter(appCode);
    kept.push({ inner: appFrames[0], outer: appFrames.at(-1), part, t: sample.t, weight });
    if (sample.t < lo) continue;
    add(parts, part, weight);
    const self = stack[0];
    if (self !== undefined) {
      const bucket =
        part === "render" ? "render" : part === "commit" ? "commit" : part === "effects" ? "effects" : part === "other script" || part === "evaluating modules" ? "other" : undefined;
      if (bucket !== undefined) frames[bucket]?.set(self, (frames[bucket]?.get(self) ?? 0) + weight);
      const app = stack.find((label) => !/@ (react-dom|react|scheduler|@tanstack\/\w+|react-router|react-router-dom)$/.test(label) && label.includes(" @ "));
      if (app !== undefined && (bucket === "render" || bucket === "other")) add(callers[bucket] ?? new Map(), app, weight);
    }
  }
  const tasks = spans
    .filter((span) => span.name === "RunTask" && span.end - span.start >= 4 && span.end > lo)
    .map((span) => [Math.round(span.start), Math.round(span.end - span.start)]);
  const starters = /^(TimerFire|FireAnimationFrame|FunctionCall|EventDispatch|v8\.evaluateModule|EvaluateScript|RunMicrotasks|ParseHTML|HandlePostMessage|XHRReadyStateChange|ResourceReceivedData|ResourceFinish)$/;
  const taskDetail = spans
    .filter((span) => span.name === "RunTask" && span.end - span.start >= 4)
    .map((span) => {
      const inside = kept.filter((sample) => sample.t >= span.start && sample.t < span.end);
      const byPart = new Map<string, number>();
      const byInner = new Map<string, number>();
      const byOuter = new Map<string, number>();
      for (const sample of inside) {
        add(byPart, sample.part, sample.weight);
        if (sample.inner !== undefined) add(byInner, sample.inner, sample.weight);
        if (sample.outer !== undefined) add(byOuter, sample.outer, sample.weight);
      }
      const kinds = [
        ...new Set(
          spans
            .filter((child) => starters.test(child.name) && child.start >= span.start && child.start < span.start + 1.5)
            .map((child) => child.name)
        ),
      ];
      return {
        at: Math.round(span.start),
        inner: top(byInner, 3),
        kinds,
        ms: Math.round(span.end - span.start),
        outer: top(byOuter, 2),
        parts: top(byPart, 4),
      };
    });
  const readsOut = reads
    .filter((row) => row.end > lo - 200 && row.start < hi)
    .map((row) => [row.path.slice(0, 70), row.start, row.end]);
  const timers = spans.filter((span) => span.name === "TimerFire" && span.end > lo).length;
  const frames2 = spans.filter((span) => span.name === "FireAnimationFrame" && span.end > lo).length;
  const running = spans.filter((span) => span.name === "RunTask");
  const coverage = { busy: 0, idleNothing: 0, idleRead: 0 };
  const detail = taskDetail;
  for (let t = lo; t < hi; t += 1) {
    if (running.some((span) => span.start <= t && t < span.end)) coverage.busy += 1;
    else if (reads.some((row) => row.start <= t && (row.end < 0 || row.end > t))) coverage.idleRead += 1;
    else coverage.idleNothing += 1;
  }
  return {
    before: BEFORE,
    coverage,
    detail,
    animationFrames: frames2,
    callers: { other: top(callers.other ?? new Map(), 10), render: top(callers.render ?? new Map(), 12) },
    frames: {
      commit: top(frames.commit ?? new Map(), 10),
      effects: top(frames.effects ?? new Map(), 10),
      other: top(frames.other ?? new Map(), 10),
      render: top(frames.render ?? new Map(), 12),
    },
    gap: Math.round(hi - lo),
    hi: Math.round(hi),
    lo: Math.round(lo),
    main,
    parts: top(parts, 20),
    reads: readsOut,
    samples: samples.filter((sample) => sample.t >= lo && sample.t < hi).length,
    tasks,
    timers,
  };
}
