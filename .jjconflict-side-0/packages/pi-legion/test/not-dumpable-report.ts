// The Bun process test/not-dumpable-preload.test.ts starts with preload/not-dumpable.ts named in
// its BUN_OPTIONS: it prints one JSON line of what it reads of itself once the preload has run, of
// what the children it starts are handed, and of what its Bun child reads of itself. That child is
// this file again (`--grandchild`, the test's grandchild), started with Bun.spawn and no `env`,
// which hands it Bun's startup copy of the environment, as one of Oh My Pi's spawns hands a Bun
// child: it runs the preload too, and its parent is not the pid the preload is told is the agent's
// parent. Each process reads the C environment through getenv(3), because process.env is Bun's own
// copy of it, and what it was started with from /proc/self/environ, which neither changes.
import { CString, dlopen, FFIType } from "bun:ffi";
import { spawnSync } from "node:child_process";
import { readdirSync, readFileSync, statSync } from "node:fs";

/** The two names the preload removes, each as one reader found it: null where it is unset. */
interface PreloadNames {
  readonly BUN_OPTIONS: string | null;
  readonly LEGION_NOT_DUMPABLE_PARENT: string | null;
}

/** A child's exit status and what it printed: both names as it was handed them. */
interface EchoChild {
  readonly status: number | null;
  readonly out: string;
}

/** What one process reads of itself once the preload has run. */
export interface ProcessReading {
  readonly pid: number;
  readonly ppid: number;
  readonly uid: number;
  /** prctl(PR_GET_DUMPABLE). */
  readonly dumpable: number;
  /** The owners of /proc/self/status, which turns root's in a process that is not dumpable, and
   *  of /proc/<pid>, which stays the process's own. */
  readonly statusOwner: number;
  readonly procOwner: number;
  /** What the process was started with, from its /proc/self/environ; null where it may not open
   *  that file, as a process that is not dumpable may not: the file turns root's, mode 0400. */
  readonly handed: PreloadNames | null;
  readonly processEnv: PreloadNames;
  readonly cEnv: PreloadNames;
}

export interface NotDumpableReport extends ProcessReading {
  readonly children: {
    readonly nodeChildProcess: EchoChild;
    readonly bunSpawnProcessEnv: EchoChild;
    /** The exit status of a child started and waited for. */
    readonly waited: number;
  };
  /** What a Bun child started with Bun.spawn and no `env` reads of itself. */
  readonly grandchild: ProcessReading;
  /** What the process reads of its own /proc files: lines of status and maps, entries of fd. */
  readonly own: { readonly statusLines: number; readonly fds: number; readonly mapsLines: number };
}

const libc = dlopen("libc.so.6", {
  prctl: {
    args: [FFIType.i32, FFIType.u64, FFIType.u64, FFIType.u64, FFIType.u64],
    returns: FFIType.i32,
  },
  getenv: { args: [FFIType.ptr], returns: FFIType.ptr },
}).symbols;

function names(read: (name: string) => string | undefined): PreloadNames {
  return {
    BUN_OPTIONS: read("BUN_OPTIONS") ?? null,
    LEGION_NOT_DUMPABLE_PARENT: read("LEGION_NOT_DUMPABLE_PARENT") ?? null,
  };
}

/** What this process was started with: its /proc/self/environ, which no change to the environment
 *  reaches; null where the open is refused. */
function startedWith(): PreloadNames | null {
  let text: string;
  try {
    text = readFileSync("/proc/self/environ", "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "EACCES") return null;
    throw error;
  }
  const started = new Map(
    text
      .split("\0")
      .map((entry) => [entry.slice(0, entry.indexOf("=")), entry.slice(entry.indexOf("=") + 1)])
  );
  return names((name) => started.get(name));
}

const reading: ProcessReading = {
  pid: process.pid,
  ppid: process.ppid,
  uid: process.getuid?.() ?? -1,
  dumpable: libc.prctl(3, 0, 0, 0, 0),
  statusOwner: statSync("/proc/self/status").uid,
  procOwner: statSync(`/proc/${process.pid}`).uid,
  handed: startedWith(),
  processEnv: names((name) => process.env[name]),
  cEnv: names((name) => {
    const value = libc.getenv(Buffer.from(`${name}\0`));
    return value === null ? undefined : new CString(value).toString();
  }),
};

if (process.argv[2] === "--grandchild") {
  console.log(JSON.stringify(reading));
} else {
  /** A child that prints both names as it was handed them: the shell command the test passes as
   *  the first argument. */
  const printNames = process.argv[2];
  if (printNames === undefined) throw new Error("usage: not-dumpable-report.ts <shell command>");
  const echo = ["sh", "-c", printNames];
  const viaNode = spawnSync(echo[0], echo.slice(1), { encoding: "utf8" });
  const viaProcessEnv = Bun.spawnSync(echo, { env: process.env });
  const grandchild = Bun.spawn([process.execPath, import.meta.path, "--grandchild"], {
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, err, exit] = await Promise.all([
    new Response(grandchild.stdout).text(),
    new Response(grandchild.stderr).text(),
    grandchild.exited,
  ]);
  if (exit !== 0) throw new Error(`the Bun grandchild exited ${exit}:\n${err}`);
  const report: NotDumpableReport = {
    ...reading,
    children: {
      nodeChildProcess: { status: viaNode.status, out: viaNode.stdout },
      bunSpawnProcessEnv: { status: viaProcessEnv.exitCode, out: viaProcessEnv.stdout.toString() },
      waited: await Bun.spawn(["sh", "-c", "exit 0"]).exited,
    },
    grandchild: JSON.parse(out) as ProcessReading,
    own: {
      statusLines: readFileSync("/proc/self/status", "utf8").split("\n").length,
      fds: readdirSync("/proc/self/fd").length,
      mapsLines: readFileSync("/proc/self/maps", "utf8").split("\n").length,
    },
  };
  console.log(JSON.stringify(report));
}
