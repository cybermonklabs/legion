import type { Line, Typed } from "./tree-lines";

export const WATCHER_MARGIN_MS = 3_000;
export const WATCHER_SPREAD_MS = 3_000;
export const WATCHER_SETTLE_MS = 1_000;

export interface TabLife {
  readonly tab: string;
  readonly watchMs: number;
  readonly leftMark: () => Typed;
  readonly isWatched: (line: Line) => boolean;
  readonly heldBy: (line: Line) => string | undefined;
  readonly awaitGone: (by: string) => void;
  readonly holdNameless: (names: ReadonlySet<string>) => void;
  readonly holdToEnd: (name: string, granted?: () => void) => Promise<unknown> | undefined;
  readonly end: () => void;
}

function lockName(tab: string): string {
  return `dispatch-tree-tab:${tab}`;
}

export function isSameMark(one: Typed | undefined, other: Typed | undefined): boolean {
  return one?.at === other?.at && one?.by === other?.by && one?.left === other?.left;
}

export function tabLife(onGone: (by: string) => void): TabLife {
  const tab = crypto.randomUUID().slice(0, 8);
  const locks: LockManager | undefined = window.navigator.locks ?? undefined;
  const life = Promise.withResolvers<void>();
  const hold = (name: string, until: Promise<void>) => {
    void locks?.request(lockName(name), () => until).catch(() => {});
  };
  hold(tab, life.promise);
  const gone = new Set<string>();
  const asking = new Set<string>();
  const nameless = new Map<string, () => void>();
  const holdNameless = (names: ReadonlySet<string>) => {
    for (const name of names) {
      if (nameless.has(name)) continue;
      const { promise, resolve } = Promise.withResolvers<void>();
      nameless.set(name, resolve);
      hold(name, promise);
    }
    for (const [name, release] of nameless) {
      if (names.has(name)) continue;
      nameless.delete(name);
      release();
    }
  };
  return {
    awaitGone: (by) => {
      if (locks === undefined || asking.has(by)) return;
      asking.add(by);
      void locks
        .request(lockName(by), () => {
          gone.add(by);
          onGone(by);
        })
        .catch(() => {});
    },
    end: () => {
      life.resolve();
      holdNameless(new Set());
    },
    heldBy: ({ typed }) =>
      typed === undefined || typed.left === true || typed.by === tab || gone.has(typed.by)
        ? undefined
        : typed.by,
    holdNameless,
    holdToEnd: (name, granted) =>
      locks?.request(lockName(name), () => {
        granted?.();
        return life.promise;
      }),
    isWatched: ({ typed }) => typed !== undefined && typed.by !== tab,
    leftMark: () => ({ at: Date.now(), by: tab, left: true }),
    tab,
    watchMs: WATCHER_MARGIN_MS + Math.random() * WATCHER_SPREAD_MS,
  };
}
