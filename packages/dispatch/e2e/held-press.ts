import { randomUUID } from "node:crypto";

import type { ElementHandle } from "@playwright/test";

import { expect, type Locator, type Page, type Request, type Route } from "./test";

interface HeldRequests {
  count(): number;
  release(): Promise<void>;
}

/** Hold every matching request, including any duplicate sent by the second key press. */
export async function holdRequests(
  page: Page,
  method: string,
  url: RegExp,
  matches: (request: Request) => boolean = () => true
): Promise<HeldRequests> {
  const gate = Promise.withResolvers<void>();
  let sent = 0;
  const handler = async (route: Route) => {
    if (route.request().method() === method && matches(route.request())) {
      sent += 1;
      await gate.promise;
    }
    await route.fallback();
  };
  await page.route(url, handler);
  await untilRoutesSeeRequests(page);
  return {
    count: () => sent,
    release: async () => {
      gate.resolve();
      await page.unroute(url, handler);
    },
  };
}

/**
 * Resolves once a request of `page` reaches its routes. Chromium starts pausing a page's requests
 * for interception a moment after the page's first route is added, or the first after its last
 * was removed, and Playwright reports no request Chromium did not pause, neither to a route nor as
 * a `request` event: a press made within that moment sends its request past every route unseen.
 * A request of the page's own that a route answers shows the moment has passed.
 */
export async function untilRoutesSeeRequests(page: Page): Promise<void> {
  const deadline = Date.now() + 5_000;
  for (let probes = 1; ; probes += 1) {
    const path = `/__e2e-route-probe/${randomUUID()}`;
    const probe = (url: URL) => url.pathname === path;
    let reached = false;
    const answer = async (route: Route) => {
      reached = true;
      await route.fulfill({ status: 204 });
    };
    await page.route(probe, answer);
    try {
      await page.evaluate(async (probePath) => {
        await fetch(probePath).catch(() => undefined);
      }, path);
    } finally {
      await page.unroute(probe, answer);
    }
    if (reached) return;
    if (Date.now() > deadline) {
      throw new Error(`no request of the page reached its routes after ${probes} probes`);
    }
  }
}

/** Read the same element before and after the press, even if its accessible name changes. */
export async function captureControl(control: Locator, label: string) {
  await expect(control, `${label}: control is visible before pressing it`).toBeVisible();
  return control.elementHandle();
}

/** Name the current holder by its ARIA role and name, or by its DOM tag and label. */
async function describeFocus(target: ElementHandle | Locator): Promise<string> {
  const scope = "page" in target ? target.page() : await target.ownerFrame();
  if (scope === null) return "focus unavailable";

  // This read supplies the fallback for the failure report, not the assertion's result.
  const fallback = await scope
    .evaluate(() => {
      const node = document.activeElement;
      if (node === null) return "none";
      if (node === document.body) return "BODY";
      const label = node.getAttribute("aria-label");
      const testId = node.getAttribute("data-testid");
      if (label) return `${node.tagName} ${JSON.stringify(label)}`;
      if (testId) return `${node.tagName}[data-testid=${JSON.stringify(testId)}]`;
      return node.tagName;
    })
    .catch(() => "focus unavailable");
  if (fallback === "BODY" || fallback === "none") return fallback;

  // A role-less holder can be omitted from the tree. Use only a node marked active.
  const focused = scope.locator("*:focus");
  const nodes: { active?: boolean; name?: string; ref?: string; role: string }[] = await focused
    .ariaSnapshotJSON({ depth: 1, mode: "ai", timeout: 100 })
    .catch(() => []);
  const holder = nodes.find((node) => node.active);
  if (!holder) return fallback;
  if (holder.name) return `${holder.role} ${JSON.stringify(holder.name)}`;
  if (holder.role === "generic") return fallback;
  if (!holder.ref) return holder.role;

  // AI mode can move a name from the node to its text children. Read default mode on
  // the same holder, only if it is still focused; a new role-less holder may show its children.
  const namedNodes: { name?: string; role: string }[] = await focused
    .and(scope.locator(`aria-ref=${holder.ref}`))
    .ariaSnapshotJSON({ depth: 1, timeout: 100 })
    .catch(() => []);
  const named = namedNodes[0];
  return named?.role === holder.role && named.name
    ? `${holder.role} ${JSON.stringify(named.name)}`
    : holder.role;
}

/**
 * With `expected`, read focus once and use the label as the expected value. `soft`
 * makes that assertion nonfatal. Describe the holder only after a mismatch.
 * With `timeout`, poll for the target. If the poll fails, describe the holder once
 * and throw the poll failure even if focus has since arrived.
 */
export async function expectFocus(
  target: ElementHandle | Locator,
  options:
    | { message: string; expected: string; soft?: boolean; timeout?: never }
    | { message: string; timeout: number; expected?: never; soft?: never }
) {
  const focusTarget: { evaluate(check: (node: Node) => boolean): Promise<boolean> } = target;
  const targetHasFocus = () => focusTarget.evaluate((node) => node === document.activeElement);
  const { message, timeout } = options;

  if (timeout !== undefined) {
    try {
      await expect.poll(targetHasFocus, { message, timeout }).toBe(true);
    } catch (error) {
      if (!(error instanceof Error)) throw error;
      const actual = await describeFocus(target);
      throw new Error(`${error.message}\nFocus after the poll: ${actual}`, { cause: error });
    }
    return;
  }

  const { expected, soft } = options;
  // A held press checks this instant; a later focus change cannot rescue it.
  const actual = (await targetHasFocus()) ? expected : await describeFocus(target);
  (soft ? expect.soft : expect)(actual, message).toBe(expected);
}

/** Wait for rendering and let a request started by the key reach the route handler. */
export function afterPress(page: Page): Promise<void> {
  return page.evaluate(() => {
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frame.resolve()));
    return frame.promise;
  });
}

export async function expectHeld(
  control: ElementHandle,
  label: string,
  busy: RegExp,
  busyIn?: Locator | "description"
) {
  const state = await control.evaluate((node) => {
    if (!(node instanceof HTMLElement)) throw new Error("Expected an HTML control");
    return {
      ariaDisabled: node.getAttribute("aria-disabled"),
      description: node.getAttribute("aria-description"),
      disabled: node.matches(":disabled"),
      words: [node.getAttribute("aria-label"), node.innerText].filter(Boolean).join(" "),
    };
  });
  expect.soft(state.disabled, `${label}: must not be natively disabled`).toBe(false);
  expect
    .soft(state.ariaDisabled, `${label}: must have aria-disabled while its request runs`)
    .toBe("true");
  if (busyIn === undefined) {
    expect.soft(state.words, `${label}: its own text or name must say it is busy`).toMatch(busy);
  } else if (busyIn === "description") {
    expect
      .soft(state.description, `${label}: its accessible description must say it is busy`)
      .toMatch(busy);
  } else {
    expect
      .soft(await busyIn.allTextContents(), `${label}: its form or row must say it is busy`)
      .toEqual(expect.arrayContaining([expect.stringMatching(busy)]));
  }
}

export async function expectRetainedFocus(control: ElementHandle, label: string) {
  await expectFocus(control, {
    expected: "pressed control",
    message: `${label}: focus must remain on the control`,
    soft: true,
  });
}

export async function pressHeld(
  page: Page,
  locator: Locator,
  held: HeldRequests,
  {
    label,
    busy,
    busyIn,
    key = "Enter",
  }: { label: string; busy: RegExp; busyIn?: Locator | "description"; key?: string }
) {
  await expect(locator, `${label}: control is enabled before pressing it`).toBeEnabled();
  const control = await captureControl(locator, label);
  await control.focus();
  await expectFocus(control, {
    expected: "pressed control",
    message: `${label}: focus before the press`,
  });
  await page.keyboard.press(key);
  await expect.poll(held.count, { message: `${label}: first press must send one request` }).toBe(1);
  await afterPress(page);
  await expectRetainedFocus(control, `${label} while its request runs`);
  await expectHeld(control, label, busy, busyIn);
  await page.keyboard.press(key);
  await afterPress(page);
  expect.soft(held.count(), `${label}: second press must not send another request`).toBe(1);
  await expectRetainedFocus(control, `${label} after its second press`);
}
