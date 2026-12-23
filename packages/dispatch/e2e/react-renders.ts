import type { Page } from "@playwright/test";

export interface TurnRenders {
  commits: number;
  renders: number;
  turnsArmed: number;
  turnsLast: number;
  turnsKept: number;
}

declare global {
  interface Window {
    __turnRenders?: { arm(sessionId: string): number; read(): TurnRenders };
  }
}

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

export function armTurnRenders(page: Page, sessionId: string): Promise<number> {
  return page.evaluate((id) => {
    if (window.__turnRenders === undefined) throw new Error("watchTurnRenders was not installed");
    return window.__turnRenders.arm(id);
  }, sessionId);
}

export function readTurnRenders(page: Page): Promise<TurnRenders> {
  return page.evaluate(() => {
    if (window.__turnRenders === undefined) throw new Error("watchTurnRenders was not installed");
    return window.__turnRenders.read();
  });
}
