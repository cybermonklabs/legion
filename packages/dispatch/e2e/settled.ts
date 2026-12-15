/** What the page shows, read once the page has settled on it, for a helper or a row whose next
 *  step depends on what the page shows.
 *
 * A branch on what the page shows reads that state after the page has settled on one of the
 * states it chooses between, never with one zero-wait probe such as `isVisible()`. A probe
 * answers at once, and a page that has not drawn its layout yet answers no to every question, so
 * the helper takes the wrong path and the row fails later, at a line that has nothing to do with
 * the branch. That is how "the rail row, the Agents row and the live view each unpin"
 * (`agent-rail.e2e.ts`) failed at a phone width: `openRail` asked whether the Menu control showed
 * while `/auth/whoami` was still pending and the page was `ShellSkeleton`, which has no Menu
 * control, so the sheet was never opened and the rail's rows read 0 for the whole wait after it.
 *
 * The probes are read inside one `expect.poll`, so each one is a read the poll retries until a
 * state holds, under the project's expect timeout, rather than one answer taken too early. Every
 * state is read in the same callback, because waiting for one of them alone costs its whole
 * timeout whenever the page is in another. The first state that shows wins, so the order is a
 * priority: two states can show at once, as the rail's Menu control does under its open sheet.
 *
 * A measurement has no list of states to choose between - a gap in pixels, the heights of a
 * toolbar's controls - so `settledValue` reads it until two reads a poll apart agree: the page
 * has come to rest on that answer, and a loop over it runs over a settled state.
 */

import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Locator, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";

/** The name of the first of `states` whose locator is visible, read until one is or the project's
 *  expect timeout ends. No page is passed: each locator already reads its own. `what` names what
 *  is read, for the failure, which names every state: `the rail: none of open sheet, closed
 *  sheet, column showed`. */
export async function settledState<Name extends string>(
  what: string,
  states: readonly (readonly [Name, Locator])[]
): Promise<Name> {
  const failure = `${what}: none of ${states.map(([name]) => name).join(", ")} showed`;
  let shown: Name | undefined;
  await expect
    .poll(
      async () => {
        for (const [name, locator] of states) {
          if (await locator.isVisible()) {
            shown = name;
            return true;
          }
        }
        return false;
      },
      // Playwright's own web-first retry schedule, so a page that draws early is read early.
      { intervals: [20, 50, 100, 100, 500], message: failure }
    )
    .toBe(true);
  // A poll whose row has already ended passes without reading, and leaves no state behind.
  if (shown === undefined) throw new Error(failure);
  return shown;
}

/** Whether the panel `control` opens is open, by the control's own `aria-expanded`, read once
 *  the page shows the control: a count taken while the page still loads finds no panel, and
 *  takes it for a shut one. `what` names the control, for the failure. */
export function expandedState(what: string, control: Locator): Promise<"open" | "shut"> {
  const page = control.page();
  return settledState(what, [
    ["open", control.and(page.locator('[aria-expanded="true"]'))],
    ["shut", control.and(page.locator('[aria-expanded="false"]'))],
  ]);
}

/** The bounds the click helpers below keep, in milliseconds. `clickBounds` holds the suite's, which
 *  every helper takes unless its caller passes others: `e2e/issue-details.diagnostic.stub.e2e.ts`
 *  passes shorter ones, so each of its rows meets the failure a bound ends in seconds rather than
 *  waits out the suite's. */
export interface ClickBounds {
  /** A real click's own action timeout. */
  readonly clickActionTimeoutMs: number;
  /** The deadline that starts with the helper's first click, which caps every later wait. */
  readonly deadlineMs: number;
  /** How long a click that may have sent its input is judged by its expected state. */
  readonly judgmentTimeoutMs: number;
  /** One read of a control's expected `aria-expanded` state. */
  readonly landingTimeoutMs: number;
  /** How long a wait runs between two probes, and the least time a probe or a retry may start
   *  with. */
  readonly preflightWindowMs: number;
  /** How long a probe waits for the page to answer before it names a stopped renderer. */
  readonly rendererProbeTimeoutMs: number;
}

// A busy renderer is not a stopped renderer. Each probe and real click is capped by the suite's
// expect timeout and the shared deadline.
export const clickBounds: ClickBounds = {
  clickActionTimeoutMs: expectTimeout,
  deadlineMs: 40_000,
  judgmentTimeoutMs: expectTimeout,
  landingTimeoutMs: 1_000,
  preflightWindowMs: 1_000,
  rendererProbeTimeoutMs: expectTimeout,
};

// The click watchdog always leaves Playwright 250 ms to report its own timeout, a click capped by
// the deadline included, and a state read's watchdog leaves its expect the same. Each is the time
// Playwright takes to report, not a bound of the wait, so no `ClickBounds` changes it.
const clickWatchdogMarginMs = 250;
const landingWatchdogMarginMs = 250;

/** How long a probe or a click may take: its own bound, capped by the time left before
 *  `deadline`. Less than one probe window counts as none. A watchdog capped to the deadline can
 *  fire a few milliseconds before `performance.now()` reaches it, and a probe given that remainder
 *  measures no silence, so it may not name a stopped renderer. */
function remainingTime(bounds: ClickBounds, deadline: number, timeoutMs: number): number {
  const left = Math.floor(deadline - performance.now());
  return left < bounds.preflightWindowMs ? 0 : Math.min(timeoutMs, left);
}

type Bounded<Value> =
  | { readonly state: "finished"; readonly value: Value }
  | { readonly state: "failed"; readonly error: unknown }
  | { readonly state: "timed-out" };

async function settlesWithin<Value>(
  action: Promise<Value>,
  timeoutMs: number
): Promise<Bounded<Value>> {
  const cancellation = new AbortController();
  // The watchdog ends an action whose renderer ignores Playwright's own deadline.
  const deadline = sleep(timeoutMs, { state: "timed-out" } as const, {
    signal: cancellation.signal,
  });
  try {
    return await Promise.race([
      action.then(
        (value) => ({ state: "finished", value }) as const,
        (error: unknown) => ({ error, state: "failed" }) as const
      ),
      deadline,
    ]);
  } finally {
    cancellation.abort();
  }
}

async function rendererProbe(page: Page, timeoutMs: number): Promise<Bounded<void>> {
  return settlesWithin(
    page.evaluate(() => 1 + 1).then(() => undefined),
    timeoutMs
  );
}

/** What `action`, a wait made before `what`'s click, answers. After each `preflightWindowMs` it
 *  has not settled in, the page must answer a probe, so a page that stops answering fails here
 *  rather than at the end of `action`'s own timeout. `settlesWithin` handles `action`'s rejection,
 *  so an action still pending when this throws leaves no unhandled rejection. */
async function waitBeforeClick<Value>(
  what: string,
  page: Page,
  action: Promise<Value>,
  bounds: ClickBounds
): Promise<Value> {
  let settled = await settlesWithin(action, bounds.preflightWindowMs);
  while (settled.state === "timed-out") {
    const probe = await rendererProbe(page, bounds.rendererProbeTimeoutMs);
    if (probe.state === "timed-out") {
      throw new Error(
        `${what}: the renderer stopped answering before its click; page.evaluate(() => 1 + 1) ` +
          `did not answer within ${bounds.rendererProbeTimeoutMs} ms`
      );
    }
    // A probe that fails, as when a navigation destroys its context, leaves the action to decide.
    settled = await settlesWithin(action, bounds.preflightWindowMs);
  }
  if (settled.state === "failed") throw settled.error;
  return settled.value;
}

/** Whether Playwright ended `click` before it sent its input, the one failed click a second
 *  click cannot double. Playwright 1.64.1 logs `performing click action` immediately before
 *  input dispatch, so only a timeout whose call log lacks that line proves that no input was
 *  sent that could arrive late. */
function endedBeforeDispatch(click: Bounded<void>): boolean {
  return (
    click.state === "failed" &&
    click.error instanceof Error &&
    click.error.name === "TimeoutError" &&
    click.error.message.includes("Call log:") &&
    !click.error.message.includes("performing click action")
  );
}

/** Clicks `control` within `completionTimeoutMs`, a budget the caller read from the deadline and
 *  found above one probe window, so every attempt it starts is a real click. Playwright's own
 *  actionability wait runs inside that budget. After each `preflightWindowMs` the click has not
 *  settled in, the page must answer a probe while a whole probe bound fits before `deadline`, so a
 *  renderer that stops before or after the click's input fails within one window and one probe.
 *  A probe the deadline would cut short could take a busy renderer for a stopped one, so from
 *  then on the click's own bound and the probe after it decide. */
async function boundedClick(
  what: string,
  control: Locator,
  bounds: ClickBounds,
  deadline: number,
  completionTimeoutMs: number
): Promise<Bounded<void>> {
  const page = control.page();
  const actionTimeoutMs = completionTimeoutMs - clickWatchdogMarginMs;
  const clickEnds = performance.now() + completionTimeoutMs;
  const clicking = control.click({ timeout: actionTimeoutMs });
  let click = await settlesWithin(
    clicking,
    Math.min(bounds.preflightWindowMs, completionTimeoutMs)
  );
  while (click.state === "timed-out" && performance.now() < clickEnds) {
    if (deadline - performance.now() >= bounds.rendererProbeTimeoutMs) {
      const probe = await rendererProbe(page, bounds.rendererProbeTimeoutMs);
      if (probe.state === "timed-out") {
        throw new Error(
          `${what}: the renderer stopped answering during its click; ` +
            `page.evaluate(() => 1 + 1) did not answer within ${bounds.rendererProbeTimeoutMs} ms`
        );
      }
      // A probe that fails, as when the click's own navigation destroys its context, leaves the
      // click to decide.
    }
    click = await settlesWithin(
      clicking,
      Math.max(0, Math.min(bounds.preflightWindowMs, Math.floor(clickEnds - performance.now())))
    );
  }
  if (click.state === "finished") return click;
  if (
    click.state === "failed" &&
    !(click.error instanceof Error && click.error.name === "TimeoutError")
  ) {
    throw click.error;
  }

  const probeTimeoutMs = remainingTime(bounds, deadline, bounds.rendererProbeTimeoutMs);
  if (probeTimeoutMs === 0) return click;
  const probe = await rendererProbe(page, probeTimeoutMs);
  if (probe.state === "timed-out") {
    throw new Error(
      `${what}: the renderer stopped answering during its click, which did not finish within ` +
        `${completionTimeoutMs} ms; page.evaluate(() => 1 + 1) did not answer within ` +
        `${probeTimeoutMs} ms`
    );
  }
  if (probe.state === "failed") {
    const reason = probe.error instanceof Error ? probe.error.message : String(probe.error);
    throw new Error(
      `${what}: the click did not finish and its page JavaScript probe failed: ${reason}`
    );
  }
  return click;
}

/** Clicks `control` and diagnoses a click that does not finish within `bounds.deadlineMs` (the
 *  suite's 40 s), a deadline that starts with the click. It makes no trial click first: the real
 *  click keeps Playwright's actionability wait inside its own bound, and a trial would pass the
 *  same checks once more before every click. Each wait keeps its own bound and the time left
 *  before that shared deadline.
 *  It clicks once more only when Playwright ended the first click before it sent its input. */
export async function clickWithRendererDiagnosis(
  what: string,
  control: Locator,
  bounds: ClickBounds = clickBounds
): Promise<void> {
  const deadline = performance.now() + bounds.deadlineMs;
  const clickCompletionTimeoutMs = bounds.clickActionTimeoutMs + clickWatchdogMarginMs;
  let clickBudgetMs = remainingTime(bounds, deadline, clickCompletionTimeoutMs);
  for (let attempt = 0; attempt < 2; attempt += 1) {
    const click = await boundedClick(what, control, bounds, deadline, clickBudgetMs);
    if (click.state === "finished") return;
    clickBudgetMs = remainingTime(bounds, deadline, clickCompletionTimeoutMs);
    if (attempt === 0 && endedBeforeDispatch(click) && clickBudgetMs > 0) continue;
    const reason =
      click.state === "failed" && click.error instanceof Error
        ? ` Playwright said: ${click.error.message}`
        : "";
    throw new Error(
      `${what}: the renderer answers, but the click did not finish` +
        `${attempt === 0 ? "" : " after one retry"}.${reason}`
    );
  }
}

/**
 * Clicks an `aria-expanded` control toward `expected`, but reports a renderer that stops
 * answering instead of spending the suite's full action timeout at the click.
 *
 * A click that may have sent its input is judged by `expected` until `bounds.judgmentTimeoutMs`
 * (the suite's expect timeout) or the shared deadline ends, whichever comes first, so a state
 * that arrives late still passes. A retry is sound only after Playwright ended the first action
 * before it sent its input (`endedBeforeDispatch`). One retry distinguishes a transient
 * pre-action delay from a stable fault. More retries hide that fault.
 */
export async function clickExpandedControl(
  what: string,
  control: Locator,
  expected: "open" | "shut",
  expectedElement: Locator = control,
  bounds: ClickBounds = clickBounds
): Promise<void> {
  const expectedAttribute = expected === "open" ? "true" : "false";
  const deadline = performance.now() + bounds.deadlineMs;
  const clickCompletionTimeoutMs = bounds.clickActionTimeoutMs + clickWatchdogMarginMs;
  let clickBudgetMs = remainingTime(bounds, deadline, clickCompletionTimeoutMs);
  for (let attempt = 0; attempt < 2; attempt += 1) {
    const click = await boundedClick(what, control, bounds, deadline, clickBudgetMs);
    const beforeDispatch = endedBeforeDispatch(click);
    // A click that Playwright ended before its input gets one window, then its retry.
    const judgedUntil = Math.min(
      deadline,
      performance.now() + (beforeDispatch ? 0 : bounds.judgmentTimeoutMs)
    );
    do {
      // Unlike a probe, a state read is right however short its window, so it has no floor.
      // Its timeout and watchdog come from one clock reading, so the watchdog is never shorter.
      const leftMs = Math.floor(deadline - performance.now());
      if (leftMs < 1) break;
      const reached = await settlesWithin(
        expect(expectedElement).toHaveAttribute("aria-expanded", expectedAttribute, {
          timeout: Math.min(bounds.landingTimeoutMs, leftMs),
        }),
        Math.min(bounds.landingTimeoutMs + landingWatchdogMarginMs, leftMs)
      );
      if (reached.state === "finished") return;

      // A completed click (or an earlier successful probe) does not prove the renderer is still
      // answering after the state check: a handler can schedule work that wedges it afterwards.
      const probeTimeoutMs = remainingTime(bounds, deadline, bounds.rendererProbeTimeoutMs);
      if (probeTimeoutMs === 0) break;
      const probe = await rendererProbe(control.page(), probeTimeoutMs);
      if (probe.state === "timed-out") {
        throw new Error(
          `${what}: the renderer stopped answering while checking ` +
            `aria-expanded="${expectedAttribute}"; page.evaluate(() => 1 + 1) did not answer within ` +
            `${probeTimeoutMs} ms`
        );
      }
      if (probe.state === "failed") {
        const reason = probe.error instanceof Error ? probe.error.message : String(probe.error);
        throw new Error(
          `${what}: the control's state could not be verified and its page JavaScript probe failed: ` +
            reason
        );
      }
    } while (performance.now() < judgedUntil);

    clickBudgetMs = remainingTime(bounds, deadline, clickCompletionTimeoutMs);
    if (beforeDispatch && attempt === 0 && clickBudgetMs > 0) continue;

    if (click.state === "finished") {
      throw new Error(
        `${what}: the renderer answered the click, but the control did not read ` +
          `aria-expanded="${expectedAttribute}" before its state-read wait ended`
      );
    }
    if (click.state === "failed") {
      const detail = click.error instanceof Error ? ` Playwright said: ${click.error.message}` : "";
      const dispatched =
        click.error instanceof Error && click.error.message.includes("performing click action");
      throw new Error(
        dispatched
          ? `${what}: the renderer answers, but the click still did not land after dispatch; ` +
              `the control did not reach aria-expanded="${expectedAttribute}" before its ` +
              `state-read wait ended.${detail}`
          : `${what}: the renderer answers, but the click still did not land` +
              (attempt === 0 ? "" : " after one retry") +
              ` because Playwright never dispatched it before its click wait ended.${detail}`
      );
    }
    throw new Error(
      `${what}: the renderer answers, but the click still did not land: it did not finish and the ` +
        `control did not reach aria-expanded="${expectedAttribute}" before its state-read wait ended`
    );
  }
}

export async function setExpanded(
  what: string,
  control: Locator,
  expected: "open" | "shut",
  expectedElement: Locator = control,
  bounds: ClickBounds = clickBounds
): Promise<void> {
  const shown = await waitBeforeClick(
    what,
    control.page(),
    expandedState(what, expectedElement),
    bounds
  );
  if (shown === expected) return;
  await clickExpandedControl(what, control, expected, expectedElement, bounds);
}

/** What `read` answers once two reads of it a poll apart agree, read until they do or the
 *  project's expect timeout ends: a page still laying itself out answers differently from one
 *  read to the next. The answers are compared as JSON, so `read` answers plain data. `what`
 *  names what is read, for the failure: `the tables' lines: two reads a poll apart never agreed`.
 *  `options` can set a measurement's polling intervals and timeout; omitted, both keep
 *  Playwright's defaults. */
export async function settledValue<Value>(
  what: string,
  read: () => Promise<Value>,
  options?: { intervals?: number[]; timeout?: number }
): Promise<Value> {
  const failure = `${what}: two reads a poll apart never agreed`;
  let last: { readonly json: string; readonly value: Value } | undefined;
  let agreed = false;
  await expect
    .poll(
      async () => {
        const value = await read();
        const json = JSON.stringify(value);
        agreed = last?.json === json;
        last = { json, value };
        return agreed;
      },
      { ...options, message: failure }
    )
    .toBe(true);
  // A poll whose row has already ended passes without reading, and leaves no answer behind.
  if (!agreed || last === undefined) throw new Error(failure);
  return last.value;
}

/** What `read` answers once one read finds the node it reads still on the page, read until one
 *  does or the project's expect timeout ends. `read` answers `null` when that node has left the
 *  page: the page drew a new one in its place, so the node is found again and read once more.
 *  Every other answer, `false` included, is handed back to the caller's own assertion, and a
 *  failed assertion is never retried here, because `read` asserts nothing. `what` names what is
 *  read, for the failure: `the card's decision text never stood on the page for one read`. */
export async function standingValue<Value>(
  what: string,
  read: () => Promise<Value | null>
): Promise<Value> {
  const failure = `${what} never stood on the page for one read`;
  let last: Value | null | undefined;
  await expect
    .poll(
      async () => {
        last = await read();
        return last;
      },
      { message: failure }
    )
    .not.toBeNull();
  // A poll whose row has already ended passes without reading, and leaves no answer behind.
  if (last === undefined || last === null) throw new Error(failure);
  return last;
}
