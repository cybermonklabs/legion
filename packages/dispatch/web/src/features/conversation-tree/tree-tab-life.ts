import type { Line, Typed } from "./tree-lines";

export const WATCHER_MARGIN_MS = 3_000;
export const WATCHER_SPREAD_MS = 3_000;
export const WATCHER_SETTLE_MS = 1_000;

/** What a tab knows of the tabs that typed its lines: its own name, and which of them are closed. */
export interface TabLife {
  /** This tab's name in the `typed` mark of the words it types. */
  readonly tab: string;
  /** How long this tab waits before it saves words that another tab typed. */
  readonly watchMs: number;
  /** The mark of words this tab typed and then left. */
  readonly leftMark: () => Typed;
  /** Whether another tab typed the line's words. */
  readonly isWatched: (line: Line) => boolean;
  /** The other tab, still open, whose row of the line is still open. */
  readonly heldBy: (line: Line) => string | undefined;
  /** Asks once to be told when the tab `by` closes. */
  readonly awaitGone: (by: string) => void;
  readonly end: () => void;
}

function lockName(tab: string): string {
  return `dispatch-tree-tab:${tab}`;
}

export function isSameMark(one: Typed | undefined, other: Typed | undefined): boolean {
  return one?.at === other?.at && one?.by === other?.by && one?.left === other?.left;
}

/**
 * Holds a Web Lock named for this tab while the tab lives, so another tab that waits for the same
 * lock learns when this one closes; `onGone` is called when a tab asked about closes.
 */
export function tabLife(onGone: (by: string) => void): TabLife {
  const tab = crypto.randomUUID().slice(0, 8);
  const locks: LockManager | undefined = window.navigator.locks ?? undefined;
  const life = Promise.withResolvers<void>();
  void locks?.request(lockName(tab), () => life.promise).catch(() => {});
  const gone = new Set<string>();
  const asking = new Set<string>();
  return {
    awaitGone: (by) => {
      if (locks === undefined || by === "" || asking.has(by)) return;
      asking.add(by);
      void locks
        .request(lockName(by), () => {
          gone.add(by);
          onGone(by);
        })
        .catch(() => {});
    },
    end: () => life.resolve(),
    heldBy: ({ typed }) =>
      typed === undefined || typed.left === true || typed.by === tab || gone.has(typed.by)
        ? undefined
        : typed.by,
    isWatched: ({ typed }) => typed !== undefined && typed.by !== tab,
    leftMark: () => ({ at: Date.now(), by: tab, left: true }),
    tab,
    watchMs: WATCHER_MARGIN_MS + Math.random() * WATCHER_SPREAD_MS,
  };
}
