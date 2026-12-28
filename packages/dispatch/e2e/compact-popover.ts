import { expect, type Locator, type Page } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { expectDesignAudits } from "./design-audits";
import { filterPicker } from "./filters";
import { withIssuePage } from "./issue-page-option";

const LONG_LABEL = "release-blocker-for-the-quarterly-review";

export async function seedCompactPopover(): Promise<PopoverScene> {
  await createProject({ key: "POP", name: "Popover" });
  const labelled = await createIssue({ project: "POP", title: "Labelled issue" });
  await patchIssue(labelled.key, { labels: ["frontend", "api"], status: "todo" });
  const moving = await createIssue({ project: "POP", title: "Moving issue" });
  await patchIssue(moving.key, { labels: ["frontend"], status: "in_progress" });
  const done = await createIssue({ project: "POP", title: "Done issue" });
  await patchIssue(done.key, { status: "done" });
  const long = await createIssue({ project: "POP", title: "Long label issue" });
  await patchIssue(long.key, { labels: [LONG_LABEL, "frontend"] });
  return { issue: labelled.key, long: long.key, project: "POP" };
}

async function panelOf(trigger: Locator): Promise<string> {
  await expect(trigger).toHaveAttribute("aria-expanded", "true");
  const id = await trigger.getAttribute("aria-controls");
  expect(id, "the open list's trigger names its panel").not.toBeNull();
  const panel = `[id="${id}"]`;
  await expect(trigger.page().locator(panel)).toBeVisible();
  return panel;
}

async function openStatusFilter(page: Page, project: string): Promise<string> {
  await page.goto(`/projects/${project}/issues`);
  await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
  const trigger = filterPicker(page, "Status");
  await trigger.click();
  await expect(page.getByRole("option", { name: /^Todo/ })).toBeVisible();
  return panelOf(trigger);
}

async function openLabelPicker(page: Page, issue: string): Promise<string> {
  await page.goto(`/issues/${issue}`);
  const trigger = page.getByRole("button", { name: "Edit labels" });
  await trigger.click();
  await expect(page.getByRole("combobox", { name: "Search or create label" })).toBeVisible();
  await expect(page.getByRole("option", { exact: true, name: "frontend" })).toBeVisible();
  return panelOf(trigger);
}

export type PopoverScene = {
  readonly issue: string;
  readonly long: string;
  readonly project: string;
};

async function auditsWithMouse(page: Page, scene: PopoverScene): Promise<void> {
  for (const width of [1440, 1024] as const) {
    await page.setViewportSize({ height: 900, width });
    const status = await openStatusFilter(page, scene.project);
    await expectDesignAudits(page, status, "the Issues list's Status filter");
    const labels = await openLabelPicker(page, scene.issue);
    await expectDesignAudits(page, labels, "the issue page's label picker");
    await page.goto(`/projects/${scene.project}/issues`);
    await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
    await expectDesignAudits(
      page,
      '[data-control="control-row"]',
      "the Issues list's control bar",
      { nothingToRead: ["icons"] }
    );
  }
}

async function auditsWithFinger(page: Page, scene: PopoverScene): Promise<void> {
  const status = await openStatusFilter(page, scene.project);
  await expectDesignAudits(page, status, "the Issues list's Status filter");
  const labels = await openLabelPicker(page, scene.issue);
  await expectDesignAudits(page, labels, "the issue page's label picker");
  await page.goto(`/projects/${scene.project}/issues`);
  await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
  await expectDesignAudits(page, '[data-control="control-row"]', "the Issues list's control bar");
}

async function footOf(page: Page, panel: string) {
  return page.locator(panel).evaluate((element) => {
    const inner =
      element.getBoundingClientRect().bottom -
      Number.parseFloat(getComputedStyle(element).borderBottomWidth);
    const clear = [...element.querySelectorAll("button")].find((button) =>
      (button.textContent ?? "").trim().startsWith("Clear")
    );
    const foot = clear?.parentElement?.getBoundingClientRect();
    if (foot === undefined) return { found: false } as const;
    const band = { bottom: inner, top: foot.bottom };
    const under = [...element.querySelectorAll('[role="option"]')]
      .filter((option) => {
        const rect = option.getBoundingClientRect();
        return Math.min(rect.bottom, band.bottom) - Math.max(rect.top, band.top) > 1;
      })
      .map((option) => (option.textContent ?? "").trim());
    const hit =
      band.bottom - band.top > 2
        ? (document
            .elementFromPoint(foot.left + 60, (band.top + band.bottom) / 2)
            ?.closest('[role="option"]')
            ?.textContent?.trim() ?? null)
        : null;
    return { found: true, hit, scrolls: element.scrollHeight > element.clientHeight, under };
  });
}

async function openFilterWithClear(page: Page, name: "Labels" | "Status"): Promise<string> {
  const trigger = filterPicker(page, name);
  await trigger.click();
  const panel = await panelOf(trigger);
  const clear = page.locator(panel).getByRole("button", { name: /^Clear/ });
  if (!(await clear.isVisible())) await page.locator(panel).getByRole("option").first().click();
  await expect(clear).toBeVisible();
  return panel;
}

async function expectFootClean(page: Page, project: string, where: string): Promise<void> {
  await page.goto(`/projects/${project}/issues`);
  await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
  const status = await footOf(page, await openFilterWithClear(page, "Status"));
  expect(status, `${where}: the Status filter scrolls and draws its Clear row`).toMatchObject({
    found: true,
    scrolls: true,
  });
  expect.soft(status, `${where}: nothing is drawn under the Status filter's Clear row`).toEqual({
    found: true,
    hit: null,
    scrolls: true,
    under: [],
  });
  await page.keyboard.press("Escape");
  const labels = await footOf(page, await openFilterWithClear(page, "Labels"));
  expect.soft(labels, `${where}: nothing is drawn under the Labels filter's Clear row`).toEqual({
    found: true,
    hit: null,
    scrolls: false,
    under: [],
  });
}

async function footsWithMouse(page: Page, scene: PopoverScene): Promise<void> {
  for (const width of [1440, 1024] as const) {
    await page.setViewportSize({ height: 900, width });
    await expectFootClean(page, scene.project, `${width} px`);
  }
}

interface PressAboveClear {
  readonly lands: "Clear" | "the choice" | "the foot";
  readonly up: number;
}

async function pressesAboveClear(page: Page, panel: string): Promise<PressAboveClear[] | null> {
  return page.locator(panel).evaluate((element): PressAboveClear[] | null => {
    const clear = [...element.querySelectorAll("button")].find((button) =>
      (button.textContent ?? "").trim().startsWith("Clear")
    );
    const foot = clear?.parentElement?.getBoundingClientRect();
    if (clear === undefined || foot === undefined) return null;
    const last = [...element.querySelectorAll('[role="option"]')]
      .filter((option) => {
        const box = option.getBoundingClientRect();
        return box.height > 0 && box.bottom <= foot.top + 0.5;
      })
      .at(-1);
    if (last === undefined) return null;
    const box = last.getBoundingClientRect();
    return [0.5, 1.5, 2.5, 3.5, 4.5].map((up) => {
      const hit = document.elementFromPoint(box.left + box.width / 2, box.bottom - up);
      const lands =
        hit !== null && last.contains(hit)
          ? "the choice"
          : hit !== null && clear.contains(hit)
            ? "Clear"
            : "the foot";
      return { lands, up };
    });
  });
}

async function footsWithFinger(page: Page, scene: PopoverScene): Promise<void> {
  await expectFootClean(page, scene.project, "390 px");
  await page.keyboard.press("Escape");
  await page.goto(`/projects/${scene.project}/issues`);
  await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
  const labels = await openFilterWithClear(page, "Labels");
  const read: [string, PressAboveClear[] | null][] = [
    ["the Labels filter", await pressesAboveClear(page, labels)],
  ];
  await page.keyboard.press("Escape");
  const status = await openFilterWithClear(page, "Status");
  await page.locator(status).evaluate((element) => {
    for (const box of [element, ...element.querySelectorAll("*")]) {
      if (box.scrollHeight > box.clientHeight + 1) box.scrollTop = box.scrollHeight;
    }
  });
  read.push(["the Status filter at its end", await pressesAboveClear(page, status)]);
  await page.keyboard.press("Escape");
  read.push([
    "the issue page's label picker",
    await pressesAboveClear(page, await openLabelPicker(page, scene.issue)),
  ]);
  for (const [where, presses] of read) {
    expect(presses, `${where} draws a choice above its Clear row`).not.toBeNull();
    for (const { lands, up } of presses ?? []) {
      expect
        .soft(lands, `${where}: a press ${up} px above the choice's foot`)
        .toBe(up === 0.5 && lands === "the foot" ? "the foot" : "the choice");
    }
  }
}

async function openPageLabelPicker(page: Page, issue: string): Promise<string> {
  await withIssuePage(page.context(), "alice");
  await page.goto(`/issues/${issue}/conversation`);
  await expect(page.locator("[data-issue-page]")).toHaveCount(1);
  await expect(page.getByTestId("issue-column")).toBeVisible();
  await page.keyboard.press("Shift+M");
  const details = page.getByTestId("desktop-margin-shell");
  await expect(details, "Shift+M did not open Details").toBeVisible();
  const trigger = details.getByRole("button", { name: "Edit labels" });
  await trigger.click();
  await expect(page.getByRole("option", { exact: true, name: LONG_LABEL })).toBeVisible();
  return panelOf(trigger);
}

async function choicesOf(page: Page, panel: string) {
  return page.locator(panel).evaluate((element) =>
    [...element.querySelectorAll('[role="option"]')].map((option) => {
      const box = option.getBoundingClientRect();
      const cell = option.children[1];
      const words = cell?.getBoundingClientRect();
      const range = document.createRange();
      if (cell !== undefined) range.selectNodeContents(cell);
      const lines = cell === undefined ? null : range.getBoundingClientRect();
      return {
        bottom: box.bottom,
        height: Math.round(box.height),
        top: box.top,
        words: (cell?.textContent ?? "").trim(),
        wordsBottom: lines?.bottom ?? null,
        wordsIn: words === undefined ? null : Math.round(words.left - box.left),
        wordsTop: lines?.top ?? null,
      };
    })
  );
}

export async function expectLongChoiceWraps(
  page: Page,
  issue: string,
  line: number
): Promise<void> {
  const choices = await choicesOf(page, await openPageLabelPicker(page, issue));
  const long = choices.find(({ words }) => words === LONG_LABEL);
  expect(long, "the picker draws the long label").toBeDefined();
  expect(
    long?.height ?? 0,
    "the long label wraps, so the row reads a wrapped choice"
  ).toBeGreaterThan(line);
  for (const [index, choice] of choices.entries()) {
    expect
      .soft(
        choice.wordsTop !== null &&
          choice.wordsBottom !== null &&
          choice.wordsTop >= choice.top - 0.5 &&
          choice.wordsBottom <= choice.bottom + 0.5,
        `"${choice.words}" draws its words inside its box (words ${choice.wordsTop} to ${choice.wordsBottom}, box ${choice.top} to ${choice.bottom})`
      )
      .toBe(true);
    expect.soft(choice.wordsIn, `"${choice.words}" starts on the words column`).toBe(40);
    const next = choices[index + 1];
    if (next !== undefined) {
      expect
        .soft(choice.bottom, `"${choice.words}" runs over "${next.words}" under it`)
        .toBeLessThanOrEqual(next.top + 0.5);
    }
  }
}

export async function popoverWithMouse(page: Page, scene: PopoverScene): Promise<void> {
  await auditsWithMouse(page, scene);
  await footsWithMouse(page, scene);
}

export async function popoverWithFinger(page: Page, scene: PopoverScene): Promise<void> {
  await auditsWithFinger(page, scene);
  await footsWithFinger(page, scene);
}
