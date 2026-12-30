import { expect, type Page } from "@playwright/test";
import * as api from "./api";
import { expectDesignAudits } from "./design-audits";
import { seedNavColumn, visitNavigation } from "./nav-seed";
import { stubbed } from "./stub/stub-test";

declare global {
  interface Window {
    __walkSeen: Set<Element>;
    __walkFrame?: Element;
    __walkLast?: Element;
    __walkText: () => string[];
  }
}

export type DesignRoute = { name: string; path: string; focusRoots: readonly string[] };

export async function walkFocus(
  page: Page,
  route: DesignRoute,
  description?: { enter: () => Promise<void>; leave: () => Promise<void> }
) {
  await page.emulateMedia({ forcedColors: "active" });
  expect(
    await page.evaluate(() => matchMedia("(forced-colors: active)").matches),
    "UNKNOWN: forced colors not active"
  ).toBe(true);
  const root = route.focusRoots.join(",");
  expect(root, `UNKNOWN: no focus root for ${route.name}`).not.toBe("");
  const initial = await page.evaluate(() => {
    const saved = () =>
      [...document.querySelectorAll<HTMLElement>('[contenteditable="true"],textarea')]
        .filter((n) => !n.parentElement?.isContentEditable)
        .map((n) => (n instanceof HTMLTextAreaElement ? n.value : n.innerText));
    Object.assign(window, { __walkSeen: new Set<Element>(), __walkText: saved });
    return saved();
  });
  let checked = 0;
  let editor = -1;
  let step = 0;
  for (; step < 400; step++) {
    const editing = await page.evaluate(
      () =>
        document.activeElement instanceof HTMLTextAreaElement ||
        (document.activeElement as HTMLElement)?.isContentEditable
    );
    if (editing) {
      if (
        await page
          .getByRole("textbox", { name: "Description", exact: true })
          .evaluateAll((nodes) => nodes.includes(document.activeElement as HTMLElement))
      ) {
        editor = step;
        await description?.enter();
      }
      await page.keyboard.press("Control+m");
    }
    await page.keyboard.press("Tab");
    if (editing) {
      if (editor === step && description) {
        // Description can blur to body as its block controls disappear.
        if (await page.evaluate(() => document.activeElement === document.body)) {
          await page.keyboard.press("Tab");
        }
        await description.leave();
      }
      expect(
        await page.evaluate(() => document.activeElement !== window.__walkLast),
        "the editing surface retained focus after Control+M, Tab"
      ).toBe(true);
    }
    const outcome = await page.evaluate((selector) => {
      const state = window;
      const node = document.activeElement;
      const outlined = (el: Element) => {
        const css = getComputedStyle(el);
        return css.outlineStyle !== "none" && Number.parseFloat(css.outlineWidth) >= 2;
      };
      const old = state.__walkFrame;
      if (old && !old.contains(node) && outlined(old))
        throw new Error(`persistent outline: ${old.outerHTML.slice(0, 160)}`);
      delete state.__walkFrame;
      if (!node || node === document.body) return "complete";
      const label = `${node.getAttribute("role") ?? node.tagName}: ${node.getAttribute("aria-label") ?? node.textContent?.trim().slice(0, 60)} ${node.outerHTML.slice(0, 130)}`;
      if (state.__walkLast === node) throw new Error(`Tab kept focus: ${label}`);
      if (state.__walkSeen.values().next().value === node) return "complete";
      if (state.__walkSeen.has(node)) throw new Error(`focus cycle: ${label}`);
      state.__walkSeen.add(node);
      state.__walkLast = node;
      if (!node.closest(selector)) return "outside";
      let frame: Element | null = node;
      for (let parent = 0; parent < 4 && frame; parent++, frame = frame.parentElement) {
        if (outlined(frame)) {
          state.__walkFrame = frame;
          return "checked";
        }
      }
      throw new Error(`no focus outline: ${label}`);
    }, root);
    if (outcome === "complete") break;
    if (outcome === "checked") checked++;
  }
  expect(step, `${route.name} did not finish`).toBeLessThan(400);
  expect(checked, `UNKNOWN: no focused stop in ${root}`).toBeGreaterThan(0);
  expect(await page.evaluate(() => window.__walkText())).toEqual(initial);
  console.log("DESIGN_FOCUS", route.name, checked, step, editor);
  return { checked, steps: step + 1, editor };
}

export function designPageRows(routes: readonly DesignRoute[]) {
  const test = stubbed(() => seedNavColumn(api));
  for (const route of routes) {
    for (const width of [1440, 1024, 390]) {
      const phone = width === 390;
      const suffix = phone ? " @phone @phone-only" : "";
      async function visit(page: Page) {
        await page.setViewportSize({ width, height: phone ? 844 : 1000 });
        await visitNavigation(page, route.path, width);
        const column = page.locator('[data-slot="nav-surface"]');
        await expect(column.locator('a[href="/projects/CORE"]')).toBeVisible();
        await expect(column.getByRole("link", { name: /^Inbox \d/ })).toBeVisible();
        if (route.path === "/" && width >= 1280) {
          await expect(page.getByRole("textbox", { name: "Your answer" }).first()).toBeVisible();
        }
      }
      test(`${route.name} keeps sizes and type at ${width}${suffix}`, async ({ page, scene }) => {
        expect(scene.projects.length).toBeGreaterThan(0);
        await visit(page);
        await expectDesignAudits(page, route.focusRoots.join(","), route.name);
      });
      if (width === 1024) continue;
      test(`${route.name} shows keyboard focus under forced colours at ${width}${suffix}`, async ({
        page,
        scene,
      }) => {
        expect(scene.projects.length).toBeGreaterThan(0);
        await visit(page);
        await walkFocus(page, route);
      });
    }
  }
}
