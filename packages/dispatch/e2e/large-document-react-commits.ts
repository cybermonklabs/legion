import type { Page } from "@playwright/test";

interface Hook {
  memoizedState: unknown;
  next: Hook | null;
  queue: object | null;
}

interface Fiber {
  alternate: Fiber | null;
  child: Fiber | null;
  flags: number;
  memoizedProps: Record<string, unknown> | null;
  memoizedState: Hook | null;
  sibling: Fiber | null;
  subtreeFlags: number;
  tag: number;
  type: { displayName?: string; name?: string } | null;
}

interface ReactCommit {
  at: number;
  editing: boolean;
  updates: string[];
}

declare global {
  interface Window {
    __largeDocumentReact?: {
      start(): void;
      finish(): { commits: ReactCommit[]; rendererCount: number };
    };
  }
}

/** Observe root commits in the production build. A React Profiler's callback is disabled there. */
export async function installReactCommitMeasurement(page: Page, editor: string): Promise<void> {
  await page.addInitScript((selector) => {
    let commits: ReactCommit[] | undefined;
    let rendererCount = 0;
    const previousHooks = new WeakMap<Fiber, Hook | null>();
    // React sets PerformedWork on a rendered function and bubbles it into its parents. Only
    // inspect rendered branches, and report changed state hooks, not their rerendered children.
    const performedWork = 1;
    function updatesIn(root: Fiber): string[] {
      const updates: string[] = [];
      const stack = [root];
      for (let fiber = stack.pop(); fiber !== undefined; fiber = stack.pop()) {
        if (fiber.subtreeFlags & performedWork) {
          for (let child = fiber.child; child !== null; child = child.sibling) {
            if ((child.flags | child.subtreeFlags) & performedWork) stack.push(child);
          }
        }
        // FunctionComponent and SimpleMemoComponent have hooks. Class fibers use the same
        // field for their state object, which is not a hook list.
        if (
          !(fiber.flags & performedWork) ||
          (fiber.tag !== 0 && fiber.tag !== 15) ||
          typeof fiber.type !== "function"
        ) {
          continue;
        }
        const type = fiber.type as { displayName?: string; name?: string };
        const name = type.displayName ?? type.name ?? "anonymous";
        let query: unknown;
        const changed: string[] = [];
        let before =
          previousHooks.get(fiber) ??
          (fiber.alternate === null ? undefined : previousHooks.get(fiber.alternate)) ??
          fiber.alternate?.memoizedState;
        previousHooks.set(fiber, fiber.memoizedState);
        if (fiber.alternate !== null) previousHooks.set(fiber.alternate, fiber.memoizedState);
        let index = 0;
        for (let hook = fiber.memoizedState; hook !== null; hook = hook.next) {
          const value = hook.memoizedState;
          if (value && typeof value === "object" && "getCurrentQuery" in value) {
            const observer = value as { getCurrentQuery(): { queryKey: unknown } };
            query = observer.getCurrentQuery().queryKey;
          }
          if (hook.queue && before && !Object.is(before.memoizedState, value)) {
            const fields = value && typeof value === "object" ? Object.keys(value).slice(0, 8) : [];
            const queryKey =
              query !== undefined && value && typeof value === "object" && "fetchStatus" in value
                ? ` ${JSON.stringify(query)}`
                : "";
            changed.push(`${index}:${fields.join("+") || typeof value}${queryKey}`);
          }
          before = before?.next;
          index++;
        }
        if (changed.length) {
          const props = Object.keys(fiber.memoizedProps ?? {})
            .slice(0, 8)
            .join("+");
          updates.push(`${name}(${props}) [${changed.join(",")}]`);
        }
      }
      return updates;
    }
    const hook = {
      supportsFiber: true,
      inject: () => ++rendererCount,
      onCommitFiberRoot: (_renderer: number, root: { current: Fiber }) => {
        if (commits === undefined) return;
        const at = performance.now();
        commits.push({
          at,
          editing: document.activeElement?.matches(selector) ?? false,
          updates: updatesIn(root.current),
        });
      },
      onCommitFiberUnmount: () => {},
    };
    Object.defineProperty(window, "__REACT_DEVTOOLS_GLOBAL_HOOK__", { value: hook });
    window.__largeDocumentReact = {
      start: () => {
        commits = [];
      },
      finish: () => {
        const result = commits ?? [];
        commits = undefined;
        return { commits: result, rendererCount };
      },
    };
  }, editor);
}
