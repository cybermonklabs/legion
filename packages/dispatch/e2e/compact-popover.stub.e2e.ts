/** @stack stub
 *  The compact popover every list built on `MultiSelect` opens (`components/field-list.tsx`):
 *  the Issues list's Status filter and the issue page's label picker pass the design audits
 *  (`e2e/design-audits.ts`) at 1440, 1024 and 390 px; a popover whose choices scroll draws no
 *  choice under its Clear row; with a finger a press on the choice above Clear is that choice's;
 *  and a choice whose words wrap grows to hold them. The Board draws no Status picker of its own:
 *  its cards stand in their status's column, and its narrowings are chips of its Filters panel.
 *  Each row reads what the browser draws over one fixed answer, so each runs against a recording
 *  rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *  The rows at 390 px are tagged `@phone @phone-only`, and run with a finger on the `stub-phone`
 *  project. The issue page's priority "+" takes its press square in `status-marks.stub.e2e.ts`. */
import { expect, type Locator, type Page } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { expectDesignAudits } from "./design-audits";
import { filterPicker } from "./filters";
import { withIssuePage } from "./issue-page-option";
import { stubbed } from "./stub/stub-test";

/** A label of 40 characters, more than one line of the popover's words column holds. */
const LONG_LABEL = "release-blocker-for-the-quarterly-review";

/** One project of four issues in three statuses, three of them labelled, one with a long label. */
const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const labelled = await createIssue({ project: "CORE", title: "Labelled issue" });
  await patchIssue(labelled.key, { labels: ["frontend", "api"], status: "todo" });
  const moving = await createIssue({ project: "CORE", title: "Moving issue" });
  await patchIssue(moving.key, { labels: ["frontend"], status: "in_progress" });
  const done = await createIssue({ project: "CORE", title: "Done issue" });
  await patchIssue(done.key, { status: "done" });
  const long = await createIssue({ project: "CORE", title: "Long label issue" });
  await patchIssue(long.key, { labels: [LONG_LABEL, "frontend"] });
  return { issue: labelled.key, long: long.key, project: "CORE" };
});

/** The open list's own panel, the one its trigger names (`aria-controls`), as a selector the
 *  audits read. */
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

/** The scene's project, its labelled issue and its issue with the long label. */
type Scene = { readonly issue: string; readonly long: string; readonly project: string };

// The bar's own recipe (`components/bar-look.tsx`, `SegmentedControl.tsx`, `SearchBox.tsx` and
// the `bar-control` rules of `styles.css`) stands on the same scale the audits read: 8 px
// between a glyph and its words, 4 px inside a count or a key's hint, 14 px type. With a mouse
// the bar draws no icon, so the icons audit has nothing to read there. Each audit is a soft
// assertion that names its surface and width, so a failure at one goes on to the rest.
async function auditsWithMouse(page: Page, scene: Scene): Promise<void> {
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

// With a finger every row of the popover is a control with its 44 px press square
// (`field-control`, `styles.css`): its choices, its search box through the line that labels it,
// and Clear. The bar's controls are the one control height for a finger, each taking its 44 px
// press square (`bar-control`, `styles.css`); on a phone the bar draws its icons too.
async function auditsWithFinger(page: Page, scene: Scene): Promise<void> {
  const status = await openStatusFilter(page, scene.project);
  await expectDesignAudits(page, status, "the Issues list's Status filter");
  const labels = await openLabelPicker(page, scene.issue);
  await expectDesignAudits(page, labels, "the issue page's label picker");
  await page.goto(`/projects/${scene.project}/issues`);
  await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
  await expectDesignAudits(page, '[data-control="control-row"]', "the Issues list's control bar");
}

/** What the open popover `panel` draws at its foot: whether its Clear row is drawn, whether its
 *  choices scroll, the choices whose boxes cross the band between the Clear row and the panel's
 *  inner foot, and the choice a press in that band's middle lands on. */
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

/** Opens the Issues list's `name` filter, picks its first choice where it holds none so that it
 *  draws its Clear row, and answers its panel. */
async function openFilterWithClear(page: Page, name: "Labels" | "Status"): Promise<string> {
  const trigger = filterPicker(page, name);
  await trigger.click();
  const panel = await panelOf(trigger);
  const clear = page.locator(panel).getByRole("button", { name: /^Clear/ });
  // The panel above is drawn, and the shared list draws its Clear row in the same render as its
  // choices, so one read answers whether the filter holds a choice yet.
  if (!(await clear.isVisible())) await page.locator(panel).getByRole("option").first().click();
  await expect(clear).toBeVisible();
  return panel;
}

// The Clear row sticks to the foot of the popover's box (`FieldClear`), over the panel's 4 px
// inset, which it takes as its own bottom padding, so a list that scrolls shows no sliver of a
// choice under it, and a press there lands on no choice. The Status filter's nine statuses
// scroll; the Labels filter's two labels, which scroll nothing, are the row's own control.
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

async function footsWithMouse(page: Page, scene: Scene): Promise<void> {
  for (const width of [1440, 1024] as const) {
    await page.setViewportSize({ height: 900, width });
    await expectFootClean(page, scene.project, `${width} px`);
  }
}

/** Where one press lands, `up` px above the bottom edge of the last choice above Clear. */
interface PressAboveClear {
  readonly lands: "Clear" | "the choice" | "the foot";
  readonly up: number;
}

/** Where a press lands on each of the last 4.5 px of the last choice drawn above the Clear row of
 *  the open popover `panel`, at the choice's centre, from 0.5 px above its bottom edge up: on the
 *  choice, on Clear, or on something else, such as the foot's own rule. */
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

// The Clear row sticks to the popover's foot, a box that paints its rows in a stacking context of
// its own, so Clear's 44 px press square with a finger is drawn over whatever the foot does not
// hold in its own padding: the foot takes 4 px above its button, and a press on the last 4 px of
// the choice above it is that choice's, never Clear's, which would empty the whole selection. Read
// in the Labels filter, the Status filter scrolled to its end, and the issue page's label picker,
// after the same filters' foot is read clean as at 1440 and 1024 px.
async function footsWithFinger(page: Page, scene: Scene): Promise<void> {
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
      // The foot's own 1 px rule may take the lowest row; Clear never does.
      expect
        .soft(lands, `${where}: a press ${up} px above the choice's foot`)
        .toBe(up === 0.5 && lands === "the foot" ? "the foot" : "the choice");
    }
  }
}

/** Opens the label picker in Details on the new issue page, inside `NoTooltips`, where a choice's
 *  words wrap rather than end in an ellipsis (`FieldChoice`). */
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

/** Each choice of `panel`: its words, its box, the box its words' lines draw (a range over them,
 *  so a words cell the row stretches cannot stand in for lines that spill past it), and where
 *  its words start, from the choice's left edge. */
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

// A choice's row height is a floor (`field-control`, `styles.css`), so a choice whose words take
// two lines grows to hold them: no choice's words draw past its own box, no choice runs over the
// choice under it, and the words stand on the choices' words column, 28 px in from the 12 px
// content edge, with a finger as with a mouse. The words' box is read against the row's, not the
// row's scroll height, which a finger's press square (the row's `::after`, 4 px past a 36 px row)
// adds to.
async function expectLongChoiceWraps(page: Page, issue: string, line: number): Promise<void> {
  // The picker lists the scene's recorded labels, which its panel draws whole in the render that
  // opens it, so one read of the opened panel holds every choice.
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

// One row for each pointer reads the whole popover, so the pull-request lane pays one row for each
// (its budget, `e2e/__tests__/pull-request-lane.test.ts`): the design audits of the Status filter,
// the label picker and the control bar; the foot under Clear; and, last, since it switches the
// context to the new issue page, a choice whose words wrap.
test("the compact popover passes the design audits and draws no choice under its Clear row at 1440 and 1024 px, and grows a choice whose words wrap at 1440 px @pr", async ({
  page,
  scene,
}) => {
  test.setTimeout(120_000);
  await auditsWithMouse(page, scene);
  await footsWithMouse(page, scene);
  await page.setViewportSize({ height: 900, width: 1440 });
  await expectLongChoiceWraps(page, scene.long, 28);
});

test("with a finger at 390 px, the compact popover passes the design audits, draws no choice under its Clear row, a press on the foot of the choice above Clear is that choice's, and a choice whose words wrap grows @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  test.setTimeout(120_000);
  await auditsWithFinger(page, scene);
  await footsWithFinger(page, scene);
  await expectLongChoiceWraps(page, scene.long, 36);
});
