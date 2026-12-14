/** Job: Playwright cannot share one listing among Bun's test workers, so this module shares
 * successful listings by content key within and across Bun processes. Each key has one producer.
 * A caller that finds a live owner waits for its entry, never starts another producer if that
 * owner fails, and never waits for a different key's entry.
 *
 * A producer first takes one of two run slots, which every process that shares this cache
 * shares, and the first producer of a run takes it alone. Bun runs `test:harness`'s preload in
 * each of its eight workers, so without a shared cap each worker's listings would run beside
 * every other's and beside the rows, each slower than its bound allows; the first runs alone so
 * it fills Playwright's transform cache before another process transforms the same files. A
 * bypassed or uncached listing takes no slot. */
import { createHash, randomUUID } from "node:crypto";
import {
  linkSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmdirSync,
  rmSync,
  type Stats,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import playwrightPackage from "@playwright/test/package.json";
import type { Listing } from "../configurations";
import {
  type BoundName,
  beforeDeadline,
  bounds,
  pastDeadline,
  pollUntil,
} from "./bounded-subprocess";

type InputGroup = {
  name: string;
  directories?: readonly string[];
  files?: readonly string[];
  extensions?: RegExp;
  exclude?: RegExp;
};

export const INPUT_GROUPS: readonly InputGroup[] = [
  {
    name: "e2e",
    directories: ["packages/dispatch/e2e"],
    extensions: /\.(ts|tsx|json|mjs)$/,
    exclude:
      /^packages\/dispatch\/e2e\/(?:__recordings__|__screenshots__|fonts|test-results)(?:\/|$)|^packages\/dispatch\/e2e\/__tests__\/[^/]+\.test\.ts$/,
  },
  {
    name: "web",
    directories: ["packages/dispatch/web/src"],
    extensions: /\.(ts|tsx|json)$/,
    exclude:
      /^packages\/dispatch\/web\/src\/__tests__\/fixtures\/timer-stacks(?:\/|$)|\.(?:test|spec)\.tsx?$/,
  },
  {
    name: "contracts",
    directories: ["packages/contracts/src", "packages/contracts/dist"],
    extensions: /\.(ts|js|json)$/,
  },
  {
    name: "workspacePackages",
    directories: [
      "packages/proof-editor/src",
      "packages/envoy-client/src",
      "packages/test-fixtures/src",
      "packages/cipher-client/src",
    ],
    extensions: /\.(ts|tsx|json)$/,
  },
  {
    name: "manifests",
    files: [
      "packages/dispatch/package.json",
      "packages/dispatch/bunfig.toml",
      "packages/dispatch/tsconfig.json",
      "bun.lock",
    ],
  },
];

type InputRoots = { repository: string };
const realRoots = { repository: fileURLToPath(new URL("../../../..", import.meta.url)) };
const defaultCacheDir = join(
  realRoots.repository,
  "packages/dispatch/node_modules/.cache/dispatch-listings"
);

function hasCode(error: unknown, code: string): boolean {
  return (error as NodeJS.ErrnoException).code === code;
}

function optional<T>(read: () => T): T | undefined {
  try {
    return read();
  } catch (error) {
    if (!hasCode(error, "ENOENT")) throw error;
  }
}

/** Hash paths and bytes, not metadata. Length frames the contents even when they include NULs. */
export function computeInputDigest(
  { repository }: InputRoots,
  groups: readonly InputGroup[] = INPUT_GROUPS
): string {
  const hash = createHash("sha256");
  for (const group of groups) {
    const files: string[] = [];
    const ancestors = new Set<string>();
    const visit = (path: string, actual: string) => {
      if (ancestors.has(actual))
        throw new Error(`listing cache input has a symlink cycle: ${path}`);
      ancestors.add(actual);
      for (const entry of readdirSync(actual, { withFileTypes: true })) {
        const relative = `${path}/${entry.name}`;
        if (entry.name === "node_modules" || group.exclude?.test(relative)) continue;
        const child = join(actual, entry.name);
        if (entry.isDirectory()) {
          visit(relative, child);
        } else if (entry.isSymbolicLink() && optional(() => statSync(child))?.isDirectory()) {
          visit(relative, realpathSync(child));
        } else if (group.extensions?.test(relative) && (entry.isFile() || entry.isSymbolicLink())) {
          files.push(relative);
        }
      }
      ancestors.delete(actual);
    };
    for (const directory of group.directories ?? []) {
      const actual = optional(() => realpathSync(join(repository, directory)));
      if (actual !== undefined) visit(directory, actual);
    }
    for (const file of group.files ?? []) {
      if (statSync(join(repository, file), { throwIfNoEntry: false }) !== undefined)
        files.push(file);
    }
    hash.update(JSON.stringify(group.name));
    for (const file of files.sort()) {
      // census: checks how source is written: reads each input file's bytes only to digest them into the listing cache key
      const contents = readFileSync(join(repository, file));
      hash.update(JSON.stringify([file, contents.length])).update(contents);
    }
  }
  return hash.digest("hex");
}

type ListingInputs = {
  configPath: string;
  cwd: string;
  extra: readonly string[];
  reporters: readonly string[];
  env: Readonly<Record<string, string>>;
};

export function listingKey(
  { configPath, cwd, extra, reporters, env }: ListingInputs,
  inputDigest: string
): string {
  return createHash("sha256")
    .update(
      JSON.stringify({
        configPath,
        cwd,
        extra,
        reporters,
        env: Object.keys(env)
          .sort()
          .map((name) => [name, env[name]]),
        playwright: playwrightPackage.version,
        bun: process.versions.bun,
        inputDigest,
      })
    )
    .digest("hex");
}

let realInputDigest: Promise<string> | undefined;
const flights = new Map<string, { promise: Promise<Listing>; complete: boolean }>();
const entryName = /^[a-f0-9]{64}\.json$/;
const retiredLockName = /^(?:[a-f0-9]{64}\.lock|run-slot\.\d+)\.[\d.]+\.stale$/;
const runMarkerName = /^run-first\.(\d+)(?:\.(\d+))?$/;
const sevenDaysMs = 7 * 24 * 60 * 60 * 1000;
const pidPublicationGraceMs = 2000;
const runSlots = 2;

export type CacheStatus = "made" | "hit" | "waited" | "bypassed";
export type CacheLog = (state: CacheStatus, elapsedMs: number) => void;

type CacheOptions = ListingInputs & {
  from: string;
  bound: BoundName;
  run: () => Promise<Listing>;
  cacheDir?: string;
  roots?: InputRoots;
  bypass?: boolean;
  waitBoundMs?: number;
  log?: CacheLog;
  name?: string;
};

function readEntry(path: string): Listing | undefined {
  // census: checks how source is written: reads no code but a cached listing entry, the JSON this module wrote
  const json = optional(() => readFileSync(path, "utf8"));
  return json === undefined ? undefined : (JSON.parse(json) as Listing);
}

function writeEntry(cacheDir: string, key: string, entry: string, result: Listing): void {
  const temp = join(cacheDir, `${key}.${process.pid}.${randomUUID()}.tmp`);
  try {
    writeFileSync(temp, JSON.stringify(result), { flag: "wx" });
    renameSync(temp, entry);
  } finally {
    rmSync(temp, { force: true });
  }
  const cutoff = Date.now() - sevenDaysMs;
  // Pruning is best-effort, including races with another writer pruning the same entries.
  let names: string[];
  try {
    names = readdirSync(cacheDir);
  } catch {
    return;
  }
  for (const name of names) {
    const run = runMarkerName.exec(name);
    const retired = retiredLockName.test(name);
    if (run === null && !retired && !entryName.test(name)) continue;
    const path = join(cacheDir, name);
    try {
      if (run !== null) {
        // A marker goes once its run has ended, so markers do not pile up across runs.
        const [, pid, start] = run;
        const live = start === undefined ? !pidIsDead(Number(pid)) : startOf(Number(pid)) === start;
        if (!live) rmSync(path, { force: true });
        continue;
      }
      const stat = statSync(path, { throwIfNoEntry: false });
      // The ctime of a retired lock starts at its rename, not when the old owner took it.
      if (stat !== undefined && (retired ? stat.ctimeMs : stat.mtimeMs) < cutoff) {
        rmSync(path, { force: true, recursive: retired });
      }
    } catch {
      // A pruning failure does not invalidate the result just committed.
    }
  }
}

function tryLock(path: string): boolean {
  try {
    mkdirSync(path);
  } catch (error) {
    if (hasCode(error, "EEXIST")) return false;
    throw error;
  }
  const temp = `${path}.${process.pid}.${randomUUID()}.tmp`;
  try {
    // Publish the whole PID at once. A process stopped mid-write leaves an empty lock directory,
    // not an empty PID file that would look initialized but could never name a dead owner.
    writeFileSync(temp, String(process.pid), { flag: "wx" });
    try {
      linkSync(temp, join(path, "pid"));
    } catch (error) {
      // A contender may have removed the empty directory after the initialization grace passed.
      if (hasCode(error, "ENOENT") || hasCode(error, "EEXIST")) return false;
      throw error;
    }
    return true;
  } finally {
    rmSync(temp, { force: true });
  }
}

function releaseLock(path: string): void {
  // Never expose a directory with its PID file half-removed to the stale-lock check.
  const released = `${path}.${process.pid}.${randomUUID()}.tmp`;
  renameSync(path, released);
  rmSync(released, { recursive: true, force: true });
}

function lockPid(path: string): number | undefined {
  const text = optional(() => readFileSync(join(path, "pid"), "utf8"));
  return text !== undefined && /^[1-9]\d*$/.test(text) ? Number(text) : undefined;
}

function pidIsDead(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return false;
  } catch (error) {
    if (hasCode(error, "ESRCH")) return true;
    if (hasCode(error, "EPERM")) return false;
    throw error;
  }
}

function sameLock(one: Stats, other: Stats | undefined): boolean {
  return (
    other !== undefined &&
    one.dev === other.dev &&
    one.ino === other.ino &&
    one.birthtimeMs === other.birthtimeMs
  );
}

function retireStaleLock(path: string, dir: Stats, pid: number | undefined): boolean {
  if (pid === undefined) {
    if (Date.now() - dir.mtimeMs <= pidPublicationGraceMs) return false;
    try {
      rmdirSync(path);
      return true;
    } catch (error) {
      if (hasCode(error, "ENOENT")) return true;
      if (hasCode(error, "ENOTEMPTY") || hasCode(error, "EEXIST")) return false;
      throw error;
    }
  }
  if (!pidIsDead(pid)) return false;
  if (!sameLock(dir, statSync(path, { throwIfNoEntry: false }))) return false;
  // Keep the retired, nonempty directory at a name unique to this generation. If two waiters
  // saw the same dead owner, only one rename can succeed; the second cannot move its successor.
  const retired = `${path}.${dir.dev}.${dir.ino}.${dir.birthtimeMs}.stale`;
  try {
    renameSync(path, retired);
    return true;
  } catch (error) {
    if (hasCode(error, "ENOENT")) return true;
    if (hasCode(error, "ENOTEMPTY") || hasCode(error, "EEXIST")) return false;
    throw error;
  }
}

/** When process `pid` started, in clock ticks since boot (proc(5) `stat` field 22), or
 *  undefined where it is gone or the system has no /proc. */
function startOf(pid: number): string | undefined {
  const stat = optional(() => readFileSync(`/proc/${pid}/stat`, "utf8"));
  return stat?.slice(stat.lastIndexOf(")") + 2).split(" ")[19];
}

// Bun's test workers are children of the one `bun test`, and with a single file that process runs
// the file itself, so the parent names the run; its start time tells it from an earlier process
// that had the same PID, whose marker this run must not read as its own.
const parentStart = startOf(process.ppid);
const runKey = parentStart === undefined ? `${process.ppid}` : `${process.ppid}.${parentStart}`;

/** The owner of `lock` to wait for, or none where it is absent or was stale and is retired. */
function liveOwner(lock: string): { lock: Stats; pid: number | undefined } | undefined {
  const held = statSync(lock, { throwIfNoEntry: false });
  if (held === undefined) return undefined;
  const pid = lockPid(lock);
  return retireStaleLock(lock, held, pid) ? undefined : { lock: held, pid };
}

/** Takes a run slot, waiting while each open one is held. The wait has no bound of its own: a
 *  holder keeps its slot for one listing, which its own bound ends, and a dead holder's slot is
 *  retired at the next look. */
async function takeRunSlot(cacheDir: string): Promise<string> {
  // The run's first successful listing writes this marker, which opens the second slot.
  const marker = join(cacheDir, `run-first.${runKey}`);
  let taken: string | undefined;
  await pollUntil(() => {
    const open = statSync(marker, { throwIfNoEntry: false }) === undefined ? 1 : runSlots;
    for (let index = 0; taken === undefined && index < open; index += 1) {
      const slot = join(cacheDir, `run-slot.${index}`);
      if (tryLock(slot) || (liveOwner(slot) === undefined && tryLock(slot))) taken = slot;
    }
    return taken !== undefined;
  }, 25);
  if (taken === undefined) throw new Error(`no run slot was taken in ${cacheDir}`);
  return taken;
}

function waitError(
  options: CacheOptions,
  path: string,
  pid: number | undefined,
  timedOut: boolean
): Error {
  const spec = options.name ?? [options.configPath, ...options.extra].join(" ");
  const problem = timedOut
    ? `waited ${options.waitBoundMs ?? bounds[options.bound]} ms for ${path}`
    : `found no entry from ${path}`;
  return new Error(
    `listing ${spec} from ${options.from} ${problem} (owner PID ${pid ?? "unknown"})`
  );
}

async function diskListing(
  options: CacheOptions,
  cacheDir: string,
  key: string,
  entry: string,
  status: (state: CacheStatus) => void
): Promise<Listing> {
  const lock = join(cacheDir, `${key}.lock`);
  const hit = readEntry(entry);
  if (hit !== undefined) return hit;
  mkdirSync(cacheDir, { recursive: true });
  // Reclaim only a lock already stale on arrival. After waiting, there is no second
  // subprocess budget: the owner must publish this entry or the waiter fails. A live owner holds
  // a run slot, so its waiters take none.
  let owner = liveOwner(lock);
  while (owner === undefined) {
    const slot = await takeRunSlot(cacheDir);
    try {
      if (tryLock(lock)) {
        try {
          // The previous owner may have committed between our read and mkdir.
          const hit = readEntry(entry);
          if (hit !== undefined) return hit;
          status("made");
          const result = await options.run();
          writeEntry(cacheDir, key, entry, result);
          writeFileSync(join(cacheDir, `run-first.${runKey}`), "");
          return result;
        } finally {
          releaseLock(lock);
        }
      }
    } finally {
      releaseLock(slot);
    }
    owner = liveOwner(lock);
  }
  status("waited");
  const ownerLock = owner.lock;
  let ownerPid = owner.pid;
  let answer: Listing | undefined;
  const ended = await pollUntil(
    () => {
      answer = readEntry(entry);
      if (answer !== undefined) return true;
      if (!sameLock(ownerLock, statSync(lock, { throwIfNoEntry: false }))) return true;
      ownerPid ??= lockPid(lock);
      return ownerPid !== undefined && pidIsDead(ownerPid);
    },
    25,
    { deadline: performance.now() + (options.waitBoundMs ?? bounds[options.bound]) }
  );
  const published = answer ?? (ended ? readEntry(entry) : undefined);
  if (published !== undefined) return published;
  throw waitError(options, lock, ownerPid, !ended);
}

export async function cachedListing(options: CacheOptions): Promise<Listing> {
  const { bypass = process.env.DISPATCH_E2E_NO_LISTING_CACHE === "1", cacheDir = defaultCacheDir } =
    options;
  const started = performance.now();
  let state: CacheStatus = bypass ? "bypassed" : "hit";
  let key = "-";
  try {
    if (bypass) return await options.run();
    let digest: string;
    if (options.roots === undefined) {
      realInputDigest ??= Promise.resolve().then(() => computeInputDigest(realRoots));
      digest = await realInputDigest;
    } else {
      digest = computeInputDigest(options.roots);
    }
    key = listingKey(options, digest);

    const entry = join(cacheDir, `${key}.json`);
    const existing = flights.get(entry);
    if (existing !== undefined) {
      if (existing.complete) return await existing.promise;
      state = "waited";
      const deadline = started + (options.waitBoundMs ?? bounds[options.bound]);
      const result = await beforeDeadline(existing.promise, deadline);
      if (result === pastDeadline)
        throw waitError(options, join(cacheDir, `${key}.lock`), process.pid, true);
      return result;
    }
    const flight = {
      promise: diskListing(options, cacheDir, key, entry, (next) => {
        state = next;
      }),
      complete: false,
    };
    flights.set(entry, flight);
    try {
      const result = await flight.promise;
      flight.complete = true;
      return result;
    } catch (error) {
      flights.delete(entry);
      throw error;
    }
  } finally {
    const elapsed = Math.round(performance.now() - started);
    if (options.log) options.log(state, elapsed);
    else {
      process.stderr.write(
        `listing cache: ${state} ${key.slice(0, 12)} | ${options.from} | ${elapsed} ms\n`
      );
    }
  }
}
