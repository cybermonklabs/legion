import { randomUUID } from "node:crypto";
import { closeSync, constants, fstatSync, openSync, readSync, type Stats } from "node:fs";
import {
  type FileHandle,
  link,
  lstat,
  open,
  readdir,
  rename,
  rm,
  stat,
  utimes,
} from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { readOpenedFile } from "./bounded-file";
import { readErrorCode } from "./error-text";
import { sleep } from "./token-client";
import { LockHeldError } from "./token-errors";

export const DEVICE_LOGIN_STALE_LOCK_MS = 15_000;

export const LOCK_HEARTBEAT_MS = 5_000;

export const DEVICE_LOGIN_MOST_BYTES = 64 * 1024;

const LOCK_READ =
  constants.O_RDONLY | constants.O_NONBLOCK | constants.O_NOCTTY | constants.O_NOFOLLOW;

const LOCK_RETRY_MS = 100;

const STEAL_STALE_MS = 5_000;

export interface DeviceLoginLockOptions {
  readonly signal?: AbortSignal | undefined;
  readonly sleep?: ((ms: number, signal?: AbortSignal) => Promise<void>) | undefined;
  readonly at?: ((step: TakeOverStep) => Promise<void>) | undefined;
}

export type TakeOverStep = "lock-stale" | "steal-stale" | "taking";

async function statOrNone(path: string, what: string): Promise<Stats | null> {
  try {
    return await lstat(path);
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return null;
    throw new Error(`read ${what}: ${readErrorCode(error)}`);
  }
}

async function createOwn(path: string, value: string, named: string): Promise<boolean> {
  let handle: FileHandle;
  try {
    handle = await open(path, "wx", 0o600);
  } catch (error) {
    if (readErrorCode(error) === "EEXIST") return false;
    throw new Error(`take the lock beside ${named}: ${readErrorCode(error)}`);
  }
  try {
    await handle.writeFile(value);
  } finally {
    await handle.close();
  }
  return true;
}

interface Seen {
  readonly stats: Stats;
  readonly value: string;
}

async function look(path: string, what: string): Promise<Seen | null> {
  let handle: FileHandle;
  try {
    handle = await open(path, LOCK_READ);
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return null;
    const stats = await statOrNone(path, what);
    return stats === null ? null : { stats, value: "" };
  }
  let seen: Seen;
  try {
    const stats = await handle.stat();
    const readable = stats.isFile() && stats.size <= DEVICE_LOGIN_MOST_BYTES;
    const value = readable
      ? await readOpenedFile(handle, DEVICE_LOGIN_MOST_BYTES).then(
          (data) => data.toString("utf8"),
          () => ""
        )
      : "";
    seen = { stats, value };
  } catch (error) {
    await handle.close().catch(() => {});
    throw new Error(`read ${what}: ${readErrorCode(error)}`);
  }
  await handle.close().catch((error: unknown) => {
    throw new Error(`read ${what}: ${readErrorCode(error)}`);
  });
  return seen;
}

function sameFile(was: Seen): (seen: Seen) => boolean {
  return (seen) =>
    seen.stats.dev === was.stats.dev &&
    seen.stats.ino === was.stats.ino &&
    seen.stats.mtimeMs === was.stats.mtimeMs &&
    seen.value === was.value;
}

async function removeIfStill(
  path: string,
  isIt: (seen: Seen) => boolean,
  what: string
): Promise<boolean> {
  const moved = `${path}.stale-${randomUUID()}`;
  try {
    await rename(path, moved);
  } catch (error) {
    if (readErrorCode(error) === "ENOENT") return true;
    throw new Error(`move ${what} aside: ${readErrorCode(error)}`);
  }
  const took = await look(moved, what);
  const same = took !== null && isIt(took);
  if (!same) await link(moved, path).catch(() => {});
  await rm(moved, { force: true }).catch((error: unknown) => {
    throw new Error(`remove ${what}, moved aside: ${readErrorCode(error)}`);
  });
  return same;
}

async function removeOwn(path: string, value: string, what: string): Promise<void> {
  const seen = await look(path, what);
  if (seen === null || seen.value !== value) return;
  await removeIfStill(path, (took) => took.value === value, what);
}

async function takeStale(
  lock: string,
  mine: string,
  named: string,
  options: DeviceLoginLockOptions
): Promise<boolean> {
  const locked = `the lock beside ${named}`;
  const found = await statOrNone(lock, locked);
  if (found === null) return true;
  if (Date.now() - found.mtimeMs <= DEVICE_LOGIN_STALE_LOCK_MS) return false;
  await options.at?.("lock-stale");
  const steal = `${lock}.steal`;
  const stealing = `the take-over lock beside ${named}`;
  if (!(await createOwn(steal, mine, named))) {
    const taking = await look(steal, stealing);
    if (taking !== null && Date.now() - taking.stats.mtimeMs > STEAL_STALE_MS) {
      await options.at?.("steal-stale");
      await removeIfStill(steal, sameFile(taking), `the dead take-over lock beside ${named}`);
    }
    return false;
  }
  try {
    const again = await look(lock, locked);
    if (again === null) return true;
    if (Date.now() - again.stats.mtimeMs <= DEVICE_LOGIN_STALE_LOCK_MS) return false;
    await options.at?.("taking");
    return await removeIfStill(lock, sameFile(again), `the stale lock beside ${named}`);
  } finally {
    await removeOwn(steal, mine, stealing);
  }
}

function keepReleaseFailure(failed: unknown, released: unknown): void {
  if (!(failed instanceof Error)) return;
  Reflect.defineProperty(failed, failed.cause === undefined ? "cause" : "releaseFailure", {
    value: released,
    writable: true,
    enumerable: true,
    configurable: true,
  });
}

export async function withLoginLock<T>(
  path: string,
  named: string,
  work: (held: () => Promise<boolean>) => Promise<T>,
  options: DeviceLoginLockOptions = {}
): Promise<T> {
  const lock = `${path}.lock`;
  const locked = `the lock beside ${named}`;
  const mine = `${process.pid} ${randomUUID()}\n`;
  const wait = options.sleep ?? ((ms: number, signal?: AbortSignal) => sleep(ms, signal, true));
  taking.set(path, (taking.get(path) ?? 0) + 1);
  try {
    while (true) {
      if (options.signal?.aborted === true) {
        throw new LockHeldError(locked, { cause: options.signal.reason });
      }
      if (await createOwn(lock, mine, named)) break;
      if (await takeStale(lock, mine, named, options)) continue;
      await wait(LOCK_RETRY_MS, options.signal);
    }
    const beat = setInterval(async () => {
      const now = new Date();
      await utimes(lock, now, now).catch(() => {});
    }, LOCK_HEARTBEAT_MS);
    beat.unref();
    let answer: T;
    try {
      answer = await work(async () => (await look(lock, locked))?.value === mine);
    } catch (error) {
      clearInterval(beat);
      await removeOwn(lock, mine, locked).catch((released: unknown) =>
        keepReleaseFailure(error, released)
      );
      throw error;
    }
    clearInterval(beat);
    await removeOwn(lock, mine, locked);
    return answer;
  } finally {
    const left = (taking.get(path) ?? 1) - 1;
    if (left === 0) taking.delete(path);
    else taking.set(path, left);
  }
}

const taking = new Map<string, number>();

export function loginLockHeldBy(path: string, pid: number): boolean {
  if (pid === process.pid && taking.has(path)) return true;
  let fd: number;
  try {
    fd = openSync(`${path}.lock`, LOCK_READ);
  } catch {
    return false;
  }
  try {
    if (!fstatSync(fd).isFile()) return false;
    const bytes = Buffer.alloc(DEVICE_LOGIN_MOST_BYTES);
    const read = readSync(fd, bytes, 0, bytes.length, 0);
    return bytes.toString("utf8", 0, read).startsWith(`${pid} `);
  } catch {
    return false;
  } finally {
    try {
      closeSync(fd);
    } catch {}
  }
}

function namedWithUuid(name: string, prefix: string): boolean {
  return name.startsWith(prefix) && /^[0-9a-f-]{36}$/.test(name.slice(prefix.length));
}

export async function removeUntouched(dir: string, left: (name: string) => boolean): Promise<void> {
  const names = await readdir(dir).catch(() => [] as string[]);
  for (const name of names.filter(left)) {
    const path = join(dir, name);
    const info = await stat(path).catch(() => null);
    if (info !== null && Date.now() - info.mtimeMs > DEVICE_LOGIN_STALE_LOCK_MS) {
      await rm(path, { force: true }).catch(() => {});
    }
  }
}

export async function removeLeftLocks(path: string): Promise<void> {
  const name = basename(path);
  await removeUntouched(
    dirname(path),
    (one) =>
      namedWithUuid(one, `${name}.lock.stale-`) || namedWithUuid(one, `${name}.lock.steal.stale-`)
  );
}
