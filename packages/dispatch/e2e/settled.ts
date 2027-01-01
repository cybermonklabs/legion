import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Locator, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";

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
      { intervals: [20, 50, 100, 100, 500], message: failure }
    )
    .toBe(true);
  if (shown === undefined) throw new Error(failure);
  return shown;
}

export function expandedState(what: string, control: Locator): Promise<"open" | "shut"> {
  const page = control.page();
  return settledState(what, [
    ["open", control.and(page.locator('[aria-expanded="true"]'))],
    ["shut", control.and(page.locator('[aria-expanded="false"]'))],
  ]);
}

export interface ClickBounds {
  readonly clickActionTimeoutMs: number;
  readonly judgmentTimeoutMs: number;
  readonly landingTimeoutMs: number;
  readonly postTrialTimeoutMs: number;
  readonly preflightWindowMs: number;
  readonly rendererProbeTimeoutMs: number;
}

export const clickBounds: ClickBounds = {
  clickActionTimeoutMs: expectTimeout,
  judgmentTimeoutMs: expectTimeout,
  landingTimeoutMs: 1_000,
  postTrialTimeoutMs: 40_000,
  preflightWindowMs: 1_000,
  rendererProbeTimeoutMs: expectTimeout,
};

const clickWatchdogMarginMs = 250;
const landingWatchdogMarginMs = 250;

function remainingTime(bounds: ClickBounds, deadline: number, timeoutMs: number): number {
  const left = Math.floor(deadline - performance.now());
  return left < bounds.preflightWindowMs ? 0 : Math.min(timeoutMs, left);
}

export type Bounded<Value> =
  | { readonly state: "finished"; readonly value: Value }
  | { readonly state: "failed"; readonly error: unknown }
  | { readonly state: "timed-out" };

export async function settlesWithin<Value>(
  action: Promise<Value>,
  timeoutMs: number
): Promise<Bounded<Value>> {
  const cancellation = new AbortController();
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
    settled = await settlesWithin(action, bounds.preflightWindowMs);
  }
  if (settled.state === "failed") throw settled.error;
  return settled.value;
}

function endedBeforeDispatch(click: Bounded<void>): boolean {
  return (
    click.state === "failed" &&
    click.error instanceof Error &&
    click.error.name === "TimeoutError" &&
    click.error.message.includes("Call log:") &&
    !click.error.message.includes("performing click action")
  );
}

async function boundedClick(
  what: string,
  control: Locator,
  bounds: ClickBounds,
  deadline: number,
  completionTimeoutMs: number
): Promise<Bounded<void>> {
  const page = control.page();
  const actionTimeoutMs = completionTimeoutMs - clickWatchdogMarginMs;
  const click = await settlesWithin(
    control.click({ timeout: actionTimeoutMs }),
    completionTimeoutMs
  );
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
      `${what}: the renderer stopped answering after its click did not finish within ` +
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

export async function clickWithRendererDiagnosis(
  what: string,
  control: Locator,
  bounds: ClickBounds = clickBounds
): Promise<void> {
  await waitBeforeClick(what, control.page(), control.click({ trial: true }), bounds);
  const deadline = performance.now() + bounds.postTrialTimeoutMs;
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

export async function clickExpandedControl(
  what: string,
  control: Locator,
  expected: "open" | "shut",
  expectedElement: Locator = control,
  bounds: ClickBounds = clickBounds
): Promise<void> {
  const expectedAttribute = expected === "open" ? "true" : "false";
  await waitBeforeClick(what, control.page(), control.click({ trial: true }), bounds);
  const deadline = performance.now() + bounds.postTrialTimeoutMs;
  const clickCompletionTimeoutMs = bounds.clickActionTimeoutMs + clickWatchdogMarginMs;
  let clickBudgetMs = remainingTime(bounds, deadline, clickCompletionTimeoutMs);
  for (let attempt = 0; attempt < 2; attempt += 1) {
    const click = await boundedClick(what, control, bounds, deadline, clickBudgetMs);
    const beforeDispatch = endedBeforeDispatch(click);
    const judgedUntil = Math.min(
      deadline,
      performance.now() + (beforeDispatch ? 0 : bounds.judgmentTimeoutMs)
    );
    do {
      const leftMs = Math.floor(deadline - performance.now());
      if (leftMs < 1) break;
      const reached = await settlesWithin(
        expect(expectedElement).toHaveAttribute("aria-expanded", expectedAttribute, {
          timeout: Math.min(bounds.landingTimeoutMs, leftMs),
        }),
        Math.min(bounds.landingTimeoutMs + landingWatchdogMarginMs, leftMs)
      );
      if (reached.state === "finished") return;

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
  if (!agreed || last === undefined) throw new Error(failure);
  return last.value;
}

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
  if (last === undefined || last === null) throw new Error(failure);
  return last;
}

export async function atRest(
  what: string,
  places: () => Promise<readonly number[]>
): Promise<readonly number[]> {
  let last: readonly number[] = [];
  await expect
    .poll(
      async () => {
        const before = last;
        last = await places();
        return before.length > 0 && last.every((place, at) => place === before[at]);
      },
      { intervals: [100], message: `${what} did not come to rest` }
    )
    .toBe(true);
  return last;
}

export function topsOf(...elements: readonly Locator[]): Promise<readonly number[]> {
  return Promise.all(
    elements.map((element) =>
      element.evaluate((drawn) => Math.round(drawn.getBoundingClientRect().top))
    )
  );
}
