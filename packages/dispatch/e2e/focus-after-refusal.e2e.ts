/**
 * @stack real each row writes to Dispatch from the keyboard, and reads where the focus is once
 * Dispatch refuses the read that follows and the page gives way to its error
 */
import { createIssue, createPriority, createProject, mintAgentToken } from "./api";
import { expectFocus } from "./held-press";
import { openIssueDetails } from "./issue-details";
import { openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { READING_PANE_WIDTH } from "./reading-pane";
import { expect, type Page, test } from "./test";

test.use({ viewport: { height: 900, width: READING_PANE_WIDTH } });

const TITLE = "Hang the lanterns";

async function refuseReadsAfterWrite(
  page: Page,
  path: string | RegExp,
  { reads, savedBefore = false }: { reads?: string; savedBefore?: boolean } = {}
) {
  let written = 0;
  let refused = 0;
  await page.route(
    ({ pathname }) =>
      pathname === reads || (typeof path === "string" ? pathname === path : path.test(pathname)),
    async (route) => {
      if (route.request().method() === "GET") {
        if (written === 0) return route.fallback();
        refused += 1;
        return route.fulfill({
          json: { code: "FORBIDDEN", error: "not your project" },
          status: 403,
        });
      }
      const response = await route.fetch();
      expect(response.ok(), `Dispatch answered the write with ${response.status()}`).toBe(true);
      written += 1;
      return savedBefore
        ? route.fulfill({
            json: { code: "KEY_COMMITTED", error: "this write was made before" },
            status: 409,
          })
        : route.fulfill({ response });
    }
  );
  return { refused: () => refused, written: () => written };
}

interface Box {
  readonly box: string;
  readonly opener: string;
  readonly savedBefore?: boolean;
  readonly text: (other: string) => string;
}

const boxesOn: Record<"new" | "old", (key: string) => Record<string, Box>> = {
  new: (key) => ({
    title: {
      box: "Issue title",
      opener: "Edit title",
      savedBefore: true,
      text: () => "Hang more lanterns",
    },
    route: {
      box: "Messages go to",
      opener: "Messages default to no route",
      savedBefore: true,
      text: () => "role:reviewer",
    },
    parent: {
      box: "Parent",
      opener: "Set parent issue",
      savedBefore: true,
      text: (other) => other,
    },
    "Blocked by": {
      box: `Issues ${key} waits on`,
      opener: `Add issues ${key} waits on`,
      savedBefore: true,
      text: (other) => other,
    },
    "due date": {
      box: `Due date of ${key}`,
      opener: `None, Due date of ${key}`,
      text: () => "2027-03-04",
    },
    repository: {
      box: `Repository of ${key}`,
      opener: `None, Repository of ${key}`,
      text: () => "acme/gadgets",
    },
  }),
  old: () => ({
    title: {
      box: "Issue title",
      opener: "Edit title",
      savedBefore: true,
      text: () => "Hang more lanterns",
    },
    route: {
      box: "Message route",
      opener: "Messages default to no route",
      savedBefore: true,
      text: () => "role:reviewer",
    },
    parent: {
      box: "Parent",
      opener: "None, set parent issue",
      savedBefore: true,
      text: (other) => other,
    },
  }),
};

for (const which of ["new", "old"] as const) {
  for (const field of Object.keys(boxesOn[which]("CORE-1"))) {
    // SLOW(>=2s): Open the issue page and its Details, then wait for the real write and the refused read.
    test(`the ${field} box of the ${which} issue page, sent with Enter, hands the focus to the error's Back to inbox when Dispatch refuses the read after it`, async ({
      page,
    }) => {
      await createProject({ key: "CORE", name: "Core" });
      const other = await createIssue({ project: "CORE", title: "Buy the lanterns" });
      const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
      const entry = boxesOn[which](key)[field];
      if (entry === undefined) throw new Error(`no box ${field}`);
      if (which === "new") await withIssuePage(page.context(), "alice");
      const reads = await refuseReadsAfterWrite(page, `/api/v1/issues/${key}`, entry);
      await page.goto(`/issues/${key}`);
      await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
      if (field !== "title") await (which === "new" ? openDetails(page) : openIssueDetails(page));
      await page.getByRole("button", { exact: true, name: entry.opener }).focus();
      await page.keyboard.press("Enter");
      const box = page.getByLabel(entry.box, { exact: true });
      await expect(box).toBeFocused();
      await box.fill(entry.text(other.key));
      await page.keyboard.press("Enter");
      const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
      await expect(back).toBeVisible();
      expect(reads.written(), "Enter sends one write").toBe(1);
      expect(reads.refused(), "Dispatch refuses the read after it").toBeGreaterThan(0);
      await expect(box).toHaveCount(0);
      await expectFocus(back, { message: "focus goes to Back to inbox, not BODY", timeout: 1000 });
    });
  }
}

for (const [name, option, savedBefore] of [
  ["Add a priority to", TITLE, false],
  ["Add a label to", "urgent", true],
] as const) {
  // SLOW(>=2s): Open the issue page and its Details, then wait for the real write and the refused read.
  test(`"${name}" an issue, saved as its list closes, hands the focus to the error's Back to inbox when Dispatch refuses the read after it`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    await createPriority({ title: TITLE });
    await createIssue({ labels: ["urgent"], project: "CORE", title: "Buy the lanterns" });
    const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: "Light them" });
    await withIssuePage(page.context(), "alice");
    const reads = await refuseReadsAfterWrite(page, `/api/v1/issues/${key}`, { savedBefore });
    await page.goto(`/issues/${key}`);
    await expect(page.getByRole("button", { exact: true, name: "Edit title" })).toBeVisible();
    await openDetails(page);
    await page.getByRole("button", { exact: true, name: `${name} ${key}` }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("option", { name: option })).toBeVisible();
    await page.keyboard.type(option);
    await page.keyboard.press("Enter");
    expect(reads.written(), "a pick in the open list writes nothing").toBe(0);
    await page.keyboard.press("Escape");
    const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
    await expect(back).toBeVisible();
    expect(reads.written(), "the closed list sends one write").toBe(1);
    await expectFocus(back, { message: "focus goes to Back to inbox, not BODY", timeout: 1000 });
  });
}

// SLOW(>=2s): Open the issue page, then wait for the real write and the refused read.
test("a picked Status hands the focus to the error's Back to inbox when Dispatch refuses the read after it", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: TITLE });
  await withIssuePage(page.context(), "alice");
  const reads = await refuseReadsAfterWrite(page, `/api/v1/issues/${key}`, { savedBefore: true });
  await page.goto(`/issues/${key}`);
  const status = page.getByRole("combobox", { exact: true, name: "Status" });
  await status.focus();
  await status.selectOption("in_progress");
  const back = page.getByRole("link", { exact: true, name: "Back to inbox" });
  await expect(back).toBeVisible();
  expect(reads.written(), "the pick sends one write").toBe(1);
  await expectFocus(back, { message: "focus goes to Back to inbox, not BODY", timeout: 1000 });
});

// SLOW(>=2s): Open Settings and the token's dialog, then wait for the real write and the refused read.
test("Save in an agent token's Edit dialog hands the focus to the error's Retry when Dispatch refuses the read after it", async ({
  page,
}) => {
  await mintAgentToken("Lantern bot", "alice");
  await page.goto("/settings");
  const edit = page.getByRole("button", { exact: true, name: "Edit Lantern bot" });
  await expect(edit).toBeVisible();
  const reads = await refuseReadsAfterWrite(page, /^\/api\/v1\/me\/agent-tokens(\/|$)/, {
    savedBefore: true,
  });
  await edit.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Edit Lantern bot" });
  await dialog.getByRole("checkbox").first().focus();
  await page.keyboard.press("Space");
  await dialog.getByRole("button", { exact: true, name: "Save" }).focus();
  await page.keyboard.press("Enter");
  const error = page.getByRole("alert").filter({ hasText: "Couldn't load agent tokens." });
  await expect(error).toBeVisible();
  await expect(edit).toHaveCount(0);
  expect(reads.written(), "Save sends one write").toBe(1);
  await expectFocus(error.getByRole("button", { exact: true, name: "Retry" }), {
    message: "focus goes to Retry, not BODY",
    timeout: 1000,
  });
});

// SLOW(>=2s): Open the priority, then wait for the real write and the refused read.
test("a priority's title, sent with Enter, hands the focus to the error's Retry when Dispatch refuses the read after it", async ({
  page,
}) => {
  const priority = await createPriority({ title: TITLE });
  const reads = await refuseReadsAfterWrite(page, `/api/v1/priorities/${priority.id}`, {
    reads: "/api/v1/priorities",
  });
  await page.goto(`/priorities/${priority.id}`);
  const title = page.getByRole("heading", { level: 1, name: TITLE });
  await title.focus();
  await page.keyboard.type(" again");
  await page.keyboard.press("Enter");
  await expect(page.getByText("Could not load the priority.")).toBeVisible();
  expect(reads.written(), "Enter sends one write").toBe(1);
  await expectFocus(page.getByRole("button", { exact: true, name: "Retry" }), {
    message: "focus goes to Retry, not BODY",
    timeout: 1000,
  });
});

// SLOW(>=2s): Open the priorities, then wait for the real write and the refused read.
test("New priority, sent with Enter, hands the focus to the error's Retry when Dispatch refuses the read after it", async ({
  page,
}) => {
  const reads = await refuseReadsAfterWrite(page, "/api/v1/priorities");
  await page.goto("/priorities");
  await page.getByRole("button", { exact: true, name: "New priority" }).focus();
  await page.keyboard.press("Enter");
  await page.getByLabel("Title of the new priority").fill(TITLE);
  await page.keyboard.press("Enter");
  await expect(page.getByText("Could not load the priorities.")).toBeVisible();
  expect(reads.written(), "Enter sends one write").toBe(1);
  await expectFocus(page.getByRole("button", { exact: true, name: "Retry" }), {
    message: "focus goes to Retry, not BODY",
    timeout: 1000,
  });
});
