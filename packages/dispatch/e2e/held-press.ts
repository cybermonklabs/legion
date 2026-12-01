import type { ElementHandle, Frame } from "@playwright/test";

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
  return {
    count: () => sent,
    release: async () => {
      gate.resolve();
      await page.unroute(url, handler);
    },
  };
}

/** Read the same element before and after the press, even if its accessible name changes. */
export async function captureControl(control: Locator, label: string) {
  await expect(control, `${label}: control is visible before pressing it`).toBeVisible();
  return control.elementHandle();
}

/** Describe an unexpected focus holder without changing the focus assertion. */
export async function describeFocus(scope: Frame | Page | null, tag: string): Promise<string> {
  if (tag === "BODY" || tag === "none" || scope === null) return tag;
  // Focus may move between reads. Keep the original tag if the snapshot is unavailable.
  const snapshot = await scope
    .locator("*:focus")
    .ariaSnapshot({ timeout: 100 })
    .catch(() => "");
  return snapshot.split("\n", 1)[0]?.replace(/^- |:$/g, "") || tag;
}

async function activeElement(control: ElementHandle): Promise<string> {
  // This instant's focus decides only whether to describe a mismatch.
  const focus = await control.evaluate((node) =>
    document.activeElement === node
      ? "pressed control"
      : (document.activeElement?.tagName ?? "none")
  );
  return focus === "pressed control" ? focus : describeFocus(await control.ownerFrame(), focus);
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
  expect
    .soft(await activeElement(control), `${label}: focus must remain on the control`)
    .toBe("pressed control");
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
  expect(await activeElement(control), `${label}: focus before the press`).toBe("pressed control");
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
