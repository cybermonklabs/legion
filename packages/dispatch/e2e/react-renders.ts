// Counts how often React renders the turns of one live view, read through React's devtools hook,
// which the page's React calls after every commit when the hook is there before it loads. A
// component React rendered in a commit is the other fiber of its pair after it, carrying
// PerformedWork (flag 1); a subtree React skipped keeps the very fiber objects it had. So a turn
// whose fiber is a new object with that flag after a commit was rendered in it, and a turn whose
// element was not there at the commit before was mounted in it: drawn anew, which counts as a
// render too. A remount of the whole thread draws every turn into new elements, so it shows as a
// render of each turn, and as armed elements gone (`turnsKept`).
import type { Page } from "@playwright/test";

/** What `readTurnRenders` reports for the view it was armed on. */
export interface TurnRenders {
  /** Commits since arming in which the view's turns were found. */
  commits: number;
  /** Turn renders summed over those commits. */
  renders: number;
  /** The turns found in the view when it was armed, and in the last commit read. */
  turnsArmed: number;
  turnsLast: number;
  /** Of the turn elements found when armed, how many are still turn elements in the last commit
   *  read: all of them where React kept every turn it had drawn. */
  turnsKept: number;
}

declare global {
  interface Window {
    __turnRenders?: { arm(sessionId: string): number; read(): TurnRenders };
  }
}

/** Installs the hook. Call before the page's first load. */
export async function watchTurnRenders(page: Page): Promise<void> {
  await page.addInitScript(() => {
    interface Fiber {
      child: Fiber | null;
      flags: number;
      memoizedProps: Record<string, unknown> | null;
      return: Fiber | null;
      sibling: Fiber | null;
      stateNode: unknown;
      tag: number;
      type: unknown;
    }
    const HOST_COMPONENT = 5;
    const PERFORMED_WORK = 1;
    let root: { current: Fiber } | null = null;
    let watched: string | null = null;
    let last = new Map<unknown, Fiber>();
    let armed = new Set<unknown>();
    const reading: TurnRenders = {
      commits: 0,
      renders: 0,
      turnsArmed: 0,
      turnsKept: 0,
      turnsLast: 0,
    };

    // The component that draws each turn of `sessionId`'s view, by the turn's element.
    const turns = (sessionId: string): Map<unknown, Fiber> => {
      const found = new Map<unknown, Fiber>();
      const stack: (Fiber | null)[] = [root?.current ?? null];
      let view: Fiber | null = null;
      while (view === null && stack.length > 0) {
        const fiber = stack.pop();
        if (fiber === null || fiber === undefined) continue;
        const props = fiber.memoizedProps;
        if (
          fiber.tag === HOST_COMPONENT &&
          props?.["data-testid"] === "agent-live-view" &&
          props["data-session-id"] === sessionId
        ) {
          view = fiber;
        }
        stack.push(fiber.sibling, fiber.child);
      }
      const inside: (Fiber | null)[] = [view?.child ?? null];
      while (inside.length > 0) {
        const fiber = inside.pop();
        if (fiber === null || fiber === undefined) continue;
        if (
          fiber.tag === HOST_COMPONENT &&
          fiber.memoizedProps?.["data-message-id"] !== undefined
        ) {
          let owner = fiber.return;
          while (owner !== null && typeof owner.type !== "function") owner = owner.return;
          if (owner !== null) found.set(fiber.stateNode, owner);
        }
        inside.push(fiber.sibling, fiber.child);
      }
      return found;
    };

    Object.defineProperty(window, "__REACT_DEVTOOLS_GLOBAL_HOOK__", {
      configurable: true,
      value: {
        checkDCE() {},
        inject: () => 1,
        isDisabled: false,
        onCommitFiberRoot(_renderer: number, committed: { current: Fiber }) {
          root = committed;
          if (watched === null) return;
          const now = turns(watched);
          if (now.size === 0) return;
          reading.commits += 1;
          reading.turnsLast = now.size;
          reading.turnsKept = 0;
          for (const [element, fiber] of now) {
            if (armed.has(element)) reading.turnsKept += 1;
            const before = last.get(element);
            const mounted = before === undefined;
            if (mounted || (before !== fiber && (fiber.flags & PERFORMED_WORK) !== 0)) {
              reading.renders += 1;
            }
          }
          last = now;
        },
        onCommitFiberUnmount() {},
        onPostCommitFiberRoot() {},
        renderers: new Map(),
        supportsFiber: true,
      },
    });
    window.__turnRenders = {
      arm(sessionId) {
        watched = sessionId;
        last = turns(sessionId);
        armed = new Set(last.keys());
        Object.assign(reading, {
          commits: 0,
          renders: 0,
          turnsArmed: last.size,
          turnsKept: last.size,
          turnsLast: 0,
        });
        return last.size;
      },
      read: () => ({ ...reading }),
    };
  });
}

/** Starts counting the renders of `sessionId`'s turns; returns how many turns its view holds. */
export function armTurnRenders(page: Page, sessionId: string): Promise<number> {
  return page.evaluate((id) => {
    if (window.__turnRenders === undefined) throw new Error("watchTurnRenders was not installed");
    return window.__turnRenders.arm(id);
  }, sessionId);
}

/** The count since `armTurnRenders`. */
export function readTurnRenders(page: Page): Promise<TurnRenders> {
  return page.evaluate(() => {
    if (window.__turnRenders === undefined) throw new Error("watchTurnRenders was not installed");
    return window.__turnRenders.read();
  });
}
