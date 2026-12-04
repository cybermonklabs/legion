import { createHash, randomUUID } from "node:crypto";
import {
  existsSync,
  linkSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmdirSync,
  rmSync,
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
const retiredLockName = /^(?:[a-f0-9]{64}|warm)\.lock\.[\d.]+\.stale$/;
const sevenDaysMs = 7 * 24 * 60 * 60 * 1000;
const pidPublicationGraceMs = 2000;

type CacheStatus = "made" | "hit" | "waited" | "bypassed";

type CacheOptions = ListingInputs & {
  from: string;
  bound: BoundName;
  run: () => Promise<Listing>;
  cacheDir?: string;
  roots?: InputRoots;
  bypass?: boolean;
  waitBoundMs?: number;
};

function readEntry(path: string): Listing | undefined {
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
    const retired = retiredLockName.test(name);
    if (!retired && !entryName.test(name)) continue;
    const path = join(cacheDir, name);
    try {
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

function vacantLock(path: string, rememberOwner: (pid: number | undefined) => void): boolean {
  const dir = statSync(path, { throwIfNoEntry: false });
  if (dir === undefined) return true;
  const pid = lockPid(path);
  rememberOwner(pid);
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
  const current = statSync(path, { throwIfNoEntry: false });
  if (current === undefined) return true;
  if (
    dir.dev !== current.dev ||
    dir.ino !== current.ino ||
    dir.birthtimeMs !== current.birthtimeMs
  ) {
    return false;
  }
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

function waitError(options: CacheOptions, path: string, pid: number | undefined): Error {
  return new Error(
    `listing ${[options.configPath, ...options.extra].join(" ")} from ${options.from} waited ` +
      `${options.waitBoundMs ?? bounds[options.bound]} ms for ${path} (owner PID ${pid ?? "unknown"})`
  );
}

async function diskListing(
  options: CacheOptions,
  cacheDir: string,
  key: string,
  entry: string,
  deadline: number,
  status: (state: CacheStatus) => void
): Promise<Listing> {
  const lock = join(cacheDir, `${key}.lock`);
  const warm = join(cacheDir, "warm.lock");
  const hasListings = () => readdirSync(cacheDir).some((name) => entryName.test(name));
  const wait = async (path: string, ready: () => boolean) => {
    status("waited");
    if (performance.now() >= deadline) throw waitError(options, path, lockPid(path));
    let owner: number | undefined;
    const ended = await pollUntil(
      () =>
        ready() ||
        vacantLock(path, (pid) => {
          owner = pid;
        }),
      25,
      { deadline }
    );
    if (!ended) throw waitError(options, path, owner);
  };

  const hit = readEntry(entry);
  if (hit !== undefined) return hit;
  mkdirSync(cacheDir, { recursive: true });
  while (true) {
    const hit = readEntry(entry);
    if (hit !== undefined) return hit;
    if (tryLock(lock)) break;
    await wait(lock, () => existsSync(entry));
  }
  let ownsWarm = false;
  try {
    // The previous owner may have committed between our read and mkdir.
    const hit = readEntry(entry);
    if (hit !== undefined) return hit;
    // Concurrent cold listings each pay the full Babel transform (~20.8 s vs ~4.4 s warm).
    // Let one make the first entry, then let different keys run in parallel.
    while (!hasListings()) {
      if (tryLock(warm)) {
        ownsWarm = true;
        break;
      }
      await wait(warm, hasListings);
    }
    status("made");
    const result = await options.run();
    writeEntry(cacheDir, key, entry, result);
    return result;
  } finally {
    try {
      if (ownsWarm) releaseLock(warm);
    } finally {
      releaseLock(lock);
    }
  }
}

export async function cachedListing(options: CacheOptions): Promise<Listing> {
  const { bypass = process.env.DISPATCH_E2E_NO_LISTING_CACHE === "1", cacheDir = defaultCacheDir } =
    options;
  const started = performance.now();
  let state: CacheStatus = bypass ? "bypassed" : "hit";
  let key = "-";
  try {
    let digest: string;
    if (options.roots === undefined) {
      realInputDigest ??= Promise.resolve().then(() => computeInputDigest(realRoots));
      digest = await realInputDigest;
    } else {
      digest = computeInputDigest(options.roots);
    }
    key = listingKey(options, digest);
    if (bypass) return await options.run();

    const deadline = started + (options.waitBoundMs ?? bounds[options.bound]);
    const entry = join(cacheDir, `${key}.json`);
    const existing = flights.get(entry);
    if (existing !== undefined) {
      if (existing.complete) return await existing.promise;
      state = "waited";
      const result = await beforeDeadline(existing.promise, deadline);
      if (result === pastDeadline)
        throw waitError(options, join(cacheDir, `${key}.lock`), process.pid);
      return result;
    }
    const flight = {
      promise: diskListing(options, cacheDir, key, entry, deadline, (next) => {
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
    process.stderr.write(
      `listing cache: ${state} ${key.slice(0, 12)} | ${options.from} | ${elapsed} ms\n`
    );
  }
}
