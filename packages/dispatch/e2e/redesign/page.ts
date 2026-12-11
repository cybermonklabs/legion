import { expect, type Locator, type Page, type Request, type Route } from "@playwright/test";
import {
  type CanonicalFixture,
  type ExpectedNode,
  type OutlineRead,
  PendingCapability,
  type Readback,
  type ScenarioFixture,
  type ScenarioSource,
  type View,
} from "./scenario-types";

type RendererNode = Pick<ExpectedNode, "id" | "slug" | "block">;

/** The run manifest selects this frozen frontend; canonical runs never try legacy locators. */
const legacyBaseFrontend = process.env.DISPATCH_E2E_LEGACY_BASE_FRONTEND;
export const legacyBaseRenderer = legacyBaseFrontend === "33c09deb8c61b701d1a26b5cb90338e34dd2e05b";
if (legacyBaseFrontend !== undefined && legacyBaseFrontend !== "" && !legacyBaseRenderer) {
  throw new Error(
    `unsupported DISPATCH_E2E_LEGACY_BASE_FRONTEND ${JSON.stringify(legacyBaseFrontend)}`
  );
}

export const root = (page: Page) => page.locator("[data-issue-page]");
export const rows = (page: Page) => root(page).locator("[data-node-row]");
export function row(page: Page, id: string): Locator {
  return rows(page).and(page.locator(`[data-node-id=${JSON.stringify(id)}]`));
}

export function rendererNodeId(node: RendererNode): string {
  if (!legacyBaseRenderer) return node.id;
  if (node.slug !== undefined || node.block !== undefined || node.id.includes("#")) {
    if (!node.slug || !node.block) {
      throw new Error(
        `legacy base renderer setup: node ${node.id} requires non-empty slug and block metadata`
      );
    }
    return `${node.slug}#b-${node.block}`;
  }
  return node.id;
}

export function assertUniqueRendererIds(nodes: readonly RendererNode[]): void {
  if (!legacyBaseRenderer) return;
  const canonicalIds = new Map<string, string>();
  const rendererIds = new Map<string, string>();
  for (const node of nodes) {
    const rendererId = rendererNodeId(node);
    const previousRendererId = rendererIds.get(node.id);
    if (previousRendererId !== undefined && previousRendererId !== rendererId) {
      throw new Error(
        `renderer setup: canonical node ${node.id} has conflicting renderer IDs ` +
          `${previousRendererId} and ${rendererId}`
      );
    }
    const canonicalId = canonicalIds.get(rendererId);
    if (canonicalId !== undefined && canonicalId !== node.id) {
      throw new Error(
        `renderer setup: canonical nodes ${canonicalId} and ${node.id} ` +
          `map to the same renderer ID ${rendererId}`
      );
    }
    canonicalIds.set(rendererId, node.id);
    rendererIds.set(node.id, rendererId);
  }
}

export function nodeRow(page: Page, node: RendererNode): Locator {
  return row(page, rendererNodeId(node));
}

export function specDecisionRow(page: Page, decision: RendererNode): Locator {
  if (!legacyBaseRenderer) return row(page, decision.id);
  return root(page).locator(
    `[data-spec-cell][role="treeitem"][data-node-id=${JSON.stringify(rendererNodeId(decision))}]`
  );
}

export function specProvenance(
  page: Page,
  statement: RendererNode,
  decision: RendererNode
): Locator {
  if (!legacyBaseRenderer) return nodeRow(page, statement).locator("[data-spec-because]");
  return specDecisionRow(page, decision).and(
    page.locator(`[data-spec-statements~=${JSON.stringify(rendererNodeId(statement))}]`)
  );
}

/** DI-04 tests recorded words, not the shared-component controls required by the other ask cases. */
export function answeredAskPacket(page: Page, askId: string) {
  const packet = row(page, askId);
  return {
    body: packet.locator(legacyBaseRenderer ? "[data-node-content]" : "[data-ask-body]"),
    answer: legacyBaseRenderer ? packet.locator("[data-node-answer] [data-answer-text]") : packet,
    levels: legacyBaseRenderer
      ? packet.getByText(/\b(?:high|medium|low)\b/i).filter({ visible: true })
      : packet.locator("[data-decision-level]"),
  };
}
export const words = (node: Locator) => node.locator("[data-node-words]").first();
export const viewPath = (key: string, view: View) => `/issues/${key}/${view}?issue_page=new`;

export async function openView(page: Page, fixture: ScenarioFixture, view: View): Promise<void> {
  await page.goto(viewPath(fixture.key, view));
  await expect(root(page)).toHaveCount(1);
  await expect(page.getByTestId("issue-column")).toBeVisible();
}

/** Runtime failures are errors; a genuinely absent capability is explicitly pending, never passed. */
export async function requireCapability(
  page: Page,
  source: ScenarioSource,
  number: number
): Promise<void> {
  const evidence = source.capabilities[number];
  const probe = await page.request.get(evidence?.path ?? "/api/v1/schema/blocks");
  if (probe.status() >= 500 || probe.status() === 401 || probe.status() === 403) {
    throw new Error(
      `capability row ${number} probe failed: ${probe.status()} ${await probe.text()}`
    );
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
    ready =
      JSON.stringify(value) === JSON.stringify(evidence.expected) &&
      served.commit === evidence.testedHead &&
      evidence.carryingCommits.length > 0 &&
      evidence.readyCases.length > 0;
  }
  await source.record(`capability-${number}`, {
    evidence: evidence ?? null,
    ready,
    status: probe.status(),
  });
  if (!ready) throw new PendingCapability(number);
}

/** Both contexts are configured explicitly by the caller; one trusted input is witnessed here. */
export async function recordInput(page: Page, source: ScenarioSource): Promise<void> {
  expect(page.viewportSize()).toEqual({
    width: source.surface.width,
    height: source.surface.height,
  });
  const capability = await page.evaluate(() => ({
    coarse: matchMedia("(pointer: coarse)").matches,
    fine: matchMedia("(pointer: fine)").matches,
    maxTouchPoints: navigator.maxTouchPoints,
  }));
  expect(capability.coarse).toBe(source.surface.hasTouch);
  expect(capability.fine).toBe(!source.surface.hasTouch);
  expect(capability.maxTouchPoints > 0).toBe(source.surface.hasTouch);
  await page.evaluate(() => {
    document.addEventListener(
      "pointerdown",
      (event) => {
        document.documentElement.dataset.redesignInput = JSON.stringify({
          trusted: event.isTrusted,
          pointer: event.pointerType,
        });
      },
      { once: true, capture: true }
    );
  });
  // The header is `display: contents` and has no box to press. The column's top-left inset
  // (10 px down, 14 px across at 390 px and 28 px from 768 px) holds no control at any width.
  const surface = page.getByTestId("issue-column");
  if (source.surface.hasTouch) await surface.tap({ position: { x: 4, y: 4 } });
  else await surface.click({ position: { x: 4, y: 4 } });
  const input = await page.evaluate(() =>
    JSON.parse(document.documentElement.dataset.redesignInput ?? "null")
  );
  expect(input).toEqual({ trusted: true, pointer: source.surface.hasTouch ? "touch" : "mouse" });
  await source.record("input-capability", { ...capability, ...source.surface, input });
}

export async function press(source: ScenarioSource, target: Locator): Promise<void> {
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
      if (Number(candidate?.getAttribute("aria-level")) === level - 1)
        return candidate?.getAttribute("data-node-id");
    }
    return null;
  }, id);
}

export async function wholeText(target: Locator, expected: string): Promise<void> {
  await expect(target).toHaveText(expected.replace(/\s+/g, " ").trim(), { useInnerText: true });
  const clipped = await target.evaluate((element) => {
    const style = getComputedStyle(element);
    return {
      clamp: style.webkitLineClamp,
      height: element.clientHeight,
      scroll: element.scrollHeight,
    };
  });
  expect(clipped.clamp).toMatch(/^(none|0)$/);
  expect(clipped.scroll).toBeLessThanOrEqual(clipped.height + 1);
}

export async function openActualDocument(
  page: Page,
  source: ScenarioSource,
  fixture: ScenarioFixture
): Promise<void> {
  await openView(page, fixture, "documents");
  const link = root(page).getByRole("link", { name: fixture.resource.name, exact: true });
  await expect(link, "Documents lists the actual resource").toHaveCount(1);
  await press(source, link);
  await expect(page.locator('[contenteditable="true"]')).toHaveCount(1);
}

export async function chooseAnswer(
  page: Page,
  source: ScenarioSource,
  askId: string
): Promise<void> {
  const packet = row(page, askId);
  await expect(
    packet.getByRole("radio", { name: "Amber", exact: true }),
    "the shared ask offers its actual options"
  ).toBeVisible();
  await press(source, packet.getByRole("radio", { name: "Amber", exact: true }));
  await press(source, packet.getByRole("button", { name: "Answer", exact: true }));
}

export async function expectInboxAsk(
  page: Page,
  fixture: ScenarioFixture,
  askId: string,
  selected: string
): Promise<void> {
  await page.goto("/");
  await expect(
    page.locator(`[data-inbox-row="${askId}"]`),
    "answered ask leaves the open Inbox list"
  ).toHaveCount(0);
  await page.goto("/answers");
  await expect(
    page.getByRole("main"),
    "Inbox Answered-by-you view shows the same answered item"
  ).toContainText(selected);
  const asks = await page.request.get(`/api/v1/issues/${fixture.key}/asks`);
  expect(asks.ok()).toBe(true);
}

export interface HeldRequest {
  arrived: Promise<Request>;
  release(): void;
  dispose(): Promise<void>;
  requests: Request[];
}

/** Hold a real request. An optional negative-path driver may abort or obtain a real refusal. */
export async function holdRequest(
  page: Page,
  path: string | RegExp,
  method = "GET",
  refuse?: (route: Route) => Promise<void>
): Promise<HeldRequest> {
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
    if (refuse === undefined) await route.continue();
    else await refuse(route);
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

export async function readProperty(source: ScenarioSource, read: Readback): Promise<unknown> {
  let value = await source.request<unknown>("GET", read.path);
  for (const key of read.property) {
    if (typeof value !== "object" || value === null || !Reflect.has(value, key)) {
      throw new Error(`canonical read ${read.path} has no property ${read.property.join(".")}`);
    }
    value = Reflect.get(value, key);
  }
  return value;
}

export function canonicalFixture(fixture: ScenarioFixture): CanonicalFixture {
  if (fixture.canonical === undefined) {
    throw new Error("ready canonical capability requires its real captured fixture manifest");
  }
  return fixture.canonical;
}

export async function onScreen(page: Page, target: Locator): Promise<void> {
  await expect(target).toBeFocused();
  await expect(target).toBeInViewport();
  // Focus and viewport assertions have settled; sample the rendered target's current box.
  const box = await target.boundingBox();
  expect(box, "focused node has a rendered box").not.toBeNull();
  if (box === null) throw new Error("focused node has no box");
  expect(box.y).toBeLessThan(page.viewportSize()?.height ?? 0);
}

export function outlinePattern(key: string, later = false): RegExp {
  const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`/api/v[12]/issues/${escaped}/tree\\?${later ? "(?=[^#]*cursor=)" : ""}`);
}

export function watchRequests(
  page: Page,
  accepts: (request: Request, url: URL) => boolean
): Request[] {
  const requests: Request[] = [];
  page.on("request", (request) => {
    if (accepts(request, new URL(request.url()))) requests.push(request);
  });
  return requests;
}

export async function readOutline(
  source: ScenarioSource,
  key: string,
  view: View,
  query: Readonly<Record<string, string>> = {}
): Promise<OutlineRead> {
  const parameters = new URLSearchParams({ view, ...query });
  const answer = await source.request<OutlineRead>(
    "GET",
    `/api/v2/issues/${encodeURIComponent(key)}/tree?${parameters}`
  );
  expect(answer.view, "canonical answer echoes the requested scope").toBe(view);
  return answer;
}

export async function readOutlineWalk(
  source: ScenarioSource,
  key: string,
  view: View
): Promise<OutlineRead[]> {
  const pages: OutlineRead[] = [];
  const cursors = new Set<string>();
  let cursor: string | null = null;
  do {
    const answer = await readOutline(source, key, view, cursor === null ? {} : { cursor });
    pages.push(answer);
    cursor = answer.cursor;
    if (cursor !== null) {
      expect(cursors.has(cursor), "canonical page walk makes progress").toBe(false);
      cursors.add(cursor);
    }
  } while (cursor !== null);
  return pages;
}

/** Drain each cursor walk before opening its next older-comment window. */
export async function readOutlineWindows(
  source: ScenarioSource,
  key: string,
  view: View
): Promise<OutlineRead[]> {
  const pages: OutlineRead[] = [];
  const cursors = new Set<string>();
  const windows = new Set<string | null>();
  let commentsBefore: string | null = null;
  do {
    expect(windows.has(commentsBefore), "canonical comment windows make progress").toBe(false);
    windows.add(commentsBefore);
    let cursor: string | null = null;
    do {
      const query: Record<string, string> = { frame: "1" };
      if (commentsBefore !== null) query.comments_before = commentsBefore;
      if (cursor !== null) query.cursor = cursor;
      const answer = await readOutline(source, key, view, query);
      expect(
        answer.remaining === null,
        `${view} canonical remaining is null exactly when its cursor is null`
      ).toBe(answer.cursor === null);
      pages.push(answer);
      cursor = answer.cursor;
      if (cursor !== null) {
        expect(cursors.has(cursor), "canonical window pages make progress").toBe(false);
        cursors.add(cursor);
      } else {
        commentsBefore = answer.comments_before;
      }
    } while (cursor !== null);
  } while (commentsBefore !== null);
  return pages;
}

export async function drawnIds(page: Page): Promise<(string | null)[]> {
  return rows(page).evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-node-id")));
}

export async function rowPlaces(page: Page): Promise<readonly { id: string; top: number }[]> {
  return rows(page).evaluateAll((nodes) =>
    nodes
      .filter((node) => {
        const rect = node.getBoundingClientRect();
        return rect.height > 0 && rect.bottom > 0 && rect.top < innerHeight;
      })
      .map((node) => ({
        id: node.getAttribute("data-node-id") ?? "",
        top: node.getBoundingClientRect().top + window.scrollY,
      }))
  );
}

export async function keepPlaces(
  page: Page,
  before: readonly { id: string; top: number }[]
): Promise<void> {
  const after = await rowPlaces(page);
  for (const item of before) {
    const next = after.find((candidate) => candidate.id === item.id);
    expect(next, `loaded row ${item.id} stays drawn`).toBeDefined();
    expect(
      Math.abs((next?.top ?? Infinity) - item.top),
      `${item.id} keeps its place`
    ).toBeLessThanOrEqual(1);
  }
}

export function decisionReadPattern(key: string): RegExp {
  const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(
    `/api/v[12]/issues/${escaped}/(?:decisions(?:\\?|$)|tree\\?(?=[^#]*view=decisions))`
  );
}

/** Select actual text runs; a quote may cross marks, but never the supplied node's boundary. */
export async function selectNodeText(
  target: Locator,
  quote: string,
  occurrence = 0
): Promise<void> {
  await expect(target).toBeVisible();
  await target.evaluate(
    (element, wanted) => {
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      const runs: { node: Node; start: number; end: number }[] = [];
      let text = "";
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const start = text.length;
        text += node.textContent ?? "";
        runs.push({ node, start, end: text.length });
      }
      let at = -1;
      for (let match = 0; match <= wanted.occurrence; match += 1) {
        at = text.indexOf(wanted.quote, at + 1);
        if (at < 0) throw new Error("selected quote is absent from this node");
      }
      const first = runs.find((run) => run.start <= at && at < run.end);
      const end = at + wanted.quote.length;
      const last = runs.find((run) => run.start < end && end <= run.end);
      if (first === undefined || last === undefined) throw new Error("quote has no text range");
      const range = document.createRange();
      range.setStart(first.node, at - first.start);
      range.setEnd(last.node, end - last.start);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    },
    { quote, occurrence }
  );
}

export function requireIsolatedStack(source: ScenarioSource): void {
  if (source.mode !== "isolated") {
    throw new Error(
      "This scenario injects a fault. It requires an explicitly isolated test stack."
    );
  }
}
