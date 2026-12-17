/** @stack stub
 *  The compact popover every list built on `MultiSelect` opens (`components/field-list.tsx`):
 *  the Issues list's Status filter and the issue page's label picker pass the design audits
 *  (`e2e/design-audits.ts`) at 1440, 1024 and 390 px. The Board draws no Status picker of its
 *  own: its cards stand in their status's column, and its narrowings are chips of its Filters
 *  panel. Each row reads what the browser draws over one fixed answer, so each runs against a
 *  recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer"). The rows at 390 px are tagged `@phone @phone-only`, and run with a finger on the
 *  `stub-phone` project. */
import { expect, type Locator, type Page } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { designFindings, expectDesignAudits } from "./design-audits";
import { filterPicker } from "./filters";
import { stubbed } from "./stub/stub-test";

/** One project of three issues in three statuses, two of them labelled. */
const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const labelled = await createIssue({ project: "CORE", title: "Labelled issue" });
  await patchIssue(labelled.key, { labels: ["frontend", "api"], status: "todo" });
  const moving = await createIssue({ project: "CORE", title: "Moving issue" });
  await patchIssue(moving.key, { labels: ["frontend"], status: "in_progress" });
  const done = await createIssue({ project: "CORE", title: "Done issue" });
  await patchIssue(done.key, { status: "done" });
  return { issue: labelled.key, project: "CORE" };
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

for (const width of [1440, 1024] as const) {
  test(`the Issues list's Status filter opens the compact popover, which passes the design audits at ${width} px @pr`, async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width });
    const panel = await openStatusFilter(page, scene.project);
    await expectDesignAudits(page, panel, "the Issues list's Status filter");
  });

  test(`the issue page's label picker opens the compact popover, which passes the design audits at ${width} px @pr`, async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width });
    const panel = await openLabelPicker(page, scene.issue);
    await expectDesignAudits(page, panel, "the issue page's label picker");
  });

  // The bar's own recipe (`components/bar-look.tsx`, `SegmentedControl.tsx`, `SearchBox.tsx` and
  // the `bar-control` rules of `styles.css`) stands on the same scale the audits read: 8 px
  // between a glyph and its words, 4 px inside a count or a key's hint, 14 px type.
  test(`the Issues list's control bar passes the design audits at ${width} px @pr`, async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width });
    await page.goto(`/projects/${scene.project}/issues`);
    await expect(page.getByRole("table", { name: "Project issues table" })).toBeVisible();
    await expectDesignAudits(page, '[data-control="control-row"]', "the Issues list's control bar");
  });
}

// The popover's rows are the field list's, which carry no design control (`ds-control`): they
// have no press square to read, and say so (`pressSquares: "none"`).
test("the Issues list's Status filter opens the compact popover, which passes the design audits with a finger at 390 px @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  const panel = await openStatusFilter(page, scene.project);
  await expectDesignAudits(page, panel, "the Issues list's Status filter", {
    pressSquares: "none",
  });
});

test("the issue page's label picker opens the compact popover, which passes the design audits with a finger at 390 px @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  const panel = await openLabelPicker(page, scene.issue);
  await expectDesignAudits(page, panel, "the issue page's label picker", { pressSquares: "none" });
});

// A design control drawn by the page with the real stylesheet: the issue page's priority trigger
// (`features/priorities/IssuePriorityLine.tsx`, `dsGhostControl`) inside Details at 390 px with a
// finger, whose `ds-control` press square (`styles.css`) holds every press within 44 px of it.
test("with a finger at 390 px, the issue page's priority trigger inside Details takes a press anywhere on its 44 px square @phone @phone-only @pr", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}`);
  await page.getByRole("button", { exact: true, name: "Details" }).click();
  const trigger = page
    .getByTestId("issue-details")
    .getByRole("button", { name: "Edit priorities" });
  await expect(trigger).toBeVisible();
  await expect(trigger).toHaveClass(/\bds-control\b/);
  await trigger.evaluate((button) => button.parentElement?.setAttribute("data-audit-root", ""));
  expect(await designFindings(page, "[data-audit-root]", "presses")).toEqual([]);
});
