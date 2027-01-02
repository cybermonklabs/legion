import { expect, type Locator, type Page } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { type AuditOptions, expectDesignAudits } from "./design-audits";
import { filterPicker } from "./filters";
import { withIssuePage } from "./issue-page-option";

const LONG_LABEL = "release-blocker-for-the-quarterly-review";

const WORDS_COLUMN = 32;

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

async function scrollsOf(page: Page, panel: string): Promise<number[]> {
  return page
    .locator(panel)
    .evaluate((element) =>
      [element, ...element.querySelectorAll("*")]
        .filter((box) => box.scrollHeight > box.clientHeight + 1)
        .map((box) => box.scrollTop)
    );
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

async function listPopovers(
  page: Page,
  project: string,
  where: string,
  controlBar: AuditOptions
): Promise<void> {
  await page.goto(`/projects/${project}/issues`);
  await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
  await expectDesignAudits(
    page,
    '[data-control="control-row"]',
    "the Issues list's control bar",
    controlBar
  );
  const trigger = filterPicker(page, "Status");
  await trigger.click();
  await expect(page.getByRole("option", { name: /^Todo/ })).toBeVisible();
  const status = await panelOf(trigger);
  const opened = await scrollsOf(page, status);
  await expectDesignAudits(page, status, "the Issues list's Status filter");
  await expect(
    trigger,
    `${where}: the Status filter stays open through its audits`
  ).toHaveAttribute("aria-expanded", "true");
  expect(
    await scrollsOf(page, status),
    `${where}: the Status filter's audits leave it scrolled as it opened`
  ).toEqual(opened);
  await expectFootClean(page, status, where);
}

async function auditsWithMouse(page: Page, scene: PopoverScene): Promise<void> {
  for (const width of [1440, 1024] as const) {
    await page.setViewportSize({ height: 900, width });
    await listPopovers(page, scene.project, `${width} px`, { nothingToRead: ["icons"] });
    const labels = await openLabelPicker(page, scene.issue);
    await expectDesignAudits(page, labels, "the issue page's label picker");
  }
}

async function auditsWithFinger(page: Page, scene: PopoverScene): Promise<void> {
  await listPopovers(page, scene.project, "390 px", {});
  const labels = await openLabelPicker(page, scene.issue);
  await expectDesignAudits(page, labels, "the issue page's label picker");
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

async function withClear(page: Page, panel: string): Promise<string> {
  const clear = page.locator(panel).getByRole("button", { name: /^Clear/ });
  if (!(await clear.isVisible())) await page.locator(panel).getByRole("option").first().click();
  await expect(clear).toBeVisible();
  return panel;
}

async function openFilterWithClear(page: Page, name: "Labels" | "Status"): Promise<string> {
  const trigger = filterPicker(page, name);
  await trigger.click();
  return withClear(page, await panelOf(trigger));
}

async function expectFootClean(page: Page, status: string, where: string): Promise<void> {
  const statusFoot = await footOf(page, await withClear(page, status));
  expect(statusFoot, `${where}: the Status filter scrolls and draws its Clear row`).toMatchObject({
    found: true,
    scrolls: true,
  });
  expect
    .soft(statusFoot, `${where}: nothing is drawn under the Status filter's Clear row`)
    .toEqual({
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

async function pressesWithFinger(page: Page, scene: PopoverScene): Promise<void> {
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
  const panel = await openPageLabelPicker(page, issue);
  const choices = await choicesOf(page, panel);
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
    expect.soft(choice.wordsIn, `"${choice.words}" starts on the words column`).toBe(WORDS_COLUMN);
    const next = choices[index + 1];
    if (next !== undefined) {
      expect
        .soft(choice.bottom, `"${choice.words}" runs over "${next.words}" under it`)
        .toBeLessThanOrEqual(next.top + 0.5);
    }
  }
  const clear = page.locator(panel).getByRole("button", { name: "Clear labels" });
  expect
    .soft(
      await clear.evaluate((button) => {
        const words = document.createRange();
        if (button.lastChild !== null) words.selectNodeContents(button.lastChild);
        return Math.round(words.getBoundingClientRect().left - button.getBoundingClientRect().left);
      }),
      "Clear starts on the words column"
    )
    .toBe(WORDS_COLUMN);
}

async function partColours(page: Page, panel: string) {
  return page.locator(panel).evaluate((element) => {
    const probe = document.createElement("span");
    document.body.append(probe);
    const resolved = (colour: string) => {
      probe.style.color = `var(--color-${colour})`;
      return getComputedStyle(probe).color;
    };
    const named = {
      app: { ground: resolved("surface"), ink: resolved("text") },
      page: { ground: resolved("page-paper"), ink: resolved("page-ink") },
    };
    probe.remove();
    const row = element.querySelector('[role="option"]:not([data-active])');
    const clear = [...element.querySelectorAll("button")].find((button) =>
      (button.textContent ?? "").trim().startsWith("Clear")
    );
    const head = element.querySelector("label");
    const search = element.querySelector("input");
    const foot = clear?.parentElement;
    if (row === null || head === null || search === null || clear === undefined || foot == null) {
      throw new Error("the open picker draws no row, head, search box or Clear");
    }
    const ground = (part: Element) => getComputedStyle(part).backgroundColor;
    const ink = (part: Element) => getComputedStyle(part).color;
    return {
      drawn: {
        grounds: { foot: ground(foot), head: ground(head), panel: ground(element) },
        inks: { clear: ink(clear), row: ink(row), search: ink(search) },
      },
      named,
    };
  });
}

export async function expectPickerInPageColours(page: Page, issue: string): Promise<void> {
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    const { drawn, named } = await partColours(page, await openPageLabelPicker(page, issue));
    expect(named.page.ink, `SETUP: ${colorScheme}, the page's ink is not the app's`).not.toBe(
      named.app.ink
    );
    const { ground, ink } = named.page;
    expect.soft(drawn.grounds, `${colorScheme}: what the picker stands on`).toEqual({
      foot: ground,
      head: ground,
      panel: ground,
    });
    expect.soft(drawn.inks, `${colorScheme}: the picker's words`).toEqual({
      clear: ink,
      row: ink,
      search: ink,
    });
  }
}

export async function popoverWithMouse(page: Page, scene: PopoverScene): Promise<void> {
  await auditsWithMouse(page, scene);
}

export async function popoverWithFinger(page: Page, scene: PopoverScene): Promise<void> {
  await auditsWithFinger(page, scene);
  await pressesWithFinger(page, scene);
}
