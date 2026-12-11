import { expect, type Page } from "@playwright/test";
import { openView, press, requireCapability, root, rows, viewPath } from "./page";
import { type Scenario, type ScenarioCase, VIEWS } from "./scenario-types";

interface RenderReading {
  firstRows: number | null;
  lastRows: number | null;
  action: number | null;
  acknowledgment: number | null;
  cls: number;
  longTasks: number[];
}

declare global {
  interface Window {
    tabsRenderReading?: RenderReading;
  }
}

async function observeRender(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const state: RenderReading = {
      firstRows: null,
      lastRows: null,
      action: null,
      acknowledgment: null,
      cls: 0,
      longTasks: [],
    };
    window.tabsRenderReading = state;
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) state.longTasks.push(entry.duration);
    }).observe({ type: "longtask", buffered: true });
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) {
        const shift = entry as PerformanceEntry & { hadRecentInput: boolean; value: number };
        if (!shift.hadRecentInput) state.cls += shift.value;
      }
    }).observe({ type: "layout-shift", buffered: true });
    document.addEventListener(
      "pointerdown",
      (event) => {
        if (
          !event.isTrusted ||
          !(event.target instanceof Element) ||
          !event.target.closest("[data-filter-row]")
        )
          return;
        state.action = performance.now();
        state.acknowledgment = null;
        requestAnimationFrame(() => {
          state.acknowledgment = performance.now();
        });
      },
      true
    );
    new MutationObserver(() => {
      requestAnimationFrame(() => {
        const visible = [
          ...document.querySelectorAll("[data-node-row], [data-document-row], [data-plan-step]"),
        ].some((element) => {
          const rect = element.getBoundingClientRect();
          return rect.width > 0 && rect.height > 0 && rect.top < innerHeight && rect.bottom > 0;
        });
        if (!visible) return;
        state.firstRows ??= performance.now();
        state.lastRows = performance.now();
      });
    }).observe(document, { childList: true, subtree: true, attributes: true });
  });
}

async function reading(page: Page) {
  return page.evaluate(() => {
    const state = window.tabsRenderReading ?? {
      firstRows: null,
      lastRows: null,
      action: null,
      acknowledgment: null,
      cls: 0,
      longTasks: [],
    };
    const reads = performance
      .getEntriesByType("resource")
      .filter((entry) => /\/api\/v[12]\//.test(entry.name)) as PerformanceResourceTiming[];
    const afterAction = reads.filter(
      (entry) => state.action !== null && entry.fetchStart >= state.action
    );
    const dispatched =
      afterAction.length === 0 ? null : Math.min(...afterAction.map((entry) => entry.fetchStart));
    const answered =
      afterAction.length === 0 ? null : Math.max(...afterAction.map((entry) => entry.responseEnd));
    return {
      ...state,
      acknowledgmentMs:
        state.action === null || state.acknowledgment === null
          ? null
          : state.acknowledgment - state.action,
      dispatchMs: state.action === null || dispatched === null ? null : dispatched - state.action,
      answerToResultMs:
        answered === null || state.lastRows === null
          ? null
          : Math.max(0, state.lastRows - answered),
      reads: afterAction.map((entry) => ({
        name: entry.name,
        dispatch: entry.fetchStart,
        answer: entry.responseEnd,
      })),
    };
  });
}

export const pr01: Scenario = async (page, source) => {
  await requireCapability(page, source, 11);
  const fixture = await source.load("performance");
  await observeRender(page);
  for (const view of VIEWS) {
    await openView(page, fixture, view);
    const before = await rows(page).evaluateAll((elements) =>
      elements.map((element) => ({
        id: element.getAttribute("data-node-id"),
        text: element.textContent,
      }))
    );
    if (view !== "documents") expect(before.length, `${view} draws actual rows`).toBeGreaterThan(0);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const after = await rows(page).evaluateAll((elements) =>
      elements.map((element) => ({
        id: element.getAttribute("data-node-id"),
        text: element.textContent,
      }))
    );
    expect(
      after,
      "off-screen rows remain in DOM, in order, with their whole text for native find"
    ).toEqual(before);
    const measured = await reading(page);
    expect(
      measured.longTasks.filter((duration) => duration > 200),
      `${view} slices stay below 200 ms`
    ).toEqual([]);
    await source.record(`render-retention-${view}`, { before, after, measured });
  }
};

function fourthSmallest(values: readonly number[]): number {
  const ordered = [...values].sort((left, right) => left - right);
  return ordered[3] ?? Number.POSITIVE_INFINITY;
}

export const pr02: Scenario = async (page, source) => {
  await requireCapability(page, source, 11);
  const fixture = await source.load("performance");
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: source.surface.hasTouch ? 4 : 2 });
  await cdp.send("Network.enable");
  await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
  await observeRender(page);
  try {
    for (const view of VIEWS) {
      const firstRows: number[] = [];
      const cls: number[] = [];
      for (let load = 0; load < 5; load += 1) {
        await cdp.send("Network.clearBrowserCache");
        await page.goto(viewPath(fixture.key, view));
        await expect.poll(async () => (await reading(page)).firstRows).not.toBeNull();
        const metric = await reading(page);
        firstRows.push(metric.firstRows ?? Number.POSITIVE_INFINITY);
        cls.push(metric.cls);
        await source.record(`cold-${view}-${load + 1}`, metric);
      }
      expect(
        fourthSmallest(firstRows),
        `${view}: fourth-smallest of five cold first-row times`
      ).toBeLessThanOrEqual(2500);
      expect(fourthSmallest(cls), `${view}: fourth-smallest cold CLS`).toBeLessThanOrEqual(0.1);
    }
    await rendererActionStages(page, source);
  } finally {
    await cdp.send("Emulation.setCPUThrottlingRate", { rate: 1 });
    await cdp.send("Network.setCacheDisabled", { cacheDisabled: false });
    await cdp.detach();
  }
};

/** One isolated timed-state event: view press → acknowledgment → dispatch → drawn answer. */
export const rendererActionStages: Scenario = async (page, source) => {
  await requireCapability(page, source, 11);
  const fixture = await source.load("performance");
  await observeRender(page);
  await openView(page, fixture, "conversation");
  for (const view of VIEWS.filter((view) => view !== "conversation")) {
    const name = view[0]?.toUpperCase() + view.slice(1);
    const toolbar = root(page).getByRole("button", { name, exact: true });
    const chooser = root(page).locator(
      '[data-testid="issue-presets"] [data-control="display-menu"]'
    );
    if (source.surface.width === 390) {
      await press(source, chooser);
      await press(source, page.getByRole("radio", { name: new RegExp(`^${name}(?: |$)`) }));
    } else await press(source, toolbar);
    await expect(page).toHaveURL(new RegExp(`/${view}(?:[?#]|$)`));
    await expect
      .poll(async () => (await reading(page)).dispatchMs, {
        message: `${view} dispatches its required read`,
      })
      .not.toBeNull();
    const metric = await reading(page);
    expect(metric.acknowledgmentMs, "view press paints an acknowledgment").not.toBeNull();
    expect(metric.answerToResultMs, "the required answer draws actual result rows").not.toBeNull();
    expect(metric.acknowledgmentMs ?? Infinity).toBeLessThanOrEqual(200);
    expect(metric.dispatchMs ?? Infinity).toBeLessThanOrEqual(200);
    expect(metric.answerToResultMs ?? Infinity).toBeLessThanOrEqual(200);
    await source.record(`action-stages-${view}`, metric);
  }
};

export const renderCases: readonly ScenarioCase[] = [
  { id: "PR-01", run: pr01, base: "pending capability row 11" },
  { id: "PR-02", run: pr02, base: "pending capability row 11" },
  {
    id: "PR-02",
    state: "renderer/action-stages",
    run: rendererActionStages,
    base: "pending capability row 11",
  },
];
