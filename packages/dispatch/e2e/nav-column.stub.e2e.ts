/** @stack stub The column uses the same routes and counts over recorded answers at every width. */
import { expect, type Locator, type Page } from "@playwright/test";
import * as api from "./api";
import { LARGE_FONT, setDefaultFont } from "./default-font";
import { seedNavColumn, visitNavigation } from "./nav-seed";
import { stubbed } from "./stub/stub-test";
import { navigationShortcuts } from "./tooltip-expected/nav";

const test = stubbed(() => seedNavColumn(api));

const HEADER = "header:has([aria-label^='Peek at the inbox'])";
const DRAWER = 'aside[role="dialog"][aria-label="Navigation"]';

function outOfPlace(page: Page, bar: string): Promise<string[]> {
  return page.locator(bar).evaluate((area) => {
    const edge = area.getBoundingClientRect();
    const parts = [...area.querySelectorAll<HTMLElement>("a, button")].map((node) => ({
      box: node.getBoundingClientRect(),
      name: (node.getAttribute("aria-label") ?? node.innerText).trim(),
      node,
    }));
    const outside = parts.flatMap(({ box, name, node }) => {
      const texts = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
      const words = document.createRange();
      let right = box.right;
      while (texts.nextNode()) {
        if (texts.currentNode.parentElement?.closest(".truncate, .sr-only")) continue;
        words.selectNodeContents(texts.currentNode);
        right = Math.max(right, words.getBoundingClientRect().right);
      }
      return right > edge.right + 0.5 || box.left < edge.left - 0.5 ? [`${name} is cut`] : [];
    });
    const over = parts.flatMap((one, at) =>
      parts.slice(at + 1).flatMap((two) => {
        const across =
          Math.min(one.box.right, two.box.right) - Math.max(one.box.left, two.box.left);
        const down = Math.min(one.box.bottom, two.box.bottom) - Math.max(one.box.top, two.box.top);
        return across > 0.5 && down > 0.5 ? [`${one.name} lies over ${two.name}`] : [];
      })
    );
    return [...outside, ...over];
  });
}

const COLUMN_COLOURS = { background: [2, 6, 24], link: [241, 245, 249], words: [241, 245, 249] };

function columnColours(link: Locator): Promise<Record<string, number[]>> {
  return link.evaluate((node) => {
    const column = node.closest("nav");
    const pixel = new OffscreenCanvas(1, 1).getContext("2d");
    if (column === null || pixel === null) throw new Error("Missing navigation surface");
    const read = (colour: string) => {
      pixel.clearRect(0, 0, 1, 1);
      pixel.fillStyle = colour;
      pixel.fillRect(0, 0, 1, 1);
      return [...pixel.getImageData(0, 0, 1, 1).data.slice(0, 3)];
    };
    return {
      background: read(getComputedStyle(column).backgroundColor),
      link: read(getComputedStyle(node).color),
      words: read(getComputedStyle(column).color),
    };
  });
}

for (const width of [1440, 1024, 390]) {
  const phone = width === 390;
  test(`navigation sizes, counts, keyboard hints and drawer at ${width}${phone ? " @phone @phone-only" : ""}`, async ({
    page,
    scene,
  }, info) => {
    await page.setViewportSize({ width, height: phone ? 844 : 900 });
    await visitNavigation(page, "/", width);
    const nav = page.getByRole("navigation", { name: "Navigation" });
    await expect(nav).toBeVisible();
    const quick = page.locator('aside[aria-label="Navigation"] button[aria-keyshortcuts]');
    await expect(quick).toHaveCount(2);
    await expect(quick.locator("kbd")).toHaveCount(0);
    const inbox = nav.getByRole("link", { name: /^Inbox/ });
    await expect(inbox).toContainText("3");
    await expect(nav.locator('[data-slot="attention-mark"]')).toHaveCount(1);
    await expect(inbox.locator('[data-slot="attention-mark"]')).toHaveText("3");
    for (const key of scene.projects) {
      const project = nav.locator(`a[href="/projects/${key}"]`);
      await expect(project).toHaveCount(1);
      await expect(project.getByText(key, { exact: true })).toHaveCount(0);
      await expect(project.getByText(`Project ${key}`, { exact: true })).toHaveCount(1);
      await expect(project.locator('[data-slot="attention-mark"]')).toHaveCount(0);
    }
    for (const key of scene.issues)
      await expect(nav.locator(`a[href="/issues/${key}"] [data-status-glyph]`)).toHaveCount(1);
    await expect(nav.locator('a[href$="/live"]')).toHaveCount(2);
    const rows = nav.locator('[data-slot="nav-row"]');
    expect(await rows.count()).toBeGreaterThanOrEqual(
      scene.projects.length + scene.issues.length + 4
    );
    for (const row of await rows.all()) {
      await row.evaluate((node) => node.scrollIntoView({ block: "center", behavior: "instant" }));
      const size = await row.evaluate((node) => {
        const box = node.getBoundingClientRect();
        const x = box.left + box.width / 2,
          y = box.top + box.height / 2;
        const probes = [-21, 0, 21].flatMap((dx) => [-21, 0, 21].map((dy) => ({ dx, dy })));
        const missed = probes.filter(
          ({ dx, dy }) => !node.contains(document.elementFromPoint(x + dx, y + dy))
        );
        return { height: Math.round(box.height), missed };
      });
      expect(size.height, await row.innerText()).toBe(phone ? 36 : 28);
      if (phone) expect(size.missed, await row.innerText()).toEqual([]);
    }
    for (const theme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: theme });
      await inbox.evaluate((node) =>
        node.closest("aside")?.scrollTo({ top: 0, behavior: "instant" })
      );
      const project = nav.locator('a[href="/projects/CORE"]');
      await expect
        .poll(() => columnColours(project), { message: `the column's colours in ${theme}` })
        .toEqual(COLUMN_COLOURS);
      await page.screenshot({
        animations: "disabled",
        path: info.outputPath(`navigation-${width}-${theme}.png`),
      });
      if (phone) {
        await nav.getByRole("link", { name: "Settings" }).scrollIntoViewIfNeeded();
        await page.screenshot({
          animations: "disabled",
          path: info.outputPath(`navigation-bottom-${width}-${theme}.png`),
        });
      }
    }
    for (const [name, key] of [
      ["Inbox", navigationShortcuts.inbox],
      ["Agents", navigationShortcuts.agents],
      ["Settings", navigationShortcuts.settings],
    ] as const) {
      const link = nav.getByRole("link", { name: new RegExp(`^${name}`) });
      for (const action of phone ? ["focus"] : ["hover", "focus"]) {
        if (action === "hover") {
          await link.hover();
        } else {
          for (let stop = 0; stop < 40; stop++) {
            await page.keyboard.press("Tab");
            if (await link.evaluate((node) => document.activeElement === node)) break;
          }
          await expect(link).toBeFocused();
        }
        const tip = page.getByRole("tooltip");
        await expect(tip).toHaveCount(1);
        await expect(tip).toBeVisible();
        await expect(tip.locator("kbd"), `${name}: shortcut on ${action}`).toBeVisible();
        await expect(tip.locator("kbd"), `${name}: shortcut on ${action}`).toHaveText(key);
        const id = await tip.getAttribute("id");
        expect(id, name).toBeTruthy();
        expect((await link.getAttribute("aria-describedby"))?.split(/\s+/u)).toContain(id);
        await page.keyboard.press("Escape");
        await expect(tip).toHaveCount(0);
        await page.mouse.move(0, 0);
      }
    }
    if (!phone) return;
    await visitNavigation(page, "/no-such-page", width);
    for (const [font, narrow] of [
      [LARGE_FONT, 280],
      [32, 320],
      [32, 390],
    ] as const) {
      await page.setViewportSize({ height: 844, width: narrow });
      await setDefaultFont(page, font);
      const at = `${narrow} px with a ${font} px font`;
      await expect.poll(() => outOfPlace(page, DRAWER), `the drawer at ${at}`).toEqual([]);
      await expect.poll(() => outOfPlace(page, HEADER), `the header bar at ${at}`).toEqual([]);
    }
  });
}
