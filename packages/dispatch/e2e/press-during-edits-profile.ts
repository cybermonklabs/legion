import { existsSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";

interface CallFrame {
  readonly columnNumber: number;
  readonly functionName: string;
  readonly lineNumber: number;
  readonly url: string;
}

interface ProfileNode {
  readonly callFrame: CallFrame;
  readonly id: number;
}

interface CpuProfile {
  readonly nodes: readonly ProfileNode[];
  readonly samples: readonly number[];
  readonly timeDeltas: readonly number[];
}

interface RunRecord {
  readonly profileStartedAt: number;
  readonly window: { readonly end: number; readonly start: number };
}

export const SELF_TIME_FLOOR_MS = 50;

const usage =
  "usage: bun e2e/press-during-edits-profile.ts [--maps <web/dist/source-maps>] <run>.json ... (each beside its <run>.cpuprofile)";
interface SourceMap {
  readonly mappings: string;
  readonly names: readonly string[];
  readonly sources: readonly string[];
}

type Segment = readonly [number, number, number, number, number | undefined];

const BASE64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

function decodeLines(mappings: string): Segment[][] {
  const lines: Segment[][] = [];
  let source = 0;
  let sourceLine = 0;
  let sourceColumn = 0;
  let name = 0;
  for (const line of mappings.split(";")) {
    const segments: Segment[] = [];
    let column = 0;
    for (const text of line.split(",")) {
      if (text === "") continue;
      const values: number[] = [];
      let value = 0;
      let shift = 0;
      for (const char of text) {
        const digit = BASE64.indexOf(char);
        value += (digit & 31) << shift;
        if (digit & 32) {
          shift += 5;
        } else {
          values.push(value & 1 ? -(value >> 1) : value >> 1);
          value = 0;
          shift = 0;
        }
      }
      column += values[0] ?? 0;
      if (values.length < 4) continue;
      source += values[1] ?? 0;
      sourceLine += values[2] ?? 0;
      sourceColumn += values[3] ?? 0;
      if (values.length > 4) name += values[4] ?? 0;
      segments.push([
        column,
        source,
        sourceLine,
        sourceColumn,
        values.length > 4 ? name : undefined,
      ]);
    }
    lines.push(segments);
  }
  return lines;
}

function mapper(mapsDir: string | undefined) {
  const maps = new Map<string, { lines: Segment[][]; map: SourceMap } | null>();
  return (frame: CallFrame): string => {
    const name = frame.functionName || "(anonymous)";
    const file = basename(frame.url);
    if (mapsDir === undefined || !file.endsWith(".js") || frame.lineNumber < 0) {
      return `${name} ${file || "(native)"}`;
    }
    if (!maps.has(file)) {
      const path = join(mapsDir, `${file}.map`);
      const map: SourceMap | null = existsSync(path)
        ? JSON.parse(readFileSync(path, "utf8"))
        : null;
      maps.set(file, map === null ? null : { lines: decodeLines(map.mappings), map });
    }
    const decoded = maps.get(file);
    if (decoded === null || decoded === undefined) return `${name} ${file}`;
    const segments = decoded.lines[frame.lineNumber] ?? [];
    const segment = segments.findLast((candidate) => candidate[0] <= frame.columnNumber);
    if (segment === undefined) return `${name} ${file}`;
    const source = (decoded.map.sources[segment[1]] ?? file).replace(
      /^.*\/(web\/src|node_modules)\//,
      "$1/"
    );
    const original = segment[4] === undefined ? name : (decoded.map.names[segment[4]] ?? name);
    return `${original} ${source}:${segment[2] + 1}`;
  };
}

export function selfTimes(
  profile: CpuProfile,
  fromMs: number,
  toMs: number,
  label: (frame: CallFrame) => string
): Map<string, number> {
  const frames = new Map(profile.nodes.map((node) => [node.id, node.callFrame]));
  const sums = new Map<string, number>();
  let at = 0;
  for (const [index, sample] of profile.samples.entries()) {
    at += (profile.timeDeltas[index] ?? 0) / 1000;
    const next = (profile.timeDeltas[index + 1] ?? 0) / 1000;
    if (at < fromMs || at > toMs) continue;
    const frame = frames.get(sample);
    if (
      frame === undefined ||
      frame.functionName === "(idle)" ||
      frame.functionName === "(program)"
    ) {
      continue;
    }
    const key = label(frame);
    sums.set(key, (sums.get(key) ?? 0) + next);
  }
  return sums;
}

function main(args: readonly string[]): void {
  const mapsAt = args.indexOf("--maps");
  const mapsDir = mapsAt < 0 ? undefined : args[mapsAt + 1];
  const runs =
    mapsAt < 0 ? args : args.filter((_, index) => index !== mapsAt && index !== mapsAt + 1);
  if (runs.length === 0) throw new Error(usage);
  const label = mapper(mapsDir);
  for (const run of runs) {
    const record = JSON.parse(readFileSync(run, "utf8")) as RunRecord;
    const profile = JSON.parse(
      readFileSync(run.replace(/\.json$/, ".cpuprofile"), "utf8")
    ) as CpuProfile;
    const from = record.window.start - record.profileStartedAt;
    const to = record.window.end - record.profileStartedAt;
    const rows = [...selfTimes(profile, from, to, label)]
      .filter(([, ms]) => ms >= SELF_TIME_FLOOR_MS)
      .toSorted((first, second) => second[1] - first[1]);
    console.log(`== ${basename(run)}: window ${Math.round(to - from)} ms`);
    for (const [name, ms] of rows)
      console.log(`${Math.round(ms).toString().padStart(6)} ms  ${name}`);
  }
}

if (import.meta.main) main(process.argv.slice(2));
