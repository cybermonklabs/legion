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
    page.on("console", (message) => {
      if (message.text().startsWith("SCROLL_CALL")) console.log(message.text());
    });
    await page.evaluate(() => {
      const trace = (kind: string, target: EventTarget | null, args: unknown) => {
        const node = target instanceof Element ? `${target.tagName}#${target.id}.${target.className}` : String(target);
        console.log("SCROLL_CALL", JSON.stringify({ kind, node, args, scroll: window.scrollY, stack: new Error().stack }));
      };
      const to = window.scrollTo;
      window.scrollTo = (...args: Parameters<typeof window.scrollTo>) => {
        trace("window.scrollTo", window, args);
        return Reflect.apply(to, window, args);
      };
      const by = window.scrollBy;
      window.scrollBy = (...args: Parameters<typeof window.scrollBy>) => {
        trace("window.scrollBy", window, args);
        return Reflect.apply(by, window, args);
      };
      const intoView = Element.prototype.scrollIntoView;
      Element.prototype.scrollIntoView = function (...args) {
        trace("scrollIntoView", this, args);
        return Reflect.apply(intoView, this, args);
      };
      const elementTo = Element.prototype.scrollTo;
      Element.prototype.scrollTo = function (...args: Parameters<typeof elementTo>) {
        trace("element.scrollTo", this, args);
        return Reflect.apply(elementTo, this, args);
      };
      const focus = HTMLElement.prototype.focus;
      HTMLElement.prototype.focus = function (...args) {
        trace("focus", this, args);
        return Reflect.apply(focus, this, args);
      };
      const scrollTop = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
      if (scrollTop?.set) {
        Object.defineProperty(Element.prototype, "scrollTop", {
          ...scrollTop,
          set(value) {
            trace("scrollTop", this, value);
            return Reflect.apply(scrollTop.set!, this, [value]);
          },
        });
      }
      window.addEventListener("scroll", (event) => trace("scroll event", event.target, null), true);
    });
    await page.evaluate(() => {
      const report: string[] = [];
      const anchor = document.elementFromPoint(195, 200);
      const box = (selector: string) => {
        const element = document.querySelector(selector);
        if (!element) return null;
        const rect = element.getBoundingClientRect();
        return { tag: element.tagName, y: rect.y, height: rect.height, text: (element.textContent ?? "").slice(0, 60) };
      };
      let previous = "";
      let remaining = 240;
      const sample = () => {
        const current = JSON.stringify({
          scroll: window.scrollY,
          active: document.activeElement?.tagName,
          anchor: anchor?.isConnected,
          main: box("main"),
          old: box("[data-issue-page]"),
          header: box("[data-testid=issue-header]"),
          aside: box("[data-issue-sidebar-slot]"),
          panel: box("#issue-spec-panel"),
          bottom: document.documentElement.scrollHeight,
        });
        if (current !== previous) { report.push(current); document.documentElement.dataset.scrollProbe = JSON.stringify(report); previous = current; }
        if (--remaining > 0) requestAnimationFrame(sample);
      };
      requestAnimationFrame(sample);
    });
    await choice.uncheck();
    await expect(issuePage(page)).toHaveCount(0);
    await nextFrames(page);
    console.log("SCROLL_PROBE", await page.evaluate(() => document.documentElement.dataset.scrollProbe));
  });
});
