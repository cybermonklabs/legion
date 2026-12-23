import { existsSync, readdirSync, readFileSync } from "node:fs";
import { readdir } from "node:fs/promises";
import { relative } from "node:path";
import { fileURLToPath } from "node:url";
import type { Subprocess } from "bun";

export const bounds = Object.freeze({
  short: 60_000,
  listing: 360_000,
  generation: 390_000,
  edgeRun: 540_000,
  tailnetLeg: 540_000,
  stuckOnPurpose: 5_000,
});

export type BoundName = keyof typeof bounds;

const rowHeadroom = 30_000;

interface AtOnce {
  readonly atOnce: readonly BoundName[];
}

export function rowLimit(...waits: readonly (BoundName | AtOnce)[]): number {
  const spent = waits.map((wait) =>
    typeof wait === "string"
      ? bounds[wait]
      : wait.atOnce.reduce((largest, name) => Math.max(largest, bounds[name]), 0)
  );
  return spent.reduce((total, ms) => total + ms, 0) + rowHeadroom;
}

export const pastDeadline = Symbol("past the deadline");

export async function beforeDeadline<T>(
  answer: T | Promise<T>,
  deadline: number
): Promise<T | typeof pastDeadline> {
  const timeUp = Promise.withResolvers<typeof pastDeadline>();
  const timer = setTimeout(
    () => timeUp.resolve(pastDeadline),
    Math.max(0, deadline - performance.now())
  );
  try {
    return await Promise.race([answer, timeUp.promise]);
  } finally {
    clearTimeout(timer);
  }
}

export async function whether(
  holds: () => boolean | Promise<boolean>,
  ended: () => boolean = () => false
): Promise<boolean> {
  const deadline = performance.now() + bounds.short;
  for (;;) {
    const answer = await beforeDeadline(holds(), deadline);
    if (answer === pastDeadline) return false;
    if (answer) return true;
    if (ended() || performance.now() > deadline) return false;
    await Bun.sleep(25);
  }
}

export async function eventually(
  what: string,
  holds: () => boolean | Promise<boolean>
): Promise<void> {
  if (!(await whether(holds))) {
    throw new Error(`waited the short bound of ${bounds.short} ms for ${what}, and it never came`);
  }
}

export function watch(waiting: Promise<unknown>): () => boolean {
  let settled = false;
  const done = () => {
    settled = true;
  };
  waiting.then(done, done);
  return () => settled;
}

const marker = "bounded child:";

const tokensVariable = "DISPATCH_E2E_BOUNDED_TOKENS";

const procfs = existsSync("/proc/self/stat");

interface Listed {
  readonly pid: number;
  readonly ppid: number;
  readonly tokens: readonly string[];
  readonly start: number;
  readonly unknown: boolean;
}

const kernelThread = 0x00200000;

function statFields(stat: string): string[] {
  return stat.slice(stat.lastIndexOf(")") + 2).split(" ");
}

type ProcFile = "cgroup" | "comm" | "environ" | "stat";

function procText(pid: number | string, file: ProcFile): string | undefined {
  try {
    return readFileSync(`/proc/${pid}/${file}`, "utf8");
  } catch {
    return undefined;
  }
}

async function procTextYielding(pid: number | string, file: ProcFile): Promise<string | undefined> {
  try {
    return await Bun.file(`/proc/${pid}/${file}`).text();
  } catch {
    return undefined;
  }
}

function listedOf(
  pid: number,
  stat: string | undefined,
  environ: string | undefined
): Listed | undefined {
  if (stat === undefined) return undefined;
  const fields = statFields(stat);
  const prefix = `${tokensVariable}=`;
  const line = environ?.split("\0").find((variable) => variable.startsWith(prefix));
  return {
    pid,
    ppid: Number(fields[1]),
    start: Number(fields[19]),
    tokens: line === undefined ? [] : line.slice(prefix.length).split(" "),
    unknown: environ === "" && fields[0] !== "Z" && (Number(fields[6]) & kernelThread) === 0,
  };
}

const ownCgroup = procfs ? procText("self", "cgroup") : undefined;

function ownUnknown(listed: Listed, cgroup: string | undefined): Listed {
  if (ownCgroup === undefined || cgroup === ownCgroup) return listed;
  return { ...listed, unknown: false };
}

function* entryReads(entry: string): Generator<ProcFile, Listed | undefined, string | undefined> {
  if (!/^\d+$/.test(entry)) return undefined;
  const stat = yield "stat";
  const environ = stat === undefined ? undefined : yield "environ";
  const listed = listedOf(Number(entry), stat, environ);
  if (listed?.unknown !== true) return listed;
  return ownUnknown(listed, yield "cgroup");
}

function listedAt(entry: string): Listed | undefined {
  const reads = entryReads(entry);
  let step = reads.next();
  while (step.done !== true) step = reads.next(procText(entry, step.value));
  return step.value;
}

async function listedAtYielding(entry: string): Promise<Listed | undefined> {
  const reads = entryReads(entry);
  let step = reads.next();
  while (step.done !== true) step = reads.next(await procTextYielding(entry, step.value));
  return step.value;
}

function processTable(): Listed[] | undefined {
  if (procfs) {
    const table: Listed[] = [];
    for (const entry of new Set(readdirSync("/proc"))) {
      const listed = listedAt(entry);
      if (listed !== undefined) table.push(listed);
    }
    return table;
  }
  const ps = Bun.spawnSync(["ps", "-A", "-o", "pid=,ppid="], { stderr: "ignore" });
  if (!ps.success) return undefined;
  return ps.stdout
    .toString()
    .split("\n")
    .map((line) => line.trim().split(/\s+/).map(Number))
    .filter(([pid, ppid]) => Number.isInteger(pid) && Number.isInteger(ppid))
    .map(([pid, ppid]) => ({
      pid: pid as number,
      ppid: ppid as number,
      start: 0,
      tokens: [],
      unknown: false,
    }));
}

const entriesAtOnce = 16;

async function processTableYielding(): Promise<Listed[] | undefined> {
  if (!procfs) return processTable();
  const entries = [...new Set(await readdir("/proc"))];
  const listed: (Listed | undefined)[] = [];
  let next = 0;
  await Promise.all(
    Array.from({ length: entriesAtOnce }, async () => {
      for (let at = next++; at < entries.length; at = next++) {
        listed[at] = await listedAtYielding(entries[at] as string);
      }
    })
  );
  return listed.filter((one): one is Listed => one !== undefined);
}

function treeOf(table: readonly Listed[], token: string, root: number | undefined): Set<number> {
  const children = new Map<number, number[]>();
  for (const { pid, ppid } of table) {
    const siblings = children.get(ppid);
    if (siblings === undefined) children.set(ppid, [pid]);
    else siblings.push(pid);
  }
  const found = new Set<number>();
  const seeds = table.filter(({ tokens }) => tokens.includes(token)).map(({ pid }) => pid);
  if (root !== undefined) seeds.push(root);
  while (seeds.length > 0) {
    const pid = seeds.pop() as number;
    if (found.has(pid)) continue;
    found.add(pid);
    seeds.push(...(children.get(pid) ?? []));
  }
  found.delete(process.pid);
  return found;
}

function runningAtBound(run: Running, table: readonly Listed[] | undefined): string {
  if (table === undefined) return "the process table did not answer before the child was killed";
  const alive = run.child.exitCode === null && run.child.signalCode === null;
  const pids = treeOf(table, run.token, alive ? run.child.pid : undefined);
  const processes = table
    .filter(({ pid }) => pids.has(pid))
    .sort((one, other) => one.pid - other.pid);
  if (processes.length === 0) {
    return "the process table listed no process of the child when its bound passed";
  }
  const count = `${processes.length} ${processes.length === 1 ? "process" : "processes"}`;
  return [
    `it had ${count} still running when its bound passed:`,
    ...processes.map(({ pid, ppid }) => {
      const comm = procfs ? procText(pid, "comm") : undefined;
      const name = comm === undefined ? "unreadable" : masked(oneLine(comm.trim()));
      return `  pid=${pid} ppid=${ppid} name=${JSON.stringify(name)}`;
    }),
  ].join("\n");
}

const maxReads = 100;

const execPause = 5;

interface Running {
  readonly child: Pick<Subprocess, "exitCode" | "kill" | "pid" | "signalCode">;
  readonly start: number;
  readonly token: string;
}

interface YieldingCollaborators {
  readonly observe?: (table: readonly Listed[] | undefined) => void;
}

function* killSteps({
  child,
  start,
  token,
}: Running): Generator<"read" | "pause", void, readonly Listed[] | undefined> {
  const alive = child.exitCode === null && child.signalCode === null;
  if (!alive && !procfs) return;
  const killed = new Set<number>(alive ? [child.pid] : []);
  for (let reads = 0; reads < maxReads; reads++) {
    const root = alive && reads === 0 ? child.pid : undefined;
    const table = (yield "read") ?? [];
    const found = treeOf(table, token, root);
    if (root !== undefined) child.kill("SIGKILL");
    const fresh = [...found].filter((pid) => !killed.has(pid));
    for (const pid of fresh) {
      try {
        process.kill(pid, "SIGKILL");
      } catch {}
      killed.add(pid);
    }
    if (!procfs) break;
    if (fresh.length > 0) continue;
    const pending = table.some(
      (listed) => listed.unknown && listed.start >= start && !killed.has(listed.pid)
    );
    if (!pending) break;
    yield "pause";
  }
}

function stopTree(run: Running): void {
  const steps = killSteps(run);
  let step = steps.next();
  while (step.done !== true) {
    if (step.value === "read") {
      step = steps.next(processTable());
    } else {
      Bun.sleepSync(execPause);
      step = steps.next();
    }
  }
}

async function stopTreeYielding(
  run: Running,
  { observe }: YieldingCollaborators = {}
): Promise<void> {
  const steps = killSteps(run);
  let step = steps.next();
  while (step.done !== true) {
    if (step.value === "read") {
      const table = await processTableYielding();
      observe?.(table);
      step = steps.next(table);
    } else {
      await Bun.sleep(execPause);
      step = steps.next();
    }
  }
}

const running = new Set<Running>();

const stopAll = (): void => {
  for (const run of running) stopTree(run);
  running.clear();
};
process.once("exit", stopAll);
for (const name of ["SIGINT", "SIGTERM"] as const) {
  process.once(name, () => {
    stopAll();
    if (process.listenerCount(name) === 0) process.kill(process.pid, name);
  });
}

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

interface Child {
  readonly argv: readonly string[];
  readonly env?: Readonly<Record<string, string | undefined>>;
  readonly from: string;
}

const environmentFloor = new Set(["HOME", "PATH", "TMPDIR"]);

const runTellingVariables: ReadonlySet<string> = new Set([
  "DISPATCH_E2E_CASE",
  "DISPATCH_E2E_PROCESSES",
  "DISPATCH_E2E_SERVER_BIN",
  "DISPATCH_E2E_SIGNIN",
  "TEST_PARALLEL_INDEX",
]);

function oneLine(text: string): string {
  return text.replaceAll("\r", "\\r").replaceAll("\n", "\\n");
}

const urlPassword = /([a-z][a-z0-9+.-]*:\/\/[^\s:/?#@"'\\]*):[^\s"'\\]*@/gi;

const secretKeys = [
  "password",
  "sslpassword",
  "oauth_client_secret",
  "scram_client_key",
  "scram_server_key",
];

const passwordKey = secretKeys
  .map((key) =>
    [...key]
      .map((character) => {
        const [lower, upper] = [character, character.toUpperCase()].map((each) =>
          each.charCodeAt(0).toString(16)
        );
        return lower === upper
          ? `(?:${character}|%${lower})`
          : `(?:${character}|%${lower}|%${upper})`;
      })
      .join("")
  )
  .join("|");

const passwordParameter = new RegExp(
  String.raw`(?:(?<![\w%])|(?<=(?:^|[\s"'\\])-[a-z0-9]+))` +
    String.raw`(pgpassword=|(?:${passwordKey})\s*=\s*)` +
    String.raw`(?:'(?:[^'\\]|\\[\s\S])+'?|[^\s&"'\\]+)`,
  "gi"
);

export function masked(text: string): string {
  return text.replace(urlPassword, "$1:***@").replace(passwordParameter, "$1***");
}

export function named({ argv, env, from }: Child): string {
  const chosen =
    env === undefined
      ? "this process's environment"
      : Object.entries(env)
          .filter(([name]) => !environmentFloor.has(name))
          .sort(([one], [other]) => one.localeCompare(other))
          .map(([name, value]) => {
            if (value === undefined) return `${name}=`;
            if (!runTellingVariables.has(name)) return name;
            const shown = masked(value);
            return `${name}=${shown === "" || /[\s"]/.test(shown) ? JSON.stringify(shown) : shown}`;
          })
          .join(" ") || "no variable of its own";
  const command = argv.map((word) => oneLine(masked(word))).join(" ");
  return `${relative(dispatchPackage, fileURLToPath(from))} | ${command} | ${chosen}`;
}

interface BoundedRun {
  readonly code: number;
  readonly endedAt: number;
  readonly named: string;
  readonly stderr: string;
  readonly stdout: string;
}

interface BoundedOptions extends Child {
  readonly bound: BoundName;
  readonly cwd?: string;
  readonly relaysLines?: boolean;
}

const pipeGrace = 2_000;

const tailLines = 200;

function wroteTo(pipe: "stderr" | "stdout", text: string): string {
  const lines = text.split("\n");
  if (lines.at(-1) === "") lines.pop();
  if (lines.length === 0) return `it wrote nothing to its ${pipe}`;
  const shown = lines.slice(-tailLines);
  const count = `${lines.length} ${lines.length === 1 ? "line" : "lines"}`;
  const heading =
    shown.length === lines.length
      ? `it wrote ${count} to its ${pipe}:`
      : `it wrote ${count} to its ${pipe}, the last ${tailLines} of them here:`;
  return [heading, ...shown.map((line) => `  ${masked(line)}`)].join("\n");
}

async function drain(
  reader: ReadableStreamDefaultReader<Uint8Array>,
  chunks: string[]
): Promise<void> {
  const decoder = new TextDecoder();
  for (let read = await reader.read(); !read.done; read = await reader.read()) {
    chunks.push(decoder.decode(read.value, { stream: true }));
  }
  chunks.push(decoder.decode());
}

export async function runBounded(options: BoundedOptions): Promise<BoundedRun> {
  const { argv, bound, cwd, env, from, relaysLines = false } = options;
  const started = performance.now();
  const token = crypto.randomUUID();
  const ancestors = process.env[tokensVariable];
  const child = Bun.spawn([...argv], {
    cwd,
    env: {
      ...(env ?? process.env),
      [tokensVariable]: ancestors === undefined ? token : `${ancestors} ${token}`,
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  const stat = procfs ? procText(child.pid, "stat") : undefined;
  const start = stat === undefined ? 0 : Number(statFields(stat)[19] ?? 0);
  const run: Running = { child, start, token };
  running.add(run);
  const stdoutReader = child.stdout.getReader();
  const stderrReader = child.stderr.getReader();
  const stdoutChunks: string[] = [];
  const stderrChunks: string[] = [];
  const whole = Promise.all([
    child.exited,
    drain(stdoutReader, stdoutChunks),
    drain(stderrReader, stderrChunks),
  ]);
  let stuck = false;
  let stuckProcesses = "";
  let endedAt = Number.NaN;
  try {
    const settled = await beforeDeadline(whole, performance.now() + bounds[bound]);
    endedAt = Date.now();
    if (settled === pastDeadline) {
      stuck = true;
      await stopTreeYielding(run, {
        observe: (table) => {
          if (stuckProcesses === "") stuckProcesses = runningAtBound(run, table);
        },
      });
      if ((await beforeDeadline(whole, performance.now() + pipeGrace)) === pastDeadline) {
        stdoutReader.cancel().catch(() => {});
        stderrReader.cancel().catch(() => {});
      }
    }
  } finally {
    if (!stuck) await stopTreeYielding(run);
    running.delete(run);
  }
  const ms = Math.round(performance.now() - started);
  const name = named({ argv, env, from });
  const stdout = stdoutChunks.join("");
  const stderr = stderrChunks.join("");
  if (relaysLines) {
    for (const line of stderr.split("\n")) {
      if (line.startsWith(marker)) process.stderr.write(`${line}\n`);
    }
  }
  const ended =
    (stuck ? " | bound passed" : "") +
    (child.signalCode !== null
      ? ` | killed by ${child.signalCode}`
      : child.exitCode === null
        ? " | still running after SIGKILL"
        : child.exitCode === 0
          ? ""
          : ` | exit ${child.exitCode}`);
  process.stderr.write(`${marker} ${name} | ${ms} ms${ended}\n`);
  if (stuck) {
    throw new Error(
      `the bounded child ${name} did not end inside the ${bound} bound of ${bounds[bound]} ms: ` +
        `it and every process it started were killed after ${ms} ms\n` +
        `${stuckProcesses || "the process table was not read before the child was killed"}\n` +
        `${wroteTo("stdout", stdout)}\n${wroteTo("stderr", stderr)}`
    );
  }
  return { code: await child.exited, endedAt, named: name, stderr, stdout };
}
