import { createIssue, createProject } from "./api";
import { nextFrames } from "./frames";
import { detailsControl, gotoIssue, viewportAt } from "./issue-page";
import { drawer } from "./issue-page-drawer";
import { withIssuePage } from "./issue-page-option";
import { test as dispatchTest, expect } from "./test";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

for (const width of [1024, 390] as const) {
  test(`focus trail probe at ${width} px`, async ({ page }) => {
    await createProject({ key: "TRL", name: "Trail" });
    const { key } = await createIssue({ project: "TRL", title: "Nothing said yet" });
    const address = `/issues/${key}/conversation?conversation=tree`;
    const treeCode = "**/assets/ConversationTreeTab-*.js";
    await page.addInitScript(() => {
      const trail: string[] = [];
      const started = performance.now();
      const name = (node: EventTarget | null) => {
        if (!(node instanceof Element)) return String(node);
        const bits = [node.tagName.toLowerCase()];
        for (const attr of ["id", "data-testid", "role", "aria-label", "data-details", "data-tree-row", "hidden", "tabindex"]) {
          const value = node.getAttribute(attr);
          if (value !== null) bits.push(`${attr}=${value.slice(0, 40)}`);
        }
        bits.push(node.isConnected ? "connected" : "REMOVED");
        return bits.join(" ");
      };
      const at = () => `${Math.round(performance.now() - started)}ms`;
      const focus = HTMLElement.prototype.focus;
      HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
        const stack = (new Error().stack ?? "").split("\n").slice(2, 9).map((line) => line.trim().slice(0, 140)).join(" | ");
        trail.push(`${at()} focus() ${name(this)} FROM ${stack}`);
        return focus.call(this, options);
      };
      const blur = HTMLElement.prototype.blur;
      HTMLElement.prototype.blur = function (this: HTMLElement) {
        const stack = (new Error().stack ?? "").split("\n").slice(2, 9).map((line) => line.trim().slice(0, 140)).join(" | ");
        trail.push(`${at()} blur() ${name(this)} FROM ${stack}`);
        return blur.call(this);
      };
      document.addEventListener("focusin", (event) => trail.push(`${at()} focusin ${name(event.target)}`), true);
      document.addEventListener(
        "focusout",
        (event) => trail.push(`${at()} focusout ${name(event.target)} to ${name(event.relatedTarget)}`),
        true
      );
      document.addEventListener("keydown", (event) => trail.push(`${at()} keydown ${event.key} shift=${event.shiftKey} on ${name(event.target)}`), true);
      new MutationObserver((records) => {
        for (const record of records) {
          const target = record.target;
          if (target instanceof Element && target.matches("aside[data-details]")) {
            trail.push(`${at()} details ${record.attributeName}=${target.getAttribute(record.attributeName ?? "")}`);
          }
          for (const gone of record.removedNodes) {
            if (gone instanceof Element && gone.querySelector?.("aside[data-details]") !== null) trail.push(`${at()} removed a node holding Details: ${name(gone)}`);
            if (gone instanceof Element && gone.matches?.("aside[data-details]")) trail.push(`${at()} removed Details`);
          }
        }
      }).observe(document, { attributes: true, attributeFilter: ["hidden", "aria-modal", "data-state"], childList: true, subtree: true });
      (window as unknown as { __trail: string[] }).__trail = trail;
    });
    await page.setViewportSize(viewportAt(width));
    const asked = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    await page.route(treeCode, async (route) => {
      asked.resolve();
      await answer.promise;
      await route.continue();
    });
    await gotoIssue(page, address);
    await asked.promise;
    await expect(detailsControl(page)).toBeVisible();
    await expect(drawer(page)).toBeHidden();
    await page.keyboard.press("Shift+M");
    await expect(drawer(page)).toBeVisible();
    const mark = await page.evaluate(() => (window as unknown as { __trail: string[] }).__trail.push("---- answer released ----"));
    answer.resolve();
    await expect(page.locator("[data-tree-blank], [data-conversation-tree]").first()).toBeAttached();
    await nextFrames(page);
    await page.waitForTimeout(800);
    const trail = await page.evaluate(() => (window as unknown as { __trail: string[] }).__trail);
    const now = await page.evaluate(() => {
      const element = document.activeElement;
      return element === null ? "null" : `${element.tagName.toLowerCase()} ${element.getAttribute("aria-label") ?? ""} ${element.getAttribute("data-testid") ?? ""} inDetails=${element.closest("aside[data-details]") !== null}`;
    });
    console.log(`FOCUS TRAIL width=${width} mark=${mark} now=[${now}] open=${await drawer(page).isVisible()}\n${trail.join("\n")}\nFOCUS TRAIL END`);
  });
}
