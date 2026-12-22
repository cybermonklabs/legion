/** @stack real The Filter and View menus act on the signed-in reader's seeded Inbox. */

import { CONTROL } from "../web/src/components/control-names";
import { control, displayTrigger, listOf, openDisplayMenu, rowControls } from "./filters";
import { openFilterFields, pressDone, showPhoneOptions } from "./inbox-filter";
import { drawnIds, openField, seedEveryField } from "./inbox-view";
import { setExpanded } from "./settled";
import { expect, type Locator, type Page, test } from "./test";

const windows = [
  { width: 1440, height: 900 },
  { width: 1024, height: 768 },
  { width: 390, height: 844 },
] as const;

const inboxChoices = {
  priority: ["P0", "P1", "P2", "P3", "No priority"],
  urgency: ["Low", "Medium", "High", "Blocking", "No urgency"],
  type: ["Question", "Decision", "Approval", "Comment", "Message", "Agent message"],
  project: ["CORE", "MIRROR", "No project"],
  assignee: ["Unassigned", "alice", "bob", "carol"],
} as const;

const doneChoices = {
  ...inboxChoices,
  project: ["No project"],
  "answered by": ["An agent, through your token", "You"],
} as const;

const viewFields = [
  {
    group: "List",
    name: "Sort by",
    choices: [
      ["Newest first", "newest"],
      ["Priority", "priority"],
      ["Urgency", "urgency"],
      ["Type", "type"],
      ["Project", "project"],
      ["Assignee", "assignee"],
    ],
  },
  {
    group: "List",
    name: "Group by",
    choices: [
      ["Priority", "priority"],
      ["Urgency", "urgency"],
      ["Type", "type"],
      ["Project", "project"],
      ["Assignee", "assignee"],
      ["Waiting on", "waiting-on"],
      ["None", "none"],
    ],
  },
  {
    group: "Threads",
    name: "Thread order",
    choices: [
      ["Oldest first", "oldest"],
      ["Newest first", "newest"],
    ],
  },
] as const;

async function openSeededInbox(page: Page): Promise<void> {
  await page.goto("/");
  // Alice's Inbox holds nine of the eleven seeded rows; Bob and Carol hold the other two.
  await expect(page.locator("[data-inbox-row]"), "Alice's seeded Inbox rows").toHaveCount(9);
}

async function closeWithEscape(page: Page, layer: Locator): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(layer).toHaveCount(0);
}

function filterField(filter: Locator, name: string): Locator {
  return filter.getByRole("button", { exact: true, name: `Filter by ${name}` });
}

async function expectFilterChoices(
  page: Page,
  filter: Locator,
  field: string,
  labels: readonly string[]
): Promise<Locator> {
  const list = await openField(page, field);
  await expect(
    list.and(filter.getByRole("listbox")),
    `${field} choices open inside Filter`
  ).toBeVisible();
  await expect(listOf(filterField(filter, field)).getByRole("listbox").and(list)).toBeVisible();
  const options = list.getByRole("option");
  await expect
    .poll(
      () =>
        options.evaluateAll((rows) =>
          rows.map((row) =>
            (row.getAttribute("aria-label") ?? row.textContent ?? "")
              .replace(/, (?:you(?:, )?)?\d+ rows?$/, "")
              .replace(/, you$/, "")
              .trim()
          )
        ),
      { message: `${field} choices in order` }
    )
    .toEqual(labels);
  return list;
}

async function expectInsideWindow(panel: Locator): Promise<void> {
  await expect
    .poll(
      () =>
        panel.evaluate((element) => {
          const { bottom, left, right, top } = element.getBoundingClientRect();
          return Math.max(-left, -top, right - window.innerWidth, bottom - window.innerHeight);
        }),
      { message: "the panel stays inside the viewport" }
    )
    .toBeLessThanOrEqual(0);
}

// SLOW(>=2s): seeds the live Inbox and changes its filters through the browser.
test("Filter shows an applied count and no chips @phone", async ({ page }) => {
  const { rows } = await seedEveryField();
  const question = rows.find((row) => row.type === "question" && row.priority === "P1");
  if (question === undefined) throw new Error("seedEveryField did not create a P1 question");
  await page.goto("/?priority=P1&type=question");
  await expect
    .poll(() => drawnIds(page), { message: "the seeded P1 question is the only row" })
    .toEqual([question.id]);

  await showPhoneOptions(page);
  const head = rowControls(page);
  const trigger = control(head, CONTROL.panelTrigger);
  await expect(trigger).toHaveAccessibleName(/^Filter.*2$/);
  const filter = await openFilterFields(page);
  await expect(filterField(filter, "priority")).toBeVisible();
  await expect(control(head, CONTROL.chip), "no filter chips in the Inbox bar").toHaveCount(0);
  await expect(control(filter, CONTROL.chip), "no filter chips in the Filter panel").toHaveCount(0);
  await expect(head.getByRole("button", { exact: true, name: "Clear filters" })).toHaveCount(0);

  const priority = await openField(page, "priority");
  await expect(
    priority.getByRole("option", { exact: true, name: "P1, 1 rows", selected: true })
  ).toBeVisible();
  await expect(
    priority.getByRole("option", { exact: true, name: "P0, 1 rows", selected: false })
  ).toBeVisible();
  await expect(
    priority.getByRole("option", { exact: true, name: "P2, 0 rows", selected: false })
  ).toBeVisible();
  await closeWithEscape(page, priority);
  await filter.getByRole("button", { exact: true, name: "Clear filters" }).click();
  await expect(trigger).toHaveAccessibleName("Filter");
  await expect(page).toHaveURL(
    (url) => !url.searchParams.has("priority") && !url.searchParams.has("type")
  );
  await expect(page.locator("[data-inbox-row]")).toHaveCount(9);
});

// SLOW(>=2s): seeds the live Inbox before opening View.
test("View shows collapsed List and Threads fields @phone", async ({ page }) => {
  await seedEveryField();
  await openSeededInbox(page);
  await showPhoneOptions(page);
  const view = await openDisplayMenu(page);
  await expect(view, "the Inbox View panel opened").toBeVisible();
  await expect(view.getByRole("radio"), "no choices before opening a View field").toHaveCount(0);
  await expect(view.getByRole("group")).toHaveCount(2);
  await expect(view.getByRole("button")).toHaveCount(3);
  for (const { group, name } of viewFields) {
    const field = view
      .getByRole("group", { exact: true, name: group })
      .getByRole("button", { exact: true, name });
    await expect(field).toHaveAttribute("aria-expanded", "false");
  }
  await expect(view.getByRole("group", { exact: true, name: "Show" })).toHaveCount(0);
  await expect(view.getByText("Dismissed", { exact: true })).toHaveCount(0);
  await expect(view.getByRole("link")).toHaveCount(0);
});

// SLOW(>=2s): opens all fields and measures both panels at the design widths.
test("Filter fits its fields and both panels keep every choice @phone", async ({
  page,
}, testInfo) => {
  await seedEveryField();
  for (const viewport of testInfo.project.name === "iphone" ? windows.slice(-1) : windows) {
    await test.step(`${viewport.width}px`, async () => {
      await page.setViewportSize(viewport);
      await openSeededInbox(page);
      const filter = await openFilterFields(page);
      const triggers = filter.getByRole("button", { name: /^Filter by / });
      await expect(triggers).toHaveCount(5);
      const height = (await page.evaluate(() => matchMedia("(pointer: coarse)").matches)) ? 36 : 28;
      const frame = await filter.evaluate((element) => {
        const style = getComputedStyle(element);
        const inset = [
          style.paddingInlineStart,
          style.paddingInlineEnd,
          style.borderLeftWidth,
          style.borderRightWidth,
        ].reduce((sum, part) => sum + Number.parseFloat(part), 0);
        return { inset, width: element.getBoundingClientRect().width };
      });
      const wideField = await triggers.evaluateAll((elements) =>
        Math.max(...elements.map((element) => element.getBoundingClientRect().width))
      );
      expect
        .soft(frame.width, "Filter fits its widest field")
        .toBeLessThanOrEqual(wideField + frame.inset + 1);
      // A width relative to the fields alone also passes if an oversized Filter stretches them.
      expect
        .soft(frame.width, "Filter fits the 284px field grid")
        .toBeLessThanOrEqual(284 + frame.inset + 1);
      await expectInsideWindow(filter);

      for (const [name, labels] of Object.entries(inboxChoices)) {
        const field = filterField(filter, name);
        await expect(field).toBeVisible();
        const fieldHeight = await field.evaluate(
          (element) => element.getBoundingClientRect().height
        );
        expect.soft(fieldHeight, name).toBe(height);
        const list = await expectFilterChoices(page, filter, name, labels);
        const heights = await list
          .getByRole("option")
          .evaluateAll((options) => options.map((option) => option.getBoundingClientRect().height));
        expect.soft([...new Set(heights)], `${name} choice heights`).toEqual([height]);
        await closeWithEscape(page, list);
      }
      await closeWithEscape(page, filter);

      await showPhoneOptions(page);
      const view = await openDisplayMenu(page);
      await expect(view).toBeVisible();
      await expectInsideWindow(view);
      for (const { choices, group, name } of viewFields) {
        const field = view
          .getByRole("group", { exact: true, name: group })
          .getByRole("button", { exact: true, name });
        await setExpanded(`${name} choices`, field, "open");
        const panel = view.getByRole("group", { exact: true, name });
        await expect(panel.and(listOf(field))).toBeVisible();
        const options = panel.getByRole("radio");
        await expect(options).toHaveCount(choices.length);
        for (const [index, [label, value]] of choices.entries()) {
          await expect(options.nth(index)).toHaveAccessibleName(label);
          await expect(options.nth(index)).toHaveValue(value);
        }
        await closeWithEscape(page, panel);
      }
    });
  }
});

// SLOW(>=2s): switches to Done, opens each filter, and returns using the header control.
test("Done stays reachable from the head and keeps its Filter choices @phone", async ({ page }) => {
  await seedEveryField();
  await openSeededInbox(page);
  await pressDone(page, "done");
  await expect(page).toHaveURL(/[?&]show=done/);
  const filter = await openFilterFields(page);
  await expect(filter.getByRole("button", { name: /^Filter by / })).toHaveCount(6);
  for (const [field, labels] of Object.entries(doneChoices)) {
    await closeWithEscape(page, await expectFilterChoices(page, filter, field, labels));
  }
  await closeWithEscape(page, filter);
  await pressDone(page, "inbox");
  await expect(page).not.toHaveURL(/[?&]show=done/);
  await expect(page.locator("[data-inbox-row]")).toHaveCount(9);
});

// SLOW(>=2s): opens both panels by keyboard on a fresh page against the live Inbox.
test("Filter and View take keyboard focus on first open and return it one level at a time @phone", async ({
  page,
}) => {
  await seedEveryField();
  await openSeededInbox(page);
  await showPhoneOptions(page);
  const filterTrigger = control(rowControls(page), CONTROL.panelTrigger);
  await filterTrigger.focus();
  await page.keyboard.press("Enter");
  const filter = page.getByRole("dialog", { exact: true, name: "Filter" });
  const priority = filterField(filter, "priority");
  await expect(priority).toBeFocused();
  await page.keyboard.press("ArrowRight");
  const priorityChoices = filter.getByRole("listbox", { exact: true, name: "Priority options" });
  await expect(priorityChoices).toBeFocused();
  await closeWithEscape(page, priorityChoices);
  await expect(priority).toBeFocused();
  await expect(filter).toBeVisible();
  await closeWithEscape(page, filter);
  await expect(filterTrigger).toBeFocused();

  const viewTrigger = await displayTrigger(page);
  await viewTrigger.focus();
  await page.keyboard.press("Enter");
  const view = page.getByRole("dialog", { exact: true, name: "View" });
  const sort = view.getByRole("button", { exact: true, name: "Sort by" });
  await expect(sort).toBeFocused();
  await page.keyboard.press("ArrowRight");
  const sortChoices = view.getByRole("group", { exact: true, name: "Sort by" });
  const newest = sortChoices.getByRole("radio", { exact: true, name: "Newest first" });
  await expect(newest).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(sortChoices.getByRole("radio", { exact: true, name: "Priority" })).toBeFocused();
  await expect(newest).toBeChecked();
  await closeWithEscape(page, sortChoices);
  await expect(sort).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect(newest).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL((url) => url.searchParams.get("sort") === "priority");
  await expect(sortChoices).toHaveCount(0);
  await expect(sort).toBeFocused();
  await expect(view).toBeVisible();
  await closeWithEscape(page, view);
  await expect(viewTrigger).toBeFocused();
});
