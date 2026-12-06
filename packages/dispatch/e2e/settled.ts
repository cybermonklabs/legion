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
 *
 * A settled click does more: it waits for ordinary actionability first, then separates a renderer
 * that stops processing input from a click whose responsive page does not reach its expected state.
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

// A click first waits for actionability with a trial click, on the suite's 45-second action
// timeout. After each second the trial still waits, the page must answer a JavaScript probe.
// The click itself then gets 1 s, which distinguishes a stalled input handler, with 250 ms for
// each client/server timeout to report before its watchdog, and a 1 s probe after it.
// A click that may have sent its input is judged by its expected state up to the suite's expect
// timeout (`expectTimeout`), read in windows of 1 s with a 1 s probe after each missed window.
const preflightWindowMs = 1_000;
// Before its click a page can still be running its own first render, so the probe made while
// the trial click waits gets 5 s, not the 1 s of a probe made after the click.
const preflightProbeTimeoutMs = 5_000;
const clickActionTimeoutMs = 1_000;
const clickCompletionTimeoutMs = 1_250;
const rendererProbeTimeoutMs = 1_000;
const landingTimeoutMs = 1_000;
const landingCompletionTimeoutMs = 1_250;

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

/** Whether Playwright ended `click` before it sent its input, the one failed click a second
 *  click cannot double. Playwright 1.64.1 logs `performing click action` immediately before
 *  input dispatch (playwright-core/lib/server/dom.ts), so only a timeout whose call log lacks
 *  that line proves that no input was sent that could arrive late. */
function endedBeforeDispatch(click: Bounded<void>): boolean {
  return (
    click.state === "failed" &&
    click.error instanceof Error &&
    click.error.name === "TimeoutError" &&
    click.error.message.includes("Call log:") &&
    !click.error.message.includes("performing click action")
  );
}

async function boundedClick(what: string, control: Locator): Promise<Bounded<void>> {
  const page = control.page();
  // Do the normal actionability wait before the short input bound: a page still drawing its
  // control is not a renderer that stopped handling a click. A page that stops answering during
  // that wait fails here, not at the suite's action timeout. `settlesWithin` handles the trial's
  // rejection, so a trial still pending when this throws leaves no unhandled rejection.
  const trial = control.click({ trial: true });
  let actionable = await settlesWithin(trial, preflightWindowMs);
  while (actionable.state === "timed-out") {
    const probe = await rendererProbe(page, preflightProbeTimeoutMs);
    if (probe.state === "timed-out") {
      throw new Error(
        `${what}: the renderer stopped answering before its click; page.evaluate(() => 1 + 1) ` +
          `did not answer within ${preflightProbeTimeoutMs} ms`
      );
    }
    // A probe that fails, as when a navigation destroys its context, leaves the trial to decide.
    actionable = await settlesWithin(trial, preflightWindowMs);
  }
  if (actionable.state === "failed") throw actionable.error;

  const click = await settlesWithin(
    control.click({ timeout: clickActionTimeoutMs }),
    clickCompletionTimeoutMs
  );
  if (click.state === "finished") return click;
  if (
    click.state === "failed" &&
    !(click.error instanceof Error && click.error.name === "TimeoutError")
  ) {
    throw click.error;
  }

  const probe = await rendererProbe(page, rendererProbeTimeoutMs);
  if (probe.state === "timed-out") {
    throw new Error(
      `${what}: the renderer stopped answering after its click did not finish within ` +
        `${clickCompletionTimeoutMs} ms; page.evaluate(() => 1 + 1) did not answer within ` +
        `${rendererProbeTimeoutMs} ms`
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

/** Clicks a control with a short bound that identifies whether a renderer stopped answering.
 *  It clicks once more only when Playwright ended the first click before it sent its input. */
export async function clickWithRendererDiagnosis(what: string, control: Locator): Promise<void> {
  for (let attempt = 0; attempt < 2; attempt += 1) {
    const click = await boundedClick(what, control);
    if (click.state === "finished") return;
    if (attempt === 0 && endedBeforeDispatch(click)) continue;
    const reason =
      click.state === "failed" && click.error instanceof Error
        ? ` Playwright said: ${click.error.message}`
        : "";
    throw new Error(
      `${what}: the renderer answers, but the click did not finish within ` +
        `${clickCompletionTimeoutMs} ms${attempt === 0 ? "" : " after one retry"}.${reason}`
    );
  }
}

/**
 * Clicks an `aria-expanded` control toward `expected`, but reports a renderer that stops
 * answering instead of spending the suite's full action timeout at the click.
 *
 * A click that may have sent its input is judged by `expected` until the suite's expect timeout
 * ends, so a state that arrives late still passes. A retry is sound only after Playwright ended
 * the first action before it sent its input (`endedBeforeDispatch`). One retry distinguishes a
 * transient pre-action delay from a stable fault. More retries hide that fault.
 */
export async function clickExpandedControl(
  what: string,
  control: Locator,
  expected: "open" | "shut",
  expectedElement: Locator = control
): Promise<void> {
  const expectedAttribute = expected === "open" ? "true" : "false";
  for (let attempt = 0; attempt < 2; attempt += 1) {
    const click = await boundedClick(what, control);
    const beforeDispatch = endedBeforeDispatch(click);
    // A click that Playwright ended before its input gets one window, then its retry.
    const judgedUntil = performance.now() + (beforeDispatch ? 0 : expectTimeout);
    do {
      const reached = await settlesWithin(
        expect(expectedElement).toHaveAttribute("aria-expanded", expectedAttribute, {
          timeout: landingTimeoutMs,
        }),
        landingCompletionTimeoutMs
      );
      if (reached.state === "finished") return;

      // A completed click (or an earlier successful probe) does not prove the renderer is still
      // answering after the state check: a handler can schedule work that wedges it afterwards.
      const probe = await rendererProbe(control.page(), rendererProbeTimeoutMs);
      if (probe.state === "timed-out") {
        throw new Error(
          `${what}: the renderer stopped answering while checking ` +
            `aria-expanded="${expectedAttribute}"; page.evaluate(() => 1 + 1) did not answer within ` +
            `${rendererProbeTimeoutMs} ms`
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

    if (beforeDispatch && attempt === 0) continue;

    if (click.state === "finished") {
      throw new Error(
        `${what}: the renderer answered the click, but the control did not read ` +
          `aria-expanded="${expectedAttribute}" within ${expectTimeout} ms`
      );
    }
    if (click.state === "failed") {
      const detail = click.error instanceof Error ? ` Playwright said: ${click.error.message}` : "";
      const dispatched =
        click.error instanceof Error && click.error.message.includes("performing click action");
      throw new Error(
        dispatched
          ? `${what}: the renderer answers, but the click still did not land after dispatch; ` +
              `the control did not reach aria-expanded="${expectedAttribute}" within ` +
              `${expectTimeout} ms.${detail}`
          : `${what}: the renderer answers, but the click still did not land` +
              (attempt === 0 ? "" : " after one retry") +
              ` because Playwright never dispatched it within ${clickActionTimeoutMs} ms.${detail}`
      );
    }
    throw new Error(
      `${what}: the renderer answers, but the click still did not land: it did not finish and the ` +
        `control did not reach aria-expanded="${expectedAttribute}" within ${expectTimeout} ms`
    );
  }
}

/** Moves an `aria-expanded` control to `expected` only when it does not already show that state. */
export async function setExpanded(
  what: string,
  control: Locator,
  expected: "open" | "shut",
  expectedElement: Locator = control
): Promise<void> {
  if ((await expandedState(what, expectedElement)) === expected) return;
  await clickExpandedControl(what, control, expected, expectedElement);
}

/** What `read` answers once two reads of it a poll apart agree, read until they do or the
 *  project's expect timeout ends: a page still laying itself out answers differently from one
 *  read to the next. The answers are compared as JSON, so `read` answers plain data. `what`
 *  names what is read, for the failure: `the tables' lines: two reads a poll apart never agreed`. */
export async function settledValue<Value>(
  what: string,
  read: () => Promise<Value>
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
      { message: failure }
    )
    .toBe(true);
  // A poll whose row has already ended passes without reading, and leaves no answer behind.
  if (!agreed || last === undefined) throw new Error(failure);
  return last.value;
}
