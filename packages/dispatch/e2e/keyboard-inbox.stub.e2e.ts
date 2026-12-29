/** @stack stub
 *  The Inbox's keyboard, in the rows that read only what the page draws: where a mark goes,
 *  where Escape leaves the reader, what each row's controls are named, what a narrowed list
 *  counts, and the reading pane's own `l` and Escape.
 *
 *  None of them writes and reads that write back: a bulk snooze whose answer this layer would
 *  have to invent, and the thread walk whose `e` dismisses a row, stayed in `keyboard-inbox.e2e.ts`
 *  with the rest (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). Every refusal below
 *  is the row's own `page.route`, which replays as readily as it ran.
 */
import { expect } from "@playwright/test";

import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { listTrigger, pickFromList } from "./filters";
import {
  assigneeFilter,
  assigneeOptions,
  closeAssigneeFilter,
  openAssigneeFilter,
  pickAssignee,
} from "./inbox-filter";
import { inboxPane, paneScroller, selectedRow } from "./inbox-pane";
import {
  askIdOf,
  goToRow,
  markFromKeyboard,
  openInbox,
  openPane,
  RETRY_QUESTION,
  rowSnooze,
  seedInbox,
  seedPane,
  session,
} from "./keyboard-inbox";
import { hasReadingPane, PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //stub/api/v1/artifacts/fc4e6d62-2541-4e77-a3a0-22784b1090b0",
    row: "j from inside the reading pane leaves the focus on a row, not on the body",
  },
  {
    project: "stub",
    request: "GET //stub/api/v1/artifacts/359c3a9d-c33a-4952-9f0e-fcc25af8ac75",
    row: "l focuses the pane and Escape returns from it where the pane draws the question as a card",
  }
);

const test = stubbed(async () => {
  await seedInbox();
  return { rows: 3 };
});

test.use({ abortsUnanswered });

const twinsTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const twins = await createIssue({ project: "CORE", title: "Two asks on one issue" });
  await createAsk(
    twins.key,
    { question: "Which of the two long-running migration strategies should we adopt: A?" },
    session
  );
  await createAsk(
    twins.key,
    { question: "Which of the two long-running migration strategies should we adopt: B?" },
    session
  );
  const alone = await createIssue({ project: "CORE", title: "Release checklist" });
  await createAsk(alone.key, { question: "Ship it?" }, session);
  return { rows: 3 };
});

const assigneeTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const mine = await createIssue({ project: "CORE", title: "Mine to answer" });
  await patchIssue(mine.key, { assignee: "alice" });
  await createAsk(mine.key, { question: "Ship it?" }, session);
  const theirs = await createIssue({ project: "CORE", title: "Bob answers this" });
  await patchIssue(theirs.key, { assignee: "bob" });
  const hidden = await createAsk(theirs.key, { question: "Hold it?" }, session);
  return { hiddenAskId: hidden.id };
});

const agentFilterTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Two agents, one issue" });
  await patchIssue(issue.key, { assignee: "alice" });
  const other = {
    actor: { id: "e2e-other-agent", kind: "session" as const },
    as: "agent" as const,
  };
  const fromOther = await createAsk(issue.key, { question: "From another agent?" }, other);
  const fromSession = await createAsk(issue.key, { question: "Ship it?" }, session);
  return {
    agent: other.actor.id,
    fromOtherAskId: fromOther.id,
    fromSessionAskId: fromSession.id,
  };
});

const answeringTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const marked = await createIssue({ project: "CORE", title: "Marked" });
  await createAsk(marked.key, { question: "Which release?" }, session);
  const answering = await createIssue({ project: "CORE", title: "Answering" });
  await createAsk(
    answering.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which way?" },
    session
  );
  return { rows: 2 };
});

const paneTest = stubbed(seedPane);

const emptyTest = stubbed(async () => ({ rows: 0 }));
// SLOW(>=2s): each row replays the seeded Inbox, then works its marks, bar and pickers by key.
test.describe("inbox selection", () => {
  test("a bulk snooze refused two different ways names the first reason and says so", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.rows);
    const first = await askIdOf(page, 0);
    const second = await askIdOf(page, 1);

    await page.route(`**/api/v1/me/asks/${first}/snooze`, (route) =>
      route.fulfill({
        body: JSON.stringify({ code: "INVALID_SNOOZE", error: "snoozed_until must be a moment" }),
        contentType: "application/json",
        status: 400,
      })
    );
    await page.route(`**/api/v1/me/asks/${second}/snooze`, (route) =>
      route.fulfill({
        body: JSON.stringify({ code: "UNAUTHENTICATED", error: "sign in again" }),
        contentType: "application/json",
        status: 401,
      })
    );

    await markFromKeyboard(page, 2);
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await pickFromList(listTrigger(bar, "Snooze selected asks"), "Tomorrow");

    await expect(bar).toContainText(
      "Could not snooze 2 of 2: snoozed_until must be a moment, and 1 other reason."
    );
    await expect(bar).toContainText("2 selected");
  });

  test("keys still work with a pointer-ticked checkbox holding focus", async ({ page, scene }) => {
    await openInbox(page, scene.rows);
    const rows = page.locator("[data-inbox-row]");
    await rows.nth(0).getByRole("checkbox").check();
    await rows.nth(1).getByRole("checkbox").check();
    await expect(rows.nth(1).getByRole("checkbox")).toBeFocused();
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("2 selected");

    await page.keyboard.press("h");
    const picker = listTrigger(bar, "Snooze selected asks");
    const search = page.getByRole("combobox", { name: "Search snooze times" });
    await expect(picker).toHaveAttribute("aria-expanded", "true");
    await expect(search).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(picker).toHaveAttribute("aria-expanded", "false");
    await expect(rows.nth(1).getByRole("checkbox")).toBeFocused();

    await page.keyboard.press("j");
    if (hasReadingPane(page)) {
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", await askIdOf(page, 1));
    } else {
      await expect(rows.nth(2)).toBeFocused();
    }
    await page.keyboard.press("h");
    await expect(picker).toHaveAttribute("aria-expanded", "true");
    await expect(search).toBeFocused();
  });

  test("Escape leaves the bulk picker for the row it was opened from, keeping the marks", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.rows);
    const rows = page.locator("[data-inbox-row]");

    await goToRow(page, 0);
    const rowPicker = await rowSnooze(page, await askIdOf(page, 0));
    await page.keyboard.press("h");
    const search = page.getByRole("combobox", { name: "Search snooze times" });
    await expect(rowPicker).toHaveAttribute("aria-expanded", "true");
    await expect(search).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(rows.nth(0)).toBeFocused();

    await goToRow(page, 1);
    await page.keyboard.press("x");
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("1 selected");
    await page.keyboard.press("h");
    const picker = listTrigger(bar, "Snooze selected asks");
    await expect(picker).toHaveAttribute("aria-expanded", "true");
    await expect(search).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(rows.nth(1)).toBeFocused();
    await expect(bar).toContainText("1 selected");

    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await expect(bar).toHaveCount(0);
  });
  test("Escape inside the assignee popover closes it and clears nothing", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.rows);
    const rows = page.locator("[data-inbox-row]");
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await markFromKeyboard(page, 1);
    await expect(bar).toContainText("1 selected");
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());

    await openAssigneeFilter(page);
    await expect(page.getByRole("combobox", { name: "Search people" })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(assigneeOptions(page)).toHaveCount(0);
    await expect(assigneeFilter(page)).toBeFocused();
    await expect(bar).toContainText("1 selected");
    await expect(rows.nth(0).getByRole("checkbox")).toBeChecked();

    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: "Filter" })).toHaveCount(0);
    await expect(bar).toContainText("1 selected");
    await page.keyboard.press("Escape");
    await expect(bar).toHaveCount(0);
    await expect(rows.nth(0).getByRole("checkbox")).not.toBeChecked();
  });
  twinsTest("each row's controls are named after its own ask", async ({ page, scene }) => {
    await openInbox(page, scene.rows);
    const rows = page.locator("[data-inbox-row]");
    const named = async (attribute: string) =>
      rows.evaluateAll(
        (items, selector: string) =>
          items.map((item) => item.querySelector(selector)?.getAttribute("aria-label") ?? "none"),
        attribute
      );

    const checkboxes = await named("input[type=checkbox]");
    expect(checkboxes).toContain("Select CORE-2: Ship it?");
    expect(checkboxes.filter((name) => name.startsWith("Select CORE-1")).sort()).toEqual([
      "Select CORE-1, ask 1 of 2: Which of the two long-running migration strategi…",
      "Select CORE-1, ask 2 of 2: Which of the two long-running migration strategi…",
    ]);
    expect(new Set(checkboxes).size).toBe(checkboxes.length);

    const pickers: string[] = [];
    await expect(rows).toHaveCount(scene.rows);
    for (const askId of await rows.evaluateAll((items) =>
      items.map((item) => item.getAttribute("data-inbox-row") ?? "")
    )) {
      const picker = await rowSnooze(page, askId);
      pickers.push(
        await picker.evaluate(
          (node) =>
            document.getElementById(node.getAttribute("aria-labelledby")?.split(" ")[0] ?? "")
              ?.textContent ?? "none"
        )
      );
    }
    expect(pickers).toEqual(
      checkboxes.map((name) => name.replace(/^Select /, "Snooze ").replace(/, ask \d+ of \d+/, ""))
    );
  });
  assigneeTest(
    "a mark made under a wider filter neither counts nor snoozes once its row is out of the list",
    async ({ page, scene }) => {
      await page.goto("/?assignee=everyone");
      const rows = page.locator("[data-inbox-row]");
      await expect(rows).toHaveCount(2);
      await page.locator("body").focus();
      const bar = page.getByRole("toolbar", { name: "Selected rows" });

      const hiddenRow = page.locator(`[data-inbox-row="${scene.hiddenAskId}"]`);
      await hiddenRow.getByRole("checkbox").check();
      await expect(bar).toContainText("1 selected");

      let wrote = false;
      await page.route(`**/api/v1/me/asks/${scene.hiddenAskId}/snooze`, (route) => {
        wrote = true;
        return route.fallback();
      });
      if (hasReadingPane(page)) await page.keyboard.press("j");
      await pickAssignee(page, "alice");
      await closeAssigneeFilter(page);
      await expect(rows).toHaveCount(1);
      await expect(hiddenRow).toHaveCount(0);
      await expect(bar).toHaveCount(0);

      const onlyPicker = await rowSnooze(page, await askIdOf(page, 0));
      await goToRow(page, 0);
      await page.keyboard.press("h");
      await expect(onlyPicker).toHaveAttribute("aria-expanded", "true");
      await expect(page.getByRole("combobox", { name: "Search snooze times" })).toBeFocused();
      expect(wrote).toBe(false);
    }
  );

  agentFilterTest(
    "a mark made outside the agent filter does not count inside it",
    async ({ page, scene }) => {
      await page.goto(`/?agent=${scene.agent}`);
      const rows = page.locator("[data-inbox-row]");
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      await expect(rows).toHaveCount(1);
      await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", scene.fromOtherAskId);

      await page.getByRole("button", { name: /^Remove Asks from .+ filter$/ }).click();
      await expect(rows).toHaveCount(2);
      await page
        .locator(`[data-inbox-row="${scene.fromSessionAskId}"]`)
        .getByRole("checkbox")
        .check();
      await expect(bar).toContainText("1 selected");

      await page.mouse.move(0, 0);
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());

      await page.goBack();
      await expect(rows).toHaveCount(1);
      await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", scene.fromOtherAskId);
      await expect(bar).toHaveCount(0);
    }
  );

  test("Escape dismisses a refusal the reader has already unticked", async ({ page, scene }) => {
    await openInbox(page, scene.rows);
    await page.route("**/api/v1/me/asks/*/snooze", (route) =>
      route.fulfill({
        body: JSON.stringify({ code: "INVALID_SNOOZE", error: "snoozed_until must be a moment" }),
        contentType: "application/json",
        status: 400,
      })
    );

    await markFromKeyboard(page, 2);
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await pickFromList(listTrigger(bar, "Snooze selected asks"), "Tomorrow");
    await expect(bar).toContainText("Could not snooze 2 of 2");

    const rows = page.locator("[data-inbox-row]");
    await rows.nth(0).getByRole("checkbox").uncheck();
    await rows.nth(1).getByRole("checkbox").uncheck();
    await expect(bar).toContainText("0 selected");
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.mouse.move(0, 0);

    await page.keyboard.press("Escape");
    await expect(bar).toHaveCount(0);
  });

  answeringTest(
    "h does not pull the reader out of an ask they are answering",
    async ({ page, scene }) => {
      await openInbox(page, scene.rows);
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      await markFromKeyboard(page, 1);
      await expect(bar).toContainText("1 selected");

      const hold = page.getByRole("radio", { name: "Hold" });
      await hold.click();
      await expect(hold).toBeFocused();
      await page.keyboard.press("h");
      await expect(hold).toBeFocused();
      await expect(listTrigger(bar, "Snooze selected asks")).not.toBeFocused();
    }
  );
  test("Escape from a pointer-opened bulk picker goes to the list, not a stale row", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.rows);
    const rows = page.locator("[data-inbox-row]");
    const bar = page.getByRole("toolbar", { name: "Selected rows" });

    await goToRow(page, 0);
    await page.keyboard.press("x");
    await page.keyboard.press("h");
    await page.keyboard.press("Escape");
    await expect(rows.nth(0)).toBeFocused();
    await page.keyboard.press("x");
    await rows.nth(2).getByRole("checkbox").check();
    await expect(bar).toContainText("1 selected");

    await listTrigger(bar, "Snooze selected asks").focus();
    await page.keyboard.press("Escape");
    await expect(rows.nth(2)).toBeFocused();
  });
});

paneTest(
  "l focuses the pane and Escape returns from it where the pane draws the question as a card",
  async ({ page, scene }) => {
    await openPane(page, scene);
    const rows = page.locator("[data-inbox-row]");
    await goToRow(page, 1);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", scene.cardAskId);

    const scroller = paneScroller(page);
    await expect(scroller.getByTestId(`ask-${scene.cardAskId}`)).toContainText(RETRY_QUESTION);
    await page.keyboard.press("l");
    await expect(scroller).toBeFocused();
    await expect(inboxPane(page).getByRole("region", { name: "Question body" })).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(rows.nth(1)).toBeFocused();
  }
);

paneTest(
  "l moves no focus below the split width, where the Inbox draws no reading pane",
  async ({ page, scene }) => {
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));

    await page.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
    await page.goto("/?assignee=everyone");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(2);
    await expect(inboxPane(page)).toHaveCount(0);
    await expect(paneScroller(page)).toHaveCount(0);

    await rows.nth(0).focus();
    await page.keyboard.press("l");
    await expect(rows.nth(0)).toBeFocused();
    await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", scene.approvalAskId);
    expect(errors).toEqual([]);
  }
);

emptyTest(
  "l moves no focus with an empty list, where no row is selected",
  async ({ page, scene }) => {
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));

    await page.goto("/");
    await expect(page.getByText("Nothing needs you")).toBeVisible();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(scene.rows);
    await expect(inboxPane(page)).toHaveCount(0);

    await page.locator("body").focus();
    await page.keyboard.press("l");
    expect(await page.evaluate(() => document.activeElement?.tagName ?? null)).toBe("BODY");
    expect(errors).toEqual([]);
  }
);
paneTest(
  "j from inside the reading pane leaves the focus on a row, not on the body",
  async ({ page, scene }) => {
    await openPane(page, scene);
    await goToRow(page, 0);
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();

    await page.keyboard.press("j");
    const destination = selectedRow(page);
    await expect(destination).toHaveAttribute("data-inbox-row", scene.cardAskId);
    await expect(destination).toBeFocused();

    await page.keyboard.press("Escape");
    await expect(page.locator("body")).toBeFocused();
  }
);

test("? lists l for the reading pane and f for the search box under Inbox alone", async ({
  page,
  scene,
}) => {
  await openInbox(page, scene.rows);

  await page.keyboard.press("?");
  const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  await expect(dialog).toBeVisible();
  const inboxScope = dialog.getByRole("region", { exact: true, name: "Inbox" });
  const globalScope = dialog.getByRole("region", { exact: true, name: "Global" });
  await expect(globalScope).toBeVisible();

  for (const [label, keys] of [
    ["Move the focus into the reading pane", ["l"]],
    ["Search asks", ["f"]],
  ] as const) {
    const inInbox = inboxScope.getByRole("listitem").filter({ hasText: label });
    await expect(inInbox).toHaveCount(1);
    await expect(inInbox.locator("kbd")).toHaveText(keys);
    await expect(globalScope.getByRole("listitem").filter({ hasText: label })).toHaveCount(0);
    await expect(dialog.getByRole("listitem").filter({ hasText: label })).toHaveCount(1);
  }
});
