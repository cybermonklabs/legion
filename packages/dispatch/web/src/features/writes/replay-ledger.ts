import { committed, settled } from "@legion/proof-editor/indexed-db";
import { KEPT_SEND_RESUME_MS } from "./keyed-write";

const DATABASE = "dispatch-write-replays";
const VERSION = 3;
const TAKEN = "taken";
const FENCES = "fences";
const CLOSED_PREFIX = "dispatch.write-closed:";

export const REPLAY_LEDGER_KEPT_MS = KEPT_SEND_RESUME_MS + 60_000;
export const REPLAY_LEDGER_ANSWER_MS = 10_000;

const REPLAY_CLOCK_ORIGIN = performance.timeOrigin;

export function replayClock(): number {
  return REPLAY_CLOCK_ORIGIN + performance.now();
}

export interface ReplayTime {
  readonly clock: number;
  readonly wall: number;
}

export interface ReplayStamp {
  readonly clock: number | undefined;
  readonly wall: number;
}

export function replayNow(): ReplayTime {
  return { clock: replayClock(), wall: Date.now() };
}

export function replayRefuses(row: ReplayTime | undefined, stamp: ReplayStamp): boolean {
  if (row === undefined) return false;
  return row.wall >= stamp.wall || (stamp.clock !== undefined && row.clock >= stamp.clock);
}

export function replayKept(row: ReplayTime, now: ReplayTime): boolean {
  return (
    row.wall >= now.wall - REPLAY_LEDGER_KEPT_MS || row.clock >= now.clock - REPLAY_LEDGER_KEPT_MS
  );
}

export function laterReplayTime(now: ReplayTime, row: ReplayTime | undefined): ReplayTime {
  if (row === undefined) return { clock: now.clock, wall: now.wall };
  return { clock: Math.max(now.clock, row.clock), wall: Math.max(now.wall, row.wall) };
}

export interface ReplayLedger {
  take(key: string, login: string, permit: ReplayTime, now: ReplayTime): Promise<boolean>;
  mayReplay(key: string, login: string, stamp: ReplayStamp): Promise<boolean>;
  close(key: string, now: ReplayTime): boolean;
  signedOut(login: string, now: ReplayTime): Promise<boolean>;
}

interface TakenRow extends ReplayTime {
  readonly key: string;
  readonly login: string;
  readonly stamp: number;
  readonly pressed: number;
}

interface FenceRow extends ReplayTime {
  readonly login: string;
}

interface Stores {
  readonly fences: IDBObjectStore;
  readonly taken: IDBObjectStore;
}

function sharedStorage(): Storage | undefined {
  try {
    return globalThis.localStorage ?? undefined;
  } catch {
    return undefined;
  }
}

function parsedTime(text: string): ReplayTime | undefined {
  try {
    const value: unknown = JSON.parse(text);
    if (typeof value !== "object" || value === null) return undefined;
    const clock: unknown = Reflect.get(value, "clock");
    const wall: unknown = Reflect.get(value, "wall");
    return typeof clock === "number" &&
      Number.isFinite(clock) &&
      typeof wall === "number" &&
      Number.isFinite(wall)
      ? { clock, wall }
      : undefined;
  } catch {
    return undefined;
  }
}

function closedRefuses(key: string, stamp: ReplayStamp): boolean {
  const storage = sharedStorage();
  if (storage === undefined) return true;
  try {
    const text = storage.getItem(`${CLOSED_PREFIX}${key}`);
    if (text === null) return false;
    const closed = parsedTime(text);
    return closed === undefined || replayRefuses(closed, stamp);
  } catch {
    return true;
  }
}

function closeNames(storage: Storage): string[] {
  const names: string[] = [];
  for (let index = 0; index < storage.length; index += 1) {
    const name = storage.key(index);
    if (name?.startsWith(CLOSED_PREFIX)) names.push(name);
  }
  return names;
}

function forgetOldCloses(storage: Storage, now: ReplayTime): void {
  try {
    const old = closeNames(storage).filter((name) => {
      const text = storage.getItem(name);
      const closed = text === null ? undefined : parsedTime(text);
      return closed !== undefined && !replayKept(closed, now);
    });
    for (const name of old) storage.removeItem(name);
  } catch {}
}

function closeInStorage(key: string, now: ReplayTime): boolean {
  const storage = sharedStorage();
  if (storage === undefined) return false;
  const name = `${CLOSED_PREFIX}${key}`;
  try {
    const text = storage.getItem(name);
    const earlier = text === null ? undefined : parsedTime(text);
    storage.setItem(name, JSON.stringify(laterReplayTime(now, earlier)));
  } catch {
    return false;
  }
  forgetOldCloses(storage, now);
  return true;
}

function openDatabase(): Promise<IDBDatabase | undefined> {
  const factory: IDBFactory | undefined = globalThis.indexedDB;
  if (factory === undefined) return Promise.resolve(undefined);
  let request: IDBOpenDBRequest;
  try {
    request = factory.open(DATABASE, VERSION);
  } catch {
    return Promise.resolve(undefined);
  }
  const { promise, resolve } = Promise.withResolvers<IDBDatabase | undefined>();
  let answered = false;
  const answer = (database: IDBDatabase | undefined) => {
    if (answered) {
      database?.close();
      return;
    }
    answered = true;
    resolve(database);
  };
  request.onupgradeneeded = () => {
    const database = request.result;
    for (const name of Array.from(database.objectStoreNames)) database.deleteObjectStore(name);
    database.createObjectStore(TAKEN, { keyPath: ["key", "stamp"] });
    database.createObjectStore(FENCES, { keyPath: "login" });
  };
  request.onsuccess = () => {
    const database = request.result;
    database.onversionchange = () => database.close();
    answer(database);
  };
  request.onerror = () => answer(undefined);
  request.onblocked = () => answer(undefined);
  return promise;
}

async function run(
  mode: IDBTransactionMode,
  work: (stores: Stores) => Promise<boolean>
): Promise<boolean> {
  const database = await openDatabase();
  if (database === undefined) return false;
  try {
    const transaction = database.transaction([TAKEN, FENCES], mode);
    const stores = {
      fences: transaction.objectStore(FENCES),
      taken: transaction.objectStore(TAKEN),
    };
    const working = work(stores).catch((error: unknown) => {
      try {
        transaction.abort();
      } catch {}
      throw error;
    });
    const [result] = await Promise.all([working, committed(transaction)]);
    return result;
  } catch {
    return false;
  } finally {
    database.close();
  }
}

function keepRecent(now: ReplayTime, fence?: FenceRow): Promise<boolean> {
  return run("readwrite", async ({ fences, taken }) => {
    const rows = (await settled(taken.getAll())) as TakenRow[];
    const fenced = (await settled(fences.getAll())) as FenceRow[];
    const signedOut = (row: TakenRow) =>
      fence !== undefined &&
      row.login === fence.login &&
      replayRefuses(fence, { clock: row.stamp, wall: row.pressed });
    await Promise.all([
      ...rows
        .filter((row) => !replayKept(row, now) || signedOut(row))
        .map((row) => settled(taken.delete([row.key, row.stamp]))),
      ...fenced
        .filter((row) => !replayKept(row, now))
        .map((row) => settled(fences.delete(row.login))),
    ]);
    return true;
  });
}

function within(answer: Promise<boolean>, ms: number): Promise<boolean> {
  const { promise, resolve } = Promise.withResolvers<boolean>();
  const timer = setTimeout(() => resolve(false), ms);
  const settle = (value: boolean) => {
    clearTimeout(timer);
    resolve(value);
  };
  answer.then(settle, () => settle(false));
  return promise;
}

const working = new Set<Promise<boolean>>();

function tracked(work: Promise<boolean>): Promise<boolean> {
  const done = work.finally(() => working.delete(done));
  working.add(done);
  return work;
}

export async function replayLedgerIdle(): Promise<void> {
  while (working.size > 0) await Promise.all(working);
}

export function indexedDbReplayLedger({
  answerWithinMs = REPLAY_LEDGER_ANSWER_MS,
}: {
  readonly answerWithinMs?: number;
} = {}): ReplayLedger {
  let last: Promise<unknown> = Promise.resolve();
  const inTurn = (work: () => Promise<boolean>): Promise<boolean> => {
    const next = tracked(within(last.then(work, work), answerWithinMs));
    last = next;
    return next;
  };
  const tidy = (now: ReplayTime, fence?: FenceRow) => {
    void tracked(within(keepRecent(now, fence), answerWithinMs));
  };
  return {
    close: closeInStorage,
    mayReplay: (key, login, stamp) =>
      inTurn(async () => {
        const allowed = await run(
          "readonly",
          async ({ fences }) =>
            !replayRefuses((await settled(fences.get(login))) as FenceRow | undefined, stamp)
        );
        return allowed && !closedRefuses(key, stamp);
      }),
    signedOut: (login, now) => {
      let fence: FenceRow | undefined;
      const fenced = inTurn(() =>
        run("readwrite", async ({ fences }) => {
          const earlier = (await settled(fences.get(login))) as FenceRow | undefined;
          fence = { login, ...laterReplayTime(now, earlier) };
          await settled(fences.put(fence));
          return true;
        })
      );
      void fenced.then((done) => tidy(now, done ? fence : undefined));
      return fenced;
    },
    take: (key, login, permit, now) => {
      const answer = inTurn(async () => {
        const taken = await run("readwrite", async ({ fences, taken }) => {
          if (closedRefuses(key, permit)) return false;
          const fence = (await settled(fences.get(login))) as FenceRow | undefined;
          if (replayRefuses(fence, permit)) return false;
          await settled(
            taken.add({
              clock: now.clock,
              key,
              login,
              pressed: permit.wall,
              stamp: permit.clock,
              wall: now.wall,
            } satisfies TakenRow)
          );
          return true;
        });
        return taken && !closedRefuses(key, permit);
      });
      void answer.then(() => tidy(now));
      return answer;
    },
  };
}

export async function resetReplayLedger(): Promise<void> {
  await replayLedgerIdle();
  const storage = sharedStorage();
  if (storage !== undefined) {
    try {
      for (const name of closeNames(storage)) storage.removeItem(name);
    } catch {}
  }
  const factory: IDBFactory | undefined = globalThis.indexedDB;
  if (factory === undefined) return Promise.resolve();
  const { promise, resolve } = Promise.withResolvers<void>();
  const request = factory.deleteDatabase(DATABASE);
  request.onsuccess = () => resolve();
  request.onerror = () => resolve();
  request.onblocked = () => resolve();
  return promise;
}
