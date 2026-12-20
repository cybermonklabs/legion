import { presetPath } from "../web/src/features/issue-page/issue-address";
import { nextFrames } from "./frames";
import { detailsClose, gotoIssue, issuePage, phase, viewportAt } from "./issue-page";
import { seedTallSpec } from "./issue-page-j";
import { expect, test } from "./test";

test("diagnose preference swap scroll", async ({ browser }) => {
  await phase(browser, seedTallSpec, async (page, { key, requirements }) => {
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, presetPath(key, "spec"));
    const spec = issuePage(page).locator("[data-spec-tree]");
    await expect(spec.locator("[data-spec-statement]")).toHaveCount(requirements.length);
    const second = await page.context().newPage();
    await second.goto("/settings");
    const choice = second.getByRole("region", { name: "Preview" }).getByRole("checkbox", { exact: true, name: "New issue page" });
    await expect(choice).toBeChecked();
    await page.bringToFront();
    const main = page.getByRole("main");
    await main.evaluate((element) => element.focus({ preventScroll: true }));
    await page.locator(":root").evaluate((box) => box.scrollTo({ behavior: "instant", top: 400 }));
    await nextFrames(page);
    await page.keyboard.press("Shift+M");
    await expect(detailsClose(page)).toBeFocused();
    await page.evaluate(() => {
      const report: Array<{ ms: number; state: string }> = [];
      const anchor = document.elementFromPoint(195, 200);
      const box = (selector: string) => {
        const element = document.querySelector(selector);
        if (element === null) return null;
        const rect = element.getBoundingClientRect();
        const style = getComputedStyle(element);
        return {
          tag: element.tagName,
          y: rect.y,
          height: rect.height,
          bottom: rect.bottom,
          text: (element.textContent ?? "").slice(0, 100),
          children: Array.from(element.children).map((child) => ({
            tag: child.tagName,
            text: (child.textContent ?? "").slice(0, 100),
          })),
          display: style.display,
          overflowAnchor: style.overflowAnchor,
        };
      };
      let previous = "";
      let remaining = 180;
      const sample = () => {
        const current = JSON.stringify({
          scroll: window.scrollY,
          active: document.activeElement?.tagName,
          anchorConnected: anchor?.isConnected,
          main: box("main"),
          old: box("[data-issue-page]"),
          header: box("[data-testid=issue-header]"),
          aside: box("[data-issue-sidebar-slot]"),
          panel: box("#issue-spec-panel"),
          foot: box("[data-issue-references]"),
          bottom: document.documentElement.scrollHeight,
        });
        if (current !== previous) {
          report.push({ ms: performance.now(), state: current });
          document.documentElement.dataset.scrollProbe = JSON.stringify(report);
          previous = current;
        }
        if (--remaining > 0) requestAnimationFrame(sample);
      };
      sample();
    });
    await choice.uncheck();
    await expect(issuePage(page)).toHaveCount(0);
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      let remaining = 120;
      const frame = () => { if (--remaining === 0) resolve(); else requestAnimationFrame(frame); };
      requestAnimationFrame(frame);
      return promise;
    });
    console.log("SCROLL_PROBE", await page.evaluate(() => document.documentElement.dataset.scrollProbe));
    console.log("SCROLL_RESOURCES", await page.evaluate(() =>
      performance.getEntriesByType("resource").filter((entry) => entry instanceof PerformanceResourceTiming).map((entry) => ({
        end: entry.responseEnd,
        name: entry.name,
        start: entry.startTime,
      })).filter((entry) => entry.name.includes("/api/v1/artifacts/") || entry.name.includes("/api/v1/issues/"))
    ));
  });
});
