// The pod store: verified bases shared by every checkout in the pod, one directory per generation, under a lock per
// repository, keeping the newest 2 bases of each repository.
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export const KEEP = 2;

// /legion/scratch/data/codegraph-shared where a Legion pod's data volume exists, else /work/.codegraph-shared, else
// $XDG_CACHE_HOME/codegraph-shared. CODEGRAPH_BASES_STORE names another (tests).
export function storeRoot(env = process.env) {
  if (env.CODEGRAPH_BASES_STORE) return env.CODEGRAPH_BASES_STORE;
  if (isDir("/legion/scratch/data")) return "/legion/scratch/data/codegraph-shared";
  if (isDir("/work")) return "/work/.codegraph-shared";
  const cache = env.XDG_CACHE_HOME || path.join(env.HOME || os.homedir(), ".cache");
  return path.join(cache, "codegraph-shared");
}

function isDir(dir) {
  try {
    return fs.statSync(dir).isDirectory();
  } catch {
    return false;
  }
}

// <root>/<engine hash>/<host>/<owner>/<name>/<repository ID>
export function repositoryDir(root, engineHash, repo, repositoryId) {
  return path.join(root, engineHash, ...repo.split("/"), String(repositoryId));
}

export function basesDir(repoDir) {
  return path.join(repoDir, "bases");
}

// Runs fn while this process holds an exclusive flock(2) on lockPath, taken with flock(1) in a child that holds it
// until fn ends (or this process dies, which closes the child's input).
export async function withLock(lockPath, fn, { waitSeconds = 900 } = {}) {
  fs.mkdirSync(path.dirname(lockPath), { recursive: true });
  const child = spawn(
    "flock",
    ["-w", String(waitSeconds), lockPath, "sh", "-c", "echo locked; exec cat > /dev/null"],
    {
      stdio: ["pipe", "pipe", "inherit"],
    }
  );
  const exited = new Promise((resolve) => child.on("close", (code) => resolve(code)));
  const locked = await new Promise((resolve, reject) => {
    let out = "";
    child.stdout.on("data", (chunk) => {
      out += chunk;
      if (out.includes("locked\n")) resolve(true);
    });
    child.on("error", reject);
    child.on("close", (code) => resolve(code === null ? false : out.includes("locked\n")));
  });
  if (!locked) throw new Error(`could not lock ${lockPath} within ${waitSeconds}s`);
  try {
    return await fn();
  } finally {
    child.stdin.end();
    await exited;
  }
}

// The bases in the store of one repository, as { generation, dir, db, entry, bucket } with the index entry each was
// verified against.
export function storedBases(repoDir) {
  const dir = basesDir(repoDir);
  let names;
  try {
    names = fs.readdirSync(dir);
  } catch {
    return [];
  }
  const bases = [];
  for (const generation of names) {
    if (generation.startsWith(".")) continue;
    const base = path.join(dir, generation);
    try {
      const record = JSON.parse(fs.readFileSync(path.join(base, "entry.json"), "utf8"));
      if (!fs.statSync(path.join(base, "codegraph.db")).isFile()) continue;
      bases.push({
        generation,
        dir: base,
        db: path.join(base, "codegraph.db"),
        entry: record.entry,
        bucket: record.bucket,
      });
    } catch {}
  }
  return bases;
}

// Deletes all but the newest keep bases (by run sequence, then creation), never one in protect; and any staging
// directory left by a process that died.
export function retainNewest(repoDir, { keep = KEEP, protect = [] } = {}) {
  const dir = basesDir(repoDir);
  const bases = storedBases(repoDir).sort(
    (a, b) =>
      (b.entry.runSequence ?? 0) - (a.entry.runSequence ?? 0) ||
      Date.parse(b.entry.created) - Date.parse(a.entry.created)
  );
  const kept = new Set(bases.slice(0, keep).map((b) => b.generation));
  for (const g of protect) kept.add(g);
  const removed = [];
  for (const base of bases) {
    if (kept.has(base.generation)) continue;
    removeTree(base.dir);
    removed.push(base.generation);
  }
  try {
    for (const name of fs.readdirSync(dir))
      if (name.startsWith(".staging-")) removeTree(path.join(dir, name));
  } catch {}
  return removed;
}

// Deletes a base or staging directory, whose database is read-only.
export function removeTree(dir) {
  try {
    for (const name of fs.readdirSync(dir)) {
      const entry = path.join(dir, name);
      if (fs.lstatSync(entry).isFile()) fs.chmodSync(entry, 0o600);
    }
  } catch {}
  fs.rmSync(dir, { recursive: true, force: true });
}

export function freeBytes(dir) {
  let probe = dir;
  while (!fs.existsSync(probe)) probe = path.dirname(probe);
  const stats = fs.statfsSync(probe);
  return Number(stats.bavail) * Number(stats.bsize);
}
