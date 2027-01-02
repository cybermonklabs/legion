// Locks and holds of the pod store, on flock(2) through the flock(1) utility (Node has no flock). A lock or hold is a
// flock(1) child that holds the lock on its file for as long as its input stays open: until release() closes it, or
// until the process that took it dies, whose end of the pipe the kernel then closes. So a hold ends with its holder
// whatever kills it (SIGKILL, the memory guard killing its process group, an exit), and a paused holder keeps it.
//
// The store's rule: holds are taken and tested only under the repository's store lock, so a test (isHeld) and the
// deletion that follows it see no hold begin in between.
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

const HELD = 75;

// Takes a lock on file, shared or exclusive: waits at most waitSeconds, or not at all with wait false. Returns
// { release() } (release returns a promise), or null when the lock is held elsewhere and wait is false or the wait
// ran out. The file is created when missing.
export async function lockFile(file, { shared = false, wait = true, waitSeconds = 900 } = {}) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const args = [shared ? "-s" : "-x", "-E", String(HELD)];
  args.push(...(wait ? ["-w", String(waitSeconds)] : ["-n"]));
  args.push(file, "sh", "-c", "echo locked; exec cat > /dev/null");
  const child = spawn("flock", args, { stdio: ["pipe", "pipe", "ignore"] });
  const exited = new Promise((resolve) => child.on("close", (code) => resolve(code)));
  const locked = await new Promise((resolve, reject) => {
    let out = "";
    child.stdout.on("data", (chunk) => {
      out += chunk;
      if (out.includes("locked\n")) resolve(true);
    });
    child.on("error", reject);
    child.on("close", (code) => {
      if (out.includes("locked\n")) resolve(true);
      else if (code === HELD || code === 1) resolve(false);
      else reject(new Error(`flock ${file} exited ${code}`));
    });
  });
  if (!locked) return null;
  let released = null;
  return {
    release() {
      if (!released) {
        child.stdin.end();
        released = exited;
      }
      return released;
    },
  };
}

// Runs fn while this process holds the exclusive lock on file. A wait that runs out throws an error with the code
// lock-timeout.
export async function withLockFile(file, fn, { waitSeconds = 900 } = {}) {
  const lock = await lockFile(file, { waitSeconds });
  if (!lock)
    throw Object.assign(new Error(`could not lock ${file} within ${waitSeconds}s`), {
      code: "lock-timeout",
    });
  try {
    return await fn();
  } finally {
    await lock.release();
  }
}

// Whether some process holds a lock on file now: it takes and drops an exclusive lock without waiting. A missing file
// is held by nobody.
export function isHeld(file) {
  if (!fs.existsSync(file)) return false;
  const probe = spawnSync("flock", ["-n", "-x", "-E", String(HELD), file, "true"], {
    stdio: "ignore",
  });
  if (probe.status === 0) return false;
  if (probe.status === HELD) return true;
  throw new Error(`flock ${file} exited ${probe.status ?? probe.signal}`);
}

// /proc/<pid>/stat of a process: { state, pgrp, session, startTicks }, or null when there is no such process.
export function procStat(pid) {
  let text;
  try {
    text = fs.readFileSync(`/proc/${pid}/stat`, "utf8");
  } catch {
    return null;
  }
  // The command name (field 2) is in parentheses and may hold spaces; the fields after the last ")" are plain.
  const fields = text.slice(text.lastIndexOf(")") + 2).split(" ");
  return {
    state: fields[0],
    pgrp: Number(fields[2]),
    session: Number(fields[3]),
    startTicks: fields[19],
  };
}

// Whether the process pid runs (a zombie does not), and is the one that started at startTicks when given: a PID the
// kernel gave to another process after the first one ended does not count.
export function processAlive(pid, startTicks) {
  if (!Number.isSafeInteger(pid) || pid <= 0) return false;
  const stat = procStat(pid);
  if (!stat || stat.state === "Z" || stat.state === "X") return false;
  return startTicks === undefined || startTicks === null || stat.startTicks === String(startTicks);
}
