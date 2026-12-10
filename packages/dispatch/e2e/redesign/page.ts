import { expect, type Locator, type Page, type Request, type Route } from "@playwright/test";
import {
  type CanonicalFixture,
  PendingCapability,
  type Readback,
  type ScenarioFixture,
  type ScenarioSource,
  type View,
} from "./scenario-types";

export const root = (page: Page) => page.locator("[data-issue-page]");
export const rows = (page: Page) => root(page).locator("[data-node-row]");
export function row(page: Page, id: string): Locator {
  return rows(page).and(page.locator(`[data-node-id=${JSON.stringify(id)}]`));
}
export const words = (node: Locator) => node.locator("[data-node-words]").first();
export const viewPath = (key: string, view: View) => `/issues/${key}/${view}?issue_page=new`;

export async function openView(page: Page, fixture: ScenarioFixture, view: View): Promise<void> {
  await page.goto(viewPath(fixture.key, view));
  await expect(root(page)).toHaveCount(1);
  await expect(page.getByTestId("issue-column")).toBeVisible();
}

/** Runtime failures are errors; a genuinely absent capability is explicitly pending, never passed. */
export async function requireCapability(page: Page, source: ScenarioSource, number: number): Promise<void> {
  const evidence = source.capabilities[number];
  const probe = await page.request.get(evidence?.path ?? "/api/v1/schema/blocks");
  if (probe.status() >= 500 || probe.status() === 401 || probe.status() === 403) {
    throw new Error(`capability row ${number} probe failed: ${probe.status()} ${await probe.text()}`);
  }
  let ready = evidence !== undefined && probe.ok();
  if (ready && evidence !== undefined) {
    const health = await page.request.get("/healthz");
    expect(health.ok(), "capability probe cannot read the serving head").toBe(true);
    const served = await health.json();
    let value: unknown = await probe.json();
    for (const key of evidence.property) {
      value = typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
    }
    ready = JSON.stringify(value) === JSON.stringify(evidence.expected)
      && served.commit === evidence.testedHead
      && evidence.carryingCommits.length > 0 && evidence.readyCases.length > 0;
  }
  await source.record(`capability-${number}`, { evidence: evidence ?? null, ready, status: probe.status() });
  if (!ready) throw new PendingCapability(number);
}

/** Both contexts are configured explicitly by the caller; one trusted input is witnessed here. */
export async function recordInput(page: Page, source: ScenarioSource): Promise<void> {
  expect(page.viewportSize()).toEqual({ width: source.surface.width, height: source.surface.height });
  const capability = await page.evaluate(() => ({
    coarse: matchMedia("(pointer: coarse)").matches,
    fine: matchMedia("(pointer: fine)").matches,
    maxTouchPoints: navigator.maxTouchPoints,
  }));
  expect(capability.coarse).toBe(source.surface.hasTouch);
  expect(capability.fine).toBe(!source.surface.hasTouch);
  expect(capability.maxTouchPoints > 0).toBe(source.surface.hasTouch);
  await page.evaluate(() => {
    document.addEventListener("pointerdown", (event) => {
      document.documentElement.dataset.redesignInput = JSON.stringify({ trusted: event.isTrusted, pointer: event.pointerType });
    }, { once: true, capture: true });
  });
  const header = page.getByTestId("issue-header");
  if (source.surface.hasTouch) await header.tap({ position: { x: 4, y: 4 } });
  else await header.click({ position: { x: 4, y: 4 } });
  const input = await page.evaluate(() => JSON.parse(document.documentElement.dataset.redesignInput ?? "null"));
  expect(input).toEqual({ trusted: true, pointer: source.surface.hasTouch ? "touch" : "mouse" });
  await source.record("input-capability", { ...capability, ...source.surface, input });
}

export async function press(page: Page, source: ScenarioSource, target: Locator): Promise<void> {
  if (source.surface.hasTouch) await target.tap();
  else await target.click();
}

export async function parentOf(page: Page, id: string): Promise<string | null | undefined> {
  return rows(page).evaluateAll((nodes, wanted) => {
    const index = nodes.findIndex((node) => node.getAttribute("data-node-id") === wanted);
    const node = nodes[index];
    if (node === undefined) return undefined;
    const level = Number(node.getAttribute("aria-level"));
    for (let before = index - 1; before >= 0; before -= 1) {
      const candidate = nodes[before];
      if (Number(candidate?.getAttribute("aria-level")) === level - 1) return candidate?.getAttribute("data-node-id");
    }
    return null;
  }, id);
}

export async function wholeText(target: Locator, expected: string): Promise<void> {
  await expect(target).toHaveText(expected.replace(/\s+/g, " ").trim(), { useInnerText: true });
  const clipped = await target.evaluate((element) => {
    const style = getComputedStyle(element);
    return { clamp: style.webkitLineClamp, height: element.clientHeight, scroll: element.scrollHeight };
  });
  expect(clipped.clamp).toMatch(/^(none|0)$/);
  expect(clipped.scroll).toBeLessThanOrEqual(clipped.height + 1);
}

export async function openActualDocument(page: Page, source: ScenarioSource, fixture: ScenarioFixture): Promise<void> {
  await openView(page, fixture, "documents");
  const link = root(page).getByRole("link", { name: fixture.resource.name, exact: true });
  await expect(link, "Documents lists the actual resource").toHaveCount(1);
  await press(page, source, link);
  await expect(page.locator('[contenteditable="true"]')).toHaveCount(1);
}

export async function chooseAnswer(page: Page, source: ScenarioSource, askId: string): Promise<void> {
  const packet = row(page, askId);
  await expect(packet.getByRole("radio", { name: "Amber", exact: true }), "the shared ask offers its actual options").toBeVisible();
  await press(page, source, packet.getByRole("radio", { name: "Amber", exact: true }));
  await press(page, source, packet.getByRole("button", { name: "Answer", exact: true }));
}

export async function expectInboxAsk(page: Page, fixture: ScenarioFixture, askId: string, selected: string): Promise<void> {
  await page.goto("/");
  await expect(page.locator(`[data-inbox-row="${askId}"]`), "answered ask leaves the open Inbox list").toHaveCount(0);
  await page.goto("/answers");
  await expect(page.getByRole("main"), "Inbox Answered-by-you view shows the same answered item").toContainText(selected);
  const asks = await page.request.get(`/api/v1/issues/${fixture.key}/asks`);
  expect(asks.ok()).toBe(true);
}

/** Hold a real request, then forward it without replacing its status, body or headers. */
export async function holdRequest(
  page: Page,
  path: string | RegExp,
  method = "GET"
): Promise<{
  arrived: Promise<Request>;
  release(): void;
  dispose(): Promise<void>;
  requests: Request[];
}> {
  const gate = Promise.withResolvers<void>();
  const first = Promise.withResolvers<Request>();
  const requests: Request[] = [];
  const handler = async (route: Route) => {
    const request = route.request();
    if (request.method() !== method) {
      await route.continue();
      return;
    }
    requests.push(request);
    first.resolve(request);
    await gate.promise;
    await route.continue();
  };
  await page.route(path, handler);
  return {
    arrived: first.promise,
    release: gate.resolve,
    requests,
    async dispose() {
      gate.resolve();
      await page.unroute(path, handler);
    },
  };
}

export async function readProperty(
  source: ScenarioSource,
  read: Readback
): Promise<unknown> {
  let value = await source.request<unknown>("GET", read.path);
  for (const key of read.property) {
    if (typeof value !== "object" || value === null || !Reflect.has(value, key)) {
      throw new Error(`canonical read ${read.path} has no property ${read.property.join(".")}`);
    }
    value = Reflect.get(value, key);
  }
  return value;
}

export function canonicalFixture(
  fixture: ScenarioFixture
): CanonicalFixture {
  if (fixture.canonical === undefined) {
    throw new Error("ready canonical capability requires its real captured fixture manifest");
  }
  return fixture.canonical;
}

export async function onScreen(page: Page, target: Locator): Promise<void> {
  await expect(target).toBeFocused();
  await expect(target).toBeInViewport();
  const box = await target.boundingBox();
  expect(box, "focused node has a rendered box").not.toBeNull();
  if (box === null) throw new Error("focused node has no box");
  expect(box.y).toBeLessThan(page.viewportSize()?.height ?? 0);
}
