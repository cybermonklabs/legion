/** @stack real each of the eight views starts at one left edge and one gap under the tab row */
import type { Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PRESET_ORDER, type Preset } from "../web/src/features/issue-page/page-words";
import { createComment, createIssue, createIssueArtifact, createProject } from "./api";
import { gotoIssue, phase, viewportAt } from "./issue-page";
import { expect, test } from "./test";

const BEGINNING_PX = 400;

interface Frame {
  readonly gap: number;
  readonly left: number;
}

async function seedViews() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Keep the log in order\n\nWrites keep their order.",
    title: "Keep the log in order",
  });
  await createComment(issue.key, { body: "Which order should the log keep?" });
  await createIssueArtifact(issue.key, { content: "# Notes\n\nA note.", name: "notes.md" });
  return issue.key;
}

async function frameOf(page: Page): Promise<Frame | null> {
  return await page.evaluate((beginning) => {
    const column = document.querySelector('[data-testid="issue-column"]');
    const row = document.querySelector('[data-testid="issue-presets"]');
    if (column === null || row === null) return null;
    const below = row.getBoundingClientRect().bottom;
    const shown = (element: Element | null): boolean =>
      element !== null &&
      element.closest('[aria-hidden="true"], [hidden], [inert]') === null &&
      getComputedStyle(element).visibility === "visible";
    const boxes: DOMRect[] = [];
    const words = document.createTreeWalker(column, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    for (let node = words.nextNode(); node !== null; node = words.nextNode()) {
      if ((node.textContent ?? "").trim() === "" || !shown(node.parentElement)) continue;
      range.selectNodeContents(node);
      boxes.push(...range.getClientRects());
    }
    for (const control of column.querySelectorAll("button, input, textarea, select, img, svg")) {
      if (shown(control)) boxes.push(control.getBoundingClientRect());
    }
    const begun = boxes.filter(
      (box) =>
        box.width > 0 && box.height > 0 && box.top >= below - 1 && box.top < below + beginning
    );
    if (begun.length === 0) return null;
    return {
      gap: Math.round(Math.min(...begun.map((box) => box.top)) - below),
      left: Math.round(Math.min(...begun.map((box) => box.left))),
    };
  }, BEGINNING_PX);
}

async function settled(page: Page): Promise<void> {
  await expect(page.locator('[aria-busy="true"]')).toHaveCount(0);
  await page.waitForLoadState("networkidle");
}

// SLOW(>=2s): eight views opened and measured at each of two widths
test("each of the eight views starts at the same left edge and the same gap under the tab row, at 1440 and 800 px", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedViews, async (page, key) => {
    for (const width of [1440, 800]) {
      await page.setViewportSize(viewportAt(width));
      const frames = new Map<Preset, Frame | null>();
      for (const preset of PRESET_ORDER) {
        await gotoIssue(page, presetPath(key, preset));
        await settled(page);
        frames.set(preset, await frameOf(page));
      }
      const drawn = [...frames].flatMap(([preset, frame]) => (frame === null ? [] : [preset]));
      expect(drawn, `views that draw nothing under the row at ${width} px`).toEqual([
        ...PRESET_ORDER,
      ]);
      const first = frames.get(PRESET_ORDER[0]);
      expect(
        Object.fromEntries([...frames].map(([preset, frame]) => [preset, frame?.left])),
        `the views' left edges at ${width} px`
      ).toEqual(Object.fromEntries(PRESET_ORDER.map((preset) => [preset, first?.left])));
      expect(
        Object.fromEntries([...frames].map(([preset, frame]) => [preset, frame?.gap])),
        `the views' gaps under the tab row at ${width} px`
      ).toEqual(Object.fromEntries(PRESET_ORDER.map((preset) => [preset, first?.gap])));
    }
  });
});
