import { execFile } from "node:child_process";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { isAbsolute, join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { sql } from "./psql";

const execFileAsync = promisify(execFile);

export const diskStallVariable = "DISPATCH_E2E_PG_STALL_DIR";

// Names a built copy of fsync-stall.c, the Bazel target `:fsync-stall.so`. Without it the
// harness compiles the library with cc.
const stallLibraryVariable = "DISPATCH_E2E_PG_STALL_LIBRARY";

const library = "fsync-stall.so";
const source = fileURLToPath(new URL("./fsync-stall.c", import.meta.url));

export function diskStallDir(env: NodeJS.ProcessEnv = process.env): string | undefined {
  const dir = (env[diskStallVariable] ?? "").trim();
  if (dir === "") return undefined;
  if (!isAbsolute(dir)) {
    throw new Error(
      `${diskStallVariable}=${JSON.stringify(dir)} is not an absolute path. The run's Postgres is ` +
        "given the same path, and a container would resolve a relative one against its own."
    );
  }
  if (/[\s:]/u.test(dir)) {
    throw new Error(
      `${diskStallVariable}=${JSON.stringify(dir)} holds whitespace (a space, a tab, a newline or ` +
        "any other) or a colon, and none is allowed. The run's Postgres preloads the library " +
        "under it through LD_PRELOAD, which the loader splits on a space and a colon, and its " +
        "memory map escapes a newline, so the run could not load the library or tell that it had."
    );
  }
  return dir;
}

export function stallEnvironment(dir: string) {
  return { LD_PRELOAD: join(dir, library), PG_STALL_FILE: join(dir, "stalled") };
}

export async function buildStallLibrary(dir: string): Promise<void> {
  const others = existsSync(dir)
    ? readdirSync(dir).filter((name) => name !== library && name !== "stalled")
    : [];
  if (others.length > 0) {
    throw new Error(
      `The Dispatch e2e harness cannot start: ${diskStallVariable}=${dir} holds ` +
        `${others.slice(0, 3).join(", ")}${others.length > 3 ? ", ..." : ""}. Name a directory ` +
        "that is empty or does not exist yet: the harness makes it readable by every user (0755) " +
        "and mounts the whole of it into a container."
    );
  }
  mkdirSync(dir, { recursive: true });
  chmodSync(dir, 0o755);
  rmSync(stallEnvironment(dir).PG_STALL_FILE, { force: true });
  const built = join(dir, library);
  const prebuilt = (process.env[stallLibraryVariable] ?? "").trim();
  if (prebuilt !== "" && sameFile(prebuilt, built)) {
    chmodSync(built, 0o755);
    return;
  }
  rmSync(built, { force: true });
  if (prebuilt !== "") {
    try {
      copyFileSync(prebuilt, built);
    } catch (error) {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${diskStallVariable} is set, and copying ` +
          `${stallLibraryVariable}=${prebuilt} to ${built} failed: ` +
          `${error instanceof Error ? error.message : String(error)}`
      );
    }
  } else {
    try {
      await execFileAsync(process.env.CC || "cc", ["-shared", "-fPIC", "-O2", "-o", built, source]);
    } catch (error) {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${diskStallVariable} is set, and building ${source} ` +
          `into ${built} with cc failed: ${error instanceof Error ? error.message : String(error)}`
      );
    }
  }
  chmodSync(built, 0o755);
}

function sameFile(a: string, b: string): boolean {
  try {
    const [first, second] = [statSync(a), statSync(b)];
    return first.dev === second.dev && first.ino === second.ino;
  } catch {
    return false;
  }
}

const probeStatus = "fsync-stall-probe.rc";

const flushProgram = {
  fdatasync: "sync --data /dev/null",
  fsync: "sync /dev/null",
} as const;

async function serverFlushProbe(call: keyof typeof flushProgram): Promise<string> {
  await sql(
    `COPY (SELECT 1 WHERE false) TO PROGRAM 'timeout 1 ${flushProgram[call]} 2>/dev/null; ` +
      `echo $? > ${probeStatus}'`
  );
  return sql(`SELECT trim(pg_read_file('${probeStatus}'))`);
}

export async function stallServer(dir: string): Promise<string[]> {
  const preloaded = stallEnvironment(dir).LD_PRELOAD;
  const missing: string[] = [];
  const flush = await sql("SELECT current_setting('wal_sync_method')");
  if (flush !== "fsync" && flush !== "fdatasync") {
    missing.push(`its WAL flush is wal_sync_method=${flush}, not fsync or fdatasync`);
  }
  const call = flush === "fdatasync" ? "fdatasync" : "fsync";
  const before = await serverFlushProbe(call);
  if (before === "124") {
    missing.push(`an ${call} made in its environment was still waiting after 1 s before the stall`);
  }
  writeFileSync(stallEnvironment(dir).PG_STALL_FILE, "");
  const during = await serverFlushProbe(call);
  if (during !== "124") {
    missing.push(
      `an ${call} made in its environment ended with status ${during} during the stall, rather ` +
        `than waiting out the probe's 1 s: it does not wait on ${stallEnvironment(dir).PG_STALL_FILE}`
    );
  }
  const loaded = await sql(
    `SELECT position(' ${preloaded.replaceAll("'", "''")}' || chr(10) in pg_read_file('/proc/self/maps')) > 0`
  );
  if (loaded !== "t") {
    missing.push(
      `its processes have not loaded ${preloaded}, or it was replaced since they started`
    );
  }
  return missing;
}

export function endStall(dir: string): void {
  rmSync(stallEnvironment(dir).PG_STALL_FILE, { force: true });
}
