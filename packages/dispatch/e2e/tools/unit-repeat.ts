import {
  appendFileSync,
  closeSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  rmSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

export type Lane = "web" | "web-cold" | "harness";

interface LaneScript {
  readonly script: string;
  readonly target: string;
}

const lanes: Readonly<Record<Lane, LaneScript>> = {
  web: { script: "test:web", target: "web/src" },
  "web-cold": { script: "test:web:cold", target: "web/src" },
  harness: { script: "test:harness", target: "e2e/__tests__" },
};

const laneNames = Object.keys(lanes);

function isLane(text: string): text is Lane {
  return Object.hasOwn(lanes, text);
}

const packageDirectory = fileURLToPath(new URL("../..", import.meta.url));

const progressPreload = fileURLToPath(new URL("./unit-repeat-progress.ts", import.meta.url));

const MAX_SEED = 2 ** 32 - 1;
const DEFAULT_RERUNS = 20;
const MESSAGE_LIMIT = 500;
const LOG_TAIL_LINES = 40;
const ERROR_LIMIT = 10;
const MEMORY_SAMPLE_MS = 5_000;
const stopBounds = {
  grace: { variable: "DISPATCH_UNIT_REPEAT_STOP_GRACE_MS", defaultMs: 10_000 },
  names: { variable: "DISPATCH_UNIT_REPEAT_NAMES_BOUND_MS", defaultMs: 20_000 },
} as const;
const projectionCheck = {
  variable: "DISPATCH_UNIT_REPEAT_PROJECTION_MS",
  defaultMs: 5_000,
} as const;
const PIPE_GRACE_MS = 2_000;
const WORKER_CRASHED = "(worker crashed)";

const laneChoice = `<${laneNames.join("|")}>`;

const laneList = `${laneNames.slice(0, -1).join(", ")} or ${laneNames.at(-1)}`;

const usage =
  `usage: bun run test:repeat --lane ${laneChoice} [--reruns <k>] [--seed <n>] [--deadline <s>] --out <dir>\n` +
  `  --lane ${laneChoice}\n                        ` +
  Object.entries(lanes)
    .map(([lane, { script, target }]) => `${lane} runs \`bun run ${script} ${target}\``)
    .join(";\n                        ") +
  "\n" +
  `  --reruns <k>          how many times Bun runs each test, at least 1 (default ${DEFAULT_RERUNS})\n` +
  `  --seed <n>            the seed of Bun's random order, from 0 to ${MAX_SEED}\n` +
  "                        (default: a random one)\n" +
  "  --deadline <s>        the leg's deadline in seconds, at least 1: the tool stops the leg\n" +
  "                        once a file's ended runs show that its runs cannot end by it\n" +
  "                        (default: none, and no such stop)\n" +
  "  --out <dir>           where junit.xml, bun.log, report.json and report.md go;\n" +
  "                        made if missing. A relative path is read from the directory the\n" +
  "                        tool runs in, which `bun run` makes packages/dispatch.";

export interface RepeatOptions {
  readonly lane: Lane;
  readonly reruns: number;
  readonly seed: number;
  readonly out: string;
  readonly deadlineSeconds: number | null;
}

export type Parsed = { readonly options: RepeatOptions } | { readonly problem: string };

function randomSeed(): number {
  return crypto.getRandomValues(new Uint32Array(1))[0];
}

function wholeNumber(text: string): number | undefined {
  if (!/^[0-9]+$/.test(text)) return undefined;
  const value = Number(text);
  return Number.isSafeInteger(value) ? value : undefined;
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export function parseArguments(argv: readonly string[], seed: () => number = randomSeed): Parsed {
  let values: { lane?: string; reruns?: string; seed?: string; deadline?: string; out?: string };
  try {
    ({ values } = parseArgs({
      args: [...argv],
      options: {
        deadline: { type: "string" },
        lane: { type: "string" },
        out: { type: "string" },
        reruns: { type: "string" },
        seed: { type: "string" },
      },
      strict: true,
    }));
  } catch (error) {
    return { problem: errorText(error) };
  }
  const { lane, out } = values;
  if (lane === undefined) return { problem: "--lane is missing" };
  if (!isLane(lane)) {
    return { problem: `--lane is ${laneList}, not ${JSON.stringify(lane)}` };
  }
  if (out === undefined || out === "") return { problem: "--out is missing" };
  const reruns = wholeNumber(values.reruns ?? String(DEFAULT_RERUNS));
  if (reruns === undefined || reruns < 1) {
    return { problem: `--reruns is a whole number of at least 1, not ${values.reruns}` };
  }
  const chosen = values.seed === undefined ? seed() : wholeNumber(values.seed);
  if (chosen === undefined || chosen > MAX_SEED) {
    return { problem: `--seed is a whole number from 0 to ${MAX_SEED}, not ${values.seed}` };
  }
  const deadlineSeconds = values.deadline === undefined ? null : wholeNumber(values.deadline);
  if (deadlineSeconds === undefined || deadlineSeconds === 0) {
    return {
      problem: `--deadline is a whole number of seconds, at least 1, not ${values.deadline}`,
    };
  }
  return { options: { lane, out, reruns, seed: chosen, deadlineSeconds } };
}

export type Outcome = "passed" | "failed" | "skipped";

export interface Testcase {
  readonly file: string;
  readonly describe: readonly string[];
  readonly name: string;
  readonly outcome: Outcome;
  readonly message: string;
}

export interface Junit {
  readonly files: readonly string[];
  readonly testcases: readonly Testcase[];
}

interface Tag {
  readonly name: string;
  readonly attributes: ReadonlyMap<string, string>;
  readonly kind: "open" | "close" | "empty";
}

interface TextBetween {
  readonly kind: "text";
  readonly text: string;
}

const entities: Readonly<Record<string, string>> = {
  amp: "&",
  apos: "'",
  gt: ">",
  lt: "<",
  quot: '"',
};

function decodeEntities(text: string): string {
  return text.replace(
    /&(?:#x([0-9A-Fa-f]+);|#([0-9]+);|(amp|apos|gt|lt|quot);)?/g,
    (_, hex?: string, decimal?: string, named?: string) => {
      if (named !== undefined) return entities[named];
      if (hex !== undefined) return String.fromCodePoint(Number.parseInt(hex, 16));
      if (decimal !== undefined) return String.fromCodePoint(Number(decimal));
      throw new Error(`a value holds a bare &: ${JSON.stringify(text)}`);
    }
  );
}

const NAME = "[A-Za-z_][-A-Za-z0-9_.:]*";

function* tags(xml: string): Generator<Tag | TextBetween> {
  const opening = new RegExp(`<(/?)(${NAME})`, "y");
  const attribute = new RegExp(`\\s+(${NAME})="([^"<]*)"`, "y");
  const ending = /\s*(\/?)>/y;
  let at = 0;
  for (;;) {
    const start = xml.indexOf("<", at);
    const text = xml.slice(at, start === -1 ? xml.length : start);
    if (/\S/.test(text)) yield { kind: "text", text: decodeEntities(text) };
    if (start === -1) return;
    const skip = xml.startsWith("<?", start) ? "?>" : xml.startsWith("<!--", start) ? "-->" : "";
    if (skip !== "") {
      const end = xml.indexOf(skip, start);
      if (end === -1) throw new Error(`the markup at offset ${start} never ends`);
      at = end + skip.length;
      continue;
    }
    opening.lastIndex = start;
    const open = opening.exec(xml);
    if (open === null) throw new Error(`no tag can start at offset ${start}`);
    at = opening.lastIndex;
    const attributes = new Map<string, string>();
    for (;;) {
      attribute.lastIndex = at;
      const pair = attribute.exec(xml);
      if (pair === null) break;
      attributes.set(pair[1], decodeEntities(pair[2]));
      at = attribute.lastIndex;
    }
    ending.lastIndex = at;
    const end = ending.exec(xml);
    if (end === null) throw new Error(`the tag <${open[2]}> at offset ${start} does not end`);
    at = ending.lastIndex;
    const closing = open[1] === "/";
    if (closing && (attributes.size > 0 || end[1] === "/")) {
      throw new Error(`the closing tag </${open[2]}> at offset ${start} is malformed`);
    }
    yield {
      name: open[2],
      attributes,
      kind: closing ? "close" : end[1] === "/" ? "empty" : "open",
    };
  }
}

function attributeOf(tag: Tag, name: string): string {
  const value = tag.attributes.get(name);
  if (value === undefined) throw new Error(`a <${tag.name}> has no ${name}`);
  return value;
}

type OpenTestcase = { -readonly [K in keyof Testcase]: Testcase[K] };

function readJunit(xml: string): Junit {
  const files = new Set<string>();
  const testcases: Testcase[] = [];
  const open: string[] = [];
  const describe: string[] = [];
  let file: string | undefined;
  let testcase: OpenTestcase | undefined;
  let rooted = false;

  const enter = (tag: Tag) => {
    const parent = open.at(-1);
    const misplaced = () => new Error(`a <${tag.name}> inside <${parent ?? "nothing"}>`);
    switch (tag.name) {
      case "testsuites":
        if (parent !== undefined || rooted) throw misplaced();
        rooted = true;
        break;
      case "testsuite":
        if (parent === "testsuites") {
          file = attributeOf(tag, "file");
          files.add(file);
        } else if (parent === "testsuite") {
          describe.push(attributeOf(tag, "name"));
        } else {
          throw misplaced();
        }
        break;
      case "testcase":
        if (parent !== "testsuite" || file === undefined) throw misplaced();
        testcase = {
          file: tag.attributes.get("file") ?? file,
          describe: [...describe],
          name: attributeOf(tag, "name"),
          outcome: "passed",
          message: "",
        };
        break;
      case "failure":
      case "skipped":
        if (parent !== "testcase" || testcase === undefined) throw misplaced();
        if (tag.name === "skipped") {
          if (testcase.outcome === "passed") testcase.outcome = "skipped";
        } else if (testcase.outcome !== "failed") {
          testcase.outcome = "failed";
          testcase.message = tag.attributes.get("message") ?? "";
        }
        break;
      default:
        if (parent === undefined) throw misplaced();
    }
    open.push(tag.name);
  };

  const leave = (name: string) => {
    const expected = open.pop();
    if (expected !== name) throw new Error(`a </${name}> closes <${expected ?? "nothing"}>`);
    if (name === "testcase" && testcase !== undefined) {
      testcases.push(testcase);
      testcase = undefined;
    } else if (name === "testsuite") {
      if (open.at(-1) === "testsuites") file = undefined;
      else describe.pop();
    }
  };

  const read = (text: string) => {
    const parent = open.at(-1);
    if (parent !== "failure") {
      throw new Error(`a text inside <${parent ?? "nothing"}>: ${JSON.stringify(text)}`);
    }
    if (testcase !== undefined && testcase.message === "") testcase.message = text;
  };

  for (const token of tags(xml)) {
    if (token.kind === "text") {
      read(token.text);
      continue;
    }
    if (token.kind === "close") {
      leave(token.name);
      continue;
    }
    enter(token);
    if (token.kind === "empty") leave(token.name);
  }
  if (open.length > 0) throw new Error(`the <${open.at(-1)}> is never closed`);
  if (!rooted) throw new Error("the file holds no <testsuites>");
  return { files: [...files], testcases };
}

export type JunitText = { readonly text: string } | { readonly unreadable: string };

export function junitAt(path: string): JunitText {
  try {
    return { text: readFileSync(path, "utf8") };
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") {
      return { unreadable: `Bun wrote no junit file: ${path} is missing.` };
    }
    return { unreadable: `The junit file ${path} cannot be read: ${errorText(error)}` };
  }
}

export interface LaneRun {
  readonly lane: Lane;
  readonly target: string;
  readonly seed: number;
  readonly reruns: number;
  readonly wallMs: number;
  readonly exitCode: number | null;
  readonly signal: string | null;
  readonly junit: JunitText;
  readonly log: string;
  readonly environment: Readonly<Record<string, string | undefined>>;
  readonly memory: readonly MemorySample[];
  readonly stop: Stop | null;
  readonly early: EarlyEnd | null;
}

export interface EarlyEnd {
  readonly at: number;
  readonly progress: { readonly text: string } | { readonly unreadable: string };
  readonly names: Readonly<Record<string, RowNames>>;
  readonly namesRuns: Readonly<Record<string, NamesRunEnd>>;
}

export function endedEarly(junit: JunitText, signal: string | null): boolean {
  if (signal !== null || "unreadable" in junit) return true;
  try {
    return readJunit(junit.text).testcases.some(workerCrashed);
  } catch {
    return true;
  }
}

function workerCrashed(testcase: Testcase): boolean {
  return testcase.name === WORKER_CRASHED && testcase.describe.length === 0;
}

export interface SignalCause {
  readonly by: "signal";
  readonly signal: NodeJS.Signals;
}

export interface ProjectionCause {
  readonly by: "projection";
  readonly deadlineSeconds: number;
  readonly overruns: readonly Overrun[];
}

export type StopCause = SignalCause | ProjectionCause;

interface StopReading {
  readonly at: number;
  readonly afterMs: number;
  readonly progress: { readonly text: string } | { readonly unreadable: string };
  readonly alive: readonly number[];
  readonly names: Readonly<Record<string, RowNames>>;
  readonly bunEnd: BoundedEnd | null;
  readonly namesRuns: Readonly<Record<string, NamesRunEnd>>;
}

export type Stop =
  | (StopReading & { readonly afterBun: false; readonly cause: StopCause })
  | (StopReading & { readonly afterBun: true; readonly cause: SignalCause });

export interface Overrun {
  readonly file: string;
  readonly runsEnded: number;
  readonly fastestSeconds: number;
  readonly projectedSeconds: number;
}

export interface OverrunReport extends Overrun {
  readonly reproduce: string;
}

export interface BoundedEnd {
  readonly ms: number;
  readonly boundMs: number;
  readonly killed: boolean;
}

export interface NamesRunEnd extends BoundedEnd {
  readonly read: boolean;
}

export type RowNames = { readonly names: readonly string[] } | { readonly unreadable: string };

export interface MemorySample {
  readonly memTotalKiB: number;
  readonly memAvailableKiB: number;
}

export interface GithubRun {
  readonly event: string | null;
  readonly commit: string | null;
  readonly runId: string | null;
  readonly attempt: string | null;
  readonly url: string | null;
}

export interface OneRun {
  readonly files: number;
  readonly rows: number;
  readonly skippedRows: number;
}

export interface Testcases {
  readonly passed: number;
  readonly failed: number;
  readonly skipped: number;
}

export interface FailingRow {
  readonly file: string;
  readonly name: string;
  readonly fails: number;
  readonly runs: number;
  readonly firstFailedRun: number;
  readonly message: string;
  readonly reproduce: string;
}

export type RowlessKind =
  | "bun-exit"
  | "bun-errors"
  | "junit-unreadable"
  | "no-testcase"
  | "uneven-file"
  | "stopped"
  | "worker-died";

export interface RunningFile {
  readonly file: string;
  readonly run: number;
  readonly place: "loading" | "before-first-row" | "row" | "after-row" | "rows-at-once";
  readonly rowsBegun: number;
  readonly rowsRunning: number;
  readonly rowName: string | null;
  readonly nameUnread: string | null;
  readonly quietSeconds: number;
  readonly reproduce: string;
}

export interface ProjectionReport extends ProjectionCause {
  readonly overruns: readonly OverrunReport[];
}

interface StopReportReading {
  readonly afterSeconds: number;
  readonly running: readonly RunningFile[];
  readonly progressUnreadable: string | null;
  readonly alive: readonly number[];
  readonly unreported: readonly string[];
  readonly bunEnd: BoundedEnd | null;
  readonly namesRuns: Readonly<Record<string, NamesRunEnd>>;
}

export type StopReport =
  | (StopReportReading & {
      readonly afterBun: false;
      readonly cause: SignalCause | ProjectionReport;
    })
  | (StopReportReading & { readonly afterBun: true; readonly cause: SignalCause });

export interface RowlessFailure {
  readonly kind: RowlessKind;
  readonly text: string;
}

export interface MachineMemory {
  readonly memTotalMiB: number;
  readonly lowestAvailableMiB: number;
  readonly mostInUseMiB: number;
  readonly samples: number;
}

export interface Report {
  readonly github: GithubRun;
  readonly lane: Lane;
  readonly seed: number;
  readonly reruns: number;
  readonly command: string;
  readonly bunExit: string;
  readonly wallSeconds: number;
  readonly oneRun: OneRun;
  readonly testcases: Testcases;
  readonly failingRows: readonly FailingRow[];
  readonly rowlessFailures: readonly RowlessFailure[];
  readonly bunLogTail: readonly string[];
  readonly machineMemory: MachineMemory | null;
  readonly stop: StopReport | null;
  readonly died: readonly RunningFile[];
  readonly exitCode: 0 | 1;
}

function githubRun(environment: LaneRun["environment"]): GithubRun {
  const value = (name: string) => {
    const set = environment[name];
    return set === undefined || set === "" ? null : set;
  };
  const server = value("GITHUB_SERVER_URL");
  const repository = value("GITHUB_REPOSITORY");
  const runId = value("GITHUB_RUN_ID");
  return {
    event: value("GITHUB_EVENT_NAME"),
    commit: value("GITHUB_SHA"),
    runId,
    attempt: value("GITHUB_RUN_ATTEMPT"),
    url:
      server !== null && repository !== null && runId !== null
        ? `${server}/${repository}/actions/runs/${runId}`
        : null,
  };
}

function perRun(total: number, reruns: number): number {
  return Math.round((total / reruns) * 100) / 100;
}

function bunErrors(log: string): number {
  let count = 0;
  for (const [, errors] of log.matchAll(/^ (\d+) errors?$/gm)) count = Number(errors);
  return count;
}

function lastLines(text: string, count: number): string[] {
  const lines = text.split("\n");
  if (lines.at(-1) === "") lines.pop();
  return lines.slice(-count);
}

function machineMemory(samples: readonly MemorySample[]): MachineMemory | null {
  if (samples.length === 0) return null;
  let lowest = samples[0];
  for (const sample of samples) {
    if (sample.memAvailableKiB < lowest.memAvailableKiB) lowest = sample;
  }
  const memTotalMiB = Math.round(lowest.memTotalKiB / 1024);
  const lowestAvailableMiB = Math.round(lowest.memAvailableKiB / 1024);
  return {
    memTotalMiB,
    lowestAvailableMiB,
    mostInUseMiB: memTotalMiB - lowestAvailableMiB,
    samples: samples.length,
  };
}

type ProgressLine =
  | {
      readonly event: "load";
      readonly load: string;
      readonly at: number;
      readonly file: string;
      readonly pid: number;
      readonly atOnce: boolean;
    }
  | {
      readonly event: "run" | "start" | "end" | "done";
      readonly load: string;
      readonly at: number;
    };

function progressLine(text: string): ProgressLine | undefined {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null) return undefined;
  if (!("event" in value && "load" in value && "at" in value)) return undefined;
  const { event, load, at } = value;
  if (typeof load !== "string" || typeof at !== "number") return undefined;
  if (event === "run" || event === "start" || event === "end" || event === "done") {
    return { event, load, at };
  }
  if (event !== "load" || !("file" in value && "pid" in value)) return undefined;
  const { file, pid } = value;
  const atOnce = "atOnce" in value && value.atOnce === true;
  return typeof file === "string" && typeof pid === "number"
    ? { event, load, at, file, pid, atOnce }
    : undefined;
}

interface LoadState {
  readonly file: string;
  readonly atOnce: boolean;
  runs: number;
  done: number;
  begun: number;
  ended: number;
  lastAt: number;
  latestRunAt: number;
  latestDoneAt: number;
  fastestRunMs: number;
}

interface ProgressRead {
  readonly loads: Map<string, LoadState>;
  readonly latest: Map<number, LoadState>;
}

function progressRead(): ProgressRead {
  return { loads: new Map(), latest: new Map() };
}

function takeProgressLine(read: ProgressRead, line: ProgressLine): void {
  if (line.event === "load") {
    const state = {
      file: line.file,
      atOnce: line.atOnce,
      runs: 0,
      done: 0,
      begun: 0,
      ended: 0,
      lastAt: line.at,
      latestRunAt: line.at,
      latestDoneAt: line.at,
      fastestRunMs: Number.POSITIVE_INFINITY,
    };
    read.loads.set(line.load, state);
    read.latest.set(line.pid, state);
    return;
  }
  const state = read.loads.get(line.load);
  if (state === undefined) return;
  state.lastAt = line.at;
  if (line.event === "run") {
    state.runs += 1;
    state.begun = 0;
    state.ended = 0;
    state.latestRunAt = line.at;
  } else if (line.event === "start") {
    if (!state.atOnce) state.ended = state.begun;
    state.begun += 1;
  } else if (line.event === "end") state.ended = Math.min(state.begun, state.ended + 1);
  else if (state.runs > state.done) {
    state.done = state.runs;
    state.latestDoneAt = line.at;
    state.fastestRunMs = Math.min(state.fastestRunMs, line.at - state.latestRunAt);
  }
}

function latestLoads(text: string): Map<number, LoadState> {
  const read = progressRead();
  for (const line of text.split("\n")) {
    const taken = progressLine(line);
    if (taken !== undefined) takeProgressLine(read, taken);
  }
  return read.latest;
}

function liveWorkers(text: string): number[] {
  const alive: number[] = [];
  for (const pid of latestLoads(text).keys()) {
    try {
      process.kill(pid, 0);
      alive.push(pid);
    } catch {}
  }
  return alive;
}

function overrunsOf(
  loads: Iterable<LoadState>,
  startedAt: number,
  reruns: number,
  deadlineSeconds: number
): Overrun[] {
  const deadline = startedAt + deadlineSeconds * 1000;
  const found: Overrun[] = [];
  for (const { file, done, latestDoneAt, fastestRunMs } of loads) {
    if (done === 0 || done >= reruns) continue;
    const projected = latestDoneAt + (reruns - done) * fastestRunMs;
    if (projected <= deadline) continue;
    found.push({
      file,
      runsEnded: done,
      fastestSeconds: Math.round(fastestRunMs / 100) / 10,
      projectedSeconds: Math.ceil((projected - startedAt) / 100) / 10,
    });
  }
  return found.sort((one, other) => other.projectedSeconds - one.projectedSeconds);
}

export function projection(
  startedAt: number,
  reruns: number,
  deadlineSeconds: number
): (lines: readonly ProgressLine[]) => Overrun[] {
  const read = progressRead();
  return (lines) => {
    for (const line of lines) takeProgressLine(read, line);
    return overrunsOf(read.loads.values(), startedAt, reruns, deadlineSeconds);
  };
}

function watchProjection(
  path: string,
  leg: { readonly startedAt: number; readonly reruns: number; readonly deadlineSeconds: number },
  intervalMs: number,
  stop: (cause: ProjectionCause) => void
): { close(): void } {
  const { startedAt, reruns, deadlineSeconds } = leg;
  const tail = progressTail(path);
  const project = projection(startedAt, reruns, deadlineSeconds);
  const timer = setInterval(() => {
    const overruns = project(tail.read());
    if (overruns.length === 0) return;
    clearInterval(timer);
    stop({ by: "projection", deadlineSeconds, overruns });
  }, intervalMs);
  return {
    close: () => {
      clearInterval(timer);
      tail.close();
    },
  };
}

function overrunFacts(overrun: Overrun, reruns: number, deadlineSeconds: number): string {
  const { runsEnded, fastestSeconds, projectedSeconds } = overrun;
  return (
    `${runsEnded} of ${reruns} runs ended, the fastest in ${fastestSeconds.toFixed(1)} s; at that ` +
    `speed its ${reruns} runs end ${projectedSeconds.toFixed(1)} s after Bun's start, past the ` +
    `leg's ${deadlineSeconds} s deadline`
  );
}

function projectedPast({ deadlineSeconds, overruns }: ProjectionCause): string {
  return (
    `${counted(overruns.length, "test file's runs are", "test files' runs are")} projected past ` +
    `the leg's ${deadlineSeconds} s deadline`
  );
}

function projectionText(cause: ProjectionCause, reruns: number): string {
  const files = cause.overruns.map(
    (overrun) => `${overrun.file}: ${overrunFacts(overrun, reruns, cause.deadlineSeconds)}`
  );
  return `${projectedPast(cause)}: ${files.join("; ")}`;
}

function stopperText(cause: StopCause): string {
  return cause.by === "signal" ? cause.signal : "the tool";
}

type LaneOf = { readonly reruns: number; readonly seed: number; readonly script: string };

function reproduceCommand(script: string, file: string, seed: number, runs: number): string {
  return `bun run ${script} ${file} --seed=${seed}${runs > 1 ? ` --rerun-each=${runs}` : ""}`;
}

export function runningFiles(stop: Stop, lane: LaneOf): RunningFile[] {
  if ("unreadable" in stop.progress) return [];
  return filesAt(stop.progress.text, (pid) => stop.alive.includes(pid), stop.at, stop.names, lane);
}

export function diedFiles(run: Pick<LaneRun, "stop" | "early">, lane: LaneOf): RunningFile[] {
  const { stop, early } = run;
  if (stop !== null && !stop.afterBun) {
    if ("unreadable" in stop.progress) return [];
    return filesAt(
      stop.progress.text,
      (pid) => !stop.alive.includes(pid),
      stop.at,
      stop.names,
      lane
    );
  }
  if (early === null || "unreadable" in early.progress) return [];
  return filesAt(early.progress.text, () => true, early.at, early.names, lane);
}

function filesAt(
  text: string,
  taken: (pid: number) => boolean,
  at: number,
  names: Readonly<Record<string, RowNames>>,
  lane: LaneOf
): RunningFile[] {
  const running: RunningFile[] = [];
  for (const [pid, state] of latestLoads(text)) {
    if (!taken(pid) || state.done >= lane.reruns) continue;
    const inRun = state.runs > state.done;
    const number = inRun ? state.runs : state.done + 1;
    const rowsBegun = inRun ? state.begun : 0;
    const read = names[state.file];
    let rowName: string | null = null;
    let nameUnread: string | null = null;
    if (rowsBegun > 0) {
      if (read === undefined) nameUnread = "no run read the names of its rows";
      else if ("unreadable" in read) nameUnread = read.unreadable;
      else if (rowsBegun > read.names.length) {
        nameUnread = `the run that read its rows' names read ${counted(read.names.length, "row")}`;
      } else rowName = read.names[rowsBegun - 1];
    }
    const place: RunningFile["place"] = !inRun
      ? "loading"
      : state.begun === 0
        ? "before-first-row"
        : state.atOnce
          ? state.begun > state.ended
            ? "rows-at-once"
            : "after-row"
          : state.begun > state.ended
            ? "row"
            : "after-row";
    running.push({
      file: state.file,
      run: number,
      place,
      rowsBegun,
      rowsRunning: place === "rows-at-once" ? state.begun - state.ended : 0,
      rowName: place === "rows-at-once" ? null : rowName,
      nameUnread: place === "rows-at-once" ? null : nameUnread,
      quietSeconds: Math.round((at - state.lastAt) / 100) / 10,
      reproduce: reproduceCommand(lane.script, state.file, lane.seed, number),
    });
  }
  return running.sort((one, other) => other.quietSeconds - one.quietSeconds);
}

const followsFromStop: ReadonlySet<RowlessKind> = new Set([
  "bun-exit",
  "junit-unreadable",
  "no-testcase",
  "uneven-file",
]);

function placeText(file: RunningFile, reruns: number): string {
  const run = `run ${file.run} of ${reruns}`;
  const quiet = `${file.quietSeconds.toFixed(1)} s`;
  const row = `row ${file.rowsBegun}, ${
    file.rowName === null
      ? `whose name was not read (${file.nameUnread})`
      : JSON.stringify(file.rowName)
  },`;
  switch (file.place) {
    case "row":
      return `${row} or a hook after it, of ${run}, ${quiet} since it began`;
    case "after-row":
      return `${run}, after ${row} ended (a hook, or the code around its rows), ${quiet} since`;
    case "rows-at-once":
      return (
        `${run}, in ${counted(file.rowsRunning, "row")} of the ${file.rowsBegun} begun, which ` +
        `the file runs at once, so the row in hand is not told, ${quiet} since its last event`
      );
    case "before-first-row":
      return `${run}, before its first row (a beforeAll hook), ${quiet} since the run began`;
    case "loading":
      return `${run}, before it began: the file's own code, which Bun runs for each run, ${quiet} since its last event`;
  }
}

export function summarise(run: LaneRun): Report {
  const { script } = lanes[run.lane];
  const during = run.stop === null || run.stop.afterBun ? null : run.stop;
  const lane = { reruns: run.reruns, seed: run.seed, script };
  const running = during === null ? [] : runningFiles(during, lane);
  const died = diedFiles(run, lane);
  const diedIn = new Set(died.map((file) => file.file));
  const rowless: RowlessFailure[] = [];
  let junit: Junit = { files: [], testcases: [] };
  if ("unreadable" in run.junit) {
    rowless.push({ kind: "junit-unreadable", text: run.junit.unreadable });
  } else {
    try {
      junit = readJunit(run.junit.text);
      if (junit.testcases.length === 0) {
        rowless.push({
          kind: "no-testcase",
          text: "The junit file holds no testcase, so this run tested nothing.",
        });
      }
    } catch (error) {
      rowless.push({
        kind: "junit-unreadable",
        text: `The junit file is not the junit Bun 1.4.4 writes: ${errorText(error)}`,
      });
    }
  }
  const lost: string[] = [];
  junit = {
    files: junit.files,
    testcases: junit.testcases.filter((each) => {
      if (!workerCrashed(each)) return true;
      if (diedIn.has(each.file)) return false;
      if (during === null) return true;
      lost.push(each.file);
      return false;
    }),
  };
  const rows = new Map<string, Testcase[]>();
  const perFile = new Map<string, number>(junit.files.map((file) => [file, 0]));
  for (const testcase of junit.testcases) {
    const key = JSON.stringify([testcase.file, testcase.describe, testcase.name]);
    const runs = rows.get(key);
    if (runs === undefined) rows.set(key, [testcase]);
    else runs.push(testcase);
    perFile.set(testcase.file, (perFile.get(testcase.file) ?? 0) + 1);
  }
  for (const [file, count] of perFile) {
    if (count % run.reruns === 0) continue;
    rowless.push({
      kind: "uneven-file",
      text:
        `${file} holds ${counted(count, "testcase")}, which is not a whole multiple of ` +
        `${run.reruns} reruns, so not every row of it ran every time.`,
    });
  }

  const failingRows: FailingRow[] = [];
  for (const runs of rows.values()) {
    const failed = runs.filter((each) => each.outcome === "failed");
    if (failed.length === 0) continue;
    const first = runs.findIndex((each) => each.outcome === "failed") + 1;
    const { file, describe, name } = runs[0];
    const message = failed[0].message.trimEnd();
    failingRows.push({
      file,
      name: [...describe, name].join(" > "),
      fails: failed.length,
      runs: runs.length,
      firstFailedRun: first,
      message: message.length <= MESSAGE_LIMIT ? message : `${message.slice(0, MESSAGE_LIMIT)}…`,
      reproduce: reproduceCommand(script, file, run.seed, first),
    });
  }

  const count = (outcome: Outcome) =>
    junit.testcases.filter((each) => each.outcome === outcome).length;
  const testcases = { passed: count("passed"), failed: count("failed"), skipped: count("skipped") };
  const bunExit = run.signal !== null ? `signal ${run.signal}` : String(run.exitCode);
  if (run.exitCode !== 0 && testcases.failed === 0) {
    rowless.push({
      kind: "bun-exit",
      text: `Bun exited with status ${bunExit}, and no testcase failed.`,
    });
  }
  const errors = bunErrors(run.log);
  if (errors > 0) {
    rowless.push({
      kind: "bun-errors",
      text:
        `Bun counted ${counted(errors, "error")} outside any test, ` +
        "such as a file that failed to load.",
    });
  }
  if (died.length > 0) {
    rowless.unshift({
      kind: "worker-died",
      text:
        `${counted(died.length, "test file was", "test files were")} cut short ` +
        `${during === null ? "when Bun ended early" : "before the stop"}: the worker in each, or ` +
        "Bun's test process, died with a run of it not ended, by a crash or a kill from outside " +
        "Bun such as the out-of-memory killer. The report names each below with the run and the " +
        "row it was in.",
    });
  }

  let stop: StopReport | null = null;
  let failures = rowless;
  if (run.stop?.afterBun === true) {
    const { cause, afterMs } = run.stop;
    const afterSeconds = Math.round(afterMs / 100) / 10;
    stop = {
      cause,
      afterSeconds,
      afterBun: true,
      running: [],
      progressUnreadable: null,
      alive: [],
      unreported: [],
      bunEnd: null,
      namesRuns: {},
    };
    failures = [
      {
        kind: "stopped",
        text:
          `The leg was stopped by ${cause.signal} after ${afterSeconds.toFixed(1)} s, after ` +
          "Bun had ended by itself, while the tool wrote this report: no test file was running, " +
          "and every result Bun wrote stands.",
      },
      ...rowless,
    ];
  } else if (during !== null) {
    const { progress } = during;
    const cause: SignalCause | ProjectionReport =
      during.cause.by === "signal"
        ? during.cause
        : {
            ...during.cause,
            overruns: during.cause.overruns.map((overrun) => ({
              ...overrun,
              reproduce: reproduceCommand(script, overrun.file, run.seed, run.reruns),
            })),
          };
    stop = {
      cause,
      afterSeconds: Math.round(during.afterMs / 100) / 10,
      afterBun: false,
      running,
      progressUnreadable: "unreadable" in progress ? progress.unreadable : null,
      alive: during.alive,
      unreported: lost,
      bunEnd: during.bunEnd,
      namesRuns: during.namesRuns,
    };
    const named =
      stop.progressUnreadable !== null
        ? `the progress file could not be read (${stop.progressUnreadable}), so no test file is named`
        : stop.running.length === 0
          ? "the progress file names no test file a worker was in, so every worker was between files"
          : `${counted(stop.running.length, "test file was", "test files were")} running, which the ` +
            "report names below with the run and the row each was in";
    const unreported =
      lost.length === 0
        ? ""
        : ` Bun had not reported the results of ${counted(lost.length, "file")} when the stop came: ${lost.join(", ")}.`;
    const { bunEnd } = stop;
    const graceKilled =
      bunEnd?.killed === true
        ? ` Bun did not end within its ${bunEnd.boundMs / 1000} s grace after the stop, so the tool killed its process group, and its junit file can lack rows that ended.`
        : "";
    const after = `after ${stop.afterSeconds.toFixed(1)} s, before Bun ended`;
    const stoppedBy =
      cause.by === "signal"
        ? `The leg was stopped by ${cause.signal} ${after}: ${named}.`
        : `The tool stopped the leg ${after}, because ${projectionText(cause, run.reruns)}. ` +
          `When it stopped, ${named}.`;
    failures = [
      { kind: "stopped", text: `${stoppedBy}${unreported}${graceKilled}` },
      ...rowless.filter((failure) => !followsFromStop.has(failure.kind)),
    ];
  }

  return {
    github: githubRun(run.environment),
    lane: run.lane,
    seed: run.seed,
    reruns: run.reruns,
    command: `bun run ${script} ${run.target} --seed=${run.seed} --rerun-each=${run.reruns}`,
    bunExit,
    wallSeconds: Math.round(run.wallMs / 100) / 10,
    oneRun: {
      files: junit.files.length,
      rows: perRun(junit.testcases.length, run.reruns),
      skippedRows: perRun(testcases.skipped, run.reruns),
    },
    testcases,
    failingRows,
    rowlessFailures: failures,
    bunLogTail: failures.length === 0 ? [] : lastLines(run.log, LOG_TAIL_LINES),
    machineMemory: machineMemory(run.memory),
    stop,
    died,
    exitCode: failingRows.length > 0 || failures.length > 0 ? 1 : 0,
  };
}

function longestBacktickRun(text: string): number {
  return Math.max(0, ...(text.match(/`+/g) ?? []).map((run) => run.length));
}

function code(text: string): string {
  const flat = text.replaceAll("\r", "\\r").replaceAll("\n", "\\n");
  const ticks = "`".repeat(longestBacktickRun(flat) + 1);
  const pad = flat.startsWith("`") || flat.endsWith("`") ? " " : "";
  return `${ticks}${pad}${flat}${pad}${ticks}`;
}

function fenced(text: string, language: string): string[] {
  const fence = "`".repeat(Math.max(3, longestBacktickRun(text) + 1));
  return [`${fence}${language}`, text, fence];
}

function counted(count: number, one: string, many = `${one}s`): string {
  return `${count} ${count === 1 ? one : many}`;
}

function oneRunText(report: Report): string {
  const { files, rows, skippedRows } = report.oneRun;
  return `${counted(files, "file")}, ${counted(rows, "row")}, ${counted(skippedRows, "skipped row")}`;
}

function testcasesText(report: Report): string {
  const { passed, failed, skipped } = report.testcases;
  return `${passed} passed, ${failed} failed and ${skipped} skipped testcases`;
}

function failuresText(report: Report): string {
  return (
    `${counted(report.failingRows.length, "row")} failed. ` +
    `${counted(report.rowlessFailures.length, "failure belongs", "failures belong")} to no row.`
  );
}

function memoryText(memory: MachineMemory | null): string {
  if (memory === null) return "not measured, because /proc/meminfo could not be read";
  const { memTotalMiB, lowestAvailableMiB, mostInUseMiB, samples } = memory;
  return (
    `MemTotal ${memTotalMiB} MiB, lowest MemAvailable ${lowestAvailableMiB} MiB, so ` +
    `${mostInUseMiB} MiB in use at the most, from ${counted(samples, "reading")} of ` +
    `/proc/meminfo, one at the start and then one every ${MEMORY_SAMPLE_MS / 1000} s`
  );
}

function endText(end: BoundedEnd): string {
  return end.killed
    ? `was killed at its ${(end.boundMs / 1000).toFixed(1)} s bound`
    : `ended after ${(end.ms / 1000).toFixed(1)} s of its ${(end.boundMs / 1000).toFixed(1)} s bound`;
}

function stopLines(stop: StopReport): string[] {
  return [
    `- Stopped: by ${stopperText(stop.cause)} after ${stop.afterSeconds.toFixed(1)} s, ${
      stop.afterBun
        ? "after Bun had ended by itself, while the tool wrote this report"
        : stop.cause.by === "projection"
          ? `before Bun ended, since ${projectedPast(stop.cause)}`
          : "before Bun ended"
    }`,
    ...(stop.bunEnd === null ? [] : [`- Bun, after the stop, ${endText(stop.bunEnd)}`]),
    ...Object.entries(stop.namesRuns).map(
      ([file, end]) =>
        `- The run that read the names of ${code(file)}'s rows ${
          end.read
            ? `was ended once it had printed the names needed, after ${(end.ms / 1000).toFixed(1)} s of its ${(end.boundMs / 1000).toFixed(1)} s bound`
            : endText(end)
        }`
    ),
  ];
}

export function markdown(report: Report): string {
  const lines = [`## Repeated unit tests: ${report.lane} lane`, ""];
  const { github } = report;
  if (github.event !== null) lines.push(`- Event: ${code(github.event)}`);
  if (github.commit !== null) lines.push(`- Commit: ${code(github.commit)}`);
  if (github.runId !== null) {
    const label = `run ${github.runId}${github.attempt === null ? "" : `, attempt ${github.attempt}`}`;
    lines.push(`- Run: ${github.url === null ? label : `[${label}](${github.url})`}`);
  }
  lines.push(
    `- Lane: ${code(report.lane)}, run as ${code(report.command)}`,
    `- Seed: ${code(String(report.seed))}`,
    `- Reruns: ${report.reruns}`,
    `- Bun's exit status: ${report.bunExit}`,
    `- Wall time: ${report.wallSeconds.toFixed(1)} s`,
    ...(report.stop === null ? [] : stopLines(report.stop)),
    `- One run: ${oneRunText(report)}`,
    `- All runs: ${testcasesText(report)}`,
    `- Machine memory, which counts every process on the machine and not Bun's alone: ` +
      memoryText(report.machineMemory),
    ""
  );

  const placed = (file: RunningFile) => [
    `#### ${code(file.file)}`,
    "",
    `In ${placeText(file, report.reruns)}. The row is counted in the order Bun ran the`,
    "file's rows under the seed. To run the file again in that order up to that run, run this",
    "from `packages/dispatch`:",
    "",
    ...fenced(file.reproduce, "sh"),
    "",
  ];
  const { stop } = report;
  if (stop !== null) {
    if (stop.cause.by === "projection") {
      const { deadlineSeconds, overruns } = stop.cause;
      lines.push(
        `### ${counted(overruns.length, "test file's runs", "test files' runs")} projected past the deadline`,
        ""
      );
      for (const overrun of overruns) {
        lines.push(
          `#### ${code(overrun.file)}`,
          "",
          `${overrunFacts(overrun, report.reruns, deadlineSeconds)}. Bun runs every run of a file one after another in one worker,`,
          "so the leg cannot end in time unless a later run of the file is faster than every one",
          "before it. To run its runs again in the same order, run this from",
          "`packages/dispatch`:",
          "",
          ...fenced(overrun.reproduce, "sh"),
          ""
        );
      }
    }
    lines.push(
      stop.afterBun
        ? "### The leg was stopped after Bun had ended, and no test file was running"
        : stop.running.length === 0
          ? "### The leg was stopped, and no test file is named"
          : `### The leg was stopped while ${counted(stop.running.length, "test file was", "test files were")} running`,
      ""
    );
    for (const file of stop.running) lines.push(...placed(file));
  }
  if (report.died.length > 0) {
    lines.push(
      `### ${counted(report.died.length, "test file was", "test files were")} cut short when a worker or Bun's test process died`,
      ""
    );
    for (const file of report.died) lines.push(...placed(file));
  }

  const failing = report.failingRows;
  const read = report.testcases.passed + report.testcases.failed + report.testcases.skipped;
  lines.push(
    failing.length > 0
      ? `### ${counted(failing.length, "row")} failed`
      : stop === null
        ? "### No row failed"
        : read === 0
          ? "### No row's result was read from the junit file"
          : "### No row that ended before the stop failed",
    ""
  );
  for (const row of failing) {
    const first = row.firstFailedRun > 1 ? `, first on run ${row.firstFailedRun}` : "";
    lines.push(
      `#### ${code(row.file)}: ${code(row.name)}`,
      "",
      `Failed ${row.fails}/${row.runs} runs${first}. The first failure:`,
      "",
      ...fenced(row.message, "text"),
      "",
      "To run its file again in the order it failed in, run this from `packages/dispatch`. A",
      "failure that came from the lane's load can pass there: docs/testing/a-dispatch-unit-test-runs-in-random-order.md (\"A Dispatch unit",
      'test runs in random order") says what it needs.',
      "",
      ...fenced(row.reproduce, "sh"),
      ""
    );
  }

  const rowless = report.rowlessFailures;
  if (rowless.length > 0) {
    lines.push(
      `### ${counted(rowless.length, "failure belongs", "failures belong")} to no row`,
      "",
      ...rowless.map((failure) => `- ${failure.text}`),
      "",
      `The last ${report.bunLogTail.length} lines of \`bun.log\`:`,
      "",
      ...fenced(report.bunLogTail.join("\n"), "text"),
      ""
    );
  }
  return lines.join("\n");
}

function escapeData(text: string): string {
  return text.replaceAll("%", "%25").replaceAll("\r", "%0D").replaceAll("\n", "%0A");
}

function escapeProperty(text: string): string {
  return escapeData(text).replaceAll(":", "%3A").replaceAll(",", "%2C");
}

function workflowCommand(
  command: "error" | "notice",
  properties: Readonly<Record<string, string>>,
  message: string
): string {
  const list = Object.entries(properties)
    .map(([name, value]) => `${name}=${escapeProperty(value)}`)
    .join(",");
  return `::${command} ${list}::${escapeData(message)}`;
}

export function annotations(report: Report): string[] {
  const rowless = report.rowlessFailures.map((failure) =>
    workflowCommand(
      "error",
      { title: "Failure outside any test" },
      `${failure.text} (seed ${report.seed})`
    )
  );
  const { stop } = report;
  const projected = stop?.cause.by === "projection" ? stop.cause : null;
  const overruns =
    stop === null || projected === null
      ? []
      : projected.overruns.map((overrun) =>
          workflowCommand(
            "error",
            {
              file: `packages/dispatch/${overrun.file}`,
              title: "Runs projected past the deadline",
            },
            `${overrun.file}: ${overrunFacts(overrun, report.reruns, projected.deadlineSeconds)}, ` +
              `so the tool stopped the leg after ${stop.afterSeconds.toFixed(1)} s ` +
              `(seed ${report.seed}). Run its runs again from packages/dispatch: ${overrun.reproduce}`
          )
        );
  const running =
    stop === null
      ? []
      : stop.running.map((file) =>
          workflowCommand(
            "error",
            { file: `packages/dispatch/${file.file}`, title: "Running when the leg was stopped" },
            `${file.file}: in ${placeText(file, report.reruns)}, when ` +
              `${stopperText(stop.cause)} stopped the ` +
              `leg after ${stop.afterSeconds.toFixed(1)} s (seed ${report.seed}). Run it again ` +
              `from packages/dispatch: ${file.reproduce}`
          )
        );
  const died = report.died.map((file) =>
    workflowCommand(
      "error",
      { file: `packages/dispatch/${file.file}`, title: "Running when its worker died" },
      `${file.file}: in ${placeText(file, report.reruns)}, when its worker or Bun's test process ` +
        `died (seed ${report.seed}). Run it again from packages/dispatch: ${file.reproduce}`
    )
  );
  const rows = report.failingRows.map((row) =>
    workflowCommand(
      "error",
      {
        file: `packages/dispatch/${row.file}`,
        title: row.fails === row.runs ? "Failing unit test" : "Flaky unit test",
      },
      `${row.name} failed ${row.fails}/${row.runs} runs (seed ${report.seed}): ${row.message}`
    )
  );
  const groups = [
    {
      lines: rowless,
      more: (left: number) =>
        `${counted(left, "more failure that belongs", "more failures that belong")} to no row`,
    },
    {
      lines: overruns,
      more: (left: number) =>
        `${counted(left, "more test file", "more test files")} whose runs are projected past the deadline`,
    },
    {
      lines: running,
      more: (left: number) =>
        `${counted(left, "more test file", "more test files")} running when the leg was stopped`,
    },
    {
      lines: died,
      more: (left: number) =>
        `${counted(left, "more test file", "more test files")} a worker died in`,
    },
    { lines: rows, more: (left: number) => counted(left, "more failing row") },
  ];
  const lines = groups.flatMap((group) => group.lines);
  if (lines.length > ERROR_LIMIT) {
    const shown = ERROR_LIMIT - 1;
    const left: string[] = [];
    let before = 0;
    for (const group of groups) {
      const kept = Math.min(group.lines.length, Math.max(0, shown - before));
      if (kept < group.lines.length) left.push(group.more(group.lines.length - kept));
      before += group.lines.length;
    }
    lines.length = shown;
    lines.push(
      workflowCommand(
        "error",
        { title: "More failures in report.md" },
        `report.md lists ${left.join(" and ")}: GitHub keeps ${ERROR_LIMIT} errors a step ` +
          `(seed ${report.seed}).`
      )
    );
  }
  lines.push(
    workflowCommand(
      "notice",
      { title: `Repeated unit tests: ${report.lane} lane` },
      `Seed ${report.seed}, ${report.reruns} reruns, ${report.wallSeconds.toFixed(1)} s. ` +
        `One run: ${oneRunText(report)}. All runs: ${testcasesText(report)}. ` +
        `${failuresText(report)} Machine memory, which counts every process and not Bun's ` +
        `alone: ${memoryText(report.machineMemory)}.`
    )
  );
  return lines;
}

const summaryLine =
  /^(?: --seed=\d+| \d+ (?:pass|fail|skip|todo|errors?)|Ran \d+ tests? across \d+ files?\. \[[^\]]*\])$/;

async function relay(reader: ReadableStreamDefaultReader<Uint8Array>, log: number): Promise<void> {
  const decoder = new TextDecoder();
  let pending = "";
  for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
    writeSync(log, chunk.value);
    pending += decoder.decode(chunk.value, { stream: true });
    const lines = pending.split("\n");
    pending = lines.pop() ?? "";
    for (const line of lines) if (summaryLine.test(line)) console.log(line);
  }
  pending += decoder.decode();
  if (summaryLine.test(pending)) console.log(pending);
}

const fileHeading = /^(?:::group::)?(\S.*\.(?:test|spec)\.[cm]?[jt]sx?):$/;
const failedRow = /^\(fail\) (.*?)(?: \[\d+(?:\.\d+)?m?s\])?$/;

function killGroup(leader: number): void {
  try {
    process.kill(-leader, "SIGKILL");
  } catch {}
}

async function rowNamesOf(
  script: string,
  file: string,
  seed: number,
  wanted: number,
  boundMs: number
): Promise<{ readonly names: RowNames; readonly end: NamesRunEnd }> {
  const environment = Object.fromEntries(
    Object.entries(process.env).filter(
      ([name]) => name !== "DISPATCH_UNIT_REPEAT_PROGRESS" && name !== "GITHUB_ACTIONS"
    )
  );
  const started = performance.now();
  const child = Bun.spawn(
    [process.execPath, "run", script, file, `--seed=${seed}`, "--preload", progressPreload],
    {
      cwd: packageDirectory,
      detached: true,
      env: { ...environment, DISPATCH_UNIT_REPEAT_NAMES_ONLY: "1" },
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    }
  );
  const reader = child.stderr.getReader();
  let killed = false;
  let read = false;
  let cancel: Timer | undefined;
  const end = () => {
    killGroup(child.pid);
    cancel ??= setTimeout(() => reader.cancel().catch(() => {}), PIPE_GRACE_MS);
  };
  const bound = setTimeout(() => {
    if (read) return;
    killed = true;
    end();
  }, boundMs);
  const decoder = new TextDecoder();
  const names: string[] = [];
  let heading: string | null = null;
  let partial = "";
  const take = (line: string) => {
    const headed = fileHeading.exec(line);
    if (headed !== null) heading = headed[1];
    const row = failedRow.exec(line);
    if (row !== null && heading === file) names.push(row[1]);
  };
  try {
    for (let chunk = await reader.read(); !chunk.done; chunk = await reader.read()) {
      const lines = (partial + decoder.decode(chunk.value, { stream: true })).split("\n");
      partial = lines.pop() ?? "";
      for (const line of lines) take(line);
      if (!read && !killed && names.length >= wanted) {
        read = true;
        end();
      }
    }
    take(partial + decoder.decode());
    await child.exited;
  } finally {
    clearTimeout(bound);
    clearTimeout(cancel);
    killGroup(child.pid);
  }
  const runEnd = { ms: Math.round(performance.now() - started), boundMs, killed, read };
  if (names.length > 0) return { names: { names }, end: runEnd };
  const ended = killed
    ? `was killed at its ${boundMs / 1000} s bound`
    : `exited ${child.exitCode ?? child.signalCode}`;
  return {
    names: { unreadable: `the run that reads its rows' names ${ended} and printed no row of it` },
    end: runEnd,
  };
}

function readMeminfo(): MemorySample | undefined {
  let text: string;
  try {
    text = readFileSync("/proc/meminfo", "utf8");
  } catch {
    return undefined;
  }
  const total = /^MemTotal:\s+(\d+) kB$/m.exec(text);
  const available = /^MemAvailable:\s+(\d+) kB$/m.exec(text);
  if (total === null || available === null) return undefined;
  return { memTotalKiB: Number(total[1]), memAvailableKiB: Number(available[1]) };
}

function progressAt(path: string): Stop["progress"] {
  try {
    return { text: readFileSync(path, "utf8") };
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return { text: "" };
    return { unreadable: errorText(error) };
  }
}

export function progressTail(path: string): {
  readonly read: () => ProgressLine[];
  close(): void;
} {
  let fd: number | undefined;
  let offset = 0;
  let partial = "";
  const decoder = new TextDecoder();
  const buffer = new Uint8Array(1 << 16);
  return {
    read: () => {
      try {
        fd ??= openSync(path, "r");
        for (;;) {
          const count = readSync(fd, buffer, 0, buffer.length, offset);
          if (count === 0) break;
          offset += count;
          partial += decoder.decode(buffer.subarray(0, count), { stream: true });
        }
      } catch {
        return [];
      }
      const lines = partial.split("\n");
      partial = lines.pop() ?? "";
      return lines.flatMap((line) => progressLine(line) ?? []);
    },
    close: () => {
      if (fd !== undefined) closeSync(fd);
    },
  };
}

function refuse(problem: string): 2 {
  console.error(`unit-repeat: ${problem}\n${usage}`);
  return 2;
}

function boundMs(bound: {
  readonly variable: string;
  readonly defaultMs: number;
}): number | string {
  const text = process.env[bound.variable];
  if (text === undefined || text === "") return bound.defaultMs;
  const value = wholeNumber(text);
  return value !== undefined && value >= 1
    ? value
    : `${bound.variable} is a whole number of milliseconds, at least 1, not ${JSON.stringify(text)}`;
}

export async function runLane(
  options: RepeatOptions,
  target: string = lanes[options.lane].target
): Promise<0 | 1 | 2> {
  const { lane, reruns, seed, deadlineSeconds } = options;
  const { script } = lanes[lane];
  const graceMs = boundMs(stopBounds.grace);
  const namesBoundMs = boundMs(stopBounds.names);
  if (typeof graceMs === "string") return refuse(graceMs);
  if (typeof namesBoundMs === "string") return refuse(namesBoundMs);
  const projectionMs = boundMs(projectionCheck);
  if (typeof projectionMs === "string") return refuse(projectionMs);
  const out = resolve(options.out);
  const junitPath = join(out, "junit.xml");
  const logPath = join(out, "bun.log");
  const progressPath = join(out, "progress.jsonl");
  let log: number;
  try {
    mkdirSync(out, { recursive: true });
    rmSync(junitPath, { force: true });
    rmSync(progressPath, { force: true });
    log = openSync(logPath, "w");
  } catch (error) {
    return refuse(`--out ${options.out} cannot be the output directory: ${errorText(error)}`);
  }
  console.log(
    `seed=${seed} lane=${lane} reruns=${reruns}${deadlineSeconds === null ? "" : ` deadline=${deadlineSeconds}`}`
  );
  console.log(`running bun run ${script} ${target} in ${packageDirectory}; its output: ${logPath}`);

  const started = performance.now();
  const startedAt = Date.now();
  const child = Bun.spawn(
    [
      process.execPath,
      "run",
      script,
      target,
      `--seed=${seed}`,
      `--rerun-each=${reruns}`,
      "--reporter=junit",
      `--reporter-outfile=${junitPath}`,
      "--preload",
      progressPreload,
    ],
    {
      cwd: packageDirectory,
      detached: true,
      env: { ...process.env, DISPATCH_UNIT_REPEAT_PROGRESS: progressPath },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const readers = [child.stdout.getReader(), child.stderr.getReader()];
  const relays = Promise.all(readers.map((reader) => relay(reader, log)));
  const held: { stop: Stop | null } = { stop: null };
  const stopped = Promise.withResolvers<void>();
  let killer: Timer | undefined;
  let graceKilled = false;
  let stoppedAt = 0;
  let bunEnded = false;
  const stopFor = (cause: StopCause) => {
    if (held.stop !== null) return;
    stoppedAt = performance.now();
    const afterMs = stoppedAt - started;
    const after = `${(afterMs / 1000).toFixed(1)} s`;
    if (bunEnded) {
      if (cause.by !== "signal") return;
      held.stop = {
        cause,
        at: Date.now(),
        afterMs,
        afterBun: true,
        progress: { text: "" },
        alive: [],
        names: {},
        bunEnd: null,
        namesRuns: {},
      };
      console.log(
        `unit-repeat: ${cause.signal} after ${after}, after Bun had ended by itself: the report ` +
          "names the stop"
      );
      return;
    }
    const progress = progressAt(progressPath);
    const alive = "text" in progress ? liveWorkers(progress.text) : [];
    held.stop = {
      cause,
      at: Date.now(),
      afterMs,
      afterBun: false,
      progress,
      alive,
      names: {},
      bunEnd: null,
      namesRuns: {},
    };
    console.log(
      cause.by === "signal"
        ? `unit-repeat: ${cause.signal} after ${after}: Bun is stopped, and the report names what ` +
            "was running"
        : `unit-repeat: stopped after ${after}, since ${projectionText(cause, reruns)}. Bun is ` +
            "stopped, and the report names that and what was running"
    );
    child.kill(cause.by === "signal" ? cause.signal : "SIGTERM");
    killer = setTimeout(() => {
      graceKilled = true;
      killGroup(child.pid);
      killer = setTimeout(() => {
        for (const reader of readers) reader.cancel().catch(() => {});
      }, PIPE_GRACE_MS);
    }, graceMs);
    stopped.resolve();
  };
  const onStop = (signal: NodeJS.Signals) => stopFor({ by: "signal", signal });
  process.on("SIGTERM", onStop);
  process.on("SIGINT", onStop);
  try {
    const memory: MemorySample[] = [];
    const sample = () => {
      const reading = readMeminfo();
      if (reading !== undefined) memory.push(reading);
    };
    sample();
    const sampler = setInterval(sample, MEMORY_SAMPLE_MS);
    const watch =
      deadlineSeconds === null || reruns === 1
        ? null
        : watchProjection(
            progressPath,
            { startedAt, reruns, deadlineSeconds },
            projectionMs,
            stopFor
          );
    try {
      await Promise.race([relays, stopped.promise]);
      const stop = held.stop;
      if (stop === null) {
        bunEnded = true;
      } else {
        await relays;
        const bunEnd = {
          ms: Math.round(performance.now() - stoppedAt),
          boundMs: graceMs,
          killed: graceKilled,
        };
        held.stop = { ...stop, bunEnd };
      }
      await child.exited;
    } finally {
      bunEnded = true;
      clearTimeout(killer);
      clearInterval(sampler);
      watch?.close();
      closeSync(log);
      killGroup(child.pid);
    }
    const wallMs = performance.now() - started;
    let stop = held.stop;
    const junit = junitAt(junitPath);
    const early =
      (stop === null || stop.afterBun) && endedEarly(junit, child.signalCode)
        ? { at: Date.now(), progress: progressAt(progressPath), names: {}, namesRuns: {} }
        : null;
    const laneOf = { reruns, seed, script };
    const begun = [
      ...(stop === null ? [] : runningFiles(stop, laneOf)),
      ...diedFiles({ stop, early }, laneOf),
    ].filter((file) => file.rowsBegun > 0 && file.place !== "rows-at-once");
    const toRead = new Map<string, number>();
    for (const file of begun) {
      toRead.set(file.file, Math.max(toRead.get(file.file) ?? 0, file.rowsBegun));
    }
    if (toRead.size > 0) {
      console.log(`unit-repeat: reading the rows' names of ${counted(toRead.size, "file")}`);
    }
    const reads = await Promise.all(
      [...toRead].map(
        async ([file, wanted]) =>
          [file, await rowNamesOf(script, file, seed, wanted, namesBoundMs)] as const
      )
    );
    const names = Object.fromEntries(reads.map(([file, read]) => [file, read.names]));
    const namesRuns = Object.fromEntries(reads.map(([file, read]) => [file, read.end]));
    if (stop !== null) stop = { ...stop, names, namesRuns };
    const earlyRead = early === null ? null : { ...early, names, namesRuns };

    const bunLog = readFileSync(logPath, "utf8");
    const write = (reported: Stop | null): { report: Report; text: string } => {
      const report = summarise({
        lane,
        target,
        seed,
        reruns,
        wallMs,
        exitCode: child.exitCode,
        signal: child.signalCode,
        junit,
        log: bunLog,
        environment: process.env,
        memory,
        stop: reported,
        early: earlyRead,
      });
      const text = markdown(report);
      writeFileSync(join(out, "report.json"), `${JSON.stringify(report, null, 2)}\n`);
      writeFileSync(join(out, "report.md"), text);
      return { report, text };
    };
    let written = write(stop);
    const turn = Promise.withResolvers<void>();
    setImmediate(turn.resolve);
    await turn.promise;
    if (stop === null && held.stop !== null) {
      stop = held.stop;
      written = write(stop);
    }
    const { report, text } = written;
    if (stop === null && report.exitCode === 0) rmSync(progressPath, { force: true });
    const stepSummary = process.env.GITHUB_STEP_SUMMARY;
    if (stepSummary !== undefined && stepSummary !== "") appendFileSync(stepSummary, text);
    if (process.env.GITHUB_ACTIONS === "true") {
      for (const line of annotations(report)) console.log(line);
    }
    console.log(
      `${failuresText(report)} Wall time ${report.wallSeconds.toFixed(1)} s. ` +
        `The report: ${join(out, "report.md")}`
    );
    return report.exitCode;
  } finally {
    process.off("SIGTERM", onStop);
    process.off("SIGINT", onStop);
  }
}

async function main(): Promise<number> {
  const parsed = parseArguments(process.argv.slice(2));
  if ("problem" in parsed) return refuse(parsed.problem);
  return runLane(parsed.options);
}

if (import.meta.main) process.exit(await main());
