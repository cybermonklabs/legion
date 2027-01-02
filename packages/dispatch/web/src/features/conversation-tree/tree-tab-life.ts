import type { Line, Typed } from "./tree-lines";

export const WATCHER_MARGIN_MS = 3_000;
export const WATCHER_SPREAD_MS = 3_000;
export const WATCHER_SETTLE_MS = 1_000;

export interface HeldLock {
  readonly asked: Promise<unknown>;
  readonly release: () => void;
}

export interface TabLife {
  readonly tab: string;
  readonly watchMs: number;
  readonly leftMark: () => Typed;
  readonly isWatched: (line: Line) => boolean;
  readonly heldBy: (line: Line) => string | undefined;
  readonly awaitGone: (by: string) => void;
  readonly hold: (name: string, granted?: () => void) => HeldLock | undefined;
  readonly holdNameless: (names: ReadonlySet<string>) => void;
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
  const holding = new Set<() => void>();
  const hold = (name: string, granted?: () => void): HeldLock | undefined => {
    if (locks === undefined) return undefined;
    const kept = Promise.withResolvers<void>();
    const stop = new AbortController();
    const release = () => {
      holding.delete(release);
      stop.abort();
      kept.resolve();
    };
    holding.add(release);
    const asked = locks.request(lockName(name), { signal: stop.signal }, () => {
      granted?.();
      return kept.promise;
    });
    void asked.catch(() => {});
    return { asked, release };
  };
  hold(tab);
  const gone = new Set<string>();
  const asking = new Set<string>();
  const nameless = new Map<string, () => void>();
  const holdNameless = (names: ReadonlySet<string>) => {
    for (const name of names) {
      if (!nameless.has(name)) nameless.set(name, hold(name)?.release ?? (() => undefined));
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
      for (const release of [...holding]) release();
      nameless.clear();
    },
    heldBy: ({ typed }) =>
      typed === undefined || typed.left === true || typed.by === tab || gone.has(typed.by)
        ? undefined
        : typed.by,
    hold,
    holdNameless,
    isWatched: ({ typed }) => typed !== undefined && typed.by !== tab,
    leftMark: () => ({ at: Date.now(), by: tab, left: true }),
    tab,
    watchMs: WATCHER_MARGIN_MS + Math.random() * WATCHER_SPREAD_MS,
  };
}
