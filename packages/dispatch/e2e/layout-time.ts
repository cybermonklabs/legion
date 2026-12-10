import type { Page } from "@playwright/test";

/** The page's handle on the time `fixLayoutTime` fixed, in the document it runs in. */
interface LayoutTimeWindow extends Window {
  __layoutTime?: { set(time: number): void };
}

/**
 * Fixes the page's `Date` at `time` in every document of the page's context: `Date.now()`,
 * `new Date()` and `Date()` read it, and every other use of `Date` is the browser's own. Timers,
 * animation frames and `performance.now()` stay the browser's own.
 *
 * Playwright's clock (`page.clock.setFixedTime`) fixes the date too, but it runs every timer of
 * the page itself, one at a time, and waits for one real `setTimeout` after each (Playwright
 * 1.64.1, `_callFirstTimer`). A page that sets timers faster than that falls behind: on the
 * `issue-document-new` route the page sets a TanStack Query notification timer for each render of
 * a component that reads a query, up to 1,000 a second while a reader acts, and the clock's queue
 * grew to 5,219 timers, the first 3.2 s late. Every timer of the page waited behind them: a query
 * read that answered in 16 ms drew 8.6 s later, and a press's drawer opened after 15 s.
 */
export async function fixLayoutTime(page: Page, time: number): Promise<void> {
  await page.context().addInitScript((at: number) => {
    const NativeDate = Date;
    let now = at;
    function FixedDate(this: unknown, ...args: unknown[]): Date | string {
      if (new.target === undefined) return new NativeDate(now).toString();
      return Reflect.construct(NativeDate, args.length === 0 ? [now] : args, new.target) as Date;
    }
    Object.setPrototypeOf(FixedDate, NativeDate);
    FixedDate.prototype = NativeDate.prototype;
    Object.defineProperty(FixedDate, "now", { value: () => now });
    Object.defineProperty(window, "Date", { configurable: true, value: FixedDate, writable: true });
    Object.defineProperty(window, "__layoutTime", {
      value: {
        set: (next: number) => {
          now = next;
        },
      },
    });
  }, time);
}

/** Moves the time `fixLayoutTime` fixed to `time`, in the page's current document only: the next
 *  document the page loads starts at the fixed time again. */
export async function moveLayoutTime(page: Page, time: number): Promise<void> {
  await page.evaluate((next) => {
    const handle = (window as LayoutTimeWindow).__layoutTime;
    if (handle === undefined) throw new Error("moveLayoutTime: the page's time is not fixed");
    handle.set(next);
  }, time);
}
