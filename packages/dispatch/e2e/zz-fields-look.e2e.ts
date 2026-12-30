/** @stack real scratch: sizes and colours of the fields of five forms */
import type { Locator, Page } from "@playwright/test";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { createIssue, createIssueArtifact, createPriority, createProject } from "./api";
import { barAction } from "./filters";
import { gotoIssue, openDetails, openMenu } from "./issue-page";
import { addControl } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { test } from "./test";
import { asUser } from "./users";

const read = (field: Locator) =>
  field.evaluate((node) => {
    const own = getComputedStyle(node);
    const box = node.getBoundingClientRect();
    return [
      `${box.width.toFixed(0)}x${box.height.toFixed(1)}`,
      `font ${own.fontSize}`,
      `corner ${own.borderRadius}`,
      `border ${own.borderTopWidth} ${own.borderTopColor}`,
      `bg ${own.backgroundColor}`,
      `example ${getComputedStyle(node, "::placeholder").color}`,
      `outline ${own.outlineStyle} ${own.outlineWidth} +${own.outlineOffset} ${own.outlineColor}`,
      `shadow ${own.boxShadow}`,
    ].join(", ");
  });

test("scratch: the fields of five forms", async ({ browser }) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Fields" });
  const { artifact } = await createIssueArtifact(issue.key, { content: "# Plan\n", name: "plan.md" });
  const priority = await createPriority({ owner: "alice", title: "Fields" });
  const lines: string[] = [];
  for (const [by, width, height, hasTouch] of [
    ["1440 mouse", 1440, 900, false],
    ["390 touch", 390, 844, true],
  ] as const) {
    const context = await asUser(browser, "alice", { hasTouch, viewport: { height, width } });
    await withIssuePage(context, "alice");
    const fromAdd = async (page: Page, name: string, field: (page: Page) => Locator) => {
      await gotoIssue(page, `/issues/${issue.key}/conversation`);
      await openDetails(page);
      await addControl(page).click();
      await openMenu(page).getByRole("menuitem", { exact: true, name }).click();
      return field(page);
    };
    const forms: Record<string, (page: Page) => Promise<Locator>> = {
      "new document": async (page) => {
        await page.goto(`/issues/${issue.key}/artifacts`);
        await (await barAction(page, "New document")).click();
        return page
          .getByRole("form", { name: "New document" })
          .getByRole("textbox", { exact: true, name: "Title" });
      },
      "correct title": async (page) => {
        await page.goto(`/issues/${issue.key}/artifacts/${artifact.slug}`);
        await page.getByRole("button", { name: "Correct title" }).click();
        return page
          .getByRole("form", { name: "Correct title" })
          .getByRole("textbox", { exact: true, name: "Title" });
      },
      "new priority": async (page) => {
        await page.goto("/priorities");
        await (await barAction(page, "New priority")).click();
        return page.getByLabel("Title of the new priority");
      },
      owner: async (page) => {
        await page.goto(`/priorities/${priority.id}`);
        await page.getByRole("button", { name: "Owner alice" }).click();
        return page.getByRole("combobox", { name: "Owner" });
      },
      route: (page) =>
        fromAdd(page, PROPERTY_LABELS.route, (at) =>
          at.getByRole("textbox", { exact: true, name: PROPERTY_LABELS.route })
        ),
      parent: (page) =>
        fromAdd(page, PROPERTY_LABELS.parent, (at) =>
          at.getByRole("textbox", { exact: true, name: PROPERTY_LABELS.parent })
        ),
      "blocked by": (page) =>
        fromAdd(page, PROPERTY_LABELS.blocked_by, (at) =>
          at.getByRole("textbox", { name: `Issues ${issue.key} waits on` })
        ),
    };
    for (const [form, open] of Object.entries(forms)) {
      const page = await context.newPage();
      page.setDefaultTimeout(8_000);
      try {
        const field = await open(page);
        for (const colorScheme of ["light", "dark"] as const) {
          await page.emulateMedia({ colorScheme, reducedMotion: "reduce" });
          await page.keyboard.press("Shift");
          await field.focus();
          const focused = await read(field);
          lines.push(`LOOK ${by} | ${form} | ${colorScheme} | focused | ${focused}`);
          if (form === "owner") continue;
          await field.evaluate((node) => (node as HTMLElement).blur());
          lines.push(`LOOK ${by} | ${form} | ${colorScheme} | at rest | ${await read(field)}`);
        }
      } catch (error) {
        lines.push(`LOOK ${by} | ${form} | FAILED ${String(error).split("\n")[0]}`);
      }
      await page.close();
    }
    await context.close();
  }
  throw new Error(`\n${lines.join("\n")}`);
});
