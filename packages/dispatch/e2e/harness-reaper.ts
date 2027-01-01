import { type ChildProcess, spawn } from "node:child_process";
import {
  existsSync,
  mkdtempSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join, relative, sep } from "node:path";
import { fileURLToPath } from "node:url";

export interface Cleanup {
  readonly group?: number;
  readonly reapGroupAfterLeaderExit?: true;
  readonly awaits?: number;
  readonly start?: string;
  readonly needs?: string;
  readonly commands?: readonly (readonly string[])[];
  // A path the commands read, such as the data directory `pg_ctl -D` stops. The harness leaves it
  // on disk while the entry is held (keptWithin); e2e/reaper.ts does not read it.
  readonly keeps?: string;
}

export interface ProcStat {
  readonly start: string;
  readonly ended: boolean;
}

export function procStat(pid: number): ProcStat | undefined {
  let stat: string;
  try {
    stat = readFileSync(`/proc/${pid}/stat`, "utf8");
  } catch {
    return undefined;
  }
  const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
  const start = fields[22 - 3];
  if (start === undefined || start === "") return undefined;
  return { ended: fields[0] === "Z" || fields[0] === "X", start };
}

export function startTimeOf(pid: number | undefined): string | undefined {
  return pid === undefined ? undefined : procStat(pid)?.start;
}

const held = new Map<string, Cleanup>();

const reaperScript = fileURLToPath(new URL("./reaper.ts", import.meta.url));

export const readyLine = "e2e/reaper.ts: ready";

const readyBoundMs = 60_000;

function reaperEnvironment(): Record<string, string> {
  const kept: Record<string, string> = {};
  for (const [name, value] of Object.entries(process.env)) {
    if (value === undefined) continue;
    if (name === "PATH" || name === "HOME" || name === "TMPDIR" || name.startsWith("DOCKER_")) {
      kept[name] = value;
    }
  }
  return kept;
}

interface Reaper {
  readonly child: ChildProcess;
  readonly list: string;
  readonly started: Promise<number>;
  failed?: Error;
}

let reaper: Reaper | undefined;

function writeList(list: string): void {
  const next = `${list}.next`;
  writeFileSync(next, JSON.stringify([...held]));
  renameSync(next, list);
}

function ensureReaper(base = tmpdir()): Reaper {
  if (reaper !== undefined) return reaper;
  const list = join(mkdtempSync(join(base, "dispatch-e2e-reaper-")), "list.json");
  writeList(list);
  const child = spawn("bun", [reaperScript, list, String(process.pid)], {
    detached: true,
    env: reaperEnvironment(),
    stdio: ["pipe", "pipe", "inherit"],
  });
  const started = Promise.withResolvers<number>();
  const own: Reaper = { child, list, started: started.promise };
  let ready = false;
  const fail = (why: string): void => {
    if (own.failed !== undefined) return;
    clearTimeout(hangGuard);
    const unguarded =
      `its reaper (bun ${reaperScript}) ${why}, so a run killed now would leave every server ` +
      "it started running.";
    own.failed = new Error(`The Dispatch e2e harness cannot start: ${unguarded}`);
    rmSync(dirname(list), { force: true, recursive: true });
    if (!ready) {
      started.reject(own.failed);
      return;
    }
    try {
      writeSync(2, `e2e/harness-reaper.ts: ${unguarded}\n`);
    } catch {}
  };
  const hangGuard = setTimeout(() => {
    fail(`said nothing within ${readyBoundMs / 1000} s`);
    child.kill("SIGKILL");
  }, readyBoundMs);
  hangGuard.unref();
  let printed = "";
  child.stdout?.on("data", (chunk: Buffer) => {
    printed += chunk.toString();
    if (ready || own.failed !== undefined || !printed.split("\n").includes(readyLine)) return;
    ready = true;
    clearTimeout(hangGuard);
    child.stdout?.destroy();
    started.resolve(child.pid ?? 0);
  });
  child.once("exit", (code, signal) =>
    fail(
      `exited ${code ?? signal} ${ready ? "after it said it was ready" : "before it said it was ready"}`
    )
  );
  child.once("error", (error) => fail(`did not start: ${error.message}`));
  started.promise.catch(() => {});
  child.unref();
  (child.stdin as { unref?: () => void } | null)?.unref?.();
  reaper = own;
  return own;
}

export function reaperStarted(base?: string): Promise<number> {
  return ensureReaper(base).started;
}

export function reapIfAbandoned(key: string, cleanup: Cleanup): void {
  const own = ensureReaper();
  if (own.failed !== undefined) throw own.failed;
  held.set(key, cleanup);
  writeList(own.list);
}

export function stopReaping(key: string): void {
  if (reaper === undefined || !held.delete(key)) return;
  if (reaper.failed === undefined && existsSync(dirname(reaper.list))) writeList(reaper.list);
}

// Gives the held entry `key` new commands. The entry keeps its place in the list, so the reaper
// still runs them after the commands of every entry registered after it (it runs the list in
// reverse). Does nothing when `key` is not held: a new entry would run before those.
export function replaceReaping(key: string, cleanup: Cleanup): void {
  if (reaper === undefined || !held.has(key)) return;
  held.set(key, cleanup);
  if (reaper.failed === undefined && existsSync(dirname(reaper.list))) writeList(reaper.list);
}

export function groupKey(pgid: number): string {
  return `process group ${pgid}`;
}

export function directoryKey(path: string): string {
  return `directory ${path}`;
}

// Each path at or below `path` that a held entry's commands still read, with that entry's key.
export function keptWithin(path: string): { readonly key: string; readonly path: string }[] {
  return [...held].flatMap(([key, { keeps }]) => {
    if (keeps === undefined) return [];
    const below = relative(path, keeps);
    const outside = below === ".." || below.startsWith(`..${sep}`) || isAbsolute(below);
    return outside ? [] : [{ key, path: keeps }];
  });
}
