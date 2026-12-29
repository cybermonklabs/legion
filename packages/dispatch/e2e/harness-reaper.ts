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
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { type EndedChild, endedHow } from "@legion/test-fixtures/child-ending";

export interface Cleanup {
  readonly group?: number;
  readonly reapGroupAfterLeaderExit?: true;
  readonly awaits?: number;
  readonly start?: string;
  readonly needs?: string;
  readonly commands?: readonly (readonly string[])[];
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
  child?: ChildProcess | Bun.Subprocess<"pipe", "pipe", "inherit">;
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
  const argv = [reaperScript, list, String(process.pid)];
  const env = reaperEnvironment();
  const started = Promise.withResolvers<number>();
  const own: Reaper = { list, started: started.promise };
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
    own.child?.kill("SIGKILL");
  }, readyBoundMs);
  hangGuard.unref();
  let printed = "";
  const saw = (chunk: Uint8Array): boolean => {
    printed += Buffer.from(chunk).toString();
    if (ready || own.failed !== undefined || !printed.split("\n").includes(readyLine)) return false;
    ready = true;
    clearTimeout(hangGuard);
    started.resolve(own.child?.pid ?? 0);
    return true;
  };
  const ended = (child: EndedChild): void =>
    fail(
      `${endedHow(child)} ${ready ? "after it said it was ready" : "before it said it was ready"}`
    );
  const didNotStart = (error: unknown): void =>
    fail(`did not start: ${error instanceof Error ? error.message : String(error)}`);
  if (typeof Bun === "undefined") {
    const child = spawn("bun", argv, { detached: true, env, stdio: ["pipe", "pipe", "inherit"] });
    own.child = child;
    child.stdout.on("data", (chunk: Buffer) => {
      if (saw(chunk)) child.stdout.destroy();
    });
    child.once("exit", (exitCode, signalCode) => ended({ exitCode, signalCode }));
    child.once("error", didNotStart);
    child.unref();
    if ("unref" in child.stdin && typeof child.stdin.unref === "function") child.stdin.unref();
  } else {
    try {
      const child = Bun.spawn(["bun", ...argv], {
        detached: true,
        env,
        stdio: ["pipe", "pipe", "inherit"],
      });
      own.child = child;
      void child.exited.then(() => ended(child), didNotStart);
      const readReady = async () => {
        for await (const chunk of child.stdout) {
          if (saw(chunk)) break;
        }
      };
      void readReady().catch(didNotStart);
      child.unref();
      child.stdin.unref();
    } catch (error) {
      didNotStart(error);
    }
  }
  void started.promise.catch(() => {});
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

export function groupKey(pgid: number): string {
  return `process group ${pgid}`;
}

export function directoryKey(path: string): string {
  return `directory ${path}`;
}
