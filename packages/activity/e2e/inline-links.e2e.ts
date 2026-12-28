import { expect, test } from "@playwright/test";
import { selectionParams } from "../shared/contract";
import { experimentFirstRead } from "../web/src/surfaces/experiment/first-read";
import { overviewFirstRead } from "../web/src/surfaces/overview/first-read";
import { expectPhone } from "./phone";
import { experimentScope } from "./scenario";

test("phone Overview links keep even line spacing", async ({ page }) => {
  const params = selectionParams({ scope: experimentScope, window: { hours: 24 } });
  await page.goto(`${overviewFirstRead.path}?${params}`);
  await expectPhone(page);
  const main = page.getByRole("main");
  const intro = main.locator(`p:has(a[href^="${experimentFirstRead.path}?"])`);
  const cardTitles = main.locator("dt:has(a), h2:has(a)");
  await expect(intro).toBeVisible();
  await expect(cardTitles.first()).toBeVisible();
  await page.evaluate(async () => {
    await document.fonts.ready;
  });

  const blocks = await intro.or(cardTitles).evaluateAll((elements) =>
    elements.map((element) => {
      const range = document.createRange();
      const text = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      const fragments = [];
      for (let node = text.nextNode(); node; node = text.nextNode()) {
        range.selectNodeContents(node);
        const linked = node.parentElement?.closest("a") !== null;
        for (const { top, bottom, width } of range.getClientRects()) {
          if (width > 0) fragments.push({ top, bottom, linked });
        }
      }
      fragments.sort((left, right) => left.top - right.top);
      const lines: typeof fragments = [];
      for (const fragment of fragments) {
        const last = lines.at(-1);
        if (last && fragment.top < (last.top + last.bottom) / 2) {
          last.bottom = Math.max(last.bottom, fragment.bottom);
          last.linked ||= fragment.linked;
        } else {
          lines.push(fragment);
        }
      }
      const gaps = [];
      let previous: (typeof lines)[number] | undefined;
      for (const line of lines) {
        if (previous) gaps.push(line.top - previous.bottom);
        previous = line;
      }
      return {
        tag: element.tagName,
        lineCount: lines.length,
        hasMiddleLink: lines.slice(1, -1).some((line) => line.linked),
        gaps,
        displays: [...element.querySelectorAll("a")].map((link) => getComputedStyle(link).display),
      };
    })
  );
  expect(
    blocks.some((block) => block.tag === "P" && block.lineCount >= 3 && block.hasMiddleLink),
    "the fixture has a paragraph of at least three lines with a link on a middle line"
  ).toBe(true);
  for (const [index, { gaps, displays }] of blocks.entries()) {
    if (gaps.length >= 2) {
      expect
        .soft(Math.max(...gaps) - Math.min(...gaps), `block ${index + 1} line gaps ${gaps}`)
        .toBeLessThanOrEqual(1);
    }
    for (const display of displays) {
      expect.soft(display, `link display in block ${index + 1}`).toBe("inline");
    }
  }
});
